// Package git runs the git commands rex-board needs on repos and workspace
// folders.
package git

import (
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/run"
)

// IndexDigest includes staged content that may differ from both HEAD and
// the files on disk. Reading the index through git avoids its stat cache.
func IndexDigest(dir string) ([sha256.Size]byte, error) {
	h := sha256.New()
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"ls-files", "--stage", "-z"}} {
		c := cmd(dir, args)
		c.Stdout = h
		if err := c.Run(); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func cmd(dir string, a []string) *exec.Cmd {
	return exec.Command("git", append([]string{"-C", dir}, a...)...)
}

// output runs git in dir and returns its stdout, trimmed; stderr is discarded.
func output(dir string, a ...string) (string, bool) {
	out, ok := run.Output(cmd(dir, a))
	return run.Trim(out), ok
}

// outputShowingErrors is output with git's errors shown.
func outputShowingErrors(dir string, a ...string) (string, bool) {
	c := cmd(dir, a)
	c.Stderr = os.Stderr
	out, ok := run.Output(c)
	return run.Trim(out), ok
}

func quiet(dir string, a ...string) bool { _, ok := run.Output(cmd(dir, a)); return ok }

// Shown runs git in dir on our stdout and stderr.
func Shown(dir string, a ...string) bool { return run.Shown(cmd(dir, a)) }

// RepoOf is the main checkout of the repo containing dir.
func RepoOf(dir string) (string, bool) {
	common, ok := output(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok {
		return "", false
	}
	return filepath.Dir(common), true
}

// HasOrigin is true if the repo has a remote named origin.
func HasOrigin(repo string) bool { return quiet(repo, "remote", "get-url", "origin") }

// OriginURL is origin's URL as configured, before url rewrites.
func OriginURL(repo string) (string, bool) {
	return output(repo, "config", "--get", "remote.origin.url")
}

// ValidBranchName is true if name can be a branch.
func ValidBranchName(name string) bool {
	_, ok := run.Output(exec.Command("git", "check-ref-format", "--branch", name))
	return ok
}

// BranchTip resolves a local branch without consulting a remote or a tag.
func BranchTip(repo, branch string) (string, bool) {
	return output(repo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
}

// HasBranch is true if the repo has the local branch.
func HasBranch(repo, branch string) bool {
	return quiet(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
}

// Branches lists the repo's local branches. ok is false if git can't.
func Branches(repo string) (map[string]bool, bool) {
	out, ok := output(repo, "for-each-ref", "--format=%(refname)", "refs/heads/")
	if !ok {
		return nil, false
	}
	have := map[string]bool{}
	for _, ref := range strings.Split(out, "\n") {
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			have[b] = true
		}
	}
	return have, true
}

// OnOrigin is true if origin has the branch.
func OnOrigin(repo, branch string) bool {
	return quiet(repo, "ls-remote", "--exit-code", "--heads", "origin", branch)
}

// DefaultBranch is origin's default branch.
func DefaultBranch(repo string) (string, bool) {
	ref, ok := output(repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if ok {
		return strings.TrimPrefix(ref, "origin/"), true
	}
	if quiet(repo, "remote", "set-head", "origin", "--auto") {
		if ref, ok := output(repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); ok {
			return strings.TrimPrefix(ref, "origin/"), true
		}
	}
	for _, b := range []string{"main", "master"} {
		if quiet(repo, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+b) {
			return b, true
		}
	}
	return "", false
}

// FetchBranch fetches one branch from origin, showing git's errors.
func FetchBranch(repo, branch string) bool {
	return Shown(repo, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
}

// FetchBase fetches only the base branch. It retries, because another tool
// fetching the same repo at the same moment makes git fail with "cannot lock
// ref". On failure it returns git's last error.
func FetchBase(repo, base string) (string, bool) {
	const tries = 3
	var errText string
	for try := 1; ; try++ {
		out, err := cmd(repo, []string{"fetch", "--quiet", "origin", "+refs/heads/" + base + ":refs/remotes/origin/" + base}).CombinedOutput()
		if err == nil {
			return "", true
		}
		errText = strings.TrimRight(string(out), "\n")
		if try == tries {
			return errText, false
		}
		time.Sleep(time.Duration(try) * time.Second)
	}
}

// CurrentBranch is the branch a workspace's folder is on now: "" for a
// detached HEAD or a missing folder. Agents often switch or rename the
// branch, so this, not the name given at New, is what Archive keeps and
// Restore checks out.
func CurrentBranch(dir string) string {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ""
	}
	b, _ := output(dir, "branch", "--show-current")
	return b
}

// Head is the commit a folder is at and the branch it's on ("" when
// detached), in one call. ok is false for a missing folder, or one with no
// commit yet.
func Head(dir string) (commit, branch string, ok bool) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", "", false
	}
	out, ok := output(dir, "rev-parse", "HEAD", "--abbrev-ref", "HEAD")
	commit, branch, two := strings.Cut(out, "\n")
	if !ok || !two {
		return "", "", false
	}
	if branch == "HEAD" {
		branch = ""
	}
	return commit, branch, true
}

// LastCommit is when the folder's last commit was made, in epoch seconds.
func LastCommit(dir string) (int64, bool) {
	out, ok := output(dir, "log", "-1", "--format=%ct")
	if !ok {
		return 0, false
	}
	t, err := strconv.ParseInt(out, 10, 64)
	return t, err == nil
}

// Changed lists the folder's changed and new files (not ignored ones).
func Changed(dir string) ([]string, bool) {
	out, ok := run.Output(cmd(dir, []string{"ls-files", "-z", "-m", "-o", "--exclude-standard"}))
	if !ok {
		return nil, false
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, true
}

// AnyUnignored says whether any of paths, relative to dir, is a file git
// doesn't ignore. ok is false if git couldn't tell.
func AnyUnignored(dir string, paths []string) (any, ok bool) {
	c := cmd(dir, []string{"check-ignore", "-z", "--stdin"})
	c.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
	out, err := c.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return true, true // git ignores none of them
	}
	if err != nil {
		return false, false
	}
	return strings.Count(string(out), "\x00") < len(paths), true
}

// A State says whether deleting a folder would lose work.
type State string

const (
	Clean   State = "clean"
	Unsaved State = "unsaved"
	Unknown State = "unknown" // git failed, so it can't tell
)

// Work is what deleting a folder would lose.
type Work struct {
	State    State
	Op       string   // the operation in progress (rebase, merge, cherry-pick, revert), "" for none
	Detached bool     // HEAD isn't on a branch
	Changes  []string // uncommitted changes, as git status --porcelain lists them
	Unpushed int      // commits not on the upstream, or not on origin/<base> if there's none
	Upstream bool     // the branch has an upstream
}

// Saved says what deleting dir would lose. An operation in progress and a
// detached HEAD count, and end the check: the folder holds the only record
// of either. So do uncommitted changes and unpushed commits. Commits on a
// branch with no upstream count against origin/<base>; when that's missing,
// there's nothing to compare against, so it's Unknown. g is the git to run
// ($REX_BOARD_GIT in tests).
func Saved(g, dir, base string) Work {
	unknown := Work{State: Unknown}
	op, ok := InProgress(g, dir)
	if !ok {
		return unknown
	}
	if op != "" {
		return Work{State: Unsaved, Op: op}
	}
	branch, ok := run.Output(exec.Command(g, "-C", dir, "branch", "--show-current"))
	if !ok {
		return unknown
	}
	if run.Trim(branch) == "" {
		return Work{State: Unsaved, Detached: true}
	}
	status, ok := run.Output(exec.Command(g, "-C", dir, "status", "--porcelain"))
	if !ok {
		return unknown
	}
	var w Work
	for _, l := range strings.Split(run.Trim(status), "\n") {
		if l != "" {
			w.Changes = append(w.Changes, l)
		}
	}
	_, w.Upstream = run.Output(exec.Command(g, "-C", dir, "rev-parse", "--quiet", "--verify", "@{u}"))
	rng := "origin/" + base + "..HEAD"
	if w.Upstream {
		rng = "@{u}..HEAD"
	}
	out, ok := run.Output(exec.Command(g, "-C", dir, "rev-list", "--count", rng))
	if !ok {
		return unknown
	}
	n, err := strconv.Atoi(run.Trim(out))
	if err != nil || n < 0 {
		return unknown
	}
	w.Unpushed = n
	w.State = Clean
	if len(w.Changes) > 0 || n > 0 {
		w.State = Unsaved
	}
	return w
}

// InProgress is the operation a folder is in the middle of (rebase, merge,
// cherry-pick, revert), or "". ok is false if git can't tell. g is the git to
// run.
func InProgress(g, dir string) (op string, ok bool) {
	markers := [][2]string{{"rebase-merge", "rebase"}, {"rebase-apply", "rebase"}, {"MERGE_HEAD", "merge"},
		{"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"}}
	args := []string{"-C", dir, "rev-parse", "--path-format=absolute"}
	for _, m := range markers {
		args = append(args, "--git-path", m[0])
	}
	out, ok := run.Output(exec.Command(g, args...))
	paths := strings.Split(run.Trim(out), "\n")
	if !ok || len(paths) != len(markers) {
		return "", false
	}
	for i, m := range markers {
		if _, err := os.Stat(paths[i]); err == nil {
			return m[1], true
		}
	}
	return "", true
}

// CommitAll commits every change in dir, without hooks, and returns the
// commit's short id. git's output is shown.
func CommitAll(dir, message string) (string, bool) {
	if !Shown(dir, "add", "-A") || !Shown(dir, "commit", "--quiet", "--no-verify", "-m", message) {
		return "", false
	}
	return outputShowingErrors(dir, "rev-parse", "--short", "HEAD")
}

// HasChanges is true if dir has uncommitted changes. ok is false if git
// can't tell; its errors are shown.
func HasChanges(dir string) (changes, ok bool) {
	out, ok := outputShowingErrors(dir, "status", "--porcelain")
	return out != "", ok
}

// RemoveWorktree removes a worktree, unsaved changes and all.
func RemoveWorktree(repo, dir string) bool { return quiet(repo, "worktree", "remove", "--force", dir) }

// RemoveWorktreeShown is RemoveWorktree with git's output shown.
func RemoveWorktreeShown(repo, dir string) bool {
	return Shown(repo, "worktree", "remove", "--force", dir)
}

// Prune forgets worktrees whose folders are gone.
func Prune(repo string) bool { return quiet(repo, "worktree", "prune") }

// PruneShown is Prune with git's output shown.
func PruneShown(repo string) bool { return Shown(repo, "worktree", "prune") }

// MoveWorktree moves a worktree's folder.
func MoveWorktree(repo, from, to string) bool { return quiet(repo, "worktree", "move", from, to) }

// HasCommit is true if the folder has a commit checked out.
func HasCommit(dir string) bool { return quiet(dir, "rev-parse", "--quiet", "--verify", "HEAD") }

// Holder is the folder of the worktree that has the branch checked out.
func Holder(repo, branch string) string {
	out, _ := output(repo, "worktree", "list", "--porcelain")
	w := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "worktree ") {
			w = l[len("worktree "):]
		}
		if l == "branch refs/heads/"+branch {
			return w
		}
	}
	return ""
}

// IsWorktree is true if the repo lists a worktree at dir.
func IsWorktree(repo, dir string) bool {
	out, _ := output(repo, "worktree", "list", "--porcelain")
	for _, l := range strings.Split(out, "\n") {
		if l == "worktree "+dir {
			return true
		}
	}
	return false
}
