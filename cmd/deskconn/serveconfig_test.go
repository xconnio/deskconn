package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alecthomas/kingpin/v2"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/terminal"
	"github.com/xconnio/deskconn/internal/userd"
)

func writeServeConfig(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deskconn.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	return path
}

// captureNotices collects the notices printed while the test runs.
func captureNotices(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	previous := noticeOutput
	noticeOutput = &buffer
	t.Cleanup(func() { noticeOutput = previous })
	return &buffer
}

const (
	alice, bob, carol = "alice", "bob", "carol"
	testPassword      = "s3cret"

	testKeyA = "31f195e2b9f3b05d48fc4e4f7dde83bd97582f42d53e6174f66140a039594830"
	testKeyB = "65160c38f1c3fa1d0e9cb1c0d8a7bc2f3b2a4fd4bd1bd2f6e2b9cfb1c3a4d5e6"
)

func TestLoadServeConfig(t *testing.T) {
	tlsKey := "/etc/deskconn/key.pem"
	if runtime.GOOS == goosWindows {
		tlsKey = `C:\deskconn\key.pem`
	}
	path := writeServeConfig(t, `
tls:
  cert: cert.pem
  key: `+tlsKey+`
listen:
  yamux: 0.0.0.0:18080
  quic: 127.0.0.1:28080
  webtransport:
    address: 127.0.0.1:28081
    cert: wt-cert.pem
    key: wt-key.pem
users:
  - username: alice
    password: s3cret
    role: admin
  - username: bob
    authorized-keys:
      - `+testKeyA+`
      - `+testKeyB+`
    role: member
  - username: carol
    password: "with:colon"
terminal:
  history: 1MiB
  history-total: 0
`)
	dir := filepath.Dir(path)
	config, err := loadServeConfig(path)
	require.NoError(t, err)
	require.Equal(t, &tlsFiles{Cert: filepath.Join(dir, "cert.pem"), Key: tlsKey}, config.TLS, "relative to the file")
	require.Equal(t, map[string]serveConfigListener{
		transportYamux: {Address: defaultAddresses[transportYamux]},
		transportQUIC:  {Address: "127.0.0.1:28080"},
		transportWebTransport: {Address: "127.0.0.1:28081",
			TLS: &tlsFiles{Cert: filepath.Join(dir, "wt-cert.pem"), Key: filepath.Join(dir, "wt-key.pem")}},
	}, config.Listen)
	require.Equal(t, []serveConfigUser{
		{Username: alice, Password: testPassword, Role: common.RoleAdmin},
		{Username: bob, AuthorizedKeys: []string{testKeyA, testKeyB}, Role: common.RoleMember},
		{Username: carol, Password: "with:colon"},
	}, config.Users)

	settings, err := config.settings(path, true)
	require.NoError(t, err)
	require.Equal(t, []serveListener{
		{transport: transportYamux, address: defaultAddresses[transportYamux]},
		{transport: transportQUIC, address: "127.0.0.1:28080"},
		{transport: transportWebTransport, address: "127.0.0.1:28081", tls: config.Listen[transportWebTransport].TLS},
	}, settings.listeners)
	require.Equal(t, 1<<20, settings.terminalHistory)
	require.Zero(t, settings.terminalHistoryTotal)
	require.Equal(t, path, settings.configPath)

	empty, err := loadServeConfig(writeServeConfig(t, ""))
	require.NoError(t, err)
	require.Equal(t, serveConfig{}, *empty)
	settings, err = empty.settings("x", true)
	require.NoError(t, err)
	require.Equal(t, defaultListeners(), settings.listeners, "no listen: serves the defaults")
	require.Nil(t, settings.tls, "the self-signed certificate")
	require.Equal(t, terminal.DefaultHistoryLimit, settings.terminalHistory)
	require.Equal(t, terminal.DefaultHistoryTotal, settings.terminalHistoryTotal)

	// A listen: with only some transports serves only those.
	only, err := loadServeConfig(writeServeConfig(t, "listen:\n  webtransport: 0.0.0.0:1\n"))
	require.NoError(t, err)
	settings, err = only.settings("x", true)
	require.NoError(t, err)
	require.Equal(t, []serveListener{{transport: transportWebTransport, address: "0.0.0.0:1"}}, settings.listeners)
}

