package commands

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func testBoardWatcher(t *testing.T, s *standIn, max int) (*watcher, *records.Record) {
	t.Helper()
	a := testApp(t, s)
	running := workspace(t, a, gitRepo(t), "running", "s9", "w9")
	running.SetString("board_thread", "msg_running")
	running.SetString("board_task_id", "msg_running")
	running.SetString("board_role", "worker")
	running.SetString("board_profile", "worker-1")
	running.SetString("board_task_state", "claimed")
	running.SetString("board_claim_actor", "claim-before-test")
	running.SetString("board_running", "true")
	if err := running.Write(); err != nil {
		t.Fatal(err)
	}
	if _, st := a.addRepo(running.Str("repo")); st.Failed() {
		t.Fatal(st.Msg)
	}
	cfg := board.Config{URL: "https://example.invalid/api/board", MaxActive: max, LeaseSeconds: 300, RenewSeconds: 100, DefaultRepo: running.Str("repo"),
		Routes: []board.Route{{Channel: "work", Role: "worker", Repo: running.Str("repo")}}}
	a.board = newBoardRuntime(cfg)
	a.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "tasks" && args[1] == "work" {
			return []byte(`{"tasks":[],"cursor":"done"}`), nil
		}
		t.Fatalf("unexpected Board call with no free dispatch: %v", args)
		return nil, nil
	}
	return a.newWatcher(), running
}

func TestActiveTurnLimitDoesNotClaimAnotherTask(t *testing.T) {
	s := &standIn{}
	w, _ := testBoardWatcher(t, s, 1)
	var task board.TaskView
	task.Message.ID = "msg_next"
	task.Message.Channel = "work"
	task.Message.Text = "next task"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "ready"}
	task.Task.State = "ready"
	if err := w.processWorkerTask(task); err != nil {
		t.Fatal(err)
	}
	r := w.bindingByThread("msg_next")
	if r == nil {
		t.Fatalf("no next binding; files=%v log=%s", records.All(w.state), logText(w.App))
	}
	if r.Str("status") != "pending" || r.Str("board_claim_actor") != "" {
		t.Errorf("next task binding = %+v", r)
	}
}

// Losing a claim fences the real managed tab before any worker can touch its
// worktree again. Its folder and record remain available for an in-place reopen.
func TestClaimLossFencesWorker(t *testing.T) {
	s := &standIn{answers: map[string]string{
		ls:                       `{"sessions":[{"session_id":"s9","label":"work"}]}`,
		"window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`,
		"window close -s s9 w9":  "",
	}}
	w, r := testBoardWatcher(t, s, 1)
	var task board.TaskView
	task.Message.ID = r.Str("board_task_id")
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"board.task": "claimed"}
	task.Task.State = "claimed"
	task.Task.Claim = &board.Claim{Actor: "another-claim"}
	if err := w.processWorkerTask(task); err != nil {
		t.Fatal(err)
	}
	current, _ := records.Read(r.File)
	if current.Str("status") != "closed" || current.Str("board_running") != "false" || current.Str("board_claim_actor") != "" {
		t.Errorf("fenced: status=%s running=%s actor=%s", current.Str("status"), current.Str("board_running"), current.Str("board_claim_actor"))
	}
}

func TestPostedReplyUsesRootAndSkipsItsOwnAgent(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	var e board.Event
	e.Type = "message.posted"
	e.Payload.Re = r.Str("board_thread")
	e.Payload.By.Profile = "worker-1"
	e.Message = &board.Message{ID: "msg_reply", Channel: "work"}
	if err := w.processBoardMessage("work", e); err != nil {
		t.Fatal(err)
	}
	for _, f := range records.All(w.state) {
		current, _ := records.Read(f)
		if strings.Contains(current.Str("board_thread"), "msg_reply") {
			t.Fatal("reply ID became a separate conversation")
		}
	}
}

func TestCleanupRequestOverridesTaskStateIcon(t *testing.T) {
	_, r := testBoardWatcher(t, &standIn{}, 1)
	r.SetString("board_cleanup", "delete")
	if got := workspaceMark(r); got != board.CleanupMark {
		t.Fatalf("cleanup marker = %s", got)
	}
	r.SetString("board_cleanup", "")
	if got := workspaceMark(r); got != "▶" {
		t.Fatalf("restored task marker = %s", got)
	}
}

