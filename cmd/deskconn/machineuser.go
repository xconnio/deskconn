package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/olekukonko/tablewriter"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

// The account service's procedures for who may reach a managed machine, and its invitations.
const (
	procedureAccessUserList   = "com.deskconn.desktop.access.user.list"
	procedureAccessUserUpdate = "com.deskconn.desktop.access.user.update"
	procedureAccessUserRevoke = "com.deskconn.desktop.access.user.revoke"

	procedureInvitationCreate  = "com.deskconn.desktop.invitation.user.create"
	procedureInvitationCancel  = "com.deskconn.desktop.invitation.user.cancel"
	procedureInvitationOutbox  = "com.deskconn.desktop.invitation.outbox.list"
	procedureInvitationInbox   = "com.deskconn.desktop.invitation.inbox.list"
	procedureInvitationRespond = "com.deskconn.desktop.invitation.respond"

	headerRole = "ROLE"

	invitationAccepted = "accepted"
	invitationRejected = "rejected"
	accessRoleOwner    = "owner"
)

// machineUserTimeout bounds each desk machine user and invitation command's calls.
const machineUserTimeout = 30 * time.Second

type machineUserCommands struct {
	list, add, remove, role *kingpin.CmdClause

	listMachine *string

	addMachine     *string
	addWho         *string
	addKeys        *[]string
	addAskPassword *bool
	addRole        *string

	removeMachine *string
	removeWho     *string

	roleMachine *string
	roleWho     *string
	roleRole    *string
}

type machineInvitationCommands struct {
	list, accept, decline *kingpin.CmdClause

	acceptID  *string
	declineID *string
}

func registerMachineUserCommands(machineCmd *kingpin.CmdClause, cfgDirectory string) *machineUserCommands {
	cmds := &machineUserCommands{}
	userCmd := machineCmd.Command("user", "Manage who can reach a machine, as its admin")
	const machineHelp = "ID, name or alias of machine"

	cmds.list = userCmd.Command("list", "List a machine's users (and, managed, its pending invitations)")
	cmds.listMachine = machineArg(cmds.list, machineHelp, cfgDirectory)

	cmds.add = userCmd.Command("add", "Add a user: to a standalone machine by username, with --public-key "+
		"or a password typed in; to a managed machine by email, as an invitation")
	cmds.addMachine = machineArg(cmds.add, machineHelp, cfgDirectory)
	cmds.addWho = cmds.add.Arg("who", "Username (standalone) or email of a DeskConn account (managed)").
		Required().String()
	cmds.addKeys = cmds.add.Flag("public-key", "Standalone: a public key the user logs in with, the hex "+
		"key desk keygen prints; repeat for more. Without one, a password is typed in").Strings()
	cmds.addAskPassword = cmds.add.Flag("ask-password", "Standalone: also ask for a password, when "+
		"--public-key is given").Bool()
	cmds.addRole = cmds.add.Flag("role", "Managed: the role to invite them as (default: member)").
		Enum(common.RoleAdmin, common.RoleMember)

	cmds.remove = userCmd.Command("remove", "Remove a user's access, or cancel their pending invitation")
	cmds.removeMachine = machineArg(cmds.remove, machineHelp, cfgDirectory)
	cmds.removeWho = cmds.remove.Arg("who", "Username (standalone) or email (managed)").Required().String()

	cmds.role = userCmd.Command("role", "Change a managed machine's user's role")
	cmds.roleMachine = machineArg(cmds.role, machineHelp, cfgDirectory)
	cmds.roleWho = cmds.role.Arg("who", "Email of the user").Required().String()
	cmds.roleRole = cmds.role.Arg("role", "admin or member").Required().Enum(common.RoleAdmin, common.RoleMember)
	return cmds
}

