//go:build !linux

package main

// stderrIsJournal reports whether stderr is the systemd journal's stream: never, without systemd.
func stderrIsJournal() bool {
	return false
}
