package userd_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
)

// pendingLoginCloud is a cloud whose logins show their prompt and then wait, unapproved,
// until they're given up; each one's context is sent on ended once it is.
func pendingLoginCloud(ended chan<- error) *deskconn.Cloud {
	return &deskconn.Cloud{
		Login: func(ctx context.Context, _, _, _ string, prompt func(url, userCode string)) (string, time.Time, error) {
			prompt("https://example.com/login", "ABCD-EFGH")
			<-ctx.Done()
			ended <- ctx.Err()
			return "", time.Time{}, ctx.Err()
		},
	}
}

// newAuthSessions serves Auth's procedures for a home of its own, returning sessions to call
// them on.
func newAuthSessions(t *testing.T) (caller, other *xconn.Session) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfgDirectory, err := common.CfgDirectory()
	require.NoError(t, err)

	router, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	require.NoError(t, router.AddRealm(common.LocalRealm, &xconn.RealmConfig{}))
	host, err := xconn.ConnectInMemory(router, common.LocalRealm)
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Close() })
	for uri, handler := range userd.NewAuth(userd.NewClientSessions(), cfgDirectory).Handlers() {
		require.NoError(t, host.Register(uri, handler).Send().Err)
	}
	caller, err = xconn.ConnectInMemory(router, common.LocalRealm)
	require.NoError(t, err)
	t.Cleanup(func() { _ = caller.Close() })
	other, err = xconn.ConnectInMemory(router, common.LocalRealm)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	return caller, other
}

// startLogin starts a login on caller, returning its stream once it has sent where to
// approve it.
func startLogin(t *testing.T, caller *xconn.Session) *xconn.Call {
	t.Helper()
	stream, err := caller.Call(common.ProcedureLogin).StreamContext(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { stream.Close() })
	result, err := stream.Receive(t.Context())
	require.NoError(t, err)
	require.True(t, result.Progress())
	prompt, err := result.ArgDict(0)
	require.NoError(t, err)
	require.Equal(t, "https://example.com/login", prompt.StringOr("url", ""))
	require.Equal(t, "ABCD-EFGH", prompt.StringOr("code", ""))
	return stream
}

func TestLoginCanceled(t *testing.T) {
	ended := make(chan error, 1)
	deskconn.SetCloud(pendingLoginCloud(ended))
	t.Cleanup(func() { deskconn.SetCloud(nil) })
	caller, other := newAuthSessions(t)

	stream := startLogin(t, caller)
	require.ErrorContains(t, other.Call(common.ProcedureLogin).SendContext(t.Context()).Err,
		"already under way", "one login at a time")

	canceled := other.Call(common.ProcedureLoginCancel).SendContext(t.Context())
	require.NoError(t, canceled.Err)
	require.True(t, canceled.ArgBoolOr(0, false))
	require.ErrorIs(t, <-ended, context.Canceled)
	_, err := stream.Receive(t.Context())
	require.ErrorContains(t, err, "login canceled")

	canceled = other.Call(common.ProcedureLoginCancel).SendContext(t.Context())
	require.NoError(t, canceled.Err)
	require.False(t, canceled.ArgBoolOr(0, true), "no login to cancel")

	status := other.Call(common.ProcedureLoginStatus).SendContext(t.Context())
	require.NoError(t, status.Err)
	dict, err := status.ArgDict(0)
	require.NoError(t, err)
	require.False(t, dict.BoolOr("signed_in", true))
	require.False(t, dict.BoolOr("expired", true))
}

// A login given up frees the way for another at once, though it takes a while to end, as one
// waiting on the cloud does.
func TestLoginAgainRightAfterCanceling(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	deskconn.SetCloud(&deskconn.Cloud{
		Login: func(ctx context.Context, _, _, _ string, prompt func(url, userCode string)) (string, time.Time, error) {
			prompt("https://example.com/login", "ABCD-EFGH")
			<-ctx.Done()
			<-release
			return "", time.Time{}, ctx.Err()
		},
	})
	t.Cleanup(func() { deskconn.SetCloud(nil) })
	caller, other := newAuthSessions(t)

	startLogin(t, caller)
	canceled := other.Call(common.ProcedureLoginCancel).SendContext(t.Context())
	require.NoError(t, canceled.Err)
	require.True(t, canceled.ArgBoolOr(0, false))
	startLogin(t, other)
}

func TestLoginGivenUpWhenCallerLeaves(t *testing.T) {
	ended := make(chan error, 1)
	deskconn.SetCloud(pendingLoginCloud(ended))
	t.Cleanup(func() { deskconn.SetCloud(nil) })
	caller, other := newAuthSessions(t)

	startLogin(t, caller)
	require.NoError(t, caller.Close())
	select {
	case err := <-ended:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("the login outlived its caller")
	}

	// And a new one may start.
	startLogin(t, other)
}
