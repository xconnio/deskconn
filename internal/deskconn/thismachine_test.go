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
