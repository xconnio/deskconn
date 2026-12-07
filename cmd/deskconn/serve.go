package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/alecthomas/units"
	log "github.com/sirupsen/logrus"
	"golang.org/x/term"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/terminal"
)

// The modes of the deprecated "desk serve --mode".
const (
	serveModeUser       = "user"
	serveModeStandalone = "standalone"
	serveModeRoot       = "root"
)

// rootdFlags configure the privileged helper (desk serve privileged).
type rootdFlags struct {
	socketPath  *string
	idleTimeout *time.Duration
	detach      *bool
	pidFile     *string
}

// legacyServeFlags are the flags of plain desk serve, before managed and standalone were
// subcommands: kept, hidden, as deprecated aliases of the new forms.
type legacyServeFlags struct {
	mode                 *string
	configPath           *string
	transports           *[]string
	quicAddr             *string
	yamuxAddr            *string
	wtAddr               *string
	tlsCert              *string
	tlsKey               *string
	users                *[]string
	terminalHistory      *units.Base2Bytes
	terminalHistoryTotal *units.Base2Bytes
	rootd                rootdFlags

	// setByUser tells, by flag name, whether a flag was given on the command line.
	setByUser map[string]*bool
}

type serveCommands struct {
	managed    *kingpin.CmdClause
	standalone *kingpin.CmdClause
	// standaloneRun is plain desk serve standalone: the default, so it never has to be named.
	standaloneRun *kingpin.CmdClause
	init          *kingpin.CmdClause
	privileged    *kingpin.CmdClause
	// legacy is plain desk serve, with the deprecated flags: the default, so it never has
	// to be named.
	legacy *kingpin.CmdClause

	managedConfig    *string
	standaloneConfig *string

	// The standalone quick start: one admin user on the default listeners.
	quickUsername    *string
	quickUsernameSet bool
	quickKeys        *[]string
	quickAskPassword *bool

	initPath  *string
	initForce *bool

	rootd       rootdFlags
	legacyFlags legacyServeFlags
}

func registerServeCommands(app *kingpin.Application) *serveCommands {
	cmds := &serveCommands{}
	serveCmd := app.Command("serve", "Run the deskconn daemon, managed through the DeskConn cloud or standalone")

	cmds.managed = serveCmd.Command("managed", "Serve this machine through the DeskConn cloud, to your account")
	cmds.managedConfig = cmds.managed.Flag("config", "YAML file with the daemon's settings; managed mode "+
		"takes only terminal:").String()

	cmds.standalone = serveCmd.Command("standalone", "Serve this machine directly, without the cloud: "+
		"to one user on the default ports, or as a --config file says")
	cmds.standaloneConfig = cmds.standalone.Flag("config", "YAML file with every setting: listeners, "+
		"certificate, users, terminal (see desk serve standalone init); not with the quick-start flags").String()
	cmds.quickUsername = cmds.standalone.Flag("username", "The one user, an admin (default: your login name)").
		IsSetByUser(&cmds.quickUsernameSet).Default(common.CurrentUsername()).String()
	cmds.quickKeys = cmds.standalone.Flag("public-key", "A public key the user logs in with, the hex key "+
		"desk keygen prints; repeat for more. Without one, a password is typed in").Strings()
	cmds.quickAskPassword = cmds.standalone.Flag("ask-password", "Also ask for a password the user can "+
		"log in with, when --public-key is given").Bool()

	cmds.standaloneRun = cmds.standalone.Command("run", "Serve this machine directly").Default().Hidden()
	cmds.init = cmds.standalone.Command("init", "Write a sample config file for desk serve standalone --config")
	cmds.initPath = cmds.init.Arg("path", "Where to write it").Default("deskconn.yaml").String()
	cmds.initForce = cmds.init.Flag("force", "Overwrite the file if it exists").Short('f').Bool()

	// Only desk vpn runs it, through sudo or systemd-run.
	cmds.privileged = serveCmd.Command("privileged", "Run the privileged helper desk vpn starts").Hidden()
	cmds.rootd = registerRootdFlags(cmds.privileged)

	cmds.legacy = serveCmd.Command("run", "Run the daemon (deprecated: use desk serve managed or standalone)").
		Default().Hidden()
	cmds.legacyFlags = registerLegacyServeFlags(cmds.legacy)
	return cmds
}

