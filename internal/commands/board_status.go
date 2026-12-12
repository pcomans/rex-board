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
	if (r.Str("board_role") == "worker" || r.Str("board_claim_actor") != "") && !validWorkerLease(r.File) {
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
	if r.Str("board_block") == "" || r.Str("board_need_prompt") == "true" || w.uncertain[r.File] {
		name, known := w.foregroundAgent(sid, blocks)
		if !known || name == "" || name != r.Str("agent") {
			return
		}
		if r.Str("board_block") == "" {
			if err := records.Update(r.File, func(cur *records.Record) { cur.SetString("board_block", bid) }); err != nil {
				return
			}
		}
	}
	delete(w.uncertain, r.File)
	needPrompt := r.Str("board_need_prompt") == "true"
	if s.State == "idle" && needPrompt {
		if r.Str("board_role") == "worker" || r.Str("board_claim_actor") != "" {
			task, err := w.board.client.Task(w.board.ctx, r.Str("board_task_id"))
			if err != nil || task.Task.State != "claimed" || task.Task.Claim == nil || task.Task.Claim.Actor == "" || task.Task.Claim.Actor != r.Str("board_claim_actor") {
				return
			}
		}
		if err := w.verifyDelivery(r); err != nil {
			w.logf("Board delivery: %v", err)
			return
		}
		if !w.rex.Send(sid, bid, boardWakePrompt(r)+"\r") {
			w.logf("%s: agent ready, but Board wakeup wasn't taken", r.Str("name"))
			return
		}
		if err := records.Update(r.File, func(r *records.Record) {
			r.SetString("board_need_prompt", "false")
			r.SetString("board_running", "true")
			r.SetString("board_reserved", "false")
			r.SetString("board_pending_notice", "false")
			r.SetNull("board_decision_notice")
		}); err != nil {
			w.logf("%s: %v", r.File, err)
		}
		return
	}
	switch s.State {
	case "working":
		_ = records.Update(r.File, func(r *records.Record) {
			r.SetString("board_running", "true")
			r.SetString("board_reserved", "false")
		})
	case "idle", "done":
		if needPrompt {
			return
		}
		_ = records.Update(r.File, func(r *records.Record) {
			r.SetString("board_running", "false")
			r.SetString("board_reserved", "false")
		})
		w.processNextBoardTasks()
	}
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
			if err := w.openLead(r, false); err != nil {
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
