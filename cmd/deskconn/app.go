package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/alecthomas/kingpin/v2"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
)

type appCommands struct {
	ls         *kingpin.CmdClause
	register   *kingpin.CmdClause
	unregister *kingpin.CmdClause
	enable     *kingpin.CmdClause
	disable    *kingpin.CmdClause

	lsMachine         *string
	registerMachine   *string
	registerDirectory *string
	unregisterMachine *string
	unregisterID      *string
	enableMachine     *string
	enableIDs         *[]string
	enableAll         *bool
	disableMachine    *string
	disableIDs        *[]string
	disableAll        *bool
}

func registerAppCommands(app *kingpin.Application, cfgDirectory string) *appCommands {
	const machineHelp = "ID, name or alias of machine"

	appCmd := app.Command("app", "Manage a machine's apps and features")
	cmds := &appCommands{}

	cmds.ls = appCmd.Command("ls", "List a machine's apps and features")
	cmds.lsMachine = machineArg(cmds.ls, machineHelp, cfgDirectory)

	cmds.register = appCmd.Command("register", "Register a manifest app, or replace the one with the same id")
	cmds.registerMachine = machineArg(cmds.register, machineHelp, cfgDirectory)
	cmds.registerDirectory = cmds.register.Arg("dir", "Directory with the app's app.yaml").Required().ExistingDir()

	cmds.unregister = appCmd.Command("unregister", "Remove a manifest app")
	cmds.unregisterMachine = machineArg(cmds.unregister, machineHelp, cfgDirectory)
	cmds.unregisterID = cmds.unregister.Arg("id", "App id").Required().String()

	cmds.enable = appCmd.Command("enable", "Enable apps or features (see desk app ls)")
	cmds.enableMachine = machineArg(cmds.enable, machineHelp, cfgDirectory)
	cmds.enableIDs = cmds.enable.Arg("ids", "App or feature ids, e.g. files terminal notify").Strings()
	cmds.enableAll = cmds.enable.Flag("all", "Enable every app and feature").Bool()

	cmds.disable = appCmd.Command("disable", "Disable apps or features (see desk app ls)")
	cmds.disableMachine = machineArg(cmds.disable, machineHelp, cfgDirectory)
	cmds.disableIDs = cmds.disable.Arg("ids", "App or feature ids, e.g. files terminal notify").Strings()
	cmds.disableAll = cmds.disable.Flag("all", "Disable every app and feature").Bool()

	return cmds
}

func dispatchAppCommand(parsedCmd string, cmds *appCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.ls.FullCommand():
		exitOnErr(listApps(cfgDirectory, *cmds.lsMachine))
	case cmds.register.FullCommand():
		exitOnErr(registerApp(cfgDirectory, *cmds.registerMachine, *cmds.registerDirectory))
	case cmds.unregister.FullCommand():
		exitOnErr(unregisterApp(cfgDirectory, *cmds.unregisterMachine, *cmds.unregisterID))
	case cmds.enable.FullCommand():
		exitOnErr(setAppsEnabled(cfgDirectory, *cmds.enableMachine, *cmds.enableIDs, *cmds.enableAll, true))
	case cmds.disable.FullCommand():
		exitOnErr(setAppsEnabled(cfgDirectory, *cmds.disableMachine, *cmds.disableIDs, *cmds.disableAll, false))
	default:
		return false
	}
	return true
}

func listApps(cfgDirectory, machine string) error {
	var apps []struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Kind     string   `json:"kind"`
		Enabled  bool     `json:"enabled"`
		Requires []string `json:"requires"`
		Manifest bool     `json:"manifest"`
	}
	if err := deskconn.CallMachine(cfgDirectory, machine, common.ProcedureCapabilitiesList, nil,
		&apps); err != nil {
		return err
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tNAME\tKIND\tENABLED\tMANIFEST\tREQUIRES")
	for _, a := range apps {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%t\t%s\n", a.ID, a.Name, a.Kind, a.Enabled, a.Manifest,
			strings.Join(a.Requires, ","))
	}
	return w.Flush()
}

func registerApp(cfgDirectory, machine, directory string) error {
	files, err := common.ReadManifestFiles(directory)
	if err != nil {
		return err
	}

	var id string
	if err := deskconn.CallMachine(cfgDirectory, machine, common.ProcedureManifestRegister,
		common.ManifestRegisterArgs{Files: files}, &id); err != nil {
		return err
	}
	fmt.Printf("registered %s on %s\n", id, machine)
	return nil
}

func unregisterApp(cfgDirectory, machine, id string) error {
	if err := deskconn.CallMachine(cfgDirectory, machine, common.ProcedureManifestUnregister,
		common.ManifestUnregisterArgs{ID: id}, nil); err != nil {
		return err
	}
	fmt.Printf("unregistered %s from %s\n", id, machine)
	return nil
}

// listedApp is one app or feature as capabilities.list lists it.
type listedApp struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// setAppsEnabled enables or disables the apps and features ids names on machine, or every one
// with all. Enabling goes in rounds, so what's needed is enabled before what needs it;
// disabling one disables what needs it too.
func setAppsEnabled(cfgDirectory, machine string, ids []string, all, enabled bool) error {
	if all == (len(ids) > 0) {
		return &usageError{msg: "name the apps or features to change, or pass --all"}
	}
	var apps []listedApp
	if err := deskconn.CallMachine(cfgDirectory, machine, common.ProcedureCapabilitiesList, nil,
		&apps); err != nil {
		return err
	}
	if all {
		for _, a := range apps {
			ids = append(ids, a.ID)
		}
	}
	listed := map[string]listedApp{}
	for _, a := range apps {
		listed[a.ID] = a
	}
	var pending []string
	for _, id := range ids {
		a, ok := listed[id]
		if !ok {
			return &usageError{msg: fmt.Sprintf("%s has no app or feature %q: see desk app ls %s", machine, id, machine)}
		}
		if a.Enabled != enabled && !slices.Contains(pending, id) {
			pending = append(pending, id)
		}
	}

	state := "disabled"
	if enabled {
		state = "enabled"
	}
	var changed []string
	for len(pending) > 0 {
		var failed []string
		var lastErr error
		for _, id := range pending {
			if err := setAppEnabled(cfgDirectory, machine, id, enabled); err != nil {
				failed, lastErr = append(failed, id), err
				continue
			}
			changed = append(changed, id)
		}
		if len(failed) == len(pending) {
			if len(changed) > 0 {
				fmt.Printf("%s %s on %s\n", state, strings.Join(changed, ", "), machine)
			}
			return wampError(lastErr)
		}
		pending = failed
	}
	if len(changed) == 0 {
		fmt.Printf("already %s on %s\n", state, machine)
		return nil
	}
	fmt.Printf("%s %s on %s\n", state, strings.Join(changed, ", "), machine)
	return nil
}

func setAppEnabled(cfgDirectory, machine, id string, enabled bool) error {
	return deskconn.CallMachine(cfgDirectory, machine, common.ProcedureCapabilitiesSet,
		common.CapabilitiesSetArgs{ID: id, Enabled: enabled}, nil)
}
