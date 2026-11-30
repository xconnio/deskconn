package main

import "os/exec"

// runHere runs command, or the user's shell when it's empty, on this machine itself, as a
// shell typed here would: desk shell naming this machine needs no connection to it.
func runHere(command []string) error {
	if len(command) == 0 {
		command = []string{localShell()}
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return err
	}
	return execHere(path, command)
}
