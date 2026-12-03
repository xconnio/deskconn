package userd_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	imagepng "image/png"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/messages"
)

const shareMachineID = "machine-1"

type allowAll struct{}

func (allowAll) Authorize(xconn.BaseSession, messages.Message) (bool, error) { return true, nil }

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
}

func (f *shareService) register(t *testing.T, session *xconn.Session) {
	t.Helper()
	handlers := map[string]xconn.InvocationHandler{
		common.ProcedureShareAuthorize: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.refuse != "" {
				return xconn.NewResultError(f.refuse)
			}
			id, _ := inv.ArgString(0)
			recipient, _ := inv.ArgString(1)
			f.authorized = append(f.authorized, id+" "+recipient)
			return xconn.NewResult(map[string]any{"recipient_keys": f.recipientKeys})
		},
		common.ProcedureShareRelease: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			f.mu.Lock()
			defer f.mu.Unlock()
			id, _ := inv.ArgString(0)
			f.released = append(f.released, id)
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

type shareRig struct {
	remote      *xconn.Router
	service     *shareService
	publisher   *xconn.Session
	cloud       *xconn.Session
	machineKey  ed25519.PrivateKey
	cfgDir      string
	stopMachine func()
}

// newShareRig serves a machine's procedures through the bridge on the "remote" realm, as the
// cloud does, with the machine joined to a fake share service on the "cloud" realm.
func newShareRig(t *testing.T) *shareRig {
	t.Helper()
	rig := &shareRig{service: &shareService{synced: make(chan struct{}, 1)}, cfgDir: t.TempDir()}
	remote, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(remote.Close)
	// The routers' permissions aren't what's tested here, but the machine's own checks.
	for _, realm := range []string{"remote", "cloud"} {
		require.NoError(t, remote.AddRealm(realm,
			&xconn.RealmConfig{AutoDiscloseCaller: true, Meta: true, Authorizer: allowAll{}}))
	}
	rig.remote = remote

	service, err := xconn.ConnectInMemory(remote, "cloud")
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	rig.service.register(t, service)
	rig.publisher = service
	rig.cloud, err = connectAs(remote, "cloud", shareMachineID, "machine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = rig.cloud.Close() })

	_, rig.machineKey, err = ed25519.GenerateKey(nil)
	require.NoError(t, err)
	rig.startMachine(t)
	return rig
}

// startMachine starts (or restarts) the machine's daemon on rig.cfgDir.
func (rig *shareRig) startMachine(t *testing.T) {
	t.Helper()
	if rig.stopMachine != nil {
		rig.stopMachine()
	}
	ctx, cancel := context.WithCancel(t.Context())
	local, listener, backend, err := connectivity.StartAppLayer("local", filepath.Join(t.TempDir(), "app.sock"))
	require.NoError(t, err)
	d := userd.NewDeskconn(false, rig.cfgDir)
	require.NoError(t, d.Register(backend))
	gateway, err := xconn.ConnectInMemory(rig.remote, "remote")
	require.NoError(t, err)
	bridge, err := connectivity.NewBridge(ctx, gateway, &connectivity.App{
		Session:    backend,
		Prefixes:   []string{common.ProcedurePrefix},
		NewSession: func(id, role string) (*xconn.Session, error) { return connectAs(local, "local", id, role) },
	})
	require.NoError(t, err)
	go d.OnCloudSession(ctx, rig.cloud, shareMachineID,
		&connectivity.Credentials{PrivateKey: hex.EncodeToString(rig.machineKey.Seed())})
	select {
	case <-rig.service.synced:
	case <-time.After(5 * time.Second):
		t.Fatal("the machine didn't sync its shares")
	}
	rig.stopMachine = func() {
		cancel()
		bridge.Close()
		_ = gateway.Close()
		_ = backend.Close()
		_ = listener.Close()
		local.Close()
	}
	t.Cleanup(func() {
		if rig.stopMachine != nil {
			rig.stopMachine()
			rig.stopMachine = nil
		}
	})
}

// add shares add on the machine as a caller with role.
func (rig *shareRig) add(t *testing.T, role string, add common.ShareAdd) (common.ShareAdded, error) {
	t.Helper()
	caller, err := connectAs(rig.remote, "remote", "owner@example.com", role)
	require.NoError(t, err)
	defer caller.Close()
	keys, err := common.ClientKeyExchange(caller)
	require.NoError(t, err)
	payload, err := json.Marshal(add)
	require.NoError(t, err)
	reply, err := common.EncryptedCall(caller, common.ProcedureShareAdd, payload, keys)
	var added common.ShareAdded
	if err == nil {
		require.NoError(t, json.Unmarshal(reply, &added))
	}
	return added, err
}

// downloader is a share's downloader: a session on the machine realm, and how it opens streams.
type downloader struct {
	session    *xconn.Session
	contentKey []byte
	loginKey   ed25519.PrivateKey
	// tamper, if set, changes the open message before it's sent.
	tamper func(*common.ShareOpenMsg)
}

type openShare struct {
	conn       net.Conn
	reply      common.ShareOpenReply
	content    common.ShareContent
	send, recv []byte
}

func (d *downloader) open(t *testing.T, shareID string) (*openShare, error) {
	t.Helper()
	conn, err := common.OpenRPCStream(t.Context(), d.session, common.ProcedureShareOpen, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	public, private, err := common.CreateX25519KeyPair()
	require.NoError(t, err)
	msg := common.ShareOpenMsg{ShareID: shareID, PublicKey: public}
	if d.loginKey != nil {
		msg.ClientKey = hex.EncodeToString(d.loginKey.Public().(ed25519.PublicKey))
		msg.ClientSignature = ed25519.Sign(d.loginKey, common.ShareClientSigned(shareID, public))
	}
	if d.tamper != nil {
		d.tamper(&msg)
	}
	require.NoError(t, common.WriteMsg(conn, msg))
	opened := &openShare{conn: conn}
	require.NoError(t, common.ReadMsg(conn, &opened.reply))
	if opened.reply.Error != "" {
		return opened, fmt.Errorf("%s", opened.reply.Error)
	}
	opened.send, opened.recv, err = common.ShareClientKeyExchange(private, opened.reply.PublicKey, d.contentKey)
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
	var data bytesBuffer
	require.NoError(t, common.CopyDecrypted(&data, o.conn, length, o.recv, nil))
	return data.b, nil
}

type bytesBuffer struct{ b []byte }

func (w *bytesBuffer) Write(p []byte) (int, error) { w.b = append(w.b, p...); return len(p), nil }

func newShareID(t *testing.T) string {
	t.Helper()
	id, err := common.NewShareID()
	require.NoError(t, err)
	return common.ShareID(id)
}

func publicShareKeys(t *testing.T) *common.ShareKeys {
	t.Helper()
	secret, err := common.NewShareSecret()
	require.NoError(t, err)
	keys, err := common.DeriveShareKeys(secret)
	require.NoError(t, err)
	return keys
}

func TestPublicFileShare(t *testing.T) {
	rig := newShareRig(t)
	dir := tempDirInHome(t)
	path := filepath.Join(dir, "report.pdf")
	require.NoError(t, os.WriteFile(path, []byte("hello, share"), 0600))
	keys := publicShareKeys(t)
	id := newShareID(t)
	add := common.ShareAdd{ID: id, ContentType: common.ShareContentTypeFile, Path: path,
		AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey}

	// Only the machine's owners and admins share it.
	_, err := rig.add(t, "user:member", add)
	require.ErrorContains(t, err, common.ErrNotAuthorized)
	added, err := rig.add(t, common.CloudRoleOwner, add)
	require.NoError(t, err)
	require.Equal(t, common.ShareAdded{ContentType: "file", Name: "report.pdf", Size: 12}, added)

	guest, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer guest.Close()
	d := &downloader{session: guest, contentKey: keys.ContentKey}
	opened, err := d.open(t, id)
	require.NoError(t, err)
	require.Equal(t, common.ShareContent{ContentType: "file", Name: "report.pdf", Size: 12}, opened.content)
	data, err := opened.read(t, "", 7, 5)
	require.NoError(t, err)
	require.Equal(t, "share", string(data))
	_, err = opened.read(t, "", 7, 50)
	require.ErrorContains(t, err, "range outside the file")

	// A second stream of the same session (a video player seeking) is the same download.
	again, err := d.open(t, id)
	require.NoError(t, err)
	_, err = again.read(t, "", 0, 5)
	require.NoError(t, err)
	authorized, released := rig.service.calls()
	require.Equal(t, []string{id + " " + id}, authorized)
	require.Empty(t, released)

	// Without the link's content key, nothing can be read.
	other, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer other.Close()
	_, err = (&downloader{session: other}).open(t, id)
	require.Error(t, err)
	// That download sent nothing, so it's given back.
	require.Eventually(t, func() bool { _, released := rig.service.calls(); return len(released) == 1 },
		5*time.Second, 20*time.Millisecond)

	// Shares outlive a restart.
	rig.startMachine(t)
	restarted, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer restarted.Close()
	opened, err = (&downloader{session: restarted, contentKey: keys.ContentKey}).open(t, id)
	require.NoError(t, err)
	data, err = opened.read(t, "", 0, 12)
	require.NoError(t, err)
	require.Equal(t, "hello, share", string(data))

	// A revoked share stops being served at once.
	require.NoError(t, rig.publisher.Publish(fmt.Sprintf(common.TopicShareRevokeFormat, shareMachineID)).
		Args(id).Send().Err)
	require.Eventually(t, func() bool {
		late, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
		require.NoError(t, err)
		defer late.Close()
		_, err = (&downloader{session: late, contentKey: keys.ContentKey}).open(t, id)
		return err != nil && err.Error() == common.ErrShareNotFound
	}, 5*time.Second, 50*time.Millisecond)
	// A stream opened before is closed too: a download under way stops.
	_ = opened.conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = common.WriteEncryptedMsg(opened.conn, common.FSRequest{Op: common.FSOpRead, Length: 12}, opened.send)
	var resp common.FSResponse
	require.Error(t, common.ReadEncryptedMsg(opened.conn, &resp, opened.recv))
}

func TestNamedShareSignatures(t *testing.T) {
	rig := newShareRig(t)
	path := filepath.Join(tempDirInHome(t), "notes.txt")
	require.NoError(t, os.WriteFile(path, []byte("for you"), 0600))
	id := newShareID(t)
	_, err := rig.add(t, common.CloudRoleAdmin,
		common.ShareAdd{ID: id, ContentType: common.ShareContentTypeFile, Path: path})
	require.NoError(t, err)

	_, recipientKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	rig.service.recipientKeys = []string{hex.EncodeToString(recipientKey.Public().(ed25519.PublicKey))}

	recipient, err := connectAs(rig.remote, "remote", "a@example.com", common.RoleShareGuest)
	require.NoError(t, err)
	defer recipient.Close()
	opened, err := (&downloader{session: recipient, loginKey: recipientKey}).open(t, id)
	require.NoError(t, err)
	data, err := opened.read(t, "", 0, 7)
	require.NoError(t, err)
	require.Equal(t, "for you", string(data))

	// A key that isn't the recipient's, or a signature that doesn't match, is refused.
	_, stranger, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	other, err := connectAs(rig.remote, "remote", "a@example.com", common.RoleShareGuest)
	require.NoError(t, err)
	defer other.Close()
	_, err = (&downloader{session: other, loginKey: stranger}).open(t, id)
	require.EqualError(t, err, common.ErrNotAuthorized)
	forged, err := connectAs(rig.remote, "remote", "a@example.com", common.RoleShareGuest)
	require.NoError(t, err)
	defer forged.Close()
	_, err = (&downloader{session: forged, loginKey: recipientKey,
		tamper: func(m *common.ShareOpenMsg) { m.PublicKey[0] ^= 1 }}).open(t, id)
	require.EqualError(t, err, common.ErrNotAuthorized)

	// The share service's refusals reach the downloader.
	rig.service.refuse = "io.xconn.error.share_exhausted"
	late, err := connectAs(rig.remote, "remote", "a@example.com", common.RoleShareGuest)
	require.NoError(t, err)
	defer late.Close()
	_, err = (&downloader{session: late, loginKey: recipientKey}).open(t, id)
	require.EqualError(t, err, "io.xconn.error.share_exhausted")
}

func TestNamedShareServerSignature(t *testing.T) {
	rig := newShareRig(t)
	id := newShareID(t)
	_, err := rig.add(t, common.CloudRoleOwner,
		common.ShareAdd{ID: id, ContentType: common.ShareContentTypeSecret, Secret: "s3cret"})
	require.NoError(t, err)
	_, recipientKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	rig.service.recipientKeys = []string{hex.EncodeToString(recipientKey.Public().(ed25519.PublicKey))}

	recipient, err := connectAs(rig.remote, "remote", "a@example.com", common.RoleShareGuest)
	require.NoError(t, err)
	defer recipient.Close()
	var clientPublic []byte
	d := &downloader{session: recipient, loginKey: recipientKey,
		tamper: func(m *common.ShareOpenMsg) { clientPublic = m.PublicKey }}
	opened, err := d.open(t, id)
	require.NoError(t, err)
	require.True(t, ed25519.Verify(rig.machineKey.Public().(ed25519.PublicKey),
		common.ShareServerSigned(id, clientPublic, opened.reply.PublicKey), opened.reply.Signature))
	require.Equal(t, common.ShareContent{ContentType: "secret", Name: "secret", Size: 6, Secret: "s3cret"}, opened.content)
}

func TestFolderShare(t *testing.T) {
	rig := newShareRig(t)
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
	add := common.ShareAdd{ID: id, Path: folder, AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey}
	added, err := rig.add(t, common.CloudRoleOwner, add)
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
		_, err := rig.add(t, common.CloudRoleOwner, bad)
		require.Error(t, err, bad)
	}

	guest, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer guest.Close()
	opened, err := (&downloader{session: guest, contentKey: keys.ContentKey}).open(t, id)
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

// TestShareFolderStreams: a big folder is listed in batches as it's read, thumbnails come one by
// one and only for the shared folder's files, and listing doesn't use the download up.
func TestShareFolderStreams(t *testing.T) {
	rig := newShareRig(t)
	dir := tempDirInHome(t)
	folder := filepath.Join(dir, "big")
	require.NoError(t, os.MkdirAll(folder, 0700))
	want := []string{"big/pic.png"}
	for i := range 600 {
		name := fmt.Sprintf("f%03d.txt", i)
		require.NoError(t, os.WriteFile(filepath.Join(folder, name), []byte("x"), 0600))
		want = append(want, "big/"+name)
	}
	pic := image.NewRGBA(image.Rect(0, 0, 64, 48))
	var png bytes.Buffer
	require.NoError(t, imagepng.Encode(&png, pic))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "pic.png"), png.Bytes(), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "outside.png"), png.Bytes(), 0600))

	keys := publicShareKeys(t)
	id := newShareID(t)
	_, err := rig.add(t, common.CloudRoleOwner,
		common.ShareAdd{ID: id, Path: folder, AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
	require.NoError(t, err)

	// Listing only: given back once its stream ends.
	browser, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer browser.Close()
	opened, err := (&downloader{session: browser, contentKey: keys.ContentKey}).open(t, id)
	require.NoError(t, err)
	batches, err := opened.streamed(t, common.FSRequest{Op: common.FSOpList, RelPath: "big"})
	require.NoError(t, err)
	require.Greater(t, len(batches), 1)
	paths, err := opened.list(t, "big")
	require.NoError(t, err)
	require.ElementsMatch(t, want, paths)
	_ = opened.conn.Close()
	require.Eventually(t, func() bool { _, released := rig.service.calls(); return len(released) == 1 },
		5*time.Second, 20*time.Millisecond)

	// Thumbnails: the picture's only; not the text file's, nor one outside the folder.
	viewer, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer viewer.Close()
	opened, err = (&downloader{session: viewer, contentKey: keys.ContentKey}).open(t, id)
	require.NoError(t, err)
	thumbs, err := opened.streamed(t, common.FSRequest{Op: common.FSOpShareThumbnails,
		Paths: []string{"big/pic.png", "big/f000.txt", "big/../outside.png", "outside.png", "big"}})
	require.NoError(t, err)
	require.Len(t, thumbs, 1)
	require.Equal(t, "big/pic.png", thumbs[0].RelPath)
	require.NotEmpty(t, thumbs[0].Thumbnail)
	tooMany := make([]string, common.ShareMaxThumbnails+1)
	_, err = opened.streamed(t, common.FSRequest{Op: common.FSOpShareThumbnails, Paths: tooMany})
	require.Error(t, err)
	// A thumbnail shows the file: that download stays counted.
	_ = opened.conn.Close()
	time.Sleep(200 * time.Millisecond)
	_, released := rig.service.calls()
	require.Len(t, released, 1)
}

// TestShareStoreKeepsWhatStands: share.sync drops shares the share service no longer has (past
// the grace for ones just added), share.remove drops one at once, and a shared path that moved
// isn't served.
func TestShareStoreKeepsWhatStands(t *testing.T) {
	rig := newShareRig(t)
	dir := tempDirInHome(t)
	keys := publicShareKeys(t)
	ids := map[string]string{}
	for _, name := range []string{"kept", "dropped", "removed", "moved"} {
		path := filepath.Join(dir, name+".txt")
		require.NoError(t, os.WriteFile(path, []byte(name), 0600))
		ids[name] = newShareID(t)
		_, err := rig.add(t, common.CloudRoleOwner, common.ShareAdd{ID: ids[name], Path: path,
			AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey})
		require.NoError(t, err)
	}

	// The shares hold content keys and secrets: only the user may read them.
	file := filepath.Join(rig.cfgDir, "shares.json")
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
	rig.service.mu.Lock()
	rig.service.standing = []string{ids["kept"], ids["removed"], ids["moved"]}
	rig.service.mu.Unlock()
	rig.startMachine(t)

	open := func(id string) error {
		guest, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
		require.NoError(t, err)
		defer guest.Close()
		_, err = (&downloader{session: guest, contentKey: keys.ContentKey}).open(t, id)
		return err
	}
	require.NoError(t, open(ids["kept"]))
	require.EqualError(t, open(ids["dropped"]), common.ErrShareNotFound)

	// share.remove: the machine's owners and admins only.
	remove := func(role string) error {
		caller, err := connectAs(rig.remote, "remote", "owner@example.com", role)
		require.NoError(t, err)
		defer caller.Close()
		return caller.Call(common.ProcedureShareRemove).Args(ids["removed"]).Send().Err
	}
	require.ErrorContains(t, remove("user:member"), common.ErrNotAuthorized)
	require.NoError(t, open(ids["removed"]))
	require.NoError(t, remove(common.CloudRoleAdmin))
	require.EqualError(t, open(ids["removed"]), common.ErrShareNotFound)

	// A shared file swapped for a symlink to elsewhere isn't followed.
	moved := filepath.Join(dir, "moved.txt")
	require.NoError(t, os.Remove(moved))
	require.NoError(t, os.Symlink(filepath.Join(dir, "kept.txt"), moved))
	require.EqualError(t, open(ids["moved"]), common.ErrOperationFailed)
}

func TestSecretShareRules(t *testing.T) {
	rig := newShareRig(t)
	dir := tempDirInHome(t)
	file := filepath.Join(dir, "a.txt")
	require.NoError(t, os.WriteFile(file, []byte("a"), 0600))
	for name, bad := range map[string]common.ShareAdd{
		"no secret":         {ContentType: common.ShareContentTypeSecret},
		"secret and a path": {ContentType: common.ShareContentTypeSecret, Secret: "s", Path: file},
		"secret too long": {
			ContentType: common.ShareContentTypeSecret, Secret: strings.Repeat("s", common.ShareMaxSecret+1),
		},
		"file with secret":     {ContentType: common.ShareContentTypeFile, Secret: "s", Path: file},
		"unknown content type": {ContentType: "album", Path: file},
	} {
		bad.ID = newShareID(t)
		_, err := rig.add(t, common.CloudRoleOwner, bad)
		require.ErrorContains(t, err, common.ErrInvalidArgument, name)
	}
	added, err := rig.add(t, common.CloudRoleOwner, common.ShareAdd{ID: newShareID(t),
		ContentType: common.ShareContentTypeSecret,
		Secret:      strings.Repeat("s", common.ShareMaxSecret)})
	require.NoError(t, err)
	require.Equal(t, common.ShareAdded{ContentType: "secret", Name: "secret", Size: common.ShareMaxSecret}, added)
}
