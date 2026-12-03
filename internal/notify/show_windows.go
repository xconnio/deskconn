package notify

import "context"

// show shows a toast, as Deskconn.
func show(ctx context.Context, title, body string) error {
	return showWithBeeep(ctx, toastText(title), toastText(body))
}
