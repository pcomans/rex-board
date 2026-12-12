package commands

import (
	"context"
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
	w.board.superviseLease(ctx, w.App, r)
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
	if err := w.expireLease(r.File, r.Str("board_claim_actor"), "2020-01-01T00:00:00Z"); err != nil {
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
	r.SetString("board_block", "main")
	r.SetString("board_claim_actor", "")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.views["s9"] = rex.View{Windows: []rex.Window{win}}
	for _, id := range []string{"popup", "other"} {
		w.boardAgentStatus("s9", id, r, rex.Status{State: "idle"})
	}
	if w.turnSlotsUsed() != 1 {
		t.Fatal("wrong pane released slot")
	}
	w.boardAgentStatus("s9", "main", r, rex.Status{State: "idle"})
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
		if w.board.SnapshotCursor(w.App, "work") != "" || w.bindingByThread(r.Str("board_thread")) != nil {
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

func TestSameProfileDifferentActorAndQueuedDecisions(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	r.SetString("board_role", "lead")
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
		if err := w.processDecisionTask(task); err != nil {
			t.Fatal(err)
		}
	}
	current, _ := records.Read(r.File)
	prompt := boardWakePrompt(current)
	for _, id := range []string{"one", "two"} {
		if strings.Count(prompt, "read "+id+" --json") != 1 {
			t.Fatal("lost or duplicated decision", id)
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
	id := r.Str("board_task_id")
	task := board.TaskView{Message: board.Message{ID: id, Channel: "work"}, Task: board.Task{State: "ready"}}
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
	b := newBoardRuntime(board.Config{URL: "https://example.invalid", Routes: []board.Route{{Channel: "work", Role: "worker"}}})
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
		if item.snapshot == nil || item.snapshot.ID() != "old" || b.SnapshotCursor(a, "work") != "" {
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
	if w.bindingByThread("existing") != nil {
		t.Fatal("adopted an unscoped record")
	}
	if _, err := w.newBinding("existing"); err == nil {
		t.Fatal("duplicated an unscoped record")
	}
}
