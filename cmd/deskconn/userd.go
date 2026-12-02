package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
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

// standaloneWebSocketAddress is where standalone mode also serves plain WebSocket, for WAMP
// clients without QUIC or WebTransport. It has no TLS, so it's only on localhost.
const standaloneWebSocketAddress = "127.0.0.1:18082"

// runUserd is the user daemon: the machine's APIs and its connectivity (xconn).
func runUserd(flags userdFlags, standalone bool) {
	detachConsole()

	fixedUsers, err := standaloneAuth(flags, standalone)
	if err != nil {
		serveFatalf("%v", err)
	}
	if (*flags.standaloneCert == "") != (*flags.standaloneKey == "") {
		serveFatalf("--tls-cert and --tls-key go together")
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
			serveFatalf("%s", noStandaloneUsersHelp(flags.configPath))
		}
		if added := count - len(fixedUsers); added > 0 {
			log.Printf("standalone: %d user(s) added since, in %s", added, standaloneUsersFile)
		}
		if !slices.ContainsFunc(fixedUsers, func(user userd.StandaloneUser) bool {
			return user.Role == common.RoleAdmin
		}) {
			log.Warnf("standalone: no %s user, so users can't be added or removed while serving",
				common.RoleAdmin)
		}

		standaloneConfig, err = newStandaloneConfig(cfgDirectory, *flags.standaloneTransport,
			*flags.standaloneQUICAddr, *flags.standaloneWTAddr, *flags.standaloneCert, *flags.standaloneKey)
		if err != nil {
			log.Fatalf("standalone: %v", err)
		}
		standaloneConfig.WebSocketAddress = standaloneWebSocketAddress
		standaloneConfig.Authenticator = standaloneUsers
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
	// Logged in already: desk auth login only tells a daemon that's running.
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
	deskconnApis.SetTerminalHistoryLimits(int(*flags.terminalHistory), int(*flags.terminalHistoryTotal))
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
	if err := registerLocalProcedures(session, deskconnApis, clientSessions, cfgDirectory); err != nil {
		log.Fatalf("failed to register CLI-facing procedures: %v", err)
	}

	// xconn exposes the app layer's machine procedures to remote clients, whichever process
	// registered them. XConn forwards RPC-associated streams; VPN datagrams
	// remain native unordered WebRTC channels.
	xconnApp := &xconnd.App{
		Session: appSession,
		// A session per remote caller, with its authid and authrole, so userd and apps keep
		// each caller's keys and see its role.
		NewSession: func(authID, authRole string) (*xconn.Session, error) {
			base, err := xconn.ConnectInMemoryBase(appRouter, common.LocalRealm, authID, authRole,
				&serializers.MsgPackSerializer{}, 16)
			if err != nil {
				return nil, err
			}
			return xconn.NewSession(base, base.Serializer())
		},
		Prefixes:        append([]string{common.ProcedurePrefix, common.ProcedureAdminPrefix}, common.AppPrefixes()...),
		DatagramChannel: deskconnApis.HandleDatagramChannel,
		Access:          access,
	}
	xconnDone := make(chan struct{})
	common.SafeGo(func() {
		defer close(xconnDone)
		if !standalone {
			cloudConfig, err := deskconn.DaemonCloudConfig(cfgDirectory, deskconnApis.ShowNotification)
			if err != nil {
				log.Fatal(err)
			}
			if err := xconnd.Run(ctx, xconnApp, cloudConfig); err != nil {
				log.Fatal(err)
			}
			return
		}

		// Standalone: serve the machine realm over QUIC and/or WebTransport to the --user and
		// --config users, with no cloud account.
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

// newStandaloneConfig serves the standalone machine realm over transport (see the transport*
// constants) with the certificate in certFile/keyFile, or else a self-signed one kept in
// cfgDirectory, whose fingerprint clients pin with desk machine add --cert-hash.
func newStandaloneConfig(cfgDirectory, transport, quicAddr, wtAddr, certFile,
	keyFile string) (*xconnd.StandaloneConfig, error) {
	var cert tls.Certificate
	var err error
	if certFile != "" {
		cert, err = tls.LoadX509KeyPair(certFile, keyFile)
	} else {
		cert, err = common.LoadOrCreateCertificate(filepath.Join(cfgDirectory, "standalone-cert.pem"),
			filepath.Join(cfgDirectory, "standalone-key.pem"))
	}
	if err != nil {
		return nil, err
	}
	config := &xconnd.StandaloneConfig{
		TLSConfig:  &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		Realm:      common.StandaloneRealm,
		ICEServers: xconnd.ICEServers(),
	}
	if transport == transportQUIC || transport == transportBoth {
		config.QUICAddress = quicAddr
	}
	if transport == transportWebTransport || transport == transportBoth {
		config.WebTransportAddress = wtAddr
	}
	logCertificateHint(config, cert, certFile == "")
	return config, nil
}

// logCertificateHint logs the certificate's fingerprint when the machine serves over TLS (QUIC
// or WebTransport), for clients to pin with --cert-hash. For the generated self-signed
// certificate, which clients can only pin, it logs the whole desk machine add command.
func logCertificateHint(config *xconnd.StandaloneConfig, cert tls.Certificate, selfSigned bool) {
	scheme, address := xconnd.SchemeQUIC, config.QUICAddress
	if address == "" {
		scheme, address = xconnd.SchemeWebTransport, config.WebTransportAddress
	}
	if address == "" {
		return
	}
	fingerprint := common.CertificateFingerprint(cert)
	transport := "QUIC"
	if scheme == xconnd.SchemeWebTransport {
		transport = "WebTransport"
	}
	host, port, err := net.SplitHostPort(address)
	if !selfSigned || err != nil {
		log.Infof("standalone: %s certificate fingerprint (SHA-256) %s, for clients that pin it with --cert-hash",
			transport, fingerprint)
		return
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "<host>"
	}
	log.Infof("standalone: %s is using a self-signed certificate, so add this machine on clients with:", transport)
	log.Infof("  desk machine add <name> --url %s://%s --cert-hash %s",
		scheme, net.JoinHostPort(host, port), fingerprint)
}

// standaloneAuth gathers who may always connect in standalone mode, the --config users and the
// --user ones, checking them. With logLogins set, it logs how each can log in.
func standaloneAuth(flags userdFlags, logLogins bool) ([]userd.StandaloneUser, error) {
	users := slices.Clone(flags.configUsers)
	for _, value := range *flags.standaloneUsers {
		user, err := parseUserFlag(value)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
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
			log.Infof("standalone: user %s (%s) logs in with %s", user.Username, role, loginMethods(user))
		}
	}
	return fixed, nil
}

// noStandaloneUsersHelp says how to let someone in when standalone mode has no one to: in
// the config file at configPath, if one is used, or else with --user.
func noStandaloneUsersHelp(configPath string) string {
	if configPath != "" {
		return fmt.Sprintf("%s has no users, so no one could connect in standalone mode. Add some under users:\n"+
			"  users:\n"+
			"    - username: alice           # logs in with a password\n"+
			"      password: s3cret\n"+
			"    - username: bob             # logs in with a key (make one with desk keygen)\n"+
			"      authorized-keys:\n"+
			"        - <public-key>\n"+
			"(The sample from desk serve init has these commented out.)", configPath)
	}
	return "--mode standalone needs someone allowed to connect, for example:\n" +
		"  desk serve --mode standalone --user alice:s3cret   alice logs in with a password\n" +
		"  desk serve --config deskconn.yaml                  users from a config file, which can also log in\n" +
		"                                                     with keys (see desk serve init)\n" +
		"Repeat --user for more users."
}

// parseUserFlag parses a --user value, username:password. Users who log in with keys are
// listed in a --config file instead.
func parseUserFlag(value string) (serveConfigUser, error) {
	username, password, ok := strings.Cut(value, ":")
	if !ok || username == "" || password == "" {
		// Not the value itself: it holds a password.
		return serveConfigUser{}, errors.New("invalid --user: want username:password")
	}
	return serveConfigUser{Username: username, Password: password}, nil
}

// loginMethods describes how user can log in, e.g. "a password and 2 keys".
func loginMethods(user serveConfigUser) string {
	var methods []string
	if user.Password != "" {
		methods = append(methods, "a password")
	}
	switch n := len(user.AuthorizedKeys); n {
	case 0:
	case 1:
		methods = append(methods, "a key")
	default:
		methods = append(methods, fmt.Sprintf("%d keys", n))
	}
	return strings.Join(methods, " and ")
}

// registerLocalProcedures registers the CLI-facing procedures on session.
func registerLocalProcedures(session *xconn.Session, deskconnApis *userd.Deskconn,
	clientSessions *userd.ClientSessions, cfgDirectory string) error {
	handlers := map[string]xconn.InvocationHandler{
		common.ProcedureProxyFileOp:      userd.ProxyFileOpHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyStream:      userd.ProxyStreamHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyMachineInfo: userd.ProxyMachineInfoHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyPing:        userd.ProxyPingHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyCat:         userd.ProxyCatHandler(clientSessions, cfgDirectory),
		common.ProcedureProxyVPNStart:    userd.ProxyVPNStartHandler(deskconnApis),
		common.ProcedureProxyVPNStop:     userd.ProxyVPNStopHandler(deskconnApis),
		common.ProcedureLogin: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			clientSessions.Login()
			return xconn.NewResult()
		},
		common.ProcedureLogout: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			clientSessions.Logout()
			return xconn.NewResult()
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
			return xconn.NewResult(clientSessions.MachineSessions())
		},
	}

	if xconnd.CanServeLocalFilePaths(cfgDirectory) {
		handlers[common.ProcedureProxyUpload] = userd.ProxyUploadHandler(clientSessions, cfgDirectory)
	}

	for uri, handler := range handlers {
		if resp := session.Register(uri, handler).Execute(); resp.Err != nil {
			return resp.Err
		}
	}
	return nil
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
