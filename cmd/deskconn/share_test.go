package main

import (
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/share"
)

func TestShareRuleFlags(t *testing.T) {
	flags := func(recipients []string, downloads int, from, until, expires string) *shareRuleFlags {
		return &shareRuleFlags{recipients: &recipients, downloads: &downloads, from: &from, until: &until, expires: &expires}
	}

	options, err := flags([]string{"a@x.com, b@x.com", "c@x.com"}, 3, "2026-12-02T10:00:00Z", "", "2d").options()
	require.NoError(t, err)
	require.Equal(t, []string{"a@x.com", "b@x.com", "c@x.com"}, options.Recipients)
	require.Equal(t, 3, options.MaxDownloads)
	require.Equal(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), options.NotAfter.UTC())

	for _, bad := range []*shareRuleFlags{
		flags(nil, -1, "", "", ""),
		flags(nil, 0, "tomorrow", "", ""),
		flags(nil, 0, "", "2026-12-02T10:00:00Z", "7d"),
		flags(nil, 0, "", "", "0d"),
		flags(nil, 0, "", "", "-2h"),
	} {
		_, err := bad.options()
		require.Error(t, err)
	}

	duration, err := parseShareDuration("90m")
	require.NoError(t, err)
	require.Equal(t, 90*time.Minute, duration)
}

func TestReadShareSecretGiven(t *testing.T) {
	for want, given := range map[string][]string{
		"hunter2":                   {"hunter2"},
		"DB_USER=app\nDB_PASS=p=ss": {"DB_USER=app", "DB_PASS=p=ss"},
	} {
		got, err := readShareSecret(given)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	for _, bad := range [][]string{{""}, {"one", ""}, {strings.Repeat("x", share.MaxSecret+1)}} {
		_, err := readShareSecret(bad)
		require.Error(t, err)
	}
}

func TestVisibleKeys(t *testing.T) {
	secret := "# OLD=1\nDB_USER=app\r\nexport DB_HOST=db=1\nDB_PASS=x\nTOKEN=y"
	for _, test := range []struct {
		hide []string
		want string
	}{
		{nil, "DB_USER DB_HOST DB_PASS TOKEN"},
		{[]string{"DB_PASS, TOKEN"}, "DB_USER DB_HOST"},
		{[]string{"DB_PASS", "DB_HOST"}, "DB_USER TOKEN"},
	} {
		visible, err := visibleKeys(secret, test.hide)
		require.NoError(t, err)
		require.Equal(t, test.want, strings.Join(visible, " "))
	}

	visible, err := visibleKeys("hunter2", nil)
	require.NoError(t, err)
	require.Empty(t, visible)

	for _, bad := range []string{"DB_PAS", "", "x", "OLD"} {
		_, err := visibleKeys(secret, []string{bad})
		require.Error(t, err, bad)
	}
}

func TestHideRefusesValuesOfSeveralLines(t *testing.T) {
	for _, value := range []string{`"first=1`, `'first=1`, "`first=1", `"a\"`, ` "a`} {
		secret := "N=" + value + "\nsecond=leaked\""
		_, err := visibleKeys(secret, []string{"N"})
		require.Error(t, err, value)
		_, err = visibleKeys(secret, nil)
		require.NoError(t, err, value)
	}
	for _, value := range []string{"", "it's", `"a=b"`, `"a" # it's`, `"a\\"`, `"a\"b"`, "'a'"} {
		visible, err := visibleKeys("N="+value+"\nB=2", []string{"N"})
		require.NoError(t, err, value)
		require.Equal(t, []string{"B"}, visible)
	}
}

func TestShareModes(t *testing.T) {
	parse := func(args ...string) error {
		app := kingpin.New("desk", "")
		cmds := registerShareCommands(app)
		_, err := app.Parse(append([]string{"share"}, args...))
		require.NoError(t, err)
		return runShare(cmds, t.TempDir())
	}
	for _, bad := range []string{"", " b", "a b", "a --list", "a --hide A", "a --hide-all", "--secret ",
		"--secret A=1 --hide B", "--secret N=first=1\nsecond=leaked --hide N", "--secret x --list"} {
		var usage *usageError
		require.ErrorAs(t, parse(strings.Split(bad, " ")...), &usage, "%q", bad)
	}
}
