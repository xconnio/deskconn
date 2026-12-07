package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/units"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/terminal"
)

// Standalone transports: the keys of a config's listen:.
const (
	transportQUIC         = "quic"
	transportYamux        = "yamux"
	transportWebTransport = "webtransport"
)

// transports are the standalone transports, in the order they're listed and served.
var transports = []string{transportYamux, transportQUIC, transportWebTransport} //nolint:gochecknoglobals

// defaultAddresses are where each transport is served when nothing else says where.
var defaultAddresses = map[string]string{ //nolint:gochecknoglobals
	transportYamux:        "0.0.0.0:18080",
	transportQUIC:         "0.0.0.0:18081",
	transportWebTransport: "0.0.0.0:18082",
}

// The legacy listen: keys that named the certificate before tls: did.
const (
	legacyListenTLSCert = "tls-cert"
	legacyListenTLSKey  = "tls-key"
)

// serveConfig is the --config file of desk serve managed or standalone: every setting of
// the mode it's given to. The subcommand decides the mode, so mode: is only accepted, from an
// older file, if it agrees.
type serveConfig struct {
	Mode     string                         `yaml:"mode"`
	TLS      *tlsFiles                      `yaml:"tls"`
	Listen   map[string]serveConfigListener `yaml:"listen"`
	Users    []serveConfigUser              `yaml:"users"`
	Terminal *serveConfigTerminal           `yaml:"terminal"`
}

// tlsFiles are a certificate and its private key, PEM files; relative paths in a config are
// relative to it.
type tlsFiles struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// serveConfigListener is one transport of listen:, served at Address: a plain address, or
// an object that names the listener's own certificate as well.
type serveConfigListener struct {
	Address string
	TLS     *tlsFiles
}

// UnmarshalYAML reads a listener as a plain address, or as {address, cert, key}.
func (listener *serveConfigListener) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		return node.Decode(&listener.Address)
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a listener is an address, or address, cert and key", node.Line)
	}
	var files tlsFiles
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		var target *string
		switch key.Value {
		case "address":
			target = &listener.Address
		case "cert":
			target = &files.Cert
		case "key":
			target = &files.Key
		default:
			return fmt.Errorf("line %d: field %s not found in a listener: want address, cert and key",
				key.Line, key.Value)
		}
		if err := value.Decode(target); err != nil {
			return err
		}
	}
	if files != (tlsFiles{}) {
		listener.TLS = &files
	}
	return nil
}

// serveConfigTerminal bounds the output history of persistent terminal sessions (see
// terminal.Manager.SetHistoryLimits), as sizes such as 1MiB.
type serveConfigTerminal struct {
	History      string `yaml:"history"`
	HistoryTotal string `yaml:"history-total"`
}

// serveConfigUser may connect in standalone mode with its password, any of its authorized
// keys, or either, as the user it is with its role: admin, who may also add and remove users
// through the API, or member, the default.
type serveConfigUser struct {
	Username       string   `yaml:"username"`
	Password       string   `yaml:"password"`
	AuthorizedKeys []string `yaml:"authorized-keys"`
	Role           string   `yaml:"role"`
}

// serveListener is a transport served at address, with its own certificate or, if nil, the
// global one.
type serveListener struct {
	transport string
	address   string
	tls       *tlsFiles
}

// serveSettings are what the user daemon runs with, from a config file, the quick-start
// flags or the deprecated flags of plain desk serve.
type serveSettings struct {
	standalone bool
	// configPath is the --config file the settings came from, if any.
	configPath string

	// For standalone mode: the certificate of every TLS listener without its own (nil: the
	// machine's self-signed one), the listeners and who may connect.
	tls       *tlsFiles
	listeners []serveListener
	users     []serveConfigUser

	terminalHistory      int
	terminalHistoryTotal int
}

// newServeSettings are the defaults: QUIC and yamux on their usual addresses and the default
// terminal history.
func newServeSettings(standalone bool) serveSettings {
	return serveSettings{
		standalone:           standalone,
		listeners:            defaultListeners(),
		terminalHistory:      terminal.DefaultHistoryLimit,
		terminalHistoryTotal: terminal.DefaultHistoryTotal,
	}
}

// defaultListeners are served without a listen: saying otherwise: yamux and QUIC.
func defaultListeners() []serveListener {
	return []serveListener{
		{transport: transportYamux, address: defaultAddresses[transportYamux]},
		{transport: transportQUIC, address: defaultAddresses[transportQUIC]},
	}
}

// listener returns the listener of transport, if it's served.
func (settings *serveSettings) listener(transport string) (*serveListener, bool) {
	for i := range settings.listeners {
		if settings.listeners[i].transport == transport {
			return &settings.listeners[i], true
		}
	}
	return nil, false
}