func TestLoadServeConfigRejects(t *testing.T) {
	for name, test := range map[string]struct{ yaml, want string }{
		"unknown field":       {"listen:\n  yamux: a:1\nfoo: 1\n", "field foo not found"},
		"unknown transport":   {"listen:\n  tcp: 0.0.0.0:1\n", `unknown transport "tcp"`},
		"empty listen":        {"listen: {}\n", "listen: is empty"},
		"listener no address": {"listen:\n  quic:\n    cert: c\n    key: k\n", "quic needs an address"},
		"listener cert alone": {"listen:\n  quic: {address: a:1, cert: c}\n", "listen: quic: needs both cert and key"},
		"listener key alone":  {"listen:\n  webtransport: {address: a:1, key: k}\n", "needs both cert and key"},
		"listener bad field":  {"listen:\n  quic: {address: a:1, tls-cert: c}\n", "field tls-cert not found"},
		"listener a list":     {"listen:\n  quic: [a]\n", "a listener is an address"},
		"yamux with a cert":   {"listen:\n  yamux: {address: a:1, cert: c, key: k}\n", "yamux has no TLS"},
		"tls cert alone":      {"tls:\n  cert: c.pem\n", "tls: needs both cert and key"},
		"tls key alone":       {"tls:\n  key: k.pem\n", "tls: needs both cert and key"},
		"tls unknown field":   {"tls:\n  chain: c.pem\n", "field chain not found"},
		"legacy and new tls": {"tls: {cert: c, key: k}\nlisten:\n  tls-cert: c\n  tls-key: k\n",
			"keep only tls: cert and key"},
		"bad terminal size":    {"terminal:\n  history: lots\n", `terminal: history: invalid size "lots"`},
		"negative size":        {"terminal:\n  history-total: -1\n", "invalid size"},
		"terminal bad field":   {"terminal:\n  scrollback: 1MiB\n", "field scrollback not found"},
		"root mode":            {"mode: root\n", "mode root is started by desk vpn"},
		"bad mode":             {"mode: cloud\n", `invalid mode "cloud"`},
		"no username":          {"users:\n  - password: x\n", "user 1: needs a username"},
		"no password or key":   {"users:\n  - username: alice\n", "needs a password or authorized-keys"},
		"colon username":       {"users:\n  - username: a:b\n    password: x\n", "can't contain ':'"},
		"bad role":             {"users:\n  - {username: a, password: x, role: owner}\n", `invalid role "owner"`},
		"key not hex":          {"users:\n  - username: a\n    authorized-keys: [zz]\n", "isn't a public key"},
		"old standalone block": {"standalone:\n  quic-address: 0.0.0.0:1\n", "field standalone not found"},
		"key for two users": {"users:\n  - {username: a, authorized-keys: [" + testKeyA + "]}\n" +
			"  - {username: b, authorized-keys: [" + strings.ToUpper(testKeyA) + "]}\n", `is already "a"'s`},
		"not a mapping": {"- mode\n", "cannot unmarshal !!seq"},
	} {
		_, err := loadServeConfig(writeServeConfig(t, test.yaml))
		require.ErrorContains(t, err, test.want, name)
	}

	_, err := loadServeConfig(filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)
}

// An older file's listen: tls-cert and tls-key are its tls:, with a notice.
func TestLoadServeConfigLegacyTLS(t *testing.T) {
	notices := captureNotices(t)
	path := writeServeConfig(t, "listen:\n  quic: 0.0.0.0:1\n  tls-cert: c.pem\n  tls-key: k.pem\n")
	config, err := loadServeConfig(path)
	require.NoError(t, err)
	dir := filepath.Dir(path)
	require.Equal(t, &tlsFiles{Cert: filepath.Join(dir, "c.pem"), Key: filepath.Join(dir, "k.pem")}, config.TLS)
	require.Equal(t, map[string]serveConfigListener{transportQUIC: {Address: "0.0.0.0:1"}}, config.Listen)
	require.Contains(t, notices.String(), "move them to tls: cert and key")

	// A listen: with only them served the default transports, and still does.
	config, err = loadServeConfig(writeServeConfig(t, "listen:\n  tls-cert: c.pem\n  tls-key: k.pem\n"))
	require.NoError(t, err)
	require.Nil(t, config.Listen)
}

