package userd

import (
	"context"
	"sync"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

// Machines refreshes and detaches the signed-in account's machines, for the desktop app (see
// common.ProcedureMachineRefresh).
type Machines struct {
	clients      *ClientSessions
	cfgDirectory string

	// mu has one call at a time change the machines saved in config.yml.
	mu sync.Mutex
}

func NewMachines(clients *ClientSessions, cfgDirectory string) *Machines {
	return &Machines{clients: clients, cfgDirectory: cfgDirectory}
}

// Handlers are Machines's procedures, by URI.
func (m *Machines) Handlers() map[string]xconn.InvocationHandler {
	return map[string]xconn.InvocationHandler{
		common.ProcedureMachineRefresh: m.refresh,
		common.ProcedureMachineDetach:  m.detach,
	}
}

func (m *Machines) refresh(context.Context, *xconn.Invocation) *xconn.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Without any saved, there are no aliases to keep. A config.yml that can't be read fails the
	// save below.
	cached, _ := common.MachinesFromCfg(m.cfgDirectory)
	machines, err := deskconn.RefreshMachines(m.cfgDirectory, cached) //nolint:contextcheck // the CLI's, without one
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	if err := deskconn.CacheMachines(m.cfgDirectory, machines); err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return xconn.NewResult()
}

func (m *Machines) detach(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	authID, err := inv.ArgString(0)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, err := deskconn.DetachMachine(ctx, m.cfgDirectory, authID)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	if machine.Realm != "" {
		m.clients.Disconnect(machine.Realm)
	}
	return xconn.NewResult()
}
