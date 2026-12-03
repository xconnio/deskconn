package connectivity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	app "github.com/xconnio/deskconn/internal/connectivity"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

const (
	revokedUser  = "bob"
	revokedOwned = "bob-machine"
	keptUser     = "carol"
)

// holdStream opens a stream that echoes what it's sent until either end closes it, like a shell.
func holdStream(ctx context.Context, t *testing.T, session *api.Session) io.ReadWriteCloser {
	t.Helper()
	reply := session.Call("com.deskconn.hold").SendContext(ctx)
	require.NoError(t, reply.Err)
	stream, err := reply.ArgStream(1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stream.Close() })
	requireEcho(t, stream)
	return stream
}

func requireEcho(t *testing.T, stream io.ReadWriter) {
	t.Helper()
	_, err := stream.Write([]byte("ping"))
	require.NoError(t, err)
	answer := make([]byte, 4)
	_, err = io.ReadFull(stream, answer)
	require.NoError(t, err)
	require.Equal(t, "ping", string(answer))
}

// requireEnds fails unless stream ends soon.
func requireEnds(t *testing.T, stream io.Reader, what string) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(io.Discard, stream)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s stays open", what)
	}
}

// Revoking a user's access ends what they have open, over the Hub and directly, and refuses
// whatever they send over a connection opened before; other users are left alone.
func TestRevokedUserIsCutOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cloudRouter, err := api.NewRouter(nil)
	require.NoError(t, err)
	defer cloudRouter.Close()
	// A share's downloaders may call into the machine, as the Hub lets them.
	guests := []api.RealmRole{{Name: common.RoleShareGuest, Permissions: []api.Permission{
		{URI: "com.deskconn.", MatchPolicy: "prefix", AllowCall: true, DiscloseCaller: true}}}}
	for _, realm := range []string{deviceRealm, cloudRealm} {
		require.NoError(t, cloudRouter.AddRealm(realm, &api.RealmConfig{AutoDiscloseCaller: true, Meta: true,
			Roles: guests}))
	}
	listener, err := api.NewServer(cloudRouter, cloudPolicy{}, nil).ListenQUIC(ctx, "127.0.0.1:0", nil)
	require.NoError(t, err)
	defer listener.Close()
	service, err := api.ConnectInMemory(cloudRouter, cloudRealm)
	require.NoError(t, err)
	defer service.Close()
	bobPublic, bobPrivate, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	require.NoError(t, service.Register(procedureKeys, func(context.Context, *api.Invocation) *api.Result {
		return api.NewResult([]any{map[string]any{
			"authid": revokedUser, "authorized_keys": []any{bobPublic}, "authrole": roleMember,
		}})
	}).SendContext(ctx).Err)

	directory := t.TempDir()
	access, err := app.OpenAccess(filepath.Join(directory, "revoked-access.json"))
	require.NoError(t, err)
	local, socket, localSession, err := app.StartAppLayer("local", filepath.Join(directory, "app.sock"))
	require.NoError(t, err)
	defer local.Close()
	defer socket.Close()
	defer localSession.Close()
	require.NoError(t, localSession.Register("com.deskconn.echo", func(_ context.Context,
		inv *api.Invocation) *api.Result {
		return api.NewResult(inv.Args()...)
	}).SendContext(ctx).Err)
	require.NoError(t, localSession.Register(common.ProcedureShareOpen, func(context.Context,
		*api.Invocation) *api.Result {
		return api.NewResult("opened")
	}).SendContext(ctx).Err)
	require.NoError(t, localSession.Register("com.deskconn.hold", func(context.Context, *api.Invocation) *api.Result {
		endpoint, worker := net.Pipe()
		go func() {
			defer worker.Close()
			_, _ = io.Copy(worker, worker)
		}()
		return api.NewResult(nil, api.DuplexStream(endpoint))
	}).SendContext(ctx).Err)

	public, private, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	data, err := json.Marshal(app.Credentials{Realm: deviceRealm, AuthID: machineAuthID, PublicKey: public,
		PrivateKey: private})
	require.NoError(t, err)
	credentialsPath := filepath.Join(directory, "credentials.json")
	require.NoError(t, os.WriteFile(credentialsPath, data, 0600))
	principalsPath := filepath.Join(directory, "principals.json")
	config := &app.CloudConfig{
		Address: listener.Address, TLSConfig: &tls.Config{ServerName: hubName, MinVersion: tls.VersionTLS13},
		RootCertificates: [][]byte{listener.Certificate}, Realm: cloudRealm, MachineID: machineID,
		CredentialsFile: credentialsPath, PrincipalsFile: principalsPath,
		ProcedureListKeys: procedureKeys, TopicAccessRevokedFormat: "revoke.%s",
		ICEServers:    []api.WebRTCICEServer{{URLs: []string{unreachableSTUN}}},
		RetryInterval: 10 * time.Millisecond,
	}
	runContext, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		// Each caller gets its own app session as itself, as the daemon does.
		application := &app.App{Session: localSession, Prefixes: []string{appPrefix}, Access: access,
			NewSession: func(authID, authRole string) (*api.Session, error) {
				base, err := api.ConnectInMemoryBase(local, "local", authID, authRole, &serializers.CBORSerializer{}, 16)
				if err != nil {
					return nil, err
				}
				return api.NewSession(base, base.Serializer())
			}}
		_ = app.Run(runContext, application, config)
	}()
	accepted, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	defer accepted.Close()
	require.Eventually(t, func() bool {
		principals, err := app.ReadPrincipalsFromFile(principalsPath)
		return err == nil && len(principals) == 1 && principals[0].AuthID == revokedUser
	}, 5*time.Second, time.Millisecond)

	// Callers through the Hub: Bob, and Carol, who keeps her access.
	routed := func(authID string) *api.Session {
		base, err := api.ConnectInMemoryBase(cloudRouter, deviceRealm, authID, "trusted", &serializers.CBORSerializer{}, 16)
		require.NoError(t, err)
		session, err := api.NewSession(base, base.Serializer())
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		require.Eventually(t, func() bool {
			return session.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err == nil
		}, 5*time.Second, time.Millisecond)
		return session
	}
	bobRouted := routed(revokedUser)
	carol := routed(keptUser)
	bobRoutedStream := holdStream(ctx, t, bobRouted)
	carolStream := holdStream(ctx, t, carol)

	// Bob directly too, over the path the machine advertises.
	tlsConfig := &tls.Config{ServerName: hubName, MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool()}
	certificate, err := x509.ParseCertificate(listener.Certificate)
	require.NoError(t, err)
	tlsConfig.RootCAs.AddCert(certificate)
	bobAuthenticator, err := auth.NewCryptoSignAuthenticator(revokedUser, bobPrivate, nil)
	require.NoError(t, err)
	connectDirect := func() (*api.Session, error) {
		connection, err := api.DialQUICWithTLS(ctx, listener.Address, tlsConfig)
		require.NoError(t, err)
		t.Cleanup(func() { _ = connection.Close() })
		return connection.OpenSession(ctx, deviceRealm, &api.Client{
			Authenticator: bobAuthenticator, SerializerSpec: api.CBORSerializerSpec,
			Direct: &api.DirectConfig{ICEServers: []api.WebRTCICEServer{}},
		})
	}
	bobDirect, err := connectDirect()
	require.NoError(t, err)
	t.Cleanup(func() { _ = bobDirect.Close() })
	require.Eventually(t, func() bool { return bobDirect.Path() == api.PathDirect }, 10*time.Second, 10*time.Millisecond)
	bobDirectStream := holdStream(ctx, t, bobDirect)

	// What follows a revocation, as ending Bob's terminals does, tells him why over his
	// sessions before they end.
	followed := make(chan error, 1)
	access.OnChange(func(func(string) bool) {
		time.Sleep(time.Second) // longer than the grace after it
		_, err := bobRoutedStream.Write([]byte("ping"))
		if err == nil {
			_, err = io.ReadFull(bobRoutedStream, make([]byte, 4))
		}
		followed <- err
	})
	require.NoError(t, service.Publish("revoke.machine").Args(revokedUser, revokedOwned).Acknowledge(true).
		SendContext(ctx).Err)
	select {
	case err := <-followed:
		require.NoError(t, err, "Bob's sessions outlast what follows the revocation")
	case <-time.After(5 * time.Second):
		t.Fatal("what follows the revocation isn't called")
	}

	requireEnds(t, bobRoutedStream, "Bob's stream through the Hub")
	requireEnds(t, bobDirectStream, "Bob's direct stream")
	require.Error(t, bobRouted.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err,
		"what Bob sends through the Hub, over his connection from before, is refused")
	require.Error(t, bobDirect.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err,
		"nor over his direct one, back on the Hub")
	// A new connection gets him nowhere either: this Hub lets anyone in, but the machine
	// neither lets him connect directly nor serves him.
	again, err := connectDirect()
	require.NoError(t, err)
	t.Cleanup(func() { _ = again.Close() })
	require.Error(t, again.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err)
	time.Sleep(time.Second)
	require.Equal(t, api.PathRouted, again.Path(), "Bob can't connect directly again")
	require.False(t, access.Allowed(revokedOwned), "nor can his own machine")

	requireEcho(t, carolStream)
	require.NoError(t, carol.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err)

	// A share sent to Bob still opens: the Hub lets him in as its downloader, and the share
	// service decides each download. That's all he can do, whatever the Hub lets through.
	base, err := api.ConnectInMemoryBase(cloudRouter, deviceRealm, revokedUser, common.RoleShareGuest,
		&serializers.CBORSerializer{}, 16)
	require.NoError(t, err)
	guest, err := api.NewSession(base, base.Serializer())
	require.NoError(t, err)
	t.Cleanup(func() { _ = guest.Close() })
	require.Eventually(t, func() bool {
		return guest.Call(common.ProcedureShareOpen).SendContext(ctx).Err == nil
	}, 5*time.Second, time.Millisecond)
	require.Error(t, guest.Call("com.deskconn.echo").Arg("hi").SendContext(ctx).Err)
}
