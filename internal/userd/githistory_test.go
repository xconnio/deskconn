package userd_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/userd"
)

func gitCommitAll(t *testing.T, dir, msg string) {
	t.Helper()
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", msg)
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func writeRepoFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
}

func statusByPath(t *testing.T, dir string) map[string]userd.GitStatusEntry {
	t.Helper()
	result, err := userd.NewFileBrowser().GitStatus(dir)
	require.NoError(t, err)
	byPath := map[string]userd.GitStatusEntry{}
	for _, e := range result.Entries {
		byPath[e.Path] = e
	}
	return byPath
}

const (
	statusAdded   = "added"
	statusRenamed = "renamed"
	statusDeleted = "deleted"
)

const renameBody = "line one\nline two\nline three\nline four\nline five\nline six\n"

func TestGitStatusDeleted(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "a")
	writeRepoFile(t, filepath.Join(dir, "b.txt"), "b")
	gitCommitAll(t, dir, "add files")
	require.NoError(t, os.Remove(filepath.Join(dir, "a.txt"))) // unstaged
	runGit(t, dir, "rm", "-q", "b.txt")                        // staged

	byPath := statusByPath(t, dir)
	require.Len(t, byPath, 2)
	require.Equal(t, statusDeleted, byPath[filepath.Join(dir, "a.txt")].Status)
	require.Equal(t, statusDeleted, byPath[filepath.Join(dir, "b.txt")].Status)
}

func TestGitStatusRenamed(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	writeRepoFile(t, filepath.Join(dir, "old.txt"), renameBody)
	writeRepoFile(t, filepath.Join(dir, "edited.txt"), strings.ToUpper(renameBody))
	gitCommitAll(t, dir, "add files")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0755))
	runGit(t, dir, "mv", "old.txt", "sub/new.txt")
	// Moved and edited, still over git's 50% similarity.
	runGit(t, dir, "mv", "edited.txt", "moved.txt")
	writeRepoFile(t, filepath.Join(dir, "moved.txt"), strings.ToUpper(renameBody)+"LINE SEVEN\n")
	runGit(t, dir, "add", "moved.txt")

	byPath := statusByPath(t, dir)
	require.Len(t, byPath, 2)
	require.Equal(t, userd.GitStatusEntry{Path: filepath.Join(dir, "sub", "new.txt"), Status: statusRenamed,
		OldPath: filepath.Join(dir, "old.txt")}, byPath[filepath.Join(dir, "sub", "new.txt")])
	require.Equal(t, userd.GitStatusEntry{Path: filepath.Join(dir, "moved.txt"), Status: statusRenamed,
		OldPath: filepath.Join(dir, "edited.txt")}, byPath[filepath.Join(dir, "moved.txt")])
}

// Like `git status`, an unstaged move is a deletion plus an untracked file.
func TestGitStatusUnstagedMoveNotRenamed(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	writeRepoFile(t, filepath.Join(dir, "old.txt"), renameBody)
	gitCommitAll(t, dir, "add file")
	require.NoError(t, os.Rename(filepath.Join(dir, "old.txt"), filepath.Join(dir, "new.txt")))

	byPath := statusByPath(t, dir)
	require.Equal(t, statusDeleted, byPath[filepath.Join(dir, "old.txt")].Status)
	require.Equal(t, "untracked", byPath[filepath.Join(dir, "new.txt")].Status)
}

