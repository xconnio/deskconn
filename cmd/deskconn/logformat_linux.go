package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// stderrIsJournal reports whether stderr is the systemd journal's stream, as systemd's
// JOURNAL_STREAM names it: "<device>:<inode>". A process that inherited the variable but has
// stderr going elsewhere, as to a log file, isn't writing to it.
func stderrIsJournal() bool {
	stream := os.Getenv("JOURNAL_STREAM")
	if stream == "" {
		return false
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(os.Stderr.Fd()), &stat); err != nil {
		return false
	}
	return stream == fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}
