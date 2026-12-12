package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/userd"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/protocol"
	"github.com/xconnio/xconn/bindings/go/serializers"
)

// connectAs is a session on router's realm as authID with authRole, as xconn gives a caller.
func connectAs(t *testing.T, router *xconn.Router, realm, authID, authRole string) *xconn.Session {
	t.Helper()
	base, err := xconn.ConnectInMemoryBase(router, realm, authID, authRole, &serializers.MsgPackSerializer{}, 16)
	require.NoError(t, err)
	session, err := xconn.NewSession(base, base.Serializer())
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Leave() })
	return session
}

// standaloneUsersMachine serves userd's standalone users API, with alice an admin of the
// config and bob a member, and returns a session to it as authID with authRole.
func standaloneUsersMachine(t *testing.T) (*userd.StandaloneUsers, func(authID, authRole string) *xconn.Session) {
	t.Helper()
	users, err := userd.OpenStandaloneUsers(filepath.Join(t.TempDir(), "users.db"), []userd.StandaloneUser{
		{Username: alice, Password: testPassword, Role: common.RoleAdmin},
		{Username: bob, AuthorizedKeys: []string{testKeyA}},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = users.Close() })
	router, err := xconnd.NewDeviceRouter(common.StandaloneRealm)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	local, err := xconn.ConnectInMemory(router, common.StandaloneRealm)
	require.NoError(t, err)
	d := userd.NewDeskconn(false, t.TempDir())
	d.ServeStandaloneUsers(users)
	require.NoError(t, d.Register(local))
	return users, func(authID, authRole string) *xconn.Session {
		return connectAs(t, router, common.StandaloneRealm, authID, authRole)
	}
}

func TestStandaloneMachineUsers(t *testing.T) {
	users, connect := standaloneUsersMachine(t)
	ctx := context.Background()
	asked := 0
	admin := &standaloneMachineUsers{session: connect(alice, common.RoleAdmin), machine: testLab,
		readPassword: func(string) (string, error) { asked++; return "pw", nil }}

	header, rows, err := admin.list(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"USERNAME", "ROLE", "LOGS IN WITH", "FROM"}, header)
	require.Equal(t, [][]string{
		{alice, common.RoleAdmin, "a password", "startup"},
		{bob, common.RoleMember, "a key", "startup"},
	}, rows)

	require.NoError(t, admin.add(ctx, userAddRequest{who: carol, keys: []string{testKeyB}}))
	require.Zero(t, asked, "a key: no password asked for")
	require.NoError(t, admin.add(ctx, userAddRequest{who: dave}))
	require.Equal(t, 1, asked, "no key: a password typed in")
	_, rows, err = admin.list(ctx)
	require.NoError(t, err)
	require.Contains(t, rows, []string{carol, common.RoleMember, "a key", "added"})
	require.Contains(t, rows, []string{dave, common.RoleMember, "a password", "added"})

	require.NoError(t, admin.remove(ctx, carol))
	list, err := users.List()
	require.NoError(t, err)
	require.Len(t, list, 3)

	require.ErrorContains(t, admin.add(ctx, userAddRequest{who: eve, keys: []string{"nothex"}}), "isn't a public key")
	noTerminal := &standaloneMachineUsers{session: admin.session, machine: testLab,
		readPassword: func(string) (string, error) { return "", errNoPasswordTerminal }}
	require.EqualError(t, noTerminal.add(ctx, userAddRequest{who: eve}),
		"no terminal to type eve's password in: give --public-key, or run this in a terminal")
	require.ErrorContains(t, admin.add(ctx, userAddRequest{who: dave, keys: []string{testKeyB}}), "already")

	// The managed machines' flags are refused.
	var usage *usageError
	require.ErrorAs(t, admin.add(ctx, userAddRequest{who: eve, role: common.RoleAdmin}), &usage)
	require.ErrorContains(t, admin.setRole(ctx, bob, common.RoleAdmin), "is for managed machines")

	member := &standaloneMachineUsers{session: connect(bob, common.RoleMember), machine: testLab}
	_, _, err = member.list(ctx)
	require.EqualError(t, err, "only lab's admins may manage its users")
}