func TestClaimThenOpenKeepsIdentity(t *testing.T) {
	s := &standIn{}
	w, _ := testBoardWatcher(t, s, 1)
	running := w.bindingByThread("msg_running")
	running.SetString("board_running", "false")
	if err := running.Write(); err != nil {
		t.Fatal(err)
	}
	w.board.client.Run = func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte(`{"task":{"id":"msg_open","channel":"work","labels":{"board.task":"claimed"},"task":{"state":"claimed","claim":{"actor":"owned-actor"}}},"claim":{"actor":"owned-actor"}}`), nil
	}
	w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		if len(args) > 0 && args[0] == "new" {
			return []byte(`{"session_id":"s-open","initial_windows":[{"window_id":"w-open"}]}`), true
		}
		return []byte(`{"sessions":[]}`), true
	}}
	var task board.TaskView
	task.Message.ID = "msg_open"
	task.Message.Channel = "work"
	task.Message.Text = "open task"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "ready"}
	task.Task.State = "ready"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	current := w.bindingByThread("msg_open")
	if current == nil || current.Str("board_claim_actor") != "owned-actor" || current.Str("status") != "active" || current.Str("session_id") != "s-open" {
		t.Fatal("claim identity was lost while opening the task")
	}
}

func TestFailedEventBlocksLaterCursorUntilReplay(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	w.board.failEvent("work", "cursor-one")
	if w.board.eventBlocked("work", "cursor-one") {
		t.Fatal("event should be allowed to replay itself")
	}
	if !w.board.eventBlocked("work", "cursor-later") {
		t.Fatal("later event skipped a failed cursor")
	}
	w.board.clearFailure("work", "cursor-one")
	if w.board.eventBlocked("work", "cursor-later") {
		t.Fatal("successful replay left the channel poisoned")
	}
}

func TestMessageToBlockedWorkerDoesNotResumeIt(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	r.SetString("status", "closed")
	r.SetString("board_task_state", "blocked")
	r.SetString("board_claim_actor", "")
	r.SetString("current", "kept")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	id := r.Str("board_task_id")
	w.board.client.Run = func(_ context.Context, _ ...string) ([]byte, error) {
		return []byte(`{"message":{"id":"` + id + `","channel":"work","labels":{"board.task":"blocked"},"task":{"state":"blocked","claim":null}}}`), nil
	}
	var e board.Event
	e.Type = "message.posted"
	e.Payload.Re = id
	e.Payload.By.Profile = "person"
	e.Message = &board.Message{ID: "msg_reply", Channel: "work"}
	if err := w.processBoardMessage("work", e); err != nil {
		t.Fatal(err)
	}
	current, _ := records.Read(r.File)
	if current.Str("status") != "closed" || current.Str("board_pending_notice") != "true" {
		t.Fatalf("blocked worker changed incorrectly: status=%s notice=%s", current.Str("status"), current.Str("board_pending_notice"))
	}
}

func TestCompletedActiveWorkerArchives(t *testing.T) {
	s := &standIn{answers: map[string]string{
		ls:                       `{"sessions":[{"session_id":"s9","label":"work"}]}`,
		"window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`,
		"window close -s s9 w9":  "",
	}}
	w, r := testBoardWatcher(t, s, 1)
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", "running", r.Str("path"), "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("create worktree: %v\n%s", err, out)
	}
	var task board.TaskView
	task.Message.ID = r.Str("board_task_id")
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "completed"}
	task.Task.State = "completed"
	if err := w.processBoardTask(task); err != nil {
		t.Fatalf("completion event: %v; log=%s", err, logText(w.App))
	}
	if got := status(t, r); got != "archived" {
		t.Fatalf("completed worker is %s; log=%s", got, logText(w.App))
	}
}

func TestCompletedReplayIsNoop(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	r.SetString("status", "archived")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	var task board.TaskView
	task.Message.ID = r.Str("board_task_id")
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "completed"}
	task.Task.State = "completed"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
}

func TestBlockedChildMarksParentPending(t *testing.T) {
	w, child := testBoardWatcher(t, &standIn{}, 2)
	child.SetString("status", "closed") // already fenced, so no more local edits
	child.SetString("board_parent", "msg_parent")
	if err := child.Write(); err != nil {
		t.Fatal(err)
	}
	parent := workspace(t, w.App, gitRepo(t), "parent", "s-parent", "w-parent")
	parent.SetString("board_thread", "msg_parent")
	parent.SetString("board_task_id", "msg_parent")
	parent.SetString("board_role", "lead")
	parent.SetString("board_running", "true")
	if err := parent.Write(); err != nil {
		t.Fatal(err)
	}
	var task board.TaskView
	task.Message.ID = child.Str("board_task_id")
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"role": "worker", "parent": "msg_parent", "board.task": "blocked"}
	task.Task.State = "blocked"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	current, _ := records.Read(parent.File)
	if current.Str("board_pending_notice") != "true" {
		t.Fatal("blocked child did not notify the responsible Lead")
	}
}

func TestBoardCursorIsDurableAndOpaque(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	if err := w.board.checkpoint(w.App, "work", "cursor.with opaque/characters"); err != nil {
		t.Fatal(err)
	}
	if got := w.board.SnapshotCursor(w.App, "work"); got != "cursor.with opaque/characters" {
		t.Errorf("cursor = %q", got)
	}
	if _, err := os.Stat(w.state + "/board"); err != nil {
		t.Fatal(err)
	}
}
