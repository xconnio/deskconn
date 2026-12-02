package deskconn_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

const (
	laptop   = "Laptop"
	laptopID = "laptop-id"
)

// startNotifyCloud starts a cloud whose user has a laptop.
func startNotifyCloud(t *testing.T) (*fakeCloud, string) {
	t.Helper()
	f := &fakeCloud{keys: map[string]string{}, machines: []common.Machine{{Authid: laptopID, Name: laptop}}}
	startCloud(t, f)
	cfgDirectory, err := common.CfgDirectory()
	require.NoError(t, err)
	return f, cfgDirectory
}

func TestNotifyAsTheSignedInUser(t *testing.T) {
	f, cfgDirectory := startNotifyCloud(t)
	prompt := func(_, _ string) {}
	_, err := deskconn.Login(context.Background(), prompt)
	require.NoError(t, err)

	name, err := deskconn.Notify(cfgDirectory, laptop, "Claude", "Task done")
	require.NoError(t, err)
	require.Equal(t, laptop, name)
	name, err = deskconn.Notify(cfgDirectory, laptopID, "Build done", "")
	require.NoError(t, err)
	require.Equal(t, laptop, name)

	f.Lock()
	defer f.Unlock()
	require.Equal(t, []notification{
		{cloudUser, laptopID, "Claude", "Task done"},
		{cloudUser, laptopID, "Build done", ""},
	}, f.notified)
}

func TestNotifyNeedsALogin(t *testing.T) {
	f, cfgDirectory := startNotifyCloud(t)
	require.NoError(t, deskconn.CacheMachines(cfgDirectory, f.machines))

	_, err := deskconn.Notify(cfgDirectory, laptop, "", "hi")

	require.Error(t, err)
	require.Empty(t, f.notified)
}

func TestNotifySaysWhyTheMachineWasNotReached(t *testing.T) {
	f, cfgDirectory := startNotifyCloud(t)
	_, err := deskconn.Login(context.Background(), func(_, _ string) {})
	require.NoError(t, err)
	f.Lock()
	f.notifyErr = &xconn.Error{URI: "io.xconn.error.notification_failed",
		Args: []any{"Machine 'Laptop' not reached: offline"}}
	f.Unlock()

	_, err = deskconn.Notify(cfgDirectory, laptop, "", "hi")

	require.EqualError(t, err, "Machine 'Laptop' not reached: offline")
}

func TestNotifyErrorsReadAsTheServiceSaysThem(t *testing.T) {
	// With nothing to say, the URI is all there is.
	bare := &xconn.Error{URI: "io.xconn.error.desktop_not_found"}
	require.Equal(t, bare, deskconn.NotifyError(bare))
	plain := errors.New("connection refused")
	require.Equal(t, plain, deskconn.NotifyError(plain))
}
