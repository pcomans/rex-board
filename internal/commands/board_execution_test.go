package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func TestExecutionPolicy(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	owner := leaseOwner(r)
	until := r.Str("board_until")
	task := board.TaskView{Message: board.Message{ID: r.Str("board_thread"), Channel: "work"}}
	for _, role := range []string{"worker", "lead"} {
		r.SetString("board_role", role)
		for _, tc := range []struct {
			state        string
			worker, lead execution
		}{
			{"", noTurn, discussion}, {"ready", acquireClaim, discussion}, {"waiting", noTurn, discussion},
			{"blocked", noTurn, discussion}, {"failed", noTurn, discussion}, {"claimed", noTurn, noTurn},
			{"completed", noTurn, noTurn}, {"canceled", noTurn, noTurn}, {"unknown", noTurn, noTurn},
		} {
			clearLease(r)
			r.SetNull("board_task_id")
			task.Task = board.Task{State: tc.state}
			want := tc.worker
			if role == "worker" {
				task.Task.Owner = "local"
				task.Task.For = "local+rex/one"
				r.SetString("board_profile", "rex/one")
			}
			if role == "lead" {
				want = tc.lead
			}
			if got := w.board.executionFor(r, task); got != want {
				t.Fatalf("%s %q: got %v want %v", role, tc.state, got, want)
			}
		}
		r.SetString("board_claim_actor", owner.Actor)
		r.SetInt("board_claim_epoch", owner.Epoch)
		r.SetString("board_task_state", "claimed")
		r.SetString("board_until", until)
		task.Task = board.Task{State: "claimed", Epoch: owner.Epoch, Claim: &board.Claim{Actor: owner.Actor, Until: until}}
		if w.board.executionFor(r, task) != ownedTurn {
			t.Fatal("exact claim rejected")
		}
		for _, change := range []func(*board.TaskView){
			func(v *board.TaskView) { v.Task.Epoch++ },
			func(v *board.TaskView) { v.Task.Claim.Actor = "another" },
			func(v *board.TaskView) { v.Task.Claim.Until = "2020-01-01T00:00:00Z" },
			func(v *board.TaskView) { v.Message.Channel = "work/other" },
			func(v *board.TaskView) { v.Message.ID = "other" },
			func(v *board.TaskView) { v.Message.Deleted = true },
			func(v *board.TaskView) { v.Task.For = "other+rex/elsewhere" },
		} {
			other := task
			claim := *task.Task.Claim
			other.Task.Claim = &claim
			change(&other)
			if w.board.executionFor(r, other) != noTurn {
				t.Fatalf("%s accepted changed task %+v", role, other)
			}
		}
	}
}

// An unassigned task needs a known Lead or the original ordinary post in replay.
func TestLeadPromotionOrder(t *testing.T) {
	for _, state := range []string{"claimed", "canceled", "completed", "ready"} {
		for _, order := range []string{"task-first", "root-first", "task-only"} {
			t.Run(state+"/"+order, func(t *testing.T) {
				a := testApp(t, &standIn{})
				a.board = newBoardRuntime(board.Config{MaxActive: 1, LeaseSeconds: 90, Routes: []board.Route{{Channel: "talk"}}})
				defer a.board.Stop()
				w := a.newWatcher()
				root := board.Message{ID: "msg_before_watcher", Channel: "talk", Text: "An ordinary parent posted first"}
				snapshot := board.TaskView{Message: root, Task: board.Task{State: state, Needs: []string{"msg_child"}}}
				if state == "claimed" {
					snapshot.Task.Epoch = 1
					snapshot.Task.Claim = &board.Claim{Actor: "another", Until: "2099-01-01T00:00:00Z"}
				}
				current := snapshot
				claims, launches := 0, 0
				w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
					switch args[0] {
					case "read":
						return json.Marshal(current)
					case "tasks":
						if args[1] != "claim" || args[2] != root.ID || args[4] != "lead-1" || current.Task.State != "ready" {
							t.Fatal(args)
						}
						claims++
						current.Task = board.Task{State: "claimed", Epoch: 1, Claim: &board.Claim{Actor: "owner+lead-1", Until: "2099-01-01T00:00:00Z"}}
						return json.Marshal(map[string]any{"task": current})
					}
					t.Fatal(args)
					return nil, nil
				}
				w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
					if args[0] == "new" {
						launches++
						if claims != 1 || !leaseActive(w.testBinding(t, root.ID)) {
							t.Fatal("Lead opened before confirmed claim")
						}
						return []byte(`{"session_id":"s1","initial_windows":[{"window_id":"w1"}]}`), true
					}
					return nil, false
				}}
				posted := boardInput{channel: "talk", event: board.Event{Type: "message.posted", Message: &root}}
				listed := boardInput{channel: "talk", snapshot: &snapshot}
				if order == "root-first" {
					w.handleBoard(posted)
				}
				w.handleBoard(listed)
				if order == "task-first" {
					w.handleBoard(posted)
				}
				w.handleBoard(listed)
				want := 0
				if state == "ready" && order != "task-only" {
					want = 1
				}
				if claims != want || launches != want {
					t.Fatalf("claims %d, launches %d, expected %d", claims, launches, want)
				}
			})
		}
	}
}

