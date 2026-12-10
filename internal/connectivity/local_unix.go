//go:build !windows

package connectivity

import (
	"context"
	"os"
	"syscall"

	api "github.com/xconnio/xconn/bindings/go"
)

// listenAppLayer serves the local realm on a Unix socket only its owner can connect to,
// whatever umask the daemon runs with.
func listenAppLayer(router *api.Router, path string) (*api.Listener, error) {
	listener, err := api.NewServer(router, nil, nil).ListenAndServeYamux(api.NetworkUnix, path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// ConnectApp joins an application's local yamux connection.
func ConnectApp(ctx context.Context, path, realm string) (*api.Session, error) {
	return api.ConnectAnonymous(ctx, "unix+yamux://"+path, realm)
}

func secureLocalEndpoint(file *os.File) error {
	return file.Chmod(0600)
}

// CanServeLocalFilePaths permits path requests on the daemon's private socket: one in a
// directory that is the daemon's user's own and closed to everyone else, so only that user,
// root included, can make them. A setuid daemon, whose callers may have less privilege than it
// has, is refused.
func CanServeLocalFilePaths(directory string) bool {
	if os.Getuid() != os.Geteuid() {
		return false
	}
	info, err := os.Stat(directory)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(owner.Uid) == os.Geteuid()
}
