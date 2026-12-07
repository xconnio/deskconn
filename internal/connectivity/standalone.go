package connectivity

import (
	"context"
	"crypto/tls"
	"fmt"
	"sync"

	log "github.com/sirupsen/logrus"

	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
)

const WebTransportPath = "/wamp"

// StandaloneConfig serves an application without a cloud attachment, over QUIC (UDP), yamux
// (TCP, without TLS) and WebTransport (UDP), each where its address is set.
type StandaloneConfig struct {
	Authenticator       auth.ServerAuthenticator
	QUICAddress         string
	YamuxAddress        string
	WebTransportAddress string
	TLSConfig           *tls.Config
	// QUICCertificate and WebTransportCertificate, if set, are what that listener serves
	// instead of TLSConfig's certificate.
	QUICCertificate         *tls.Certificate
	WebTransportCertificate *tls.Certificate
	Realm                   string
	Keys                    []string
	Passwords               map[string]string
	ICEServers              []api.WebRTCICEServer
}

type standaloneAuthenticator struct {
	keys      map[string]bool
	passwords map[string]string
}

// NewStandaloneAuthenticator accepts configured public keys and WAMP-CRA users.
// Credentials are copied so callers cannot change the policy during authentication.
func NewStandaloneAuthenticator(
	keys []string,
	passwords map[string]string,
) auth.ServerAuthenticator {
	policy := &standaloneAuthenticator{
		keys:      make(map[string]bool, len(keys)),
		passwords: make(map[string]string, len(passwords)),
	}

	for _, key := range keys {
		policy.keys[key] = true
	}

	for id, password := range passwords {
		policy.passwords[id] = password
	}

	return policy
}

func (a *standaloneAuthenticator) Methods() []auth.Method {
	var methods []auth.Method
	if len(a.keys) != 0 {
		methods = append(methods, auth.MethodCryptoSign)
	}

	if len(a.passwords) != 0 {
		methods = append(methods, auth.WAMPCRA)
	}

	return methods
}

func (a *standaloneAuthenticator) Authenticate(request auth.Request) (auth.Response, error) {
	if crypto, ok := request.(*auth.RequestCryptoSign); ok {
		if !a.keys[crypto.PublicKey()] {
			return nil, fmt.Errorf("unknown public key")
		}
		return auth.NewResponse(request.AuthID(), "owner", 0)
	}

	if request.AuthMethod() != auth.WAMPCRA {
		return nil, fmt.Errorf("unsupported authentication method %s", request.AuthMethod())
	}

	password, exists := a.passwords[request.AuthID()]
	if !exists {
		return nil, fmt.Errorf("unknown authid %s", request.AuthID())
	}

	return auth.NewCRAResponse(request.AuthID(), "owner", password, 0), nil
}

// RunStandalone owns listeners, application bridges and WebRTC channels until cancellation.
func RunStandalone(parent context.Context, app *App, config *StandaloneConfig) error {
	if app == nil || app.Session == nil || config == nil || config.Realm == "" {
		return fmt.Errorf("standalone configuration and application are required")
	}

	if config.QUICAddress == "" && config.YamuxAddress == "" && config.WebTransportAddress == "" {
		return fmt.Errorf("standalone mode needs a QUIC, yamux or WebTransport address")
	}

	if config.TLSConfig == nil || len(config.TLSConfig.Certificates) == 0 {
		return fmt.Errorf("standalone mode needs a TLS certificate")
	}

	if config.Authenticator == nil && len(config.Keys) == 0 && len(config.Passwords) == 0 {
		return fmt.Errorf("standalone mode needs an authorized key or user")
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	router, err := NewDeviceRouter(config.Realm)
	if err != nil {
		return err
	}

	defer router.Close()
	policy := config.Authenticator
	if policy == nil {
		policy = NewStandaloneAuthenticator(config.Keys, config.Passwords)
	}
	server := api.NewServer(router, policy, nil)
	defer server.Close()
	var quicListeners []*api.QUICListener
	certificate := config.TLSConfig.Certificates[0]
	listenerCertificate := func(own *tls.Certificate) tls.Certificate {
		if own != nil {
			return *own
		}
		return certificate
	}
	if config.QUICAddress != "" {
		quicCertificate := listenerCertificate(config.QUICCertificate)
		listener, err := server.ListenQUIC(ctx, config.QUICAddress, &quicCertificate)
		if err != nil {
			return err
		}
		quicListeners = append(quicListeners, listener)
		log.Infof("standalone: serving deskconn at quic://%s (QUIC)", config.QUICAddress)
	}

	if config.YamuxAddress != "" {
		if _, err := server.ListenAndServeYamux(api.NetworkTCP, config.YamuxAddress); err != nil {
			return err
		}
		log.Infof("standalone: serving deskconn at yamux://%s (yamux, TCP)", config.YamuxAddress)
	}

	if config.WebTransportAddress != "" {
		_, err := server.ListenWebTransport(
			ctx,
			config.WebTransportAddress,
			WebTransportPath,
			listenerCertificate(config.WebTransportCertificate),
		)
		if err != nil {
			return err
		}
		log.Infof("standalone: serving deskconn at https://%s%s (WebTransport)",
			config.WebTransportAddress, WebTransportPath)
	}

	session, err := api.ConnectInMemory(router, config.Realm)
	if err != nil {
		return err
	}

	defer session.Close()
	bridge, err := NewBridge(ctx, session, app)
	if err != nil {
		return err
	}

	defer bridge.Close()
	provider := api.NewWebRTCHandler()
	servers := config.ICEServers
	if len(servers) == 0 {
		servers = DefaultICEServers()
	}

	configureDatagrams(provider, app)
	if err := provider.SetupContext(ctx, &api.WebRTCProviderConfig{
		Session: session, Router: router, Authenticator: policy, ICEServers: servers,
		ProcedureHandleOffer: ProcedureWebRTCOffer, TopicHandleRemoteCandidates: TopicAnswererOnCandidate,
		TopicPublishLocalCandidate: TopicOffererOnCandidate,
	}); err != nil {
		return err
	}

	defer provider.Close()

	// Acceptors are joined before waiting for their connection workers, so no worker
	// can be added concurrently with the final Wait.
	var acceptors, connections sync.WaitGroup
	failures := make(chan error, len(quicListeners)+1)
	defer func() {
		cancel()
		_ = server.Close()
		_ = provider.Close()
		acceptors.Wait()
		connections.Wait()
	}()
	for _, listener := range quicListeners {
		acceptors.Add(1)
		go func() {
			defer acceptors.Done()
			for {
				connection, _, err := listener.AcceptConnection(ctx)
				if err != nil {
					failures <- err
					return
				}
				connections.Add(1)
				go func() {
					defer connections.Done()
					defer connection.Close()
					_ = connection.Wait(ctx)
				}()
			}
		}()
	}

	select {
	case <-parent.Done():
		return nil
	case err := <-failures:
		if parent.Err() != nil {
			return nil
		}
		return err
	}
}
