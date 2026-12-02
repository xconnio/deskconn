package main

import (
	log "github.com/sirupsen/logrus"
)

// logTimeFormat is the time each log line starts with, with its offset from UTC, for lines from
// machines in different time zones, or either side of a clock change, to be told apart.
const logTimeFormat = "2006-01-02 15:04:05 -07:00"

// setLogFormat has log lines carry the time they're logged at, unless they go to the systemd
// journal, which records it itself: journalctl would show it twice. Called again when stderr is
// pointed elsewhere.
func setLogFormat() {
	log.SetFormatter(&log.TextFormatter{
		FullTimestamp:    true,
		TimestampFormat:  logTimeFormat,
		DisableTimestamp: stderrIsJournal(),
	})
}
