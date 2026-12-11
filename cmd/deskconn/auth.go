package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"time"

	"github.com/alecthomas/kingpin/v2"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

type authCommands struct {
	login  *kingpin.CmdClause
	whoami *kingpin.CmdClause
	logout *kingpin.CmdClause

	loginNoBrowser *bool
}

func registerAuthCommands(app *kingpin.Application) *authCommands {
	authCmd := app.Command("auth", "Manage CLI authentication")

	loginCmd := authCmd.Command("login", "Sign in to access your machines")
	loginNoBrowser := loginCmd.Flag("no-browser", "Print the login URL instead of opening a browser").Bool()
	whoamiCmd := authCmd.Command("whoami", "Show your account")
	logoutCmd := authCmd.Command("logout", "Sign out of the CLI")

	return &authCommands{
		login:          loginCmd,
		whoami:         whoamiCmd,
		logout:         logoutCmd,
		loginNoBrowser: loginNoBrowser,
	}
}

func dispatchAuthCommand(parsedCmd string, cmds *authCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.login.FullCommand():
		exitOnErr(runLogin(cfgDirectory, *cmds.loginNoBrowser))
	case cmds.whoami.FullCommand():
		exitOnErr(whoami(cfgDirectory))
	case cmds.logout.FullCommand():
		exitOnErr(runLogout(cfgDirectory))
	default:
		return false
	}
	return true
}

// loginCancelWait bounds telling the daemon to give up an interrupted login.
const loginCancelWait = 2 * time.Second

// runLogin has the daemon sign in, showing where to approve the login, and offers to attach
// this machine if the account has none.
func runLogin(cfgDirectory string, noBrowser bool) error {
	session, err := connectivity.ConnectDaemon(context.Background(), cfgDirectory)
	if err != nil {
		return err
	}
	defer session.Close()

	// Only while waiting for approval: Ctrl-C at the attach prompt after it must still exit.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	account, err := daemonLogin(ctx, session, approvalPrompt("sign in", noBrowser))
	stop()
	if err != nil {
		return err
	}
	if len(account.Machines) == 0 {
		return promptAttachMachine(cfgDirectory)
	}
	return nil
}

// daemonLogin has the daemon on session sign in, handing prompt where to approve it. With
// ctx done, it tells the daemon to give the login up and returns at once.
func daemonLogin(ctx context.Context, session *xconn.Session,
	prompt func(url, userCode string)) (deskconn.Account, error) {
	done := make(chan struct{})
	var account deskconn.Account
	var err error
	go func() {
		defer close(done)
		account, err = receiveLogin(ctx, session, prompt)
	}()
	select {
	case <-done:
		if ctx.Err() != nil {
			return deskconn.Account{}, ctx.Err()
		}
		return account, err
	case <-ctx.Done():
	}
	// XConn's RPC cancellation can wait on its native runtime: tell the daemon outright.
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginCancelWait)
	defer cancel()
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		_ = session.Call(common.ProcedureLoginCancel).SendContext(cancelCtx)
	}()
	select {
	case <-cancelDone:
	case <-cancelCtx.Done():
	}
	return deskconn.Account{}, ctx.Err()
}

// receiveLogin calls common.ProcedureLogin on session, handing prompt the URL and code it
// sends, and returns the account it signs in to.
func receiveLogin(ctx context.Context, session *xconn.Session,
	prompt func(url, userCode string)) (deskconn.Account, error) {
	stream, err := session.Call(common.ProcedureLogin).StreamContext(ctx)
	if err != nil {
		return deskconn.Account{}, err
	}
	defer stream.Close()
	for {
		result, err := stream.Receive(ctx)
		if err != nil {
			return deskconn.Account{}, daemonError(err)
		}
		dict, err := result.ArgDict(0)
		if err != nil {
			return deskconn.Account{}, fmt.Errorf("unexpected response from login: %w", err)
		}
		if result.Progress() {
			url, urlErr := dict.String("url")
			userCode, codeErr := dict.String("code")
			if err := errors.Join(urlErr, codeErr); err != nil {
				return deskconn.Account{}, fmt.Errorf("unexpected login progress: %w", err)
			}
			prompt(url, userCode)
			continue
		}
		var account deskconn.Account
		if err := dict.Decode(&account); err != nil {
			return deskconn.Account{}, fmt.Errorf("unexpected response from login: %w", err)
		}
		return account, nil
	}
}

// runLogout has the daemon sign out.
func runLogout(cfgDirectory string) error {
	session, err := connectivity.ConnectDaemon(context.Background(), cfgDirectory)
	if err != nil {
		return err
	}
	defer session.Close()
	return daemonError(session.Call(common.ProcedureLogout).Send().Err)
}

// daemonError is err, from a call to the daemon, as its message alone when the daemon gave
// one: the daemon ran what the user asked for, so its errors are theirs to read.
func daemonError(err error) error {
	var wampErr *xconn.Error
	if errors.As(err, &wampErr) && wampErr.URI == common.ErrOperationFailed && len(wampErr.Args) > 0 {
		if message, ok := wampErr.Args[0].(string); ok {
			return errors.New(message)
		}
	}
	return err
}

// whoami shows who the daemon is signed in as.
func whoami(cfgDirectory string) error {
	session, err := connectivity.ConnectDaemon(context.Background(), cfgDirectory)
	if err != nil {
		return err
	}
	defer session.Close()
	callResp := session.Call(common.ProcedureLoginStatus).Send()
	if callResp.Err != nil {
		return callResp.Err
	}
	status, err := callResp.ArgDict(0)
	if err != nil {
		return fmt.Errorf("unexpected response from login status: %w", err)
	}
	if !status.BoolOr("signed_in", false) {
		if status.BoolOr("expired", false) {
			return common.ErrKeyExpired
		}
		return errors.New("user not logged in")
	}
	authid, _ := status.String("authid")
	if name, _ := status.String("name"); name != "" {
		fmt.Printf("Logged in as %s (%s).\n", name, authid)
	} else {
		fmt.Printf("Logged in as %s.\n", authid)
	}
	return nil
}

// approvalPrompt shows where to approve a login started to do action, and opens it in the
// browser when it can.
func approvalPrompt(action string, noBrowser bool) func(url, userCode string) {
	return func(url, userCode string) {
		fmt.Fprintf(os.Stderr, "To %s, open this page on any device and enter the code:\n\n  %s\n\n  Code: %s\n\n",
			action, url, userCode)
		if !noBrowser {
			openBrowser(url)
		}
		fmt.Fprintln(os.Stderr, "Waiting for approval...")
	}
}

// openBrowser opens url in the default browser, unless this is an SSH session or has no
// display, where the URL printed beside it is all there is.
func openBrowser(url string) {
	if os.Getenv("SSH_CONNECTION") != "" {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case goosDarwin:
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", url)
	}
	if cmd.Start() == nil {
		common.SafeGo(func() { _ = cmd.Wait() })
	}
}
