package common

import (
	"slices"
	"strings"
)

// RoleFiles is the caller role of the files site's key (files.deskconn.com): a key of its own
// that the cloud router lets into its account's machines with this role, so it can only work
// with files there, never a shell, the machine's settings or its users.
const RoleFiles = "user:files"

// ProcedureFilePrefix is the file procedures' and file streams' prefix.
const ProcedureFilePrefix = "com.deskconn.file."

// FilesMayCall reports whether a RoleFiles caller may call procedure.
func FilesMayCall(procedure string) bool {
	if strings.HasPrefix(procedure, ProcedureFilePrefix) {
		return true
	}
	return slices.Contains(FilesProcedures(), procedure)
}

// FilesProcedures are the procedures FilesMayCall allows by name, beside ProcedureFilePrefix:
// setting up encryption, the places the Files app shows, and git and media lookups for its views.
func FilesProcedures() []string {
	return []string{
		ProcedureKeyExchange,
		ProcedurePing,
		ProcedureCapabilitiesList,
		ProcedureGitStatus,
		ProcedureGitOriginal,
		"com.deskconn.media.index.query",
	}
}
