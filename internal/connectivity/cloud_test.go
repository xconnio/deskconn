package connectivity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	app "github.com/xconnio/deskconn/internal/connectivity"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
)

const (
	deviceRealm = "device"
	userAuthID  = "alice"

	machineAuthID = "edge"
	machineID     = "machine"
	hubName       = "localhost"
	procedureKeys = "keys"
	topicChanged  = "changed"
	appPrefix     = "com.deskconn."
	roleMember    = "member"
	// unreachableSTUN keeps direct connections to host candidates.
	unreachableSTUN = "stun:127.0.0.1:9"
)

// accessList is the cloud's list of who may connect to the machine, as it serves it in the
// machine's realm: key expiries in Unix milliseconds.
type accessList struct {
	mu         sync.Mutex
	principals []app.CryptosignPrincipal
	service    *api.Session
}

// serveAccess registers the list in the machine's realm, with principals on it.
func serveAccess(ctx context.Context, t *testing.T, router *api.Router,
	principals ...app.CryptosignPrincipal) *accessList {
	t.Helper()
	service, err := api.ConnectInMemory(router, deviceRealm)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	list := &accessList{principals: principals, service: service}
	require.NoError(t, service.Register(procedureKeys, func(context.Context, *api.Invocation) *api.Result {
		list.mu.Lock()
		data, err := json.Marshal(list.principals)
		list.mu.Unlock()
		var listed []any
		if err == nil {
			err = json.Unmarshal(data, &listed)
		}
		if err != nil {
			return &api.Result{Err: err}
		}
		return api.NewResult(listed)
	}).SendContext(ctx).Err)
	return list
}

// set replaces the list and tells the machine it changed.
func (l *accessList) set(ctx context.Context, t *testing.T, principals ...app.CryptosignPrincipal) {
	t.Helper()
	l.mu.Lock()
	l.principals = principals
	l.mu.Unlock()
	require.NoError(t, l.service.Publish(topicChanged).Acknowledge(true).SendContext(ctx).Err)
}

type cloudPolicy struct{}

func (cloudPolicy) Methods() []auth.Method { return []auth.Method{auth.MethodCryptoSign} }

func (cloudPolicy) Authenticate(request auth.Request) (auth.Response, error) {
	return auth.NewResponse(request.AuthID(), "trusted", 0)
}

func TestCloudAttachmentLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cloudRouter, err := api.NewRouter(nil)
	require.NoError(t, err)
	defer cloudRouter.Close()
	require.NoError(t, cloudRouter.AddRealm(deviceRealm, &api.RealmConfig{AutoDiscloseCaller: true, Meta: true}))
	listener, err := api.NewServer(cloudRouter, cloudPolicy{}, nil).ListenQUIC(ctx, "127.0.0.1:0", nil)
	require.NoError(t, err)
	defer listener.Close()
	keyExpiry := time.Now().Add(time.Hour).Unix()
	alice := app.CryptosignPrincipal{AuthID: userAuthID, AuthorizedKeys: []string{"key1"}, AuthRole: "owner",
		KeyExpiresAt: map[string]int64{"key1": keyExpiry * 1000}}
	carol := app.CryptosignPrincipal{AuthID: keptUser, AuthorizedKeys: []string{"key3"}, AuthRole: roleMember}
	access := serveAccess(ctx, t, cloudRouter, alice, carol)
	local, socket, localSession, err := app.StartAppLayer("local", filepath.Join(t.TempDir(), "app.sock"))
	require.NoError(t, err)
	defer local.Close()
	defer socket.Close()
	defer localSession.Close()
	require.NoError(t, localSession.Register("com.deskconn.echo", func(_ context.Context,
		inv *api.Invocation) *api.Result {
		return api.NewResult(inv.Args()...)
	}).SendContext(ctx).Err)
	bobPublic, bobPrivate, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	require.NoError(t, localSession.Register("com.deskconn.stream", func(context.Context, *api.Invocation) *api.Result {
		endpoint, worker := net.Pipe()
		go func() {
			defer worker.Close()
			request := make([]byte, 7)
			if _, err := io.ReadFull(worker, request); err == nil && string(request) == "request" {
				_, _ = worker.Write([]byte("answer"))
			}
		}()
		return api.NewResult(nil, api.DuplexStream(endpoint))
	}).SendContext(ctx).Err)
	backendResults := make(chan error, 4)
	connectionIDs := make(chan string, 2)
	directory := t.TempDir()
	public, private, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	credentials := app.Credentials{Realm: deviceRealm, AuthID: machineAuthID, PublicKey: public, PrivateKey: private}
	data, err := json.Marshal(credentials)
	require.NoError(t, err)
	credentialsPath := filepath.Join(directory, "credentials.json")
	require.NoError(t, os.WriteFile(credentialsPath, data, 0600))
	principalsPath := filepath.Join(directory, "principals.json")
	runContext, stop := context.WithCancel(ctx)
	defer stop()
	finished := make(chan error, 1)
	missingRealm := make(chan struct{}, 2)
	config := &app.CloudConfig{
		OnError: func(err error) {
			t.Logf("cloud retry: %v", err)
			if strings.Contains(err.Error(), "wamp.error.no_such_realm") {
				select {
				case missingRealm <- struct{}{}:
				default:
				}
			}
		},
		Address: listener.Address, TLSConfig: &tls.Config{ServerName: hubName, MinVersion: tls.VersionTLS13},
		RootCertificates: [][]byte{listener.Certificate}, MachineID: machineID,
		CredentialsFile: credentialsPath, PrincipalsFile: principalsPath,
		ProcedureListKeys: procedureKeys, TopicAccessChanged: topicChanged,
		ICEServers:    []api.WebRTCICEServer{{URLs: []string{unreachableSTUN}}},
		RetryInterval: 10 * time.Millisecond,
	}
	go func() {
		application := &app.App{Session: localSession, Prefixes: []string{appPrefix},
			DatagramChannel: func(connectionID string, channel *api.WebRTCDataChannel) {
				connectionIDs <- connectionID
				if channel.Label() == "vpn-data" {
					return
				}
				channel.OnMessage(func(message api.WebRTCDataChannelMessage) {
					if !message.IsString || string(message.Data) != "hello" {
						backendResults <- fmt.Errorf("datagram payload changed")
						return
					}
					backendResults <- channel.SendText("answer")
				})
			}}
		finished <- app.Run(runContext, application, config)
	}()
	accepted, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	defer accepted.Close()
	require.Eventually(t, func() bool {
		principals, err := app.ReadPrincipalsFromFile(principalsPath)
		return err == nil && len(principals) == 2 && principals[0].AuthID == userAuthID &&
			principals[0].KeyExpiresAt["key1"] == keyExpiry
	}, 3*time.Second, time.Millisecond)
	caller, err := api.ConnectInMemory(cloudRouter, deviceRealm)
	require.NoError(t, err)
	defer caller.Close()
	require.Eventually(t, func() bool {
		reply := caller.Call("com.deskconn.echo").Arg("cloud to app").SendContext(ctx)
		return reply.Err == nil && reply.ArgStringOr(0, "") == "cloud to app"
	}, 3*time.Second, time.Millisecond)
	bob := app.CryptosignPrincipal{AuthID: "bob", AuthorizedKeys: []string{bobPublic}, AuthRole: roleMember}
	access.set(ctx, t, alice, bob, carol)
	require.Eventually(t, func() bool {
		principals, err := app.ReadPrincipalsFromFile(principalsPath)
		return err == nil && len(principals) == 3
	}, time.Second, time.Millisecond)
	checkStream := func(session *api.Session) {
		reply := session.Call("com.deskconn.stream").SendContext(ctx)
		require.NoError(t, reply.Err)
		stream, err := reply.ArgStream(1)
		require.NoError(t, err)
		defer stream.Close()
		_, err = stream.Write([]byte("request"))
		require.NoError(t, err)
		body, err := io.ReadAll(stream)
		require.NoError(t, err)
		require.Equal(t, "answer", string(body))
	}
	checkStream(caller)
	bobAuthenticator, err := auth.NewCryptoSignAuthenticator("bob", bobPrivate, nil)
	require.NoError(t, err)
	directConfig := &api.WebRTCClientConfig{
		Session: caller, Realm: deviceRealm, Authenticator: bobAuthenticator, Serializer: api.MsgPackSerializerSpec,
		ProcedureWebRTCOffer:     app.ProcedureWebRTCOffer,
		TopicAnswererOnCandidate: app.TopicAnswererOnCandidate,
		TopicOffererOnCandidate:  app.TopicOffererOnCandidate,
	}
	direct, err := api.ConnectWebRTCContext(ctx, directConfig)
	require.NoError(t, err)
	require.NoError(t, direct.Call("com.deskconn.echo").Arg("direct").SendContext(ctx).Err)
	checkStream(direct.Session)
	channel, err := direct.OpenChannel("vpn-control", nil)
	require.NoError(t, err)
	ordered, retries := false, uint16(0)
	dataChannel, err := direct.OpenChannel("vpn-data", &api.WebRTCDataChannelInit{
		Ordered: &ordered, MaxRetransmits: &retries,
	})
	require.NoError(t, err)
	defer dataChannel.Close()
	var ids []string
	for range 2 {
		select {
		case id := <-connectionIDs:
			require.NotEmpty(t, id)
			ids = append(ids, id)
		case <-ctx.Done():
			t.Fatal("WebRTC provider did not dispatch both VPN channels")
		}
	}
	require.Equal(t, ids[0], ids[1])
	require.NoError(t, dataChannel.Close())
	require.NoError(t, channel.SendText("hello"))
	packet, err := channel.ReadDataPacketContext(ctx)
	require.NoError(t, err)
	require.True(t, packet.IsString)
	require.Equal(t, "answer", string(packet.Data))
	require.NoError(t, channel.Close())
	select {
	case err := <-backendResults:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("WebRTC relay did not finish")
	}
	require.NoError(t, direct.Close())
	require.NoError(t, direct.Connection().Close())
	// A direct session doesn't go through the Hub, so it must outlive the device's Hub
	// connection, e.g. when the Hub restarts.
	survivor, err := api.ConnectWebRTCContext(ctx, directConfig)
	require.NoError(t, err)
	defer func() {
		_ = survivor.Close()
		_ = survivor.Connection().Close()
	}()
	require.NoError(t, survivor.Call("com.deskconn.echo").Arg("direct").SendContext(ctx).Err)

	// A client of XConn's managed path reaches the device directly too, as it advertises with
	// Expose, and gets the same procedures and streams there.
	tlsConfig := &tls.Config{ServerName: hubName, MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool()}
	certificate, err := x509.ParseCertificate(listener.Certificate)
	require.NoError(t, err)
	tlsConfig.RootCAs.AddCert(certificate)
	connection, err := api.DialQUICWithTLS(ctx, listener.Address, tlsConfig)
	require.NoError(t, err)
	defer connection.Close()
	managed, err := connection.OpenSession(ctx, deviceRealm, &api.Client{
		Authenticator: bobAuthenticator, SerializerSpec: api.MsgPackSerializerSpec,
		Direct: &api.DirectConfig{ICEServers: []api.WebRTCICEServer{}},
	})
	require.NoError(t, err)
	defer managed.Close()
	require.Eventually(t, func() bool { return managed.Path() == api.PathDirect }, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, managed.Call("com.deskconn.echo").Arg("managed").SendContext(ctx).Err)
	checkStream(managed)
	require.NoError(t, managed.Close())
	// One that stays on its direct path while the Hub goes away, below.
	survivorConnection, err := api.DialQUICWithTLS(ctx, listener.Address, tlsConfig)
	require.NoError(t, err)
	defer survivorConnection.Close()
	managedSurvivor, err := survivorConnection.OpenSession(ctx, deviceRealm, &api.Client{
		Authenticator: bobAuthenticator, SerializerSpec: api.MsgPackSerializerSpec,
		Direct: &api.DirectConfig{ICEServers: []api.WebRTCICEServer{}},
	})
	require.NoError(t, err)
	defer managedSurvivor.Close()
	require.Eventually(t, func() bool { return managedSurvivor.Path() == api.PathDirect },
		10*time.Second, 10*time.Millisecond)
	davePublic, davePrivate, err := auth.GenerateCryptoSignKeyPair()
	require.NoError(t, err)
	expired := time.Now().Add(-time.Minute).Unix()
	daveListed := app.CryptosignPrincipal{AuthID: "dave", AuthorizedKeys: []string{davePublic}, AuthRole: roleMember,
		KeyExpiresAt: map[string]int64{davePublic: expired * 1000}}
	access.set(ctx, t, alice, bob, carol, daveListed)
	require.Eventually(t, func() bool {
		principals, err := app.ReadPrincipalsFromFile(principalsPath)
		return err == nil && len(principals) == 4 && principals[3].KeyExpiresAt[davePublic] == expired
	}, time.Second, time.Millisecond)
	daveAuthenticator, err := auth.NewCryptoSignAuthenticator("dave", davePrivate, nil)
	require.NoError(t, err)
	daveConfig := *directConfig
	daveConfig.Authenticator = daveAuthenticator
	dave, err := api.ConnectWebRTCContext(ctx, &daveConfig)
	if dave != nil {
		_ = dave.Close()
		_ = dave.Connection().Close()
	}
	// The peer can close the channel before the authentication error reaches the client.
	const rejectedSession = `authentication|^xconn: failed to read: channel closed$`
	require.Nil(t, dave, "an expired key must not open a direct session")
	require.Error(t, err)
	require.Regexp(t, rejectedSession, err.Error())
	bob.AuthorizedKeys = nil
	access.set(ctx, t, alice, bob, carol)
	require.Eventually(t, func() bool {
		principals, err := app.ReadPrincipalsFromFile(principalsPath)
		return err == nil && len(principals) == 3 && principals[1].AuthID == "bob" &&
			len(principals[1].AuthorizedKeys) == 0
	}, time.Second, time.Millisecond)
	revoked, err := api.ConnectWebRTCContext(ctx, directConfig)
	if revoked != nil {
		_ = revoked.Close()
		_ = revoked.Connection().Close()
	}
	require.Nil(t, revoked, "a removed key must not open a new direct session")
	require.Error(t, err)
	require.Regexp(t, rejectedSession, err.Error())
	// The Hub goes away, as when it restarts: the device's and the client's connections to it end.
	require.NoError(t, accepted.Close())
	require.NoError(t, survivorConnection.Close())
	reconnected, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	defer reconnected.Close()
	require.Eventually(t, func() bool {
		reply := caller.Call("com.deskconn.echo").Arg("reconnected").SendContext(ctx)
		return reply.Err == nil && reply.ArgStringOr(0, "") == "reconnected"
	}, 3*time.Second, time.Millisecond)
	survived := survivor.Call("com.deskconn.echo").Arg("after hub restart").SendContext(ctx)
	require.NoError(t, survived.Err, "a direct session must survive the Hub connection dropping")
	require.Equal(t, "after hub restart", survived.ArgStringOr(0, ""))
	require.True(t, managedSurvivor.Connected(), "a managed session lives on on its direct path")
	require.Equal(t, api.PathDirect, managedSurvivor.Path())
	survived = managedSurvivor.Call("com.deskconn.echo").Arg("managed after hub restart").SendContext(ctx)
	require.NoError(t, survived.Err, "a managed session's direct path must survive the Hub going away")
	require.Equal(t, "managed after hub restart", survived.ArgStringOr(0, ""))
	checkStream(managedSurvivor)
	// desk detach removes the credentials, and the router ends the machine's session: it waits to
	// be attached again.
	require.NoError(t, os.Remove(credentialsPath))
	require.NoError(t, reconnected.Close())
	_, err = os.Stat(principalsPath)
	require.NoError(t, err)
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, os.WriteFile(credentialsPath, data, 0600))
	reattached, _, err := listener.AcceptConnection(ctx)
	require.NoError(t, err)
	defer reattached.Close()
	require.Eventually(t, func() bool {
		reply := caller.Call("com.deskconn.echo").Arg("reattached").SendContext(ctx)
		return reply.Err == nil && reply.ArgStringOr(0, "") == "reattached"
	}, 3*time.Second, time.Millisecond)
	cloudRouter.RemoveRealm(deviceRealm)
	for range 2 {
		select {
		case <-missingRealm:
		case <-ctx.Done():
			t.Fatal("edge did not retry while its realm was missing")
		}
	}
	savedCredentials, err := os.ReadFile(credentialsPath)
	require.NoError(t, err)
	require.Equal(t, data, savedCredentials)
	stop()
	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("cloud runtime failed to stop")
	}
}

