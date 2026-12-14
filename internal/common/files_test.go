package common_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
)

// TestFilesMayOnlyCallFileProcedures: the files site's key reaches files, and not a shell, the
// machine's settings or its shares.
func TestFilesMayOnlyCallFileProcedures(t *testing.T) {
	for _, procedure := range []string{
		common.ProcedureFileBrowse, common.ProcedureFileWriteStream, common.ProcedureFileCat,
		common.ProcedureKeyExchange, common.ProcedureCapabilitiesList,
	} {
		require.True(t, common.FilesMayCall(procedure), procedure)
	}
	for _, procedure := range []string{
		"com.deskconn.shell.stream", "com.deskconn.terminal.stream", "com.deskconn.admin.capabilities.set",
		"com.deskconn.admin.share.add", common.ProcedureShareOpen, common.ProcedureGitLog, "com.deskconn.filex",
	} {
		require.False(t, common.FilesMayCall(procedure), procedure)
	}
}