func TestGitLogPaging(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t) // commit "init"
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "1")
	gitCommitAll(t, dir, "first change\n\nwhy it\nwas made")
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "2")
	gitCommitAll(t, dir, "second change")

	fb := userd.NewFileBrowser()
	page, err := fb.GitLog(dir, 0, 2)
	require.NoError(t, err)
	require.True(t, page.IsRepo)
	require.True(t, page.More)
	require.Len(t, page.Commits, 2)
	require.Equal(t, gitOutput(t, dir, "rev-parse", "HEAD"), page.Commits[0].SHA)
	require.Equal(t, "second change", page.Commits[0].Subject)
	require.Equal(t, []string{page.Commits[1].SHA}, page.Commits[0].Parents)
	require.Equal(t, "Test", page.Commits[0].Author.Name)
	require.Equal(t, "test@example.com", page.Commits[0].Author.Email)
	require.NotZero(t, page.Commits[0].Time)
	require.Equal(t, "first change", page.Commits[1].Subject)
	require.Equal(t, "why it\nwas made", page.Commits[1].Body)

	page, err = fb.GitLog(dir, 2, 2)
	require.NoError(t, err)
	require.False(t, page.More)
	require.Len(t, page.Commits, 1)
	require.Equal(t, "init", page.Commits[0].Subject)
	require.Empty(t, page.Commits[0].Parents)
}

func TestGitLogNoCommits(t *testing.T) {
	requireGit(t)
	dir := resolvedTempDir(t)
	runGit(t, dir, "init")

	page, err := userd.NewFileBrowser().GitLog(dir, 0, 0)
	require.NoError(t, err)
	require.True(t, page.IsRepo)
	require.Empty(t, page.Commits)
	require.False(t, page.More)
}

func TestGitBranchCommitsOnlyOnBranch(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	runGit(t, dir, "branch", "-M", "main")
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "1")
	gitCommitAll(t, dir, "on main")
	runGit(t, dir, "checkout", "-q", "-b", "feature")
	writeRepoFile(t, filepath.Join(dir, "b.txt"), "1")
	gitCommitAll(t, dir, "feature one")
	runGit(t, dir, "checkout", "-q", "main")
	writeRepoFile(t, filepath.Join(dir, "c.txt"), "1")
	gitCommitAll(t, dir, "main moves on")
	runGit(t, dir, "checkout", "-q", "feature")
	// Merging main in doesn't make main's commits the branch's own.
	runGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "merge", "-q", "--no-edit", "main")
	writeRepoFile(t, filepath.Join(dir, "b.txt"), "2")
	gitCommitAll(t, dir, "feature two")

	result, err := userd.NewFileBrowser().GitBranch(dir)
	require.NoError(t, err)
	require.Equal(t, "feature", result.Branch)
	require.Equal(t, gitOutput(t, dir, "rev-parse", "HEAD"), result.Head)
	require.Equal(t, "main", result.Base)
	require.Equal(t, gitOutput(t, dir, "rev-parse", "main"), result.BaseSHA)
	require.Equal(t, strings.Fields(gitOutput(t, dir, "rev-list", "main..HEAD")), result.Commits)
	require.Len(t, result.Commits, 3) // feature one, the merge, feature two
}

func TestGitBranchPrefersOriginDefault(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	runGit(t, dir, "branch", "-M", "main")
	runGit(t, dir, "update-ref", "refs/remotes/origin/develop", "HEAD")
	runGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	runGit(t, dir, "checkout", "-q", "-b", "feature")
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "1")
	gitCommitAll(t, dir, "feature")

	result, err := userd.NewFileBrowser().GitBranch(dir)
	require.NoError(t, err)
	require.Equal(t, "origin/develop", result.Base)
	require.Equal(t, []string{result.Head}, result.Commits)
}

func TestGitBranchNoCommits(t *testing.T) {
	requireGit(t)
	dir := resolvedTempDir(t)
	runGit(t, dir, "init", "-b", "trunk")

	result, err := userd.NewFileBrowser().GitBranch(dir)
	require.NoError(t, err)
	require.True(t, result.IsRepo)
	require.Equal(t, "trunk", result.Branch)
	require.Empty(t, result.Head)
	require.Empty(t, result.Commits)
}

