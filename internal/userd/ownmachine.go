package userd

import (
	"context"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

// ownMachineRole is the role of an own-machine session: the caller is this machine's own user,
// not one of its managers, as nothing the proxy reaches needs one.
const ownMachineRole = "local"

// ServeOwnMachine has streams to this machine itself served in this process, by sessions
// open opens to its app layer as authID, rather than over a connection out to the cloud and
// back: they then work without the internet, as a shell typed here would.
func (c *ClientSessions) ServeOwnMachine(open func(authID, authRole string) (*xconn.Session, error)) {
	c.Lock()
	defer c.Unlock()
	c.openOwn = open
}

// ownMachineSession returns a session to this machine's own app layer, as its own user (see
// ownUser), if realm is this machine's own and it's served here (ok). It needs neither the
// account nor this machine attached to it.
func (c *ClientSessions) ownMachineSession(realm, cfgDirectory string) (session *xconn.Session, ok bool,
	err error) {
	c.Lock()
	open := c.openOwn
	c.Unlock()
	if open == nil || !deskconn.ThisMachine(cfgDirectory, realm) {
		return nil, false, nil
	}
	authID := ownUser(cfgDirectory)

	c.Lock()
	defer c.Unlock()
	if session := c.own[authID]; session != nil && session.Connected() {
		return session, true, nil
	}
	session, err = open(authID, ownMachineRole)
	if err != nil {
		return nil, true, err
	}
	// Kept for the user's later streams: a stream lasts as long as the session it came on.
	c.own[authID] = session
	return session, true, nil
}

// machineSession returns the session to call realm's machine on: the connection to it (see
// EnsureMachineSession) or, if realm is this machine and there's none to make (signed out, or
// not attached), its own, served here (see ownMachineSession). Signed in, calls to this
// machine attached still go through the cloud, as its user's role there: owners and admins
// may call what an own session may not.
func (c *ClientSessions) machineSession(ctx context.Context, realm, cfgDirectory string) (*xconn.Session, error) {
	if realm == common.ThisMachineRealm || !c.LoggedIn() {
		own, isOwn, err := c.ownMachineSession(realm, cfgDirectory)
		if isOwn || err != nil {
			return own, err
		}
	}
	return c.EnsureMachineSession(ctx, realm, cfgDirectory)
}

// ownUser is who this machine's own user is to it: the user signed in here, as the machine
// knows them through the cloud, so their sessions and access are the same either way; or,
// signed out, common.LocalUserAuthID.
func ownUser(cfgDirectory string) string {
	if authID, _, err := common.ReadCredentials(cfgDirectory); err == nil {
		return authID
	}
	return common.LocalUserAuthID
}
