package share_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	imagepng "image/png"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/share"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/messages"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

const machineID = "machine-1"

type allowAll struct{}

func (allowAll) Authorize(xconn.BaseSession, messages.Message) (bool, error) { return true, nil }

func connectAs(router *xconn.Router, realm, authID, authRole string) (*xconn.Session, error) {
	base, err := xconn.ConnectInMemoryBase(router, realm, authID, authRole, &serializers.MsgPackSerializer{}, 16)
	if err != nil {
		return nil, err
	}
	return xconn.NewSession(base, base.Serializer())
}

// tempDirInHome is a folder in the home directory: only what's there may be shared.
func tempDirInHome(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(home, ".deskconn-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// shareService fakes deskconn-share on the cloud realm: it authorizes every download, and
// records the calls.
type shareService struct {
	mu            sync.Mutex
	authorized    []string
	released      []string
	synced        chan struct{}
	recipientKeys []string
	refuse        string
	standing      []string // what share.sync answers
	limited       bool     // the shares have a download limit
	// gate, if set, holds each authorize until it's closed; asked is told when one arrives.
	gate, asked chan struct{}
}

func (f *shareService) register(t *testing.T, session *xconn.Session) {
	t.Helper()
	handlers := map[string]xconn.InvocationHandler{
		common.ProcedureShareAuthorize: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			if f.gate != nil {
				f.asked <- struct{}{}
				<-f.gate
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.refuse != "" {
				return xconn.NewResultError(f.refuse)
			}
			id, _ := inv.ArgString(0)
			recipient, _ := inv.ArgString(1)
			// As the share service does: a named share's key must be a recipient's, or nothing is counted.
			if key, err := inv.KwargString("client_key"); err == nil && !slices.Contains(f.recipientKeys, key) {
				return xconn.NewResultError(common.ErrNotAuthorized)
			}
			f.authorized = append(f.authorized, id+" "+recipient)
			return xconn.NewResult(map[string]any{"recipient_keys": f.recipientKeys,
				"download": len(f.authorized), "limited": f.limited})
		},
		common.ProcedureShareRelease: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			f.mu.Lock()
			defer f.mu.Unlock()
			id, _ := inv.ArgString(0)
			// Names the count authorize answered: a retried release can't give back two.
			count, _ := inv.KwargInt64("download")
			f.released = append(f.released, fmt.Sprintf("%s %d", id, count))
			return xconn.NewResult()
		},
		common.ProcedureShareSync: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			defer func() {
				select {
				case f.synced <- struct{}{}:
				default:
				}
			}()
			f.mu.Lock()
			defer f.mu.Unlock()
			return xconn.NewResult(append([]string{}, f.standing...))
		},
	}
	for uri, handler := range handlers {
		require.NoError(t, session.Register(uri, handler).Send().Err)
	}
}

func (f *shareService) calls() (authorized, released []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.authorized...), append([]string{}, f.released...)
}

