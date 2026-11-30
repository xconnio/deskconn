//go:build linux || darwin

package main

import (
	"os"
	"syscall"
)

// localShell is the user's shell: $SHELL, or /bin/sh.
func localShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// execHere replaces this process with path run with argv: the terminal, its signals and the
// exit status are the command's own.
func execHere(path string, argv []string) error {
	return syscall.Exec(path, argv, os.Environ()) // #nosec G204 -- the user's own command, as typed
}
