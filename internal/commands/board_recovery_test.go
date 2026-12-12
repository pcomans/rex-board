package commands

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func TestBoardLaunchBarrier(t *testing.T) {
	for _, boundary := range []string{"published", "before-publication", "lease-lost", "lost-response"} {
		t.Run(boundary, func(t *testing.T) {
			w, r := testBoardWatcher(t, &standIn{}, 1)
			defer w.board.Stop()
			w.board.config.Scope = "sample-team"
			r.SetString("agent", "fx")
			w.fx = t.TempDir()
			r.SetString("status", "closed")
			r.SetString("board_running", "false")
			if err := r.Write(); err != nil {
				t.Fatal(err)
			}
			var ticket string
			w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
				if args[0] == "new" {
					current, ok := records.Read(r.File)
					ticket = current.Str("board_launch")
					for _, want := range []string{"BOARD_URL=" + w.board.config.URL, "BOARD_PROFILE=worker-1", "BOARD_TASK=msg_running", "VERCEL_ORG_ID=sample-team", "FX_HOME=" + w.fx} {
						if !slices.Contains(args, want) {
							t.Fatalf("missing launch argument %q", want)
						}
					}
					if !ok || ticket == "" || !strings.Contains(strings.Join(args, " "), r.File+" "+ticket) || current.Str("status") == "active" {
						t.Fatal("Rex called without persisted launch intent")
					}
					if boundary == "lost-response" {
						return nil, false
					}
					return []byte(`{"session_id":"s2","initial_windows":[{"window_id":"w2"}]}`), true
				}
				return nil, false
			}}
			sid, wid, opened := w.openManagedWindow(r, r.Str("repo"), "repo", "task", r.Str("path"), nil)
			if ticket == "" || opened != (boundary != "lost-response") {
				t.Fatal("unexpected Rex result")
			}
			args := []string{r.File, ticket}
			switch boundary {
			case "before-publication":
				// The old Rex request may still be in flight after restart.
				w = w.App.newWatcher()
				w.resync()
				if !w.board.retries[r.Str("board_thread")] {
					t.Fatal("lost interrupted binding")
				}
			case "published", "lease-lost":
				// A one-shot label refresh can run while Rex is opening a tab.
				if st := w.App.Refresh(); st.Failed() {
					t.Fatal(st)
				}
				if cur, ok := records.Read(r.File); !ok || cur.Str("board_launch") != ticket || w.board.retries[r.Str("board_thread")] {
					t.Fatal("refresh interfered with a launch owned by the watcher")
				}
				if err := w.publishManagedTab(r, sid, wid, false); err != nil {
					t.Fatal(err)
				}
				if boundary == "lease-lost" {
					if err := records.Update(r.File, clearLease); err != nil {
						t.Fatal(err)
					}
				}
			}
			if !BoardLaunch([]string{r.File, "another-ticket"}).Failed() {
				t.Fatal("authorized wrong wrapper")
			}
			if got := !BoardLaunch(args).Failed(); got != (boundary == "published") {
				t.Fatalf("authorized=%v", got)
			}
			if !BoardLaunch(args).Failed() {
				t.Fatal("ticket could run a second agent")
			}
		})
	}
}

func TestBoardPromptRecovery(t *testing.T) {
	for _, outcome := range []string{"ack", "working", "done", "closed", "closed-with-reply"} {
		t.Run(outcome, func(t *testing.T) {
			w, r := testBoardWatcher(t, &standIn{}, 1)
			defer w.board.Stop()
			clearLease(r)
			r.SetString("board_role", "lead")
			r.SetString("board_block", "b9")
			r.SetString("board_pending_notice", "true")
			r.SetString("board_notice_id", "reply-1")
			r.SetString("board_need_prompt", "true")
			if err := r.Write(); err != nil {
				t.Fatal(err)
			}
			sends := 0
			w.rex = &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
				if args[0] != "send" {
					return nil, false
				}
				sends++
				cur, _ := records.Read(r.File)
				if !deliveryPending(cur) || !holdsBoardSlot(cur) || cur.Str("board_sent_notice") != "reply-1" || cur.Str("board_need_prompt") == "true" {
					t.Fatal("missing pre-send reservation")
				}
				return nil, outcome == "ack"
			}}
			if err := w.sendBoardPrompt(r, "b9"); err != nil {
				t.Fatal(err)
			}
			w = w.App.newWatcher()
			w.resync()
			id := r.Str("board_thread")
			if err := w.notifyReply(id, "reply-1"); err != nil {
				t.Fatal(err)
			}
			cur := w.bindingByThread(id)
			if cur.Str("board_pending_notice") == "true" || sends != 1 || !holdsBoardSlot(cur) {
				t.Fatal("replayed same reply")
			}
			if outcome == "ack" {
				if deliveryPending(cur) || cur.Str("board_running") != "true" {
					t.Fatal("lost acknowledgement")
				}
				return
			}
			if !deliveryPending(cur) {
				t.Fatal("lost pending delivery")
			}
			if outcome != "closed" {
				if err := w.notifyReply(id, "reply-2"); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(outcome, "closed") {
				if err := w.tabClosed(cur); err != nil {
					t.Fatal(err)
				}
				if next := w.bindingByThread(id); deliveryPending(next) || holdsBoardSlot(next) || (next.Str("board_need_resume") == "true") != (outcome == "closed-with-reply") {
					t.Fatal("closed pane still holds delivery")
				}
				return
			}
			at := leaseDeadline(cur.Str("board_send_at"))
			fresh := rex.Status{State: outcome, UpdatedAt: at.Add(time.Second).Format(time.RFC3339Nano)}
			if w.applyBoardStatus(cur, "other", fresh) ||
				w.applyBoardStatus(cur, "b9", rex.Status{State: "idle", UpdatedAt: fresh.UpdatedAt}) ||
				w.applyBoardStatus(cur, "b9", rex.Status{State: "working", UpdatedAt: at.Add(-time.Second).Format(time.RFC3339Nano)}) {
				t.Fatal("unrelated activity accepted")
			}
			if !w.applyBoardStatus(cur, "b9", fresh) {
				t.Fatal("missed matching pane activity")
			}
			next := w.bindingByThread(id)
			if sends != 1 || deliveryPending(next) || next.Str("board_notice_id") != "reply-2" || next.Str("board_pending_notice") != "true" || holdsBoardSlot(next) != (outcome == "working") {
				t.Fatal("lost a later notice or duplicated delivery")
			}
		})
	}
}

