package deskconn_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
)

// The daemon refreshes the account's machines and detaches them, for the desktop app: one that's
// offline like any other, and this machine with its credentials.
func TestDaemonRefreshesAndDetachesMachines(t *testing.T) {
	own := common.Machine{Authid: "machine-own", Name: "office", Realm: "realm-own", Role: common.RoleOwner}
	other := common.Machine{Authid: "machine-other", Name: "laptop", Realm: "realm-other", Role: common.RoleOwner}
	f := &fakeCloud{keys: map[string]string{}, machines: []common.Machine{own, other}}
	startCloud(t, f)
	cfgDirectory, err := common.CfgDirectory()
	require.NoError(t, err)
	_, err = deskconn.Login(t.Context(), func(string, string) {})
	require.NoError(t, err)
	aliased := other
	aliased.Alias = "travel"
	require.NoError(t, deskconn.CacheMachines(cfgDirectory, []common.Machine{aliased}))
	credentials, err := common.CredentialsFilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(credentials, []byte(`{"realm":"realm-own","authid":"machine-own"}`), 0o600))

	router, listener, session, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(t.TempDir(), "app.sock"))
	require.NoError(t, err)
	t.Cleanup(router.Close)
	t.Cleanup(func() { _ = listener.Close() })
	for uri, handler := range userd.NewMachines(userd.NewClientSessions(), cfgDirectory).Handlers() {
		require.NoError(t, session.Register(uri, handler).Send().Err)
	}
	saved := func() []common.Machine {
		machines, err := common.MachinesFromCfg(cfgDirectory)
		require.NoError(t, err)
		return machines
	}

	require.NoError(t, session.Call(common.ProcedureMachineRefresh).Send().Err)
	require.Equal(t, []common.Machine{own, aliased}, saved(), "saved with their roles, keeping aliases")

	require.NoError(t, session.Call(common.ProcedureMachineDetach).Args(other.Authid).Send().Err)
	require.Equal(t, []common.Machine{own}, saved())
	require.FileExists(t, credentials, "another machine's detaching leaves this one attached")

	require.Error(t, session.Call(common.ProcedureMachineDetach).Args("machine-unknown").Send().Err)
	require.Equal(t, []common.Machine{own}, saved())

	require.NoError(t, session.Call(common.ProcedureMachineDetach).Args(own.Authid).Send().Err)
	require.Empty(t, saved())
	require.NoFileExists(t, credentials)
}
