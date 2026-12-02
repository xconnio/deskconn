package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/alecthomas/units"
	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/terminal"
)

// What "desk serve" runs (--mode).
const (
	serveModeUser       = "user"
	serveModeStandalone = "standalone"
	serveModeRoot       = "root"
)

// Standalone transports (--transport).
const (
	transportQUIC         = "quic"
	transportYamux        = "yamux"
	transportWebTransport = "webtransport"
)

// userdFlags configure the user daemon (desk serve --mode user or standalone).
type userdFlags struct {
	standaloneTransports *[]string
	standaloneQUICAddr   *string
	standaloneYamuxAddr  *string
	standaloneWTAddr     *string
	standaloneCert       *string
	standaloneKey        *string
	standaloneUsers      *[]string

	// terminalHistory and terminalHistoryTotal bound the output history of persistent
	// terminal sessions (see terminal.Manager.SetHistoryLimits).
	terminalHistory      *units.Base2Bytes
	terminalHistoryTotal *units.Base2Bytes

	// configPath and configUsers are the --config file and its users (see serveCommands.apply).
	configPath  string
	configUsers []serveConfigUser
}

// rootdFlags configure the root helper (desk serve --mode root).
type rootdFlags struct {
	socketPath  *string
	idleTimeout *time.Duration
	detach      *bool
	pidFile     *string
}

type serveCommands struct {
	run  *kingpin.CmdClause
	init *kingpin.CmdClause

	initPath  *string
	initForce *bool

	mode       *string
	configPath *string
	userd      userdFlags
	rootd      rootdFlags

	// setByUser tells, by flag name, whether a flag a --config file can also set was given
	// on the command line, which then wins over the file.
	setByUser map[string]*bool
}

func registerServeCommands(app *kingpin.Application) *serveCommands {
	serveCmd := app.Command("serve", "Run the deskconn daemon: the user daemon, or the root helper for desk vpn")
	// "desk serve [<flags>]" runs the daemon: run is the default, so it never has to be named.
	runCmd := serveCmd.Command("run", "Run the daemon; the default, so \"desk serve [<flags>]\" is the same").Default()
	initCmd := serveCmd.Command("init", "Write a sample config file for desk serve --config")
	initPath := initCmd.Arg("path", "Where to write it").Default("deskconn.yaml").String()
	initForce := initCmd.Flag("force", "Overwrite the file if it exists").Short('f').Bool()

	setByUser := map[string]*bool{}
	flag := func(name, help string) *kingpin.FlagClause {
		set := new(bool)
		setByUser[name] = set
		return runCmd.Flag(name, help).IsSetByUser(set)
	}

	mode := flag("mode", "What to run: user (the machine's APIs and its connectivity, through the "+
		"cloud), standalone (the same, served directly over --transport to the --user and --config users "+
		"instead of through the cloud) or root (the privileged backend for desk vpn, started on "+
		"demand via sudo)").
		Default(serveModeUser).Enum(serveModeUser, serveModeStandalone, serveModeRoot)

	userd := userdFlags{
		standaloneTransports: flag("transport", "Standalone transport to serve: quic, yamux or "+
			"webtransport; repeat for more").
			Default(transportQUIC, transportYamux).Enums(transportQUIC, transportYamux, transportWebTransport),
		standaloneQUICAddr: flag("quic-address", "Where to serve QUIC in standalone mode (host:port, UDP)").
			Default("0.0.0.0:18081").String(),
		standaloneYamuxAddr: flag("yamux-address", "Where to serve yamux in standalone mode (host:port, "+
			"TCP, without TLS)").Default("0.0.0.0:18080").String(),
		standaloneWTAddr: flag("webtransport-address", "Where to serve WebTransport in standalone mode "+
			"(host:port, UDP)").Default("0.0.0.0:18082").String(),
		standaloneCert: flag("tls-cert", "TLS certificate (PEM) for standalone mode; without it, a "+
			"self-signed one is generated and kept in the config directory").String(),
		standaloneKey: flag("tls-key", "Private key (PEM) of --tls-cert").String(),
		standaloneUsers: runCmd.Flag("user", "username:password allowed to connect in standalone mode; repeat for "+
			"more. Users who log in with keys go in a --config file (see desk serve init)").
			Envar("DESKCONND_USERS").Strings(),
		terminalHistory: runCmd.Flag("terminal-history", "Output history each persistent terminal session "+
			"keeps, to restore its screen with on attaching again; 0 keeps none").
			Default(units.Base2Bytes(terminal.DefaultHistoryLimit).String()).Bytes(),
		terminalHistoryTotal: runCmd.Flag("terminal-history-total", "Output history all persistent terminal "+
			"sessions may keep: once it's spent, new sessions get less, then none starts").
			Default(units.Base2Bytes(terminal.DefaultHistoryTotal).String()).Bytes(),
	}
	configPath := runCmd.Flag("config", "YAML file to read the mode and the standalone settings from (see "+
		"the README); flags given as well override it, and --user adds to its users").
		String()

	rootd := rootdFlags{
		socketPath: runCmd.Flag("socket", "Unix socket to listen on for the one client the root helper "+
			"serves (--mode root)").String(),
		idleTimeout: runCmd.Flag("idle-timeout", "Exit the root helper if no client connects within this long "+
			"(--mode root)").Default("30s").Duration(),
		// Set by deskconn.LaunchVPNHelper where there's no systemd to run the root helper.
		detach:  runCmd.Flag("detach", "Run the root helper in the background (--mode root)").Hidden().Bool(),
		pidFile: runCmd.Flag("pid-file", "Record the root helper's pid here (--mode root)").Hidden().String(),
	}

	return &serveCommands{
		run:        runCmd,
		init:       initCmd,
		initPath:   initPath,
		initForce:  initForce,
		mode:       mode,
		configPath: configPath,
		userd:      userd,
		rootd:      rootd,
		setByUser:  setByUser,
	}
}

