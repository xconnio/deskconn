package common

import (
	"slices"
	"strings"
)

// The caller roles of our sites' keys: keys of their own, that the cloud router lets into their
// account's machines with a role that can only do what the site is for.
const (
	// siteRolePrefix is every such role's: the account's own are RoleOwner, RoleAdmin and RoleMember.
	siteRolePrefix = "user:"
	// RoleFiles is the files site's (files.deskconn.com): files, never a shell, the machine's
	// settings or its users.
	RoleFiles = siteRolePrefix + "files"
	// RoleShell is the shell site's (shell.deskconn.com): shells. They can do what the machine's
	// user can, but the key can't change the machine's settings or who may use it.
	RoleShell = siteRolePrefix + "shell"
	// RoleReview is the review site's (review.deskconn.com): opening and saving files in its editor,
	// and their git changes. Not deleting, moving or searching files, as the files site may.
	RoleReview = siteRolePrefix + "review"
)

// ProcedureFilePrefix is the file procedures' and file streams' prefix.
const ProcedureFilePrefix = "com.deskconn.file."

// SiteRoles are the sites' roles this machine serves.
func SiteRoles() []string { return []string{RoleFiles, RoleShell, RoleReview} }

// IsSiteRole reports whether role is a site's key's, not an account's: one this version doesn't
// know too, which may call nothing.
func IsSiteRole(role string) bool { return strings.HasPrefix(role, siteRolePrefix) }

// SiteMayCall reports whether a site's key with role may call procedure.
func SiteMayCall(role, procedure string) bool {
	if role == RoleFiles && strings.HasPrefix(procedure, ProcedureFilePrefix) {
		return true
	}
	return slices.Contains(SiteProcedures(role), procedure)
}

// SiteProcedures are the procedures SiteMayCall allows role by name; RoleFiles also has those
// under ProcedureFilePrefix.
func SiteProcedures(role string) []string {
	switch role {
	case RoleFiles:
		// Setting up encryption, the places the Files app shows, and git and media lookups for
		// its views.
		return []string{
			ProcedureKeyExchange,
			ProcedurePing,
			ProcedureCapabilitiesList,
			ProcedureGitStatus,
			ProcedureGitOriginal,
			"com.deskconn.media.index.query",
		}
	case RoleShell:
		return []string{ProcedureKeyExchange, ProcedurePing, ProcedureShellStream, ProcedureTerminalStream}
	case RoleReview:
		// Init and write save a new file, edit an existing one.
		return []string{
			ProcedureKeyExchange,
			ProcedurePing,
			ProcedureFileBrowse,
			ProcedureFileCat,
			ProcedureFileEdit,
			ProcedureFileInitStream,
			ProcedureFileWriteStream,
			ProcedureGitStatus,
			ProcedureGitOriginal,
		}
	default:
		return nil
	}
}