// rig is a machine's store, following a fake share service on a "cloud" realm.
type rig struct {
	service    *shareService
	publisher  *xconn.Session
	cloud      *xconn.Session
	machineKey ed25519.PrivateKey
	cfgDir     string
	store      *share.Store
	stop       func()
	sessions   atomic.Uint64
	filesOff   atomic.Bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{service: &shareService{synced: make(chan struct{}, 1)}, cfgDir: t.TempDir()}
	router, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	require.NoError(t, router.AddRealm("cloud",
		&xconn.RealmConfig{AutoDiscloseCaller: true, Meta: true, Authorizer: allowAll{}}))
	service, err := xconn.ConnectInMemory(router, "cloud")
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	r.service.register(t, service)
	r.publisher = service
	r.cloud, err = connectAs(router, "cloud", machineID, "machine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.cloud.Close() })
	_, r.machineKey, err = ed25519.GenerateKey(nil)
	require.NoError(t, err)
	r.start(t)
	return r
}

// start starts (or restarts) the machine's store on r.cfgDir, following the share service.
func (r *rig) start(t *testing.T) {
	t.Helper()
	if r.stop != nil {
		r.stop()
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.store = share.NewStore(r.cfgDir)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.store.Follow(ctx, r.cloud, machineID, hex.EncodeToString(r.machineKey.Seed()))
	}()
	select {
	case <-r.service.synced:
	case <-time.After(5 * time.Second):
		t.Fatal("the machine didn't sync its shares")
	}
	r.stop = func() { cancel(); <-done }
	t.Cleanup(func() {
		if r.stop != nil {
			r.stop()
			r.stop = nil
		}
	})
}

// add shares add, as the daemon does for owner@example.com.
func (r *rig) add(add common.ShareAdd) (common.ShareAdded, error) {
	record, err := share.NewRecord(add, func(path string) (string, error) { return filepath.Clean(path), nil })
	if err != nil {
		return common.ShareAdded{}, err
	}
	record.AddedBy = "owner@example.com"
	if err := r.store.Put(record); err != nil {
		return common.ShareAdded{}, err
	}
	return common.ShareAdded{ContentType: record.ContentType, Name: record.Name, Size: record.Size}, nil
}

func (r *rig) host() share.Host {
	return share.Host{
		FilesEnabled: func() error {
			if r.filesOff.Load() {
				return fmt.Errorf("files is disabled")
			}
			return nil
		},
		Thumbnail: func(path string) string {
			if strings.HasSuffix(path, ".png") {
				return "thumbnail of " + filepath.Base(path)
			}
			return ""
		},
	}
}

// downloader is one downloader's session, and how it opens streams.
type downloader struct {
	rig        *rig
	session    uint64
	authid     string
	contentKey []byte
	loginKey   ed25519.PrivateKey
	// tamper, if set, changes the open message before it's sent.
	tamper func(*common.ShareOpenMsg)
	conns  []net.Conn
}

func (r *rig) downloader(authid string, contentKey []byte) *downloader {
	return &downloader{rig: r, session: r.sessions.Add(1), authid: authid, contentKey: contentKey}
}

// leave closes the session's streams, and tells the store it left.
func (d *downloader) leave() {
	for _, conn := range d.conns {
		_ = conn.Close()
	}
	d.rig.store.SessionLeft(d.session)
}

// stream opens a share.open stream, served as the daemon serves one.
func (d *downloader) stream(t *testing.T) net.Conn {
	t.Helper()
	conn, worker := net.Pipe()
	store, host := d.rig.store, d.rig.host()
	go func() {
		defer worker.Close()
		store.Serve(worker, d.session, d.authid, host)
	}()
	t.Cleanup(func() { _ = conn.Close() })
	d.conns = append(d.conns, conn)
	return conn
}

type openShare struct {
	conn       net.Conn
	reply      common.ShareOpenReply
	content    common.ShareContent
	send, recv []byte
}

func (d *downloader) open(t *testing.T, shareID string) (*openShare, error) {
	t.Helper()
	conn := d.stream(t)
	public, private, err := common.CreateX25519KeyPair()
	require.NoError(t, err)
	msg := common.ShareOpenMsg{ShareID: shareID, PublicKey: public}
	if d.loginKey != nil {
		msg.ClientKey = hex.EncodeToString(d.loginKey.Public().(ed25519.PublicKey))
		msg.ClientSignature = ed25519.Sign(d.loginKey, share.ClientSigned(shareID, public))
	}
	if d.tamper != nil {
		d.tamper(&msg)
	}
	require.NoError(t, common.WriteMsg(conn, msg))
	opened := &openShare{conn: conn}
	// An error, not a failure: a revoke closes a stream that's still being opened too.
	if err := common.ReadMsg(conn, &opened.reply); err != nil {
		_ = conn.Close()
		return opened, err
	}
	if opened.reply.Error != "" {
		return opened, fmt.Errorf("%s", opened.reply.Error)
	}
	opened.send, opened.recv, err = share.ClientKeyExchange(private, opened.reply.PublicKey, d.contentKey)
	require.NoError(t, err)
	if err := common.ReadEncryptedMsg(conn, &opened.content, opened.recv); err != nil {
		_ = conn.Close() // as a downloader does on failing
		return opened, err
	}
	return opened, nil
}

func (o *openShare) read(t *testing.T, relPath string, offset, length int64) ([]byte, error) {
	t.Helper()
	req := common.FSRequest{Op: common.FSOpRead, RelPath: relPath, Offset: offset, Length: length}
	require.NoError(t, common.WriteEncryptedMsg(o.conn, req, o.send))
	var resp common.FSResponse
	require.NoError(t, common.ReadEncryptedMsg(o.conn, &resp, o.recv))
	if !resp.OK {
		return nil, fmt.Errorf("%s", resp.Err)
	}
	var data bytes.Buffer
	require.NoError(t, common.CopyDecrypted(&data, o.conn, length, o.recv, nil))
	return data.Bytes(), nil
}

// size is a file's size now, as an empty read answers it: a folder's listing may be out of date.
func (o *openShare) size(t *testing.T, relPath string) int64 {
	t.Helper()
	req := common.FSRequest{Op: common.FSOpRead, RelPath: relPath}
	require.NoError(t, common.WriteEncryptedMsg(o.conn, req, o.send))
	var resp common.FSResponse
	require.NoError(t, common.ReadEncryptedMsg(o.conn, &resp, o.recv))
	require.True(t, resp.OK, resp.Err)
	return resp.Size
}

// streamed sends req and collects its streamed answer.
func (o *openShare) streamed(t *testing.T, req common.FSRequest) ([]common.ShareStreamed, error) {
	t.Helper()
	require.NoError(t, common.WriteEncryptedMsg(o.conn, req, o.send))
	var resp common.FSResponse
	require.NoError(t, common.ReadEncryptedMsg(o.conn, &resp, o.recv))
	if !resp.OK {
		return nil, fmt.Errorf("%s", resp.Err)
	}
	var got []common.ShareStreamed
	for {
		var msg common.ShareStreamed
		require.NoError(t, common.ReadEncryptedMsg(o.conn, &msg, o.recv))
		if msg.Done {
			require.Empty(t, msg.Err)
			return got, nil
		}
		got = append(got, msg)
	}
}

func (o *openShare) list(t *testing.T, relPath string) ([]string, error) {
	t.Helper()
	batches, err := o.streamed(t, common.FSRequest{Op: common.FSOpList, RelPath: relPath})
	var paths []string
	for _, batch := range batches {
		for _, entry := range batch.Entries {
			paths = append(paths, entry.RelPath)
		}
	}
	return paths, err
}

func newShareID(t *testing.T) string {
	t.Helper()
	id, err := share.NewID()
	require.NoError(t, err)
	return share.ID(id)
}

func publicShareKeys(t *testing.T) *share.Keys {
	t.Helper()
	secret, err := share.NewSecret()
	require.NoError(t, err)
	keys, err := share.DeriveKeys(secret)
	require.NoError(t, err)
	return keys
}

func released(r *rig, n int) func() bool {
	return func() bool { _, released := r.service.calls(); return len(released) == n }
}

func TestPublicFileShare(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(tempDirInHome(t), "report.pdf")
	require.NoError(t, os.WriteFile(path, []byte("hello, share"), 0600))
	keys := publicShareKeys(t)
	id := newShareID(t)
	added, err := r.add(common.ShareAdd{ID: id, ContentType: common.ShareContentTypeFile, Path: path,
		AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
	require.NoError(t, err)
	require.Equal(t, common.ShareAdded{ContentType: "file", Name: "report.pdf", Size: 12}, added)

	d := r.downloader(id, keys.ContentKey)
	opened, err := d.open(t, id)
	require.NoError(t, err)
	require.Equal(t, common.ShareContent{ContentType: "file", Name: "report.pdf", Size: 12}, opened.content)
	data, err := opened.read(t, "", 7, 5)
	require.NoError(t, err)
	require.Equal(t, "share", string(data))
	_, err = opened.read(t, "", 7, 50)
	require.ErrorContains(t, err, "range outside the file")
	_, err = opened.read(t, "", 7, math.MaxInt64)
	require.ErrorContains(t, err, "range outside the file")

	// A second stream of the same session (a video player seeking) is the same download.
	again, err := d.open(t, id)
	require.NoError(t, err)
	_, err = again.read(t, "", 0, 5)
	require.NoError(t, err)
	authorized, releasedNow := r.service.calls()
	require.Equal(t, []string{id + " " + id}, authorized)
	require.Empty(t, releasedNow)

	// Without the link's content key, nothing can be read.
	other := r.downloader(id, nil)
	_, err = other.open(t, id)
	require.Error(t, err)
	// That download sent nothing, so it's given back once its session leaves.
	other.leave()
	require.Eventually(t, released(r, 1), 5*time.Second, 20*time.Millisecond)

	// A file edited after it was shared is sent as it is now.
	require.NoError(t, os.WriteFile(path, []byte("hello, shared world"), 0600))
	edited, err := d.open(t, id)
	require.NoError(t, err)
	require.EqualValues(t, 19, edited.content.Size)
	require.EqualValues(t, 19, edited.size(t, ""))
	require.NoError(t, os.WriteFile(path, []byte("hello, share"), 0600))

	// With Files turned off, files aren't served.
	r.filesOff.Store(true)
	_, err = r.downloader(id, keys.ContentKey).open(t, id)
	require.EqualError(t, err, common.ErrOperationFailed)
	r.filesOff.Store(false)

	// Shares outlive a restart.
	r.start(t)
	opened, err = r.downloader(id, keys.ContentKey).open(t, id)
	require.NoError(t, err)
	data, err = opened.read(t, "", 0, 12)
	require.NoError(t, err)
	require.Equal(t, "hello, share", string(data))

	// A revoked share stops being served at once.
	require.NoError(t, r.publisher.Publish(fmt.Sprintf(common.TopicShareRevokeFormat, machineID)).
		Args(id).Send().Err)
	require.Eventually(t, func() bool {
		_, err := r.downloader(id, keys.ContentKey).open(t, id)
		return err != nil && err.Error() == share.ErrNotFound
	}, 5*time.Second, 50*time.Millisecond)
	// A stream opened before is closed too: a download under way stops.
	_ = opened.conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = common.WriteEncryptedMsg(opened.conn, common.FSRequest{Op: common.FSOpRead, Length: 12}, opened.send)
	var resp common.FSResponse
	require.Error(t, common.ReadEncryptedMsg(opened.conn, &resp, opened.recv))
}

func TestNamedShareSignatures(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(tempDirInHome(t), "notes.txt")
	require.NoError(t, os.WriteFile(path, []byte("for you"), 0600))
	id := newShareID(t)
	_, err := r.add(common.ShareAdd{ID: id, ContentType: common.ShareContentTypeFile, Path: path})
	require.NoError(t, err)

	_, recipientKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	r.service.recipientKeys = []string{hex.EncodeToString(recipientKey.Public().(ed25519.PublicKey))}

	recipient := r.downloader("a@example.com", nil)
	recipient.loginKey = recipientKey
	opened, err := recipient.open(t, id)
	require.NoError(t, err)
	data, err := opened.read(t, "", 0, 7)
	require.NoError(t, err)
	require.Equal(t, "for you", string(data))

	// A key that isn't the recipient's, or a signature that doesn't match, is refused, and not
	// counted: over a direct connection anyone may claim to be a@example.com.
	_, stranger, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	other := r.downloader("a@example.com", nil)
	other.loginKey = stranger
	_, err = other.open(t, id)
	require.EqualError(t, err, common.ErrNotAuthorized)
	forged := r.downloader("a@example.com", nil)
	forged.loginKey, forged.tamper = recipientKey, func(m *common.ShareOpenMsg) { m.PublicKey[0] ^= 1 }
	_, err = forged.open(t, id)
	require.EqualError(t, err, common.ErrNotAuthorized)
	r.service.mu.Lock()
	require.Len(t, r.service.authorized, 1, "only the recipient's download was counted")
	r.service.mu.Unlock()

	// The share service's refusals reach the downloader.
	r.service.mu.Lock()
	r.service.refuse = "io.xconn.error.share_exhausted"
	r.service.mu.Unlock()
	late := r.downloader("a@example.com", nil)
	late.loginKey = recipientKey
	_, err = late.open(t, id)
	require.EqualError(t, err, "io.xconn.error.share_exhausted")
}

func TestNamedShareServerSignature(t *testing.T) {
	r := newRig(t)
	id := newShareID(t)
	_, err := r.add(common.ShareAdd{ID: id, ContentType: common.ShareContentTypeSecret, Secret: "hunter2"})
	require.NoError(t, err)
	_, recipientKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	r.service.recipientKeys = []string{hex.EncodeToString(recipientKey.Public().(ed25519.PublicKey))}

	var clientPublic []byte
	d := r.downloader("a@example.com", nil)
	d.loginKey, d.tamper = recipientKey, func(m *common.ShareOpenMsg) { clientPublic = m.PublicKey }
	opened, err := d.open(t, id)
	require.NoError(t, err)
	require.True(t, ed25519.Verify(r.machineKey.Public().(ed25519.PublicKey),
		share.ServerSigned(id, clientPublic, opened.reply.PublicKey), opened.reply.Signature))
	secret := common.ShareContentTypeSecret
	require.Equal(t, common.ShareContent{ContentType: secret, Name: secret, Size: 7, Secret: "hunter2"}, opened.content)
}

func TestFolderShare(t *testing.T) {
	r := newRig(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir := tempDirInHome(t)
	folder := filepath.Join(dir, "photos")
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "trip"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "a.jpg"), []byte("aaa"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "trip", "b.jpg"), []byte("bb"), 0600))
	outside := filepath.Join(dir, "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("private"), 0600))
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, "link.txt")))

	keys := publicShareKeys(t)
	id := newShareID(t)
	// No content type: the folder is shared as one.
	added, err := r.add(common.ShareAdd{ID: id, Path: folder, AuthTokenHash: keys.AuthTokenHash,
		ContentKey: keys.ContentKey})
	require.NoError(t, err)
	require.Equal(t, common.ShareAdded{ContentType: "folder", Name: "photos", Size: 5}, added)

	// What can't be shared is refused.
	for _, bad := range []common.ShareAdd{
		{ID: newShareID(t), ContentType: common.ShareContentTypeFolder, Path: "/etc"},
		{ID: newShareID(t), ContentType: common.ShareContentTypeFolder, Path: filepath.Join(home, ".ssh")},
		{ID: newShareID(t), ContentType: common.ShareContentTypeFile, Path: folder},
		{ID: "short", ContentType: common.ShareContentTypeFile, Path: outside},
		{ID: newShareID(t), ContentType: common.ShareContentTypeFile, Path: outside, AuthTokenHash: "a"},
	} {
		_, err := r.add(bad)
		require.Error(t, err, bad)
	}

	opened, err := r.downloader(id, keys.ContentKey).open(t, id)
	require.NoError(t, err)
	require.Equal(t, common.ShareContent{ContentType: "folder", Name: "photos", Size: 5}, opened.content)

	// Browsed one folder at a time; the symlink is left out.
	top, err := opened.list(t, "photos")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"photos/a.jpg", "photos/trip"}, top)
	trip, err := opened.list(t, "photos/trip")
	require.NoError(t, err)
	require.Equal(t, []string{"photos/trip/b.jpg"}, trip)
	data, err := opened.read(t, "photos/trip/b.jpg", 0, 2)
	require.NoError(t, err)
	require.Equal(t, "bb", string(data))

	// Nothing outside the shared folder: not through a symlink, "..", or a sibling.
	for _, rel := range []string{"photos/link.txt", "photos/../outside.txt", "outside.txt", ".", ""} {
		_, err = opened.read(t, rel, 0, 1)
		require.Error(t, err, rel)
		_, err = opened.list(t, rel)
		require.Error(t, err, rel)
	}
	_, err = opened.list(t, "photos/a.jpg")
	require.Error(t, err)
}

