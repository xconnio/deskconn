package share

import (
	"errors"
	"strings"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// Options are a share's rules. Without Recipients the share is public: anyone with its link.
type Options struct {
	Recipients   []string
	MaxDownloads int
	NotBefore    time.Time
	NotAfter     time.Time
	// Visible are the keys of a secret's KEY=value lines shown at once, not hidden until asked.
	Visible []string
}

// Shared is a share just made, and the link to pass on. Size is -1 for a folder too big to add up.
type Shared struct {
	ID          string
	ContentType string
	Name        string
	Size        int64
	Link        string
}

// Item is a share as the share service lists it.
type Item struct {
	ID           string     `json:"id"`
	ContentType  string     `json:"content_type"`
	Name         string     `json:"name"`
	Size         *int64     `json:"size"`
	DesktopName  string     `json:"desktop_name"`
	Recipients   []string   `json:"recipients"`
	Link         *string    `json:"link"`
	NotBefore    *time.Time `json:"not_before"`
	NotAfter     time.Time  `json:"not_after"`
	MaxDownloads *int       `json:"max_downloads"`
	Downloads    int        `json:"downloads"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Request is a share being made: Add for the machine to serve, then share.create's arguments for
// the share service, and the link.
type Request struct {
	Add        common.ShareAdd
	options    Options
	rawID      []byte
	linkSecret []byte // a public share's; nil for one to named users
}

// NewRequest is a request to share path, or secret when path is "", with options. Without an
// end, a share lasts DefaultTTL from its start (now, for a start already past), at most MaxTTL
// from now, as the share service would cut its own default.
func NewRequest(path, secret string, options Options, now time.Time) (*Request, error) {
	if options.NotAfter.IsZero() {
		start := options.NotBefore
		if start.Before(now) {
			start = now
		}
		options.NotAfter = start.Add(DefaultTTL)
		if latest := now.Add(MaxTTL); options.NotAfter.After(latest) {
			options.NotAfter = latest
		}
	}
	rawID, err := NewID()
	if err != nil {
		return nil, err
	}
	r := &Request{options: options, rawID: rawID,
		Add: common.ShareAdd{ID: ID(rawID), Path: path, Secret: secret, NotAfter: options.NotAfter}}
	if secret != "" {
		r.Add.ContentType, r.Add.Visible = common.ShareContentTypeSecret, options.Visible
	}
	if len(options.Recipients) == 0 {
		if r.linkSecret, err = NewSecret(); err != nil {
			return nil, err
		}
		keys, err := DeriveKeys(r.linkSecret)
		if err != nil {
			return nil, err
		}
		r.Add.AuthTokenHash, r.Add.ContentKey = keys.AuthTokenHash, keys.ContentKey
	}
	return r, nil
}

// CreateArgs are share.create's arguments, once machineID's machine answered added.
func (r *Request) CreateArgs(machineID string, added common.ShareAdded) []any {
	return []any{r.Add.ID, machineID, added.ContentType, added.Name}
}

// CreateKwargs are share.create's keyword arguments: the share's rules, and who may open it.
func (r *Request) CreateKwargs(added common.ShareAdded) map[string]any {
	kwargs := map[string]any{}
	if added.Size >= 0 {
		kwargs["size"] = added.Size
	}
	if len(r.options.Recipients) > 0 {
		kwargs["recipients"] = r.options.Recipients
	} else {
		kwargs["auth_token_hash"] = r.Add.AuthTokenHash
	}
	if r.options.MaxDownloads > 0 {
		kwargs["max_downloads"] = r.options.MaxDownloads
	}
	if !r.options.NotBefore.IsZero() {
		kwargs["not_before"] = r.options.NotBefore.Format(time.RFC3339)
	}
	if !r.options.NotAfter.IsZero() {
		kwargs["not_after"] = r.options.NotAfter.Format(time.RFC3339)
	}
	return kwargs
}

// Shared is the share made, from what the machine answered and share.create's answer: its link
// goes to the share site that answer names, whichever deployment this is.
func (r *Request) Shared(added common.ShareAdded, created []any) *Shared {
	shared := &Shared{ID: r.Add.ID, ContentType: added.ContentType, Name: added.Name, Size: added.Size}
	siteURL := siteURL(created)
	if r.linkSecret != nil {
		shared.Link = PublicLink(siteURL, r.rawID, r.linkSecret)
	} else {
		shared.Link = NamedLink(siteURL, r.Add.ID)
	}
	return shared
}

// siteURL is the share_url in share.create's answer, or URL.
func siteURL(created []any) string {
	var answer struct {
		ShareURL string `json:"share_url"`
	}
	if len(created) > 0 && xconn.NewValue(created[0]).Decode(&answer) == nil && answer.ShareURL != "" {
		return strings.TrimRight(answer.ShareURL, "/")
	}
	return URL
}

// Refused reports whether err is the share service's answer, not a call that got none: only then
// is a share the machine has taken back off it. After a timeout the service may have it.
func Refused(err error) bool {
	var wampErr *xconn.Error
	return errors.As(err, &wampErr) && wampErr.URI != "wamp.error.canceled" && wampErr.URI != "wamp.error.timeout"
}

// DecodeItems reads share.list's answer: one share per argument.
func DecodeItems(args []any) ([]Item, error) {
	items := make([]Item, 0, len(args))
	for _, arg := range args {
		var item Item
		if err := xconn.NewValue(arg).Decode(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}
