package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// streamCloseGrace is how long shutdown gives xconn to pass the closes of the streams
// still open on to their clients before its connections go down.
const streamCloseGrace = 500 * time.Millisecond

// standaloneUsersFile is the database of the users added in standalone mode, in the config
// directory.
const standaloneUsersFile = "standalone-users.db"

// runUserd is the user daemon: the machine's APIs and its connectivity (xconn), managed
// through the cloud or standalone, as settings say.
func runUserd(settings serveSettings) {
	detachConsole()
	standalone := settings.standalone

	fixedUsers, err := standaloneAuth(settings.users, standalone)
	if err != nil {
		serveFatalf("%v", err)
	}

	cfgDirectory, err := common.CfgDirectory()
	if err != nil {
		log.Fatal(err)
	}
	recordFullDiskAccess(cfgDirectory)

	var standaloneConfig *xconnd.StandaloneConfig
	var standaloneUsers *userd.StandaloneUsers
	if standalone {
		// Users added through the API (see common.ProcedureStandaloneUsersAdd) are kept
		// here, beside the fixed ones.
		standaloneUsers, err = userd.OpenStandaloneUsers(filepath.Join(cfgDirectory, standaloneUsersFile), fixedUsers)
		if err != nil {
			serveFatalf("standalone: %v", err)
		}
		defer standaloneUsers.Close()
		count, err := standaloneUsers.Count()
		if err != nil {
			serveFatalf("standalone: %v", err)
		}
		if count == 0 {
			serveFatalf("%s", noStandaloneUsersHelp(settings.configPath))
		}
		if added := count - len(fixedUsers); added > 0 {
			log.Printf("standalone: %d user(s) added since, in %s", added, standaloneUsersFile)
		}

		var certs standaloneCertificates
		standaloneConfig, certs, err = newStandaloneConfig(cfgDirectory, settings)
		if err != nil {
			log.Fatalf("standalone: %v", err)
		}
		standaloneConfig.Authenticator = standaloneUsers
		logStandaloneHints(standaloneConfig, certs, settings.users)
	} else {
		log.Infof("to share this machine:  desk machine user add <machine> someone@example.com")
	}

	// XConn runs in this process. Its app layer serves the local realm over Unix
	// yamux or authenticated Windows loopback. Userd registers its procedures on it
	// through an in-memory session.
	appRouter, appListener, appSession, err := xconnd.StartAppLayer(common.LocalRealm,
		filepath.Join(cfgDirectory, "deskconn.sock"))
	if err != nil {
		log.Fatal(err)
	}
	defer appRouter.Close()
	defer appListener.Close()

	clientSessions := userd.NewClientSessions()
	// Logged in already, before the daemon started.
	if _, _, err := common.ReadCredentials(cfgDirectory); err == nil {
		clientSessions.Login()
	}

	// DISPLAY/WAYLAND_DISPLAY only distinguish a desktop from a headless server on Linux.
	// Windows has no supported headless-server install path, so treat it as desktop
	// unconditionally rather than misreading an unset X11/Wayland var as "server".
	isDesktop := runtime.GOOS != "linux" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""

	if !isDesktop {
		log.Debugf("no display (DISPLAY/WAYLAND_DISPLAY unset): %s reports a server",
			common.ProcedureMachineIsDesktop)
	}

	deskconnApis := userd.NewDeskconn(isDesktop, cfgDirectory)
	updates := newUpdater()
	deskconnApis.ServeUpdates(updates)
	deskconnApis.SetTerminalHistoryLimits(settings.terminalHistory, settings.terminalHistoryTotal)
	var access *xconnd.Access
	if standaloneUsers != nil {
		deskconnApis.ServeStandaloneUsers(standaloneUsers)
	} else {
		// Who lost access to this machine, as the cloud said: their terminal sessions end.
		if access, err = xconnd.OpenAccess(filepath.Join(cfgDirectory, "revoked-access.json")); err != nil {
			log.Fatal(err)
		}
		deskconnApis.FollowAccess(access)
	}
	defer deskconnApis.CloseVPNTunnel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	session, err := xconn.ConnectInMemory(appRouter, common.LocalRealm)
	if err != nil {
		log.Fatal(err)
	}
	if err := deskconnApis.Register(session); err != nil {
		log.Fatalf("failed to register app-layer procedures: %v", err)
	}
	if err := registerLocalProcedures(session, deskconnApis, clientSessions, updates, cfgDirectory); err != nil {
		log.Fatalf("failed to register CLI-facing procedures: %v", err)
	}

	// xconn exposes the app layer's machine procedures to remote clients, whichever process
	// registered them. XConn forwards RPC-associated streams; VPN datagrams
	// remain native unordered WebRTC channels.
	// A session per caller, with its authid and authrole, so userd and apps keep each
	// caller's keys and see its role.
	callerSession := func(authID, authRole string) (*xconn.Session, error) {
		base, err := xconn.ConnectInMemoryBase(appRouter, common.LocalRealm, authID, authRole,
			&serializers.MsgPackSerializer{}, 16)
		if err != nil {
			return nil, err
		}
		return xconn.NewSession(base, base.Serializer())
	}
	// This machine's own user reaches it right here, rather than out through the cloud and back.
	clientSessions.ServeOwnMachine(callerSession)
	xconnApp := &xconnd.App{
		Session:         appSession,
		NewSession:      callerSession,
		Prefixes:        append([]string{common.ProcedurePrefix, common.ProcedureAdminPrefix}, common.AppPrefixes()...),
		DatagramChannel: deskconnApis.HandleDatagramChannel,
		Access:          access,
		ShareGuests:     deskconnApis.ShareGuests(),
	}
	xconnDone := make(chan struct{})
	common.SafeGo(func() {
		defer close(xconnDone)
		if !standalone {
			cloudConfig, err := deskconn.DaemonCloudConfig(cfgDirectory)
			if err != nil {
				log.Fatal(err)
			}
			cloudConfig.OnCloudSession = deskconnApis.OnCloudSession
			if err := xconnd.Run(ctx, xconnApp, cloudConfig); err != nil {
				log.Fatal(err)
			}
			return
		}

		// Standalone: serve the machine realm over its listeners to its users, with no cloud
		// account.
		if err := xconnd.RunStandalone(ctx, xconnApp, standaloneConfig); err != nil {
			log.Fatalf("standalone: %v", err)
		}
	})

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigChan)
	<-sigChan

	// Close every open stream first, while xconn is still up to pass the closes on to
	// clients, then give it a moment to: a client never learns of a stream that just
	// vanishes with the process (on P2P, it waits forever).
	if deskconnApis.CloseStreams() > 0 {
		time.Sleep(streamCloseGrace)
	}
	cancel()
	<-xconnDone
}