// registerRootdFlags defines the privileged helper's flags on cmd.
func registerRootdFlags(cmd *kingpin.CmdClause) rootdFlags {
	return rootdFlags{
		socketPath: cmd.Flag("socket", "Unix socket to listen on for the one client the helper serves").
			String(),
		idleTimeout: cmd.Flag("idle-timeout", "Exit if no client connects within this long").
			Default("30s").Duration(),
		// Set by deskconn.LaunchVPNHelper where there's no systemd to run the helper.
		detach:  cmd.Flag("detach", "Run in the background").Hidden().Bool(),
		pidFile: cmd.Flag("pid-file", "Record the helper's pid here").Hidden().String(),
	}
}

// registerLegacyServeFlags defines the deprecated flags of plain desk serve on cmd.
func registerLegacyServeFlags(cmd *kingpin.CmdClause) legacyServeFlags {
	setByUser := map[string]*bool{}
	flag := func(name, help string) *kingpin.FlagClause {
		set := new(bool)
		setByUser[name] = set
		return cmd.Flag(name, help).IsSetByUser(set)
	}
	flags := legacyServeFlags{
		mode: flag("mode", "user, standalone or root (deprecated: desk serve managed, standalone or "+
			"privileged)").Default(serveModeUser).Enum(serveModeUser, serveModeStandalone, serveModeRoot),
		configPath: flag("config", "YAML file to read the mode and settings from (deprecated: "+
			"desk serve managed|standalone --config)").String(),
		transports: flag("transport", "Standalone transport to serve (deprecated: listen: in a config)").
			Default(transportQUIC, transportYamux).Enums(transportQUIC, transportYamux, transportWebTransport),
		quicAddr:  flag("quic-address", "Where to serve QUIC (deprecated: listen: in a config)").String(),
		yamuxAddr: flag("yamux-address", "Where to serve yamux (deprecated: listen: in a config)").String(),
		wtAddr: flag("webtransport-address", "Where to serve WebTransport (deprecated: listen: in a config)").
			String(),
		tlsCert: flag("tls-cert", "TLS certificate (deprecated: tls: in a config)").String(),
		tlsKey:  flag("tls-key", "Private key of --tls-cert (deprecated: tls: in a config)").String(),
		users: flag("user", "username:password (deprecated: desk serve standalone --username, or users: "+
			"in a config)").Envar("DESKCONND_USERS").Strings(),
		terminalHistory: flag("terminal-history", "Output history of each terminal session "+
			"(deprecated: terminal: in a config)").
			Default(units.Base2Bytes(terminal.DefaultHistoryLimit).String()).Bytes(),
		terminalHistoryTotal: flag("terminal-history-total", "Output history of all terminal sessions "+
			"(deprecated: terminal: in a config)").
			Default(units.Base2Bytes(terminal.DefaultHistoryTotal).String()).Bytes(),
		rootd:     registerRootdFlags(cmd),
		setByUser: setByUser,
	}
	return flags
}

// isServeCommand reports whether parsedCmd is one of desk serve's, which find the config
// directory themselves, if they need it.
func (cmds *serveCommands) isServeCommand(parsedCmd string) bool {
	return slices.Contains([]string{cmds.managed.FullCommand(), cmds.standaloneRun.FullCommand(),
		cmds.init.FullCommand(), cmds.privileged.FullCommand(), cmds.legacy.FullCommand()}, parsedCmd)
}

func dispatchServeCommand(parsedCmd string, cmds *serveCommands) bool {
	switch parsedCmd {
	case cmds.init.FullCommand():
		if *cmds.standaloneConfig != "" || cmds.quickUsernameSet || len(*cmds.quickKeys) > 0 || *cmds.quickAskPassword {
			serveFatalf("desk serve standalone init takes only a path and --force")
		}
		if err := writeSampleServeConfig(*cmds.initPath, *cmds.initForce); err != nil {
			serveFatalf("%v", err)
		}
	case cmds.managed.FullCommand():
		settings := newServeSettings(false)
		if *cmds.managedConfig != "" {
			settings = settingsFromConfigFile(*cmds.managedConfig, false)
		}
		runUserd(settings)
	case cmds.standaloneRun.FullCommand():
		settings, err := cmds.standaloneSettings(readNewPassword)
		if err != nil {
			serveFatalf("%v", err)
		}
		runUserd(settings)
	case cmds.privileged.FullCommand():
		runPrivileged(cmds.rootd)
	case cmds.legacy.FullCommand():
		cmds.runLegacy()
	default:
		return false
	}
	return true
}

// runPrivileged runs the privileged helper with flags.
func runPrivileged(flags rootdFlags) {
	if *flags.socketPath == "" {
		serveFatalf("the privileged helper needs --socket")
	}
	runRootd(flags)
}

