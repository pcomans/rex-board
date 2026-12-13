package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func TestLeaseExpiryDuringBoardOutage(t *testing.T) {
	s := &standIn{answers: map[string]string{"window close -s s9 w9": ""}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	w.leaseRex = w.rex
	w.board.config.RenewSeconds = 1
	r.SetString("board_until", time.Now().Add(1500*time.Millisecond).UTC().Format(time.RFC3339Nano))
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	w.board.client.Run = func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		if args[0] == "read" {
			<-ctx.Done()
		}
		return nil, errors.New("offline")
	}
	// No watcher events or maintenance ticks are available during this call.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	process := &leaseProcess{window: r.Str("window_id")}
	if !process.track(os.Getpid()) {
		t.Fatal("cannot watch the test process")
	}
	w.board.superviseLease(ctx, w.App, r, process)
	current, _ := records.Read(r.File)
	if calls != 2 || s.called("window close") != 1 || holdsBoardSlot(current) || current.Str("status") != "closed" {
		t.Fatalf("lease not fenced: calls=%d, Rex=%v", calls, s.calls)
	}
}

func TestOldDeadlineCannotCloseRenewedClaim(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	w.leaseRex = w.rex
	if err := w.expireLease(r.File, leaseOwner(r), "2020-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 || status(t, r) != "active" {
		t.Fatal("stale timer affected a newer lease")
	}
}

func TestCleanupDoesNotOverrideFencing(t *testing.T) {
	for _, state := range []string{"canceled", "failed", "blocked", "ready", "claimed"} {
		t.Run(state, func(t *testing.T) {
			s := &standIn{answers: map[string]string{
				ls:                       `{"sessions":[{"session_id":"s9","label":"work"}]}`,
				"window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`,
				"window close -s s9 w9":  "",
			}}
			w, r := testBoardWatcher(t, s, 1)
			defer w.board.Stop()
			task := board.TaskView{Message: board.Message{ID: r.Str("board_task_id"), Channel: "work", Labels: map[string]string{"cleanup": "delete"}}, Task: board.Task{State: state, Claim: &board.Claim{Actor: "different"}}}
			if err := w.processBoardTask(task); err != nil {
				t.Fatal(err)
			}
			current, _ := records.Read(r.File)
			if s.called("window close") != 1 || holdsBoardSlot(current) || current.Str("status") != "closed" {
				t.Fatal("cleanup bypassed fencing")
			}
		})
	}
}

func TestManagedPaneAndShellIdentity(t *testing.T) {
	for _, args := range [][]string{{"vim", "file"}, {"zsh", "-c", "sleep 1"}, {"sleep", "30"}, {"bash", "-l", "script"}} {
		if idleLoginShell(processes{args: map[int][]string{1: args}}, 1) {
			t.Fatalf("treated %q as idle", args)
		}
	}
	p := processes{args: map[int][]string{1: {"/bin/zsh", "-l"}}}
	if !idleLoginShell(p, 1) {
		t.Fatal("missing idle shell")
	}
	p.children = map[int][]int{1: {2}}
	if idleLoginShell(p, 1) {
		t.Fatal("shell with jobs")
	}
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	win := rex.Window{ID: "w9", Layers: []rex.Layer{{Kind: "floating", Blocks: []rex.Block{{ID: "popup"}}}, {Kind: "tiled", Blocks: []rex.Block{{ID: "main"}, {ID: "other"}}}}}
	if managedBlocks(r, win) != nil {
		t.Fatal("guessed which split to use")
	}
	// A discussion releases its slot on idle. Claimed workers retain theirs.
	clearLease(r)
	r.SetNull("board_task_id")
	r.SetString("board_task_id", "")
	r.SetString("board_task_state", "")
	r.SetString("board_running", "true")
	r.SetString("board_block", "main")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.views["s9"] = rex.View{Windows: []rex.Window{win}}
	for _, id := range []string{"popup", "other"} {
		w.boardAgentStatus("s9", id, r, rex.Status{State: "idle", UpdatedAt: "2026-12-04T07:42:43.912006-08:00"})
	}
	if w.turnSlotsUsed() != 1 {
		t.Fatal("wrong pane released slot")
	}
	w.boardAgentStatus("s9", "main", r, rex.Status{State: "idle", UpdatedAt: "2026-12-04T07:42:43.912006-08:00"})
	if w.turnSlotsUsed() != 0 {
		t.Fatal("managed pane did not release slot")
	}
}

