// Package notify shows the notifications a machine's users send it (desk notify), on its
// desktop.
package notify

import (
	"context"
	"errors"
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
	errNoDisplay          = "com.deskconn.error.notification.no_display"
	errNotificationFailed = "com.deskconn.error.notification.failed"
)

// showTimeout bounds showing a notification. It allows for beeep's slower paths, such as
// PowerShell starting on Windows, so a notification that's shown isn't reported as failed.
const showTimeout = 15 * time.Second

// Notification is one sent to this machine by one of its users.
type Notification struct {
	Title string
	Body  string
	// Sender is who sent it.
	Sender string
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