func registerMachineInvitationCommands(machineCmd *kingpin.CmdClause) *machineInvitationCommands {
	cmds := &machineInvitationCommands{}
	invitationCmd := machineCmd.Command("invitation", "See and answer invitations to managed machines")
	cmds.list = invitationCmd.Command("list", "List the invitations you've received")
	cmds.accept = invitationCmd.Command("accept", "Accept an invitation: the machine then shows in desk ls")
	cmds.acceptID = cmds.accept.Arg("id", "The invitation's ID, or the start of it").Required().String()
	cmds.decline = invitationCmd.Command("decline", "Decline an invitation")
	cmds.declineID = cmds.decline.Arg("id", "The invitation's ID, or the start of it").Required().String()
	return cmds
}

func dispatchMachineUserCommand(parsedCmd string, cmds *machineUserCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.list.FullCommand():
		exitOnErr(withMachineUsers(cfgDirectory, *cmds.listMachine, func(ctx context.Context, users machineUsers) error {
			return printMachineUsers(ctx, users)
		}))
	case cmds.add.FullCommand():
		request := userAddRequest{who: *cmds.addWho, keys: *cmds.addKeys, askPassword: *cmds.addAskPassword,
			role: *cmds.addRole}
		exitOnErr(withMachineUsers(cfgDirectory, *cmds.addMachine, func(ctx context.Context, users machineUsers) error {
			return users.add(ctx, request)
		}))
	case cmds.remove.FullCommand():
		exitOnErr(withMachineUsers(cfgDirectory, *cmds.removeMachine, func(ctx context.Context, users machineUsers) error {
			return users.remove(ctx, *cmds.removeWho)
		}))
	case cmds.role.FullCommand():
		exitOnErr(withMachineUsers(cfgDirectory, *cmds.roleMachine, func(ctx context.Context, users machineUsers) error {
			return users.setRole(ctx, *cmds.roleWho, *cmds.roleRole)
		}))
	default:
		return false
	}
	return true
}

func dispatchMachineInvitationCommand(parsedCmd string, cmds *machineInvitationCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.list.FullCommand():
		exitOnErr(listInvitations(cfgDirectory))
	case cmds.accept.FullCommand():
		exitOnErr(respondInvitation(cfgDirectory, *cmds.acceptID, true))
	case cmds.decline.FullCommand():
		exitOnErr(respondInvitation(cfgDirectory, *cmds.declineID, false))
	default:
		return false
	}
	return true
}

// userAddRequest is what desk machine user add was asked: who, and for a standalone machine
// the keys and whether to ask for a password, or for a managed one the role.
type userAddRequest struct {
	who         string
	keys        []string
	askPassword bool
	role        string
}

// machineUsers manage who may reach one machine: a standalone machine's users, on the
// machine, or a managed machine's, in the cloud.
type machineUsers interface {
	// list returns the users as a table: its header and rows.
	list(ctx context.Context) ([]string, [][]string, error)
	add(ctx context.Context, request userAddRequest) error
	remove(ctx context.Context, who string) error
	setRole(ctx context.Context, who, role string) error
}

// withMachineUsers runs do with the users of machine, connected to it if it's standalone or
// to the cloud if it's managed.
func withMachineUsers(cfgDirectory, machine string, do func(ctx context.Context, users machineUsers) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), machineUserTimeout)
	defer cancel()

	realm, err := deskconn.MachineRealm(machine, cfgDirectory)
	if err != nil {
		return err
	}
	if common.IsStandaloneMachineRealm(realm) {
		// A connection of its own, as the user saved for it: the users API is for its admins,
		// whoever the daemon's connection is.
		session, err := deskconn.ConnectMachineSession(ctx, cfgDirectory, realm, deskconn.ModeRouted)
		if err != nil {
			return err
		}
		defer session.Close()
		return do(ctx, &standaloneMachineUsers{session: session.Session, machine: machine,
			readPassword: readNewPassword})
	}

	managed, err := deskconn.ManagedMachine(machine, cfgDirectory)
	if err != nil {
		return err
	}
	cloud, err := deskconn.ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = cloud.Leave() }()
	return do(ctx, &managedMachineUsers{session: cloud, machine: managed})
}

