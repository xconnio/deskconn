package userd

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// GitStatusEntry Status is one of "untracked", "added", "modified", "deleted",
// "renamed" or "ignored"; clean files are omitted from GitStatusResult.Entries.
// A renamed entry's Path is where the file is now and OldPath where it was at
// HEAD. Like `git status`, renames are only found among staged changes: a file
// moved without `git add` shows as deleted plus untracked.
type GitStatusEntry struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	OldPath string `json:"old_path,omitempty"`
}

type GitStatusResult struct {
	IsRepo   bool             `json:"is_repo"`
	RepoRoot string           `json:"repo_root,omitempty"`
	Entries  []GitStatusEntry `json:"entries,omitempty"`
}

type GitOriginalResult struct {
	IsRepo    bool   `json:"is_repo"`
	IsNew     bool   `json:"is_new"`
	Untracked bool   `json:"untracked"`
	Ignored   bool   `json:"ignored"`
	Content   string `json:"content"`
}

// openRepo walks up from path for the enclosing repo, like `git rev-parse
// --show-toplevel`. A stray/incomplete `.git` fails to open, same as real git.
func openRepo(path string) (repo *git.Repository, repoRoot string, ok bool) {
	dir := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		dir = filepath.Dir(path)
	}
	repo, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return nil, "", false
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, "", false
	}
	return repo, wt.Filesystem.Root(), true
}

// repoStatus returns the worktree status (excludes gitignored paths, like
// plain `git status`) plus a matcher for the same patterns, so callers can
// separately test whether a path absent from the status is ignored.
func repoStatus(repo *git.Repository) (git.Status, gitignore.Matcher, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return nil, nil, err
	}
	st, err := wt.Status()
	if err != nil {
		return nil, nil, err
	}
	patterns, err := gitignore.ReadPatterns(wt.Filesystem, nil)
	if err != nil {
		return nil, nil, err
	}
	return st, gitignore.NewMatcher(append(patterns, wt.Excludes...)), nil
}

// trackedPaths returns every path in the index (files) and every directory
// holding at least one of them (dirs; "." is never added). A directory not in
// dirs has no tracked content, so it can be reported as a single entry.
func trackedPaths(repo *git.Repository) (files, dirs map[string]bool, err error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, nil, err
	}
	files = make(map[string]bool, len(idx.Entries))
	dirs = make(map[string]bool)
	for _, e := range idx.Entries {
		files[e.Name] = true
		for d := path.Dir(e.Name); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return files, dirs, nil
}

// topUntrackedDir returns the highest ancestor of relSlash with no tracked
// content, like `git status`'s "?? build/", or "" if its parent is tracked.
// dirs is closed upward, so the climb stops at the first tracked dir.
func topUntrackedDir(relSlash string, dirs map[string]bool) string {
	top := ""
	for d := path.Dir(relSlash); d != "." && !dirs[d]; d = path.Dir(d) {
		top = d
	}
	return top
}

func classifyStatus(fs *git.FileStatus) (string, bool) {
	switch {
	case fs.Staging == git.Untracked:
		return "untracked", true
	case fs.Staging == git.Added && fs.Worktree == git.Deleted:
		return "", false // added, then removed from disk: nothing vs HEAD
	case fs.Staging == git.Added:
		return "added", true
	case fs.Staging == git.Deleted || fs.Worktree == git.Deleted:
		return "deleted", true
	case fs.Staging == git.Modified || fs.Worktree == git.Modified:
		return "modified", true
	default:
		return "", false
	}
}

