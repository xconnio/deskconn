package deskconn

import (
	"context"

	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go"
)

// MachineSession is a session to call realm's machine on: a routed connection of its own, or,
// Proxied, the local daemon's session, whose proxy procedures call the machine on its persistent
// connection.
type MachineSession struct {
	*xconn.Session
	Proxied bool
	close   func()
}

// Close ends the session: a routed connection is closed, the daemon's session left.
func (s *MachineSession) Close() { s.close() }

// ConnectMachineSession connects to realm's machine for mode, as DefaultMode resolved it:
// routed on a connection of its own, otherwise through the local daemon.
func ConnectMachineSession(ctx context.Context, cfgDirectory, realm, mode string) (*MachineSession, error) {
	if mode == ModeRouted {
		quicSess, err := connectivity.ConnectMachineRealmQUIC(ctx, realm, cfgDirectory)
		if err != nil {
			return nil, err
		}
		return &MachineSession{Session: quicSess.Session, close: func() { _ = quicSess.Connection().Close() }}, nil
	}
	localSession, err := connectivity.ConnectDaemon(ctx, cfgDirectory)
	if err != nil {
		return nil, err
	}
	return &MachineSession{Session: localSession, Proxied: true, close: func() { _ = localSession.Leave() }}, nil
}
