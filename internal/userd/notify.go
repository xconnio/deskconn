package userd

import (
	"context"

	"github.com/xconnio/deskconn/internal/notify"
)

// ShowNotification shows n, sent by one of the machine's users, on its desktop.
func (d *Deskconn) ShowNotification(ctx context.Context, n notify.Notification) error {
	if !d.desktop {
		return notify.ErrNoDisplay
	}
	return notify.Show(ctx, n)
}
