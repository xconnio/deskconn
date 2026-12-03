package connectivity_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	app "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/notify"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

const notifyProcedure = "com.deskconn.desktop.m1.notify"

// notifyRouter serves a realm where role "machine" may register notifyProcedure and role
// "old-hub-machine" may not, as on a Hub without the permission.
func notifyRouter(t *testing.T) *api.Router {
	t.Helper()
	router, err := api.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	require.NoError(t, router.AddRealm("cloud", &api.RealmConfig{Roles: []api.RealmRole{
		{Name: "machine", Permissions: []api.Permission{{URI: notifyProcedure, MatchPolicy: "exact", AllowRegister: true}}},
		{Name: "old-hub-machine"},
	}}))
	return router
}

func connectAs(t *testing.T, router *api.Router, role string) *api.Session {
	t.Helper()
	base, err := api.ConnectInMemoryBase(router, "cloud", "m1", role, &serializers.MsgPackSerializer{}, 16)
	require.NoError(t, err)
	session, err := api.NewSession(base, base.Serializer())
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func ignore(context.Context, notify.Notification) error { return nil }

func TestNotifyIsRegisteredAgainWhenTheRouterStillHoldsIt(t *testing.T) {
	router := notifyRouter(t)
	// The last session, which the router hasn't noticed is gone.
	unregister, err := app.RegisterNotify(t.Context(), connectAs(t, router, "machine"), notifyProcedure, "", ignore)
	require.NoError(t, err)
	defer unregister()

	_, err = app.RegisterNotify(t.Context(), connectAs(t, router, "machine"), notifyProcedure, "", ignore)

	require.Error(t, err, "the cycle fails, for the next one to register it")
}

func TestNotifyIsOffOnAHubThatDoesNotAllowIt(t *testing.T) {
	router := notifyRouter(t)

	unregister, err := app.RegisterNotify(t.Context(), connectAs(t, router, "old-hub-machine"), notifyProcedure, "",
		ignore)

	require.NoError(t, err, "the machine still connects, without notifications")
	unregister()
}
