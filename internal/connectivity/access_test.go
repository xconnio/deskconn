package connectivity_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	app "github.com/xconnio/deskconn/internal/connectivity"
	api "github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	"github.com/xconnio/xconn/bindings/go/messages"
)

const (
	userAnn = "ann"
	userBen = "ben"
	userCat = "cat"
	userDan = "dan"

	annMachine = "ann-machine"
)

// changes collects what an Access's OnChange is called with.
func changes(access *app.Access) chan func(string) bool {
	called := make(chan func(string) bool, 8)
	access.OnChange(func(listed func(string) bool) { called <- listed })
	return called
}

func nextChange(t *testing.T, called chan func(string) bool) func(string) bool {
	t.Helper()
	select {
	case listed := <-called:
		return listed
	case <-time.After(5 * time.Second):
		t.Fatal("no change reported")
		return nil
	}
}

func TestAccessRevocationIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked-access.json")
	access, err := app.OpenAccess(path)
	require.NoError(t, err)
	called := changes(access)
	require.True(t, access.Allowed(userAnn))

	require.NoError(t, access.Revoke(userAnn))
	require.Nil(t, nextChange(t, called), "a revocation isn't a list")
	require.False(t, access.Allowed(userAnn))
	require.True(t, access.Allowed(userBen))

	reopened, err := app.OpenAccess(path)
	require.NoError(t, err)
	require.False(t, reopened.Allowed(userAnn), "a restarted daemon still knows")

	// A key of theirs added again: they have access again.
	require.NoError(t, reopened.Granted(userAnn))
	require.True(t, reopened.Allowed(userAnn))
	again, err := app.OpenAccess(path)
	require.NoError(t, err)
	require.True(t, again.Allowed(userAnn))
}

func TestAccessFollowsTheCompleteList(t *testing.T) {
	access, err := app.OpenAccess(filepath.Join(t.TempDir(), "revoked-access.json"))
	require.NoError(t, err)
	require.NoError(t, access.Revoke(userCat))
	called := changes(access)

	// Ann, known before, isn't listed: she lost access while the machine wasn't told.
	// Cat, revoked before, is listed again.
	require.NoError(t, access.Listed(map[string]bool{userBen: true, userCat: true}, []string{userAnn, userBen}))
	listed := nextChange(t, called)
	require.NotNil(t, listed)
	require.True(t, listed(userBen))
	require.False(t, listed(userDan))
	require.False(t, access.Allowed(userAnn))
	require.True(t, access.Allowed(userBen))
	require.True(t, access.Allowed(userCat))
	require.True(t, access.Allowed(userDan), "someone never known isn't taken for revoked")
}

func TestRevokedUsersKeysNoLongerLetThemIn(t *testing.T) {
	dir := t.TempDir()
	policy := app.NewAuthenticator([]*app.CryptosignPrincipal{
		{AuthID: userAnn, AuthRole: roleMember, AuthorizedKeys: []string{"ann-key"}},
		{AuthID: userBen, AuthRole: roleMember, AuthorizedKeys: []string{"ben-key"}},
		{AuthID: annMachine, AuthRole: roleMember, AuthorizedKeys: []string{"ann-machine-key"}},
	}, filepath.Join(dir, "principals.json"))
	access, err := app.OpenAccess(filepath.Join(dir, "revoked-access.json"))
	require.NoError(t, err)

	// Ann, and her own machine, which this one trusted for as long as she had access.
	revoked, err := app.RevokeAccess(policy, access, api.NewEvent([]any{userAnn, annMachine}, nil, nil))
	require.NoError(t, err)
	require.Equal(t, []string{userAnn, annMachine}, revoked)
	require.False(t, access.Allowed(userAnn))
	require.False(t, access.Allowed(annMachine))
	login := func(id, key string) error {
		hello := messages.NewHello(deviceRealm, id, nil, nil, []string{"cryptosign"})
		_, err := policy.Authenticate(auth.NewCryptoSignRequest(hello, key))
		return err
	}
	require.Error(t, login(userAnn, "ann-key"))
	require.Error(t, login(annMachine, "ann-machine-key"))
	require.NoError(t, login(userBen, "ben-key"))
	principals, err := app.ReadPrincipalsFromFile(filepath.Join(dir, "principals.json"))
	require.NoError(t, err)
	require.Len(t, principals, 1, "kept so")
	_, err = app.RevokeAccess(policy, access, api.NewEvent(nil, nil, nil))
	require.Error(t, err, "an event without a user")
}
