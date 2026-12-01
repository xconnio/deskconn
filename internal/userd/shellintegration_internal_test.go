package userd

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// testPath is an environment variable a shell is started with.
const testPath = "PATH=/bin"

func TestShellIntegrationZsh(t *testing.T) {
	s := newShellIntegration(t.TempDir())
	args, env, err := s.apply("/bin/zsh", nil, []string{testPath, "ZDOTDIR=/home/u/.config/zsh"})
	require.NoError(t, err)
	require.Empty(t, args)
	zdotdir := filepath.Join(s.dir, "zsh")
	require.Equal(t, []string{testPath, "DESKCONN_ZDOTDIR=/home/u/.config/zsh", "ZDOTDIR=" + zdotdir}, env)
	require.FileExists(t, filepath.Join(zdotdir, ".zshenv"))

	// No ZDOTDIR of the user's: none to put back.
	_, env, err = s.apply("/bin/zsh", nil, []string{testPath})
	require.NoError(t, err)
	require.Equal(t, []string{testPath, "ZDOTDIR=" + zdotdir}, env)
}

func TestShellIntegrationLeavesOthers(t *testing.T) {
	s := newShellIntegration(t.TempDir())
	for _, c := range []struct {
		command string
		args    []string
	}{
		{"/usr/bin/fish", nil},
		{"/usr/bin/bash", nil},
		{"/bin/zsh", []string{"-lic", `exec "$@"`, "zsh", "bash"}},
	} {
		args, env, err := s.apply(c.command, c.args, nil)
		require.NoError(t, err)
		require.Equal(t, c.args, args)
		require.Nil(t, env)
	}
	require.NoDirExists(t, s.dir)
}
