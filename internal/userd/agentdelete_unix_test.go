//go:build unix

package userd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

const agentSessionID = "01a2767b-aa95-7622-b734-bf5c40a2ab04"

func callAgentDelete(t *testing.T, caller *xconn.Session, tool, path string) error {
	t.Helper()
	payload, err := json.Marshal(common.AgentSessionDeleteArgs{Path: path, SessionID: agentSessionID})
	require.NoError(t, err)
	_, _, procedure := common.AgentProcedures(tool)
	_, err = deskconn.CallFileOp(caller, procedure, payload)
	return err
}

func TestClaudeSessionDeleteHandler(t *testing.T) {
	homeDir := isolatedHome(t)
	caller := setupDeskconnWithInstance(t)
	path := randomPath(t)
	seedClaudeSessionWithID(t, homeDir, path, agentSessionID)

	require.ErrorContains(t, callAgentDelete(t, caller, common.ClaudeTool, "other"),
		"no claude session", "only the project's own sessions")
	require.NoError(t, callAgentDelete(t, caller, common.ClaudeTool, path))

	sessions, err := deskconn.CallAgentSessionList(caller, common.ClaudeTool, path)
	require.NoError(t, err)
	require.Empty(t, sessions)
}

func TestCodexSessionDeleteHandler(t *testing.T) {
	homeDir := isolatedHome(t)
	caller := setupDeskconnWithInstance(t)
	path := randomPath(t)

	dayDir := filepath.Join(homeDir, ".codex", "sessions", "2026", "12", "14")
	require.NoError(t, os.MkdirAll(dayDir, 0o700))
	rollout := `{"type":"session_meta","payload":{"cwd":"` + filepath.Join(homeDir, path) + `"}}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, "rollout-2026-12-14T21-35-45-"+agentSessionID+".jsonl"),
		[]byte(rollout), 0o600))

	// A codex that records its arguments, and fails as the real one does for an open session.
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	codex := func(script string) {
		require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"+script), 0o700)) //nolint:gosec
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	codex("echo 'Error: failed to delete session' >&2; exit 1\n")
	err := callAgentDelete(t, caller, common.CodexTool, path)
	require.ErrorContains(t, err, "Error: failed to delete session")
	require.ErrorContains(t, err, "open in Codex")

	codex(`echo "$@" > "` + ran + `"` + "\n")
	require.ErrorContains(t, callAgentDelete(t, caller, common.CodexTool, "other"), "no codex session")
	require.NoFileExists(t, ran)
	require.NoError(t, callAgentDelete(t, caller, common.CodexTool, path))
	args, err := os.ReadFile(ran) //nolint:gosec
	require.NoError(t, err)
	require.Equal(t, "delete "+agentSessionID+" --force\n", string(args))
}
