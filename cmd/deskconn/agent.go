package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/olekukonko/tablewriter"

	"github.com/xconnio/deskconn/internal/agent"
	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
)

type agentCommands struct {
	ls     *kingpin.CmdClause
	resume *kingpin.CmdClause
	remove *kingpin.CmdClause

	lsMachine *string

	resumeSessionID *string
	resumeMachine   *string

	removeSessionID *string
	removeMachine   *string
	removeForce     *bool
}

func registerAgentCommands(app *kingpin.Application, cfgDirectory string) *agentCommands {
	agentCmd := app.Command("agent", "List, resume and remove Claude Code and Codex sessions")

	lsCmd := agentCmd.Command("ls", "List agent sessions for this project, on this machine or another one")
	// Unlike machineArg, machine is optional here: omitting it lists this machine's own sessions.
	lsMachine := lsCmd.Arg("machine", "Machine to list sessions on (default: this machine)").
		HintAction(machineCompletions(cfgDirectory)).String()

	resumeCmd := agentCmd.Command("resume", "Resume an agent session by id on the machine where it lives (see `agent ls`)")
	resumeSessionID := resumeCmd.Arg("session-id", "Session id (or a unique prefix of one) to resume").Required().String()
	resumeMachine := resumeCmd.Flag("machine", "Machine the session is on (default: this machine)").
		HintAction(machineCompletions(cfgDirectory)).String()

	removeCmd := agentCmd.Command("remove",
		"Permanently delete an agent session by id on the machine where it lives (see `agent ls`)").Alias("rm")
	removeSessionID := removeCmd.Arg("session-id", "Session id (or a unique prefix of one) to delete").Required().String()
	removeMachine := removeCmd.Flag("machine", "Machine the session is on (default: this machine)").
		HintAction(machineCompletions(cfgDirectory)).String()
	removeForce := removeCmd.Flag("force", "Delete without asking for confirmation").Short('f').Bool()

	return &agentCommands{
		ls:              lsCmd,
		resume:          resumeCmd,
		remove:          removeCmd,
		lsMachine:       lsMachine,
		resumeSessionID: resumeSessionID,
		resumeMachine:   resumeMachine,
		removeSessionID: removeSessionID,
		removeMachine:   removeMachine,
		removeForce:     removeForce,
	}
}

func dispatchAgentCommand(parsedCmd string, cmds *agentCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.ls.FullCommand():
		exitOnErr(runAgentLs(cfgDirectory, *cmds.lsMachine))
	case cmds.resume.FullCommand():
		exitOnErr(runAgentResume(cfgDirectory, *cmds.resumeMachine, *cmds.resumeSessionID))
	case cmds.remove.FullCommand():
		exitOnErr(runAgentRemove(cfgDirectory, *cmds.removeMachine, *cmds.removeSessionID, *cmds.removeForce))
	default:
		return false
	}
	return true
}

// agentProjectPath returns the current directory's path relative to $HOME - not the absolute
// path - since that's what identifies "the same project" across your machines regardless of
// username or where each machine's home directory happens to live.
func agentProjectPath() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current directory: %w", err)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	path, err := filepath.Rel(homeDir, cwd)
	if err != nil {
		return "", fmt.Errorf("failed to resolve current directory relative to home: %w", err)
	}
	// Slash-separated, which every machine's paths accept, whatever this one's separator.
	return filepath.ToSlash(path), nil
}

// agentProjectLabel is how errors show the project path Desk searched: relative to home.
func agentProjectLabel(path string) string {
	if path == "." {
		return "~"
	}
	return "~/" + path
}

// agentMachineLabel is how errors name machine, empty for this one.
func agentMachineLabel(machine string) string {
	return cmp.Or(machine, "this machine")
}

