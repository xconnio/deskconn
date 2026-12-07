package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigrateServiceDefinition(t *testing.T) {
	unit := "[Service]\nExecStart=/home/me/.local/lib/exec/deskconn serve --mode user\nRestart=always\n"
	require.Equal(t, "[Service]\nExecStart=/home/me/.local/lib/exec/deskconn serve managed\nRestart=always\n",
		string(legacyUnitServe.ReplaceAll([]byte(unit), []byte("$1 managed"))))

	plist := "        <string>serve</string>\n        <string>--mode</string>\n        <string>user</string>\n"
	require.Equal(t, "        <string>serve</string>\n        <string>managed</string>\n",
		string(legacyPlistServe.ReplaceAll([]byte(plist), []byte("$1\n        <string>managed</string>"))))

	if runtime.GOOS != "linux" {
		return
	}
	home := t.TempDir()
	path := filepath.Join(home, ".config", "systemd", "user", serviceName+".service")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(unit), 0o644))
	migrateServiceDefinition(home)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "deskconn serve managed\n")

	migrateServiceDefinition(home)
	again, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, data, again, "an up-to-date unit stays as it is")
}
