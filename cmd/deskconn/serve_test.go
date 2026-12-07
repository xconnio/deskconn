package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"path/filepath"
	"testing"

	"github.com/alecthomas/kingpin/v2"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/terminal"
)

const (
	serveCmd   = "serve"
	flagMode   = "--mode"
	flagConfig = "--config"
)

var (
	yamuxDefault = defaultAddresses[transportYamux] //nolint:gochecknoglobals
	quicDefault  = defaultAddresses[transportQUIC]  //nolint:gochecknoglobals
)

// parseServe parses args as desk's command line, with only desk serve's commands.
func parseServe(t *testing.T, args ...string) (*serveCommands, string) {
	t.Helper()
	app := kingpin.New("desk", "")
	cmds := registerServeCommands(app)
	parsed, err := app.Parse(args)
	require.NoError(t, err, args)
	return cmds, parsed
}

func TestServeHelp(t *testing.T) {
	usage := func(args ...string) string {
		app := kingpin.New("desk", "")
		configureHelp(app)
		registerServeCommands(app)
		var out bytes.Buffer
		app.UsageWriter(&out).ErrorWriter(&out).Terminate(nil)
		_, _ = app.Parse(append(args, "--help"))
		return out.String()
	}

	help := usage(serveCmd)
	for _, command := range []string{modeManaged, modeStandalone} {
		require.Contains(t, help, "\n  "+command+" ", "lists %s", command)
	}
	for _, hidden := range []string{"privileged", "run", "\n  init", flagMode} {
		require.NotContains(t, help, hidden)
	}

	help = usage(serveCmd, modeStandalone)
	for _, flag := range []string{flagConfig, "--username", "--public-key", "ask-password", "\n  init "} {
		require.Contains(t, help, flag)
	}
	require.NotContains(t, help, "\n  run ")
	for _, other := range []string{flagMode, "--transport", "--user=", "--socket", "--terminal-history"} {
		require.NotContains(t, help, other)
	}

	help = usage(serveCmd, modeManaged)
	require.Contains(t, help, "--config")
	require.NotContains(t, help, "--public-key")
}

// noPassword fails the test if a password is asked for.
func noPassword(t *testing.T) func(string) (string, error) {
	return func(username string) (string, error) {
		t.Errorf("asked for %s's password", username)
		return "", errors.New("no password")
	}
}

func TestStandaloneQuickStart(t *testing.T) {
	typed := func(username string) (string, error) { return "pw-" + username, nil }
	settings := func(readPassword func(string) (string, error), args ...string) serveSettings {
		t.Helper()
		cmds, _ := parseServe(t, append([]string{serveCmd, modeStandalone}, args...)...)
		settings, err := cmds.standaloneSettings(readPassword)
		require.NoError(t, err, args)
		require.True(t, settings.standalone)
		require.Equal(t, defaultListeners(), settings.listeners, "the default listeners")
		require.Nil(t, settings.tls, "the self-signed certificate")
		require.Len(t, settings.users, 1)
		require.Equal(t, common.RoleAdmin, settings.users[0].Role, "the one user is an admin")
		return settings
	}

	got := settings(typed)
	require.Equal(t, serveConfigUser{Username: common.CurrentUsername(), Password: "pw-" + common.CurrentUsername(),
		Role: common.RoleAdmin}, got.users[0], "you, password typed in")

	got = settings(typed, "--username", alice)
	require.Equal(t, serveConfigUser{Username: alice, Password: "pw-alice", Role: common.RoleAdmin}, got.users[0])

	got = settings(noPassword(t), "--public-key", testKeyA)
	require.Equal(t, serveConfigUser{Username: common.CurrentUsername(), AuthorizedKeys: []string{testKeyA},
		Role: common.RoleAdmin}, got.users[0], "you, cryptosign, no password asked")

	got = settings(typed, "--username", alice, "--public-key", testKeyA, "--public-key", testKeyB, "--ask-password")
	require.Equal(t, serveConfigUser{Username: alice, Password: "pw-alice", AuthorizedKeys: []string{testKeyA, testKeyB},
		Role: common.RoleAdmin}, got.users[0], "alice, key or password")
}

