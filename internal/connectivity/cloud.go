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
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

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

// CloudConfig describes the cloud router the machine is served through, in its own realm
// (Credentials.Realm).
type CloudConfig struct {
	Address          string
	TLSConfig        *tls.Config
	RootCertificates [][]byte
	// ProcedureListKeys lists who may connect, as CryptosignPrincipals with key expiries in Unix
	// milliseconds; TopicAccessChanged is published when that changes. Both are in the
	// machine's realm.
	ProcedureListKeys  string
	TopicAccessChanged string
	CredentialsFile    string
	PrincipalsFile     string
	ICEServers         []api.WebRTCICEServer
	MachineID          string
	RetryInterval      time.Duration
	OnError            func(error)
	// OnCloudSession, if set, runs on its own each time the machine's session connects, with
	// that session, the machine's ID and its credentials. ctx ends with the session.
	OnCloudSession func(ctx context.Context, cloud *api.Session, machineID string, credentials *Credentials)
}

func DefaultICEServers() []api.WebRTCICEServer {
	return []api.WebRTCICEServer{{URLs: []string{DefaultSTUNServer}}}
}

// Run waits for attachment, reconnects cloud sessions, and maintains direct-client authorization.
// All remote transport, crypto and WAMP processing are provided by Rust.
func Run(ctx context.Context, app *App, config *CloudConfig) error {
	if config == nil || app == nil || app.Session == nil || config.Address == "" {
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
		// Not a new attachment's, made while this one was ending.
		if !credentialsStill(config.CredentialsFile, credentials) {
			continue
		}
		if err = os.Remove(config.CredentialsFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
}

// sitePermissions are a site's role's on the device router, as common.SiteMayCall.
func sitePermissions(role string) []api.Permission {
	permissions := []api.Permission{
		{URI: "com.deskconn.webrtc.", MatchPolicy: protocol.MatchPrefix, AllowPublish: true, AllowSubscribe: true},
	}
	if role == common.RoleFiles {
		permissions = append(permissions,
			api.Permission{URI: common.ProcedureFilePrefix, MatchPolicy: protocol.MatchPrefix, AllowCall: true})
	}
	for _, procedure := range common.SiteProcedures(role) {
		permissions = append(permissions, api.Permission{URI: procedure, MatchPolicy: protocol.MatchExact, AllowCall: true})
	}
	return permissions
}

func NewDeviceRouter(realm string) (*api.Router, error) {
	router, err := api.NewRouter(nil)
	if err != nil {
		return nil, err
	}
	permissions := []api.Permission{{URI: "com.deskconn.", MatchPolicy: protocol.MatchPrefix, AllowCall: true},
		{URI: "com.deskconn.webrtc.", MatchPolicy: protocol.MatchPrefix, AllowPublish: true, AllowSubscribe: true}}
	roles := []api.RealmRole{
		{Name: "owner", Permissions: permissions},
		{Name: "admin", Permissions: permissions},
		{Name: "member", Permissions: permissions},
		// A share's downloader, connected directly: share.open only (ShareGuests).
		{Name: common.RoleShareGuest, Permissions: []api.Permission{
			{URI: common.ProcedureShareOpen, MatchPolicy: protocol.MatchExact, AllowCall: true},
		}},
	}
	// Our sites' keys: what each site is for only (common.SiteMayCall).
	for _, role := range common.SiteRoles() {
		roles = append(roles, api.RealmRole{Name: role, Permissions: sitePermissions(role)})
	}
	if err = router.AddRealm(realm, &api.RealmConfig{
		AutoDiscloseCaller: true, Meta: true, Roles: roles,
	}); err != nil {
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
	policy := NewAuthenticator(principals)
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
		cycleError := cloudCycle(ctx, app, config, credentials, machineID, router, policy, endSessions, keepDirect)
		if ctx.Err() != nil {
			return false, nil
		}
		// The machine was removed: desk detach removes or replaces its credentials, and the
		// router says so when it was removed elsewhere.
		if resourceDeleted(cycleError) || !credentialsStill(config.CredentialsFile, credentials) {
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
) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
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
				return err
			}
			tlsConfig.RootCAs.AddCert(certificate)
		}
	}
	connection, err := api.DialQUICWithTLS(initialization, config.Address, tlsConfig)
	if err != nil {
		return err
	}
	defer connection.Close()
	authenticator, err := auth.NewCryptoSignAuthenticator(credentials.AuthID, credentials.PrivateKey, nil)
	if err != nil {
		return err
	}
	// The device is what clients connect to directly: it advertises itself with Expose below
	// and never looks for a direct path of its own.
	client := &api.Client{SerializerSpec: api.MsgPackSerializerSpec, Authenticator: authenticator, RoutedOnly: true}
	device, err := connection.OpenSession(initialization, credentials.Realm, client)
	if err != nil {
		return err
	}
	defer device.Close()
	// Each change is a reason to list the keys again: several at once need one listing.
	changed := make(chan struct{}, 1)
	if config.TopicAccessChanged != "" {
		subscription := device.Subscribe(config.TopicAccessChanged, func(*api.Event) {
			select {
			case changed <- struct{}{}:
			default:
			}
		}).SendContext(initialization)
		if subscription.Err != nil {
			// Still served: changes then apply when the machine next reconnects.
			log.Printf("follow access changes: %v", subscription.Err)
		} else {
			defer func() { _ = subscription.Unsubscribe() }()
		}
	}
	if err = listAccess(initialization, device, config, app, policy, endSessions); err != nil {
		return err
	}
	routeContext := fmt.Sprintf("hub=%s realm=%s procedures=%q prefixes=%q",
		config.Address, credentials.Realm, app.Procedures, app.Prefixes)
	log.Debugf("Registering Deskconn Hub routes: %s", routeContext)
	registrationStart := time.Now()
	bridge, err := NewBridge(ctx, device, app)
	registrationElapsed := time.Since(registrationStart).Round(time.Microsecond)
	if err != nil {
		return fmt.Errorf("register Deskconn Hub routes (%s) after %s: %w", routeContext, registrationElapsed, err)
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
		return err
	}
	keepDirect(provider)
	// Clients' sessions find and connect to this one through XConn's io.xconn.peer.* signaling;
	// the provider above keeps com.deskconn.webrtc.* for direct mode and VPN. A Hub that doesn't
	// allow the new signaling yet leaves clients on the routed path.
	endpoint, err := device.Expose(parent, router, &api.ExposeConfig{Authenticator: logins, ICEServers: servers})
	if err != nil {
		log.Printf("advertise direct connections: %v", err)
	} else {
		keepDirect(endpoint)
	}
	stopInitialization()
	log.Infof("serving deskconn through the Deskconn Hub at quic://%s (realm %s)", config.Address, credentials.Realm)
	if config.OnCloudSession != nil {
		go config.OnCloudSession(ctx, device, machineID, credentials)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-parent.Done():
			return nil
		case <-device.Done():
			return &cloudDisconnected{"device session disconnected"}
		case <-changed:
			if err = listAccess(ctx, device, config, app, policy, endSessions); err != nil {
				return err
			}
		}
	}
}

