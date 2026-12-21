package common_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
)

// TestSitesMayOnlyCallTheirProcedures: the files site's key reaches files, and not a shell, the
// shell site's a shell, and not files, the review site's only what its editor needs of files, and
// none the machine's settings or its shares. A site this version doesn't know reaches nothing.
func TestSitesMayOnlyCallTheirProcedures(t *testing.T) {
	files := []string{
		common.ProcedureFileBrowse, common.ProcedureFileWriteStream, common.ProcedureFileCat,
		common.ProcedureCapabilitiesList,
	}
	shell := []string{common.ProcedureShellStream, common.ProcedureTerminalStream}
	neither := []string{
		"com.deskconn.admin.capabilities.set", "com.deskconn.admin.share.add", common.ProcedureShareOpen,
		common.ProcedureGitLog, common.ProcedurePortForwardStream, common.ProcedureAgentForwardStream,
		"com.deskconn.filex",
	}
	check := func(role string, allowed bool, procedures []string) {
		for _, procedure := range procedures {
			require.Equal(t, allowed, common.SiteMayCall(role, procedure), "%s: %s", role, procedure)
		}
	}
	check(common.RoleFiles, true, append(files, common.ProcedureKeyExchange))
	check(common.RoleFiles, false, append(shell, neither...))
	check(common.RoleShell, true, append(shell, common.ProcedureKeyExchange))
	check(common.RoleShell, false, append(files, neither...))
	check(common.RoleReview, true, []string{
		common.ProcedureKeyExchange, common.ProcedurePing, common.ProcedureFileBrowse, common.ProcedureFileCat,
		common.ProcedureFileEdit, common.ProcedureFileInitStream, common.ProcedureFileWriteStream,
		common.ProcedureGitStatus, common.ProcedureGitOriginal,
	})
	check(common.RoleReview, false, append(append(shell, neither...),
		common.ProcedureFileDelete, common.ProcedureFileRename, common.ProcedureFileCopy,
		common.ProcedureFileSearch, common.ProcedureFileReadStream, common.ProcedureCapabilitiesList))
	check("user:later", false, append(append(files, shell...), common.ProcedureKeyExchange))

	require.True(t, common.IsSiteRole("user:later"))
	for _, role := range []string{common.RoleOwner, common.RoleAdmin, common.RoleMember, common.RoleShareGuest} {
		require.False(t, common.IsSiteRole(role), role)
	}
}