func TestReplacedConnectionDoesNotAdoptBindings(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	old := w.board
	defer old.Stop()
	if err := old.checkpoint(w.App, "work", "opaque"); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"url", "scope"} {
		cfg := old.config
		if field == "url" {
			cfg.URL += "/other"
		} else {
			cfg.Scope = "other"
		}
		w.board = newBoardRuntime(cfg)
		if w.board.SnapshotCursor(w.App, "work") != "" || w.testBinding(t, r.Str("board_thread")) != nil {
			t.Fatal("connection reused", field)
		}
		w.board.Stop()
	}
}

func TestReloadInvalidAndDisabled(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	old := w.board
	w.leaseRex = w.rex
	if err := os.MkdirAll(w.state+"/reload", 0700); err != nil {
		t.Fatal(err)
	}
	path := w.home + "/bad.json"
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, ""} {
		if err := os.WriteFile(w.state+"/reload/config", []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		w.reloadBoard()
		if old.ctx.Err() == nil || w.board != nil || w.stopping != (name == "") {
			t.Fatal("reload failed to retire connection")
		}
	}
}

func TestSameProfileDifferentActorAndQueuedBlockers(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	r.SetNull("board_task_id")
	r.SetString("board_profile", "lead-1")
	clearLease(r)
	r.SetString("board_running", "true")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "whoami --as lead-1 --json" {
			t.Fatal(args)
		}
		return []byte(`{"actor":"local+lead-1"}`), nil
	}
	e := board.Event{Message: &board.Message{Channel: "work", ID: "reply"}}
	e.Payload.Re = r.Str("board_thread")
	e.Payload.By.Profile = "lead-1"
	for _, actor := range []string{"local+lead-1", "other+lead-1"} {
		e.Payload.By.Actor = actor
		if err := w.processBoardMessage("work", e); err != nil {
			t.Fatal(err)
		}
		current, _ := records.Read(r.File)
		if (current.Str("board_pending_notice") == "true") != (actor == "other+lead-1") {
			t.Fatal("wrong actor filtered", actor)
		}
	}
	for _, id := range []string{"one", "two", "one"} {
		task := board.TaskView{Message: board.Message{ID: id, Labels: map[string]string{"parent": r.Str("board_thread")}}, Task: board.Task{State: "blocked"}}
		if err := w.notifyParent(task); err != nil {
			t.Fatal(err)
		}
	}
	current, _ := records.Read(r.File)
	prompt := boardWakePrompt(current)
	for _, id := range []string{"one", "two"} {
		if strings.Count(prompt, "Child task "+id+" is now blocked.") != 1 {
			t.Fatal("lost or duplicated blocker", id)
		}
	}
}

func TestOrdinaryResumeRejectsSwitchedBranch(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	r.SetString("status", "closed")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", "other", r.Str("path"), "origin/main").CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if err := w.restartManagedBinding(r); err == nil || len(s.calls) > 0 {
		t.Fatal("launched agent on another branch")
	}
}

func TestClaimFailureSchedulesAuthoritativeRetry(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_profile", "rex/one")
	r.SetString("status", "pending")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	id := r.Str("board_task_id")
	task := board.TaskView{Message: board.Message{ID: id, Channel: "work"}, Task: board.Task{Owner: "local", For: "local+rex/one", State: "ready"}}
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "tasks" && args[1] == "claim" {
			return nil, errors.New("offline")
		}
		if strings.Join(args, " ") != "read "+id+" --json" {
			t.Fatal(args)
		}
		return []byte(`{"message":{"id":"msg_running","channel":"work","task":{"state":"claimed","claim":{"actor":"another-worker"}}}}`), nil
	}
	if err := w.claimAndStart(r, task); err != nil {
		t.Fatal(err)
	}
	if w.turnSlotsUsed() != 0 || !w.board.retries[id] {
		t.Fatal("failed claim was dropped or leaked a slot")
	}
	w.handleBoard(boardInput{channel: "work", retryID: id})
	if w.board.retries[id] || w.turnSlotsUsed() != 0 {
		t.Fatal("reclaimed a task now owned elsewhere")
	}
}