// TestShareFolderStreams: a big folder is listed in batches as it's read, thumbnails come one by
// one and only for the shared folder's files, and listing doesn't use the download up.
func TestShareFolderStreams(t *testing.T) {
	const bigPic = "big/pic.png"
	r := newRig(t)
	dir := tempDirInHome(t)
	folder := filepath.Join(dir, "big")
	require.NoError(t, os.MkdirAll(folder, 0700))
	want := []string{bigPic}
	for i := range 600 {
		name := fmt.Sprintf("f%03d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(folder, name), []byte("x"), 0600))
		want = append(want, "big/"+name)
	}
	var png bytes.Buffer
	require.NoError(t, imagepng.Encode(&png, image.NewRGBA(image.Rect(0, 0, 64, 48))))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "pic.png"), png.Bytes(), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "outside.png"), png.Bytes(), 0600))

	keys := publicShareKeys(t)
	id := newShareID(t)
	_, err := r.add(common.ShareAdd{ID: id, Path: folder, AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
	require.NoError(t, err)

	// Listing only: given back once its session leaves.
	browser := r.downloader(id, keys.ContentKey)
	opened, err := browser.open(t, id)
	require.NoError(t, err)
	batches, err := opened.streamed(t, common.FSRequest{Op: common.FSOpList, RelPath: "big"})
	require.NoError(t, err)
	require.Greater(t, len(batches), 1)
	paths, err := opened.list(t, "big")
	require.NoError(t, err)
	require.ElementsMatch(t, want, paths)
	_ = opened.conn.Close()
	time.Sleep(100 * time.Millisecond)
	_, releasedNow := r.service.calls()
	require.Empty(t, releasedNow, "still the session's: its next request isn't refused as used up")
	browser.leave()
	require.Eventually(t, released(r, 1), 5*time.Second, 20*time.Millisecond)

	// Thumbnails: the picture's only; not the text file's, nor one outside the folder.
	viewer := r.downloader(id, keys.ContentKey)
	opened, err = viewer.open(t, id)
	require.NoError(t, err)
	thumbs, err := opened.streamed(t, common.FSRequest{Op: common.FSOpShareThumbnails,
		Paths: []string{bigPic, "big/f000.txt", "big/../outside.png", "outside.png", "big"}})
	require.NoError(t, err)
	require.Equal(t, []common.ShareStreamed{{RelPath: bigPic, Thumbnail: "thumbnail of pic.png"}}, thumbs)
	tooMany := make([]string, common.ShareMaxThumbnails+1)
	_, err = opened.streamed(t, common.FSRequest{Op: common.FSOpShareThumbnails, Paths: tooMany})
	require.Error(t, err)
	// Thumbnails are part of browsing: a download that sent only those is given back.
	viewer.leave()
	require.Eventually(t, released(r, 2), 5*time.Second, 20*time.Millisecond)
}

// TestShareStoreKeepsWhatStands: share.sync drops shares the share service no longer has (past
// the grace for ones just added), only who added a share removes it, and a shared path that moved
// isn't served.
func TestShareStoreKeepsWhatStands(t *testing.T) {
	r := newRig(t)
	dir := tempDirInHome(t)
	keys := publicShareKeys(t)
	ids := map[string]string{}
	for _, name := range []string{"kept", "dropped", "removed", "moved"} {
		path := filepath.Join(dir, name+".txt")
		require.NoError(t, os.WriteFile(path, []byte(name), 0600))
		ids[name] = newShareID(t)
		_, err := r.add(common.ShareAdd{ID: ids[name], Path: path,
			AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
		require.NoError(t, err)
	}

	// The shares hold content keys and secrets: only the user may read them.
	file := filepath.Join(r.cfgDir, "shares.json")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(file)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	}

	// Restart with the shares added long ago, and the share service knowing only some of them.
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var records []map[string]any
	require.NoError(t, json.Unmarshal(data, &records))
	for _, record := range records {
		record["added_at"] = time.Now().Add(-time.Hour)
	}
	data, err = json.Marshal(records)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, data, 0600))
	r.service.mu.Lock()
	r.service.standing = []string{ids["kept"], ids["removed"], ids["moved"]}
	r.service.mu.Unlock()
	r.start(t)

	open := func(id string) error {
		_, err := r.downloader(id, keys.ContentKey).open(t, id)
		return err
	}
	require.NoError(t, open(ids["kept"]))
	require.EqualError(t, open(ids["dropped"]), share.ErrNotFound)

	// Only who added it: another admin could otherwise remove it and add one with its ID in front
	// of another file.
	require.False(t, r.store.RemoveAddedBy(ids["removed"], "other@example.com"))
	require.NoError(t, open(ids["removed"]))
	require.True(t, r.store.RemoveAddedBy(ids["removed"], "owner@example.com"))
	require.EqualError(t, open(ids["removed"]), share.ErrNotFound)
	require.True(t, r.store.RemoveAddedBy(ids["removed"], "other@example.com"), "gone already")

	// A shared file swapped for a symlink to elsewhere isn't followed.
	moved := filepath.Join(dir, "moved.txt")
	require.NoError(t, os.Remove(moved))
	require.NoError(t, os.Symlink(filepath.Join(dir, "kept.txt"), moved))
	require.EqualError(t, open(ids["moved"]), common.ErrOperationFailed)
}