// loadServeConfig reads and checks the --config file at path. Relative certificate paths in
// it are taken relative to the file.
func loadServeConfig(path string) (*serveConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	var config serveConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := config.moveLegacyTLS(path); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := config.check(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	resolve := func(files *tlsFiles) {
		if files == nil {
			return
		}
		for _, file := range []*string{&files.Cert, &files.Key} {
			if *file != "" && !filepath.IsAbs(*file) {
				*file = filepath.Join(dir, *file)
			}
		}
	}
	resolve(config.TLS)
	for _, listener := range config.Listen {
		resolve(listener.TLS)
	}

	if slices.ContainsFunc(config.Users, func(user serveConfigUser) bool { return user.Password != "" }) {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
			log.Warnf("config %s has passwords but other users can read it (chmod 600 it)", path)
		}
	}
	return &config, nil
}

// moveLegacyTLS moves listen:'s tls-cert and tls-key, where older files name the
// certificate, to tls:.
func (config *serveConfig) moveLegacyTLS(path string) error {
	cert, hasCert := config.Listen[legacyListenTLSCert]
	key, hasKey := config.Listen[legacyListenTLSKey]
	if !hasCert && !hasKey {
		return nil
	}
	if config.TLS != nil {
		return errors.New("listen: has tls-cert and tls-key, the old form of tls:, which is given too: " +
			"keep only tls: cert and key")
	}
	notice("%s: listen: tls-cert and tls-key are deprecated: move them to tls: cert and key", path)
	config.TLS = &tlsFiles{Cert: cert.Address, Key: key.Address}
	delete(config.Listen, legacyListenTLSCert)
	delete(config.Listen, legacyListenTLSKey)
	// What older files meant by a listen: with only the certificate: the default transports.
	if len(config.Listen) == 0 {
		config.Listen = nil
	}
	return nil
}

func (config *serveConfig) check() error {
	switch config.Mode {
	case "", modeManaged, serveModeUser, modeStandalone:
	case serveModeRoot:
		return errors.New("mode root is started by desk vpn, not from a config")
	default:
		return fmt.Errorf("invalid mode %q: leave it out, desk serve managed or standalone decides it", config.Mode)
	}

	if err := checkTLSFiles("tls:", config.TLS); err != nil {
		return err
	}
	if config.Listen != nil && len(config.Listen) == 0 {
		return errors.New("listen: is empty: list a transport (yamux, quic, webtransport), " +
			"or leave listen: out to serve yamux and quic on their default ports")
	}
	for name, listener := range config.Listen {
		if !slices.Contains(transports, name) {
			return fmt.Errorf("listen: unknown transport %q: want %s", name, strings.Join(transports, ", "))
		}
		if listener.Address == "" {
			return fmt.Errorf("listen: %s needs an address (host:port)", name)
		}
		if listener.TLS != nil && name == transportYamux {
			return errors.New("listen: yamux has no TLS, so takes no cert or key")
		}
		if err := checkTLSFiles("listen: "+name+":", listener.TLS); err != nil {
			return err
		}
	}
	if _, _, err := config.Terminal.limits(); err != nil {
		return err
	}
	return checkUsers(config.Users)
}

// checkTLSFiles checks the certificate where says it is: both cert and key, or neither.
func checkTLSFiles(where string, files *tlsFiles) error {
	if files != nil && (files.Cert == "" || files.Key == "") {
		return fmt.Errorf("%s needs both cert and key", where)
	}
	return nil
}

// limits are terminal:'s history and history-total in bytes, the defaults where unset.
func (t *serveConfigTerminal) limits() (history, total int, err error) {
	history, total = terminal.DefaultHistoryLimit, terminal.DefaultHistoryTotal
	if t == nil {
		return history, total, nil
	}
	for _, setting := range []struct {
		name   string
		value  string
		target *int
	}{{"history", t.History, &history}, {"history-total", t.HistoryTotal, &total}} {
		if setting.value == "" {
			continue
		}
		size, err := parseSize(setting.value)
		if err != nil {
			return 0, 0, fmt.Errorf("terminal: %s: %w", setting.name, err)
		}
		*setting.target = size
	}
	return history, total, nil
}

// parseSize parses a size such as 1MiB, or a plain number of bytes.
func parseSize(value string) (int, error) {
	if n, err := strconv.Atoi(value); err == nil && n >= 0 {
		return n, nil
	}
	size, err := units.ParseBase2Bytes(value)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("invalid size %q: want a size such as 1MiB, or 0 for none", value)
	}
	return int(size), nil
}

// settings are what config sets for desk serve standalone, or desk serve managed, which only
// takes terminal:.
func (config *serveConfig) settings(path string, standalone bool) (serveSettings, error) {
	if err := config.checkMode(path, standalone); err != nil {
		return serveSettings{}, err
	}
	if !standalone && (config.TLS != nil || config.Listen != nil || len(config.Users) > 0) {
		return serveSettings{}, fmt.Errorf("config %s: desk serve managed takes only terminal:; "+
			"tls:, listen: and users: are for desk serve standalone", path)
	}
	return config.settingsFor(path, standalone), nil
}

