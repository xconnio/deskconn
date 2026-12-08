//go:build unix

package userd_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
)

// seedClaudeSession writes a Claude session file (with a summary line, like Claude Code's own
// session picker relies on) under homeDir for the project at path.
func seedClaudeSession(t *testing.T, homeDir, path string) {
	t.Helper()
	seedClaudeSessionWithID(t, homeDir, path, "abc")
}

// seedClaudeSessionWithID is seedClaudeSession with an explicit session id (jsonl basename), so
// tests can seed more than one session for the same project.
func seedClaudeSessionWithID(t *testing.T, homeDir, path, sessionID string) {
	t.Helper()
	projectDir := filepath.Join(homeDir, ".claude", "projects", encodedProjectDir(homeDir, path))
	require.NoError(t, os.MkdirAll(projectDir, 0755))
	content := `{"type":"summary","summary":"Fix the login bug","leafUuid":"x"}` + "\n" + `{"hello":"world"}`
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, sessionID+".jsonl"), []byte(content), 0600))
}

func TestClaudeSessionListHandlerReturnsLocalSessions(t *testing.T) {
	homeDir := isolatedHome(t)
	caller := setupDeskconnWithInstance(t)

	path := randomPath(t)
	seedClaudeSession(t, homeDir, path)

	sessions, err := deskconn.CallAgentSessionList(caller, common.ClaudeTool, path)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, common.ClaudeTool, sessions[0].Tool)
	require.Equal(t, "abc", sessions[0].SessionID)
	require.Equal(t, "Fix the login bug", sessions[0].Title)
}
