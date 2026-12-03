package userd

import (
	"context"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/notify"
	"github.com/xconnio/xconn/bindings/go"
)

// ShowNotification shows n, sent by one of the machine's users, on its desktop.
func (d *Deskconn) ShowNotification(ctx context.Context, n notify.Notification) error {
	if !d.desktop {
		return notify.ErrNoDisplay
	}
	return notify.Show(ctx, n)
}

// handleNotify shows the notification the caller, one of the machine's users, sent it.
func (d *Deskconn) handleNotify(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	var args common.NotifyArgs
	if errResult = decryptArgs(enc, inv, &args); errResult != nil {
		return errResult
	}
	sender := inv.CallerAuthID()
	n := notify.Notification{Title: args.Title, Body: args.Body, Sender: sender}
	if errResult = notify.ErrorResult(d.ShowNotification(ctx, n), sender); errResult != nil {
		return errResult
	}
	return encryptResult(enc, true)
}