// agentSessions lists the sessions for the project at path on machine, this one if empty,
// of every agent installed there, newest first.
func agentSessions(cfgDirectory, machine, path string) ([]common.AgentSessionSummary, error) {
	var sessions []common.AgentSessionSummary
	if machine == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("failed to get home directory: %w", err)
		}
		for _, tool := range common.AgentTools() {
			local, err := agent.DiscoverAgentSessions(tool, homeDir, path)
			if err != nil {
				return nil, fmt.Errorf("failed to discover local %s sessions: %w", tool, err)
			}
			sessions = append(sessions, agent.SummarizeAgentSessions(local)...)
		}
	} else {
		remote, err := remoteAgentSessions(cfgDirectory, machine, path)
		if err != nil {
			return nil, err
		}
		sessions = remote
	}
	slices.SortFunc(sessions, func(a, b common.AgentSessionSummary) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return sessions, nil
}

// remoteAgentSessions calls machine's agent procedures: each agent's are only there while
// it's installed on the machine, and its app enabled.
func remoteAgentSessions(cfgDirectory, machine, path string) ([]common.AgentSessionSummary, error) {
	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return nil, fmt.Errorf("unknown machine %q: %w", machine, err)
	}
	session, err := deskconn.ConnectMachineSession(context.Background(), cfgDirectory, realm,
		deskconn.DefaultMode(cfgDirectory, realm))
	if err != nil {
		return nil, err
	}
	defer session.Close()

	var sessions []common.AgentSessionSummary
	for _, tool := range common.AgentTools() {
		var found []common.AgentSessionSummary
		if session.Proxied {
			found, err = deskconn.CallAgentSessionListProxy(session.Session, realm, tool, path)
		} else {
			found, err = deskconn.CallAgentSessionList(session.Session, tool, path)
		}
		if err != nil && strings.Contains(err.Error(), common.ErrNoSuchProcedure) {
			continue // the agent isn't installed there, or its app is disabled
		}
		if err != nil {
			return nil, fmt.Errorf("failed to list %s sessions on %s: %w", tool, machine, err)
		}
		sessions = append(sessions, found...)
	}
	return sessions, nil
}

func runAgentLs(cfgDirectory, machine string) error {
	path, err := agentProjectPath()
	if err != nil {
		return err
	}
	sessions, err := agentSessions(cfgDirectory, machine, path)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Printf("no agent sessions found on %s in %s\n", agentMachineLabel(machine), agentProjectLabel(path))
		return nil
	}

	table := tablewriter.NewWriter(os.Stdout)
	table.Header([]string{"AGENT", "SESSION-ID", "TITLE", "UPDATED"})
	for _, s := range sessions {
		_ = table.Append([]any{s.Tool, s.SessionID, s.Title, deskconn.FormatSince(time.Since(s.UpdatedAt))})
	}
	return table.Render()
}

// findAgentSession returns the session whose id is id, or else the only one whose id starts
// with it. machine and path only label errors.
func findAgentSession(sessions []common.AgentSessionSummary, id, machine,
	path string) (common.AgentSessionSummary, error) {
	var matches []common.AgentSessionSummary
	for _, s := range sessions {
		if s.SessionID == id {
			return s, nil
		}
		if strings.HasPrefix(s.SessionID, id) {
			matches = append(matches, s)
		}
	}

	where := fmt.Sprintf("on %s in %s", agentMachineLabel(machine), agentProjectLabel(path))
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		ls := strings.TrimSpace("desk agent ls " + machine)
		return common.AgentSessionSummary{}, fmt.Errorf("no agent session matching %q %s; run `%s` to see its sessions",
			id, where, ls)
	}
	lines := []string{fmt.Sprintf("%q matches more than one agent session %s; use a longer prefix:", id, where)}
	for _, s := range matches {
		lines = append(lines, fmt.Sprintf("  %s (%s)", s.SessionID, s.Tool))
	}
	return common.AgentSessionSummary{}, errors.New(strings.Join(lines, "\n"))
}

