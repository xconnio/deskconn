package userd

import (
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

// ownMachineSession returns a session to this machine's own app layer, as the user signed in
// on it, if realm is this machine's own and it's served here (ok).
func (c *ClientSessions) ownMachineSession(realm, cfgDirectory string) (session *xconn.Session, ok bool,
	err error) {
	c.Lock()
	open := c.openOwn
	c.Unlock()
	if open == nil || !deskconn.ThisMachine(cfgDirectory, realm) {
		return nil, false, nil
	}
	// The user signed in here, as the machine knows them through the cloud: their sessions,
	// and their access, are the same either way.
	authID, _, err := common.ReadCredentials(cfgDirectory)
	if err != nil {
		return nil, true, err
	}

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
