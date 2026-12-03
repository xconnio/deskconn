package userd_test

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/share"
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
	reply, err := rig.encryptedCall(t, "owner@example.com", role, common.ProcedureShareAdd, add)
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
		msg.ClientSignature = ed25519.Sign(d.loginKey, share.ClientSigned(shareID, public))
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
	var data bytesBuffer
	require.NoError(t, common.CopyDecrypted(&data, o.conn, length, o.recv, nil))
	return data.b, nil
}

type bytesBuffer struct{ b []byte }

func (w *bytesBuffer) Write(p []byte) (int, error) { w.b = append(w.b, p...); return len(p), nil }

func newShareID(t *testing.T) string {
	t.Helper()
	id, err := share.NewID()
	require.NoError(t, err)
	return share.ID(id)
}

// encryptedCall calls procedure on the machine as authid with role, as the CLI does.
func (rig *shareRig) encryptedCall(t *testing.T, authid, role, procedure string, args any) ([]byte, error) {
	t.Helper()
	caller, err := connectAs(rig.remote, "remote", authid, role)
	require.NoError(t, err)
	defer caller.Close()
	keys, err := common.ClientKeyExchange(caller)
	require.NoError(t, err)
	payload, err := json.Marshal(args)
	require.NoError(t, err)
	return common.EncryptedCall(caller, procedure, payload, keys)
}

// TestShareProcedures: the daemon serves the share package's store: share.add and share.remove
// for the machine's owners and admins, share.open streams, and downloads of sessions that leave.
// The store itself is tested in internal/share.
func TestShareProcedures(t *testing.T) {
	rig := newShareRig(t)
	path := filepath.Join(tempDirInHome(t), "report.pdf")
	require.NoError(t, os.WriteFile(path, []byte("hello, share"), 0600))
	secret, err := share.NewSecret()
	require.NoError(t, err)
	keys, err := share.DeriveKeys(secret)
	require.NoError(t, err)
	id := newShareID(t)
	add := common.ShareAdd{ID: id, ContentType: common.ShareContentTypeFile, Path: path,
		AuthTokenHash: keys.AuthTokenHash, ContentKey: keys.ContentKey}

	// Only the machine's owners and admins share it.
	_, err = rig.add(t, "user:member", add)
	require.ErrorContains(t, err, common.ErrNotAuthorized)

	// With Files off, nothing is looked up: a missing path isn't told apart from one that exists.
	setFiles := func(enabled bool) {
		caller, err := connectAs(rig.remote, "remote", "owner@example.com", common.CloudRoleOwner)
		require.NoError(t, err)
		defer caller.Close()
		require.NoError(t, caller.Call(common.ProcedureCapabilitiesSet).Args("files", enabled).Send().Err)
	}
	setFiles(false)
	missing := add
	missing.ID, missing.Path = newShareID(t), filepath.Join(filepath.Dir(path), "missing.pdf")
	_, err = rig.add(t, common.CloudRoleOwner, missing)
	require.ErrorContains(t, err, common.ErrNotAuthorized)
	_, err = rig.add(t, common.CloudRoleOwner, add)
	require.ErrorContains(t, err, common.ErrNotAuthorized)
	setFiles(true)

	added, err := rig.add(t, common.CloudRoleOwner, add)
	require.NoError(t, err)
	require.Equal(t, common.ShareAdded{ContentType: "file", Name: "report.pdf", Size: 12}, added)

	// Downloaded over share.open.
	guest, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	defer guest.Close()
	opened, err := (&downloader{session: guest, contentKey: keys.ContentKey}).open(t, id)
	require.NoError(t, err)
	data, err := opened.read(t, "", 7, 5)
	require.NoError(t, err)
	require.Equal(t, "share", string(data))

	// A download that sent nothing is given back once its session leaves.
	other, err := connectAs(rig.remote, "remote", id, common.RoleShareGuest)
	require.NoError(t, err)
	_, err = (&downloader{session: other}).open(t, id)
	require.Error(t, err)
	_ = other.Close()
	require.Eventually(t, func() bool { _, released := rig.service.calls(); return len(released) == 1 },
		5*time.Second, 20*time.Millisecond)

	// share.remove: for who added the share only.
	_, err = rig.encryptedCall(t, "owner@example.com", "user:member", common.ProcedureShareRemove, id)
	require.ErrorContains(t, err, common.ErrNotAuthorized)
	_, err = rig.encryptedCall(t, "other@example.com", common.CloudRoleAdmin, common.ProcedureShareRemove, id)
	require.ErrorContains(t, err, common.ErrNotAuthorized)
	_, err = rig.encryptedCall(t, "owner@example.com", common.CloudRoleAdmin, common.ProcedureShareRemove, id)
	require.NoError(t, err)
	// Or as is, as the web app calls it.
	plain, err := connectAs(rig.remote, "remote", "owner@example.com", common.CloudRoleAdmin)
	require.NoError(t, err)
	defer plain.Close()
	require.NoError(t, plain.Call(common.ProcedureShareRemove).Args(id).Send().Err)
	_, err = (&downloader{session: guest, contentKey: keys.ContentKey}).open(t, id)
	require.EqualError(t, err, share.ErrNotFound)
}
