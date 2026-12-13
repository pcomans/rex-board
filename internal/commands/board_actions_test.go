package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func testBoardWatcher(t *testing.T, s *standIn, max int) (*watcher, *records.Record) {
	t.Helper()
	a := testApp(t, s)
	repo := gitRepo(t)
	cfg := board.Config{URL: "https://example.invalid/api/board", MaxActive: max, LeaseSeconds: 300, RenewSeconds: 100, DefaultRepo: repo,
		Routes: []board.Route{{Channel: "work", Repo: repo}}}
	a.board = newBoardRuntime(cfg)
	w := a.newWatcher()
	running := workspaceAt(t, a, repo, "running", "s9", "w9", w.bindingFile("msg_running"))
	running.SetString("board_identity", w.board.identity)
	running.SetString("board_channel", "work")
	running.SetString("board_thread", "msg_running")
	running.SetString("board_task_id", "msg_running")
	running.SetString("board_role", "worker")
	running.SetString("board_profile", "worker-1")
	running.SetString("board_task_state", "claimed")
	running.SetString("board_claim_actor", "claim-before-test")
	running.SetInt("board_claim_epoch", 1)
	running.SetString("board_until", "2099-01-01T00:00:00Z")
	running.SetString("board_running", "true")
	if err := running.Write(); err != nil {
		t.Fatal(err)
	}
	if _, st := a.addRepo(running.Str("repo")); st.Failed() {
		t.Fatal(st.Msg)
	}
	a.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "whoami" {
			return []byte(`{"actor":"local+rex/new"}`), nil
		}
		if len(args) >= 2 && args[0] == "read" && args[1] == "msg_running" {
			return []byte(`{"message":{"id":"msg_running","channel":"work","task":{"state":"claimed","epoch":1,"claim":{"actor":"claim-before-test","until":"2099-01-01T00:00:00Z"}}}}`), nil
		}
		if len(args) >= 2 && args[0] == "tasks" && args[1] == "work" {
			return []byte(`{"tasks":[],"cursor":"done"}`), nil
		}
		t.Fatalf("unexpected Board call with no free dispatch: %v", args)
		return nil, nil
	}
	return w, running
}

func TestActiveTurnLimitDoesNotClaimAnotherTask(t *testing.T) {
	s := &standIn{}
	w, _ := testBoardWatcher(t, s, 1)
	var task board.TaskView
	task.Message.ID = "msg_next"
	task.Message.Channel = "work"
	task.Message.Text = "next task"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "ready"}
	task.Task.Owner = "local"
	task.Task.For = "local+rex/new"
	task.Task.State = "ready"
	if err := w.processWorkerTask(task); err != nil {
		t.Fatal(err)
	}
	r := w.testBinding(t, "msg_next")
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
	e.Payload.By.Actor = r.Str("board_claim_actor")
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
	running := w.testBinding(t, "msg_running")
	running.SetString("board_running", "false")
	running.SetString("board_claim_actor", "")
	if err := running.Write(); err != nil {
		t.Fatal(err)
	}
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "whoami" {
			return []byte(`{"actor":"local+rex/new"}`), nil
		}
		if args[0] == "read" {
			return []byte(`{"message":{"id":"msg_open","channel":"work","task":{"owner":"local","for":"local+rex/new","state":"claimed","epoch":1,"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}}}`), nil
		}
		return []byte(`{"task":{"id":"msg_open","channel":"work","labels":{"board.task":"claimed"},"task":{"owner":"local","for":"local+rex/new","state":"claimed","epoch":1,"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}},"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}`), nil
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
	task.Message.Text = "Implement API/root under /var/folders/9r/.../repo and create an empty commit"
	task.Message.Labels = map[string]string{"role": "worker", "board.task": "ready"}
	task.Task.Owner = "local"
	task.Task.For = "local+rex/new"
	task.Task.State = "ready"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	current := w.testBinding(t, "msg_open")
	if current == nil {
		t.Fatal("missing worker binding")
	}
	if strings.ContainsAny(current.Str("branch"), "/._") || strings.ContainsAny(current.Str("name"), "/._") {
		t.Fatalf("path-like task text was not normalized: %+v", current)
	}
	if current.Str("board_claim_actor") != "local+rex/new" || current.Str("status") != "active" || current.Str("session_id") != "s-open" {
		t.Fatal("claim identity was lost while opening the task")
	}
}