// printMachineUsers prints users as a table.
func printMachineUsers(ctx context.Context, users machineUsers) error {
	header, rows, err := users.list(ctx)
	if err != nil {
		return err
	}
	table := tablewriter.NewWriter(os.Stdout)
	table.Header(header)
	for _, row := range rows {
		cells := make([]any, len(row))
		for i, cell := range row {
			cells[i] = cell
		}
		_ = table.Append(cells)
	}
	return table.Render()
}

// standaloneMachineUsers are a standalone machine's users, managed through its users API
// (common.ProcedureStandaloneUsersList and the others).
type standaloneMachineUsers struct {
	session      *xconn.Session
	machine      string
	readPassword func(username string) (string, error)
}

// standaloneOnlyMembers is why a standalone machine's users get no role here.
const standaloneOnlyMembers = "a standalone machine's added users are members: admins are made in its config " +
	"file (role: admin)"

func (users *standaloneMachineUsers) list(ctx context.Context) ([]string, [][]string, error) {
	result := users.session.Call(common.ProcedureStandaloneUsersList).SendContext(ctx)
	if result.Err != nil {
		return nil, nil, users.callError(result.Err)
	}
	var list []struct {
		Username       string   `json:"username"`
		AuthorizedKeys []string `json:"authorized_keys"`
		Password       bool     `json:"password"`
		Role           string   `json:"role"`
		Config         bool     `json:"config"`
	}
	if err := decodeArgs(result.Args, &list); err != nil {
		return nil, nil, err
	}
	rows := make([][]string, 0, len(list))
	for _, user := range list {
		// Fixed when the machine started serving, by its config file or the quick start.
		source := "added"
		if user.Config {
			source = "startup"
		}
		rows = append(rows, []string{user.Username, user.Role,
			loginMethods(user.Password, len(user.AuthorizedKeys)), source})
	}
	return []string{"USERNAME", headerRole, "LOGS IN WITH", "FROM"}, rows, nil
}

func (users *standaloneMachineUsers) add(ctx context.Context, request userAddRequest) error {
	if request.role != "" {
		return &usageError{msg: "--role is for managed machines: " + standaloneOnlyMembers}
	}
	for _, key := range request.keys {
		if !common.IsPublicKey(key) {
			return &usageError{msg: fmt.Sprintf("%q isn't a public key: give the hex key desk keygen prints", key)}
		}
	}
	kwargs := map[string]any{"username": request.who}
	if len(request.keys) > 0 {
		kwargs["authorized_keys"] = request.keys
	}
	if len(request.keys) == 0 || request.askPassword {
		password, err := users.readPassword(request.who)
		if errors.Is(err, errNoPasswordTerminal) {
			return &usageError{msg: fmt.Sprintf("no terminal to type %s's password in: give --public-key, "+
				"or run this in a terminal", request.who)}
		}
		if err != nil {
			return err
		}
		kwargs["password"] = password
	}
	result := users.session.Call(common.ProcedureStandaloneUsersAdd).Kwargs(kwargs).SendContext(ctx)
	if result.Err != nil {
		return users.callError(result.Err)
	}
	_, password := kwargs["password"]
	fmt.Printf("Added %s to %s as a member; they log in with %s.\n", request.who, users.machine,
		loginMethods(password, len(request.keys)))
	return nil
}

func (users *standaloneMachineUsers) remove(ctx context.Context, who string) error {
	if result := users.session.Call(common.ProcedureStandaloneUsersRemove).Args(who).SendContext(ctx); result.Err != nil {
		return users.callError(result.Err)
	}
	fmt.Printf("Removed %s from %s.\n", who, users.machine)
	return nil
}

func (*standaloneMachineUsers) setRole(context.Context, string, string) error {
	return &usageError{msg: "desk machine user role is for managed machines: " + standaloneOnlyMembers}
}

