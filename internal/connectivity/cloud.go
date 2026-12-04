package connectivity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/notify"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

const (
	cloudEventDetach = "detach"
	cloudEventRevoke = "revoke"
	cloudEventRole   = "role"
)

// cloudUserRolePrefix starts the roles users have on the cloud: user:owner, user:admin and
// user:member.
const cloudUserRolePrefix = "user:"

// procedureKillByAuthID is the WAMP meta procedure that ends every session of an authid.
const procedureKillByAuthID = "wamp.session.kill_by_authid"

// revokedSessionsGrace is how long what follows a revocation, such as ending a user's
// terminals, has to tell them why before their sessions end.
const revokedSessionsGrace = 500 * time.Millisecond

const (
	ProcedureWebRTCOffer     = "com.deskconn.webrtc.offer"
	TopicAnswererOnCandidate = "com.deskconn.webrtc.answerer.on_candidate"
	TopicOffererOnCandidate  = "com.deskconn.webrtc.offerer.on_candidate"
	DefaultSTUNServer        = "stun:stun.l.google.com:19302"
)

// CloudConfig describes the cloud rendezvous and authorization service.
type CloudConfig struct {
	Address               string
	TLSConfig             *tls.Config
	RootCertificates      [][]byte
	Realm                 string
	ProcedureListKeys     string
	TopicKeyAddedFormat   string
	TopicKeyRemovedFormat string
	// TopicAccessRevokedFormat, which takes the machine ID, is published with a user's authid
	// when the user's access to the machine is revoked.
	TopicAccessRevokedFormat string
	// TopicAccessRoleFormat, which takes the machine ID, is published with a user's new role
	// and authids when the user's role on the machine changes.
	TopicAccessRoleFormat string
	TopicDetachFormat     string
	CredentialsFile       string
	PrincipalsFile        string
	ICEServers            []api.WebRTCICEServer
	MachineID             string
	RetryInterval         time.Duration
	OnError               func(error)
	// ProcedureNotifyFormat, which takes the machine ID, is registered on the cloud realm for
	// NotifyCallerRole, the account service, to show its users' notifications with OnNotify.
	// Notifications are off while either is unset.
	ProcedureNotifyFormat string
	NotifyCallerRole      string
	OnNotify              func(context.Context, notify.Notification) error
	// OnCloudSession, if set, runs on its own each time the cloud realm's session connects,
	// with that session, the machine's ID and its credentials. ctx ends with the session.
	OnCloudSession func(ctx context.Context, cloud *api.Session, machineID string, credentials *Credentials)
}

type cloudEvent struct {
	kind  string
	event *api.Event
}

func DefaultICEServers() []api.WebRTCICEServer {
	return []api.WebRTCICEServer{{URLs: []string{DefaultSTUNServer}}}
}

