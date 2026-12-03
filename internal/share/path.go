package share

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/xconnio/deskconn/internal/common"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

// deniedPaths are never shared, wherever a share root is: they hold the machine's and the
// user's keys, tokens and passwords. Relative to the home directory.
// ponytail: the usual places only; a tool keeping its token elsewhere isn't covered.
var deniedPaths = []string{ //nolint:gochecknoglobals // fixed
	".deskconn", ".ssh", ".gnupg", ".password-store", ".local/share/keyrings",
	// Cloud, cluster and container credentials.
	".aws", ".azure", ".kube", ".docker", ".config/gcloud",
	// Tokens of git, package registries and coding tools.
	".netrc", ".git-credentials", ".config/gh", ".npmrc", ".pypirc", ".cargo/credentials.toml",
	".cargo/credentials", ".claude", ".codex",
	// Browser profiles: saved passwords and session cookies.
	".mozilla", ".config/google-chrome", ".config/chromium", ".config/BraveSoftware",
	".config/microsoft-edge", "Library/Application Support/Google/Chrome", "Library/Application Support/Firefox",
	"Library/Keychains", "AppData/Local/Google/Chrome/User Data", "AppData/Roaming/Mozilla/Firefox",
}

// maxFolderEntries bounds the walk that adds up a shared folder's size, so sharing a huge folder
// answers in time: past it, the size is left unknown.
const maxFolderEntries = 100_000

// NewRecord checks add and makes its Record: a path is resolved with resolve, and must be one
// that may be shared (in the home directory, outside deniedPaths). A folder's Size is -1 when
// it's too big to add up.
func NewRecord(add common.ShareAdd, resolve func(path string) (string, error)) (*Record, error) {
	if !idPattern.MatchString(add.ID) {
		return nil, errors.New("invalid share id")
	}
	public := add.AuthTokenHash != "" || len(add.ContentKey) > 0
	if public && (len(add.AuthTokenHash) != 64 || len(add.ContentKey) != 32) {
		return nil, errors.New("a public share needs auth_token_hash and a 32-byte content_key")
	}
	record := &Record{ShareAdd: add, AddedAt: time.Now()}
	switch add.ContentType {
	case common.ShareContentTypeSecret:
		if add.Secret == "" || len(add.Secret) > MaxSecret || add.Path != "" {
			return nil, fmt.Errorf("a secret share needs a secret of at most %d bytes, and no path", MaxSecret)
		}
		record.Name, record.Size = common.ShareContentTypeSecret, int64(len(add.Secret))
		return record, nil
	case common.ShareContentTypeFile, common.ShareContentTypeFolder, "":
		if add.Secret != "" {
			return nil, errors.New("only secret shares have a secret")
		}
	default:
		return nil, fmt.Errorf("invalid content type %q", add.ContentType)
	}

	path, err := resolve(add.Path)
	if err != nil {
		return nil, err
	}
	if path, err = allowedPath(path); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, withoutPath(err)
	}
	if record.ContentType == "" {
		record.ContentType = common.ShareContentTypeFile
		if info.IsDir() {
			record.ContentType = common.ShareContentTypeFolder
		}
	}
	switch {
	case record.ContentType == common.ShareContentTypeFile && !info.Mode().IsRegular():
		return nil, errors.New("not a file")
	case record.ContentType == common.ShareContentTypeFolder && !info.IsDir():
		return nil, errors.New("not a folder")
	}
	record.Path, record.Name, record.Size = path, filepath.Base(path), info.Size()
	if record.ContentType == common.ShareContentTypeFolder {
		if record.Size, err = folderSize(path, maxFolderEntries); err != nil {
			return nil, withoutPath(err)
		}
	}
	return record, nil
}

// allowedPath resolves path's symlinks, and refuses it unless it's inside the home
// directory and outside deniedPaths.
func allowedPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", withoutPath(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return "", err
	}
	if !within(home, resolved) {
		return "", errors.New("only files in the home directory can be shared")
	}
	if resolved == home {
		// Its credential folders aren't all on the deny list: share what's in it instead.
		return "", errors.New("the home directory itself can't be shared, only what's in it")
	}
	// Compared as files, not names: on a case-insensitive filesystem ~/.SSH is ~/.ssh, and on
	// Windows so is its short name. And each folder on the way, not only the top one: ~/.ssh may
	// be a link to ~/dotfiles/ssh.
	denied := deniedFiles(home)
	for dir := resolved; dir != home; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return "", withoutPath(err)
		}
		if name := deniedAs(info, denied); name != "" {
			return "", fmt.Errorf("~/%s can't be shared", name)
		}
	}
	return resolved, nil
}