// callError is err, a failed call to the machine, as the user should read it.
func (users *standaloneMachineUsers) callError(err error) error {
	var wampErr *xconn.Error
	if errors.As(err, &wampErr) {
		switch wampErr.URI {
		case common.ErrNotAuthorized:
			return fmt.Errorf("only %s's admins may manage its users", users.machine)
		case common.ErrNoSuchProcedure:
			return fmt.Errorf("%s doesn't let its users be managed: update desk on it", users.machine)
		}
	}
	return wampError(err)
}

// managedMachineUsers are a managed machine's users, kept in the cloud per DeskConn account,
// and the invitations sent to its pending ones.
type managedMachineUsers struct {
	session *xconn.Session
	machine common.Machine
}

// managedAccess is one account's access to a machine, as the account service lists it.
type managedAccess struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	User struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"user"`
}

// managedInvitation is an invitation to a machine, as the account service lists those sent.
type managedInvitation struct {
	ID        string `json:"id"`
	DesktopID string `json:"desktop_id"`
	Role      string `json:"role"`
	ExpiresAt string `json:"expires_at"`
	Invitee   struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"invitee_user"`
}

// managedSignIn is why a managed machine's users take no keys or password here.
const managedSignIn = "managed machines' users sign in with their DeskConn account: add them by its email"

func (users *managedMachineUsers) accesses(ctx context.Context) ([]managedAccess, error) {
	var accesses []managedAccess
	err := users.call(ctx, procedureAccessUserList, []any{users.machine.ID}, &accesses)
	return accesses, err
}

// invitations are the pending invitations to the machine, of those the caller sent.
func (users *managedMachineUsers) invitations(ctx context.Context) ([]managedInvitation, error) {
	var sent []managedInvitation
	if err := users.call(ctx, procedureInvitationOutbox, nil, &sent); err != nil {
		return nil, err
	}
	var invitations []managedInvitation
	for _, invitation := range sent {
		if invitation.DesktopID == users.machine.ID {
			invitations = append(invitations, invitation)
		}
	}
	return invitations, nil
}

