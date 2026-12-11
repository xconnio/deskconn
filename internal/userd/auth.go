package userd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

// errLoginCanceled is what a login given up before it was approved fails with.
var errLoginCanceled = errors.New("login canceled")

// Auth signs this machine's user in and out of the account, for the CLI and the desktop app
// alike (see common.ProcedureLogin): the daemon keeps the login's key, so it runs the login.
type Auth struct {
	clients      *ClientSessions
	cfgDirectory string

	mu sync.Mutex
	// cancel gives up the login under way; nil when there's none. There's one at a time.
	cancel context.CancelFunc
}

func NewAuth(clients *ClientSessions, cfgDirectory string) *Auth {
	return &Auth{clients: clients, cfgDirectory: cfgDirectory}
}

// Handlers are Auth's procedures, by URI.
func (a *Auth) Handlers() map[string]xconn.InvocationHandler {
	return map[string]xconn.InvocationHandler{
		common.ProcedureLogin:       a.login,
		common.ProcedureLoginCancel: a.loginCancel,
		common.ProcedureLoginStatus: a.status,
		common.ProcedureLogout:      a.logout,
	}
}

// login signs in, unless someone is signed in with a key that hasn't expired: it sends the
// URL and code to approve the login at as progress, then waits for the approval.
func (a *Auth) login(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := a.startLogin(cancel); err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	defer a.endLogin()

	var promptErr error
	account, err := deskconn.Login(ctx, func(url, userCode string) {
		// A caller that can't be told where to approve the login can't approve it.
		if promptErr = inv.SendProgress([]any{map[string]any{"url": url, "code": userCode}}, nil); promptErr != nil {
			cancel()
		}
	})
	switch {
	case promptErr != nil:
		return xconn.NewResultError(common.ErrOperationFailed, promptErr.Error())
	case err != nil && ctx.Err() != nil:
		return xconn.NewResultError(common.ErrOperationFailed, errLoginCanceled.Error())
	case err != nil:
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	a.clients.Login()

	if account.Machines == nil {
		account.Machines = []common.Machine{}
	}
	result, err := toDict(account)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return xconn.NewResult(result)
}

// startLogin makes cancel the login under way's, failing if there's one already or someone
// is signed in. An expired login is removed, to sign in again.
func (a *Auth) startLogin(cancel context.CancelFunc) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		return errors.New("a login is already under way")
	}
	if _, err := os.Stat(filepath.Join(a.cfgDirectory, "id_ed25519")); err == nil {
		_, _, credErr := common.ReadCredentials(a.cfgDirectory)
		if !errors.Is(credErr, common.ErrKeyExpired) {
			return errors.New("you are already logged in, please logout first")
		}
		if err := deskconn.RemoveCredentialsFiles(a.cfgDirectory); err != nil {
			return err
		}
	}
	a.cancel = cancel
	return nil
}

func (a *Auth) endLogin() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel = nil
}

// loginCancel gives up the login under way, returning whether there was one.
func (a *Auth) loginCancel(context.Context, *xconn.Invocation) *xconn.Result {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel == nil {
		return xconn.NewResult(false)
	}
	a.cancel()
	return xconn.NewResult(true)
}

// logout revokes the login's key on the cloud and removes it, and closes the connections
// made with it.
func (a *Auth) logout(ctx context.Context, _ *xconn.Invocation) *xconn.Result {
	if err := deskconn.Logout(ctx, a.cfgDirectory); err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	a.clients.Logout()
	return xconn.NewResult()
}

// status says whether someone is signed in, and as whom, or else whether their key expired.
func (a *Auth) status(context.Context, *xconn.Invocation) *xconn.Result {
	account, err := deskconn.SignedIn(a.cfgDirectory)
	if err != nil {
		return xconn.NewResult(map[string]any{"signed_in": false, "expired": errors.Is(err, common.ErrKeyExpired)})
	}
	return xconn.NewResult(map[string]any{"signed_in": true, "authid": account.AuthID, "name": account.Name})
}

// toDict is value as the dict its JSON encodes, for any serializer to send.
func toDict(value any) (map[string]any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var dict map[string]any
	return dict, json.Unmarshal(data, &dict)
}
