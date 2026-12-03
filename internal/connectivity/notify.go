package connectivity

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/xconnio/deskconn/internal/notify"
	api "github.com/xconnio/xconn/bindings/go"
)

// What registering fails with on a Hub that doesn't allow it: routers differ in which they use.
const (
	errNotAuthorized       = "wamp.error.not_authorized"
	errAuthorizationFailed = "wamp.error.authorization_failed"
)

// registerNotify registers procedure on cloud, for the account service, callerRole, to show its
// users' notifications on this machine with onNotify. A Hub that doesn't allow it yet only leaves
// the machine without notifications; any other failure, such as the router still holding the
// last session's registration, fails the cycle so that the next one registers it again.
func registerNotify(ctx context.Context, cloud *api.Session, procedure, callerRole string,
	onNotify func(context.Context, notify.Notification) error) (unregister func(), err error) {
	registration := cloud.Register(procedure, notify.Handler(callerRole, onNotify)).ExecuteContext(ctx)
	if registration.Err != nil {
		var wampErr *api.Error
		if errors.As(registration.Err, &wampErr) &&
			(wampErr.URI == errNotAuthorized || wampErr.URI == errAuthorizationFailed) {
			log.Printf("receive notifications: %v", registration.Err)
			return func() {}, nil
		}
		return nil, fmt.Errorf("register %s: %w", procedure, registration.Err)
	}
	return func() { _ = registration.Unregister() }, nil
}
