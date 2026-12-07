package main

import (
	"context"
	"fmt"

	"github.com/alecthomas/kingpin/v2"

	"github.com/xconnio/deskconn/internal/deskconn"
)

type portCommands struct {
	forward *kingpin.CmdClause
	reverse *kingpin.CmdClause

	forwardMachine *string
	forwardPorts   *string

	reverseMachine *string
	reversePorts   *string
}

func registerPortCommands(app *kingpin.Application, cfgDirectory string) *portCommands {
	portCmd := app.Command("port", "Forward ports")

	forwardCmd := portCmd.Command("forward", "Listen locally and forward connections to a port on the remote machine")
	forwardMachine := machineArg(forwardCmd, "ID, name or alias of machine", cfgDirectory)
	forwardPorts := forwardCmd.Arg("listen:target",
		"Listen on local 127.0.0.1:LISTEN and connect to remote localhost:TARGET (e.g. 8080:80)").Required().String()

	reverseCmd := portCmd.Command("reverse", "Listen on the remote machine and forward connections to a local port")
	reverseMachine := machineArg(reverseCmd, "ID, name or alias of machine", cfgDirectory)
	reversePorts := reverseCmd.Arg("listen:target",
		"Listen on remote port LISTEN (all interfaces) and connect to local localhost:TARGET "+
			"(e.g. 9000:3000)").Required().String()

	return &portCommands{
		forward:        forwardCmd,
		reverse:        reverseCmd,
		forwardMachine: forwardMachine,
		forwardPorts:   forwardPorts,
		reverseMachine: reverseMachine,
		reversePorts:   reversePorts,
	}
}

func dispatchPortCommand(parsedCmd string, cmds *portCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.forward.FullCommand():
		exitOnErr(forwardPort(cfgDirectory, *cmds.forwardMachine, *cmds.forwardPorts))
	case cmds.reverse.FullCommand():
		exitOnErr(reversePort(cfgDirectory, *cmds.reverseMachine, *cmds.reversePorts))
	default:
		return false
	}
	return true
}

func forwardPort(cfgDirectory, machine, mapping string) error {
	localPort, remotePort, err := deskconn.ParsePortMapping(mapping)
	if err != nil {
		return err
	}
	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return err
	}

	mode := deskconn.DefaultMode(cfgDirectory, realm, "")
	fmt.Printf("Forwarding 127.0.0.1:%s -> %s:%s\n", localPort, machine, remotePort)
	return runUntilInterrupted("Stopping port forwarding...", func(ctx context.Context) error {
		return deskconn.RunPortForward(ctx, mode, realm, cfgDirectory, remotePort, localPort)
	})
}

func reversePort(cfgDirectory, machine, mapping string) error {
	remotePort, localPort, err := deskconn.ParsePortMapping(mapping)
	if err != nil {
		return err
	}
	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return err
	}

	mode := deskconn.DefaultMode(cfgDirectory, realm, "")
	fmt.Printf("Reverse forwarding %s:%s -> 127.0.0.1:%s\n", machine, remotePort, localPort)
	return runUntilInterrupted("Stopping reverse port forwarding...", func(ctx context.Context) error {
		return deskconn.RunPortReverse(ctx, mode, realm, cfgDirectory, remotePort, localPort)
	})
}
