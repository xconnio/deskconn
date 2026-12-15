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

	app "github.com/xconnio/deskconn/internal/connectivity"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/protocol"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// Changing a user's role ends what they have open with the old one directly, and what they open
// next has the new one; other users are left alone. A change made while the machine was away
// applies as it reconnects. The router ends what they have open through it.
func TestRoleChangeAppliesToOpenAccess(t *testing.T) {
	const roleAdmin, roleOwner = "admin", "owner"
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cloudRouter, err := api.NewRouter(nil)
	require.NoError(t, err)
	defer cloudRouter.Close()
	// The machine's realm has the cloud's user roles, which may call what the machine serves.
	var userRoles []api.RealmRole
	for _, role := range []string{roleOwner, roleAdmin, roleMember} {
		userRoles = append(userRoles, api.RealmRole{Name: role, Permissions: []api.Permission{
			{URI: appPrefix, MatchPolicy: protocol.MatchPrefix, AllowCall: true},
		}})
	}
	require.NoError(t, cloudRouter.AddRealm(deviceRealm,
		&api.RealmConfig{AutoDiscloseCaller: true, Meta: true, Roles: userRoles}))
	listener, err := api.NewServer(cloudRouter, cloudPolicy{}, nil).ListenQUIC(ctx, "127.0.0.1:0", nil)
	require.NoError(t, err)
	defer listener.Close()
	bobPublic, bobPrivate, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	bobAs := func(role string) app.CryptosignPrincipal {
		return app.CryptosignPrincipal{AuthID: revokedUser, AuthorizedKeys: []string{bobPublic}, AuthRole: role}
	}
	accessList := serveAccess(ctx, t, cloudRouter, bobAs(roleAdmin))

	directory := t.TempDir()
	local, socket, localSession, err := app.StartAppLayer("local", filepath.Join(directory, "app.sock"))
	require.NoError(t, err)
	defer local.Close()
	defer socket.Close()
	defer localSession.Close()
	require.NoError(t, localSession.Register("com.deskconn.role", func(_ context.Context,
		inv *api.Invocation) *api.Result {
		return api.NewResult(inv.CallerAuthRole())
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
		RootCertificates: [][]byte{listener.Certificate}, MachineID: machineID,
		CredentialsFile: credentialsPath, PrincipalsFile: principalsPath,
		ProcedureListKeys: procedureKeys, TopicAccessChanged: topicChanged,
		ICEServers:    []api.WebRTCICEServer{{URLs: []string{unreachableSTUN}}},
		RetryInterval: 10 * time.Millisecond,
	}
	runContext, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		// Each caller gets its own app session as itself, as the daemon does.
		application := &app.App{Session: localSession, Prefixes: []string{appPrefix},
			NewSession: func(authID, authRole string) (*api.Session, error) {
				base, err := api.ConnectInMemoryBase(local, "local", authID, authRole, &serializers.MsgPackSerializer{}, 16)
				if err != nil {
					return nil, err
				}
				return api.NewSession(base, base.Serializer())
			}}
		_ = app.Run(runContext, application, config)
	}()
	accepted, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	listedWith := func(role string) func() bool {
		return func() bool {
			principals, err := app.ReadPrincipalsFromFile(principalsPath)
			return err == nil && len(principals) == 1 && principals[0].AuthRole == role
		}
	}
	require.Eventually(t, listedWith(roleAdmin), 5*time.Second, time.Millisecond)

	// Callers through the Hub: Bob, an admin, and Carol, a member the machine wasn't told of,
	// who is left alone.
	routed := func(authID, role string) *api.Session {
		base, err := api.ConnectInMemoryBase(cloudRouter, deviceRealm, authID, role, &serializers.MsgPackSerializer{}, 16)
		require.NoError(t, err)
		session, err := api.NewSession(base, base.Serializer())
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		require.Eventually(t, func() bool {
			return session.Call("com.deskconn.role").SendContext(ctx).Err == nil
		}, 5*time.Second, time.Millisecond)
		return session
	}
	roleOf := func(session *api.Session) string {
		t.Helper()
		var role string
		require.Eventually(t, func() bool {
			reply := session.Call("com.deskconn.role").SendContext(ctx)
			role = reply.ArgStringOr(0, "")
			return reply.Err == nil
		}, 5*time.Second, 10*time.Millisecond)
		return role
	}
	carol := routed(keptUser, roleMember)
	carolStream := holdStream(ctx, t, carol)

	// Bob directly too, with the role the machine has for him.
	tlsConfig := &tls.Config{ServerName: hubName, MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool()}
	certificate, err := x509.ParseCertificate(listener.Certificate)
	require.NoError(t, err)
	tlsConfig.RootCAs.AddCert(certificate)
	bobAuthenticator, err := auth.NewCryptoSignAuthenticator(revokedUser, bobPrivate, nil)
	require.NoError(t, err)
	connectDirect := func() *api.Session {
		connection, err := api.DialQUICWithTLS(ctx, listener.Address, tlsConfig)
		require.NoError(t, err)
		t.Cleanup(func() { _ = connection.Close() })
		session, err := connection.OpenSession(ctx, deviceRealm, &api.Client{
			Authenticator: bobAuthenticator, SerializerSpec: api.MsgPackSerializerSpec,
			Direct: &api.DirectConfig{ICEServers: []api.WebRTCICEServer{}},
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		require.Eventually(t, func() bool { return session.Path() == api.PathDirect }, 10*time.Second,
			10*time.Millisecond)
		return session
	}
	bobDirect := connectDirect()
	require.Equal(t, roleAdmin, roleOf(bobDirect))
	bobDirectStream := holdStream(ctx, t, bobDirect)

	accessList.set(ctx, t, bobAs(roleMember))
	requireEnds(t, bobDirectStream, "Bob's direct stream")
	require.Eventually(t, listedWith(roleMember), 5*time.Second, time.Millisecond, "the new role is kept")
	bobDirect = connectDirect()
	require.Equal(t, roleMember, roleOf(bobDirect))
	requireEcho(t, carolStream)
	require.Equal(t, roleMember, roleOf(carol))

	// A change made while the machine is away applies as it reconnects, which ends what Bob has
	// open directly too.
	bobDirectStream = holdStream(ctx, t, bobDirect)
	accessList.mu.Lock()
	accessList.principals = []app.CryptosignPrincipal{bobAs(roleOwner)}
	accessList.mu.Unlock()
	require.NoError(t, accepted.Close())
	reconnected, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	defer reconnected.Close()
	require.Eventually(t, listedWith(roleOwner), 5*time.Second, time.Millisecond)
	requireEnds(t, bobDirectStream, "Bob's direct stream with the role from before the reconnection")
	require.Equal(t, roleOwner, roleOf(connectDirect()))
}