// fakeAccountService serves the router's access and invitation procedures for one machine, as
// their responses look.
type fakeAccountService struct {
	mu          sync.Mutex
	accesses    []map[string]any
	invitations []map[string]any
	calls       map[string][]any
}

const (
	testDesktopID = "6f7d1a3c-0b8e-4a55-9d6e-2b1c0a9f8e71"
	ownerEmail    = "owner@example.com"
	aliceEmail    = "alice@example.com"
	bobEmail      = "bob@example.com"
	carolEmail    = "carol@example.com"
	dave          = "dave"
	fieldName     = "name"
	laptopName    = "laptop"
	eve           = "eve"
	fieldRole     = "role"
	fieldEmail    = "email"
	fieldResource = "resource_id"
	// inviteExpiry is when the invitation to bob expires, in Unix milliseconds.
	inviteExpiry = int64(1796860800000)
)

func startFakeAccountService(t *testing.T) (*fakeAccountService, *xconn.Session) {
	t.Helper()
	const realm = "cloud"
	router, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	require.NoError(t, router.AddRealm(realm, &xconn.RealmConfig{AutoDiscloseCaller: true, Roles: []xconn.RealmRole{
		{Name: accessRoleOwner, Permissions: []xconn.Permission{
			{URI: "io.xconn.iam.", MatchPolicy: protocol.MatchPrefix, AllowCall: true}}},
	}}))
	backend, err := xconn.ConnectInMemory(router, realm)
	require.NoError(t, err)

	service := &fakeAccountService{
		accesses: []map[string]any{
			{fieldResource: testDesktopID, fieldRole: accessRoleOwner, fieldEmail: ownerEmail, fieldName: "Owner"},
			{fieldResource: testDesktopID, fieldRole: common.RoleMember, fieldEmail: aliceEmail, fieldName: "Alice"},
		},
		invitations: []map[string]any{
			{"id": "invite-bob", fieldResource: testDesktopID, fieldRole: common.RoleAdmin,
				"expires_at": inviteExpiry, fieldEmail: bobEmail},
			{"id": "invite-other", fieldResource: "another-machine", fieldRole: common.RoleMember,
				fieldEmail: carolEmail},
		},
		calls: map[string][]any{},
	}
	handle := func(procedure string, result func() []any) {
		require.NoError(t, backend.Register(procedure, func(_ context.Context, inv *xconn.Invocation) *xconn.Result {
			service.mu.Lock()
			defer service.mu.Unlock()
			if len(inv.Kwargs()) > 0 {
				return xconn.NewResultError("wamp.error.invalid_arguments", "expected 0 keyword arguments")
			}
			service.calls[procedure] = inv.Args()
			return xconn.NewResult(result()...)
		}).Send().Err)
	}
	handle(procedureAccessList, func() []any { return []any{toAny(service.accesses)} })
	handle(procedureInviteSent, func() []any { return []any{toAny(service.invitations)} })
	for _, procedure := range []string{procedureInviteCreate, procedureInviteCancel,
		procedureAccessRevoke, procedureAccessSet} {
		handle(procedure, func() []any { return nil })
	}
	handle(procedureInviteReceived, func() []any {
		return []any{[]any{map[string]any{"id": "0a1b2c3d-1111", fieldRole: common.RoleMember,
			"resource_name": laptopName, "inviter_email": ownerEmail}}}
	})
	return service, connectAs(t, router, realm, ownerEmail, accessRoleOwner)
}

func toAny(items []map[string]any) []any {
	result := make([]any, len(items))
	for i, item := range items {
		result[i] = item
	}
	return result
}

func (service *fakeAccountService) called(procedure string) []any {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.calls[procedure]
}

