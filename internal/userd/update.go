package userd

import (
	"context"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// Updater updates this machine's deskconn.
type Updater interface {
	// Status is the version running, and the update under way.
	Status() common.MachineVersion
	// Start starts updating to the latest release, unless it's what's running or an update is
	// already under way, and returns the status then.
	Start() (common.MachineVersion, error)
	// Latest is the latest release's version.
	Latest() (string, error)
}

// ServeUpdates has Register serve this machine's version, and updating it with updater.
func (d *Deskconn) ServeUpdates(updater Updater) { d.updater = updater }

func (d *Deskconn) handleMachineVersion(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	return encryptResult(enc, d.updater.Status())
}

// handleMachineUpdate starts an update, for the machine's owner only: its admins manage what it
// serves, not what it runs.
func (d *Deskconn) handleMachineUpdate(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if inv.CallerAuthRole() != common.RoleOwner {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owner can update it")
	}
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	// Nothing to read, but a caller whose keys aren't these is told so before anything starts.
	if errResult := decryptArgs(enc, inv, &struct{}{}); errResult != nil {
		return errResult
	}
	status, err := d.updater.Start()
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return encryptResult(enc, status)
}

// LocalUpdateHandlers are the procedures updating this machine for its own user, by URI. Only
// the local socket reaches them, and whoever does could run desk self update.
func LocalUpdateHandlers(updater Updater) map[string]xconn.InvocationHandler {
	status := func(status common.MachineVersion, err error) *xconn.Result {
		if err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		dict, err := toDict(status)
		if err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		return xconn.NewResult(dict)
	}
	return map[string]xconn.InvocationHandler{
		common.ProcedureUpdate: func(context.Context, *xconn.Invocation) *xconn.Result {
			return status(updater.Start())
		},
		common.ProcedureUpdateStatus: func(context.Context, *xconn.Invocation) *xconn.Result {
			return status(updater.Status(), nil)
		},
		common.ProcedureUpdateLatest: func(context.Context, *xconn.Invocation) *xconn.Result {
			latest, err := updater.Latest()
			if err != nil {
				return xconn.NewResultError(common.ErrOperationFailed, err.Error())
			}
			return xconn.NewResult(latest)
		},
	}
}
