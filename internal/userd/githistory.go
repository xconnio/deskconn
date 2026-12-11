package userd

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/utils/merkletrie"

	"github.com/xconnio/xconn/bindings/go"
)

// errGitInvalidArgument marks a git call's errors that are the caller's to fix.
var errGitInvalidArgument = errors.New("invalid argument")

const (
	gitLogDefaultLimit = 50
	gitLogMaxLimit     = 500
	// gitBranchMaxCommits caps GitBranchResult.Commits, so a base that shares no
	// history with the branch doesn't list a whole repo.
	gitBranchMaxCommits = 1000
	// gitShowMaxSize is the largest file GitShow returns the content of.
	gitShowMaxSize = 2 << 20
	// gitBinarySniff is how much of a file is searched for a NUL byte, like git.
	gitBinarySniff = 8000
)

type GitPerson struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type GitCommit struct {
	SHA     string    `json:"sha"`
	Parents []string  `json:"parents"`
	Author  GitPerson `json:"author"`
	// Time is when the commit was authored, in Unix seconds.
	Time    int64  `json:"time"`
	Subject string `json:"subject"`
	Body    string `json:"body,omitempty"`
}

type GitLogResult struct {
	IsRepo   bool        `json:"is_repo"`
	RepoRoot string      `json:"repo_root,omitempty"`
	Commits  []GitCommit `json:"commits"`
	// More says there are older commits: ask again with skip+len(commits).
	More bool `json:"more"`
}

type GitBranchResult struct {
	IsRepo   bool   `json:"is_repo"`
	RepoRoot string `json:"repo_root,omitempty"`
	// Branch is the checked out branch, "" when HEAD is detached or has no commits.
	Branch string `json:"branch"`
	Head   string `json:"head,omitempty"`
	// Base is what the branch is compared with: origin's default branch, else
	// origin/main, origin/master, main or master, the first that exists; "" if none.
	Base    string `json:"base,omitempty"`
	BaseSHA string `json:"base_sha,omitempty"`
	// Commits are the SHAs reachable from HEAD but not from Base, newest first, like
	// `git log base..HEAD`. Truncated says there were more than gitBranchMaxCommits.
	Commits   []string `json:"commits"`
	Truncated bool     `json:"truncated,omitempty"`
}

// GitCommitFile Status is one of "added", "modified", "deleted" or "renamed"; a
// renamed file's OldPath is where it was in the parent. Paths are absolute.
type GitCommitFile struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	OldPath string `json:"old_path,omitempty"`
}

type GitCommitFilesResult struct {
	IsRepo   bool            `json:"is_repo"`
	RepoRoot string          `json:"repo_root,omitempty"`
	SHA      string          `json:"sha,omitempty"`
	Files    []GitCommitFile `json:"files"`
}

type GitShowResult struct {
	IsRepo bool `json:"is_repo"`
	// Exists is false when the file isn't in that revision, or HEAD has no commits yet.
	Exists bool  `json:"exists"`
	Size   int64 `json:"size"`
	Binary bool  `json:"binary"`
	// TooLarge says the file is over gitShowMaxSize. Content is left empty for it and
	// for binary files.
	TooLarge bool   `json:"too_large"`
	Content  string `json:"content"`
}

// openRepoAt resolves pathArg, which must exist, and opens the repo holding it.
func openRepoAt(pathArg string) (*git.Repository, string, bool, error) {
	resolved, err := resolvePath(pathArg)
	if err != nil {
		return nil, "", false, err
	}
	if _, err := os.Stat(resolved); err != nil {
		return nil, "", false, err
	}
	repo, root, ok := openRepo(resolved)
	return repo, root, ok, nil
}

// resolveRev resolves a revision (SHA, short SHA, branch, HEAD~2, ...) to a commit.
func resolveRev(repo *git.Repository, rev string) (*object.Commit, error) {
	if rev == "" {
		rev = "HEAD"
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, fmt.Errorf("%w: unknown revision %q", errGitInvalidArgument, rev)
	}
	return repo.CommitObject(*hash)
}

// headCommit is HEAD's commit, or nil if the repo has no commits yet.
func headCommit(repo *git.Repository) (*object.Commit, error) {
	head, err := repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return repo.CommitObject(head.Hash())
}

func toGitCommit(c *object.Commit) GitCommit {
	parents := make([]string, len(c.ParentHashes))
	for i, p := range c.ParentHashes {
		parents[i] = p.String()
	}
	// Like git's %s: the first paragraph, its lines joined; the rest is the body.
	msg := strings.TrimSpace(strings.ReplaceAll(c.Message, "\r\n", "\n"))
	subject, body, _ := strings.Cut(msg, "\n\n")
	return GitCommit{
		SHA:     c.Hash.String(),
		Parents: parents,
		Author:  GitPerson{Name: c.Author.Name, Email: c.Author.Email},
		Time:    c.Author.When.Unix(),
		Subject: strings.Join(strings.Fields(subject), " "),
		Body:    strings.TrimSpace(body),
	}
}

