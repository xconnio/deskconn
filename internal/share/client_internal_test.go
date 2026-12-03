package share

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

const recipient = "a@example.com"

func TestCreateKwargs(t *testing.T) {
	added := common.ShareAdded{ContentType: "file", Name: "a.txt", Size: 12}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	// Public: the token's hash, never the content key; the size, and the default end.
	public, err := NewRequest("/a.txt", "", Options{}, now)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"size": int64(12), "auth_token_hash": public.Add.AuthTokenHash,
		"not_after": "2026-12-08T09:00:00Z"}, public.CreateKwargs(added))
	require.Len(t, public.Add.ContentKey, 32)

	// Named users, with every rule; no content key, and no size for a folder too big to add up.
	from := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("PKT", 5*3600))
	named, err := NewRequest("/photos", "", Options{
		Recipients: []string{recipient}, MaxDownloads: 3, NotBefore: from, NotAfter: from.Add(48 * time.Hour),
	}, now)
	require.NoError(t, err)
	require.Empty(t, named.Add.AuthTokenHash)
	require.Empty(t, named.Add.ContentKey)
	require.Equal(t, map[string]any{
		"recipients":    []string{recipient},
		"max_downloads": 3,
		"not_before":    "2026-12-01T09:00:00+05:00",
		"not_after":     "2026-12-03T09:00:00+05:00",
	}, named.CreateKwargs(common.ShareAdded{ContentType: "folder", Name: "photos", Size: -1}))
}

// Without an end, a share lasts a week from its start, but never past a year from now.
func TestDefaultEnd(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct{ start, end time.Time }{
		"now":        {time.Time{}, now.Add(DefaultTTL)},
		"past start": {now.Add(-time.Hour), now.Add(DefaultTTL)},
		"late start": {now.Add(MaxTTL - time.Hour), now.Add(MaxTTL)},
	} {
		r, err := NewRequest("", "pw", Options{NotBefore: c.start}, now)
		require.NoError(t, err)
		require.Equal(t, c.end, r.Add.NotAfter, name)
		require.Equal(t, common.ShareContentTypeSecret, r.Add.ContentType)
	}
}

func TestDecodeItems(t *testing.T) {
	// As the share service sends them (Python isoformat: microseconds and an offset).
	var args []any
	require.NoError(t, json.Unmarshal([]byte(`[
		{"id": "p", "content_type": "folder", "name": "photos", "size": null, "desktop_name": "laptop", "recipients": [],
		 "link": null, "not_before": null, "not_after": "2026-12-08T10:00:00.123456+00:00", "max_downloads": null,
		 "downloads": 0, "status": "available", "created_at": "2026-12-01T10:00:00+00:00", "revoked_at": null},
		{"id": "n", "content_type": "file", "name": "a.txt", "size": 5, "desktop_name": "laptop",
		 "recipients": ["a@example.com"],
		 "link": "https://share.deskconn.com/s/n", "not_before": "2026-12-02T00:00:00+00:00",
		 "not_after": "2026-12-09T00:00:00+00:00", "max_downloads": 2, "downloads": 1, "status": "not_yet",
		 "created_at": "2026-12-01T10:00:00+00:00", "revoked_at": null}
	]`), &args))
	items, err := DecodeItems(args)
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Nil(t, items[0].Size)
	require.Nil(t, items[0].Link)
	require.Equal(t, 123456000, items[0].NotAfter.Nanosecond())
	require.Equal(t, int64(5), *items[1].Size)
	require.Equal(t, "https://share.deskconn.com/s/n", *items[1].Link)
	require.Equal(t, 2, *items[1].MaxDownloads)
	require.Equal(t, "not_yet", items[1].Status)
	require.True(t, items[1].NotBefore.Equal(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)))
}

// Links go to the share site the share service names, so staging and tests get their own.
func TestSharedLink(t *testing.T) {
	answer := []any{map[string]any{"id": "x", "share_url": "https://share.staging.example/"}}
	added := common.ShareAdded{ContentType: "file", Name: "a.txt", Size: 1}
	named, err := NewRequest("/a.txt", "", Options{Recipients: []string{recipient}}, time.Now())
	require.NoError(t, err)
	require.Equal(t, "https://share.staging.example/s/"+named.Add.ID, named.Shared(added, answer).Link)
	require.Equal(t, URL+"/s/"+named.Add.ID, named.Shared(added, nil).Link)

	public, err := NewRequest("/a.txt", "", Options{}, time.Now())
	require.NoError(t, err)
	link := public.Shared(added, []any{map[string]any{"id": "x"}}).Link
	require.Equal(t, PublicLink(URL, public.rawID, public.linkSecret), link)
	id, secret, err := ParseLinkToken(link[len(URL+"/#"):])
	require.NoError(t, err)
	require.Equal(t, public.Add.ID, ID(id))
	keys, err := DeriveKeys(secret)
	require.NoError(t, err)
	require.Equal(t, public.Add.AuthTokenHash, keys.AuthTokenHash)
}

// A failed share.create takes the share back off the machine only when the service refused it.
func TestRefused(t *testing.T) {
	require.True(t, Refused(&xconn.Error{URI: "io.xconn.error.share_limit"}))
	require.True(t, Refused(fmt.Errorf("create: %w", &xconn.Error{URI: "wamp.error.no_such_procedure"})))
	require.False(t, Refused(&xconn.Error{URI: "wamp.error.timeout"}))
	require.False(t, Refused(&xconn.Error{URI: "wamp.error.canceled"}))
	require.False(t, Refused(context.DeadlineExceeded))
	require.False(t, Refused(fmt.Errorf("connection closed")))
}
