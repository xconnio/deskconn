//go:build linux || darwin

package userd

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"

	pty "github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
)

// disablePTYEcho turns off ptmx's line discipline echoing (see
// startPtySession's doc comment for why). Best-effort: if the ioctl fails
// there's nothing more useful to do than leave the default in place.
func disablePTYEcho(ptmx pty.Pty) {
	termios, err := unix.IoctlGetTermios(int(ptmx.Fd()), ioctlGetTermios)
	if err != nil {
		return
	}
	termios.Lflag &^= unix.ECHO | unix.ECHOCTL | unix.ECHOE | unix.ECHOK | unix.ECHONL
	_ = unix.IoctlSetTermios(int(ptmx.Fd()), ioctlSetTermios, termios)
}

// killShellProcessGroup forcibly terminates a shell/exec's whole process
// group (the spawned command plus anything it started, e.g. background
// jobs in an interactive shell). Closing the pty alone is not a reliable way
// to do this: the kernel is supposed to deliver SIGHUP to the foreground
// process group when a PTY's master side closes, but that can race with
// startOutputReader's own concurrent blocked Read on the same file and --
// empirically -- silently fail to happen at all, leaving the process
// running forever. pid <= 0 is a no-op (never valid, just defensive). This
// relies on go-pty's Cmd setting Setsid on Unix (cmd_unix.go), which makes
// the child its own process group leader, so -pid reaches the whole group.
func killShellProcessGroup(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// closePtyOnProcessExit is a no-op on Linux: a pty's master Read already
// returns EOF/EIO once the process exits and its slave-side fd references
// are gone (see startPtySession's Slave().Close()), so startOutputReader
// unblocks on its own without this. See shell_windows.go for why ConPTY
// needs the explicit close instead.
//
// On macOS, the last close of the slave discards output the master hasn't
// read yet, and a short command can exit before startOutputReader starts. So
// startPtySession keeps this process's slave fd open, and it is closed here
// once the reader has read all of the command's output.
func closePtyOnProcessExit(_ *ptySession, ptmx pty.Pty) {
	unixPtmx, ok := ptmx.(pty.UnixPty)
	if runtime.GOOS != "darwin" || !ok {
		return
	}
	for ptyHasOutput(unixPtmx) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = unixPtmx.Slave().Close()
}

// ptyHasOutput reports whether ptmx's master has output left to read. It uses
// select, as macOS's poll doesn't support ttys. A closed pty has none.
func ptyHasOutput(ptmx pty.UnixPty) bool {
	pending := false
	err := ptmx.Control(func(fd uintptr) {
		if fd >= unix.FD_SETSIZE {
			return
		}
		var readable unix.FdSet
		readable.Set(int(fd))
		n, err := unix.Select(int(fd)+1, &readable, nil, nil, &unix.Timeval{})
		pending = errors.Is(err, unix.EINTR) || (err == nil && n > 0)
	})
	return err == nil && pending
}

// signaledExitCode is 128+N for a process killed by signal N, as shells report it.
func signaledExitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return -1
}
