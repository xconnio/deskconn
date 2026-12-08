package deskconn_test

import (
	"os"
	"path/filepath"
	"testing"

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

// serveOwnMachine runs a daemon's app layer and stream proxy on dir's socket, with no
// connection to any machine, and returns who its own-machine sessions were opened as.
func serveOwnMachine(t *testing.T, dir string) *[]string {
	t.Helper()
	router, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "deskconn.sock"))
	require.NoError(t, err)
	t.Cleanup(router.Close)
	t.Cleanup(func() { _ = listener.Close(); _ = session.Close() })
	backend := userd.NewDeskconn(false, t.TempDir())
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
	registration := session.Register(common.ProcedureProxyStream, userd.ProxyStreamHandler(clients, dir))
	require.NoError(t, registration.SendContext(t.Context()).Err)

	return callers
}
