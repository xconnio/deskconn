// Package notify shows the notifications a machine's users send it (desk notify), on its
// desktop: sent to the machine itself, or by the account service, which calls its Handler.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/xconnio/xconn/bindings/go"
)

// ErrNoDisplay is what showing a notification fails with on a machine with no desktop to show
// it on, such as a headless server.
var ErrNoDisplay = errors.New("no display to show notifications on")

// Error URIs a notification sent to this machine fails with.
const (
	errNotificationInvalid = "com.deskconn.error.notification.invalid"
	errNoDisplay           = "com.deskconn.error.notification.no_display"
	errNotificationFailed  = "com.deskconn.error.notification.failed"
	errNotAuthorized       = "wamp.error.not_authorized"
)

// showTimeout bounds showing a notification. It allows for beeep's slower paths, such as
// PowerShell starting on Windows, so a notification that's shown isn't reported as failed.
const showTimeout = 15 * time.Second

// Notification is one sent to this machine by one of its users.
type Notification struct {
	Title string
	Body  string
	// Sender is who sent it, as the account service says.
	Sender string
}

// Handler shows the notifications callerRole, the account service, sends with onNotify.
func Handler(callerRole string, onNotify func(context.Context, Notification) error) xconn.InvocationHandler {
	return func(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
		if inv.CallerAuthRole() != callerRole {
			return xconn.NewResultError(errNotAuthorized, "only the account service sends notifications")
		}
		notification, err := parse(inv)
		if err != nil {
			return xconn.NewResultError(errNotificationInvalid, err.Error())
		}
		if errResult := ErrorResult(onNotify(ctx, notification), notification.Sender); errResult != nil {
			return errResult
		}
		return xconn.NewResult()
	}
}

// ErrorResult is the error a call that failed to show sender's notification with err returns,
// or nil if err is.
func ErrorResult(err error, sender string) *xconn.Result {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNoDisplay) {
		return xconn.NewResultError(errNoDisplay, err.Error())
	}
	log.Printf("show a notification from %s: %v", sender, err)
	return xconn.NewResultError(errNotificationFailed)
}

// parse reads a notification the account service sent: the title and body, and who sent it in
// the data kwarg.
func parse(inv *xconn.Invocation) (Notification, error) {
	title, err := inv.ArgString(0)
	if err != nil {
		return Notification{}, fmt.Errorf("title: %w", err)
	}
	body, err := inv.ArgString(1)
	if err != nil {
		return Notification{}, fmt.Errorf("body: %w", err)
	}
	notification := Notification{Title: title, Body: body}
	if data, ok := inv.Kwargs()["data"].(map[string]any); ok {
		notification.Sender, _ = data["sender"].(string)
	}
	if notification.Sender == "" {
		return Notification{}, errors.New("data names no sender")
	}
	return notification, nil
}

// Show shows n on this machine's desktop. Who sent it is always shown: the sender chooses the
// title and body, not that.
func Show(ctx context.Context, n Notification) error {
	ctx, cancel := context.WithTimeout(ctx, showTimeout)
	defer cancel()
	title, body := text(n)
	return show(ctx, title, body)
}

// text is what n shows: its title, and its body after who sent it, first, so that no body can
// push that out of view or imitate it.
func text(n Notification) (title, body string) {
	title = strings.TrimSpace(n.Title)
	if title == "" {
		title = "Deskconn"
	}
	from := "From " + n.Sender
	if body = strings.TrimSpace(n.Body); body == "" {
		return title, from
	}
	return title, from + "\n\n" + body
}