func TestManagedMachineUsers(t *testing.T) {
	service, session := startFakeAccountService(t)
	ctx := context.Background()
	users := &managedMachineUsers{session: session, machine: common.Machine{ID: testDesktopID, Name: laptopName}}

	header, rows, err := users.list(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"EMAIL", "NAME", "ROLE", "STATUS"}, header)
	require.Len(t, rows, 3, "the accesses, and the invitations to this machine")
	require.Equal(t, []string{ownerEmail, "Owner", "owner", ""}, rows[0])
	require.Equal(t, bobEmail, rows[2][0])
	require.Equal(t, "invited, until "+formatTime(inviteExpiry), rows[2][3])

	require.NoError(t, users.add(ctx, userAddRequest{who: carolEmail}))
	require.Equal(t, []any{testDesktopID, carolEmail, common.RoleMember},
		service.called(procedureInviteCreate), "a member by default")
	require.NoError(t, users.add(ctx, userAddRequest{who: "dave@example.com", role: common.RoleAdmin}))
	require.Equal(t, common.RoleAdmin, service.called(procedureInviteCreate)[2])

	require.NoError(t, users.remove(ctx, "ALICE@example.com"))
	require.Equal(t, []any{testDesktopID, aliceEmail}, service.called(procedureAccessRevoke))
	require.NoError(t, users.remove(ctx, bobEmail))
	require.Equal(t, []any{"invite-bob"}, service.called(procedureInviteCancel),
		"a pending invitation is cancelled")
	require.ErrorContains(t, users.remove(ctx, ownerEmail), "owns laptop")
	require.ErrorContains(t, users.remove(ctx, "nobody@example.com"), "has no access to laptop")

	require.NoError(t, users.setRole(ctx, aliceEmail, common.RoleAdmin))
	require.Equal(t, []any{testDesktopID, aliceEmail, common.RoleAdmin}, service.called(procedureAccessSet))
	require.ErrorContains(t, users.setRole(ctx, bobEmail, common.RoleMember), "hasn't accepted their invitation yet")
	require.ErrorContains(t, users.setRole(ctx, ownerEmail, common.RoleMember), "owner's role doesn't change")

	// The standalone machines' flags are refused.
	var usage *usageError
	err = users.add(ctx, userAddRequest{who: aliceEmail, keys: []string{testKeyA}})
	require.ErrorAs(t, err, &usage)
	require.Contains(t, err.Error(), "managed machines' users sign in with their DeskConn account")
	require.ErrorAs(t, users.add(ctx, userAddRequest{who: aliceEmail, askPassword: true}), &usage)
	require.ErrorContains(t, users.add(ctx, userAddRequest{who: "alice"}), "added by the email")

	invitations, err := receivedInvitations(ctx, session)
	require.NoError(t, err)
	require.Len(t, invitations, 1)
	require.Equal(t, laptopName, invitations[0].ResourceName)
	require.Equal(t, ownerEmail, invitations[0].InviterEmail, "who sent it")
}

func TestFindInvitation(t *testing.T) {
	invitations := []receivedInvitation{{ID: "0a1b-1111"}, {ID: "0a1b-2222"}, {ID: "ffff-3333"}}
	found, err := findInvitation(invitations, "ffff")
	require.NoError(t, err)
	require.Equal(t, "ffff-3333", found.ID)
	found, err = findInvitation(invitations, "0a1b-2222")
	require.NoError(t, err)
	require.Equal(t, "0a1b-2222", found.ID)
	_, err = findInvitation(invitations, "0a1b")
	require.ErrorContains(t, err, "start of 2 invitations' IDs")
	_, err = findInvitation(invitations, "9")
	require.ErrorContains(t, err, "no pending invitation 9")
}

func TestPendingInvitationsText(t *testing.T) {
	require.Empty(t, pendingInvitationsText(0))
	require.Equal(t, "1 pending invitation: desk machine invitation list", pendingInvitationsText(1))
	require.Equal(t, "3 pending invitations: desk machine invitation list", pendingInvitationsText(3))
}

func TestDecodeArgs(t *testing.T) {
	var items []map[string]string
	require.NoError(t, decodeArgs([]any{map[string]any{"a": "1"}, map[string]any{"a": "2"}}, &items))
	require.Len(t, items, 2, "the items as the arguments")
	require.NoError(t, decodeArgs([]any{[]any{map[string]any{"a": "1"}}}, &items))
	require.Len(t, items, 1, "the items as one list")
	require.NoError(t, decodeArgs([]any{map[string]any{"a": "1"}}, &items))
	require.Len(t, items, 1, "one item")
	require.NoError(t, decodeArgs(nil, &items))
	require.Empty(t, items)
}