// stagedRenames pairs files staged as deleted with files staged as added the
// way `git status` does, by content similarity (50%, git's default), and
// returns new path -> old path. Both sides' blobs are already in the object
// store: HEAD's are committed and `git add` wrote the index's.
func stagedRenames(repo *git.Repository, st git.Status) (map[string]string, error) {
	var deleted, added []string
	for p, fs := range st {
		switch fs.Staging {
		case git.Deleted:
			deleted = append(deleted, p)
		case git.Added:
			if fs.Worktree != git.Deleted { // gone from disk too: the old path is just deleted
				added = append(added, p)
			}
		}
	}
	if len(deleted) == 0 || len(added) == 0 {
		return nil, nil
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}

	var changes object.Changes
	for _, p := range deleted {
		e, err := tree.FindEntry(p)
		if err != nil {
			continue
		}
		changes = append(changes, &object.Change{From: object.ChangeEntry{Name: p, Tree: tree,
			TreeEntry: object.TreeEntry{Name: p, Mode: e.Mode, Hash: e.Hash}}})
	}
	for _, p := range added {
		e, err := idx.Entry(p)
		if err != nil {
			continue
		}
		// TreeEntryFile only needs the tree for its object store, so HEAD's serves.
		changes = append(changes, &object.Change{To: object.ChangeEntry{Name: p, Tree: tree,
			TreeEntry: object.TreeEntry{Name: p, Mode: e.Mode, Hash: e.Hash}}})
	}
	changes, err = object.DetectRenames(changes, gitRenameOptions())
	if err != nil {
		return nil, err
	}
	renames := map[string]string{}
	for _, c := range changes {
		if c.From.Name != "" && c.To.Name != "" && c.From.Name != c.To.Name {
			renames[c.To.Name] = c.From.Name
		}
	}
	return renames, nil
}

// gitRenameOptions finds renames like git does by default: 50% similar, and only
// exact renames once more than 1000 files were added or deleted, since comparing
// every pair costs len(added)*len(deleted) blob reads.
func gitRenameOptions() *object.DiffTreeOptions {
	return &object.DiffTreeOptions{DetectRenames: true, RenameScore: 50, RenameLimit: 1000}
}

// ignoredEntries lists gitignored paths under repoRoot, matching plain `git
// status --ignored`: an ignored directory is one entry, not one per file inside
// it, so a big node_modules doesn't blow past the 16MB WAMP message limit. A
// matching directory that still holds tracked (force-added) files is walked
// into instead, so those files aren't mislabeled.
func ignoredEntries(repoRoot string, files, dirs map[string]bool, matcher gitignore.Matcher) ([]GitStatusEntry, error) {
	var entries []GitStatusEntry
	err := filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == repoRoot {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if !dirs[relSlash] && matcher.Match(strings.Split(relSlash, "/"), true) {
				entries = append(entries, GitStatusEntry{Path: p, Status: "ignored"})
				return fs.SkipDir
			}
			return nil
		}
		if !files[relSlash] && matcher.Match(strings.Split(relSlash, "/"), false) {
			entries = append(entries, GitStatusEntry{Path: p, Status: "ignored"})
		}
		return nil
	})
	return entries, err
}

func (f *FileBrowser) GitStatus(pathArg string) (*GitStatusResult, error) {
	resolved, err := resolvePath(pathArg)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(resolved); err != nil {
		return nil, err
	}

	repo, repoRoot, ok := openRepo(resolved)
	if !ok {
		return &GitStatusResult{IsRepo: false}, nil
	}

	st, matcher, err := repoStatus(repo)
	if err != nil {
		return nil, err
	}

	files, dirs, err := trackedPaths(repo)
	if err != nil {
		return nil, err
	}

	renames, err := stagedRenames(repo, st)
	if err != nil {
		return nil, err
	}
	renamedFrom := make(map[string]bool, len(renames))
	for _, old := range renames {
		renamedFrom[old] = true
	}

	abs := func(relSlash string) string { return filepath.Join(repoRoot, filepath.FromSlash(relSlash)) }
	var entries []GitStatusEntry
	untrackedDirs := map[string]bool{}
	for relSlash, fileStatus := range st {
		if old, ok := renames[relSlash]; ok {
			entries = append(entries, GitStatusEntry{Path: abs(relSlash), Status: "renamed", OldPath: abs(old)})
			continue
		}
		if renamedFrom[relSlash] {
			continue
		}
		status, ok := classifyStatus(fileStatus)
		if !ok {
			continue
		}
		// A wholly untracked folder is one entry, not one per file inside it.
		if status == "untracked" {
			if top := topUntrackedDir(relSlash, dirs); top != "" {
				if untrackedDirs[top] {
					continue
				}
				untrackedDirs[top] = true
				relSlash = top
			}
		}
		entries = append(entries, GitStatusEntry{Path: abs(relSlash), Status: status})
	}

	ignored, err := ignoredEntries(repoRoot, files, dirs, matcher)
	if err != nil {
		return nil, err
	}
	entries = append(entries, ignored...)

	return &GitStatusResult{
		IsRepo:   true,
		RepoRoot: repoRoot,
		Entries:  entries,
	}, nil
}