func TestSnapshotListingRetriesBeforeTailDelivery(t *testing.T) {
	a := testApp(t, &standIn{})
	b := newBoardRuntime(board.Config{URL: "https://example.invalid", Routes: []board.Route{{Channel: "work"}}})
	defer b.Stop()
	tail := a.home + "/transport"
	if err := os.WriteFile(tail, []byte("#!/bin/sh\necho '{\"type\":\"task.ready\",\"cursor\":\"new\"}'\nsleep 20\n"), 0700); err != nil {
		t.Fatal(err)
	}
	b.client.Vercel = tail
	listings := 0
	b.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "read" {
			return []byte(`{"cursor":"original"}`), nil
		}
		listings++
		if listings == 1 {
			return nil, errors.New("offline")
		}
		return []byte(`{"tasks":[{"id":"old","channel":"work","task":{"state":"ready"}}]}`), nil
	}
	input := b.Start(a)
	select {
	case item := <-input:
		if item.snapshot == nil || item.snapshot.ID() != "old" || b.SnapshotCursor(a, "work") != "original" {
			t.Fatal("tail passed missing baseline")
		}
	case <-time.After(9 * time.Second):
		t.Fatal("did not retry task listing")
	}
}

func TestTabCloseKeepsCheckoutUntilBoardCompletes(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", r.Str("branch"), dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if err := w.tabClosed(r); err != nil {
		t.Fatal(err)
	}
	cur, _ := records.Read(r.File)
	if !w.boundCheckout(cur) || cur.Str("status") != "closed" || !ownsLease(cur) || cur.Str("board_need_resume") != "true" {
		t.Fatal("tab close changed task ownership or removed work")
	}
}

func TestLegacyBindingCannotBeSilentlyReassigned(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	old := records.New(boardStateFile(w.state, "existing"))
	old.SetString("board_thread", "existing")
	if err := old.Write(); err != nil {
		t.Fatal(err)
	}
	if w.testBinding(t, "existing") != nil {
		t.Fatal("adopted an unscoped record")
	}
	if _, err := w.newBinding("existing"); err == nil {
		t.Fatal("duplicated an unscoped record")
	}
}

func TestWorkerLeaseExpiresDuringRestore(t *testing.T) {
	t.Run("immediate", func(t *testing.T) { testExpiredRestore(t, false) })
	t.Run("retry", func(t *testing.T) { testExpiredRestore(t, true) })
}

func testExpiredRestore(t *testing.T, failClose bool) {
	s := &standIn{answers: map[string]string{"window close -s s-open w-open": ""}}
	if failClose {
		s.answers = nil
	}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	r.SetString("agent", "fx")
	r.SetString("status", "closed")
	r.SetString("board_running", "false")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", r.Str("branch"), dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("worktree: %v %s", err, out)
	}
	if err := os.WriteFile(dir+"/edits", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	run := w.rex.Run
	w.rex.Run = func(show bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			// The timer still sees the old closed tab while Rex is opening.
			if err := w.expireLease(r.File, leaseOwner(r), r.Str("board_until")); err != nil {
				t.Fatal(err)
			}
			return []byte(`{"session_id":"s-open","initial_windows":[{"window_id":"w-open"}]}`), true
		}
		return run(show, args...)
	}
	if err := w.restartManagedBinding(r); err == nil {
		t.Fatal("published an expired worker")
	}
	current, ok := records.Read(r.File)
	if failClose {
		if !ok || !rollbackPending(current) || w.turnSlotsUsed() != 1 || !w.board.retries[r.Str("board_thread")] {
			t.Fatal("lost unclosed replacement or its reservation")
		}
		retry := boardInput{channel: "work", retryID: r.Str("board_thread")}
		w.handleBoard(retry)
		if w.turnSlotsUsed() != 1 || !w.board.retries[retry.retryID] {
			t.Fatal("unknown tab state released capacity")
		}
		s.answers = map[string]string{"window close -s s-open w-open": ""}
		w.handleBoard(retry)
		current, ok = records.Read(r.File)
		if w.turnSlotsUsed() != 0 || w.board.retries[retry.retryID] {
			t.Fatal("retry did not release slot")
		}
	}
	if !ok || current.Str("status") != "closed" || holdsBoardSlot(current) || current.Str("board_need_prompt") == "true" || current.Str("window_id") == "w-open" {
		t.Fatal("stale restore resurrected the claim")
	}
	want := 1
	if failClose {
		want = 3
	}
	if s.called("window close -s s-open w-open") != want || s.called("kill") != 0 || s.called("send") != 0 {
		t.Fatalf("wrong rollback: %v", s.calls)
	}
	if data, err := os.ReadFile(dir + "/edits"); err != nil || string(data) != "keep" {
		t.Fatal("lost worktree edits")
	}
}

