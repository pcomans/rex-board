package commands

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/pcomans/rex-board/internal/board"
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
	if !a.boundCheckout(r) {
		return refuse("cannot verify the task worktree and branch; nothing deleted")
	}
	dir := r.Str("path")
	work := git.Saved(a.git, dir, r.Str("base"))
	if work.State == git.Unknown || work.Detached || work.Op != "" {
		return refuse("can't safely delete '%s': git state is unknown or an operation is in progress", r.Str("name"))
	}
	if use := dirUse(dir); use != "idle" {
		return refuse("can't delete '%s': a process may still use it (check: %s)", r.Str("name"), use)
	}
	before, err := checkoutDigest(dir)
	if err != nil {
		return refuse("cannot verify checkout contents: %v", err)
	}
	fmt.Printf("Delete worktree %s at %s?\n\n%s\n", r.Str("name"), dir, unsavedSummary(work))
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
	if r.Str("board_cleanup") == "delete" && !a.cleanupStillRequested(r) {
		return refuse("cannot verify a current Board deletion request; worktree left untouched")
	}
	current, ok := records.Read(r.File)
	if !ok || !a.boundCheckout(current) {
		return refuse("cannot revalidate the task worktree")
	}
	for _, field := range []string{"path", "repo", "name", "branch", "board_thread", "board_task_id", "board_cleanup", "session_id", "window_id", "status"} {
		if current.Str(field) != r.Str(field) {
			return refuse("cleanup binding changed during confirmation")
		}
	}
	after := git.Saved(a.git, dir, r.Str("base"))
	if after.State == git.Unknown || after.Detached || after.Op != "" || unsavedSummary(work) != unsavedSummary(after) {
		return refuse("checkout changed while cleanup was confirmed; worktree left for another explicit check")
	}
	if use := dirUse(dir); use != "idle" {
		return refuse("a process entered the worktree while cleanup was confirmed (check: %s)", use)
	}
	if now, err := checkoutDigest(dir); err != nil || now != before {
		return refuse("checkout contents changed or became unreadable during confirmation; nothing deleted")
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
	if !git.RemoveWorktreeShown(r.Str("repo"), dir) {
		return refuse("git worktree remove failed; record and worktree were retained")
	}
	if !git.Prune(r.Str("repo")) {
		return refuse("worktree was removed, but git worktree prune failed")
	}
	if err := a.markDeleted(r); err != nil {
		return failure(err)
	}
	infof("Deleted worktree %s. Branch %s is kept.", r.Str("name"), r.Str("branch"))
	return Status{}
}

// A porcelain status line can stay the same across edits. Include the
// index, HEAD, untracked and ignored files in the destructive confirmation.
// This walk runs only for an explicit delete, never in the watcher.
func checkoutDigest(dir string) ([sha256.Size]byte, error) {
	h := sha256.New()
	index, err := git.IndexDigest(dir)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	h.Write(index[:])
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %d ", path, info.Mode())
		switch {
		case entry.IsDir():
			return nil
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			fmt.Fprintf(h, "%q", target)
			return err
		case info.Mode().IsRegular():
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			fmt.Fprintf(h, "%d:", info.Size())
			n, err := io.Copy(h, f)
			if err == nil && n != info.Size() {
				return fmt.Errorf("file changed while reading %s", path)
			}
			return err
		default:
			return fmt.Errorf("cannot verify special file %s", path)
		}
	})
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, err
}

func (a *App) boundCheckout(r *records.Record) bool {
	repo, name, dir := r.Str("repo"), r.Str("name"), r.Str("path")
	if r.Str("board_thread") == "" || r.Str("board_role") == "lead" || repo == "" || name == "" || name == "." || name == ".." || filepath.Base(name) != name || dir != filepath.Join(a.ws, a.repoKey(repo), name) {
		return false
	}
	root, err := filepath.EvalSymlinks(a.ws)
	if err != nil {
		return false
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil || actual != filepath.Join(root, a.repoKey(repo), name) || r.Str("branch") == "" || git.Holder(repo, r.Str("branch")) != actual {
		return false
	}
	owner, ok := git.RepoOf(actual)
	return ok && owner == repo && git.CurrentBranch(actual) == r.Str("branch")
}

func (a *App) cleanupStillRequested(r *records.Record) bool {
	cfg, ok, err := board.LoadConfig(a.boardConfigPath())
	if err != nil || !ok || r.Str("board_identity") != boardIdentity(cfg) || r.Str("board_task_id") == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	task, err := board.NewClient(cfg).Task(ctx, r.Str("board_task_id"))
	_, routed := cfg.RouteFor(task.Message.Channel)
	return err == nil && routed && task.Message.Channel == r.Str("board_channel") && !task.Message.Deleted && task.Label("cleanup") == "delete"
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
