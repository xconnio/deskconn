package connectivity

import (
	"fmt"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go/auth"
)

// ShareGuests lets a share's downloaders connect straight to the machine (WebRTC), so a download
// doesn't go through the cloud router. They log in as common.RoleShareGuest, which may only
// call share.open (appAuthorizer): share.open decides each download, as through the router.
type ShareGuests interface {
	// TicketValid reports whether ticket is the link's ticket of public share shareID.
	TicketValid(shareID, ticket string) bool
	// ServesNamed reports whether a share to named users is served: they log in with their own
	// key, which share.open checks is a recipient's.
	ServesNamed() bool
}

// directAuthenticator logs in direct sessions: the machine's users as the cloud authorized
// them, and with guests, share downloaders.
type directAuthenticator struct {
	*Authenticator
	guests ShareGuests
}

func newDirectAuthenticator(policy *Authenticator, guests ShareGuests) auth.ServerAuthenticator {
	if guests == nil {
		return policy
	}
	return directAuthenticator{Authenticator: policy, guests: guests}
}

func (a directAuthenticator) Methods() []auth.Method {
	return []auth.Method{auth.MethodCryptoSign, auth.MethodTicket}
}

func (a directAuthenticator) Authenticate(request auth.Request) (auth.Response, error) {
	if ticket, ok := request.(*auth.TicketRequest); ok {
		if !a.guests.TicketValid(request.AuthID(), ticket.Ticket()) {
			return nil, fmt.Errorf("no share here for this ticket")
		}
		return auth.NewResponse(request.AuthID(), common.RoleShareGuest, 0)
	}
	response, err := a.Authenticator.Authenticate(request)
	if err == nil {
		return response, nil
	}
	// Anyone else with a key: a named share's recipient, perhaps. The handshake proves they
	// hold the key; share.open checks it is a recipient's.
	if _, ok := request.(*auth.RequestCryptoSign); ok && request.AuthID() != "" && a.guests.ServesNamed() {
		return auth.NewResponse(request.AuthID(), common.RoleShareGuest, 0)
	}
	return nil, err
}