// checkMode accepts an older file's mode: if it's the subcommand's, with a notice to remove it.
func (config *serveConfig) checkMode(path string, standalone bool) error {
	if config.Mode == "" {
		return nil
	}
	mode := modeManaged
	if config.Mode == modeStandalone {
		mode = modeStandalone
	}
	want := modeManaged
	if standalone {
		want = modeStandalone
	}
	if mode != want {
		return fmt.Errorf("config %s says mode: %s, but this is desk serve %s: remove mode:, "+
			"the subcommand decides it", path, config.Mode, want)
	}
	notice("%s: mode: is no longer needed, desk serve %s decides it: remove it", path, want)
	return nil
}

// settingsFor are the settings config sets, without checking they're the mode's.
func (config *serveConfig) settingsFor(path string, standalone bool) serveSettings {
	settings := newServeSettings(standalone)
	settings.configPath = path
	settings.tls = config.TLS
	if config.Listen != nil {
		settings.listeners = nil
		for _, transport := range transports {
			if listener, ok := config.Listen[transport]; ok {
				settings.listeners = append(settings.listeners,
					serveListener{transport: transport, address: listener.Address, tls: listener.TLS})
			}
		}
	}
	settings.users = config.Users
	// Checked when the config was loaded.
	settings.terminalHistory, settings.terminalHistoryTotal, _ = config.Terminal.limits()
	return settings
}

// checkUsers checks who may connect in standalone mode, from a config or the quick start.
func checkUsers(users []serveConfigUser) error {
	usernames := make(map[string]bool, len(users))
	keys := map[string]string{}
	for i, user := range users {
		switch {
		case user.Username == "":
			return fmt.Errorf("user %d: needs a username", i+1)
		case strings.Contains(user.Username, ":"):
			return fmt.Errorf("user %q: a username can't contain ':'", user.Username)
		case usernames[user.Username]:
			return fmt.Errorf("user %q: listed twice", user.Username)
		case user.Password == "" && len(user.AuthorizedKeys) == 0:
			return fmt.Errorf("user %q: needs a password or authorized-keys", user.Username)
		case user.Role != "" && user.Role != common.RoleAdmin && user.Role != common.RoleMember:
			return fmt.Errorf("user %q: invalid role %q: want %s or %s", user.Username, user.Role,
				common.RoleAdmin, common.RoleMember)
		}
		for _, key := range user.AuthorizedKeys {
			if !common.IsPublicKey(key) {
				return fmt.Errorf("user %q: key %q isn't a public key (%d hex digits, see desk keygen)",
					user.Username, key, 2*ed25519.PublicKeySize)
			}
			// A key logs in as its user: one listed for two users would be either.
			if owner, ok := keys[strings.ToLower(key)]; ok {
				return fmt.Errorf("user %q: key %s is already %q's", user.Username, key, owner)
			}
			keys[strings.ToLower(key)] = user.Username
		}
		usernames[user.Username] = true
	}
	return nil
}

// sampleServeConfig is what desk serve standalone init writes: every standalone setting, with its default.
const sampleServeConfig = `# Config for "desk serve standalone --config <this file>": this machine served directly
# to the users below, without the DeskConn cloud.

# The certificate every TLS listener (quic, webtransport) uses, PEM files; relative paths
# are relative to this file. Remove tls: to use the machine's self-signed certificate,
# generated once and kept in ~/.deskconn, which clients pin (desk machine add --cert-hash).
tls:
  cert: /etc/deskconn/cert.pem
  key: /etc/deskconn/key.pem

# Each transport listed is served; leave one out to turn it off.
listen:
  yamux: 0.0.0.0:18080         # TCP, no TLS
  quic: 0.0.0.0:18081          # UDP, uses tls:
  webtransport: 0.0.0.0:18082  # UDP, uses tls:
  # A listener can have its own certificate instead; cert and key are both required
  # (browsers only take a self-signed WebTransport certificate valid for at most 14 days):
  # webtransport:
  #   address: 0.0.0.0:18082
  #   cert: /etc/letsencrypt/live/desk.example.com/fullchain.pem
  #   key: /etc/letsencrypt/live/desk.example.com/privkey.pem

# Who may connect: with a password, or with the private key matching any of a user's public
# keys (make a pair with "desk keygen"). Admins may also add and remove users while the
# machine is served (desk machine user add); the others, and the users added so, are members.
users:
  # - username: alice
  #   password: change-me
  #   role: admin
  # - username: bob
  #   authorized-keys:
  #     - 65160c38...

# Output history of persistent terminal sessions: what each keeps to restore its screen
# with on attaching again (0 keeps none), and what they all may keep.
terminal:
  history: 16MiB
  history-total: 256MiB
`

// writeSampleServeConfig writes sampleServeConfig to path, readable only by its owner since
// it's where passwords go. It refuses to replace an existing file unless force is set.
func writeSampleServeConfig(path string, force bool) error {
	if !force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists (--force to overwrite it)", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(sampleServeConfig), 0o600); err != nil {
		return err
	}
	// WriteFile keeps the mode of a file it overwrites.
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	// The full path, so the command works from anywhere (e.g. in the service's ExecStart).
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	fmt.Printf("Wrote a sample config to %s. Set its tls: certificate (or remove tls: for a self-signed "+
		"one) and add your users to it, then run:\n"+
		"  desk serve standalone --config %s\n", path, path)
	return nil
}
