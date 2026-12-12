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
	a.in = bufio.NewReader(strings.NewReader("no\n"))
	if st := a.Delete([]string{id(r)}); st.Code == 0 || !isDir(r.Str("path")) {
		t.Fatalf("refusal: %+v dir=%v", st, isDir(r.Str("path")))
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