func (users *managedMachineUsers) list(ctx context.Context) ([]string, [][]string, error) {
	accesses, err := users.accesses(ctx)
	if err != nil {
		return nil, nil, err
	}
	invitations, err := users.invitations(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows := make([][]string, 0, len(accesses)+len(invitations))
	for _, access := range accesses {
		rows = append(rows, []string{access.User.Email, access.User.Name, access.Role, ""})
	}
	for _, invitation := range invitations {
		rows = append(rows, []string{invitation.Invitee.Email, invitation.Invitee.Name, invitation.Role,
			"invited, until " + formatTime(invitation.ExpiresAt)})
	}
	return []string{"EMAIL", "NAME", headerRole, "STATUS"}, rows, nil
}

func (users *managedMachineUsers) add(ctx context.Context, request userAddRequest) error {
	if len(request.keys) > 0 || request.askPassword {
		return &usageError{msg: managedSignIn}
	}
	if !strings.Contains(request.who, "@") {
		return &usageError{msg: fmt.Sprintf("%s is a managed machine, whose users are added by the email of "+
			"their DeskConn account, not a username", users.machine.Name)}
	}
	role := request.role
	if role == "" {
		role = common.RoleMember
	}
	if err := users.call(ctx, procedureInvitationCreate, []any{users.machine.ID, request.who, role}, nil); err != nil {
		return err
	}
	fmt.Printf("Invited %s to %s as %s. They get access once they accept.\n", request.who, users.machine.Name,
		withArticle(role))
	return nil
}

func (users *managedMachineUsers) remove(ctx context.Context, who string) error {
	access, invitation, err := users.find(ctx, who)
	if err != nil {
		return err
	}
	if access != nil {
		if access.Role == accessRoleOwner {
			return fmt.Errorf("%s owns %s, so can't be removed from it", who, users.machine.Name)
		}
		if err := users.call(ctx, procedureAccessUserRevoke, []any{access.ID}, nil); err != nil {
			return err
		}
		fmt.Printf("Removed %s from %s.\n", who, users.machine.Name)
		return nil
	}
	if err := users.call(ctx, procedureInvitationCancel, []any{invitation.ID}, nil); err != nil {
		return err
	}
	fmt.Printf("Cancelled the invitation of %s to %s.\n", who, users.machine.Name)
	return nil
}

func (users *managedMachineUsers) setRole(ctx context.Context, who, role string) error {
	access, _, err := users.find(ctx, who)
	if err != nil {
		return err
	}
	if access == nil {
		return fmt.Errorf("%s hasn't accepted their invitation yet: remove it and invite them again with --role %s",
			who, role)
	}
	if access.Role == accessRoleOwner {
		return fmt.Errorf("%s owns %s: the owner's role doesn't change", who, users.machine.Name)
	}
	if err := users.call(ctx, procedureAccessUserUpdate, []any{access.ID, role}, nil); err != nil {
		return err
	}
	fmt.Printf("%s is now %s of %s.\n", who, withArticle(role), users.machine.Name)
	return nil
}

// find returns who's access to the machine or, failing that, their pending invitation to it.
func (users *managedMachineUsers) find(ctx context.Context, who string) (*managedAccess, *managedInvitation, error) {
	accesses, err := users.accesses(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range accesses {
		if strings.EqualFold(accesses[i].User.Email, who) {
			return &accesses[i], nil, nil
		}
	}
	invitations, err := users.invitations(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range invitations {
		if strings.EqualFold(invitations[i].Invitee.Email, who) {
			return nil, &invitations[i], nil
		}
	}
	return nil, nil, fmt.Errorf("%s has no access to %s and no invitation you sent; see desk machine user list %s",
		who, users.machine.Name, users.machine.Name)
}

func (users *managedMachineUsers) call(ctx context.Context, procedure string, args []any, into any) error {
	return callCloud(ctx, users.session, procedure, args, into)
}

// callCloud calls the account service's procedure with args, decoding what it returns into
// into, if it's not nil. The account service takes a request's required fields as arguments,
// in the order its model has them, and only optional ones as keyword arguments.
func callCloud(ctx context.Context, session *xconn.Session, procedure string, args []any, into any) error {
	result := session.Call(procedure).Args(args...).SendContext(ctx)
	if result.Err != nil {
		return wampError(result.Err)
	}
	if into == nil {
		return nil
	}
	return decodeArgs(result.Args, into)
}

// decodeArgs decodes a call's result into into: a list of what it returned, or the one thing.
func decodeArgs(args []any, into any) error {
	var value any = args
	if len(args) == 1 {
		if _, isList := args[0].([]any); isList {
			value = args[0]
		}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("unexpected response: %w", err)
	}
	return nil
}

// wampError is err, an error a call returned, as its message if it has one.
func wampError(err error) error {
	var wampErr *xconn.Error
	if errors.As(err, &wampErr) && len(wampErr.Args) > 0 {
		if message, ok := wampErr.Args[0].(string); ok && message != "" {
			return errors.New(message)
		}
	}
	return err
}

// withArticle is role with its article: "an admin", "a member".
func withArticle(role string) string {
	if role == common.RoleAdmin {
		return "an " + role
	}
	return "a " + role
}

// formatTime is an RFC 3339 time as a short local time, or as it is if it isn't one.
func formatTime(value string) string {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return t.Local().Format("2006-01-02 15:04")
}

// receivedInvitation is an invitation to a machine, as the account service lists those received.
type receivedInvitation struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	ExpiresAt string `json:"expires_at"`
	Desktop   struct {
		Name string `json:"name"`
	} `json:"desktop"`
	Inviter struct {
		Email string `json:"email"`
	} `json:"inviter"`
}

// receivedInvitations are the signed-in user's pending invitations.
func receivedInvitations(ctx context.Context, session *xconn.Session) ([]receivedInvitation, error) {
	var invitations []receivedInvitation
	err := callCloud(ctx, session, procedureInvitationInbox, nil, &invitations)
	return invitations, err
}

func listInvitations(cfgDirectory string) error {
	ctx, cancel := context.WithTimeout(context.Background(), machineUserTimeout)
	defer cancel()
	session, err := deskconn.ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = session.Leave() }()
	invitations, err := receivedInvitations(ctx, session)
	if err != nil {
		return err
	}
	if len(invitations) == 0 {
		fmt.Println("No pending invitations.")
		return nil
	}
	table := tablewriter.NewWriter(os.Stdout)
	table.Header([]string{"ID", "FROM", "MACHINE", headerRole, "EXPIRES"})
	for _, invitation := range invitations {
		_ = table.Append([]any{deskconn.ShortID(invitation.ID), invitation.Inviter.Email, invitation.Desktop.Name,
			invitation.Role, formatTime(invitation.ExpiresAt)})
	}
	if err := table.Render(); err != nil {
		return err
	}
	fmt.Println("Answer with desk machine invitation accept <id>, or decline <id>.")
	return nil
}

// respondInvitation accepts or declines the invitation id is the ID, or the start of it, of.
func respondInvitation(cfgDirectory, id string, accept bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), machineUserTimeout)
	defer cancel()
	session, err := deskconn.ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = session.Leave() }()
	invitations, err := receivedInvitations(ctx, session)
	if err != nil {
		return err
	}
	invitation, err := findInvitation(invitations, id)
	if err != nil {
		return err
	}

	status := invitationRejected
	if accept {
		status = invitationAccepted
	}
	if err := callCloud(ctx, session, procedureInvitationRespond, []any{invitation.ID, status}, nil); err != nil {
		return err
	}
	if !accept {
		fmt.Printf("Declined the invitation to %s.\n", invitation.Desktop.Name)
		return nil
	}
	cached, _ := common.MachinesFromCfg(cfgDirectory)
	machines, err := deskconn.RefreshMachines(cfgDirectory, cached)
	if err == nil {
		err = deskconn.CacheMachines(cfgDirectory, machines)
	}
	if err != nil {
		fmt.Printf("Accepted: you're %s of %s. desk ls --refresh lists it.\n", withArticle(invitation.Role),
			invitation.Desktop.Name)
		return nil //nolint:nilerr // accepted all the same
	}
	fmt.Printf("Accepted: you're %s of %s, which now shows in desk ls.\n", withArticle(invitation.Role),
		invitation.Desktop.Name)
	return nil
}