func TestFailedEventBlocksOnlyItsOwnTail(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	ctx, cancel := context.WithCancel(w.board.ctx)
	defer cancel()
	old := &boardTail{cancel: cancel}
	event := board.Event{Type: "task.claimed", Cursor: "failed"}
	event.Payload.ID = r.Str("board_thread")
	w.board.client.Run = func(context.Context, ...string) ([]byte, error) { return nil, context.DeadlineExceeded }
	w.handleBoard(boardInput{channel: "work", tail: old, event: event})
	if ctx.Err() == nil {
		t.Fatal("failed tail still running")
	}
	later := board.Event{Type: "unrelated", Cursor: "later"}
	w.handleBoard(boardInput{channel: "work", tail: old, event: later})
	if w.board.SnapshotCursor(w.App, "work") != "" {
		t.Fatal("skipped failed event")
	}
	_, stop := context.WithCancel(w.board.ctx)
	defer stop()
	fresh := &boardTail{cancel: stop}
	w.handleBoard(boardInput{channel: "work", tail: fresh, event: board.Event{Type: "unrelated", Cursor: "replayed"}})
	w.handleBoard(boardInput{channel: "work", tail: old, event: later})
	if w.board.SnapshotCursor(w.App, "work") != "replayed" {
		t.Fatal("old failure poisoned replacement or stale event advanced cursor")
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

func TestStaleTerminalChildDoesNotReviveAnUnknownParent(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	var task board.TaskView
	task.Message.ID = "msg_old_child"
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"parent": "msg_old_parent"}
	task.Task.State = "completed"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	if w.testBinding(t, "msg_old_parent") != nil {
		t.Fatal("stale child created a parent Lead without an existing binding")
	}
}

func TestLongWorkerTitleUsesBoundedOpaqueStateFilename(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 2)
	w.board.config.MaxActive = 0 // test record creation without starting an agent
	var task board.TaskView
	task.Message.ID = "msg_really_long_title"
	task.Message.Channel = "work"
	task.Message.Text = strings.Repeat("A very long Board task title ", 60)
	task.Task.Owner = "local"
	task.Task.For = "local+rex/new"
	task.Task.State = "ready"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	r := w.testBinding(t, task.ID())
	if r == nil || r.Str("board_task_state") != "" {
		t.Fatalf("created binding = %+v", r)
	}
	if len(filepath.Base(r.File)) != len("board--")+20+len(".json") {
		t.Fatalf("unexpected Board state filename %q", r.File)
	}
	if _, ok := records.Read(r.File); !ok {
		t.Fatal("long-title worker record was not persisted")
	}
}