func TestSecretShareRules(t *testing.T) {
	r := newRig(t)
	file := filepath.Join(tempDirInHome(t), "a.txt")
	require.NoError(t, os.WriteFile(file, []byte("a"), 0600))
	for name, bad := range map[string]common.ShareAdd{
		"no secret":         {ContentType: common.ShareContentTypeSecret},
		"secret and a path": {ContentType: common.ShareContentTypeSecret, Secret: "s", Path: file},
		"secret too long": {
			ContentType: common.ShareContentTypeSecret, Secret: strings.Repeat("s", share.MaxSecret+1),
		},
		"file with secret":     {ContentType: common.ShareContentTypeFile, Secret: "s", Path: file},
		"unknown content type": {ContentType: "album", Path: file},
	} {
		bad.ID = newShareID(t)
		_, err := r.add(bad)
		require.Error(t, err, name)
	}
	added, err := r.add(common.ShareAdd{ID: newShareID(t), ContentType: common.ShareContentTypeSecret,
		Secret: strings.Repeat("s", share.MaxSecret)})
	require.NoError(t, err)
	secret := common.ShareContentTypeSecret
	require.Equal(t, common.ShareAdded{ContentType: secret, Name: secret, Size: share.MaxSecret}, added)
}

// A connected machine syncs again and again, not only on connecting: a share whose create went
// unanswered, or whose revoke was missed, goes without waiting for a reconnect.
func TestShareSyncRepeatsWhileConnected(t *testing.T) {
	old := share.SyncInterval
	share.SyncInterval = 10 * time.Millisecond
	t.Cleanup(func() { share.SyncInterval = old }) // after the rig's cleanup stopped Follow, which reads it
	r := newRig(t)                                 // syncs on connecting
	select {
	case <-r.service.synced:
	case <-time.After(5 * time.Second):
		t.Fatal("the machine synced only on connecting")
	}
}

