//go:build windows

package main

import (
	"os"
	"os/exec"
	"os/signal"
)

// localShell is the shell a machine's terminal runs on Windows.
func localShell() string {
	return "powershell.exe"
}

// execHere runs path with argv in this console until it exits, whose status it fails with:
// Windows can't replace a process. Ctrl+C is the command's, not this process's.
func execHere(path string, argv []string) error {
	signal.Ignore(os.Interrupt)
	defer signal.Reset(os.Interrupt)
	cmd := exec.Command(path, argv[1:]...) // #nosec G204 -- the user's own command, as typed
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
