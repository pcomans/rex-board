package commands

import (
	"bufio"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
)

func TestArchiveClosedWorker(t *testing.T) {
	a := testApp(t, &standIn{})
	repo := gitRepo(t)
	r := workspace(t, a, repo, "archive-closed", "", "")
	r.SetString("board_thread", "msg_archive")
	r.SetString("board_task_id", "msg_archive")
	r.SetString("base", "main")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "archive-closed", r.Str("path"), "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("create worktree: %v\n%s", err, out)
	}
	if err := records.Update(r.File, func(r *records.Record) { r.SetString("status", "closed") }); err != nil {
		t.Fatal(err)
	}
	if st := a.Archive([]string{id(r), "--yes"}); st.Failed() {
		t.Fatal(st.Msg)
	}
	if got := status(t, r); got != "archived" || isDir(r.Str("path")) {
		t.Fatalf("archive closed = %s, folder=%v", got, isDir(r.Str("path")))
	}
}

// Delete uses a real dirty git worktree: no stand-in worktree or agent. The
// explicit local answer allows removal while preserving the task branch.
func TestDeleteRequiresConfirmationAndKeepsBranch(t *testing.T) {
	a := testApp(t, &standIn{})
	repo := gitRepo(t)
	r := workspace(t, a, repo, "delete-me", "", "")
	r.SetString("base", "main")
	r.SetString("board_thread", "msg_delete")
	r.SetString("board_task_id", "msg_delete")
	r.SetString("status", "closed")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "delete-me", r.Str("path"), "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("create worktree: %v\n%s", err, out)
	}
	if err := os.WriteFile(r.Str("path")+"/ignored-or-uncommitted", []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	original := r.Str("path")
	r.SetString("path", repo)
	if a.boundCheckout(r) {
		t.Fatal("accepted main repo as task worktree")
	}
	r.SetString("path", original)
	if err := os.Rename(original, original+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original+"-moved", original); err != nil {
		t.Fatal(err)
	}
	if a.boundCheckout(r) {
		t.Fatal("accepted symlinked worktree")
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original+"-moved", original); err != nil {
		t.Fatal(err)
	}
	a.in = bufio.NewReader(strings.NewReader("no\n"))
	if st := a.Delete([]string{id(r)}); st.Code == 0 || !isDir(r.Str("path")) {
		t.Fatalf("refusal: %+v dir=%v", st, isDir(r.Str("path")))
	}
	a.in = bufio.NewReader(changeDuringConfirmation{t, r})
	if st := a.Delete([]string{id(r)}); !st.Failed() || !isDir(original) {
		t.Fatal("changed cleanup binding accepted")
	}
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	file := original + "/ignored-or-uncommitted"
	a.in = bufio.NewReader(editWhileConfirming{t, file})
	if st := a.Delete([]string{id(r)}); !st.Failed() {
		t.Fatal("confirmed a stale checkout after contents changed")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "edit" {
		t.Fatal("lost later edit")
	}
	a.in = bufio.NewReader(strings.NewReader("delete\n"))
	if st := a.Delete([]string{id(r)}); st.Failed() {
		t.Fatal(st.Msg)
	}
	if isDir(r.Str("path")) {
		t.Fatal("confirmed worktree still exists")
	}
	if !git.HasBranch(repo, "delete-me") {
		t.Fatal("task branch was deleted")
	}
}

type changeDuringConfirmation struct {
	t *testing.T
	r *records.Record
}

func (c changeDuringConfirmation) Read(p []byte) (int, error) {
	if err := records.Update(c.r.File, func(r *records.Record) { r.SetString("board_thread", "different") }); err != nil {
		c.t.Fatal(err)
	}
	return copy(p, "delete\n"), nil
}

type editWhileConfirming struct {
	t    *testing.T
	file string
}

func (c editWhileConfirming) Read(p []byte) (int, error) {
	if err := os.WriteFile(c.file, []byte("edit"), 0600); err != nil {
		c.t.Fatal(err)
	}
	return copy(p, "delete\n"), nil
}

func TestCompletedWorkerPreservesBusyCheckout(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	r.SetString("status", "closed")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", r.Str("branch"), dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("worktree: %v %s", err, out)
	}
	p := exec.Command("sleep", "30")
	p.Dir = dir
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Process.Kill(); _ = p.Wait() }()
	if err := w.archiveCompletedWorker(r); err == nil || !isDir(dir) || status(t, r) != "closed" {
		t.Fatalf("busy checkout archived: %v", err)
	}
}
