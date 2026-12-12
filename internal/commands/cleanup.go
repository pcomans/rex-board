package commands

import (
	"errors"
	"fmt"
	"os"

	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// Delete is destructive cleanup of one task worktree. Board events can request
// the dialog, never supply --yes or bypass the local confirmation themselves.
func (a *App) Delete(args []string) Status {
	name, yes := "", false
	for _, arg := range args {
		switch arg {
		case "--yes":
			yes = true
		default:
			name = arg
		}
	}
	r, st := a.findWS(name)
	if st.Failed() {
		return st
	}
	if r.Str("board_thread") == "" {
		return refuse("not a Board workspace")
	}
	dir := r.Str("path")
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return failure(a.markDeleted(r))
	}
	work := git.Saved(a.git, dir, r.Str("base"))
	if work.State == git.Unknown || work.Op != "" {
		return refuse("can't safely delete '%s': git state is unknown or an operation is in progress", r.Str("name"))
	}
	if use := dirUse(dir); use != "idle" {
		return refuse("can't delete '%s': a process may still use it (check: %s)", r.Str("name"), use)
	}
	fmt.Printf("Delete worktree %s at %s?\n\n%s\n", r.Str("name"), dir, unsavedSummary(work))
	if work.Detached {
		fmt.Println("HEAD is detached; commits not on another branch may be lost.")
	}
	fmt.Println("Ignored files are deleted too. The task branch and Board history stay.")
	if !yes {
		fmt.Print("Type 'delete' to discard this checkout: ")
		answer, ok := a.readLine()
		if !ok || answer != "delete" {
			info("Not deleted.")
			if err := records.Update(r.File, func(r *records.Record) { r.SetString("board_cleanup_prompted", "true") }); err != nil {
				return failure(err)
			}
			return Status{Code: 1}
		}
	}
	if r.Str("status") == "active" {
		if !a.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
			return refuse("can't fence the managed tab; worktree left untouched")
		}
		if err := records.Update(r.File, func(r *records.Record) {
			r.SetString("status", "closed")
			r.SetString("board_running", "false")
			r.SetString("board_reserved", "false")
		}); err != nil {
			return failure(err)
		}
	}
	current, ok := records.Read(r.File)
	if !ok {
		return refuse("reread of cleanup binding failed")
	}
	r = current
	after := git.Saved(a.git, dir, r.Str("base"))
	if after.State == git.Unknown || after.Op != "" || unsavedSummary(work) != unsavedSummary(after) {
		return refuse("checkout changed while cleanup was confirmed; worktree left for another explicit check")
	}
	if use := dirUse(dir); use != "idle" {
		return refuse("a process entered the worktree while cleanup was confirmed (check: %s)", use)
	}
	if !git.RemoveWorktreeShown(r.Str("repo"), dir) {
		return refuse("git worktree remove failed; record and worktree were retained")
	}
	if !git.Prune(r.Str("repo")) {
		return refuse("worktree was removed, but git worktree prune failed")
	}
	if err := a.markDeleted(r); err != nil {
		return failure(err)
	}
	a.closeWorkspace(r.Str("session_id"), r.Str("window_id"))
	infof("Deleted worktree %s. Branch %s is kept.", r.Str("name"), r.Str("branch"))
	return Status{}
}

func (a *App) markDeleted(r *records.Record) error {
	return records.Update(r.File, func(r *records.Record) {
		r.SetString("status", "deleted")
		r.SetString("deleted_at", epoch.Now())
		r.SetNull("session_id")
		r.SetNull("window_id")
		r.SetString("board_running", "false")
		r.SetString("board_reserved", "false")
	})
}

// requestCleanup opens, but never focuses, a local confirmation dialog. A
// missing layer ID prevents minimization without reopening duplicates.
func (w *watcher) requestCleanup(r *records.Record) error {
	if r.Str("status") != "active" || r.Str("board_cleanup_prompted") == "true" {
		return nil
	}
	layer := rex.Shell(r.Str("window_id"), []float64{0.15, 0.15, 0.7, 0.6}, "⌫ Delete worktree?", r.Str("repo"), []string{w.self, "delete", id(r)})
	id, ok := w.rex.OpenLayer(r.Str("session_id"), layer)
	if !ok {
		return fmt.Errorf("couldn't open cleanup confirmation")
	}
	if id != "" {
		_ = w.rex.Minimize(r.Str("session_id"), id)
	}
	return records.Update(r.File, func(r *records.Record) { r.SetString("board_cleanup_prompted", "true") })
}