// settingsFromConfigFile loads the config file at path for desk serve managed or standalone,
// exiting if it's invalid.
func settingsFromConfigFile(path string, standalone bool) serveSettings {
	config, err := loadServeConfig(path)
	if err != nil {
		serveFatalf("%v", err)
	}
	settings, err := config.settings(path, standalone)
	if err != nil {
		serveFatalf("%v", err)
	}
	return settings
}

// errNoPasswordTerminal is the quick start wanting a password with no terminal to type it in.
var errNoPasswordTerminal = errors.New("no terminal to type a password in: use --public-key, " +
	"or a config file: desk serve standalone init")

// standaloneSettings are desk serve standalone's: its --config file's, or the quick start's,
// one admin user on the default listeners. readPassword asks for the user's password.
func (cmds *serveCommands) standaloneSettings(
	readPassword func(username string) (string, error)) (serveSettings, error) {
	if *cmds.standaloneConfig != "" {
		if cmds.quickUsernameSet || len(*cmds.quickKeys) > 0 || *cmds.quickAskPassword {
			return serveSettings{}, &usageError{msg: "--username, --public-key and --ask-password are the " +
				"quick start: with --config, users go in the file"}
		}
		return settingsFromConfigFile(*cmds.standaloneConfig, true), nil
	}

	user := serveConfigUser{Username: *cmds.quickUsername, AuthorizedKeys: *cmds.quickKeys, Role: common.RoleAdmin}
	if user.Username == "" {
		return serveSettings{}, &usageError{msg: "no login name to serve as: pass --username"}
	}
	if len(user.AuthorizedKeys) == 0 || *cmds.quickAskPassword {
		password, err := readPassword(user.Username)
		if err != nil {
			return serveSettings{}, err
		}
		user.Password = password
	}
	if err := checkUsers([]serveConfigUser{user}); err != nil {
		return serveSettings{}, err
	}
	settings := newServeSettings(true)
	settings.users = []serveConfigUser{user}
	return settings, nil
}

// readNewPassword asks for username's new password on the terminal, twice, without echo.
func readNewPassword(username string) (string, error) {
	fd := int(os.Stdin.Fd()) // #nosec
	if !term.IsTerminal(fd) {
		return "", errNoPasswordTerminal
	}
	read := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		password, err := term.ReadPassword(fd)
		fmt.Fprint(os.Stderr, "\r\n")
		return string(password), err
	}
	password, err := read(fmt.Sprintf("Password for %s: ", username))
	if err != nil {
		return "", err
	}
	if password == "" {
		return "", errors.New("the password can't be empty")
	}
	again, err := read("Again, to confirm: ")
	if err != nil {
		return "", err
	}
	if again != password {
		return "", errors.New("the passwords don't match")
	}
	return password, nil
}

// runLegacy runs plain desk serve, with its deprecated flags, as the new form would.
func (cmds *serveCommands) runLegacy() {
	settings, rootd, err := cmds.legacyFlags.settings()
	if err != nil {
		serveFatalf("%v", err)
	}
	if rootd {
		runPrivileged(cmds.legacyFlags.rootd)
		return
	}
	runUserd(settings)
}

// settings are what plain desk serve's flags and --config file ask for, with a notice naming
// the new form of each, or privileged for the root helper (--mode root).
func (flags legacyServeFlags) settings() (serveSettings, bool, error) {
	set := func(name string) bool { return *flags.setByUser[name] }

	mode := *flags.mode
	var config *serveConfig
	if *flags.configPath != "" {
		var err error
		if config, err = loadServeConfig(*flags.configPath); err != nil {
			return serveSettings{}, false, err
		}
		if !set("mode") && config.Mode != "" {
			mode = config.Mode
		}
	}
	if mode == modeManaged {
		mode = serveModeUser
	}

	switch {
	case mode == serveModeRoot:
		notice("--mode root is deprecated: use desk serve privileged")
		if config != nil {
			return serveSettings{}, false, errors.New("--config is for the managed and standalone modes")
		}
		return serveSettings{}, true, nil
	case config != nil:
		newMode := modeManaged
		if mode == serveModeStandalone {
			newMode = modeStandalone
		}
		notice("desk serve --config is deprecated: use desk serve %s --config %s (without mode: in the file)",
			newMode, *flags.configPath)
	case set("mode") && mode == serveModeUser:
		notice("--mode user is deprecated: use desk serve managed")
	case set("mode"):
		notice("--mode standalone is deprecated: use desk serve standalone, with --username and " +
			"--public-key, or with --config (see desk serve standalone init)")
	default:
		notice("desk serve without a subcommand is deprecated: use desk serve managed")
	}

	standalone := mode == serveModeStandalone
	settings := newServeSettings(standalone)
	if config != nil {
		if !standalone && (config.TLS != nil || config.Listen != nil || len(config.Users) > 0) {
			log.Warnf("config: tls, listen and users are only used in standalone mode, not in %s mode", mode)
		}
		settings = config.settingsFor(*flags.configPath, standalone)
		if !standalone {
			settings.tls, settings.listeners, settings.users = nil, defaultListeners(), nil
		}
	}
	if err := flags.apply(&settings, config); err != nil {
		return serveSettings{}, false, err
	}
	return settings, false, nil
}