// standaloneCertificates are the certificates standalone mode serves: the global one and
// each listener's own, by transport, and whether the global one is the generated self-signed one.
type standaloneCertificates struct {
	global     tls.Certificate
	selfSigned bool
	own        map[string]tls.Certificate
}

// of is the certificate transport's listener serves.
func (certs standaloneCertificates) of(transport string) (tls.Certificate, bool) {
	if cert, ok := certs.own[transport]; ok {
		return cert, false
	}
	return certs.global, certs.selfSigned
}

// newStandaloneConfig serves the standalone machine realm over settings' listeners, those
// with TLS with their own certificate or else the global one: settings' or a self-signed one
// kept in cfgDirectory, whose fingerprint clients pin with desk machine add --cert-hash.
func newStandaloneConfig(cfgDirectory string, settings serveSettings) (*xconnd.StandaloneConfig,
	standaloneCertificates, error) {
	certs := standaloneCertificates{own: map[string]tls.Certificate{}}
	var err error
	if settings.tls != nil {
		certs.global, err = tls.LoadX509KeyPair(settings.tls.Cert, settings.tls.Key)
	} else {
		certs.selfSigned = true
		certs.global, err = common.LoadOrCreateCertificate(filepath.Join(cfgDirectory, "standalone-cert.pem"),
			filepath.Join(cfgDirectory, "standalone-key.pem"))
	}
	if err != nil {
		return nil, certs, err
	}
	config := &xconnd.StandaloneConfig{
		TLSConfig:  &tls.Config{Certificates: []tls.Certificate{certs.global}, MinVersion: tls.VersionTLS13},
		Realm:      common.StandaloneRealm,
		ICEServers: xconnd.ICEServers(),
	}
	for _, listener := range settings.listeners {
		var own *tls.Certificate
		if listener.tls != nil {
			cert, err := tls.LoadX509KeyPair(listener.tls.Cert, listener.tls.Key)
			if err != nil {
				return nil, certs, fmt.Errorf("listen: %s: %w", listener.transport, err)
			}
			certs.own[listener.transport] = cert
			own = &cert
		}
		switch listener.transport {
		case transportQUIC:
			config.QUICAddress, config.QUICCertificate = listener.address, own
		case transportYamux:
			config.YamuxAddress = listener.address
		case transportWebTransport:
			config.WebTransportAddress, config.WebTransportCertificate = listener.address, own
		}
	}
	return config, certs, nil
}

