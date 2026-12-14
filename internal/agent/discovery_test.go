package agent_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/agent"
)

const codexSessionID = "01a2767b-aa95-7622-b734-bf5c40a2ab04"

func codexUserMessage(t *testing.T, text string) string {
	t.Helper()
	quoted, err := json.Marshal(text)
	require.NoError(t, err)
	return `{"type":"response_item","payload":{"type":"message","role":"user",` +
		`"content":[{"type":"input_text","text":` + string(quoted) + `}]}}`
}

// writeCodexSession writes a session for project whose first user message is the AGENTS.md
// instructions Codex injects, and returns the session's title as agent ls shows it.
func writeCodexSession(t *testing.T, home, project string) string {
	t.Helper()
	dayDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "14")
	require.NoError(t, os.MkdirAll(dayDir, 0o700))

	cwd, err := json.Marshal(project)
	require.NoError(t, err)
	rollout := strings.Join([]string{
		`{"type":"session_meta","payload":{"cwd":` + string(cwd) + `}}`,
		codexUserMessage(t, "# AGENTS.md instructions for "+project),
		codexUserMessage(t, "audit clones"),
	}, "\n") + "\n"
	name := "rollout-2026-12-14T21-35-45-" + codexSessionID + ".jsonl"
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, name), []byte(rollout), 0o600))

	sessions, err := agent.DiscoverCodexSessions(home, project)
	require.NoError(t, err)
	summaries := agent.SummarizeAgentSessions(sessions)
	require.Len(t, summaries, 1)
	return summaries[0].Title
}

func TestCodexSessionTitleIsThreadName(t *testing.T) {
	home := t.TempDir()
	index := `{"id":"` + codexSessionID + `","thread_name":"Audit clones"}
{"id":"` + codexSessionID + `","thread_name":"Audit Rust clones"}
`
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".codex", "session_index.jsonl"), []byte(index), 0o600))

	require.Equal(t, "Audit Rust clones", writeCodexSession(t, home, filepath.Join(home, "project")))
}

func TestCodexSessionTitleFallsBackToFirstPrompt(t *testing.T) {
	home := t.TempDir()
	require.Equal(t, "audit clones", writeCodexSession(t, home, filepath.Join(home, "project")))
}