func TestManagedTabPublicationDuringRenewal(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	r.SetString("status", "closed")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	const later = "2099-01-01T01:00:00Z"
	if err := records.Update(r.File, func(cur *records.Record) { cur.SetString("board_until", later) }); err != nil {
		t.Fatal(err)
	}
	if err := w.publishManagedTab(r, "s-new", "w-new", true); err != nil {
		t.Fatal(err)
	}
	cur, ok := records.Read(r.File)
	if !ok || cur.Str("board_until") != later || cur.Str("window_id") != "w-new" || cur.Str("board_need_prompt") != "true" || cur.Str("board_reserved") != "true" || cur.Str("board_running") != "false" {
		t.Fatal("renewal or resume reservation lost")
	}
}

func TestLeaseProcessExitIsSticky(t *testing.T) {
	// Exercise the kernel notification independently of any agent protocol.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	p := &leaseProcess{window: r.Str("window_id")}
	defer p.close()
	if !p.track(cmd.Process.Pid) || !w.leaseAgentPresent(r, p) {
		t.Fatal("live process not tracked")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	for range 2 {
		if w.leaseAgentPresent(r, p) {
			t.Fatal("open tab kept dead process alive")
		}
	}
}

func TestExpiredLeadCannotPublishReplacementTab(t *testing.T) {
	s := &standIn{answers: map[string]string{"window close -s sid wid": ""}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	r.SetNull("board_task_id")
	r.SetString("status", "closed")
	r.SetString("board_until", "2000-01-01T00:00:00Z")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if err := w.publishManagedTab(r, "sid", "wid", false); err == nil || s.called("window close -s sid wid") != 1 || status(t, r) != "closed" {
		t.Fatal("published a tab after the deadline but before timer cleanup")
	}
}

// Redacted task roots from one hosted CLI 69.0.0 lifecycle. The owner
// released the task, reclaimed with the same profile, edited role and canceled.
func TestHostedClaimTransitions(t *testing.T) {
	const first = `{"id":"msg_running","channel":"work","labels":{"role":"worker"},"task":{"state":"claimed","owner":"local","for":"local+rex/one","epoch":1,"claim":{"actor":"local+rex/one","until":"2026-12-12T15:28:53.122Z"}}}`
	const reclaimed = `{"id":"msg_running","channel":"work","labels":{"role":"worker"},"task":{"state":"claimed","owner":"local","for":"local+rex/one","epoch":2,"claim":{"actor":"local+rex/one","until":"2026-12-12T15:28:57.865Z"}}}`
	const changed = `{"id":"msg_running","channel":"work","labels":{"role":"lead"},"task":{"state":"claimed","owner":"local","for":"local+rex/one","epoch":2,"claim":{"actor":"local+rex/one","until":"2026-12-12T15:28:57.865Z"}}}`
	const canceled = `{"id":"msg_running","channel":"work","labels":{"role":"lead"},"task":{"state":"canceled","epoch":2,"claim":null}}`
	for _, tc := range []struct{ name, before, after string }{
		{"same profile reclaims", first, reclaimed},
		{"cancel after relabel", changed, canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var start, next board.TaskView
			if json.Unmarshal([]byte(tc.before), &start) != nil || json.Unmarshal([]byte(tc.after), &next) != nil {
				t.Fatal("task shape")
			}
			s := &standIn{}
			w, r := testBoardWatcher(t, s, 1)
			defer w.board.Stop()
			w.leaseRex = w.rex
			r.SetInt("board_claim_epoch", start.Task.Epoch)
			r.SetString("board_running", "false")
			if err := r.Write(); err != nil {
				t.Fatal(err)
			}
			if err := w.processBoardTask(start); err != nil {
				t.Fatal(err)
			}
			if err := w.processBoardTask(next); err == nil {
				t.Fatal("ignored failed Rex close")
			}
			cur, _ := records.Read(r.File)
			if cur.Str("status") != "active" || leaseActive(cur) || w.turnSlotsUsed() != 1 || !sameLease(cur, leaseOwner(r), r.Str("board_until")) {
				t.Fatal("failed close must retain capacity and timer without allowing delivery")
			}
			s.answers = map[string]string{"window close -s s9 w9": ""}
			if err := w.expireLease(r.File, leaseOwner(r), r.Str("board_until")); err != nil {
				t.Fatal(err)
			}
			cur, _ = records.Read(r.File)
			if cur.Str("status") != "closed" || hasLocalClaim(cur) || w.turnSlotsUsed() != 0 || s.called("window close") != 1 {
				t.Fatal("did not finish closing original tab")
			}
		})
	}
}

func TestPriorEpochCannotCloseReplacement(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	w.leaseRex = w.rex
	old := leaseOwner(r)
	r.SetInt("board_claim_epoch", old.Epoch+1)
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	if err := w.expireLease(r.File, old, r.Str("board_until")); err != nil {
		t.Fatal(err)
	}
	if s.called("window close") != 0 || status(t, r) != "active" {
		t.Fatal("old epoch closed replacement tab")
	}
}

func TestQueuedLeadRechecksPromotion(t *testing.T) {
	s := &standIn{answers: map[string]string{"ls --json": `{"sessions":[]}`}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	if err := w.ensureConversation("work", "parent"); err != nil {
		t.Fatal(err)
	}
	var task board.TaskView
	if err := json.Unmarshal([]byte(`{"id":"parent","channel":"work","labels":{"role":"lead"},"task":{"state":"claimed","epoch":2,"claim":{"actor":"another","until":"2099-01-01T00:00:00Z"}}}`), &task); err != nil {
		t.Fatal(err)
	}
	if err := records.Update(r.File, func(cur *records.Record) { clearLease(cur) }); err != nil {
		t.Fatal(err)
	}
	run := w.board.client.Run
	reads := 0
	w.board.client.Run = func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "read parent --json" {
			reads++
			return json.Marshal(task)
		}
		return run(ctx, args...)
	}
	// Capacity returns before the promotion reaches the tail.
	w.processNextBoardTasks()
	if reads != 1 || s.called("new") != 0 {
		t.Fatal("launched without checking the current owner")
	}
	if err := w.processBoardTask(task); err != nil {
		t.Fatal(err)
	}
	if err := w.notifyReply(w.testBinding(t, "parent"), ""); err != nil {
		t.Fatal(err)
	}
	w.processNextBoardTasks()
	if s.called("new") != 0 || w.turnSlotsUsed() != 0 {
		t.Fatal("foreign claim received a Lead turn")
	}
}

func TestDeletedWorkerReadyDoesNotBlockChannel(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	if err := w.markDeleted(r); err != nil {
		t.Fatal(err)
	}
	run := w.board.client.Run
	w.board.client.Run = func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "read msg_running --json" {
			return []byte(`{"id":"msg_running","channel":"work","labels":{"role":"worker"},"task":{"state":"ready","epoch":1,"claim":null}}`), nil
		}
		return run(ctx, args...)
	}
	event := board.Event{Type: "task.ready", Cursor: "after-delete"}
	event.Payload.ID = r.Str("board_thread")
	tail := &boardTail{cancel: w.board.cancel}
	w.handleBoard(boardInput{channel: "work", tail: tail, event: event})
	if w.board.SnapshotCursor(w.App, "work") != event.Cursor || tail.failed || w.turnSlotsUsed() != 0 || status(t, r) != "deleted" {
		t.Fatal("deleted worker blocked dispatch or was recreated")
	}
}