func (f *FileBrowser) GitOriginal(pathArg string) (*GitOriginalResult, error) {
	resolved, err := resolvePath(pathArg)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(resolved); err != nil {
		return nil, err
	}

	repo, repoRoot, ok := openRepo(resolved)
	if !ok {
		return &GitOriginalResult{IsRepo: false, IsNew: true}, nil
	}

	rel, err := filepath.Rel(repoRoot, resolved)
	if err != nil {
		//nolint:nilerr // resolved is always under repoRoot, so this can't actually fail
		return &GitOriginalResult{IsRepo: true, IsNew: true}, nil
	}
	relSlash := filepath.ToSlash(rel)

	st, matcher, err := repoStatus(repo)
	if err != nil {
		return nil, err
	}

	files, _, err := trackedPaths(repo)
	if err != nil {
		return nil, err
	}

	if fileStatus, changed := st[relSlash]; changed && fileStatus.Staging == git.Untracked {
		return &GitOriginalResult{IsRepo: true, IsNew: true, Untracked: true}, nil
	} else if !changed && !files[relSlash] && matcher.Match(strings.Split(relSlash, "/"), false) {
		return &GitOriginalResult{IsRepo: true, IsNew: true, Ignored: true}, nil
	}

	content, ok := headContent(repo, relSlash)
	if !ok {
		//nolint:nilerr // no committed baseline (staged-but-uncommitted, repo has no commits yet, ...)
		return &GitOriginalResult{IsRepo: true, IsNew: true}, nil
	}

	return &GitOriginalResult{IsRepo: true, IsNew: false, Content: content}, nil
}

// headContent returns relSlash's content as of HEAD, or ok=false if absent.
func headContent(repo *git.Repository, relSlash string) (string, bool) {
	head, err := repo.Head()
	if err != nil {
		return "", false
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return "", false
	}
	tree, err := commit.Tree()
	if err != nil {
		return "", false
	}
	file, err := tree.File(relSlash)
	if err != nil {
		return "", false
	}
	content, err := file.Contents()
	if err != nil {
		return "", false
	}
	return content, true
}

func (d *Deskconn) handleGitStatus(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitStatus(a.Path) })
}

func (d *Deskconn) handleGitOriginal(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitOriginal(a.Path) })
}

// gitArgs are the git procedures' arguments; each reads the ones it takes.
type gitArgs struct {
	Path  string `json:"path"`
	Skip  int    `json:"skip"`
	Limit int    `json:"limit"`
	SHA   string `json:"sha"`
	Rev   string `json:"rev"`
	File  string `json:"file"`
}

// gitCall decrypts a git procedure's arguments, runs fn and encrypts what it returns.
func (d *Deskconn) gitCall(inv *xconn.Invocation, fn func(gitArgs) (any, error)) *xconn.Result {
	enc, ok := d.keys.fetch(inv.Caller())
	if !ok {
		return xconn.NewResultError(common.ErrInvalidArgument, "no session keys found, call key exchange first")
	}

	encrypted, err := inv.ArgBytes(0)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	plaintext, err := common.DecryptPayload(encrypted, enc.receiveKey)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}

	var args gitArgs
	if err := json.Unmarshal(plaintext, &args); err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}

	result, err := fn(args)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errGitInvalidArgument) {
			return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
		}
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	resultBytes, err := json.Marshal(result)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	encryptedResult, err := common.EncryptPayload(resultBytes, enc.sendKey)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	return xconn.NewResult(encryptedResult)
}