func TestParentNotificationReplay(t *testing.T) {
	w, parent := testBoardWatcher(t, &standIn{}, 1)
	defer w.board.Stop()
	clearLease(parent)
	parent.SetString("board_role", "lead")
	parent.SetString("board_running", "true")
	if err := parent.Write(); err != nil {
		t.Fatal(err)
	}
	task := board.TaskView{Message: board.Message{ID: "choice", Labels: map[string]string{"parent": parent.Str("board_thread")}}, Task: board.Task{State: "blocked", Epoch: 1}}
	check := func(reply string, want bool) {
		t.Helper()
		w = w.App.newWatcher()
		if err := w.notifyParent(task, reply, true); err != nil {
			t.Fatal(err)
		}
		cur, _ := records.Read(parent.File)
		if (cur.Str("board_pending_notice") == "true") != want || (cur.Str("board_decision_notice") == task.ID()) != want {
			t.Fatalf("state=%s epoch=%d reply=%q want wake=%v", task.Task.State, task.Task.Epoch, reply, want)
		}
		if err := records.Update(parent.File, consumeNotices); err != nil {
			t.Fatal(err)
		}
	}
	check("", true)
	check("", false)
	check("reply-1", true)
	check("", false)
	check("reply-1", false)
	check("reply-2", true)
	task.Task.State = "ready"
	check("", false)
	task.Task.State = "blocked"
	check("", true)
	task.Task.Epoch++
	check("", true)
	check("", false)
	task.Message.ID = "worker"
	task.Task.State = "failed"
	for _, want := range []bool{true, false} {
		if err := w.processWorkerTask(task); err != nil {
			t.Fatal(err)
		}
		cur, _ := records.Read(parent.File)
		if (cur.Str("board_pending_notice") == "true") != want || cur.Has("board_decision_notice") {
			t.Fatal("incorrect worker notification")
		}
		if err := records.Update(parent.File, consumeNotices); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestartBeforeFirstTailCheckpoint(t *testing.T) {
	a := testApp(t, &standIn{})
	cfg := board.Config{URL: "https://example.invalid", Routes: []board.Route{{Channel: "talk", Role: "lead"}}}
	transport := filepath.Join(a.home, "tail")
	// Echo the opaque --after argument back as the event ID so the test can
	// observe the replay position of the actual transport after a restart.
	if err := os.WriteFile(transport, []byte(`#!/bin/sh
while [ "$#" -gt 1 ]; do
 if [ "$1" = "--after" ]; then
  printf '{"type":"message.posted","id":"%s","cursor":"next"}\n' "$2"
  exit 0
 fi
 shift
done
exit 1
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, latest := range []string{"baseline", "later"} {
		b := newBoardRuntime(cfg)
		b.client.Vercel = transport
		b.client.Run = func(_ context.Context, args ...string) ([]byte, error) {
			if args[0] == "read" {
				return []byte(`{"threads":[],"cursor":"` + latest + `"}`), nil
			}
			return []byte(`{"tasks":[]}`), nil
		}
		select {
		case in := <-b.Start(a):
			b.Stop()
			if in.event.ID != "baseline" || b.SnapshotCursor(a, "talk") != "baseline" {
				t.Fatalf("lost first event on restart: %+v", in.event)
			}
		case <-time.After(5 * time.Second):
			b.Stop()
			t.Fatal("no replay event")
		}
		// Simulate shutdown before the handler acknowledges this event.
	}
	b := newBoardRuntime(cfg)
	defer b.Stop()
	path := filepath.Join(a.state, b.cursorFile("talk"))
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.readCursor(a, "talk"); err == nil {
		t.Fatal("empty checkpoint treated as first use")
	}
}
