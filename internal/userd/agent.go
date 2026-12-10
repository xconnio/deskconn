package userd

import (
	"context"
	"fmt"
	"os"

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
// sessions for the web app and `desk agent`, and resumes them in a terminal.
func (d *Deskconn) agentApps() []*app {
	agents := []struct{ tool, name, list, projects string }{
		{common.ClaudeTool, "Claude", common.ProcedureClaudeSessionList, common.ProcedureClaudeProjectList},
		{common.CodexTool, "Codex", common.ProcedureCodexSessionList, common.ProcedureCodexProjectList},
	}
	var apps []*app
	for _, a := range agents {
		if !agentInstalled(a.tool) {
			continue
		}
		apps = append(apps, &app{ID: a.tool, Name: a.name, Requires: []string{terminalAppID},
			Description: fmt.Sprintf("List and resume this machine's %s sessions (desk agent)", a.name),
			Procedures: map[string]xconn.InvocationHandler{
				a.list:     d.handleAgentSessionList(a.tool),
				a.projects: d.handleAgentProjectList(a.tool),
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