// logStandaloneHints logs the desk commands to add this machine on a client, over the
// listener best for it (QUIC, then WebTransport, then yamux), and for an admin to add users.
func logStandaloneHints(config *xconnd.StandaloneConfig, certs standaloneCertificates, users []serveConfigUser) {
	hintUser := ""
	admin := slices.IndexFunc(users, func(user serveConfigUser) bool { return user.Role == common.RoleAdmin })
	switch {
	case admin >= 0:
		hintUser = users[admin].Username
	case len(users) > 0:
		hintUser = users[0].Username
	}

	if command := machineAddCommand(config, certs, hintUser); command != "" {
		log.Infof("standalone: on a client:  %s", command)
	}
	logCertificateFingerprints(config, certs)
	if admin < 0 {
		log.Warnf("standalone: no %s user, so users can't be added or removed while serving: "+
			"add role: %s to a user in the config file", common.RoleAdmin, common.RoleAdmin)
		return
	}
	log.Infof("standalone: %s can add users while this runs:  "+
		"desk machine user add <machine> <username> --public-key KEY", hintUser)
}

// logCertificateFingerprints logs the fingerprint of each TLS listener's certificate that
// isn't the generated self-signed one, whose machineAddCommand pins, for clients that pin it.
func logCertificateFingerprints(config *xconnd.StandaloneConfig, certs standaloneCertificates) {
	for _, listener := range []struct{ transport, name, address string }{
		{transportQUIC, "QUIC", config.QUICAddress},
		{transportWebTransport, "WebTransport", config.WebTransportAddress},
	} {
		if cert, selfSigned := certs.of(listener.transport); listener.address != "" && !selfSigned {
			log.Infof("standalone: %s certificate fingerprint (SHA-256) %s, for clients that pin it with "+
				"--cert-hash", listener.name, common.CertificateFingerprint(cert))
		}
	}
}

// machineAddCommand is the desk machine add command that adds this machine on a client, as
// username if there's one: over QUIC if it's served, else WebTransport, else yamux, pinning
// the certificate if it's the self-signed one.
func machineAddCommand(config *xconnd.StandaloneConfig, certs standaloneCertificates, username string) string {
	scheme, transport, address := xconnd.SchemeQUIC, transportQUIC, config.QUICAddress
	if address == "" {
		scheme, transport, address = xconnd.SchemeWebTransport, transportWebTransport, config.WebTransportAddress
	}
	if address == "" {
		scheme, transport, address = xconnd.SchemeYamux, transportYamux, config.YamuxAddress
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "<host>"
	}
	command := fmt.Sprintf("desk machine add <machine> --url %s://%s", scheme, net.JoinHostPort(host, port))
	if transport != transportYamux {
		if cert, selfSigned := certs.of(transport); selfSigned {
			command += " --cert-hash " + common.CertificateFingerprint(cert)
		}
	}
	if username != "" {
		command += " --username " + username
	}
	return command
}

// standaloneAuth gathers who may always connect in standalone mode, checking them. With
// logLogins set, it logs how each can log in.
func standaloneAuth(users []serveConfigUser, logLogins bool) ([]userd.StandaloneUser, error) {
	if err := checkUsers(users); err != nil {
		return nil, err
	}

	fixed := make([]userd.StandaloneUser, 0, len(users))
	for _, user := range users {
		fixed = append(fixed, userd.StandaloneUser{Username: user.Username, Password: user.Password,
			AuthorizedKeys: user.AuthorizedKeys, Role: user.Role})
		if logLogins {
			role := common.RoleMember
			if user.Role == common.RoleAdmin {
				role = common.RoleAdmin
			}
			log.Infof("standalone: %s (%s) logs in with %s", user.Username, role,
				loginMethods(user.Password != "", len(user.AuthorizedKeys)))
		}
	}
	return fixed, nil
}

// noStandaloneUsersHelp says how to let someone in when standalone mode has no one to: in
// the config file at configPath, if one is used, or else with the quick start.
func noStandaloneUsersHelp(configPath string) string {
	if configPath != "" {
		return fmt.Sprintf("%s has no users, so no one could connect in standalone mode. Add some under users:\n"+
			"  users:\n"+
			"    - username: alice           # logs in with a password\n"+
			"      password: s3cret\n"+
			"      role: admin               # may add users while the machine is served\n"+
			"    - username: bob             # logs in with a key (make one with desk keygen)\n"+
			"      authorized-keys:\n"+
			"        - <public-key>\n"+
			"(The sample from desk serve standalone init has these commented out.)", configPath)
	}
	return "standalone mode needs someone allowed to connect, for example:\n" +
		"  desk serve standalone                         you, with a password typed in\n" +
		"  desk serve standalone --public-key KEY        you, with a key (make one with desk keygen)\n" +
		"  desk serve standalone --config deskconn.yaml  users from a config file (see desk serve standalone init)"
}

