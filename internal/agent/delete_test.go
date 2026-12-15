package agent_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/agent"
	"github.com/xconnio/deskconn/internal/common"
)

const (
	claudeID      = "0a0e0dc7-1114-4a59-b4a7-8f468fae537c"
	otherClaudeID = "dbb19736-cde1-46bf-a1e0-ad22b6818656"
)

// writeClaudeSession writes a session of the project "project" with every file of its own, and
// returns their paths, the transcript first.
func writeClaudeSession(t *testing.T, home, id string) []string {
	t.Helper()
	root := filepath.Join(home, ".claude")
	project := filepath.Join(root, "projects", agent.ClaudeProjectDir(home, "project"))
	files := []string{
		filepath.Join(project, id+".jsonl"),
		filepath.Join(project, id, "subagents", "agent-1.jsonl"),
		filepath.Join(root, "file-history", id, "x@v1"),
		filepath.Join(root, "session-env", id, "env.sh"),
		filepath.Join(root, "tasks", id, "1.json"),
		filepath.Join(root, "debug", id+".txt"),
		filepath.Join(root, "todos", id+"-agent-"+id+".json"),
	}
	for _, file := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte("{}\n"), 0o600))
	}
	return files
}

func deleteClaude(home, id string) error {
	session, err := agent.FindSessionToDelete(common.ClaudeTool, home, "project", id)
	if err != nil {
		return err
	}
	return agent.DeleteClaudeSession(home, session)
}

func TestDeleteClaudeSession(t *testing.T) {
	home := t.TempDir()
	deleted, kept := writeClaudeSession(t, home, claudeID), writeClaudeSession(t, home, otherClaudeID)

	require.NoError(t, deleteClaude(home, claudeID))
	for _, file := range deleted {
		require.NoFileExists(t, file)
	}
	require.NoDirExists(t, filepath.Join(home, ".claude", "file-history", claudeID))
	for _, file := range kept {
		require.FileExists(t, file, "another session's")
	}
	require.ErrorContains(t, deleteClaude(home, claudeID), "no claude session")
}

// Ids go into deleted paths, and one can be anything a file in the project is named.
func TestDeleteRefusesInvalidSessionID(t *testing.T) {
	home := t.TempDir()
	kept := writeClaudeSession(t, home, claudeID)
	for _, id := range []string{"", "..", "../" + claudeID, claudeID[:8], "*"} {
		if filepath.Base(id) == id || id == "" {
			_ = os.WriteFile(filepath.Join(filepath.Dir(kept[0]), id+".jsonl"), nil, 0o600)
		}
		require.ErrorContains(t, deleteClaude(home, id), "invalid session id", id)
	}
	for _, file := range kept {
		require.FileExists(t, file)
	}
}

func TestDeleteClaudeSessionActive(t *testing.T) {
	home := t.TempDir()
	files := writeClaudeSession(t, home, claudeID)
	sessions := filepath.Join(home, ".claude", "sessions")
	require.NoError(t, os.MkdirAll(sessions, 0o700))
	running := func(id string, startedAt time.Time) {
		data := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"startedAt":%d}`, os.Getpid(), id, startedAt.UnixMilli())
		require.NoError(t, os.WriteFile(filepath.Join(sessions, "1.json"), []byte(data), 0o600))
	}

	running(claudeID, time.Now())
	require.ErrorContains(t, deleteClaude(home, claudeID), "is open in Claude Code")
	for _, file := range files {
		require.FileExists(t, file)
	}

	running(otherClaudeID, time.Now())
	require.NoError(t, deleteClaude(home, claudeID), "another session is the active one")

	writeClaudeSession(t, home, claudeID)
	running(claudeID, time.Now().Add(-24*time.Hour))
	require.NoError(t, deleteClaude(home, claudeID), "the pid is another process's by now")
}
