package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
)

// updateRestartTimeout is how long the service has to restart the daemon after an update. It's
// past the 90 seconds systemd gives a service to stop.
const updateRestartTimeout = 2 * time.Minute

var errCannotUpdate = errors.New("this machine's daemon doesn't run as the service deskconn's installer " +
	"sets up, so it can't update itself: update it there")

// updater is desk self update for the running daemon to do itself (see userd.Updater). The new
// binary replaces the installed one under the running daemon, which then has its service restart
// it: nothing has to outlive the daemon for the update to finish.
type updater struct {
	version string
	// The update's steps, for tests to replace.
	canUpdate func() bool
	latest    func() (appUpdateResponse, error)
	install   func(downloadURL string) error
	restart   func() error
	// restartTimeout is updateRestartTimeout.
	restartTimeout time.Duration

	mu     sync.Mutex
	update *common.MachineUpdate
}

func newUpdater() *updater {
	return &updater{
		version:   version,
		canUpdate: runsAsInstalledService,
		latest:    latestAppUpdate,
		install: func(downloadURL string) error {
			if err := downloadAndInstallUpdate(downloadURL); err != nil {
				return err
			}
			if homeDir, err := os.UserHomeDir(); err == nil {
				migrateServiceDefinition(homeDir)
			}
			return nil
		},
		restart:        restartUserdFromWithin,
		restartTimeout: updateRestartTimeout,
	}
}

func (u *updater) Status() common.MachineVersion {
	status := common.MachineVersion{Version: u.version, CanUpdate: u.canUpdate()}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.update != nil {
		update := *u.update
		status.Update = &update
	}
	return status
}

func (u *updater) Latest() (string, error) {
	latest, err := u.latest()
	return latest.LatestVersion, err
}

func (u *updater) Start() (common.MachineVersion, error) {
	if !u.canUpdate() {
		return common.MachineVersion{}, errCannotUpdate
	}
	u.mu.Lock()
	if u.update != nil && u.update.State != common.UpdateFailed {
		u.mu.Unlock()
		return u.Status(), nil
	}
	u.update = &common.MachineUpdate{State: common.UpdateInstalling}
	u.mu.Unlock()

	latest, err := u.latest()
	if err != nil {
		u.set(nil)
		return common.MachineVersion{}, err
	}
	if latest.DownloadURL == "" {
		u.set(nil)
		return u.Status(), nil
	}
	u.set(&common.MachineUpdate{State: common.UpdateInstalling, Version: latest.LatestVersion})
	common.SafeGo(func() { u.run(latest) })
	return u.Status(), nil
}

// run installs latest and has the daemon restarted, which ends it here unless that fails.
func (u *updater) run(latest appUpdateResponse) {
	fail := func(err error) {
		log.Errorf("update to %s: %v", latest.LatestVersion, err)
		u.set(&common.MachineUpdate{State: common.UpdateFailed, Version: latest.LatestVersion, Error: err.Error()})
	}
	if err := u.install(latest.DownloadURL); err != nil {
		fail(err)
		return
	}
	u.set(&common.MachineUpdate{State: common.UpdateRestarting, Version: latest.LatestVersion})
	log.Infof("installed %s, restarting", latest.LatestVersion)
	if err := u.restart(); err != nil {
		fail(err)
		return
	}
	time.Sleep(u.restartTimeout)
	fail(errors.New("the new version is installed, but the service didn't restart the daemon"))
}

func (u *updater) set(update *common.MachineUpdate) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.update = update
}

// runsAsInstalledService reports whether this process is the deskconn service, running the
// binary an update replaces: restarting the service then runs the new version.
func runsAsInstalledService() bool {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, execDir := installDirs(homeDir)
	if !isExecutable(filepath.Join(execDir, binaryName)) {
		return false
	}
	switch runtime.GOOS {
	case goosWindows:
		return false
	case goosDarwin:
		return launchdAgentLoaded()
	default:
		output, err := exec.Command("systemctl", "--user", "show", serviceName, // nolint: gosec
			"--property=MainPID", "--value").Output()
		return err == nil && strings.TrimSpace(string(output)) == strconv.Itoa(os.Getpid())
	}
}

// isExecutable reports whether path is this process's executable.
func isExecutable(path string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return self == path
}