func TestGitCommitFiles(t *testing.T) {
	requireGit(t)
	dir := resolvedTempDir(t)
	runGit(t, dir, "init")
	writeRepoFile(t, filepath.Join(dir, "keep.txt"), "v1")
	writeRepoFile(t, filepath.Join(dir, "gone.txt"), "x")
	writeRepoFile(t, filepath.Join(dir, "old.txt"), renameBody)
	gitCommitAll(t, dir, "root")
	root := gitOutput(t, dir, "rev-parse", "HEAD")

	writeRepoFile(t, filepath.Join(dir, "keep.txt"), "v2")
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	require.NoError(t, os.Rename(filepath.Join(dir, "old.txt"), filepath.Join(dir, "new.txt")))
	writeRepoFile(t, filepath.Join(dir, "added.txt"), "brand new")
	gitCommitAll(t, dir, "change")

	fb := userd.NewFileBrowser()
	result, err := fb.GitCommitFiles(context.Background(), dir, root[:8])
	require.NoError(t, err)
	require.Equal(t, root, result.SHA)
	require.ElementsMatch(t, []userd.GitCommitFile{
		{Path: filepath.Join(dir, "keep.txt"), Status: statusAdded},
		{Path: filepath.Join(dir, "gone.txt"), Status: statusAdded},
		{Path: filepath.Join(dir, "old.txt"), Status: statusAdded},
	}, result.Files)

	result, err = fb.GitCommitFiles(context.Background(), dir, "HEAD")
	require.NoError(t, err)
	require.ElementsMatch(t, []userd.GitCommitFile{
		{Path: filepath.Join(dir, "keep.txt"), Status: "modified"},
		{Path: filepath.Join(dir, "gone.txt"), Status: statusDeleted},
		{Path: filepath.Join(dir, "new.txt"), Status: statusRenamed, OldPath: filepath.Join(dir, "old.txt")},
		{Path: filepath.Join(dir, "added.txt"), Status: statusAdded},
	}, result.Files)

	_, err = fb.GitCommitFiles(context.Background(), dir, "nosuchrev")
	require.Error(t, err)
}

func TestGitShow(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	writeRepoFile(t, filepath.Join(dir, "sub", "f.txt"), "v1")
	writeRepoFile(t, filepath.Join(dir, "bin.dat"), "a\x00b")
	gitCommitAll(t, dir, "v1")
	first := gitOutput(t, dir, "rev-parse", "HEAD")
	writeRepoFile(t, filepath.Join(dir, "sub", "f.txt"), "v2")
	gitCommitAll(t, dir, "v2")
	require.NoError(t, os.Remove(filepath.Join(dir, "sub", "f.txt"))) // need not exist on disk

	fb := userd.NewFileBrowser()
	result, err := fb.GitShow(dir, "", filepath.Join(dir, "sub", "f.txt"))
	require.NoError(t, err)
	require.Equal(t, &userd.GitShowResult{IsRepo: true, Exists: true, Size: 2, Content: "v2"}, result)

	result, err = fb.GitShow(dir, first, "sub/f.txt")
	require.NoError(t, err)
	require.Equal(t, "v1", result.Content)

	result, err = fb.GitShow(dir, "HEAD", "bin.dat")
	require.NoError(t, err)
	require.True(t, result.Binary)
	require.Empty(t, result.Content)

	result, err = fb.GitShow(dir, "HEAD", "missing.txt")
	require.NoError(t, err)
	require.True(t, result.IsRepo)
	require.False(t, result.Exists)

	_, err = fb.GitShow(dir, "HEAD", "../outside.txt")
	require.Error(t, err)
}

func TestGitShowTooLarge(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	writeRepoFile(t, filepath.Join(dir, "big.txt"), strings.Repeat("x", 3<<20))
	gitCommitAll(t, dir, "big")

	result, err := userd.NewFileBrowser().GitShow(dir, "HEAD", "big.txt")
	require.NoError(t, err)
	require.True(t, result.Exists)
	require.True(t, result.TooLarge)
	require.Equal(t, int64(3<<20), result.Size)
	require.Empty(t, result.Content)
}

func TestGitShowNoCommits(t *testing.T) {
	requireGit(t)
	dir := resolvedTempDir(t)
	runGit(t, dir, "init")

	result, err := userd.NewFileBrowser().GitShow(dir, "HEAD", "a.txt")
	require.NoError(t, err)
	require.True(t, result.IsRepo)
	require.False(t, result.Exists)
}

