package deskconn_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// A daemon serves streams to its own machine itself, with no connection to the machine: its
// terminal sessions are there without the internet.
func TestDaemonServesOwnMachineInProcess(t *testing.T) {
	const ownRealm = "realm.own"
	dir, err := os.MkdirTemp("", "ownmachine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm":"`+ownRealm+`","authid":"machine-1"}`), 0o600))
	_, key, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "id_ed25519"), []byte(key+" user-1"), 0o600))

	callers := serveOwnMachine(t, dir)

	for range 2 {
		daemon, err := deskconn.DialDaemonStreams(t.Context(), ownRealm, dir)
		require.NoError(t, err)
		require.True(t, daemon.P2P(), "nothing is more direct than this machine itself")
		stream, err := common.OpenRPCStream(t.Context(), daemon, common.ProcedureTerminalStream, false)
		require.NoError(t, err)
		ts, reply, err := deskconn.StartTerminal(t.Context(), stream, func() { _ = daemon.Close() },
			common.TerminalControlMsg{Op: common.TerminalOpList})
		require.NoError(t, err)
		require.Empty(t, reply.Error)
		ts.Close()
	}
	require.Equal(t, []string{"user-1"}, *callers, "one session, as the user signed in here, for all their streams")
}

// Not attached, nor signed in: this machine is still its own, by common.ThisMachineRealm, and
// its user is common.LocalUserAuthID.
func TestDaemonServesOwnMachineSignedOut(t *testing.T) {
	dir, err := os.MkdirTemp("", "ownmachine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	callers := serveOwnMachine(t, dir)

	daemon, err := deskconn.DialDaemonStreams(t.Context(), common.ThisMachineRealm, dir)
	require.NoError(t, err)
	require.True(t, daemon.P2P())
	stream, err := common.OpenRPCStream(t.Context(), daemon, common.ProcedureTerminalStream, false)
	require.NoError(t, err)
	ts, reply, err := deskconn.StartTerminal(t.Context(), stream, func() { _ = daemon.Close() },
		common.TerminalControlMsg{Op: common.TerminalOpList})
	require.NoError(t, err)
	require.Empty(t, reply.Error)
	ts.Close()
	require.Equal(t, []string{common.LocalUserAuthID}, *callers)
}

// Signed out, the daemon answers this machine's calls as well as its streams: files are
// listed and read with no connection to any machine.
func TestDaemonServesOwnMachineCallsSignedOut(t *testing.T) {
	dir, err := os.MkdirTemp("", "ownmachine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	callers := serveOwnMachine(t, dir)
	listed := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(listed, "notes.txt"), []byte("hello"), 0o600))

	local, err := xconnd.ConnectDaemon(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = local.Close() })
	payload, err := json.Marshal(map[string]string{"path": listed})
	require.NoError(t, err)
	resp := local.Call(common.ProcedureProxyFileOp).Args(common.ThisMachineRealm, common.ProcedureFileBrowse, payload).
		SendContext(t.Context())
	require.NoError(t, resp.Err)
	data, err := resp.ArgBytes(0)
	require.NoError(t, err)
	var browsed common.FileBrowseResult
	require.NoError(t, json.Unmarshal(data, &browsed))
	require.Len(t, browsed.Entries, 1)
	require.Equal(t, "notes.txt", browsed.Entries[0].Name)

	body, err := deskconn.ReadFileViaProxy(local, common.ThisMachineRealm, filepath.Join(listed, "notes.txt"))
	require.NoError(t, err)
	require.Equal(t, "hello", string(body))
	require.Equal(t, []string{common.LocalUserAuthID}, *callers, "one session for all the calls")
}

// Signed in, calls to this machine attached go through the cloud, as the user's role there,
// not to its own session: an owner may call what an own session may not.
func TestDaemonCallsOwnMachineThroughCloudSignedIn(t *testing.T) {
	const ownRealm = "realm.own"
	dir, err := os.MkdirTemp("", "ownmachine")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm":"`+ownRealm+`","authid":"machine-1"}`), 0o600))
	_, key, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "id_ed25519"), []byte(key+" user-1"), 0o600))
	// No cloud to reach: the call fails rather than go to the own session.
	t.Setenv("DESKCONN_CLOUD_QUIC_ADDRESS", "127.0.0.1:1")
	callers, clients := serveOwnMachineClients(t, dir)
	clients.Login()

	local, err := xconnd.ConnectDaemon(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = local.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	payload, err := json.Marshal(map[string]string{"path": dir})
	require.NoError(t, err)
	resp := local.Call(common.ProcedureProxyFileOp).Args(ownRealm, common.ProcedureFileBrowse, payload).SendContext(ctx)
	require.Error(t, resp.Err)
	require.Empty(t, *callers)

	// The unattached name is this machine served here all the same.
	resp = local.Call(common.ProcedureProxyFileOp).Args(common.ThisMachineRealm, common.ProcedureFileBrowse, payload).
		SendContext(t.Context())
	require.NoError(t, resp.Err)
	require.Equal(t, []string{"user-1"}, *callers)
}

// serveOwnMachine runs a daemon's app layer and stream proxy on dir's socket, with no
// connection to any machine, and returns who its own-machine sessions were opened as.
func serveOwnMachine(t *testing.T, dir string) *[]string {
	t.Helper()
	callers, _ := serveOwnMachineClients(t, dir)
	return callers
}

// serveOwnMachineClients is serveOwnMachine, also returning the daemon's client sessions.
func serveOwnMachineClients(t *testing.T, dir string) (*[]string, *userd.ClientSessions) {
	t.Helper()
	router, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "deskconn.sock"))
	require.NoError(t, err)
	t.Cleanup(router.Close)
	t.Cleanup(func() { _ = listener.Close(); _ = session.Close() })
	backend := enabledDeskconn(t.TempDir())
	require.NoError(t, backend.Register(session))
	t.Cleanup(func() { backend.CloseStreams() })

	clients := userd.NewClientSessions() // never connected to any machine
	callers := new([]string)
	clients.ServeOwnMachine(func(authID, authRole string) (*xconn.Session, error) {
		*callers = append(*callers, authID)
		base, err := xconn.ConnectInMemoryBase(router, common.LocalRealm, authID, authRole,
			&serializers.MsgPackSerializer{}, 16)
		if err != nil {
			return nil, err
		}
		return xconn.NewSession(base, base.Serializer())
	})
	for uri, handler := range map[string]xconn.InvocationHandler{
		common.ProcedureProxyStream: userd.ProxyStreamHandler(clients, dir),
		common.ProcedureProxyFileOp: userd.ProxyFileOpHandler(clients, dir),
		common.ProcedureProxyCat:    userd.ProxyCatHandler(clients, dir),
	} {
		require.NoError(t, session.Register(uri, handler).SendContext(t.Context()).Err)
	}

	return callers, clients
}