// deniedFiles are deniedPaths as they are now, by name; those that don't exist are left out.
func deniedFiles(home string) map[string]os.FileInfo {
	files := map[string]os.FileInfo{}
	for _, denied := range deniedPaths {
		if info, err := os.Stat(filepath.Join(home, filepath.FromSlash(denied))); err == nil {
			files[denied] = info
		}
	}
	return files
}

// homeDenied is deniedFiles of the home directory (none if there's none).
func homeDenied() map[string]os.FileInfo {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return deniedFiles(home)
}

// deniedAs is the name of the denied file info is, or "".
func deniedAs(info os.FileInfo, denied map[string]os.FileInfo) string {
	for name, deniedInfo := range denied {
		if os.SameFile(info, deniedInfo) {
			return name
		}
	}
	return ""
}

// within reports whether path is root or inside it. Both are clean and absolute.
func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// folderEntry is a shared folder's entry at path as a downloader sees it, relative to the folder's
// parent (base) as file transfers name them. ok is false for what isn't served: symlinks, special
// files and what can't be shared. Below a share root that was checked, reached without symlinks,
// an entry can only be denied by being a denied file itself (deniedFiles): one stat, not a walk
// up from each entry, which a folder of millions of files would time out on.
func folderEntry(base, path string, entry fs.DirEntry, denied map[string]os.FileInfo) (
	common.TransferManifestEntry, bool, error) {
	if entry.Type()&fs.ModeSymlink != 0 || (entry.Type()&fs.ModeType != 0 && !entry.IsDir()) {
		return common.TransferManifestEntry{}, false, nil
	}
	info, err := entry.Info()
	if err != nil {
		return common.TransferManifestEntry{}, false, err
	}
	if deniedAs(info, denied) != "" {
		return common.TransferManifestEntry{}, false, nil
	}
	rel, _ := filepath.Rel(base, path)
	return common.TransferManifestEntry{
		RelPath: filepath.ToSlash(rel),
		Size:    info.Size(),
		Mode:    uint32(info.Mode().Perm()), //nolint:gosec
		IsDir:   entry.IsDir(),
	}, true, nil
}

// folderSize is the size of the files a shared folder serves, or -1 if it has more than limit
// entries.
func folderSize(root string, limit int) (int64, error) {
	var size int64
	entries := 0
	denied := homeDenied()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if entries++; entries > limit {
			size = -1
			return filepath.SkipAll
		}
		if err != nil {
			if path == root {
				return err
			}
			// What can't be read isn't served (listing it fails): it doesn't stop the share.
			return nil
		}
		served, ok, err := folderEntry(root, path, entry, denied)
		switch {
		case err != nil:
			return nil //nolint:nilerr // gone meanwhile: not counted, not served
		case !ok && entry.IsDir():
			return filepath.SkipDir
		case !served.IsDir:
			size += served.Size
		}
		return nil
	})
	return size, err
}

// filePath is the file a read of record's relPath may open: the shared file itself, or a
// file in the shared folder reached without symlinks, still where it may be shared from.
func filePath(record *Record, relPath string) (string, error) {
	if resolved, err := allowedPath(record.Path); err != nil || resolved != record.Path {
		return "", errors.New("the shared path has moved")
	}
	if record.ContentType == common.ShareContentTypeFile {
		return record.Path, nil
	}
	path := filepath.Join(filepath.Dir(record.Path), filepath.FromSlash(relPath))
	if !within(record.Path, path) {
		return "", errors.New("not in the shared folder")
	}
	resolved, err := allowedPath(path)
	if err != nil {
		return "", err
	}
	if resolved != path {
		return "", errors.New("not in the shared folder")
	}
	return path, nil
}

// openRace runs after the check (opened false) and after the open (true): tests swap files there.
var openRace = func(opened bool) {} //nolint:gochecknoglobals // a test hook

// openFile opens what filePath allows for relPath. A path is checked, then opened: anything
// that can write in the shared folder could swap a symlink in between. So it's checked again once
// open, and must still name the file that was opened.
func openFile(record *Record, relPath string) (*os.File, error) {
	path, err := filePath(record, relPath)
	if err != nil {
		return nil, err
	}
	openRace(false)
	f, err := os.Open(path) //nolint:gosec // checked by filePath, before and after
	if err != nil {
		return nil, withoutPath(err)
	}
	openRace(true)
	opened, err := f.Stat()
	if err == nil {
		var now os.FileInfo
		if again, checkErr := filePath(record, relPath); checkErr != nil || again != path {
			err = errors.New("the shared path has moved")
		} else if now, err = os.Stat(path); err == nil && !os.SameFile(opened, now) {
			err = errors.New("the shared path has moved")
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, withoutPath(err)
	}
	return f, nil
}

// withoutPath is err without the path an *fs.PathError names: a downloader isn't told where
// the shared files are. (userd has its own: a helper isn't put in common.)
func withoutPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}
