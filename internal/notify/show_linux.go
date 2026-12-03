package notify

import (
	"context"
	"strings"
)

// markupEscaper escapes what freedesktop notification servers read as markup in a body.
var markupEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;") //nolint:gochecknoglobals // immutable

// show shows a desktop notification over D-Bus, which GNOME, KDE and every freedesktop
// notification server show. They read the body as markup, so it's escaped to show as written;
// the title is plain text.
func show(ctx context.Context, title, body string) error {
	return showWithBeeep(ctx, title, markupEscaper.Replace(body))
}
