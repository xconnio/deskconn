package connectivity_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	app "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/messages"
)

// TestExpiredKeysAreRefused: an expired login key is refused, and keys without an expiry keep
// working.
func TestExpiredKeysAreRefused(t *testing.T) {
	const id, role = "alice", "member"
	past, future := time.Now().Add(-time.Minute).Unix(), time.Now().Add(time.Hour).Unix()
	login := func(policy *app.Authenticator, key string) error {
		hello := messages.NewHello(deviceRealm, id, nil, nil, []string{"cryptosign"})
		_, err := policy.Authenticate(auth.NewCryptoSignRequest(hello, key))
		return err
	}
	policy := app.NewAuthenticator([]*app.CryptosignPrincipal{{
		AuthID: id, AuthorizedKeys: []string{"expired", "valid", "device"}, AuthRole: role,
		KeyExpiresAt: map[string]int64{"expired": past, "valid": future},
	}})
	require.ErrorContains(t, login(policy, "expired"), "expired")
	require.NoError(t, login(policy, "valid"))
	require.NoError(t, login(policy, "device"), "a key without an expiry doesn't expire")

}