func TestStandaloneQuickStartRejects(t *testing.T) {
	noTerminal := func(string) (string, error) { return "", errNoPasswordTerminal }
	run := func(readPassword func(string) (string, error), args ...string) error {
		cmds, _ := parseServe(t, append([]string{serveCmd, modeStandalone}, args...)...)
		_, err := cmds.standaloneSettings(readPassword)
		return err
	}

	err := run(noTerminal)
	require.ErrorIs(t, err, errNoPasswordTerminal, "no terminal and no key")
	require.Contains(t, err.Error(), "use --public-key, or a config file: desk serve standalone init")
	require.ErrorIs(t, run(noTerminal, "--public-key", testKeyA, "--ask-password"), errNoPasswordTerminal)

	require.ErrorContains(t, run(noPassword(t), "--public-key", "nothex"), "isn't a public key")
	require.ErrorContains(t, run(noPassword(t), "--public-key", testKeyA, "--username", "a:b"), "can't contain ':'")

	path := writeServeConfig(t, "users:\n  - {username: a, password: x}\n")
	for _, flags := range [][]string{{"--username", alice}, {"--public-key", testKeyA}, {"--ask-password"}} {
		err := run(noPassword(t), append([]string{flagConfig, path}, flags...)...)
		var usage *usageError
		require.ErrorAs(t, err, &usage, flags)
		require.Contains(t, err.Error(), "with --config, users go in the file", flags)
	}
}

func TestStandaloneFromConfig(t *testing.T) {
	path := writeServeConfig(t, "listen:\n  quic: 0.0.0.0:9\nusers:\n  - {username: a, password: x, role: admin}\n")
	cmds, _ := parseServe(t, serveCmd, modeStandalone, flagConfig, path)
	settings, err := cmds.standaloneSettings(noPassword(t))
	require.NoError(t, err)
	require.Equal(t, path, settings.configPath)
	require.Equal(t, []serveListener{{transport: transportQUIC, address: "0.0.0.0:9"}}, settings.listeners)
	require.Equal(t, []serveConfigUser{{Username: "a", Password: "x", Role: common.RoleAdmin}}, settings.users)
}

// legacySettings parses args as plain desk serve's, returning the settings they ask for, whether
// they ask for the privileged helper, and the notices printed.
func legacySettings(t *testing.T, args ...string) (serveSettings, bool, string) {
	t.Helper()
	notices := captureNotices(t)
	cmds, parsed := parseServe(t, append([]string{serveCmd}, args...)...)
	require.Equal(t, cmds.legacy.FullCommand(), parsed)
	settings, privileged, err := cmds.legacyFlags.settings()
	require.NoError(t, err, args)
	return settings, privileged, notices.String()
}

