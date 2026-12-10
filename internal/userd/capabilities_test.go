package userd_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// Only a machine's owners and admins may enable or disable apps. Remote callers reach
// capabilities.set through xconn's bridge, which keeps their roles.
func TestCapabilitiesSetNeedsManager(t *testing.T) {
	const machineRealm = "machine"
	dir := t.TempDir()
	appRouter, appListener, appSession, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "app.sock"))
	require.NoError(t, err)
	t.Cleanup(appRouter.Close)
	t.Cleanup(func() { _ = appListener.Close() })

	require.NoError(t, userd.NewDeskconn(false, dir).Register(appSession))

	device, err := xconnd.NewDeviceRouter(machineRealm)
	require.NoError(t, err)
	t.Cleanup(device.Close)
	bridge, err := xconn.ConnectInMemory(device, machineRealm)
	require.NoError(t, err)
	applicationBridge, err := xconnd.NewBridge(t.Context(), bridge, &xconnd.App{
		Session: appSession,
		NewSession: func(authID, authRole string) (*xconn.Session, error) {
			return connectAs(appRouter, common.LocalRealm, authID, authRole)
		},
		Prefixes: []string{common.ProcedurePrefix, common.ProcedureAdminPrefix},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, applicationBridge.Close()) })

	set := func(t *testing.T, caller *xconn.Session, enabled bool) error {
		t.Helper()
		return setApp(caller, "files", enabled)
	}
	enabled := func(t *testing.T, caller *xconn.Session) bool {
		t.Helper()
		return findApp(t, caller, "files").Enabled
	}

	for _, role := range []string{common.RoleOwner, common.RoleAdmin} {
		t.Run(role, func(t *testing.T) {
			caller, err := connectAs(device, machineRealm, "alice", role)
			require.NoError(t, err)
			require.NoError(t, set(t, caller, false))
			require.False(t, enabled(t, caller))
			require.NoError(t, set(t, caller, true))
			require.True(t, enabled(t, caller))
		})
	}

	t.Run("member", func(t *testing.T) {
		caller, err := connectAs(device, machineRealm, "bob", "member")
		require.NoError(t, err)
		require.ErrorContains(t, set(t, caller, false), common.ErrNotAuthorized)
		require.True(t, enabled(t, caller))
	})

	// Cloud callers get deskconn-router's roles, which the machine router doesn't know.
	t.Run("cloud", func(t *testing.T) {
		for role, allowed := range map[string]bool{
			common.CloudRoleOwner: true, common.CloudRoleAdmin: true, "user:member": false,
		} {
			caller, err := connectAs(appRouter, common.LocalRealm, "carol", role)
			require.NoError(t, err)
			err = set(t, caller, true)
			if allowed {
				require.NoError(t, err, role)
			} else {
				require.ErrorContains(t, err, common.ErrNotAuthorized, role)
			}
		}
	})

	// Sessions on the local socket aren't managers either.
	t.Run("local", func(t *testing.T) {
		caller, err := xconn.ConnectInMemory(appRouter, common.LocalRealm)
		require.NoError(t, err)
		require.ErrorContains(t, set(t, caller, false), common.ErrNotAuthorized)
	})
}

// connectAs joins realm on router in memory, as authID with authRole.
func connectAs(router *xconn.Router, realm, authID, authRole string) (*xconn.Session, error) {
	base, err := xconn.ConnectInMemoryBase(router, realm, authID, authRole, &serializers.MsgPackSerializer{}, 16)
	if err != nil {
		return nil, err
	}
	return xconn.NewSession(base, base.Serializer())
}

// Only manifest apps have icons: manifest.file serves no other app's PNG files.
func TestExternalAppsHaveNoIcon(t *testing.T) {
	dir := t.TempDir()
	appRouter, appListener, appSession, err := xconnd.StartAppLayer(common.LocalRealm, filepath.Join(dir, "app.sock"))
	require.NoError(t, err)
	t.Cleanup(appRouter.Close)
	t.Cleanup(func() { _ = appListener.Close() })
	caps, err := userd.NewCapabilities(nil, dir, appSession)
	require.NoError(t, err)

	external := &userd.App{ID: "example", Name: "Example", Icon: "icons/example.png",
		KeyExchange: "com.deskconn.example.key.exchange"}
	require.NoError(t, caps.AddExternal(1, []*userd.App{external}))
	require.Empty(t, external.Icon)
}

// A new machine serves nothing until it's set up: every app and feature starts disabled, and
// their procedures aren't registered.
func TestEverythingStartsDisabled(t *testing.T) {
	dir := t.TempDir()
	callee, caller := setupManager(t)
	d := userd.NewDeskconn(false, dir)
	require.NoError(t, d.Register(callee))

	features := d.Features()
	require.False(t, features.Configured)
	require.NotEmpty(t, features.Apps)
	kinds := map[string]bool{}
	for _, a := range features.Apps {
		entry := a.(map[string]any)
		require.False(t, entry["enabled"].(bool), entry["id"])
		kinds[entry["kind"].(string)] = true
	}
	require.Equal(t, map[string]bool{"app": true, "feature": true}, kinds)

	for _, procedure := range []string{common.ProcedureFileBrowse, common.ProcedurePortForwardStream,
		common.ProcedureLogsStream, common.ProcedureNotify, common.ProcedureShareOpen} {
		resp := caller.Call(procedure).Send()
		require.ErrorContains(t, resp.Err, common.ErrNoSuchProcedure, procedure)
	}
	// The core stays: clients can still connect and see what's served.
	require.NoError(t, caller.Call(common.ProcedurePing).Send().Err)
	require.False(t, findApp(t, caller, "files").Enabled)
}

// SetFeatures sets them all or none, checks requirements, registers the enabled ones'
// procedures and remembers the choice.
func TestSetFeatures(t *testing.T) {
	dir := t.TempDir()
	callee, caller := setupManager(t)
	d := userd.NewDeskconn(false, dir)
	require.NoError(t, d.Register(callee))

	require.ErrorContains(t, d.SetFeatures(map[string]bool{"text-editor": true}), "requires files")
	require.ErrorContains(t, d.SetFeatures(map[string]bool{"nope": true}), "nope")
	require.False(t, d.Features().Configured)

	require.NoError(t, d.SetFeatures(map[string]bool{"files": true, "text-editor": true, "ports": true}))
	require.True(t, d.Features().Configured)
	require.True(t, findApp(t, caller, "text-editor").Enabled)
	require.False(t, findApp(t, caller, "terminal").Enabled)
	require.NotContains(t, errString(caller.Call(common.ProcedurePortForwardStream).Send().Err),
		common.ErrNoSuchProcedure)
	require.Contains(t, errString(caller.Call(common.ProcedureLogsStream).Send().Err), common.ErrNoSuchProcedure)

	restarted := userd.NewDeskconn(false, dir)
	features := restarted.Features()
	require.True(t, features.Configured)
	enabled := map[string]bool{}
	for _, a := range features.Apps {
		entry := a.(map[string]any)
		enabled[entry["id"].(string)] = entry["enabled"].(bool)
	}
	require.True(t, enabled["files"])
	require.True(t, enabled["ports"])
	require.False(t, enabled["logs"])
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