func dispatchServeCommand(parsedCmd string, cmds *serveCommands) bool {
	if parsedCmd == cmds.init.FullCommand() {
		if err := writeSampleServeConfig(*cmds.initPath, *cmds.initForce); err != nil {
			serveFatalf("%v", err)
		}
		return true
	}
	if parsedCmd != cmds.run.FullCommand() {
		return false
	}
	if *cmds.configPath != "" {
		// A config can't set mode root, so only the flag can have.
		if *cmds.mode == serveModeRoot {
			serveFatalf("--config is for the user and standalone modes")
		}
		cmds.userd.configPath = *cmds.configPath
		config, err := loadServeConfig(*cmds.configPath)
		if err != nil {
			serveFatalf("%v", err)
		}
		cmds.apply(config)
	}
	switch *cmds.mode {
	case serveModeRoot:
		if *cmds.rootd.socketPath == "" {
			serveFatalf("--mode root needs --socket")
		}
		runRootd(cmds.rootd)
	default:
		runUserd(cmds.userd, *cmds.mode == serveModeStandalone)
	}
	return true
}

// serveFatalf reports invalid desk serve usage and exits.
func serveFatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "desk serve: "+format+"\n", args...)
	os.Exit(1)
}

// apply sets the flags not given on the command line from config, and adds its users to
// those given.
func (cmds *serveCommands) apply(config *serveConfig) {
	set := func(name string, target *string, value string) {
		if value != "" && !*cmds.setByUser[name] {
			*target = value
		}
	}
	set("mode", cmds.mode, config.Mode)
	if transports := config.Listen.transports(); len(transports) > 0 && !*cmds.setByUser["transport"] {
		*cmds.userd.standaloneTransports = transports
	}
	set("quic-address", cmds.userd.standaloneQUICAddr, config.Listen.QUIC)
	set("yamux-address", cmds.userd.standaloneYamuxAddr, config.Listen.Yamux)
	set("webtransport-address", cmds.userd.standaloneWTAddr, config.Listen.WebTransport)
	set("tls-cert", cmds.userd.standaloneCert, config.Listen.TLSCert)
	set("tls-key", cmds.userd.standaloneKey, config.Listen.TLSKey)
	cmds.warnIgnoredAddresses(config.Listen.transports())

	// Kept apart from --user's: a config says which is a password and which a key.
	cmds.userd.configUsers = config.Users

	if *cmds.mode != serveModeStandalone && (config.Listen != serveConfigListen{} || len(config.Users) > 0) {
		log.Warnf("config: listen and users are only used in standalone mode, not in %s mode", *cmds.mode)
	}
}

// warnIgnoredAddresses warns about each address flag given for a transport the config's listen:
// leaves out, when it chose the transports: that transport isn't served, so the flag does
// nothing.
func (cmds *serveCommands) warnIgnoredAddresses(configTransports []string) {
	if len(configTransports) == 0 || *cmds.setByUser["transport"] {
		return
	}
	for _, transport := range []string{transportQUIC, transportYamux, transportWebTransport} {
		flag := transport + "-address"
		if *cmds.setByUser[flag] && !slices.Contains(configTransports, transport) {
			log.Warnf("--%s is ignored: the config's listen: serves only %s; add %s: there or pass --transport",
				flag, strings.Join(configTransports, " and "), transport)
		}
	}
}
