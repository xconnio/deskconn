package deskconn_test

import (
	"bytes"
	"context"
	"errors"
	"io"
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
)

func listenQUIC(t *testing.T, router *xconn.Router, authenticator auth.ServerAuthenticator) (string, string) {
	t.Helper()
	directory := t.TempDir()
	cert, err := common.LoadOrCreateCertificate(filepath.Join(directory, "cert.pem"), filepath.Join(directory, "key.pem"))
	require.NoError(t, err)
	server := xconn.NewServer(router, authenticator, nil)
	t.Cleanup(func() { _ = server.Close() })
	listener, err := server.ListenQUIC(t.Context(), "127.0.0.1:0", &cert)
	require.NoError(t, err)
	return "quic://" + listener.Address, common.CertificateFingerprint(cert)
}

const streamProxyTestRealm = "io.xconn.test"

type anyKeyAuthenticator struct{}

func (anyKeyAuthenticator) Methods() []auth.Method { return []auth.Method{auth.MethodCryptoSign} }

func (anyKeyAuthenticator) Authenticate(request auth.Request) (auth.Response, error) {
	if r, ok := request.(*auth.RequestCryptoSign); ok {
		return auth.NewResponse(r.AuthID(), "owner", 0)
	}
	return nil, errors.New("cryptosign only")
}

// addOwnerRealm adds realm to router, its owner role allowed to call any procedure.
func addOwnerRealm(t *testing.T, router *xconn.Router, realm string) {
	t.Helper()
	require.NoError(t, router.AddRealm(realm, &xconn.RealmConfig{Roles: []xconn.RealmRole{{
		Name: "owner", Permissions: []xconn.Permission{{URI: "", MatchPolicy: "prefix", AllowCall: true}},
	}}}))
}

func startStreamProxy(t *testing.T) (string, *userd.ClientSessions) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rpcproxy")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	router, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	addOwnerRealm(t, router, streamProxyTestRealm)
	host, err := xconn.ConnectInMemory(router, streamProxyTestRealm)
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Close() })
	backend := userd.NewDeskconn(false, t.TempDir())
	require.NoError(t, backend.Register(host))
	t.Cleanup(func() { backend.CloseStreams() })
	machineURL, certHash := listenQUIC(t, router, anyKeyAuthenticator{})
	_, key, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	authenticator, err := auth.NewCryptoSignAuthenticator("client", key, nil)
	require.NoError(t, err)
	connection, err := xconnd.ConnectStandalone(t.Context(), machineURL, certHash, streamProxyTestRealm, authenticator)
	require.NoError(t, err)
	clients := userd.NewClientSessions()
	lifetime, cancel := context.WithCancel(t.Context())
	clients.StoreMachineSession(streamProxyTestRealm, connection.Session, connection, lifetime, cancel)
	t.Cleanup(clients.DisconnectAll)
	local, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "deskconn.sock"))
	require.NoError(t, err)
	t.Cleanup(local.Close)
	t.Cleanup(func() { _ = listener.Close(); _ = session.Close() })
	registration := session.Register(common.ProcedureProxyStream, userd.ProxyStreamHandler(clients, dir))
	require.NoError(t, registration.SendContext(t.Context()).Err)
	registration = session.Register(common.ProcedureProxyUpload, userd.ProxyUploadHandler(clients, dir))
	require.NoError(t, registration.SendContext(t.Context()).Err)
	return dir, clients
}

func TestDaemonStreamsTransferFiles(t *testing.T) {
	cfgDirectory, _ := startStreamProxy(t)

	daemon, err := deskconn.DialDaemonStreams(context.Background(), streamProxyTestRealm, cfgDirectory)
	require.NoError(t, err)
	require.False(t, daemon.P2P(), "a QUIC-only persistent connection must be reported as such")

	content := make([]byte, 3*1024*1024+123)
	for i := range content {
		content[i] = byte(i)
	}
	src := filepath.Join(t.TempDir(), "src.bin")
	require.NoError(t, os.WriteFile(src, content, 0600))

	uploaded := filepath.Join(t.TempDir(), "uploaded.bin")
	require.NoError(t, deskconn.UploadFiles(daemon, src, uploaded, false, 0, nil))
	got, err := os.ReadFile(uploaded)
	require.NoError(t, err)
	require.Equal(t, content, got)

	downloaded := filepath.Join(t.TempDir(), "downloaded.bin")
	require.NoError(t, deskconn.DownloadFiles(daemon, uploaded, downloaded, false, 0, nil))
	got, err = os.ReadFile(downloaded)
	require.NoError(t, err)
	require.Equal(t, content, got)
}