func TestInterruptedClaimRecovery(t *testing.T) {
	for _, state := range []string{"ready", "claimed"} {
		t.Run(state, func(t *testing.T) {
			w, r := testBoardWatcher(t, &standIn{}, 1)
			w.board.Stop()
			clearLease(r)
			r.SetString("status", "pending")
			r.SetString("board_reserved", "true")
			r.SetString("board_profile", "rex/one")
			r.SetNull("session_id")
			r.SetNull("window_id")
			if err := r.Write(); err != nil {
				t.Fatal(err)
			}
			w.App.board = newBoardRuntime(w.board.config)
			defer w.board.Stop()
			w = w.App.newWatcher()
			calls := 0
			w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
				if args[0] != "tasks" || args[1] != "claim" {
					t.Fatal(args)
				}
				if w.turnSlotsUsed() != 0 {
					t.Fatal("reservation written ahead of claim")
				}
				calls++
				return nil, errors.New("lost response")
			}
			w.resync()
			task := board.TaskView{Message: board.Message{ID: r.Str("board_thread"), Channel: "work"}, Task: board.Task{Owner: "local", For: "local+rex/one", State: state}}
			if state == "claimed" {
				task.Task.Claim = &board.Claim{Actor: "another"}
			}
			w.handleBoard(boardInput{channel: "work", snapshot: &task})
			if (calls == 1) != (state == "ready") || w.turnSlotsUsed() != 0 || hasLocalClaim(w.testBinding(t, task.ID())) {
				t.Fatal("stranded slot or adopted a claim")
			}
		})
	}
}

func TestLeadDisappearsAndReplyRacesPromotion(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: noSession, "window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"other","layers":[]}]}`}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	noteServer(t, w.App)
	clearLease(r)
	r.SetString("board_role", "lead")
	r.SetString("board_running", "true")
	r.SetNull("board_task_id")
	r.SetNull("board_task_state")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.Reconcile()
	if status(t, r) != "closed" || w.turnSlotsUsed() != 0 || s.called("window ls") != 2 {
		t.Fatalf("missing Lead not reconciled: %v %s slots %d", s.calls, status(t, r), w.turnSlotsUsed())
	}
	reads := 0
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "read msg_running --json" {
			t.Fatal(args)
		}
		reads++
		return []byte(`{"id":"msg_running","channel":"work","task":{"state":"claimed","epoch":2,"claim":{"actor":"another","until":"2099-01-01T00:00:00Z"}}}`), nil
	}
	if err := w.notifyReply(w.testBinding(t, r.Str("board_thread")), ""); err != nil {
		t.Fatal(err)
	}
	if reads != 1 || s.called("new") != 0 || s.called("send") != 0 {
		t.Fatal("unverified resume")
	}
}

