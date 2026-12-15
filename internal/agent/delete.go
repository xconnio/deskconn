package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// sessionUUID is what both agents name sessions. Ids come from file names and go into the
// paths that are deleted, so anything else (an empty id, "..") is refused.
var sessionUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// FindSessionToDelete returns tool's session sessionID of the project at path, relative to
// homeDir or absolute.
func FindSessionToDelete(tool, homeDir, path, sessionID string) (AgentSessionFile, error) {
	if !sessionUUID.MatchString(sessionID) {
		return AgentSessionFile{}, fmt.Errorf("invalid session id %q", sessionID)
	}
	sessions, err := DiscoverAgentSessions(tool, homeDir, path)
	if err != nil {
		return AgentSessionFile{}, err
	}
	for _, s := range sessions {
		if s.ID == sessionID {
			return s, nil
		}
	}
	return AgentSessionFile{}, fmt.Errorf("no %s session %s in this project", tool, sessionID)
}

// DeleteClaudeSession deletes a session FindSessionToDelete returned, with everything Claude
// Code keeps in files of the session's own. Claude Code has no command for it. What sessions
// share, like the prompt history (~/.claude/history.jsonl), is left alone.
func DeleteClaudeSession(homeDir string, session AgentSessionFile) error {
	root := filepath.Join(homeDir, ".claude")
	active, err := claudeSessionActive(root, session.ID)
	if err != nil {
		return fmt.Errorf("failed to check whether the session is active: %w", err)
	}
	if active {
		return fmt.Errorf("session %s is open in Claude Code; exit it first", session.ID)
	}

	paths := []string{
		filepath.Join(filepath.Dir(session.Path), session.ID), // subagents and tool results
		filepath.Join(root, "file-history", session.ID),
		filepath.Join(root, "session-env", session.ID),
		filepath.Join(root, "tasks", session.ID),
		filepath.Join(root, "debug", session.ID+".txt"),
	}
	todos, err := filepath.Glob(filepath.Join(root, "todos", session.ID+"-*.json"))
	if err != nil {
		return err
	}
	// The transcript goes last: if anything fails the session is still listed, to retry.
	for _, path := range append(append(paths, todos...), session.Path) {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// claudeSessionActive reports whether a running Claude Code has the session open: each one
// keeps a <pid>.json in ~/.claude/sessions saying which session it's in.
func claudeSessionActive(root, sessionID string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(root, "sessions", "*.json"))
	if err != nil {
		return false, err
	}
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec
		if errors.Is(err, os.ErrNotExist) {
			continue // that Claude Code just exited
		}
		if err != nil {
			return false, err
		}
		var running struct {
			PID       int32  `json:"pid"`
			SessionID string `json:"sessionId"`
			StartedAt int64  `json:"startedAt"` // in ms
		}
		if json.Unmarshal(data, &running) != nil || running.SessionID != sessionID {
			continue
		}
		exists, err := process.PidExists(running.PID)
		if err != nil {
			return false, err
		}
		if !exists {
			continue // left behind by a crash
		}
		// A process created after the file's Claude Code started only reuses its pid. The
		// minute allows for how coarsely systems tell when a process was created.
		if p, err := process.NewProcess(running.PID); err == nil {
			created, err := p.CreateTime()
			if err == nil && created > running.StartedAt+time.Minute.Milliseconds() {
				continue
			}
		}
		return true, nil
	}
	return false, nil
}