func TestDaemonUploadsLocalFileByPath(t *testing.T) {
	directory, _ := startStreamProxy(t)
	source := filepath.Join(t.TempDir(), "source.bin")
	content := bytes.Repeat([]byte("deskconn"), 500_000)
	require.NoError(t, os.WriteFile(source, content, 0600))
	destination := filepath.Join(t.TempDir(), "uploaded.bin")

	var progress bytes.Buffer
	require.NoError(t, deskconn.UploadViaDaemon(directory, streamProxyTestRealm, source, destination, 2,
		&progress))
	require.Contains(t, progress.String(), "source.bin")
	uploaded, err := os.ReadFile(destination)
	require.NoError(t, err)
	require.Equal(t, content, uploaded)
}

func TestDaemonStreamsReusesPersistentConnection(t *testing.T) {
	cfgDirectory, clientSessions := startStreamProxy(t)
	before := clientSessions.MachineSessions()

	daemon, err := deskconn.DialDaemonStreams(context.Background(), streamProxyTestRealm, cfgDirectory)
	require.NoError(t, err)
	src := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(src, []byte("hello"), 0600))
	require.NoError(t, deskconn.UploadFiles(daemon, src, filepath.Join(t.TempDir(), "b.txt"), false, 0, nil))

	require.Equal(t, before, clientSessions.MachineSessions(), "the proxy must not replace the persistent connection")
}

func TestDaemonStreamProxyRejectsNonStreamProcedures(t *testing.T) {
	directory, _ := startStreamProxy(t)
	daemon, err := deskconn.DialDaemonStreams(t.Context(), streamProxyTestRealm, directory)
	require.NoError(t, err)
	defer daemon.Close()
	result := daemon.Call(common.ProcedureKeyExchange).SendContext(t.Context())
	var application *xconn.Error
	require.ErrorAs(t, result.Err, &application)
	require.Equal(t, common.ErrNotAuthorized, application.URI)
}

func TestDaemonStreamsDaemonNotRunning(t *testing.T) {
	_, err := deskconn.DialDaemonStreams(context.Background(), streamProxyTestRealm, t.TempDir())
	require.ErrorIs(t, err, xconnd.ErrDaemonUnavailable)
}

// Without the daemon, a machine of the account isn't reached on a connection of the CLI's own.
func TestStreamClientsNeedDaemon(t *testing.T) {
	directory := t.TempDir()
	require.ErrorIs(t, deskconn.RunLogs(t.Context(), "", streamProxyTestRealm, directory, "", false, 0, "",
		io.Discard), xconnd.ErrDaemonUnavailable)
	require.ErrorIs(t, deskconn.RunPortForward(t.Context(), "", streamProxyTestRealm, directory, "80", "0"),
		xconnd.ErrDaemonUnavailable)
	require.ErrorIs(t, deskconn.RunPortReverse(t.Context(), "", streamProxyTestRealm, directory, "80", "0"),
		xconnd.ErrDaemonUnavailable)
	require.ErrorIs(t, deskconn.TransferFiles(directory, streamProxyTestRealm,
		func(common.StreamSession) error { return nil }), xconnd.ErrDaemonUnavailable)
	require.ErrorIs(t, deskconn.UploadViaDaemon(directory, streamProxyTestRealm, "a", "b", 0, nil),
		xconnd.ErrDaemonUnavailable)
}

func TestShellReportsMissingProcedure(t *testing.T) {
	directory, err := os.MkdirTemp("", "rpcproxy")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	_, key, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, "id_ed25519"), []byte(key+" client"), 0600))
	router, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(directory, "deskconn.sock"))
	require.NoError(t, err)
	t.Cleanup(router.Close)
	t.Cleanup(func() { _ = listener.Close(); _ = session.Close() })

	err = deskconn.RunShell(t.Context(), "", streamProxyTestRealm, directory)
	require.ErrorContains(t, err, `probe local daemon RPC local.deskconn.proxy.stream for realm "io.xconn.test"`)
	var connection *deskconn.ConnectionError
	require.ErrorAs(t, err, &connection)
	var application *xconn.Error
	require.ErrorAs(t, err, &application)
	require.Equal(t, common.ErrNoSuchProcedure, application.URI)

	proxy := func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
		if inv.ArgStringOr(1, "") == "" {
			return xconn.NewResult(false)
		}
		return xconn.NewResultError(common.ErrNoSuchProcedure)
	}
	require.NoError(t, session.Register(common.ProcedureProxyStream, proxy).SendContext(t.Context()).Err)

	err = deskconn.RunShell(t.Context(), "", streamProxyTestRealm, directory)
	require.ErrorContains(t, err,
		`open shell RPC com.deskconn.shell.stream for realm "io.xconn.test" via local daemon`)
	require.ErrorAs(t, err, &connection)
	require.ErrorAs(t, err, &application)
	require.Equal(t, common.ErrNoSuchProcedure, application.URI)
}