func TestWorkerChangedDuringCheckout(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_profile", "rex/one")
	r.SetString("status", "pending")
	r.SetString("agent", "fx")
	r.SetNull("branch")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	checked := false
	w.board.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "tasks":
			if args[1] != "claim" {
				t.Fatal(args)
			}
			return []byte(`{"task":{"id":"msg_running","channel":"work","task":{"owner":"local","for":"local+rex/one","state":"claimed","epoch":1,"claim":{"actor":"local+rex/one","until":"2099-01-01T00:00:00Z"}}}}`), nil
		case "read":
			if !exists(r.Str("path")) {
				t.Fatal("recheck ran before checkout")
			}
			checked = true
			return []byte(`{"id":"msg_running","channel":"work","task":{"owner":"local","for":"local+rex/one","state":"claimed","epoch":2,"claim":{"actor":"local+rex/one","until":"2099-01-01T00:00:00Z"}}}`), nil
		}
		t.Fatal(args)
		return nil, nil
	}
	task := board.TaskView{Message: board.Message{ID: r.Str("board_thread"), Channel: "work"}, Task: board.Task{Owner: "local", For: "local+rex/one", State: "ready"}}
	if err := w.processBoardTask(task); err == nil || !checked || s.called("new") != 0 {
		t.Fatalf("stale launch: checked %v, err %v", checked, err)
	}
}

func TestInterruptedPreparedCheckout(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	r.SetString("status", "pending")
	r.SetString("agent", "fx")
	r.SetString("board_reserved", "true")
	r.SetString("board_running", "false")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", r.Str("repo"), "worktree", "add", "-q", "-b", r.Str("branch"), dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if err := os.WriteFile(dir+"/edits", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	launches := 0
	w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			launches++
			if !strings.Contains(strings.Join(args, " "), "Read the whole task") {
				t.Fatal("resumed a nonexistent conversation")
			}
			return []byte(`{"session_id":"s1","initial_windows":[{"window_id":"w1"}]}`), true
		}
		return nil, false
	}}
	r.SetString("board_source_commit", "wrong")
	if w.preparedCheckout(r) {
		t.Fatal("accepted unrelated implementation")
	}
	if err := w.openWorker(r); err != nil {
		t.Fatal(err)
	}
	if launches != 1 || status(t, r) != "active" {
		t.Fatal("did not reuse verified checkout")
	}
	if data, err := os.ReadFile(dir + "/edits"); err != nil || string(data) != "keep" {
		t.Fatal("lost edits")
	}
}

func TestResumeReadRetryAndFreshStart(t *testing.T) {
	s := &standIn{answers: map[string]string{ls: noSession, "window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`, "window close -s s9 w9": ""}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_role", "lead")
	r.SetString("board_need_prompt", "true")
	r.SetString("board_reserved", "true")
	r.SetNull("board_task_id")
	r.SetNull("board_task_state")
	r.SetString("agent", "fx")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.board.client.Run = func(context.Context, ...string) ([]byte, error) { return nil, context.DeadlineExceeded }
	if _, ok := w.resumeAllowed(r); ok || !w.board.retries[r.Str("board_thread")] || w.turnSlotsUsed() != 1 {
		t.Fatal("failed read did not retain pending prompt")
	}
	w.board.client.Run = func(context.Context, ...string) ([]byte, error) {
		return []byte(`{"id":"msg_running","channel":"work"}`), nil
	}
	if err := w.restartManagedBinding(r); err == nil {
		t.Fatal("expected first Rex launch to fail")
	}
	cur := w.testBinding(t, r.Str("board_thread"))
	if cur.Str("status") != "closed" || cur.Str("board_need_prompt") == "true" || cur.Str("board_fresh") != "true" {
		t.Fatal("closed record still waits for a pane")
	}
	w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			if !strings.Contains(strings.Join(args, " "), "persistent Lead") {
				t.Fatal("retried broken resume")
			}
			return []byte(`{"session_id":"s1","initial_windows":[{"window_id":"w1"}]}`), true
		}
		return nil, false
	}}
	w.handleBoard(boardInput{channel: "work", retryID: r.Str("board_thread")})
	if status(t, r) != "active" {
		t.Fatal("retry failed to start fresh")
	}
}

