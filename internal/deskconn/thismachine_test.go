package deskconn_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
)

func TestThisMachine(t *testing.T) {
	dir := t.TempDir()
	require.False(t, deskconn.ThisMachine(dir, "realm-1"), "a machine not attached is no one's")

	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm":"realm-1","authid":"machine-1"}`), 0o600))
	require.True(t, deskconn.ThisMachine(dir, "realm-1"))
	require.False(t, deskconn.ThisMachine(dir, "realm-2"))
	require.False(t, deskconn.ThisMachine(dir, ""))

	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile), []byte(`{`), 0o600))
	require.False(t, deskconn.ThisMachine(dir, "realm-1"), "unreadable credentials")
}

func TestMachineRealmThisMachineSignedOut(t *testing.T) {
	dir := t.TempDir() // neither attached nor signed in, nor any config.yml
	host, err := os.Hostname()
	require.NoError(t, err)
	for _, name := range []string{common.ThisMachineName, host} {
		realm, err := deskconn.MachineRealm(name, dir)
		require.NoError(t, err, name)
		require.Equal(t, common.ThisMachineRealm, realm, name)
		require.True(t, deskconn.ThisMachine(dir, realm), name)
	}

	// Attached, signed out: logout leaves config.yml without machines. This machine is its
	// realm on the account, by local, its hostname or its ID.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yml"), []byte("machines: []\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm":"realm-1","authid":"f80730d4"}`), 0o600))
	for _, name := range []string{common.ThisMachineName, host, "f80730d4", "f807"} {
		realm, err := deskconn.MachineRealm(name, dir)
		require.NoError(t, err, name)
		require.Equal(t, "realm-1", realm, name)
	}
	_, err = deskconn.MachineRealm("fedora", dir)
	require.ErrorContains(t, err, "machine not found: fedora")
}

func TestMachineRealmCachedMachineWins(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	require.NoError(t, err)
	require.NoError(t, deskconn.CacheMachines(dir, []common.Machine{
		{Name: "pc", Alias: host, Authid: "machine-2", Realm: "realm-2"},
	}))

	realm, err := deskconn.MachineRealm(host, dir)
	require.NoError(t, err)
	require.Equal(t, "realm-2", realm, "a cached machine named so is the one meant")
}

func TestAddStandaloneMachineRefusesLocal(t *testing.T) {
	err := deskconn.AddStandaloneMachine(t.TempDir(), common.StandaloneMachine{Name: common.ThisMachineName})
	require.ErrorContains(t, err, "names this machine itself")
}
