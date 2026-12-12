package commands

import (
	"fmt"

	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func (w *watcher) verifyDelivery(r *records.Record) error {
	if r.Str("board_role") == "worker" && !w.boundCheckout(r) {
		return fmt.Errorf("cannot verify worker checkout")
	}
	if (r.Str("board_role") == "worker" || r.Str("board_claim_actor") != "") && !validWorkerLease(r) {
		return fmt.Errorf("lease no longer active")
	}
	return nil
}

// boardAgentStatus tracks in-flight turns, not open tabs or claims. Unknown
// states leave the conservative prior reservation untouched. Only a known
// agent event can release the pending-resume prompt gate.
func (w *watcher) boardAgentStatus(sid, bid string, r *records.Record, s rex.Status) {
	if w.board == nil || !w.board.routed(r) {
		return
	}
	if s.State != "working" && s.State != "idle" && s.State != "done" {
		return
	}
	win, ok := w.window(sid, r.Str("window_id"))
	blocks := managedBlocks(r, win)
	if !ok || len(blocks) != 1 || blocks[0] != bid {
		return
	}
	if deliveryPending(r) || r.Str("board_block") == "" || r.Str("board_need_prompt") == "true" || w.uncertain[r.File] {
		name, known := w.foregroundAgent(sid, blocks)
		if !known || name == "" || name != r.Str("agent") {
			return
		}
	}
	needPrompt := r.Str("board_need_prompt") == "true"
	if s.State == "idle" && needPrompt {
		delete(w.uncertain, r.File)
		current, allowed := w.resumeAllowed(r)
		if !allowed {
			return
		}
		r = current
		if err := w.sendBoardPrompt(r, bid); err != nil {
			w.logf("Board delivery: %v", err)
		}
		return
	}
	if w.applyBoardStatus(r, bid, s) {
		delete(w.uncertain, r.File)
		if s.State != "working" {
			w.processNextBoardTasks()
		}
	}
}

// Both live events and reconnect snapshots must be newer than the turn
// and every report already applied to this pane. Rex timestamps describe
// when the agent reported, independent of delays in the watch loop.
func (w *watcher) applyBoardStatus(r *records.Record, bid string, s rex.Status) bool {
	if s.State != "working" && s.State != "done" && s.State != "idle" {
		return false
	}
	at := leaseDeadline(s.UpdatedAt)
	after := func(cur *records.Record, key string) bool {
		if !cur.Has(key) {
			return !at.IsZero()
		}
		previous := leaseDeadline(cur.Str(key))
		return !previous.IsZero() && at.After(previous)
	}
	fresh := func(cur *records.Record) bool {
		if cur.Str("status") != "active" || (cur.Has("board_block") && cur.Str("board_block") != bid) ||
			!after(cur, "board_status_at") {
			return false
		}
		if deliveryPending(cur) {
			// Idle is also emitted on startup and cannot prove delivery.
			return s.State != "idle" && cur.Str("board_block") == bid && after(cur, "board_send_at")
		}
		if cur.Str("board_need_prompt") == "true" {
			return false
		}
		return after(cur, "board_turn_at")
	}
	if !fresh(r) {
		return false
	}
	applied := false
	err := records.Update(r.File, func(cur *records.Record) {
		if !sameLaunchBinding(r, cur) || !fresh(cur) {
			return
		}
		if deliveryPending(cur) {
			cur.SetString("board_turn_at", cur.Str("board_send_at"))
			cur.SetNull("board_send_at")
		}
		cur.SetString("board_block", bid)
		cur.SetString("board_status_at", s.UpdatedAt)
		cur.SetString("board_reserved", "false")
		cur.SetString("board_running", fmt.Sprint(s.State == "working"))
		applied = true
	})
	if err != nil {
		w.logf("Board status: %v", err)
	}
	return err == nil && applied
}

// processNextBoardTasks fills newly available execution capacity from current
// Board state and from durable pending Lead bindings created by earlier root
// events. It does not persist a shadow queue.
func (w *watcher) processNextBoardTasks() {
	if w.board == nil {
		return
	}
	for _, r := range w.workspaces() {
		if !w.board.routed(r) {
			continue
		}
		if r.Str("board_pending_notice") == "true" && r.Str("status") != "archived" && r.Str("status") != "deleted" {
			if err := w.notifyBoardConversation(r.Str("board_thread")); err != nil {
				w.logf("Board pending notice %s: %v", r.Str("name"), err)
			}
			continue
		}
		if r.Str("board_running") == "true" || r.Str("board_reserved") == "true" {
			continue
		}
		// openLead checks capacity for a new turn. Keep scanning even at
		// capacity, since a later notice can use its owner's existing slot.
		if r.Str("status") == "pending" && r.Str("board_role") == "lead" {
			if err := w.dispatchLead(r); err != nil {
				w.logf("%s: %v", r.Str("name"), err)
			}
		}
	}
	for _, route := range w.board.config.Routes {
		if w.turnSlotsUsed() >= w.board.config.MaxActive {
			return
		}
		tasks, err := w.board.client.Tasks(w.board.ctx, route.Channel)
		if err != nil {
			w.logf("Board tasks %s: %v", route.Channel, err)
			continue
		}
		for _, t := range tasks {
			if w.turnSlotsUsed() >= w.board.config.MaxActive {
				return
			}
			if t.Task.State == "ready" {
				if err := w.processBoardTask(t); err != nil {
					w.logf("Board dispatch %s: %v", t.ID(), err)
				}
			}
		}
	}
}

// A Board read may fail after the only idle event. Recheck the exact
// managed pane instead of inferring readiness from the reservation.
func (w *watcher) retryResume(r *records.Record) {
	sid := r.Str("session_id")
	w.readView(sid)
	win, ok := w.window(sid, r.Str("window_id"))
	blocks := managedBlocks(r, win)
	if !ok || len(blocks) != 1 {
		return
	}
	name, known := w.foregroundAgent(sid, blocks)
	if !known {
		return
	}
	if name == "" && len(win.Blocks()) == 1 {
		current, allowed := w.resumeAllowed(r)
		if allowed {
			if err := w.restartManagedBinding(current); err != nil {
				w.logf("Board resume %s: %v", r.Str("name"), err)
			}
		}
		return
	}
	if name != r.Str("agent") {
		return
	}
	states, ok := w.rex.ProgramStatus(sid, blocks[0])
	if ok && len(states) == 1 && states[0].State == "idle" {
		w.boardAgentStatus(sid, blocks[0], r, states[0])
	}
}