// parseUserFlag parses a value of the deprecated --user, username:password.
func parseUserFlag(value string) (serveConfigUser, error) {
	username, password, ok := strings.Cut(value, ":")
	if !ok || username == "" || password == "" {
		// Not the value itself: it holds a password.
		return serveConfigUser{}, errors.New("invalid --user: want username:password")
	}
	return serveConfigUser{Username: username, Password: password}, nil
}

// loginMethods describes how a user with a password, or not, and keys can log in, e.g. "a
// password and 2 keys".
func loginMethods(password bool, keys int) string {
	var methods []string
	if password {
		methods = append(methods, "a password")
	}
	switch keys {
	case 0:
	case 1:
		methods = append(methods, "a key")
	default:
		methods = append(methods, fmt.Sprintf("%d keys", keys))
	}
	return strings.Join(methods, " and ")
}

// registerLocalProcedures registers the CLI-facing procedures on session.
func registerLocalProcedures(session *xconn.Session, deskconnApis *userd.Deskconn,
	clientSessions *userd.ClientSessions, updates *updater, cfgDirectory string) error {
	handlers := map[string]xconn.InvocationHandler{
		common.ProcedureProxyFileOp:      userd.ProxyFileOpHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyStream:      userd.ProxyStreamHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyMachineInfo: userd.ProxyMachineInfoHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyPing:        userd.ProxyPingHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyCat:         userd.ProxyCatHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyVPNStart:    userd.ProxyVPNStartHandler(deskconnApis),
		common.ProcedureProxyVPNStop:     userd.ProxyVPNStopHandler(deskconnApis),
		common.ProcedureVersion: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			return xconn.NewResult(version)
		},
		common.ProcedureConnect: func(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
			realm, err := inv.ArgString(0)
			if err != nil {
				return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
			}
			_, err = clientSessions.EnsureMachineSession(ctx, realm, cfgDirectory)
			if err != nil {
				return xconn.NewResultError(common.ErrOperationFailed, err.Error())
			}
			return xconn.NewResult()
		},
		common.ProcedureDisconnect: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			realm, all, err := parseDisconnect(inv.Kwargs())
			if err != nil {
				return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
			}
			if all {
				clientSessions.DisconnectAll()
			} else {
				clientSessions.Disconnect(realm)
			}
			return xconn.NewResult()
		},
		common.ProcedureConnectedMachines: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			return xconn.NewResult(clientSessions.MachineSessions(), clientSessions.DirectMachines())
		},
		common.ProcedureFeaturesList: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			return featuresResult(deskconnApis)
		},
		common.ProcedureFeaturesSet: func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			data, err := inv.ArgBytes(0)
			if err != nil {
				return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
			}
			var states map[string]bool
			if err := json.Unmarshal(data, &states); err != nil {
				return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
			}
			if err := deskconnApis.SetFeatures(states); err != nil {
				return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
			}
			return featuresResult(deskconnApis)
		},
	}

	maps.Copy(handlers, userd.NewAuth(clientSessions, cfgDirectory).Handlers())
	maps.Copy(handlers, userd.NewMachines(clientSessions, cfgDirectory).Handlers())
	maps.Copy(handlers, userd.LocalUpdateHandlers(updates))
	if xconnd.CanServeLocalFilePaths(cfgDirectory) {
		handlers[common.ProcedureProxyUpload] = userd.ProxyUploadHandler(clientSessions, cfgDirectory)
	}

	for uri, handler := range handlers {
		if resp := session.Register(uri, handler).Send(); resp.Err != nil {
			return resp.Err
		}
	}
	return nil
}

// featuresResult is ProcedureFeaturesList's result: deskconnApis's features, as JSON.
func featuresResult(deskconnApis *userd.Deskconn) *xconn.Result {
	data, err := json.Marshal(deskconnApis.Features())
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return xconn.NewResult(data)
}

// parseDisconnect reads ProcedureDisconnect's kwargs: {"realm": "..."} to disconnect one
// machine, or {"all": true} to disconnect them all. Exactly one of the two is required.
func parseDisconnect(kwargs map[string]any) (realm string, all bool, err error) {
	realmValue, hasRealm := kwargs[common.DisconnectKwargRealm]
	allValue, hasAll := kwargs[common.DisconnectKwargAll]
	switch {
	case hasRealm && hasAll:
		return "", false, errors.New(`give either "realm" or "all", not both`)
	case hasRealm:
		realm, ok := realmValue.(string)
		if !ok || realm == "" {
			return "", false, errors.New(`"realm" must be a non-empty string`)
		}
		return realm, false, nil
	case hasAll:
		if all, ok := allValue.(bool); !ok || !all {
			return "", false, errors.New(`"all" must be true`)
		}
		return "", true, nil
	default:
		return "", false, errors.New(`give either "realm" or "all"`)
	}
}
