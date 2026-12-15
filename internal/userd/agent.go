package userd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/xconnio/deskconn/internal/agent"
	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// agentInstalled reports whether the agent tool (claude, codex) is installed: whether the
// user's own shell finds it, as it does when a terminal runs it (see userCommand). Checked
// once, when userd starts.
// ponytail: installing or removing an agent takes a userd restart to show.
var agentInstalled = userHasCommand //nolint:gochecknoglobals // tests replace it

// agentApps are the apps of the agents installed on this machine: each lists its
// sessions for the web app and `desk agent`, resumes them in a terminal, and deletes them.
func (d *Deskconn) agentApps() []*app {
	agents := []struct{ tool, name string }{{common.ClaudeTool, "Claude"}, {common.CodexTool, "Codex"}}
	var apps []*app
	for _, a := range agents {
		if !agentInstalled(a.tool) {
			continue
		}
		list, projects, del := common.AgentProcedures(a.tool)
		apps = append(apps, &app{ID: a.tool, Name: a.name, Requires: []string{terminalAppID},
			Description: fmt.Sprintf("List, resume and remove this machine's %s sessions (desk agent)", a.name),
			Procedures: map[string]xconn.InvocationHandler{
				list:     d.handleAgentSessionList(a.tool),
				projects: d.handleAgentProjectList(a.tool),
				del:      d.handleAgentSessionDelete(a.tool),
			}})
	}
	return apps
}

func (d *Deskconn) handleAgentSessionList(tool string) xconn.InvocationHandler {
	return func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
		return d.agentSessionList(tool, inv)
	}
}

func (d *Deskconn) agentSessionList(tool string, inv *xconn.Invocation) *xconn.Result {
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}

	var args common.AgentSessionListArgs
	if errResult = decryptArgs(enc, inv, &args); errResult != nil {
		return errResult
	}
	if args.Offset < 0 || args.Limit < 0 {
		return xconn.NewResultError(common.ErrInvalidArgument, "offset and limit can't be negative")
	}

	sessions, err := agentLocalSessions(tool, args.Path)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	// Only the page's sessions are summarized: that reads each one's file.
	sessions = sessions[min(args.Offset, len(sessions)):]
	if args.Limit > 0 {
		sessions = sessions[:min(args.Limit, len(sessions))]
	}
	return encryptResult(enc, agent.SummarizeAgentSessions(sessions))
}

func (d *Deskconn) handleAgentProjectList(tool string) xconn.InvocationHandler {
	return func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
		return d.agentProjectList(tool, inv)
	}
}

func (d *Deskconn) agentProjectList(tool string, inv *xconn.Invocation) *xconn.Result {
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	projects, err := agent.DiscoverAgentProjects(tool, homeDir)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return encryptResult(enc, projects)
}

// agentLocalSessions discovers this machine's current tool sessions for the project at path:
// relative to home, as `desk agent` sends it to match the project across machines, or
// absolute, as the web app sends a directory from the agent's project list.
func agentLocalSessions(tool, path string) ([]agent.AgentSessionFile, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}
	return agent.DiscoverAgentSessions(tool, homeDir, path)
}

func (d *Deskconn) handleAgentSessionDelete(tool string) xconn.InvocationHandler {
	return func(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
		enc, errResult := d.callerKeys(inv)
		if errResult != nil {
			return errResult
		}
		var args common.AgentSessionDeleteArgs
		if errResult = decryptArgs(enc, inv, &args); errResult != nil {
			return errResult
		}
		if err := DeleteAgentSession(ctx, tool, args.Path, args.SessionID); err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		return encryptResult(enc, struct{}{})
	}
}

// DeleteAgentSession permanently deletes this machine's tool session sessionID of the project
// at path (see agentLocalSessions), each agent's its own way, unless it's active.
func DeleteAgentSession(ctx context.Context, tool, path, sessionID string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}
	session, err := agent.FindSessionToDelete(tool, homeDir, path, sessionID)
	if err != nil {
		return err
	}
	switch tool {
	case common.ClaudeTool:
		return agent.DeleteClaudeSession(homeDir, session)
	case common.CodexTool:
		return deleteCodexSession(ctx, session.ID)
	}
	return fmt.Errorf("unknown agent %q", tool)
}

// deleteCodexSession has Codex delete its session sessionID. Codex refuses one that's open,
// without saying that's why.
func deleteCodexSession(ctx context.Context, sessionID string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	command, args, env := userCommand(common.CodexTool, //nolint:contextcheck // bounds its own lookups
		[]string{"delete", sessionID, "--force"})
	cmd := exec.CommandContext(ctx, command, args...) //nolint:gosec
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return fmt.Errorf("failed to run codex: %w", err)
	}
	// Not wrapped: desk takes an exec.ExitError for one its command already reported.
	return fmt.Errorf("codex delete failed (%s); if the session is open in Codex, exit it first:\n%s",
		err.Error(), strings.TrimSpace(string(output)))
}
