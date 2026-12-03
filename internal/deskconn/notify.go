package deskconn

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xconnio/deskconn/internal/common"
)

// Notify shows title and body on machine, by name, alias or ID, as this client's user: on the
// machine itself, connected to as DefaultMode picks.
func Notify(cfgDirectory, machine, title, body string) error {
	realm, err := MachineRealm(machine, cfgDirectory)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(common.NotifyArgs{Title: title, Body: body})
	if err != nil {
		return err
	}
	err = FileOp(context.Background(), realm, cfgDirectory, common.ProcedureNotify, payload, "")
	if err != nil && strings.Contains(err.Error(), common.ErrNoSuchProcedure) {
		return fmt.Errorf("%s doesn't show notifications yet: update it with desk self update", machine)
	}
	return err
}