// A share with a download limit has no thumbnails: they'd show its files for free, any number of
// times. A release names the count authorize answered.
func TestLimitedShareHasNoThumbnails(t *testing.T) {
	r := newRig(t)
	r.service.limited = true
	folder := filepath.Join(tempDirInHome(t), "pics")
	require.NoError(t, os.MkdirAll(folder, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "pic.png"), []byte("png"), 0600))
	keys := publicShareKeys(t)
	id := newShareID(t)
	add := common.ShareAdd{ID: id, Path: folder, AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey}
	_, err := r.add(add)
	require.NoError(t, err)

	viewer := r.downloader(id, keys.ContentKey)
	opened, err := viewer.open(t, id)
	require.NoError(t, err)
	_, err = opened.streamed(t, common.FSRequest{Op: common.FSOpShareThumbnails, Paths: []string{"pics/pic.png"}})
	require.ErrorContains(t, err, "download limit")
	viewer.leave()
	require.Eventually(t, func() bool {
		_, released := r.service.calls()
		return slices.Equal(released, []string{id + " 1"})
	}, 5*time.Second, 20*time.Millisecond)

	// A share is never replaced: another admin can't swap what's behind it.
	_, err = r.add(add)
	require.ErrorIs(t, err, share.ErrExists)
}

