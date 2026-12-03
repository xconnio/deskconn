//go:build linux || darwin || windows

package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/gen2brain/beeep"

	"github.com/xconnio/deskconn/internal/common"
)

func init() { //nolint:gochecknoinits // beeep names the app in each notification from its global
	beeep.AppName = "Deskconn"
}

// showing holds a token while beeep shows a notification. beeep takes no context and can hang
// on a stuck notification server, so one at a time keeps a hang to one goroutine instead of one
// per notification.
var showing = make(chan struct{}, 1) //nolint:gochecknoglobals // shared by all notifications

// errBusy is what showing a notification fails with while the last one is still being shown.
var errBusy = errors.New("the desktop is still showing the last notification")

// showWithBeeep shows a desktop notification with beeep. It takes no context, so ctx only bounds
// the wait for it.
func showWithBeeep(ctx context.Context, title, body string) error {
	select {
	case showing <- struct{}{}:
	default:
		return errBusy
	}
	done := make(chan error, 1)
	common.SafeGo(func() {
		defer func() { <-showing }()
		// "" for no icon: beeep refuses a nil one.
		done <- beeep.Notify(title, body, "")
	})
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("the desktop didn't show the notification in time")
	}
}

// toastText is text for a Windows toast from beeep, which writes it unescaped into the toast's
// XML, inside <![CDATA[...]]>, and that XML into a PowerShell double-quoted here-string when the
// Windows API fails. So the characters that would end the CDATA section ('>'), run code in the
// script ('$', '`') or end its string ('"') are written as XML character references between
// CDATA sections, which the toast shows as themselves. Characters XML can't hold are dropped.
func toastText(text string) string {
	var out strings.Builder
	for _, r := range strings.ToValidUTF8(text, "") {
		switch {
		case r == '>' || r == '$' || r == '`' || r == '"':
			fmt.Fprintf(&out, "]]>&#%d;<![CDATA[", r)
		case unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r':
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}
