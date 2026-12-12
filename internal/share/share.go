// Package share is sharing through share.deskconn.com: a share's link and keys, making one from
// the CLI, and a machine's store and serving of what it shares (see deskconn-services' docs/shares.md).
// What client, machine and share site exchange is in common/share.go.
package share

import "time"

const (
	// DefaultTTL is how long a share lasts when not told: the share service's default too.
	DefaultTTL = 7 * 24 * time.Hour
	// MaxTTL is the latest a share may end, from now: the share service refuses later ones.
	MaxTTL = 365 * 24 * time.Hour
	// URL is share.deskconn.com's address, for when the share service doesn't say its own.
	URL = "https://share.deskconn.com"
	// MaxSecret bounds a secret share's secret, in bytes.
	MaxSecret = 64 * 1024
	// ErrNotFound is the share service's error for a share that doesn't exist or isn't served here.
	ErrNotFound = "io.xconn.error.share_not_found"

	// downloadLimit bounds one download: one downloader's WAMP session.
	downloadLimit = 4 * time.Hour
)
