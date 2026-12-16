//go:build linux || darwin

package terminal

import (
	"errors"
	"io/fs"
	"os"
	"os/signal"
	"syscall"
	"time"

	pty "github.com/aymanbagabas/go-pty"
	"golang.org/x/sys/unix"
)

// The Unix PTY's reading ends on its own once the shell exits.
const (
	ptyNeedsCloseOnExit = false
	ptyDrainDelay       = time.Duration(0)
)

// processTracker reaches a session's processes. go-pty starts the shell as the leader of a
// session and process group of its own, which the shell's jobs share or are part of.
type processTracker struct{ pid int }

func trackProcesses(pid int) processTracker { return processTracker{pid: pid} }

// hangup sends the shell's process group a hangup, as closing its terminal would: an
// interactive shell passes it on to its jobs.
func (p processTracker) hangup() { signalGroup(p.pid, syscall.SIGHUP) }

// killGroup kills what's left of the shell's process group.
func (p processTracker) killGroup() { signalGroup(p.pid, syscall.SIGKILL) }

// kill kills the shell's process group and every other process of its session, such as an
// interactive shell's jobs, which get process groups of their own.
func (p processTracker) kill() {
	signalGroup(p.pid, syscall.SIGKILL)
	killSession(p.pid)
}

func (p processTracker) release() {}

func signalGroup(pid int, sig syscall.Signal) {
	if pid > 0 {
		_ = syscall.Kill(-pid, sig)
	}
}

// foreground is whether a process group other than the shell's has the terminal, as a local
// terminal checks before it closes a tab, and the command that group runs; nil and empty if that
// can't be told. The shell leads its own.
func foreground(ptmx pty.Pty, shellPID int) (*bool, string) {
	unixPtmx, ok := ptmx.(pty.UnixPty)
	if !ok {
		return nil, ""
	}
	conn, err := unixPtmx.Master().SyscallConn()
	if err != nil {
		return nil, ""
	}
	var group int
	var ioctlErr error
	if err := conn.Control(func(fd uintptr) {
		group, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	}); err != nil || ioctlErr != nil {
		return nil, ""
	}
	busy := group != shellPID
	return &busy, groupCommand(group)
}

// catchTerminate catches SIGTERM, the system stopping the worker, from before its session
// is announced, so the session is terminated rather than the worker killed with its record
// left behind. The shell starts with it at its default: a caught signal isn't inherited.
func catchTerminate() (terminated <-chan os.Signal, stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	return ch, func() { signal.Stop(ch) }
}

// ignoreSignals keeps the worker running through hangups and interrupts meant for whatever
// started it. Only once the shell has started: it would inherit them ignored.
func ignoreSignals() {
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE)
}

// checkOwner refuses a file another user owns.
func checkOwner(info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(stat.Uid) != os.Getuid() {
		return errors.New("owned by another user")
	}
	return nil
}

// signaledExitCode is 128+N for a process killed by signal N, as shells report it.
func signaledExitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return -1
}