// GitLog lists HEAD's history newest first, skipping skip commits and returning at
// most limit (default gitLogDefaultLimit, at most gitLogMaxLimit).
func (f *FileBrowser) GitLog(pathArg string, skip, limit int) (*GitLogResult, error) {
	if skip < 0 || limit < 0 {
		return nil, fmt.Errorf("%w: skip and limit can't be negative", errGitInvalidArgument)
	}
	if limit == 0 {
		limit = gitLogDefaultLimit
	}
	limit = min(limit, gitLogMaxLimit)

	repo, root, ok, err := openRepoAt(pathArg)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &GitLogResult{IsRepo: false, Commits: []GitCommit{}}, nil
	}
	result := &GitLogResult{IsRepo: true, RepoRoot: root, Commits: []GitCommit{}}
	head, err := headCommit(repo)
	if err != nil || head == nil {
		return result, err
	}

	iter, err := repo.Log(&git.LogOptions{From: head.Hash, Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	n := 0
	err = iter.ForEach(func(c *object.Commit) error {
		n++
		if n <= skip {
			return nil
		}
		if len(result.Commits) == limit {
			result.More = true
			return storer.ErrStop
		}
		result.Commits = append(result.Commits, toGitCommit(c))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// baseRef finds the branch a review compares with: origin's default branch, else the
// first of origin/main, origin/master, main and master that exists.
func baseRef(repo *git.Repository) *plumbing.Reference {
	sym, err := repo.Reference("refs/remotes/origin/HEAD", false)
	if err == nil && sym.Type() == plumbing.SymbolicReference {
		if ref, err := repo.Reference(sym.Target(), true); err == nil {
			return ref
		}
	}
	for _, name := range []plumbing.ReferenceName{
		"refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master",
	} {
		if ref, err := repo.Reference(name, true); err == nil {
			return ref
		}
	}
	return nil
}

func (f *FileBrowser) GitBranch(pathArg string) (*GitBranchResult, error) {
	repo, root, ok, err := openRepoAt(pathArg)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &GitBranchResult{IsRepo: false, Commits: []string{}}, nil
	}
	result := &GitBranchResult{IsRepo: true, RepoRoot: root, Commits: []string{}}
	head, err := repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		// No commits yet: HEAD still names the branch it will start.
		if sym, err := repo.Reference(plumbing.HEAD, false); err == nil && sym.Target().IsBranch() {
			result.Branch = sym.Target().Short()
		}
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if head.Name().IsBranch() {
		result.Branch = head.Name().Short()
	}
	result.Head = head.Hash().String()

	base := baseRef(repo)
	if base == nil {
		return result, nil
	}
	result.Base = base.Name().Short()
	result.BaseSHA = base.Hash().String()
	result.Commits, result.Truncated, err = commitsNotIn(repo, head.Hash(), base.Hash(), gitBranchMaxCommits)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// commitsNotIn returns the commits reachable from head but not from base, newest
// first, like `git rev-list base..head`, and stops after limit. Both sides are walked
// together newest first, so a commit is final once popped (its children came first),
// and the walk ends once everything still queued is reachable from base.
func commitsNotIn(repo *git.Repository, head, base plumbing.Hash, limit int) ([]string, bool, error) {
	const fromHead, fromBase = 1, 2
	nodes := map[plumbing.Hash]*walkNode{}
	q := &walkQueue{}
	pending := 0 // queued nodes not reachable from base
	add := func(h plumbing.Hash, flags uint8) error {
		if n, ok := nodes[h]; ok {
			if n.queued && n.flags&fromBase == 0 && flags&fromBase != 0 {
				pending--
			}
			n.flags |= flags
			return nil
		}
		c, err := repo.CommitObject(h)
		if err != nil {
			return err
		}
		n := &walkNode{commit: c, flags: flags, queued: true}
		nodes[h] = n
		heap.Push(q, n)
		if flags&fromBase == 0 {
			pending++
		}
		return nil
	}
	if err := add(head, fromHead); err != nil {
		return nil, false, err
	}
	if err := add(base, fromBase); err != nil {
		return nil, false, err
	}

	var out []string
	for pending > 0 && q.Len() > 0 {
		n := heap.Pop(q).(*walkNode) //nolint:forcetypeassert // the queue only holds *walkNode
		n.queued = false
		if n.flags&fromBase == 0 {
			pending--
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, n.commit.Hash.String())
		}
		for _, p := range n.commit.ParentHashes {
			if err := add(p, n.flags); err != nil {
				return nil, false, err
			}
		}
	}
	return out, false, nil
}

type walkNode struct {
	commit *object.Commit
	flags  uint8
	queued bool
}

// walkQueue pops the newest commit (by committer time) first.
type walkQueue []*walkNode

func (q walkQueue) Len() int { return len(q) }
func (q walkQueue) Less(i, j int) bool {
	return q[i].commit.Committer.When.After(q[j].commit.Committer.When)
}
func (q walkQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *walkQueue) Push(x any) {
	*q = append(*q, x.(*walkNode)) //nolint:forcetypeassert // heap only pushes what we give it
}
func (q *walkQueue) Pop() any {
	old := *q
	n := old[len(old)-1]
	*q = old[:len(old)-1]
	return n
}

// GitCommitFiles lists what commit sha changed against its first parent; a root
// commit adds all its files.
func (f *FileBrowser) GitCommitFiles(ctx context.Context, pathArg, sha string) (*GitCommitFilesResult, error) {
	if sha == "" {
		return nil, fmt.Errorf("%w: sha is required", errGitInvalidArgument)
	}
	repo, root, ok, err := openRepoAt(pathArg)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &GitCommitFilesResult{IsRepo: false, Files: []GitCommitFile{}}, nil
	}
	commit, err := resolveRev(repo, sha)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	var parentTree *object.Tree
	if commit.NumParents() > 0 {
		parent, err := commit.Parent(0)
		if err != nil {
			return nil, err
		}
		if parentTree, err = parent.Tree(); err != nil {
			return nil, err
		}
	}
	changes, err := object.DiffTreeWithOptions(ctx, parentTree, tree, gitRenameOptions())
	if err != nil {
		return nil, err
	}

	abs := func(relSlash string) string { return filepath.Join(root, filepath.FromSlash(relSlash)) }
	files := make([]GitCommitFile, 0, len(changes))
	for _, c := range changes {
		action, err := c.Action()
		if err != nil {
			return nil, err
		}
		switch {
		case action == merkletrie.Insert:
			files = append(files, GitCommitFile{Path: abs(c.To.Name), Status: "added"})
		case action == merkletrie.Delete:
			files = append(files, GitCommitFile{Path: abs(c.From.Name), Status: "deleted"})
		case c.From.Name != c.To.Name:
			files = append(files, GitCommitFile{Path: abs(c.To.Name), Status: "renamed", OldPath: abs(c.From.Name)})
		default:
			files = append(files, GitCommitFile{Path: abs(c.To.Name), Status: "modified"})
		}
	}
	return &GitCommitFilesResult{IsRepo: true, RepoRoot: root, SHA: commit.Hash.String(), Files: files}, nil
}

// GitShow returns file as of rev (default HEAD). file is absolute, or relative to the
// repo's root; it doesn't have to exist on disk.
func (f *FileBrowser) GitShow(pathArg, rev, file string) (*GitShowResult, error) {
	if file == "" {
		return nil, fmt.Errorf("%w: file is required", errGitInvalidArgument)
	}
	repo, root, ok, err := openRepoAt(pathArg)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &GitShowResult{IsRepo: false}, nil
	}
	rel := filepath.FromSlash(file)
	if isRootedPath(file) {
		abs, err := resolvePath(file)
		if err != nil {
			return nil, err
		}
		if rel, err = filepath.Rel(root, abs); err != nil {
			return nil, fmt.Errorf("%w: file is outside the repo", errGitInvalidArgument)
		}
	}
	relSlash := filepath.ToSlash(filepath.Clean(rel))
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return nil, fmt.Errorf("%w: file is outside the repo", errGitInvalidArgument)
	}

	var commit *object.Commit
	if rev == "" || rev == "HEAD" {
		if commit, err = headCommit(repo); err != nil {
			return nil, err
		}
		if commit == nil {
			return &GitShowResult{IsRepo: true}, nil
		}
	} else if commit, err = resolveRev(repo, rev); err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	entry, err := tree.File(relSlash)
	if errors.Is(err, object.ErrFileNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
		return &GitShowResult{IsRepo: true}, nil
	}
	if err != nil {
		return nil, err
	}

	result := &GitShowResult{IsRepo: true, Exists: true, Size: entry.Size}
	r, err := entry.Reader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, gitShowMaxSize+1))
	if err != nil {
		return nil, err
	}
	result.Binary = bytes.IndexByte(content[:min(len(content), gitBinarySniff)], 0) >= 0
	result.TooLarge = entry.Size > gitShowMaxSize
	if !result.Binary && !result.TooLarge {
		result.Content = string(content)
	}
	return result, nil
}

func (d *Deskconn) handleGitLog(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitLog(a.Path, a.Skip, a.Limit) })
}

func (d *Deskconn) handleGitBranch(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitBranch(a.Path) })
}

func (d *Deskconn) handleGitCommitFiles(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitCommitFiles(ctx, a.Path, a.SHA) })
}

func (d *Deskconn) handleGitShow(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	return d.gitCall(inv, func(a gitArgs) (any, error) { return d.files.GitShow(a.Path, a.Rev, a.File) })
}
