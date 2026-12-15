package main

import (
	"strings"
	"testing"

	"github.com/alecthomas/kingpin/v2"
	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
)

func TestFindAgentSession(t *testing.T) {
	sessions := []common.AgentSessionSummary{
		{Tool: common.ClaudeTool, SessionID: "abc123"},
		{Tool: common.CodexTool, SessionID: "abd456"},
		{Tool: common.ClaudeTool, SessionID: "xyz"},
		{Tool: common.CodexTool, SessionID: "xyz789"},
	}

	match, err := findAgentSession(sessions, "abc123", "", "src/app")
	require.NoError(t, err)
	require.Equal(t, common.ClaudeTool, match.Tool)

	match, err = findAgentSession(sessions, "abd", "office", "src/app")
	require.NoError(t, err)
	require.Equal(t, common.CodexTool, match.Tool, "the agent is inferred")
	require.Equal(t, "abd456", match.SessionID, "launched with the full id")

	match, err = findAgentSession(sessions, "xyz", "office", "src/app")
	require.NoError(t, err)
	require.Equal(t, "xyz", match.SessionID, "a full id wins over a longer one it prefixes")

	_, err = findAgentSession(sessions, "ab", "office", "src/app")
	require.EqualError(t, err, `"ab" matches more than one agent session on office in ~/src/app; use a longer prefix:
  abc123 (claude)
  abd456 (codex)`)

	_, err = findAgentSession(sessions, "nope", "office", "src/app")
	require.EqualError(t, err,
		"no agent session matching \"nope\" on office in ~/src/app; run `desk agent ls office` to see its sessions")

	_, err = findAgentSession(nil, "nope", "", ".")
	require.EqualError(t, err,
		"no agent session matching \"nope\" on this machine in ~; run `desk agent ls` to see its sessions")
}

func TestAgentCommands(t *testing.T) {
	parse := func(command string) (*agentCommands, string, error) {
		app := kingpin.New("desk", "")
		cmds := registerAgentCommands(app, t.TempDir())
		parsed, err := app.Parse(strings.Fields(command))
		return cmds, parsed, err
	}

	cmds, parsed, err := parse("agent resume abc --machine office")
	require.NoError(t, err)
	require.Equal(t, cmds.resume.FullCommand(), parsed)
	require.Equal(t, "abc", *cmds.resumeSessionID)
	require.Equal(t, "office", *cmds.resumeMachine)

	cmds, _, err = parse("agent resume abc")
	require.NoError(t, err)
	require.Empty(t, *cmds.resumeMachine, "resumes locally")

	cmds, _, err = parse("agent ls office")
	require.NoError(t, err)
	require.Equal(t, "office", *cmds.lsMachine)

	cmds, parsed, err = parse("agent remove abc --machine office --force")
	require.NoError(t, err)
	require.Equal(t, cmds.remove.FullCommand(), parsed)
	require.Equal(t, "abc", *cmds.removeSessionID)
	require.Equal(t, "office", *cmds.removeMachine)
	require.True(t, *cmds.removeForce)

	cmds, parsed, err = parse("agent rm abc")
	require.NoError(t, err)
	require.Equal(t, cmds.remove.FullCommand(), parsed, "rm is an alias")
	require.Empty(t, *cmds.removeMachine, "removes locally")
	require.False(t, *cmds.removeForce, "asks first")

	cmds, _, err = parse("agent rm -f abc")
	require.NoError(t, err)
	require.True(t, *cmds.removeForce)

	_, _, err = parse("agent remove")
	require.Error(t, err, "the session id is required")

	for _, removed := range []string{
		"agent pull office",
		"agent resume abc --remote office",
		"agent resume abc --agent codex",
		"agent resume abc --print-only",
	} {
		_, _, err := parse(removed)
		require.Error(t, err, removed)
	}
}