const (
	filesApp      = "files"
	codeReviewApp = "code-review"
	textEditorApp = "text-editor"
)

// reviewArgs are the code-review app's git procedures' arguments.
type reviewArgs struct {
	Path  string `json:"path"`
	Limit int    `json:"limit,omitempty"`
	SHA   string `json:"sha,omitempty"`
	Rev   string `json:"rev,omitempty"`
	File  string `json:"file,omitempty"`
}

// The code-review app end to end: its procedures are only served while it's enabled, and
// an owner's encrypted calls reach them.
func TestCodeReviewApp(t *testing.T) {
	requireGit(t)
	dir := initGitRepo(t)
	runGit(t, dir, "branch", "-M", "main")
	runGit(t, dir, "checkout", "-q", "-b", "feature")
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "v1")
	gitCommitAll(t, dir, "add a")
	sha := gitOutput(t, dir, "rev-parse", "HEAD")
	writeRepoFile(t, filepath.Join(dir, "a.txt"), "v2")

	callee, caller := setupManager(t)
	d := disabledDeskconn(t.TempDir())
	require.NoError(t, d.Register(callee))
	reviewProcedures := []string{common.ProcedureGitLog, common.ProcedureGitBranch,
		common.ProcedureGitCommitFiles, common.ProcedureGitShow}
	for _, procedure := range reviewProcedures {
		require.ErrorContains(t, caller.Call(procedure).Send().Err, common.ErrNoSuchProcedure, procedure)
	}
	require.ErrorContains(t, d.SetFeatures(map[string]bool{codeReviewApp: true}), "requires files")
	require.NoError(t, d.SetFeatures(map[string]bool{"files": true, codeReviewApp: true}))

	var status userd.GitStatusResult
	require.NoError(t, appCall(caller, common.ProcedureGitStatus, reviewArgs{Path: dir}, &status))
	require.Equal(t, []userd.GitStatusEntry{{Path: filepath.Join(dir, "a.txt"), Status: "modified"}}, status.Entries)

	var log userd.GitLogResult
	require.NoError(t, appCall(caller, common.ProcedureGitLog, reviewArgs{Path: dir, Limit: 1}, &log))
	require.True(t, log.More)
	require.Len(t, log.Commits, 1)
	require.Equal(t, sha, log.Commits[0].SHA)
	require.Equal(t, "add a", log.Commits[0].Subject)

	var branch userd.GitBranchResult
	require.NoError(t, appCall(caller, common.ProcedureGitBranch, reviewArgs{Path: dir}, &branch))
	require.Equal(t, "feature", branch.Branch)
	require.Equal(t, "main", branch.Base)
	require.Equal(t, []string{sha}, branch.Commits)

	var files userd.GitCommitFilesResult
	require.NoError(t, appCall(caller, common.ProcedureGitCommitFiles, reviewArgs{Path: dir, SHA: sha}, &files))
	require.Equal(t, []userd.GitCommitFile{{Path: filepath.Join(dir, "a.txt"), Status: statusAdded}}, files.Files)

	var show userd.GitShowResult
	require.NoError(t, appCall(caller, common.ProcedureGitShow,
		reviewArgs{Path: dir, Rev: "HEAD", File: filepath.Join(dir, "a.txt")}, &show))
	require.Equal(t, "v1", show.Content)

	err := appCall(caller, common.ProcedureGitShow, reviewArgs{Path: dir, Rev: "nope", File: "a.txt"}, nil)
	require.ErrorContains(t, err, common.ErrInvalidArgument)

	// Turned off, its own procedures go, while the text editor keeps the ones they share.
	require.NoError(t, d.SetFeatures(map[string]bool{codeReviewApp: false, textEditorApp: true}))
	for _, procedure := range reviewProcedures {
		require.ErrorContains(t, caller.Call(procedure).Send().Err, common.ErrNoSuchProcedure, procedure)
	}
	require.NoError(t, appCall(caller, common.ProcedureGitStatus, reviewArgs{Path: dir}, &status))
}
