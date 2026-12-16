//go:build linux || darwin

package terminal

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDescribeCommand(t *testing.T) {
	for _, tc := range []struct {
		name string // empty: the program's own
		args []string
		want string
	}{
		{"", []string{"vim", "secret.txt"}, "vim"},
		{"", []string{"mysql", "-phunter2"}, "mysql"},
		{"", []string{"/home/me/.cargo/bin/cargo", "test", "--", "name"}, "cargo test"},
		{"", []string{"cargo", "+nightly", "test"}, "cargo"},
		{"", []string{"git", "-c", "http.extraHeader=token"}, "git"},
		{"", []string{"go"}, "go"},
		{"npm run dev --to", []string{"npm run dev --token=x"}, "npm"},
		{"node-MainThread", []string{"/usr/bin/node", "server.js"}, "node"},
		{"tmux: client", []string{"tmux", "attach"}, "tmux"},
	} {
		name := tc.name
		if name == "" {
			name = filepath.Base(tc.args[0])
		}
		require.Equal(t, tc.want, describeCommand(name, tc.args), "%q %q", name, tc.args)
	}
	require.Empty(t, describeCommand("", nil))
}
