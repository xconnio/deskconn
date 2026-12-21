package connectivity_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	app "github.com/xconnio/deskconn/internal/connectivity"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// TestSitesReachOnlyTheirProcedures: a site's key is held to its own procedures both on the device
// router, connected directly, and at the applications, whatever let it through before.
func TestSitesReachOnlyTheirProcedures(t *testing.T) {
	device, err := app.NewDeviceRouter(deviceRealm)
	require.NoError(t, err)
	t.Cleanup(device.Close)
	apps, listener, _, err := app.StartAppLayer(deviceRealm, filepath.Join(t.TempDir(), "app.sock"))
	require.NoError(t, err)
	t.Cleanup(apps.Close)
	t.Cleanup(func() { _ = listener.Close() })

	const settings = "com.deskconn.admin.capabilities.set"
	procedures := []string{
		common.ProcedureTerminalStream, common.ProcedureShellStream, common.ProcedureFileBrowse,
		common.ProcedureFileDelete, settings,
	}
	allowed := map[string][]string{
		common.RoleShell:  {common.ProcedureTerminalStream, common.ProcedureShellStream},
		common.RoleFiles:  {common.ProcedureFileBrowse, common.ProcedureFileDelete},
		common.RoleReview: {common.ProcedureFileBrowse},
		common.RoleOwner:  procedures,
	}
	for name, router := range map[string]*api.Router{"device": device, "applications": apps} {
		callee, err := api.ConnectInMemory(router, deviceRealm)
		require.NoError(t, err)
		for _, procedure := range procedures {
			require.NoError(t, callee.Register(procedure, func(context.Context, *api.Invocation) *api.Result {
				return api.NewResult()
			}).Send().Err)
		}
		for role, may := range allowed {
			base, err := api.ConnectInMemoryBase(router, deviceRealm, "alice", role, &serializers.MsgPackSerializer{}, 16)
			require.NoError(t, err)
			caller, err := api.NewSession(base, base.Serializer())
			require.NoError(t, err)
			t.Cleanup(func() { _ = caller.Close() })
			for _, procedure := range procedures {
				err := caller.Call(procedure).Send().Err
				if slices.Contains(may, procedure) {
					require.NoError(t, err, "%s: %s calling %s", name, role, procedure)
				} else {
					require.ErrorContains(t, err, "wamp.error.", "%s: %s calling %s", name, role, procedure)
				}
			}
		}
	}
}
