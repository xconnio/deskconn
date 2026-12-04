package connectivity

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/messages"
)

type guests struct{ named bool }

func (g guests) TicketValid(shareID, ticket string) bool {
	return shareID == "share-1" && ticket == "ticket-1"
}
func (g guests) ServesNamed() bool { return g.named }

// Direct logins: the machine's users keep their roles; a share's downloaders get the share guest
// role, which may only call share.open.
func TestDirectLoginsLetShareDownloadersIn(t *testing.T) {
	policy := NewAuthenticator([]*CryptosignPrincipal{
		{AuthID: "alice", AuthorizedKeys: []string{"alice-key"}, AuthRole: "owner"},
	}, "")
	login := func(a auth.ServerAuthenticator, request func(*messages.Hello) auth.Request, authid string) (string, error) {
		response, err := a.Authenticate(request(messages.NewHello("realm-1", authid, nil, nil, nil)))
		if err != nil {
			return "", err
		}
		return response.AuthRole(), nil
	}
	key := func(key string) func(*messages.Hello) auth.Request {
		return func(hello *messages.Hello) auth.Request { return auth.NewCryptoSignRequest(hello, key) }
	}
	ticket := func(ticket string) func(*messages.Hello) auth.Request {
		return func(hello *messages.Hello) auth.Request { return auth.NewTicketRequest(hello, ticket) }
	}

	require.Equal(t, policy, newDirectAuthenticator(policy, nil), "without shares, only the machine's users")

	direct := newDirectAuthenticator(policy, guests{})
	require.ElementsMatch(t, []auth.Method{auth.MethodCryptoSign, auth.MethodTicket}, direct.Methods())
	role, err := login(direct, key("alice-key"), "alice")
	require.NoError(t, err)
	require.Equal(t, "owner", role)

	role, err = login(direct, ticket("ticket-1"), "share-1")
	require.NoError(t, err)
	require.Equal(t, common.RoleShareGuest, role)
	_, err = login(direct, ticket("wrong"), "share-1")
	require.Error(t, err)
	_, err = login(direct, ticket("ticket-1"), "share-2")
	require.Error(t, err)

	// A key the machine doesn't know: only while a named share is served, and only as a guest.
	_, err = login(direct, key("bob-key"), "bob@example.com")
	require.Error(t, err)
	role, err = login(newDirectAuthenticator(policy, guests{named: true}), key("bob-key"), "bob@example.com")
	require.NoError(t, err)
	require.Equal(t, common.RoleShareGuest, role)
	role, err = login(newDirectAuthenticator(policy, guests{named: true}), key("other-key"), "alice")
	require.NoError(t, err)
	require.Equal(t, common.RoleShareGuest, role, "alice's name with another key isn't alice")
}