// apply sets in settings what the deprecated flags given on the command line ask for, over
// the config file's.
func (flags legacyServeFlags) apply(settings *serveSettings, config *serveConfig) error {
	set := func(name string) bool { return *flags.setByUser[name] }
	addresses := map[string]*string{
		transportQUIC: flags.quicAddr, transportYamux: flags.yamuxAddr, transportWebTransport: flags.wtAddr,
	}

	var given []string
	for _, name := range []string{"transport", "quic-address", "yamux-address", "webtransport-address",
		"tls-cert", "tls-key"} {
		if set(name) {
			given = append(given, "--"+name)
		}
	}
	if len(given) > 0 {
		notice("%s deprecated: use listen: and tls: in a config file (see desk serve standalone init)",
			joinFlags(given))
	}

	if set("transport") {
		var listeners []serveListener
		for _, transport := range transports {
			if !slices.Contains(*flags.transports, transport) {
				continue
			}
			listener := serveListener{transport: transport, address: defaultAddresses[transport]}
			if existing, ok := settings.listener(transport); ok {
				listener = *existing
			}
			listeners = append(listeners, listener)
		}
		settings.listeners = listeners
	}
	for _, transport := range transports {
		flag := transport + "-address"
		if !set(flag) {
			continue
		}
		listener, ok := settings.listener(transport)
		if !ok {
			if config != nil && config.Listen != nil {
				var served []string
				for _, listener := range settings.listeners {
					served = append(served, listener.transport)
				}
				log.Warnf("--%s is ignored: the config's listen: serves only %s; add %s: there or pass --transport",
					flag, strings.Join(served, " and "), transport)
			}
			continue
		}
		listener.address = *addresses[transport]
	}

	if set("tls-cert") || set("tls-key") {
		if *flags.tlsCert == "" || *flags.tlsKey == "" {
			return errors.New("--tls-cert and --tls-key go together")
		}
		settings.tls = &tlsFiles{Cert: *flags.tlsCert, Key: *flags.tlsKey}
	}

	if len(*flags.users) > 0 {
		notice("--user is deprecated: use desk serve standalone --username NAME (the password is typed in), " +
			"or users: in a config file")
		for _, value := range *flags.users {
			user, err := parseUserFlag(value)
			if err != nil {
				return err
			}
			settings.users = append(settings.users, user)
		}
	}

	var terminalFlags []string
	if set("terminal-history") {
		terminalFlags = append(terminalFlags, "--terminal-history")
		settings.terminalHistory = int(*flags.terminalHistory)
	}
	if set("terminal-history-total") {
		terminalFlags = append(terminalFlags, "--terminal-history-total")
		settings.terminalHistoryTotal = int(*flags.terminalHistoryTotal)
	}
	if len(terminalFlags) > 0 {
		notice("%s deprecated: use terminal: in a config file", joinFlags(terminalFlags))
	}
	return nil
}

// joinFlags lists flags for a notice: "--a is", "--a and --b are".
func joinFlags(flags []string) string {
	if len(flags) == 1 {
		return flags[0] + " is"
	}
	return strings.Join(flags[:len(flags)-1], ", ") + " and " + flags[len(flags)-1] + " are"
}

// noticeOutput is where notices go.
var noticeOutput io.Writer = os.Stderr //nolint:gochecknoglobals // replaced by tests

// notice prints a one-line notice, such as of a deprecated form and its new one.
func notice(format string, args ...any) {
	fmt.Fprintf(noticeOutput, "notice: "+format+"\n", args...)
}

// serveFatalf reports invalid desk serve usage and exits.
func serveFatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "desk serve: "+format+"\n", args...)
	os.Exit(1)
}