func TestBoardStatusOrderAcrossReconnect(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_role", "lead")
	r.SetString("board_running", "true")
	r.SetString("board_turn_at", "2026-12-12T15:28:53.122Z")
	r.SetString("board_block", "main")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	view := rex.View{Windows: []rex.Window{{ID: "w9", Layers: []rex.Layer{{Kind: "tiled", Blocks: []rex.Block{{ID: "main"}}}}}}}
	w.views["s9"] = view
	report := func(state, stamp string, slots int) {
		t.Helper()
		w.boardAgentStatus("s9", "main", r, rex.Status{State: state, UpdatedAt: stamp})
		if got := w.turnSlotsUsed(); got != slots {
			t.Fatalf("%s at %q: slots=%d want %d", state, stamp, got, slots)
		}
	}
	report("idle", "", 1)
	report("done", "2026-12-12T15:28:53.121Z", 1)
	report("idle", "2026-12-12T15:28:53.122Z", 1)
	report("working", "2026-12-12T15:28:53.124Z", 1)
	report("done", "2026-12-12T15:28:53.123Z", 1)
	report("done", "2026-12-12T15:28:53.125Z", 0)
	w = w.App.newWatcher()
	w.views["s9"] = view
	report("working", "2026-12-12T15:28:53.124Z", 0)
	report("working", "2026-12-12T15:28:53.126Z", 1)
	if err := records.Update(r.File, func(cur *records.Record) { cur.SetString("board_turn_at", "2026-12-12T15:28:53.130Z") }); err != nil {
		t.Fatal(err)
	}
	report("done", "2026-12-12T15:28:53.129Z", 1)
	report("idle", "2026-12-12T15:28:53.131Z", 0)
}

func TestWorkerNoticeAfterReconnect(t *testing.T) {
	s := &standIn{}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	r.SetString("board_running", "false")
	r.SetString("board_pending_notice", "true")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	w.resync()
	id := r.Str("board_thread")
	if !w.board.retries[id] {
		t.Fatal("missed durable notice")
	}
	before := s.called(view("s9"))
	w.handleBoard(boardInput{channel: "work", retryID: id})
	// Rex cannot confirm the pane. The retry must reach delivery and
	// preserve the notice through this second failure.
	if s.called(view("s9")) <= before || !w.board.retries[id] || w.testBinding(t, id).Str("board_pending_notice") != "true" {
		t.Fatal("lost worker notice after reconnect")
	}
}

func TestForeignClaimDuringLeadResume(t *testing.T) {
	s := &standIn{answers: map[string]string{ls: noSession, "window ls -s s9 --json": `{"revision":1,"session_id":"s9","windows":[{"window_id":"w9","layers":[]},{"window_id":"other","layers":[]}]}`, "window close -s s9 w9": ""}}
	w, r := testBoardWatcher(t, s, 1)
	defer w.board.Stop()
	clearLease(r)
	r.SetString("board_role", "lead")
	r.SetString("board_need_prompt", "true")
	r.SetString("board_reserved", "true")
	r.SetNull("board_task_id")
	r.SetNull("board_task_state")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	run := w.board.client.Run
	w.board.client.Run = func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "read" {
			return []byte(`{"id":"msg_running","channel":"work","task":{"state":"claimed","epoch":2,"claim":{"actor":"another","until":"2099-01-01T00:00:00Z"}}}`), nil
		}
		return run(ctx, args...)
	}
	if _, ok := w.resumeAllowed(r); ok || w.turnSlotsUsed() != 0 || status(t, r) != "closed" || s.called("window close -s s9 w9") != 1 || s.called("send") != 0 {
		t.Fatal("unowned resume retained its reservation")
	}
}

func TestBoardReplyUsesRootMessageID(t *testing.T) {
	const id = "msg_example_1"
	for _, prompt := range []string{leadPrompt("work", id, ""), workerPrompt(id), wakePrompt(id)} {
		if !strings.Contains(prompt, "vercel board reply "+id+" 'message' --json") || strings.Contains(prompt, "--profile") {
			t.Fatal("reply needs the exact root message ID and inherited profile")
		}
	}
}
