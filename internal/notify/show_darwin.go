package notify

import "context"

// show shows a desktop notification with the notification center, which shows text as written.
func show(ctx context.Context, title, body string) error {
	return showWithBeeep(ctx, title, body)
}
