package commands

import (
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func TestBoardLaunchBarrier(t *testing.T) {
	for _, boundary := range []string{"published", "before-publication", "lease-lost", "lost-response"} {
		t.Run(boundary, func(t *testing.T) {
			w, r := testBoardWatcher(t, &standIn{}, 1)
			defer w.board.Stop()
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
			if w.reconcileDelivery(cur, "other", fresh) ||
				w.reconcileDelivery(cur, "b9", rex.Status{State: "idle", UpdatedAt: fresh.UpdatedAt}) ||
				w.reconcileDelivery(cur, "b9", rex.Status{State: "working", UpdatedAt: at.Add(-time.Second).Format(time.RFC3339Nano)}) {
				t.Fatal("unrelated activity accepted")
			}
			if !w.reconcileDelivery(cur, "b9", fresh) {
				t.Fatal("missed matching pane activity")
			}
			next := w.bindingByThread(id)
			if sends != 1 || deliveryPending(next) || next.Str("board_notice_id") != "reply-2" || next.Str("board_pending_notice") != "true" || holdsBoardSlot(next) != (outcome == "working") {
				t.Fatal("lost a later notice or duplicated delivery")
			}
		})
	}
}
