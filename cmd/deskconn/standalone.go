package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	auth "github.com/xconnio/xconn/bindings/go/auth"
)

const (
	modeManaged    = "managed"
	modeStandalone = "standalone"
)

func printKeyPair() error {
	publicKey, privateKey, err := auth.GenerateCryptoSignKeyPair()
	if err != nil {
		return err
	}
	fmt.Printf("Public Key:  %s\nPrivate Key: %s\n", publicKey, privateKey)
	return nil
}

// addStandaloneMachine checks machine's name, URL, certificate fingerprint and private key,
// asks for its password if it has no private key, then saves it, without connecting: the
// machine may well be offline. Saving one of them is what lets connecting never ask.
func addStandaloneMachine(cfgDirectory string, machine common.StandaloneMachine) error {
	if strings.TrimSpace(machine.Name) == "" || strings.ContainsAny(machine.Name, " \t\n:") {
		return &usageError{msg: "machine name can't be empty or contain spaces or ':'"}
	}
	if machine.Name == common.ThisMachineName {
		return &usageError{msg: fmt.Sprintf("%q names this machine itself; choose another name", machine.Name)}
	}
	u, err := connectivity.ParseStandaloneURL(machine.URL)
	if err != nil {
		return err
	}
	if u.Scheme == connectivity.SchemeYamux && machine.CertHash != "" {
		return &usageError{msg: "--cert-hash is for quic:// and https:// URLs: yamux has no TLS"}
	}
	if _, err := connectivity.StandaloneTLSConfig(machine.CertHash); err != nil {
		return err
	}
	if machine.Username == "" {
		machine.Username = common.CurrentUsername()
	}
	if machine.PrivateKey != "" {
		if _, err := auth.NewCryptoSignAuthenticator(machine.Username, machine.PrivateKey, nil); err != nil {
			return errors.New("invalid private key: expected the hex private key `desk keygen` prints")
		}
	} else {
		password, err := readStandalonePassword(machine.Name, machine.Username)
		if err != nil {
			return err
		}
		machine.Password = password
	}

	if err := deskconn.AddStandaloneMachine(cfgDirectory, machine); err != nil {
		return err
	}
	fmt.Printf("Added standalone machine %q. Connect with desk shell %s\n", machine.Name, machine.Name)
	return nil
}

// removeStandaloneMachine deletes the standalone machine saved as name. Machines of the
// account aren't saved on this client, so there's nothing to remove for them.
func removeStandaloneMachine(cfgDirectory, name string) error {
	err := deskconn.RemoveStandaloneMachine(cfgDirectory, name)
	if errors.Is(err, deskconn.ErrStandaloneMachineNotFound) {
		managed, _ := common.MachinesFromCfg(cfgDirectory)
		if _, ok := deskconn.ManagedMachineNamed(managed, name); ok {
			return fmt.Errorf("%q is a managed machine; desk machine remove only removes standalone machines "+
				"(to remove a managed machine from your account, run desk machine detach on it)", name)
		}
		return fmt.Errorf("no standalone machine named %q; see desk machine ls", name)
	}
	if err != nil {
		return err
	}
	disconnectRemovedMachine(cfgDirectory, name)
	fmt.Printf("Removed standalone machine %q.\n", name)
	return nil
}

// disconnectRemovedMachine has the local daemon, if it's running, drop its connection to the
// standalone machine just removed as name: one added again under that name, maybe with
// another URL or login, gets a connection of its own rather than the old one.
func disconnectRemovedMachine(cfgDirectory, name string) {
	if !deskconn.DaemonRunning(cfgDirectory) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := connectivity.ConnectDaemon(ctx, cfgDirectory)
	if err != nil {
		return
	}
	defer func() { _ = session.Leave() }()
	kwargs := map[string]any{common.DisconnectKwargRealm: common.StandaloneMachineRealm(name)}
	if err := session.Call(common.ProcedureDisconnect).Kwargs(kwargs).SendContext(ctx).Err; err != nil {
		fmt.Fprintf(os.Stderr, "warning: the local daemon may still be connected to %s: %v\n", name, err)
	}
}
