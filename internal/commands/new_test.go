package commands

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// A New that fails after making its branch keeps the branch, and the commits
// the branch gained in the meantime.
func TestFailedNewPreservesPendingBoardBinding(t *testing.T) {
	a := testApp(t, &standIn{})
	a.board = newBoardRuntime(board.Config{URL: "https://example.invalid"})
	defer a.board.Stop()
	if err := os.WriteFile(a.agents, []byte("Shell | zsh | | \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := gitRepo(t)
	r := records.New(a.stateFile(repo, "half-board"))
	r.SetString("status", "pending")
	r.SetString("name", "half-board")
	r.SetString("board_task_id", "msg_half")
	r.SetString("board_profile", "worker-1")
	r.SetString("board_claim_actor", "owned-claim")
	r.SetString("board_task_state", "claimed")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if st := a.createBranchWorkspace(repo, "half-board", "main", "", "", "", r); !st.Failed() {
		t.Fatal("New succeeded without a Rex tab")
	}
	current, ok := records.Read(r.File)
	if !ok || current.Str("board_task_id") != "msg_half" || current.Str("board_claim_actor") != "owned-claim" {
		t.Fatal("failed New discarded the Board task binding")
	}
}

func TestBoardSourceBranchSuppliesImplementationCommit(t *testing.T) {
	a := testApp(t, &standIn{})
	a.board = newBoardRuntime(board.Config{URL: "https://example.invalid"})
	defer a.board.Stop()
	if err := os.WriteFile(a.agents, []byte("Shell | zsh | | \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := gitRepo(t)
	dir := a.ws + "/implementation"
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "implement-change", dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("implementation worktree: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "implementation-only evidence").CombinedOutput(); err != nil {
		t.Fatalf("implementation commit: %v\n%s", err, out)
	}
	a.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		if len(args) > 0 && args[0] == "new" {
			return []byte(`{"session_id":"review-session","initial_windows":[{"window_id":"review-window"}]}`), true
		}
		return []byte(`{"sessions":[]}`), true
	}}
	a.board.config.Routes = []board.Route{{Channel: "work"}}
	a.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		return []byte(`{"id":"review","channel":"work","task":{"state":"claimed","owner":"local","for":"local+rex/review","epoch":1,"claim":{"actor":"local+rex/review","until":"2099-01-01T00:00:00Z"}}}`), nil
	}
	r := records.New(a.newWatcher().bindingFile("review"))
	r.SetString("board_thread", "review")
	r.SetString("board_channel", "work")
	r.SetString("board_identity", a.board.identity)
	r.SetString("board_profile", "rex/review")
	r.SetString("board_task_state", "claimed")
	r.SetString("board_claim_actor", "local+rex/review")
	r.SetInt("board_claim_epoch", 1)
	r.SetString("board_until", "2099-01-01T00:00:00Z")
	r.SetString("status", "pending")
	r.SetString("board_task_id", "review")
	r.SetString("board_source_branch", "implement-change")
	sha, _, ok := git.Head(dir)
	if !ok {
		t.Fatal("missing implementation")
	}
	r.SetString("board_source_commit", sha)
	if out, err := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "unrelated later change").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	healthy := a.rex
	a.rex = (&standIn{}).rex()
	if st := a.createBranchWorkspace(repo, "review-change", "main", "", "", "", r); !st.Failed() {
		t.Fatal("opened review without Rex")
	}
	r, ok = records.Read(r.File)
	if !ok || r.Str("board_review_created") != "review-change" {
		t.Fatal("lost retry identity")
	}
	a.rex = healthy
	if st := a.createBranchWorkspace(repo, "review-change", "main", "", "", "", r); st.Failed() {
		t.Fatal(st.Msg)
	}
	reviewDir := a.ws + "/" + a.repoKey(repo) + "/review-change"
	out, err := exec.Command("git", "-C", reviewDir, "log", "-1", "--format=%s").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "implementation-only evidence" {
		t.Fatalf("review based on %q, %v", strings.TrimSpace(string(out)), err)
	}
}

func TestFailedNewKeepsTheBranch(t *testing.T) {
	a := testApp(t, &standIn{})
	repo := gitRepo(t)
	if err := os.WriteFile(a.agents, []byte("Shell | zsh | | \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := a.ws + "/" + a.repoKey(repo) + "/half"
	// Rex refuses to open the tab. By then the branch has a commit of its own.
	a.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			out, err := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com",
				"commit", "-q", "--allow-empty", "-m", "two").CombinedOutput()
			if err != nil {
				t.Errorf("git commit: %v\n%s", err, out)
			}
		}
		return nil, false
	}}

	if st := a.openBranchWorkspace(repo, "half", "main", "", "", ""); !st.Failed() {
		t.Fatal("New succeeded without a tab")
	}
	if exists(dir) {
		t.Errorf("%s is left behind", dir)
	}
	if exists(a.stateFile(repo, "half")) {
		t.Error("the record is left behind")
	}
	out, err := exec.Command("git", "-C", repo, "log", "-1", "--format=%s", "half").CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || got != "two" {
		t.Errorf("branch half's latest commit = %q, %v; want \"two\"", got, err)
	}
}