func TestCloudReconnectStopsDuringRetryDelay(t *testing.T) {
	for _, retry := range []time.Duration{10 * time.Millisecond, 30 * time.Second} {
		t.Run(retry.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			router, err := api.NewRouter(nil)

			require.NoError(t, err)
			defer router.Close()

			require.NoError(t, router.AddRealm("local", &api.RealmConfig{}))
			session, err := api.ConnectInMemory(router, "local")

			require.NoError(t, err)
			defer session.Close()
			directory := t.TempDir()
			credentialsPath := filepath.Join(directory, "credentials.json")
			credentials, err := json.Marshal(app.Credentials{
				Realm: deviceRealm, AuthID: machineAuthID, PrivateKey: "unused",
			})

			require.NoError(t, err)

			require.NoError(t, os.WriteFile(credentialsPath, credentials, 0600))
			failures := make(chan error, 16)
			finished := make(chan error, 1)
			go func() {
				finished <- app.Run(ctx, &app.App{Session: session, Prefixes: []string{appPrefix}}, &app.CloudConfig{
					Address: "127.0.0.1:1", MachineID: machineID,
					CredentialsFile: credentialsPath, PrincipalsFile: filepath.Join(directory, "principals.json"),
					ProcedureListKeys: procedureKeys, RootCertificates: [][]byte{[]byte("invalid certificate")},
					RetryInterval: retry, OnError: func(err error) { failures <- err },
				})
			}()
			attempts := 1
			if retry < time.Second {
				attempts = 2
			}
			for range attempts {
				select {
				case err := <-failures:
					require.ErrorContains(t, err, "x509")
				case <-ctx.Done():
					t.Fatal("cloud attempt did not report its initialization failure")
				}
			}
			cancel()
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(time.Second):
				t.Fatal("cloud reconnect did not stop during its retry delay")
			}
			_, err = os.Stat(credentialsPath)

			require.NoError(t, err, "connection failures must not detach the device")
		})
	}
}
