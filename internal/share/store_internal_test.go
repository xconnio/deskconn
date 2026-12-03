package share

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// A share is forgotten when it ends, secret and all, whether or not the share service says so.
func TestExpiredSharesAreForgotten(t *testing.T) {
	cfg := t.TempDir()
	s := NewStore(cfg)
	now := time.Now()
	for id, end := range map[string]time.Time{"ended": now.Add(-time.Second), "on": now.Add(time.Hour), "open": {}} {
		require.NoError(t, s.Put(&Record{ShareAdd: common.ShareAdd{ID: id, Secret: "pw-" + id, NotAfter: end}}))
	}
	s.dropExpired(now)
	data, err := os.ReadFile(filepath.Join(cfg, sharesFile))
	require.NoError(t, err)
	require.NotContains(t, string(data), "pw-ended")
	require.Contains(t, string(data), "pw-on")
	require.Contains(t, string(data), "pw-open")
}

// ~/.ssh is refused however it's spelled, where the filesystem ignores case (macOS, Windows).
func TestShareDenyListIgnoresCase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".ssh"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("key"), 0600))
	_, err := allowedPath(filepath.Join(home, ".ssh", "id_ed25519"))
	require.ErrorContains(t, err, "can't be shared")

	upper := filepath.Join(home, ".SSH", "id_ed25519")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("a case-sensitive filesystem: ~/.SSH is another folder")
	}
	_, err = allowedPath(upper)
	require.ErrorContains(t, err, "can't be shared")
}

// A download given back while the share service can't be reached is given back later.
func TestUnansweredReleaseIsKept(t *testing.T) {
	s := NewStore(t.TempDir())
	download := &activeDownload{shareID: "a", number: 1}
	s.release(download)
	require.Equal(t, []*activeDownload{download}, s.unreleased)
	s.releaseLater() // still no cloud session: kept for the next
	require.Equal(t, []*activeDownload{download}, s.unreleased)
}

// A symlink swapped in between the check and the open doesn't get a file outside the share
// served, even when it's swapped back right after.
func TestSymlinkSwappedInAfterTheCheckIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	home, err := filepath.EvalSymlinks(home)
	require.NoError(t, err)
	folder, outside := filepath.Join(home, "shared"), filepath.Join(home, "private")
	notes := filepath.Join(folder, "notes.txt")
	require.NoError(t, os.MkdirAll(folder, 0700))
	require.NoError(t, os.WriteFile(notes, []byte("notes"), 0600))
	require.NoError(t, os.WriteFile(outside, []byte("key"), 0600))
	record := &Record{ShareAdd: common.ShareAdd{Path: folder, ContentType: common.ShareContentTypeFolder}}
	defer func() { openRace = func(bool) {} }()

	f, err := openFile(record, "shared/notes.txt")
	require.NoError(t, err)
	_ = f.Close()

	for _, swapBack := range []bool{false, true} {
		openRace = func(opened bool) {
			if !opened {
				require.NoError(t, os.Rename(notes, notes+".bak"))
				require.NoError(t, os.Symlink(outside, notes))
			} else if swapBack {
				require.NoError(t, os.Remove(notes))
				require.NoError(t, os.Rename(notes+".bak", notes))
			}
		}
		_, err = openFile(record, "shared/notes.txt")
		require.ErrorContains(t, err, "moved")
		if !swapBack {
			require.NoError(t, os.Remove(notes))
			require.NoError(t, os.Rename(notes+".bak", notes))
		}
	}
}

// ~/.ssh as a link elsewhere in home, as dotfiles set it up: its keys still can't be shared.
func TestShareDenyListFollowsLinks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	keys := filepath.Join(home, "dotfiles", "ssh")
	require.NoError(t, os.MkdirAll(keys, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(keys, "id_ed25519"), []byte("key"), 0600))
	require.NoError(t, os.Symlink(keys, filepath.Join(home, ".ssh")))
	_, err := allowedPath(filepath.Join(keys, "id_ed25519"))
	require.ErrorContains(t, err, "can't be shared")
	_, err = allowedPath(filepath.Join(home, "dotfiles"))
	require.NoError(t, err)
}

// A subfolder that can't be read doesn't stop its folder from being shared: it isn't served.
func TestUnreadableSubfolderIsSkipped(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("abc"), 0600))
	locked := filepath.Join(root, "locked")
	require.NoError(t, os.MkdirAll(locked, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "b.txt"), []byte("hidden"), 0600))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0700) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("permissions aren't enforced here (root, or Windows)")
	}
	t.Setenv("HOME", filepath.Dir(root))
	t.Setenv("USERPROFILE", filepath.Dir(root))
	size, err := folderSize(root, maxFolderEntries)
	require.NoError(t, err)
	require.EqualValues(t, 3, size)
}

// Only the share service's own answer stops a release being tried again: not the router's, while
// the service redeploys.
func TestReleaseRetriesRouterErrors(t *testing.T) {
	require.True(t, releaseFinal(&xconn.Error{URI: ErrNotFound}))
	for _, uri := range []string{"wamp.error.no_such_procedure", "wamp.error.timeout", "wamp.error.canceled"} {
		require.False(t, releaseFinal(&xconn.Error{URI: uri}), uri)
	}
	require.False(t, releaseFinal(errors.New("no cloud session")))
}

// The home directory itself can't be shared: not all its credential folders are on the deny list.
// A shared folder leaves out a denied one inside it, however it's reached.
func TestHomeAndDeniedInsideAFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	home, err := filepath.EvalSymlinks(home)
	require.NoError(t, err)
	_, err = allowedPath(home)
	require.ErrorContains(t, err, "home directory itself")

	dotfiles := filepath.Join(home, "dotfiles")
	require.NoError(t, os.MkdirAll(filepath.Join(dotfiles, "ssh"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dotfiles, "ssh", "id_ed25519"), []byte("secret key"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dotfiles, "vimrc"), []byte("set nu"), 0600))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "ssh"), filepath.Join(home, ".ssh")))
	size, err := folderSize(dotfiles, maxFolderEntries)
	require.NoError(t, err)
	require.EqualValues(t, len("set nu"), size, "the keys aren't counted, nor served")
}

// A folder too big to add up in time is still shared, its size unknown.
func TestFolderSizeIsBounded(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("xy"), 0600))
	}
	size, err := folderSize(dir, 4) // the folder and its 3 files
	require.NoError(t, err)
	require.EqualValues(t, 6, size)
	size, err = folderSize(dir, 3)
	require.NoError(t, err)
	require.EqualValues(t, -1, size)
}
