package deskconn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
)

func TestShareMachineIsThisOne(t *testing.T) {
	dir := t.TempDir()
	_, _, err := shareMachine(dir, "")
	require.ErrorContains(t, err, "isn't attached")

	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm": "realm-1", "authid": "machine-1"}`), 0600))
	realm, id, err := shareMachine(dir, "")
	require.NoError(t, err)
	require.Equal(t, []string{"realm-1", "machine-1"}, []string{realm, id})
	require.True(t, ThisMachine(dir, "realm-1"))
	require.False(t, ThisMachine(dir, "realm-2"))
}