func TestSubscriptionStartsAfterExistingThreads(t *testing.T) {
	a := testApp(t, &standIn{})
	b := newBoardRuntime(board.Config{URL: "https://example.invalid/boards/b", Routes: []board.Route{{Channel: "talk"}}})
	defer b.Stop()
	b.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "read":
			return []byte(`{"threads":[{"message":{"id":"msg_before_watcher","channel":"talk","text":"An ordinary parent posted first","deleted":false}}],"cursor":"newer-than-root"}`), nil
		case "tasks":
			return []byte(`{"tasks":[],"cursor":"newer-than-root"}`), nil
		default:
			t.Fatalf("unexpected Board request %v", args)
			return nil, nil
		}
	}
	// Idle transport only: no fake coding-agent executable or model result.
	tail := a.home + "/idle-transport"
	if err := os.WriteFile(tail, []byte(`#!/bin/sh
echo '{"type":"message.posted","message":{"id":"msg_new","channel":"talk"},"cursor":"next"}'
sleep 30
`), 0o755); err != nil {
		t.Fatal(err)
	}
	b.client.Vercel = tail
	done := make(chan struct{})
	go func() { b.follow(a, "talk"); close(done) }()
	select {
	case in := <-b.input:
		if in.event.Type != "message.posted" || in.event.Message == nil || in.event.Message.ID != "msg_new" || in.event.Cursor != "next" {
			t.Fatalf("initial event = %+v", in)
		}
		if cursor := b.SnapshotCursor(a, "talk"); cursor != "newer-than-root" {
			t.Fatalf("ordinary snapshot changed baseline cursor to %q", cursor)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("ordinary root was lost: %s", logText(a))
	}
	b.cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle Board transport was not reaped")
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
	parent := workspaceAt(t, w.App, gitRepo(t), "parent", "s-parent", "w-parent", w.bindingFile("msg_parent"))
	parent.SetString("board_identity", w.board.identity)
	parent.SetString("board_channel", "work")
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

func TestLeadControlSessionPerExactChannel(t *testing.T) {
	a := testApp(t, &standIn{})
	a.board = newBoardRuntime(board.Config{MaxActive: 3, Routes: []board.Route{
		{Channel: "one/team"}, {Channel: "one-team"},
	}})
	defer a.board.Stop()
	w := a.newWatcher()
	a.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		channel := "one/team"
		if args[1] == "third" {
			channel = "one-team"
		}
		return json.Marshal(board.TaskView{Message: board.Message{ID: args[1], Channel: channel}})
	}
	var labels []string
	w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		switch args[0] {
		case "new":
			labels = append(labels, args[1])
			if len(labels) == 1 {
				return []byte(`{"session_id":"s1","initial_windows":[{"window_id":"w1"}]}`), true
			}
			return []byte(`{"session_id":"s2","initial_windows":[{"window_id":"w3"}]}`), true
		case "ls":
			return []byte(`{"sessions":[{"session_id":"s1","label":"control / one/team"}]}`), true
		case "window":
			if args[1] == "new" && args[3] == "s1" {
				return []byte(`{"window_id":"w2"}`), true
			}
		}
		t.Fatalf("unexpected Rex call: %v", args)
		return nil, false
	}}
	for _, root := range []board.Message{{ID: "first", Channel: "one/team"}, {ID: "second", Channel: "one/team"}, {ID: "first", Channel: "one/team"}, {ID: "third", Channel: "one-team"}} {
		if err := w.processBoardMessage(root.Channel, board.Event{Message: &root}); err != nil {
			t.Fatal(err)
		}
	}
	first, second, third := w.testBinding(t, "first"), w.testBinding(t, "second"), w.testBinding(t, "third")
	if strings.Join(labels, ",") != "control / one/team,control / one-team" || first.Str("session_id") != second.Str("session_id") || first.Str("session_id") == third.Str("session_id") || first.Str("window_id") == second.Str("window_id") || first.Str("path") == second.Str("path") || first.Str("board_profile") == second.Str("board_profile") {
		t.Fatalf("incorrect Lead grouping: %v, %v", labels, w.workspaces())
	}
}

// Board may emit task.ready for a dependent before task.completed for its
// source. Blocking the first cursor would hide the very event we need.
func TestReviewReadyBeforeSourceCompletion(t *testing.T) {
	s := &standIn{answers: map[string]string{
		ls:                       `{"sessions":[{"session_id":"s9","label":"work"}]}`,
		"window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`,
		"window close -s s9 w9":  "",
	}}
	w, source := testBoardWatcher(t, s, 2)
	defer w.board.Stop()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(source.Str("repo"), "worktree", "add", "-q", "-b", "running", source.Str("path"), "origin/main")
	git(source.Str("path"), "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "implementation evidence")
	want := git(source.Str("path"), "rev-parse", "HEAD")
	const review = `{"message":{"id":"msg_review","channel":"work","labels":{"source_task":"msg_running"},"task":{"owner":"local","for":"local+rex/new","state":"ready","needs":["msg_running"]}}}`
	claims := 0
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[1] {
		case "--as":
			return []byte(`{"actor":"local+rex/new"}`), nil
		case "msg_review":
			if claims > 0 {
				return []byte(`{"message":{"id":"msg_review","channel":"work","labels":{"source_task":"msg_running"},"task":{"owner":"local","for":"local+rex/new","state":"claimed","epoch":1,"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}}}`), nil
			}
			return []byte(review), nil
		case "msg_running":
			return []byte(`{"message":{"id":"msg_running","channel":"work","task":{"state":"completed"}}}`), nil
		case "work":
			return []byte(`{"tasks":[` + review + `]}`), nil
		case "claim":
			if args[2] != "msg_review" || status(t, source) != "archived" {
				t.Fatalf("premature claim: %v", args)
			}
			claims++
			return []byte(`{"task":{"id":"msg_review","channel":"work","task":{"owner":"local","for":"local+rex/new","state":"claimed","epoch":1,"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}}}`), nil
		}
		t.Fatalf("unexpected Board call: %v", args)
		return nil, nil
	}
	run := w.rex.Run
	w.rex.Run = func(show bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			return []byte(`{"session_id":"review-session","initial_windows":[{"window_id":"review-window"}]}`), true
		}
		return run(show, args...)
	}
	deliver := func(typ, id, cursor string) {
		e := board.Event{Type: typ, Cursor: cursor}
		e.Payload.ID = id
		w.handleBoard(boardInput{channel: "work", event: e})
		if w.board.SnapshotCursor(w.App, "work") != cursor {
			t.Fatalf("cursor stalled: %s", logText(w.App))
		}
	}
	deliver("task.ready", "msg_review", "first")
	if claims != 0 || w.testBinding(t, "msg_review") != nil {
		t.Fatal("review started before archive")
	}
	deliver("task.completed", "msg_running", "second")
	r := w.testBinding(t, "msg_review")
	if claims != 1 || r == nil || r.Str("board_source_branch") != "running" || r.Str("branch") == "running" || git(r.Str("path"), "rev-parse", "HEAD") != want {
		t.Fatalf("review did not receive the exact implementation: %v, %s", r, logText(w.App))
	}
}