// A downloader who leaves while the share service is asked (a tab closed mid-reveal) gets the
// download given back once it's counted: no one-time secret is used up unseen.
func TestDownloadOfALeftSessionIsGivenBack(t *testing.T) {
	r := newRig(t)
	keys := publicShareKeys(t)
	id := newShareID(t)
	_, err := r.add(common.ShareAdd{ID: id, ContentType: common.ShareContentTypeSecret, Secret: "pw",
		AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
	require.NoError(t, err)
	r.service.gate, r.service.asked = make(chan struct{}), make(chan struct{}, 1)

	guest := r.downloader(id, keys.ContentKey)
	conn := guest.stream(t)
	public, _, err := common.CreateX25519KeyPair()
	require.NoError(t, err)
	require.NoError(t, common.WriteMsg(conn, common.ShareOpenMsg{ShareID: id, PublicKey: public}))
	<-r.service.asked
	guest.leave()
	close(r.service.gate)
	require.Eventually(t, func() bool {
		_, released := r.service.calls()
		return slices.Equal(released, []string{id + " 1"})
	}, 5*time.Second, 20*time.Millisecond)
}

// A share's downloaders may connect to the machine directly: a public share's with its link's
// ticket, while it's served; a named share's with their own key, checked by share.open.
func TestShareStoreLetsDownloadersConnect(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(tempDirInHome(t), "a.txt")
	require.NoError(t, os.WriteFile(path, []byte("a"), 0600))
	keys := publicShareKeys(t)
	public := newShareID(t)
	_, err := r.add(common.ShareAdd{ID: public, Path: path,
		AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
	require.NoError(t, err)

	require.True(t, r.store.TicketValid(public, keys.Ticket))
	require.False(t, r.store.TicketValid(public, keys.Ticket+"x"))
	require.False(t, r.store.TicketValid(newShareID(t), keys.Ticket), "not a share here")
	require.False(t, r.store.ServesNamed())

	named := newShareID(t)
	_, err = r.add(common.ShareAdd{ID: named, ContentType: common.ShareContentTypeFile, Path: path})
	require.NoError(t, err)
	require.True(t, r.store.ServesNamed())
	require.False(t, r.store.TicketValid(named, ""), "a named share has no ticket")

	require.True(t, r.store.RemoveAddedBy(public, "owner@example.com"))
	require.False(t, r.store.TicketValid(public, keys.Ticket), "no longer served")
}
