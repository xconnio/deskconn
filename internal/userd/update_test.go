package userd_test

import (
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/userd"
)

type fakeUpdater struct{ starts atomic.Int32 }

func (*fakeUpdater) Status() common.MachineVersion {
	return common.MachineVersion{Version: "0.1.0", CanUpdate: true}
}

func (f *fakeUpdater) Start() (common.MachineVersion, error) {
	f.starts.Add(1)
	return common.MachineVersion{Version: "0.1.0", CanUpdate: true,
		Update: &common.MachineUpdate{State: common.UpdateInstalling, Version: "0.2.0"}}, nil
}

func (*fakeUpdater) Latest() (string, error) { return "0.2.0", nil }

// Everyone who reaches a machine may ask its version; only its owner may update it, not even its
// admins. Its own user does by the local procedures.
func TestOnlyTheOwnerUpdates(t *testing.T) {
	dir := t.TempDir()
	router, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "app.sock"))
	require.NoError(t, err)
	t.Cleanup(router.Close)
	t.Cleanup(func() { _ = listener.Close() })
	updater := &fakeUpdater{}
	backend := userd.NewDeskconn(false, dir)
	backend.ServeUpdates(updater)
	require.NoError(t, backend.Register(session))
	for uri, handler := range userd.LocalUpdateHandlers(updater) {
		require.NoError(t, session.Register(uri, handler).Send().Err)
	}

	for role, allowed := range map[string]bool{
		common.RoleOwner: true, common.RoleAdmin: false, common.RoleMember: false, "local": false,
	} {
		t.Run(role, func(t *testing.T) {
			caller, err := connectAs(router, common.LocalRealm, "alice", role)
			require.NoError(t, err)
			keys, err := common.ClientKeyExchange(caller)
			require.NoError(t, err)

			data, err := common.EncryptedCall(caller, common.ProcedureMachineVersion, []byte("{}"), keys)
			require.NoError(t, err)
			var version common.MachineVersion
			require.NoError(t, json.Unmarshal(data, &version))
			require.Equal(t, updater.Status(), version)

			before := updater.starts.Load()
			data, err = common.EncryptedCall(caller, common.ProcedureMachineUpdate, []byte("{}"), keys)
			if !allowed {
				require.ErrorContains(t, err, common.ErrNotAuthorized)
				require.Equal(t, before, updater.starts.Load())
				return
			}
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(data, &version))
			require.Equal(t, common.UpdateInstalling, version.Update.State)
			require.Equal(t, before+1, updater.starts.Load())
		})
	}

	resp := session.Call(common.ProcedureUpdate).Send()
	require.NoError(t, resp.Err)
	status, err := resp.ArgDict(0)
	require.NoError(t, err)
	version, err := status.String("version")
	require.NoError(t, err)
	require.Equal(t, "0.1.0", version)
	require.Equal(t, "0.2.0", session.Call(common.ProcedureUpdateLatest).Send().ArgStringOr(0, ""))
}