func TestIdleOwnedClaimStillConsumesCapacity(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	r.SetString("board_block", "pane")
	w.views["s9"] = rex.View{Windows: []rex.Window{{ID: "w9", Layers: []rex.Layer{{Kind: "tiled", Blocks: []rex.Block{{ID: "pane"}}}}}}}
	w.boardAgentStatus("s9", "pane", r, rex.Status{State: "idle", UpdatedAt: "2026-12-04T07:42:43.912006-08:00"})
	if cur, _ := records.Read(r.File); cur.Str("board_running") != "false" {
		t.Fatal("idle report was ignored")
	}
	if got := w.turnSlotsUsed(); got != 1 {
		t.Fatalf("idle claim consumed %d slots", got)
	}
}

func TestReviewWithMissingDependencyIsNeverClaimed(t *testing.T) {
	w, source := testBoardWatcher(t, &standIn{}, 2)
	source.SetString("board_task_state", "completed")
	source.SetString("status", "archived")
	source.SetString("branch", "main")
	if err := source.Write(); err != nil {
		t.Fatal(err)
	}
	var review board.TaskView
	review.Message.ID = "msg_review"
	review.Message.Channel = "work"
	review.Message.Labels = map[string]string{"source_task": source.Str("board_task_id")}
	review.Task.Owner = "local"
	review.Task.For = "local+rex/new"
	review.Task.State = "ready"
	if err := w.processBoardTask(review); err != nil {
		t.Fatal(err)
	}
	if r := w.testBinding(t, review.ID()); r != nil {
		t.Fatal("missing needs allowed a review binding")
	}
}

func TestBlockedChildReplyWakesOnlyResponsibleLead(t *testing.T) {
	w, parent := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()

	parent.SetString("board_role", "lead")
	parent.SetString("board_task_id", "")
	parent.SetString("board_claim_actor", "")
	parent.SetString("board_task_state", "")
	if err := parent.Write(); err != nil {
		t.Fatal(err)
	}
	child, err := w.newBinding("msg_choice")
	if err != nil {
		t.Fatal(err)
	}
	child.SetString("board_thread", "msg_choice")
	child.SetString("board_channel", "work")
	child.SetString("board_role", "worker")
	child.SetString("board_parent", parent.Str("board_thread"))
	child.SetString("board_task_state", "blocked")
	child.SetString("status", "closed")
	if err := child.Write(); err != nil {
		t.Fatal(err)
	}
	var choice board.TaskView
	choice.Message.ID = "msg_choice"
	choice.Message.Labels = map[string]string{"parent": parent.Str("board_thread")}
	choice.Task.State = "blocked"
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "read msg_choice --json" {
			t.Fatalf("unexpected call %v", args)
		}
		return json.Marshal(choice)
	}
	e := board.Event{Type: "message.posted", Message: &board.Message{Channel: "work", ID: "msg_reply"}}
	e.Payload.Re = choice.ID()
	for _, channel := range []string{"unrelated", "work"} {
		choice.Message.Channel = channel
		if err := w.processBoardMessage("work", e); err != nil {
			t.Fatal(err)
		}
		r := w.testBinding(t, parent.Str("board_thread"))
		if got := r.Str("board_pending_notice") == "true"; got != (channel == "work") {
			t.Fatalf("pending=%v for %s", got, channel)
		}
	}
	r := w.testBinding(t, parent.Str("board_thread"))
	if !strings.Contains(boardWakePrompt(r), "read msg_choice --json") || len(w.workspaces()) != 2 {
		t.Fatal("missing child context or duplicate workspace")
	}
}

