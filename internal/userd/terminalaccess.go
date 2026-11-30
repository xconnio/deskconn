package userd

import (
	"context"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
)

// terminalRevokeTimeout bounds ending the sessions of users whose access was revoked.
const terminalRevokeTimeout = time.Minute

// terminalAccess is who may use persistent terminals: an identity whose access to the machine
// was revoked is refused, and its sessions, attached or detached, are ended.
type terminalAccess struct {
	// mu is held for reading while a request is served, up to its attachment, and for writing
	// while revoked users' sessions are ended: a request that passed the check before a
	// revocation is done before they're looked for, and one after it fails the check.
	mu      sync.RWMutex
	allowed func(identity string) bool // nil until access is followed: everyone
}

// begin checks identity may make a request, which release ends.
func (a *terminalAccess) begin(identity string) (release func(), allowed bool) {
	a.mu.RLock()
	release = sync.OnceFunc(a.mu.RUnlock)
	if a.allowed != nil && !a.allowed(identity) {
		release()
		return func() {}, false
	}
	return release, true
}

// FollowAccess has persistent terminals follow access, the record of users whose access to
// this machine was revoked: their requests are refused and their sessions ended, those of a
// revocation made while the daemon was down too.
func (d *Deskconn) FollowAccess(access *connectivity.Access) {
	access.OnChange(func(listed func(identity string) bool) {
		d.endRevokedTerminals(func(identity string) bool {
			if !access.Allowed(identity) {
				return true
			}
			if listed == nil || listed(identity) {
				return false
			}
			// Not on the cloud's complete list of who has access: revoked while the machine
			// wasn't told.
			if err := access.Revoke(identity); err != nil {
				log.Warnf("terminal: recording revoked access of %s: %v", identity, err)
			}
			return true
		})
	})
	d.followTerminalAccess(access.Allowed)
}

// followTerminalAccess has terminals refuse identities allowed doesn't, and end their sessions
// now and whenever endRevokedTerminals is called.
func (d *Deskconn) followTerminalAccess(allowed func(identity string) bool) {
	d.terminalAccess.mu.Lock()
	d.terminalAccess.allowed = allowed
	d.terminalAccess.mu.Unlock()
	common.SafeGo(func() {
		d.endRevokedTerminals(func(identity string) bool { return !allowed(identity) })
	})
}

// standaloneUserRemoved ends the persistent terminal sessions of username, a standalone user
// just removed.
func (d *Deskconn) standaloneUserRemoved(username string) {
	d.endRevokedTerminals(func(identity string) bool { return identity == username })
}

// endRevokedTerminals ends the persistent terminal sessions of every identity revoked reports.
func (d *Deskconn) endRevokedTerminals(revoked func(identity string) bool) {
	d.terminalAccess.mu.Lock()
	defer d.terminalAccess.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), terminalRevokeTimeout)
	defer cancel()
	prefix := d.terminalOwner("")
	ended := d.terminals.TerminateOwners(ctx, func(owner string) bool {
		identity, ours := strings.CutPrefix(owner, prefix)
		return ours && revoked(identity)
	})
	if ended > 0 {
		log.Printf("terminal: ended %d session(s) of users whose access was revoked", ended)
	}
}
