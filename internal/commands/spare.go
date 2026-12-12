package commands

import (
	"os"
	"path/filepath"
	"time"

	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/lock"
	"github.com/pcomans/rex-board/internal/run"
)

// A fresh checkout of a big repo is slow (about 11s for 69k files). So each
// repo keeps one ready checkout, a "spare": a detached worktree at
// $REX_BOARD_HOME/.spares/<repo>. New moves the spare into place and switches
// it to a new branch on the latest origin/<base>, so git only rewrites the
// files that changed since the spare was made. A replacement spare is built
// in the background.

func (a *App) sparePath(repo string) string { return a.spares + "/" + a.repoKey(repo) }

func (a *App) spareReady(repo string) bool {
	sp := a.sparePath(repo)
	st, err := os.Stat(sp + "/.git")
	return err == nil && st.Mode().IsRegular() && git.HasCommit(sp)
}

// Spare builds the repo's spare if it's missing. Safe to call from several
// places at once.
func (a *App) Spare(args []string) Status {
	if len(args) == 0 {
		return Status{}
	}
	repo := args[0]
	sp := a.sparePath(repo)
	if !isDir(repo) || a.spareReady(repo) {
		return Status{}
	}
	if err := os.MkdirAll(a.spares, 0o755); err != nil {
		return failure(err)
	}
	l, ok, err := lock.Try(sp + ".lock")
	if err != nil {
		return failure(err)
	}
	if !ok {
		return Status{} // someone else is building it
	}
	defer l.Release()
	// Build in a temporary folder and move it into place when complete, so a
	// build that's interrupted is never mistaken for a ready checkout.
	tmp := sp + ".partial"
	if !git.PruneShown(repo) {
		return shown
	}
	if exists(tmp) && !git.RemoveWorktree(repo, tmp) {
		if err := os.RemoveAll(tmp); err != nil {
			return failure(err)
		}
	}
	if exists(sp) && !git.RemoveWorktree(repo, sp) {
		return refuse("can't remove the broken ready checkout %s", a.tilde(sp))
	}
	base, ok := git.DefaultBranch(repo)
	if !ok {
		return refuse("can't tell the default branch of %s", filepath.Base(repo))
	}
	if !git.Shown(repo, "-c", "checkout.workers=0", "worktree", "add", "--quiet", "--detach", tmp, "origin/"+base) ||
		!git.Shown(repo, "worktree", "move", tmp, sp) {
		return shown
	}
	return Status{}
}

// startSpare builds the spare in the background, surviving the popup closing.
func (a *App) startSpare(repo string) { run.Detach(a.self, "spare", repo) }

// removeSpare removes a repo's spare, once a build in progress is done. Its
// lock file stays: removing it could let two builds hold different locks.
func (a *App) removeSpare(repo string) Status {
	sp := a.sparePath(repo)
	if err := os.MkdirAll(a.spares, 0o755); err != nil {
		return failure(err)
	}
	l, ok, err := lock.Wait(sp+".lock", 120*time.Second)
	if err != nil {
		return failure(err)
	}
	if !ok {
		return refuse("the ready checkout of %s is still being built; try again", filepath.Base(repo))
	}
	defer l.Release()
	if exists(sp) && !git.RemoveWorktree(repo, sp) {
		return refuse("can't remove the ready checkout %s", a.tilde(sp))
	}
	if !git.Prune(repo) {
		return refuse("git worktree prune failed in %s", a.tilde(repo))
	}
	return Status{}
}

// placeWorktree puts a worktree for a branch at dir: it moves the repo's
// ready checkout there and switches it, else makes a fresh one. switchArgs
// go to `git switch`, addArgs to `git worktree add` (DIR stands for dir,
// else it goes first).
func (a *App) placeWorktree(repo, dir, label string, switchArgs, addArgs []string) Status {
	sp := a.sparePath(repo)
	if a.spareReady(repo) && git.MoveWorktree(repo, sp, dir) {
		info("Switching the ready checkout to " + label + "…")
		if git.Shown(dir, append([]string{"-c", "checkout.workers=0", "switch", "--quiet"}, switchArgs...)...) {
			return Status{}
		}
		warnf("rex-board: the ready checkout couldn't switch; making a fresh one")
		if !git.RemoveWorktree(repo, dir) {
			return shown
		}
	}
	info("Checking out a fresh copy (no ready checkout yet)…")
	add := []string{}
	hasDir := false
	for _, x := range addArgs {
		if x == "DIR" && !hasDir {
			x, hasDir = dir, true
		}
		add = append(add, x)
	}
	if !hasDir {
		add = append([]string{dir}, add...)
	}
	if !git.Shown(repo, append([]string{"-c", "checkout.workers=0", "worktree", "add", "--quiet"}, add...)...) {
		return refuse("git worktree add failed")
	}
	return Status{}
}