func TestResyncPreservesUnverifiedCapacity(t *testing.T) {
	s := &standIn{answers: map[string]string{
		view("s9"): `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[{"kind":"tiled","blocks":[{"block_id":"b9"}]}]}]}`,
	}}
	w, r := testBoardWatcher(t, s, 2)
	defer w.board.Stop()
	r.SetString("board_role", "lead")
	r.SetString("board_task_id", "")
	r.SetString("board_task_state", "")
	r.SetString("board_claim_actor", "")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.resync()
	if s.called("block call -s s9 -b b9 process") != 1 || w.turnSlotsUsed() < w.board.config.MaxActive {
		t.Fatal("unreadable process released capacity")
	}
	if current, _ := records.Read(r.File); current.Str("board_running") != "true" {
		t.Fatal("lost existing turn")
	}
}

func TestSharedBoardAgent(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	w.board.config.DefaultAgent = "fx"
	var task board.TaskView
	if got, err := w.boardAgent(task); err != nil || got != "fx" {
		t.Fatalf("default = %q, %v", got, err)
	}
	task.Message.Labels = map[string]string{"agent": "Claude Code"}
	if got, err := w.boardAgent(task); err != nil || got != "Claude Code" {
		t.Fatalf("override = %q, %v", got, err)
	}
}

func TestFailedResumeStartsFreshInRetainedCheckout(t *testing.T) {
	s := &standIn{answers: map[string]string{
		ls:                       `{"sessions":[{"session_id":"s9","label":"work"}]}`,
		"window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`,
		"window close -s s9 w9":  "",
	}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	r.SetString("agent", "fx")
	r.SetString("board_need_prompt", "true")
	r.SetString("board_reserved", "true")
	r.SetString("board_running", "false")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", r.Str("branch"), dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("create worktree: %v\n%s", err, out)
	}
	file := filepath.Join(dir, "uncommitted")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	var launch string
	run := w.rex.Run
	w.rex.Run = func(background bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			launch = strings.Join(args, " ")
			return []byte(`{"session_id":"s-open","initial_windows":[{"window_id":"w-open"}]}`), true
		}
		return run(background, args...)
	}
	if err := w.restartManagedBinding(r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launch, "Read the whole task") || strings.Contains(launch, "session resume") {
		t.Fatalf("expected a fresh start with thread context, got %q", launch)
	}
	current, ok := records.Read(r.File)
	if !ok || current.Str("path") != dir || current.Str("board_claim_actor") != "claim-before-test" || current.Str("board_need_prompt") != "false" || current.Str("board_running") != "true" {
		t.Fatal("failed to recover the active binding and claim")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatalf("lost worktree edits: %q, %v", data, err)
	}
}

func TestLeadVerificationOnStartAndWake(t *testing.T) {
	r := records.New("unused")
	r.SetString("board_thread", "parent")
	r.SetString("board_role", "lead")
	if strings.Contains(boardWakePrompt(r), integrationCheck) {
		t.Fatal("ordinary discussion received integration instructions")
	}
	r.SetString("board_task_state", "claimed")
	r.SetString("board_claim_actor", "owner+lead-1")
	r.SetInt("board_claim_epoch", 1)
	for _, prompt := range []string{leadPrompt("work", "parent", ""), leadPrompt("work", "parent", "parent"), boardWakePrompt(r)} {
		if !strings.Contains(prompt, "Leave the parent open") || !strings.Contains(prompt, "Only after all checks pass") {
			t.Fatal("missing failure or success condition for parent completion")
		}
	}
	r.SetString("board_role", "worker")
	if strings.Contains(boardWakePrompt(r), integrationCheck) {
		t.Fatal("worker received parent completion instructions")
	}
}

