package commands

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// A New that fails after making its branch keeps the branch, and the commits
// the branch gained in the meantime.
func TestFailedNewPreservesPendingBoardBinding(t *testing.T) {
	a := testApp(t, &standIn{})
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
	if st := a.openBranchWorkspace(repo, "half-board", "main", "", "", ""); !st.Failed() {
		t.Fatal("New succeeded without a Rex tab")
	}
	current, ok := records.Read(r.File)
	if !ok || current.Str("board_task_id") != "msg_half" || current.Str("board_claim_actor") != "owned-claim" {
		t.Fatal("failed New discarded the Board task binding")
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