// Run waits for attachment, reconnects cloud sessions, and maintains direct-client authorization.
// All remote transport, crypto and WAMP processing are provided by Rust.
func Run(ctx context.Context, app *App, config *CloudConfig) error {
	if config == nil || app == nil || app.Session == nil || config.Address == "" || config.Realm == "" {
		return fmt.Errorf("cloud configuration and application are required")
	}

	if config.CredentialsFile == "" || config.PrincipalsFile == "" || config.ProcedureListKeys == "" {
		return fmt.Errorf("credentials path, principals path and key-list procedure are required")
	}
	machineID := config.MachineID
	if machineID == "" {
		var err error
		machineID, err = MachineID()
		if err != nil {
			return err
		}
	}
	for {
		credentials, err := EnsureCredentials(ctx, config.CredentialsFile)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil
		}
		if err != nil {
			return err
		}
		detached, err := runAttached(ctx, app, config, credentials, machineID)
		if err != nil {
			return err
		}
		if !detached {
			return nil
		}
		if err = os.Remove(config.CredentialsFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
}

func NewDeviceRouter(realm string) (*api.Router, error) {
	router, err := api.NewRouter(nil)
	if err != nil {
		return nil, err
	}
	permissions := []api.Permission{{URI: "com.deskconn.", MatchPolicy: protocol.MatchPrefix, AllowCall: true},
		{URI: "com.deskconn.webrtc.", MatchPolicy: protocol.MatchPrefix, AllowPublish: true, AllowSubscribe: true}}
	if err = router.AddRealm(realm, &api.RealmConfig{AutoDiscloseCaller: true, Meta: true, Roles: []api.RealmRole{
		{Name: "owner", Permissions: permissions},
		{Name: "admin", Permissions: permissions},
		{Name: "member", Permissions: permissions},
		// A share's downloader, connected directly: share.open only (ShareGuests).
		{Name: common.RoleShareGuest, Permissions: []api.Permission{
			{URI: common.ProcedureShareOpen, MatchPolicy: protocol.MatchExact, AllowCall: true},
		}},
	}}); err != nil {
		router.Close()
		return nil, err
	}
	return router, nil
}

func runAttached(
	ctx context.Context,
	app *App,
	config *CloudConfig,
	credentials *Credentials,
	machineID string,
) (bool, error) {
	principals, err := ReadPrincipalsFromFile(config.PrincipalsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	policy := NewAuthenticator(principals, config.PrincipalsFile)
	router, err := NewDeviceRouter(credentials.Realm)
	if err != nil {
		return false, err
	}
	defer router.Close()
	local, err := api.ConnectInMemory(router, credentials.Realm)
	if err != nil {
		return false, err
	}
	defer local.Close()
	bridge, err := NewBridge(ctx, local, app)
	if err != nil {
		return false, err
	}
	defer bridge.Close()
	// Revoking a user's access, or changing their role, also ends what they already have open
	// with it: their direct sessions on the device router, and the sessions each caller gets on
	// the app layer, which carry their shells and streams, routed ones too.
	endSessions := func(ctx context.Context, authIDs []string) {
		if len(authIDs) == 0 {
			return
		}
		// Their terminals end first, telling them why, over the sessions about to end.
		app.Access.Settled()
		select {
		case <-ctx.Done():
		case <-time.After(revokedSessionsGrace):
		}
		for _, authID := range authIDs {
			for _, session := range []*api.Session{local, app.Session} {
				if killed := session.Call(procedureKillByAuthID).Arg(authID).SendContext(ctx); killed.Err != nil {
					log.Printf("end the sessions of %s, whose access changed: %v", authID, killed.Err)
				}
			}
		}
	}
	delay := config.RetryInterval
	if delay == 0 {
		delay = time.Second
	}
	if delay < 0 || delay > 30*time.Second {
		return false, fmt.Errorf("cloud retry interval must be positive and at most 30 seconds")
	}
	initial := delay
	// Direct peers don't go through the Hub: the WebRTC provider and endpoint that accepted
	// them keep serving them after the cloud session that signaled them ends, e.g. when the
	// Hub restarts, and are closed only when the machine stops or detaches.
	var direct []io.Closer
	defer func() {
		for _, closer := range direct {
			_ = closer.Close()
		}
	}()
	keepDirect := func(closer io.Closer) { direct = append(direct, closer) }
	for {
		detached, cycleError := cloudCycle(ctx, app, config, credentials, machineID, router, policy, endSessions,
			keepDirect)
		if ctx.Err() != nil {
			return false, nil
		}
		if detached {
			return true, nil
		}
		var disconnected *cloudDisconnected
		if errors.As(cycleError, &disconnected) {
			delay = initial
		}
		if cycleError != nil {
			if config.OnError != nil {
				config.OnError(cycleError)
			} else {
				log.Printf("deskconn cloud reconnect: %v", cycleError)
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, nil
		case <-timer.C:
		}
		delay = min(delay*2, 30*time.Second)
	}
}

func cloudCycle(
	parent context.Context,
	app *App,
	config *CloudConfig,
	credentials *Credentials,
	machineID string,
	router *api.Router,
	policy *Authenticator,
	endSessions func(context.Context, []string),
	keepDirect func(io.Closer),
) (detached bool, cycleError error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	detachedEvent := make(chan struct{})
	var detachOnce sync.Once
	defer func() {
		select {
		case <-detachedEvent:
			detached = true
			cycleError = nil
		default:
		}
	}()
	initialization, stopInitialization := context.WithTimeout(ctx, 15*time.Second)
	defer stopInitialization()
	tlsConfig := config.TLSConfig
	if config.RootCertificates != nil {
		if tlsConfig == nil {
			tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		} else {
			tlsConfig = tlsConfig.Clone()
		}
		tlsConfig.RootCAs = x509.NewCertPool()
		for _, der := range config.RootCertificates {
			certificate, err := x509.ParseCertificate(der)
			if err != nil {
				return false, err
			}
			tlsConfig.RootCAs.AddCert(certificate)
		}
	}
	connection, err := api.DialQUICWithTLS(initialization, config.Address, tlsConfig)
	if err != nil {
		return false, err
	}
	defer connection.Close()
	authenticator, err := auth.NewCryptoSignAuthenticator(credentials.AuthID, credentials.PrivateKey, nil)
	if err != nil {
		return false, err
	}
	// The device is what clients connect to directly: it advertises itself with Expose below
	// and never looks for a direct path of its own.
	client := &api.Client{SerializerSpec: api.CBORSerializerSpec, Authenticator: authenticator, RoutedOnly: true}
	device, err := connection.OpenSession(initialization, credentials.Realm, client)
	if err != nil {
		return false, err
	}
	defer device.Close()
	cloud, err := connection.OpenSession(initialization, config.Realm, client)
	if err != nil {
		return false, err
	}
	defer cloud.Close()
	events := make(chan cloudEvent, 128)
	overflow := make(chan struct{}, 1)
	for _, item := range []struct{ kind, topic string }{
		{"add", config.TopicKeyAddedFormat},
		{"remove", config.TopicKeyRemovedFormat},
		{cloudEventRevoke, config.TopicAccessRevokedFormat},
		{cloudEventRole, config.TopicAccessRoleFormat},
		{cloudEventDetach, config.TopicDetachFormat},
	} {
		if item.topic == "" {
			continue
		}
		subscription := cloud.Subscribe(fmt.Sprintf(item.topic, machineID), func(event *api.Event) {
			if item.kind == cloudEventDetach {
				detachOnce.Do(func() { close(detachedEvent) })
				cancel()
				return
			}
			select {
			case events <- cloudEvent{kind: item.kind, event: event}:
			default:
				select {
				case overflow <- struct{}{}:
				default:
				}
				cancel()
			}
		}).SendContext(initialization)
		if subscription.Err != nil && (item.kind == cloudEventRevoke || item.kind == cloudEventRole) {
			// A Hub that doesn't allow it yet: the changes then apply on reconnecting.
			log.Printf("follow access changes (%s): %v", item.kind, subscription.Err)
			continue
		}
		if subscription.Err != nil {
			return false, subscription.Err
		}
		defer func() { _ = subscription.Unsubscribe() }()
	}
	result := cloud.Call(config.ProcedureListKeys).SendContext(initialization)
	if result.Err != nil {
		return false, result.Err
	}
	values, err := result.ArgList(0)
	if err != nil {
		return false, err
	}
	principals := make([]*CryptosignPrincipal, len(values))
	listed := make(map[string]bool, len(values))
	for index, value := range values {
		var principal CryptosignPrincipal
		if err = value.Decode(&principal); err != nil {
			return false, err
		}
		principals[index] = &principal
		listed[principal.AuthID] = true
	}
	previous := policy.authIDs()
	// Direct sessions outlive the Hub connection, so a role changed while it was down ends
	// what the user has open with the old one, as a role change event does.
	var ended []string
	for _, principal := range principals {
		if role, exists := policy.role(principal.AuthID); exists && role != principal.AuthRole {
			ended = append(ended, principal.AuthID)
		}
	}
	policy.SetPrincipals(principals)
	if err = WritePrincipalsToFile(config.PrincipalsFile, principals); err != nil {
		return false, err
	}
	// Older account services list only the users with keys: a user missing from that list may
	// still have access.
	if result.KwargBoolOr("access_complete", false) {
		if err = app.Access.Listed(listed, previous); err != nil {
			return false, err
		}
		ended = append(ended, unlisted(listed, previous)...)
	}
	endSessions(initialization, ended)
	if config.ProcedureNotifyFormat != "" && config.OnNotify != nil {
		unregister, err := registerNotify(initialization, cloud, fmt.Sprintf(config.ProcedureNotifyFormat, machineID),
			config.NotifyCallerRole, config.OnNotify)
		if err != nil {
			return false, err
		}
		defer unregister()
	}
	routeContext := fmt.Sprintf("hub=%s realm=%s procedures=%q prefixes=%q",
		config.Address, credentials.Realm, app.Procedures, app.Prefixes)
	log.Debugf("Registering Deskconn Hub routes: %s", routeContext)
	registrationStart := time.Now()
	bridge, err := NewBridge(ctx, device, routedApp(app, policy))
	registrationElapsed := time.Since(registrationStart).Round(time.Microsecond)
	if err != nil {
		return false, fmt.Errorf("register Deskconn Hub routes (%s) after %s: %w", routeContext, registrationElapsed, err)
	}
	log.Debugf("Registered Deskconn Hub routes in %s: %s", registrationElapsed, routeContext)
	defer bridge.Close()
	provider := api.NewWebRTCHandler()
	servers := config.ICEServers
	if len(servers) == 0 {
		servers = DefaultICEServers()
	}
	configureDatagrams(provider, app)
	logins := newDirectAuthenticator(policy, app.ShareGuests)
	if err = provider.SetupContext(initialization, &api.WebRTCProviderConfig{
		Session: device, Router: router, Authenticator: logins, ICEServers: servers,
		ProcedureHandleOffer: ProcedureWebRTCOffer, TopicHandleRemoteCandidates: TopicAnswererOnCandidate,
		TopicPublishLocalCandidate: TopicOffererOnCandidate,
	}); err != nil {
		return false, err
	}
	keepDirect(provider)
	// Clients' sessions find and connect to this one through XConn's io.xconn.peer.* signaling;
	// the provider above keeps com.deskconn.webrtc.* for older clients, direct mode and VPN. A
	// Hub that doesn't allow the new signaling yet leaves clients on the routed path.
	endpoint, err := device.Expose(parent, router, &api.ExposeConfig{Authenticator: logins, ICEServers: servers})
	if err != nil {
		log.Printf("advertise direct connections: %v", err)
	} else {
		keepDirect(endpoint)
	}
	stopInitialization()
	log.Infof("serving deskconn through the Deskconn Hub at quic://%s (realm %s)", config.Address, credentials.Realm)
	if config.OnCloudSession != nil {
		go config.OnCloudSession(ctx, cloud, machineID, credentials)
	}
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-parent.Done():
			return false, nil
		case <-overflow:
			return false, fmt.Errorf("cloud authorization event queue overflow")
		case <-device.Done():
			return false, &cloudDisconnected{"device session disconnected"}
		case <-cloud.Done():
			return false, &cloudDisconnected{"cloud session disconnected"}
		case update := <-events:
			switch update.kind {
			case cloudEventDetach:
				return true, nil
			case "add":
				var authID string
				if authID, err = policy.addKey(update.event); err == nil {
					err = app.Access.Granted(authID)
				}
			case "remove":
				err = policy.removeKeys(update.event)
			case cloudEventRevoke:
				var revoked []string
				if revoked, err = revokeAccess(policy, app.Access, update.event); err == nil {
					endSessions(ctx, revoked)
				}
			case cloudEventRole:
				var changed []string
				if changed, err = changeRole(policy, update.event); err == nil {
					endSessions(ctx, changed)
				}
			}
			if err != nil {
				return false, err
			}
		}
	}
}

// revokeAccess applies the revocation of a user's access, and returns who lost it: the user,
// and their own machines, which this one trusted for as long as the user had access. Their keys
// no longer let them in, and access records them.
func revokeAccess(policy *Authenticator, access *Access, event *api.Event) ([]string, error) {
	if len(event.Args()) == 0 {
		return nil, fmt.Errorf("access revocation names no one")
	}
	authIDs := make([]string, len(event.Args()))
	for index := range authIDs {
		authID, err := event.ArgString(index)
		if err != nil {
			return nil, err
		}
		if err = policy.removePrincipal(authID); err != nil {
			return nil, err
		}
		authIDs[index] = authID
	}
	return authIDs, access.Revoke(authIDs...)
}

// changeRole applies a change of a user's role, and returns whose role it changed: the user, and
// their own machines, which have the user's role here. What they have open has the old one.
func changeRole(policy *Authenticator, event *api.Event) ([]string, error) {
	if len(event.Args()) < 2 {
		return nil, fmt.Errorf("role change names no role or no one")
	}
	role, err := event.ArgString(0)
	if err != nil {
		return nil, err
	}
	authIDs := make([]string, len(event.Args())-1)
	for index := range authIDs {
		if authIDs[index], err = event.ArgString(index + 1); err != nil {
			return nil, err
		}
	}
	return policy.setRole(role, authIDs)
}

// routedApp is app for callers through the cloud. A user keeps the role they signed in to the
// cloud with until they sign in again, so the role this machine was told of since takes its place.
func routedApp(app *App, policy *Authenticator) *App {
	if app.NewSession == nil {
		return app
	}
	routed := *app
	routed.NewSession = func(authID, authRole string) (*api.Session, error) {
		if role, known := policy.role(authID); known && strings.HasPrefix(authRole, cloudUserRolePrefix) {
			authRole = cloudUserRolePrefix + role
		}
		return app.NewSession(authID, authRole)
	}
	return &routed
}

type cloudDisconnected struct{ message string }

func (e *cloudDisconnected) Error() string { return e.message }