// runAgentResume resumes the session matching id on machine, this one if empty, in the same
// project `desk agent ls` lists there.
func runAgentResume(cfgDirectory, machine, id string) error {
	path, err := agentProjectPath()
	if err != nil {
		return err
	}
	sessions, err := agentSessions(cfgDirectory, machine, path)
	if err != nil {
		return err
	}
	match, err := findAgentSession(sessions, id, machine, path)
	if err != nil {
		return err
	}

	cmdName, args := agentResumeCommand(match.Tool, match.SessionID)
	if machine == "" {
		return launch(match.Tool, cmdName, args)
	}

	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return fmt.Errorf("unknown machine %q: %w", machine, err)
	}
	// path is relative to home, so the project matches whatever home is on the machine; the
	// machine runs the agent as the user's own shell finds it (see userd's userCommand).
	return deskconn.RunExec(context.Background(), deskconn.DefaultMode(cfgDirectory, realm), realm, cfgDirectory,
		path, append([]string{cmdName}, args...))
}

// runAgentRemove permanently deletes the session matching id on machine, this one if empty, in
// the same project `desk agent ls` lists there, asking first unless force is set.
func runAgentRemove(cfgDirectory, machine, id string, force bool) error {
	path, err := agentProjectPath()
	if err != nil {
		return err
	}
	sessions, err := agentSessions(cfgDirectory, machine, path)
	if err != nil {
		return err
	}
	match, err := findAgentSession(sessions, id, machine, path)
	if err != nil {
		return err
	}

	if !force {
		fmt.Printf("Title:   %s\nSession: %s\nAgent:   %s\nMachine: %s\n",
			cmp.Or(match.Title, "(untitled)"), match.SessionID, match.Tool, agentMachineLabel(machine))
		confirmed, err := confirmPrompt("Permanently delete this session? (y/N): ", false)
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Println("remove cancelled")
			return nil
		}
	}

	if err := deleteAgentSession(cfgDirectory, machine, path, match); err != nil {
		return err
	}
	fmt.Printf("deleted %s session %s on %s\n", match.Tool, match.SessionID, agentMachineLabel(machine))
	return nil
}

// deleteAgentSession deletes session, of the project at path, on machine: this one if empty.
func deleteAgentSession(cfgDirectory, machine, path string, session common.AgentSessionSummary) error {
	ctx := context.Background()
	if machine == "" {
		return userd.DeleteAgentSession(ctx, session.Tool, path, session.SessionID)
	}

	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return fmt.Errorf("unknown machine %q: %w", machine, err)
	}
	payload, err := json.Marshal(common.AgentSessionDeleteArgs{Path: path, SessionID: session.SessionID})
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}
	_, _, procedure := common.AgentProcedures(session.Tool)
	err = deskconn.FileOp(ctx, realm, cfgDirectory, procedure, payload)
	if err != nil && strings.Contains(err.Error(), common.ErrNoSuchProcedure) {
		// Its sessions were just listed, so the agent is there and enabled.
		return fmt.Errorf("desk on %s can't delete agent sessions yet: update it there with `desk self update`", machine)
	}
	return err
}

// agentResumeCommand returns the command resuming tool's session sessionID.
func agentResumeCommand(tool, sessionID string) (string, []string) {
	if tool == common.CodexTool {
		return tool, []string{"resume", sessionID}
	}
	return tool, []string{"--resume", sessionID}
}

// launch replaces desk with tool where the OS allows it (not Windows, which has no exec),
// otherwise runs it as a foreground child, inheriting stdio.
func launch(tool, cmdName string, args []string) error {
	path, err := exec.LookPath(cmdName)
	if err != nil {
		return fmt.Errorf("failed to launch %s: %w", cmdName, err)
	}
	if runtime.GOOS != goosWindows {
		return syscall.Exec(path, append([]string{cmdName}, args...), os.Environ()) //nolint:gosec
	}

	cmd := exec.Command(path, args...) //nolint:gosec
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var exitErr *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exitErr) {
		fmt.Fprintf(os.Stderr, "warning: %s exited abnormally: %v\n", tool, err)
	}
	return nil
}