// findInvitation returns the invitation of invitations id is the ID, or the start of the ID, of.
func findInvitation(invitations []receivedInvitation, id string) (receivedInvitation, error) {
	var matches []receivedInvitation
	for _, invitation := range invitations {
		if invitation.ID == id {
			return invitation, nil
		}
		if id != "" && strings.HasPrefix(invitation.ID, id) {
			matches = append(matches, invitation)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return receivedInvitation{}, fmt.Errorf("no pending invitation %s; see desk machine invitation list", id)
	}
	return receivedInvitation{}, fmt.Errorf("%s is the start of %d invitations' IDs: give more of it", id, len(matches))
}

// pendingInvitationsLine is what desk ls says, when it fetches the machines, of the signed-in
// user's pending invitations, if any: nothing if signed out, or if they can't be fetched quickly.
func pendingInvitationsLine(cfgDirectory string) string {
	if !deskconn.LoggedIn(cfgDirectory) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	session, err := deskconn.ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return ""
	}
	defer func() { _ = session.Leave() }()
	invitations, err := receivedInvitations(ctx, session)
	if err != nil {
		return ""
	}
	return pendingInvitationsText(len(invitations))
}

// pendingInvitationsText is desk ls's line for count pending invitations.
func pendingInvitationsText(count int) string {
	switch count {
	case 0:
		return ""
	case 1:
		return "1 pending invitation: desk machine invitation list"
	}
	return fmt.Sprintf("%d pending invitations: desk machine invitation list", count)
}
