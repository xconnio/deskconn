package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/alecthomas/kingpin/v2"

	"github.com/xconnio/deskconn/internal/deskconn"
)

type notifyCommands struct {
	notify  *kingpin.CmdClause
	machine *string
	message *[]string
	title   *string
}

func registerNotifyCommands(app *kingpin.Application, cfgDirectory string) *notifyCommands {
	cmd := app.Command("notify", "Show a notification on one of your machines")
	return &notifyCommands{
		notify:  cmd,
		machine: machineArg(cmd, "ID, name or alias of the machine to notify", cfgDirectory),
		message: cmd.Arg("message", "What the notification says; put -- before one that starts with -").Strings(),
		title:   cmd.Flag("title", "The notification's title (default: Deskconn)").String(),
	}
}

func dispatchNotifyCommand(parsedCmd string, cmds *notifyCommands, cfgDirectory string) bool {
	if parsedCmd != cmds.notify.FullCommand() {
		return false
	}
	exitOnErr(runNotify(cfgDirectory, *cmds.machine, *cmds.title, *cmds.message))
	return true
}

// runNotify sends title and message, its words joined, to machine, and says which machine it
// reached.
func runNotify(cfgDirectory, machine, title string, message []string) error {
	title = strings.TrimSpace(title)
	body := strings.TrimSpace(strings.Join(message, " "))
	if title == "" && body == "" {
		return errors.New("give a message, a --title, or both")
	}
	name, err := deskconn.Notify(cfgDirectory, machine, title, body)
	if err != nil {
		return err
	}
	fmt.Printf("Notified %s\n", name)
	return nil
}
