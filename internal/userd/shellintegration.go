package userd

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// shellIntegrationFiles are the startup files that have a persistent terminal's shell set its
// title, which a terminal shows on the session's tab. Without them, a shell sets no title unless
// the user's own startup files do, as zsh's on macOS don't. Only zsh, macOS's shell, has them
// for now.
//
//go:embed shellintegration/zsh/.zshenv
var shellIntegrationFiles embed.FS

// shellIntegration writes the shell integration's files under dir as the shells read them.
type shellIntegration struct {
	dir string
}

func newShellIntegration(cfgDirectory string) *shellIntegration {
	return &shellIntegration{dir: filepath.Join(cfgDirectory, "shell-integration")}
}

// apply returns command's args and env with the integration for its shell, or them as they
// are for a shell it has none for, or a command run with args of its own. A nil env is the
// daemon's own environment.
func (s *shellIntegration) apply(command string, args, env []string) ([]string, []string, error) {
	if len(args) > 0 {
		return args, env, nil
	}
	if filepath.Base(command) != "zsh" {
		return args, env, nil
	}
	if err := s.write(); err != nil {
		return args, env, err
	}
	if env == nil {
		env = os.Environ()
	}
	// zsh reads .zshenv from ZDOTDIR, which ours puts back as the user had it.
	var zdotdir *string
	kept := make([]string, 0, len(env)+2)
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "ZDOTDIR":
			zdotdir = &value
		case "DESKCONN_ZDOTDIR":
		default:
			kept = append(kept, kv)
		}
	}
	if zdotdir != nil {
		kept = append(kept, "DESKCONN_ZDOTDIR="+*zdotdir)
	}
	kept = append(kept, "ZDOTDIR="+filepath.Join(s.dir, "zsh"))
	return args, kept, nil
}

// write writes the integration's files, as they are in this build, unless they are already.
func (s *shellIntegration) write() error {
	return fs.WalkDir(shellIntegrationFiles, "shellintegration", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := shellIntegrationFiles.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(s.dir, strings.TrimPrefix(path, "shellintegration/"))
		if existing, err := os.ReadFile(target); err == nil && string(existing) == string(data) { //nolint:gosec
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("write shell integration: %w", err)
		}
		// Through a file of its own, as sessions can start together.
		tmp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*")
		if err != nil {
			return fmt.Errorf("write shell integration: %w", err)
		}
		_, err = tmp.Write(data)
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), target)
		}
		if err != nil {
			_ = os.Remove(tmp.Name())
			return fmt.Errorf("write shell integration: %w", err)
		}
		return nil
	})
}