func TestServeConfigMode(t *testing.T) {
	load := func(yaml string) *serveConfig {
		config, err := loadServeConfig(writeServeConfig(t, yaml))
		require.NoError(t, err)
		return config
	}

	notices := captureNotices(t)
	_, err := load("mode: standalone\n").settings("f.yaml", true)
	require.NoError(t, err, "a mode: that matches the subcommand")
	require.Contains(t, notices.String(), "f.yaml: mode: is no longer needed, desk serve standalone decides it")

	for _, mode := range []string{serveModeUser, modeManaged} {
		_, err = load("mode: "+mode+"\n").settings("f.yaml", false)
		require.NoError(t, err, mode)
	}

	_, err = load("mode: standalone\n").settings("f.yaml", false)
	require.ErrorContains(t, err, "says mode: standalone, but this is desk serve managed")
	_, err = load("mode: user\n").settings("f.yaml", true)
	require.ErrorContains(t, err, "says mode: user, but this is desk serve standalone")
}

func TestServeConfigManagedTakesOnlyTerminal(t *testing.T) {
	for _, yaml := range []string{
		"tls: {cert: c, key: k}\n",
		"listen:\n  yamux: 0.0.0.0:1\n",
		"users:\n  - {username: a, password: x}\n",
	} {
		config, err := loadServeConfig(writeServeConfig(t, yaml))
		require.NoError(t, err)
		_, err = config.settings("f.yaml", false)
		require.ErrorContains(t, err, "desk serve managed takes only terminal:", yaml)
	}

	config, err := loadServeConfig(writeServeConfig(t, "terminal:\n  history: 2MiB\n"))
	require.NoError(t, err)
	settings, err := config.settings("f.yaml", false)
	require.NoError(t, err)
	require.False(t, settings.standalone)
	require.Equal(t, 2<<20, settings.terminalHistory)
	require.Equal(t, terminal.DefaultHistoryTotal, settings.terminalHistoryTotal, "unset: the default")
}

func TestParseSize(t *testing.T) {
	for value, want := range map[string]int{"0": 0, "1024": 1024, "1MiB": 1 << 20, "64MiB": 64 << 20, "1GiB": 1 << 30} {
		size, err := parseSize(value)
		require.NoError(t, err, value)
		require.Equal(t, want, size, value)
	}
	for _, value := range []string{"", "lots", "-5", "1XB"} {
		_, err := parseSize(value)
		require.Error(t, err, value)
	}
}

func TestServeCommandParsing(t *testing.T) {
	const withConfig = "--config x.yaml"
	for subcommand, flagSets := range map[string][]string{
		"":                {"", "--mode user", "--mode root --socket s", withConfig},
		modeManaged:       {"", withConfig},
		modeStandalone:    {"", "--public-key k", withConfig},
		"standalone init": {"", "--force x.yaml"},
		"privileged":      {"--socket s", "--socket s --detach"},
	} {
		want := serveCmd + " " + subcommand
		switch subcommand {
		case "":
			want = serveCmd + " run" // plain desk serve: the hidden default
		case modeStandalone:
			want = serveCmd + " standalone run" // plain desk serve standalone: the hidden default
		}
		for _, flags := range flagSets {
			args := append(append([]string{serveCmd}, strings.Fields(subcommand)...), strings.Fields(flags)...)
			_, parsed := parseServe(t, args...)
			require.Equal(t, want, parsed, args)
		}
	}

	// Each subcommand takes only its own flags.
	for _, args := range []string{
		"serve managed --public-key k",
		"serve managed --transport quic",
		"serve standalone --mode user",
		"serve standalone --user a:b",
		"serve standalone --socket s",
		"serve privileged --config x",
	} {
		app := kingpin.New("desk", "")
		registerServeCommands(app)
		_, err := app.Parse(strings.Fields(args))
		require.Error(t, err, args)
	}
}

func TestWriteSampleServeConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "deskconn.yaml")
	require.NoError(t, writeSampleServeConfig(path, false))

	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != goosWindows { // which has no POSIX permission bits
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	config, err := loadServeConfig(path)
	require.NoError(t, err, "the sample is a valid config")
	require.Empty(t, config.Mode, "the subcommand decides the mode")
	require.Equal(t, &tlsFiles{Cert: "/etc/deskconn/cert.pem", Key: "/etc/deskconn/key.pem"}, config.TLS,
		"written with tls:")
	settings, err := config.settings(path, true)
	require.NoError(t, err)
	require.Equal(t, []serveListener{
		{transport: transportYamux, address: yamuxDefault},
		{transport: transportQUIC, address: quicDefault},
		{transport: transportWebTransport, address: defaultAddresses[transportWebTransport]},
	}, settings.listeners, "every listener, as a plain address")
	require.Equal(t, terminal.DefaultHistoryLimit, settings.terminalHistory, "the defaults, written out")
	require.Equal(t, terminal.DefaultHistoryTotal, settings.terminalHistoryTotal, "the defaults, written out")

	// And so is everything it has commented out, once uncommented: the webtransport listener
	// with its own certificate replacing the plain one.
	uncommented := strings.NewReplacer(
		"  webtransport: 0.0.0.0:18082  # UDP, uses tls:\n", "",
		"  # webtransport:\n", "  webtransport:\n", "  #   address:", "    address:",
		"  #   cert: /etc", "    cert: /etc", "  #   key: /etc", "    key: /etc",
		"# - username:", "- username:", "#   password:", "  password:", "#   role:", "  role:",
		"#   authorized-keys:", "  authorized-keys:", "#     - ", "    - ",
		"65160c38...", testKeyA).Replace(sampleServeConfig)
	config, err = loadServeConfig(writeServeConfig(t, uncommented))
	require.NoError(t, err, uncommented)
	require.NotNil(t, config.Listen[transportWebTransport].TLS, uncommented)
	require.Len(t, config.Listen, 3)
	require.Len(t, config.Users, 2)

	require.NoError(t, os.WriteFile(path, []byte("mine"), 0o644))
	require.Error(t, writeSampleServeConfig(path, false), "keeps an existing file")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "mine", string(data))

	require.NoError(t, writeSampleServeConfig(path, true))
	info, err = os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != goosWindows {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "and --force tightens its mode")
	}
}

func TestParseUserFlag(t *testing.T) {
	user, err := parseUserFlag("alice:s3cret")
	require.NoError(t, err)
	require.Equal(t, serveConfigUser{Username: alice, Password: testPassword}, user)

	user, err = parseUserFlag("carol:pa:ss")
	require.NoError(t, err)
	require.Equal(t, "pa:ss", user.Password, "the password is everything after the first ':'")

	for _, value := range []string{alice, "alice:", ":s3cret", ""} {
		_, err := parseUserFlag(value)
		require.Error(t, err, value)
	}
	_, err = parseUserFlag(alice)
	require.NotContains(t, err.Error(), alice, "doesn't echo the value, which may be a password")
}

func TestStandaloneAuth(t *testing.T) {
	users, err := standaloneAuth([]serveConfigUser{
		{Username: bob, AuthorizedKeys: []string{testKeyA, testKeyB}},
		{Username: carol, Password: "pw", Role: common.RoleAdmin},
	}, false)
	require.NoError(t, err)
	require.Equal(t, []userd.StandaloneUser{
		{Username: bob, AuthorizedKeys: []string{testKeyA, testKeyB}},
		{Username: carol, Password: "pw", Role: common.RoleAdmin},
	}, users)

	_, err = standaloneAuth([]serveConfigUser{{Username: alice, Password: "x"}, {Username: alice, Password: "y"}}, false)
	require.ErrorContains(t, err, "listed twice")

	hook := logtest.NewGlobal()
	defer log.StandardLogger().ReplaceHooks(make(log.LevelHooks))
	_, err = standaloneAuth([]serveConfigUser{{Username: alice, Password: "x", Role: common.RoleAdmin}}, true)
	require.NoError(t, err)
	require.Equal(t, "standalone: alice (admin) logs in with a password", hook.LastEntry().Message)
}

func TestLoginMethods(t *testing.T) {
	require.Equal(t, "a password", loginMethods(true, 0))
	require.Equal(t, "a key", loginMethods(false, 1))
	require.Equal(t, "a password and 2 keys", loginMethods(true, 2))
}

func TestNoStandaloneUsersHelp(t *testing.T) {
	require.Contains(t, noStandaloneUsersHelp(""), "desk serve standalone --public-key KEY")

	help := noStandaloneUsersHelp("deskconn.yaml")
	require.True(t, strings.HasPrefix(help, "deskconn.yaml has no users"), help)

	// The users it shows are a valid config, once given a real key.
	var snippet []string
	for _, line := range strings.Split(help, "\n") {
		if strings.HasPrefix(line, "  ") {
			snippet = append(snippet, strings.TrimPrefix(line, "  "))
		}
	}
	yaml := strings.ReplaceAll(strings.Join(snippet, "\n"), "<public-key>", testKeyA)
	config, err := loadServeConfig(writeServeConfig(t, yaml))
	require.NoError(t, err, yaml)
	require.Len(t, config.Users, 2)
	require.Equal(t, common.RoleAdmin, config.Users[0].Role, "one can add users")
}