// listAccess takes the cloud's list of who may connect: those no longer on it lose access, and
// what those whose role changed have open ends, as it has the old one. Direct sessions don't go
// through the router, which ends only the routed ones.
func listAccess(ctx context.Context, device *api.Session, config *CloudConfig, app *App, policy *Authenticator,
	endSessions func(context.Context, []string)) error {
	// With the keys of roles the router lets in, such as the files site's, each role's in an
	// entry of its own.
	result := device.Call(config.ProcedureListKeys).Kwarg("key_roles", true).SendContext(ctx)
	if result.Err != nil {
		return result.Err
	}
	values, err := result.ArgList(0)
	if err != nil {
		return err
	}
	principals := make([]*CryptosignPrincipal, len(values))
	listed := make(map[string]bool, len(values))
	for index, value := range values {
		var principal CryptosignPrincipal
		if err = value.Decode(&principal); err != nil {
			return err
		}
		for key, expiresAt := range principal.KeyExpiresAt {
			principal.KeyExpiresAt[key] = expiresAt / 1000
		}
		principals[index] = &principal
		listed[principal.AuthID] = true
	}
	previous := policy.authIDs()
	var ended []string
	for _, principal := range principals {
		if common.IsSiteRole(principal.AuthRole) {
			continue
		}
		if role, exists := policy.role(principal.AuthID); exists && role != principal.AuthRole {
			ended = append(ended, principal.AuthID)
		}
	}
	policy.SetPrincipals(principals)
	if err = WritePrincipalsToFile(config.PrincipalsFile, principals); err != nil {
		return err
	}
	if err = app.Access.Listed(listed, previous); err != nil {
		return err
	}
	endSessions(ctx, append(ended, unlisted(listed, previous)...))
	return nil
}

// errResourceNotFound is what joining the machine's realm fails with once the machine is
// removed from its account.
const errResourceNotFound = "io.xconn.error.resource_not_found"

func resourceDeleted(err error) bool {
	return err != nil && strings.Contains(err.Error(), errResourceNotFound)
}

type cloudDisconnected struct{ message string }

func (e *cloudDisconnected) Error() string { return e.message }