// Every old form still works, printing a notice that names its new form.
func TestLegacyServe(t *testing.T) {
	settings, privileged, notices := legacySettings(t)
	require.False(t, privileged)
	require.False(t, settings.standalone, "plain desk serve is desk serve managed")
	require.Equal(t, "notice: desk serve without a subcommand is deprecated: use desk serve managed\n", notices)

	settings, _, notices = legacySettings(t, flagMode, "user")
	require.False(t, settings.standalone)
	require.Equal(t, "notice: --mode user is deprecated: use desk serve managed\n", notices)

	_, privileged, notices = legacySettings(t, flagMode, "root", "--socket", "s")
	require.True(t, privileged)
	require.Equal(t, "notice: --mode root is deprecated: use desk serve privileged\n", notices)

	settings, _, notices = legacySettings(t, flagMode, "standalone", "--user", "alice:s3cret")
	require.True(t, settings.standalone)
	require.Equal(t, []serveConfigUser{{Username: alice, Password: testPassword}}, settings.users)
	require.Equal(t, []serveListener{
		{transport: transportYamux, address: yamuxDefault},
		{transport: transportQUIC, address: quicDefault},
	}, settings.listeners, "the transports desk serve --mode standalone always served")
	require.Contains(t, notices, "notice: --mode standalone is deprecated: use desk serve standalone")
	require.Contains(t, notices, "notice: --user is deprecated: use desk serve standalone --username NAME")

	settings, _, notices = legacySettings(t, flagMode, "standalone", "--user", "a:b",
		"--transport", "webtransport", "--webtransport-address", "0.0.0.0:7", "--tls-cert", "c", "--tls-key", "k")
	require.Equal(t, []serveListener{{transport: transportWebTransport, address: "0.0.0.0:7"}}, settings.listeners)
	require.Equal(t, &tlsFiles{Cert: "c", Key: "k"}, settings.tls)
	require.Contains(t, notices, "notice: --transport, --webtransport-address, --tls-cert and --tls-key are "+
		"deprecated: use listen: and tls: in a config file")

	settings, _, notices = legacySettings(t, flagMode, "standalone", "--user", "a:b", "--quic-address", "0.0.0.0:5")
	listener, ok := settings.listener(transportQUIC)
	require.True(t, ok)
	require.Equal(t, "0.0.0.0:5", listener.address)
	require.Contains(t, notices, "notice: --quic-address is deprecated")

	settings, _, notices = legacySettings(t, "--terminal-history", "2MiB", "--terminal-history-total", "3MiB")
	require.Equal(t, 2<<20, settings.terminalHistory)
	require.Equal(t, 3<<20, settings.terminalHistoryTotal)
	require.Contains(t, notices, "notice: --terminal-history and --terminal-history-total are deprecated: "+
		"use terminal: in a config file")

	settings, _, _ = legacySettings(t)
	require.Equal(t, terminal.DefaultHistoryLimit, settings.terminalHistory)
	require.Equal(t, terminal.DefaultHistoryTotal, settings.terminalHistoryTotal)
}

func TestLegacyServeConfig(t *testing.T) {
	path := writeServeConfig(t, `
mode: standalone
listen:
  webtransport: 127.0.0.1:2
users:
  - username: alice
    password: s3cret
`)
	settings, _, notices := legacySettings(t, flagConfig, path)
	require.True(t, settings.standalone, "the file's mode:")
	require.Equal(t, []serveListener{{transport: transportWebTransport, address: "127.0.0.1:2"}}, settings.listeners)
	require.Equal(t, []serveConfigUser{{Username: alice, Password: testPassword}}, settings.users)
	require.Equal(t, "notice: desk serve --config is deprecated: use desk serve standalone --config "+path+
		" (without mode: in the file)\n", notices)

	settings, _, _ = legacySettings(t, flagConfig, path, "--webtransport-address", "0.0.0.0:9", "--user", "eve:pw")
	listener, _ := settings.listener(transportWebTransport)
	require.Equal(t, "0.0.0.0:9", listener.address, "flags win")
	require.Len(t, settings.users, 2, "the file's users, and --user's")

	settings, _, _ = legacySettings(t, flagConfig, path, "--transport", "quic", "--transport", "yamux")
	require.Equal(t, []serveListener{
		{transport: transportYamux, address: yamuxDefault},
		{transport: transportQUIC, address: quicDefault},
	}, settings.listeners, "--transport wins over the file")

	// --mode wins over the file's, which doesn't get standalone's settings to managed mode.
	hook := logtest.NewGlobal()
	defer log.StandardLogger().ReplaceHooks(make(log.LevelHooks))
	settings, _, notices = legacySettings(t, flagConfig, path, flagMode, "user")
	require.False(t, settings.standalone)
	require.Empty(t, settings.users)
	require.Contains(t, notices, "use desk serve managed --config")
	require.NotEmpty(t, hook.AllEntries(), "warns the file's standalone settings go unused")

	app := kingpin.New("desk", "")
	cmds := registerServeCommands(app)
	_, err := app.Parse([]string{serveCmd, flagConfig, path, flagMode, serveModeRoot})
	require.NoError(t, err)
	_, _, err = cmds.legacyFlags.settings()
	require.ErrorContains(t, err, "--config is for the managed and standalone modes")
}

