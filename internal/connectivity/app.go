// Package connectivity connects local applications to Rust-backed XConn sessions.
package connectivity

import (
	"context"
	"fmt"

	"github.com/xconnio/deskconn/internal/common"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/messages"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

// App describes procedures served by local application sessions.
type App struct {
	Session         *api.Session
	NewSession      func(authID, authRole string) (*api.Session, error)
	Procedures      []string
	Prefixes        []string
	DatagramChannel func(string, *api.WebRTCDataChannel)
	// Access, if set, follows revocations of users' access (see CloudConfig.TopicAccessRevokedFormat).
	Access *Access
	// ShareGuests, if set, lets share downloaders connect directly (shareguest.go).
	ShareGuests ShareGuests
}

type appAuthorizer struct{}

func (appAuthorizer) Authorize(session api.BaseSession, message messages.Message) (bool, error) {
	// A share's downloader opens shares, and nothing else, whatever the Hub lets through: it may
	// be a former member, let back in only for that.
	if session.AuthRole() == common.RoleShareGuest {
		call, ok := message.(*messages.Call)
		return ok && call.Procedure() == common.ProcedureShareOpen, nil
	}
	// A site's key does what its site is for, and nothing else, whatever the Hub lets through.
	if common.IsSiteRole(session.AuthRole()) {
		call, ok := message.(*messages.Call)
		return ok && common.SiteMayCall(session.AuthRole(), call.Procedure()), nil
	}
	switch message.Type() {
	case messages.MessageTypeCall, messages.MessageTypeRegister, messages.MessageTypeSubscribe:
		return true, nil
	default:
		return false, nil
	}
}

// StartAppLayer creates the local yamux boundary used by DeskConn applications.
func StartAppLayer(realm, socketPath string) (*api.Router, *api.Listener, *api.Session, error) {
	router, err := api.NewRouter(nil)
	if err != nil {
		return nil, nil, nil, err
	}
	if err = router.AddRealm(realm, &api.RealmConfig{
		AutoDiscloseCaller: true, Meta: true, Authorizer: appAuthorizer{},
	}); err != nil {
		router.Close()
		return nil, nil, nil, err
	}
	listener, err := listenAppLayer(router, socketPath)
	if err != nil {
		router.Close()
		return nil, nil, nil, err
	}
	session, err := api.ConnectInMemory(router, realm)
	if err != nil {
		_ = listener.Close()
		router.Close()
		return nil, nil, nil, err
	}
	return router, listener, session, nil
}

func NewBridge(ctx context.Context, remote *api.Session, app *App) (*api.Bridge, error) {
	if remote == nil || app == nil || app.Session == nil {
		return nil, fmt.Errorf("remote and application sessions are required")
	}
	config := api.BridgeConfig{Target: app.Session}
	for _, procedure := range app.Procedures {
		config.Routes = append(
			config.Routes,
			api.BridgeRoute{Procedure: procedure, Options: api.Options{"invoke": "last"}},
		)
	}
	for _, prefix := range app.Prefixes {
		config.Routes = append(
			config.Routes,
			api.BridgeRoute{Procedure: prefix, Options: api.Options{"match": protocol.MatchPrefix, "invoke": "last"}},
		)
	}
	if app.NewSession != nil {
		config.NewSession = func(_ context.Context, caller api.CallerIdentity) (*api.Session, error) {
			// A caller whose access was revoked gets no session: what it still sends over a
			// connection it opened before, such as through the Hub, goes nowhere. Except as a
			// share's downloader: a former member a share was sent to logs in as that, and the
			// share service decides each download.
			if caller.AuthRole != common.RoleShareGuest && !app.Access.Allowed(caller.AuthID) {
				return nil, fmt.Errorf("access of %s to this machine was revoked", caller.AuthID)
			}
			return app.NewSession(caller.AuthID, caller.AuthRole)
		}
	}
	return remote.Bridge(ctx, config)
}

// Datagram channels are a product capability distinct from reliable RPC streams.
// Reject unhandled or old preclassified channels rather than retaining a relay.
func configureDatagrams(provider *api.WebRTCProvider, app *App) {
	provider.OnDataChannel(func(connectionID string, channel *api.WebRTCDataChannel, first []byte) {
		if first != nil || app.DatagramChannel == nil {
			_ = channel.Close()
			return
		}
		app.DatagramChannel(connectionID, channel)
	})
}
