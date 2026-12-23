package main

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
)

const (
	testCurrent = "0.1.0"
	testLatest  = "v0.2.0"
)

func testUpdater() *updater {
	return &updater{
		version:   testCurrent,
		canUpdate: func() bool { return true },
		latest: func() (appUpdateResponse, error) {
			return appUpdateResponse{DownloadURL: "https://example.com/deskconn", LatestVersion: testLatest}, nil
		},
		install:        func(string) error { return nil },
		restart:        func() error { return nil },
		restartTimeout: time.Hour,
	}
}

func requireUpdate(t *testing.T, u *updater, want common.MachineUpdate) {
	t.Helper()
	require.Eventually(t, func() bool {
		update := u.Status().Update
		return update != nil && *update == want
	}, 5*time.Second, time.Millisecond)
}

func TestUpdaterInstallsThenRestarts(t *testing.T) {
	u := testUpdater()
	installing := make(chan struct{})
	installs := make(chan string, 2)
	u.install = func(url string) error {
		installs <- url
		<-installing
		return nil
	}
	restarted := make(chan struct{})
	u.restart = func() error { close(restarted); return nil }

	status, err := u.Start()
	require.NoError(t, err)
	want := common.MachineUpdate{State: common.UpdateInstalling, Version: testLatest}
	require.Equal(t, common.MachineVersion{Version: testCurrent, CanUpdate: true, Update: &want}, status)
	require.Equal(t, "https://example.com/deskconn", <-installs)

	again, err := u.Start()
	require.NoError(t, err)
	require.Equal(t, status, again, "an update under way isn't started again")
	require.Empty(t, installs)

	close(installing)
	<-restarted
	requireUpdate(t, u, common.MachineUpdate{State: common.UpdateRestarting, Version: testLatest})
}

func TestUpdaterFailures(t *testing.T) {
	failed := func(why string) common.MachineUpdate {
		return common.MachineUpdate{State: common.UpdateFailed, Version: testLatest, Error: why}
	}

	u := testUpdater()
	u.install = func(string) error { return errors.New("disk full") }
	u.restart = func() error { t.Error("restarted without the new version"); return nil }
	_, err := u.Start()
	require.NoError(t, err)
	requireUpdate(t, u, failed("disk full"))
	u.install, u.restart = func(string) error { return nil }, func() error { return errors.New("no systemd") }
	_, err = u.Start()
	require.NoError(t, err, "a failed update can be started again")
	requireUpdate(t, u, failed("no systemd"))

	u = testUpdater()
	u.restartTimeout = 0
	_, err = u.Start()
	require.NoError(t, err)
	requireUpdate(t, u, failed("the new version is installed, but the service didn't restart the daemon"))

	u = testUpdater()
	u.latest = func() (appUpdateResponse, error) { return appUpdateResponse{}, errors.New("no network") }
	_, err = u.Start()
	require.EqualError(t, err, "no network")
	require.Nil(t, u.Status().Update)
}

func TestUpdaterNothingToDo(t *testing.T) {
	u := testUpdater()
	u.install = func(string) error { t.Error("installed"); return nil }
	u.latest = func() (appUpdateResponse, error) { return appUpdateResponse{LatestVersion: testCurrent}, nil }
	status, err := u.Start()
	require.NoError(t, err)
	require.Equal(t, common.MachineVersion{Version: testCurrent, CanUpdate: true}, status)

	u.canUpdate = func() bool { return false }
	_, err = u.Start()
	require.ErrorIs(t, err, errCannotUpdate)
}

func TestTestBinaryIsNotTheService(t *testing.T) {
	require.False(t, runsAsInstalledService())
}