func TestLegacyServeWarnsIgnoredAddresses(t *testing.T) {
	path := writeServeConfig(t, "mode: standalone\nlisten:\n  yamux: 127.0.0.1:1\nusers: [{username: a, password: x}]\n")
	warnings := func(args ...string) []string {
		hook := logtest.NewGlobal()
		defer log.StandardLogger().ReplaceHooks(make(log.LevelHooks))
		legacySettings(t, append([]string{flagConfig, path}, args...)...)
		var messages []string
		for _, entry := range hook.AllEntries() {
			messages = append(messages, entry.Message)
		}
		return messages
	}

	require.Equal(t, []string{"--quic-address is ignored: the config's listen: serves only yamux; " +
		"add quic: there or pass --transport"}, warnings("--quic-address", "0.0.0.0:9"))
	require.Empty(t, warnings("--yamux-address", "0.0.0.0:9"), "a transport the config serves")
	require.Empty(t, warnings("--quic-address", "0.0.0.0:9", "--transport", "quic"), "--transport chose")
}

func TestStandaloneHints(t *testing.T) {
	dir := t.TempDir()
	cert, err := common.LoadOrCreateCertificate(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"))
	require.NoError(t, err)
	fingerprint := common.CertificateFingerprint(cert)
	selfSigned := standaloneCertificates{global: cert, selfSigned: true}

	config := &xconnd.StandaloneConfig{QUICAddress: "0.0.0.0:18081", YamuxAddress: yamuxDefault}
	require.Equal(t, "desk machine add <machine> --url quic://<host>:18081 --cert-hash "+fingerprint+" --username alice",
		machineAddCommand(config, selfSigned, alice), "QUIC first, pinning the self-signed certificate")

	issued := standaloneCertificates{global: cert}
	require.Equal(t, "desk machine add <machine> --url quic://<host>:18081",
		machineAddCommand(config, issued, ""), "a CA-issued certificate isn't pinned")

	config = &xconnd.StandaloneConfig{YamuxAddress: "192.0.2.1:18080"}
	require.Equal(t, "desk machine add <machine> --url yamux://192.0.2.1:18080 --username bob",
		machineAddCommand(config, selfSigned, bob), "yamux has nothing to pin")

	config = &xconnd.StandaloneConfig{WebTransportAddress: "0.0.0.0:18082"}
	own := standaloneCertificates{global: cert, selfSigned: true,
		own: map[string]tls.Certificate{transportWebTransport: cert}}
	require.Equal(t, "desk machine add <machine> --url https://<host>:18082",
		machineAddCommand(config, own, ""), "the listener's own certificate is CA-issued")

	hook := logtest.NewGlobal()
	defer log.StandardLogger().ReplaceHooks(make(log.LevelHooks))
	config = &xconnd.StandaloneConfig{YamuxAddress: yamuxDefault}
	logStandaloneHints(config, selfSigned, []serveConfigUser{{Username: bob}, {Username: alice, Role: common.RoleAdmin}})
	var messages []string
	for _, entry := range hook.AllEntries() {
		messages = append(messages, entry.Message)
	}
	require.Equal(t, []string{
		"standalone: on a client:  desk machine add <machine> --url yamux://<host>:18080 --username alice",
		"standalone: alice can add users while this runs:  desk machine user add <machine> <username> --public-key KEY",
	}, messages)

	hook.Reset()
	config = &xconnd.StandaloneConfig{QUICAddress: "0.0.0.0:18081"}
	logStandaloneHints(config, issued, []serveConfigUser{{Username: alice, Role: common.RoleAdmin}})
	require.Equal(t, "standalone: QUIC certificate fingerprint (SHA-256) "+fingerprint+", for clients that pin "+
		"it with --cert-hash", hook.AllEntries()[1].Message, "for a certificate of its own, such as a self-signed one")

	hook.Reset()
	logStandaloneHints(config, selfSigned, []serveConfigUser{{Username: bob}})
	require.Equal(t, "standalone: no admin user, so users can't be added or removed while serving: "+
		"add role: admin to a user in the config file", hook.LastEntry().Message)
}
