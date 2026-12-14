package deskconn

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xconnio/deskconn/internal/common"
)

// Notify shows title and body on machine, by name, alias or ID, as from this machine, by its
// hostname: on the machine itself, connected to as DefaultMode picks.
func Notify(cfgDirectory, machine, title, body string) error {
	realm, err := MachineRealm(machine, cfgDirectory)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(common.NotifyArgs{Title: title, Body: body, Machine: loginHostname()})
	if err != nil {
		return err
	}
	err = FileOp(context.Background(), realm, cfgDirectory, common.ProcedureNotify, payload)
	if err != nil && strings.Contains(err.Error(), common.ErrNoSuchProcedure) {
		return fmt.Errorf("%s doesn't show notifications: enable notify there with desk setup, or as its "+
			"owner or admin with desk app enable %s notify (an older deskconn there needs desk self update)",
			machine, machine)
	}
	return err
}