func TestOwnedNoticeAtCapacityAfterArchivedRecord(t *testing.T) {
	w, worker := testBoardWatcher(t, &standIn{}, 1)
	worker.SetString("board_running", "false")
	worker.SetString("board_pending_notice", "true")
	if err := worker.Write(); err != nil {
		t.Fatal(err)
	}
	// The archived workspace sorts before the idle claim holder.
	prior := records.New(w.bindingFile("msg_prior"))
	if prior.File >= worker.File {
		t.Fatal("archived fixture must sort first")
	}
	prior.SetString("board_identity", worker.Str("board_identity"))
	prior.SetString("board_channel", "work")
	prior.SetString("board_thread", "msg_prior")
	prior.SetString("board_task_state", "completed")
	prior.SetString("board_role", "worker")
	prior.SetString("status", "archived")
	if err := prior.Write(); err != nil {
		t.Fatal(err)
	}

	reads := 0
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) < 2 || args[0] != "read" || args[1] != worker.Str("board_task_id") {
			t.Fatalf("unexpected dispatch at capacity: %v", args)
		}
		reads++
		return nil, context.DeadlineExceeded
	}
	w.processNextBoardTasks()
	current, ok := records.Read(worker.File)
	if reads != 1 || !ok || current.Str("board_pending_notice") != "true" {
		t.Fatal("must check ownership even at capacity and retain notice on read failure")
	}
}

func (b *boardRuntime) SnapshotCursor(a *App, channel string) string {
	cursor, _ := b.readCursor(a, channel)
	return cursor
}

func TestThreadLookupUsesOnlyScopedBinding(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	id := r.Str("board_thread")
	if got := w.testBinding(t, id); got == nil || got.File != r.File {
		t.Fatal("missed current binding")
	}
	if err := os.Rename(r.File, filepath.Join(w.state, "other--copy.json")); err != nil {
		t.Fatal(err)
	}
	if w.testBinding(t, id) != nil {
		t.Fatal("adopted an unrelated workspace")
	}
	r.SetString("board_thread", "different")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if got, err := w.bindingByThread(id); got != nil || err == nil {
		t.Fatal("accepted mismatched root")
	}
}

func (w *watcher) testBinding(t *testing.T, id string) *records.Record {
	t.Helper()
	r, err := w.bindingByThread(id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAssignmentSelectsOnlyLocalWorker(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	task := board.TaskView{Message: board.Message{ID: "msg_assign", Channel: "work", Labels: map[string]string{"role": "worker"}}, Task: board.Task{State: "ready", Owner: "local"}}
	for _, actor := range []string{"", "local+other", "other+rex/new", "local+rex/"} {
		task.Task.For = actor
		if err := w.processBoardTask(task); err != nil {
			t.Fatal(err)
		}
		if w.testBinding(t, task.ID()) != nil {
			t.Fatalf("bound unrelated assignment %q", actor)
		}
	}
	task.Task.Owner = "other"
	task.Task.For = "other+rex/new"
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	if w.testBinding(t, task.ID()) != nil {
		t.Fatal("matched another account by profile alone")
	}
	task.Task.Owner = "local"
	task.Task.For = "local+rex/new"
	task.Message.Labels = nil
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	r := w.testBinding(t, task.ID())
	if r == nil || r.Str("board_profile") != "rex/new" || r.Str("board_role") != "worker" {
		t.Fatal("later assignment did not select the worker")
	}
}

func TestAssignmentClearedDuringClaim(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 2)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_profile", "rex/new")
	r.SetString("status", "pending")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	task := board.TaskView{Message: board.Message{ID: "msg_running", Channel: "work"}, Task: board.Task{Owner: "local", For: "local+rex/new", State: "ready"}}
	released := false
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		switch strings.Join(args[:5], " ") {
		case "tasks claim msg_running --as rex/new":
			return []byte(`{"task":{"id":"msg_running","channel":"work","task":{"state":"claimed","owner":"local","epoch":2,"claim":{"actor":"local+rex/new","until":"2099-01-01T00:00:00Z"}}}}`), nil
		case "tasks release msg_running --as rex/new":
			released = true
			return []byte(`{"task":{"id":"msg_running","channel":"work","task":{"state":"ready"}}}`), nil
		default:
			t.Fatalf("unexpected call %v", args)
			return nil, nil
		}
	}
	got, err := w.acquire(r, task)
	if err != nil || got != nil || !released || hasLocalClaim(w.testBinding(t, task.ID())) {
		t.Fatalf("claim=%v release=%v err=%v", got, released, err)
	}
}
