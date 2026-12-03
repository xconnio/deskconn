package deskconn

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

func TestShareCreateKwargs(t *testing.T) {
	added := common.ShareAdded{ContentType: "file", Name: "a.txt", Size: 12}

	// Public: the token's hash, never the content key; no rules but the size.
	public := common.ShareAdd{ID: "id", AuthTokenHash: "ab", ContentKey: []byte{1, 2}}
	require.Equal(t, map[string]any{"size": int64(12), "auth_token_hash": "ab"},
		shareCreateKwargs(public, added, ShareOptions{}))

	// Named users, with every rule.
	from := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("PKT", 5*3600))
	kwargs := shareCreateKwargs(common.ShareAdd{ID: "id"}, added, ShareOptions{
		Recipients: []string{"a@example.com"}, MaxDownloads: 3, NotBefore: from, NotAfter: from.Add(48 * time.Hour),
	})
	require.Equal(t, map[string]any{
		"size":          int64(12),
		"recipients":    []string{"a@example.com"},
		"max_downloads": 3,
		"not_before":    "2026-12-01T09:00:00+05:00",
		"not_after":     "2026-12-03T09:00:00+05:00",
	}, kwargs)
}

func TestDecodeSharedItems(t *testing.T) {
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
	items, err := decodeSharedItems(args)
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

func TestShareMachineIsThisOne(t *testing.T) {
	dir := t.TempDir()
	_, _, err := shareMachine(dir, "")
	require.ErrorContains(t, err, "isn't attached")

	require.NoError(t, os.WriteFile(filepath.Join(dir, common.CredentialsFile),
		[]byte(`{"realm": "realm-1", "authid": "machine-1"}`), 0600))
	realm, id, err := shareMachine(dir, "")
	require.NoError(t, err)
	require.Equal(t, []string{"realm-1", "machine-1"}, []string{realm, id})
}

// Links go to the share site the share service names, so staging and tests get their own.
func TestShareSiteURL(t *testing.T) {
	answer := []any{map[string]any{"id": "x", "share_url": "https://share.staging.example/"}}
	require.Equal(t, "https://share.staging.example", shareSiteURL(answer))
	require.Equal(t, common.ShareURL, shareSiteURL([]any{map[string]any{"id": "x"}}))
	require.Equal(t, common.ShareURL, shareSiteURL(nil))
	require.Equal(t, "https://share.staging.example/s/abc", common.NamedShareLink("https://share.staging.example", "abc"))
}

// A failed share.create takes the share back off the machine only when the service refused it.
func TestShareRefused(t *testing.T) {
	require.True(t, shareRefused(&xconn.Error{URI: "io.xconn.error.share_limit"}))
	require.True(t, shareRefused(fmt.Errorf("create: %w", &xconn.Error{URI: "wamp.error.no_such_procedure"})))
	require.False(t, shareRefused(&xconn.Error{URI: "wamp.error.timeout"}))
	require.False(t, shareRefused(&xconn.Error{URI: "wamp.error.canceled"}))
	require.False(t, shareRefused(context.DeadlineExceeded))
	require.False(t, shareRefused(fmt.Errorf("connection closed")))
}
