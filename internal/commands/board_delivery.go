package commands

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// A wake always asks for the whole thread, so one delivery can consume
// several accumulated notices. Keep the last reply ID across checkpoint
// replay, even after Rex acknowledges the send.
func consumeNotices(r *records.Record) {
	if id := r.Str("board_notice_id"); id != "" {
		r.SetString("board_sent_notice", id)
		r.SetNull("board_notice_id")
	}
	r.SetString("board_pending_notice", "false")
	r.SetNull("board_decision_notice")
}

func deliveryPending(r *records.Record) bool { return r.Has("board_send_at") }

// Reserve before crossing the Rex boundary. A failed call can mean a lost
// response, so only a new report from this pane can resolve an uncertain
// delivery. Later replies stay queued separately.
func (w *watcher) sendBoardPrompt(r *records.Record, bid string) error {
	if err := w.verifyDelivery(r); err != nil {
		return err
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	var text string
	err := records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_running") == "true" && cur.Str("board_need_prompt") != "true" {
			return
		}
		if !sameLaunchBinding(r, cur) || cur.Str("status") != "active" || rollbackPending(cur) || deliveryPending(cur) ||
			(cur.Has("board_block") && cur.Str("board_block") != bid) || cur.Str("board_need_prompt") != r.Str("board_need_prompt") {
			return
		}
		text = boardWakePrompt(cur)
		if cur.Str("agent") == "Codex" {
			// Without bracketed paste Codex can treat the final Enter
			// as part of a burst of text and leave the prompt in the editor.
			text = "\x1b[200~" + text + "\x1b[201~"
		}
		text += "\r"
		cur.SetString("board_block", bid)
		cur.SetString("board_send_at", at)
		cur.SetString("board_reserved", "true")
		cur.SetString("board_need_prompt", "false")
		consumeNotices(cur)
	})
	if err != nil {
		return err
	}
	if text == "" {
		return fmt.Errorf("Board binding changed before delivery")
	}
	if !w.rex.Send(r.Str("session_id"), bid, text) {
		w.logf("Board %s: prompt delivery uncertain, waiting for verified agent activity", r.Str("board_thread"))
		return nil
	}
	return records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_send_at") != at {
			return
		}
		cur.SetNull("board_send_at")
		cur.SetString("board_turn_at", at)
		cur.SetString("board_running", "true")
		cur.SetString("board_reserved", "false")
	})
}

func (w *watcher) processDecisionTask(t board.TaskView) error {
	return w.notifyParent(t, "", true)
}

// A listing describes a state, not a new request for attention. Remember the
// transition per child on the parent even after the pending wake is consumed.
// A later claim has its own epoch. Replies are independent of task changes.
func (w *watcher) notifyParent(t board.TaskView, reply string, decision bool) error {
	parent, err := w.bindingByThread(t.Label("parent"))
	if err != nil {
		return err
	}
	if parent == nil || parent.Str("board_role") != "lead" || terminalTaskState(parent.Str("board_task_state")) {
		return nil
	}
	key := "board_child_state_" + t.ID()
	replyKey := "board_child_reply_" + t.ID()
	if decision && t.Task.State != "blocked" {
		if !parent.Has(key) {
			return nil
		}
		return records.Update(parent.File, func(cur *records.Record) { cur.SetNull(key) })
	}
	transition := fmt.Sprintf("%s/%d", t.Task.State, t.Task.Epoch)
	if (reply == "" && parent.Str(key) == transition) || (reply != "" && parent.Str(replyKey) == reply) {
		if parent.Str("board_pending_notice") == "true" {
			return w.dispatchNotice(parent)
		}
		return nil
	}
	// Persist the reason and the pending wake together. If dispatch fails,
	// replay can retry the pending wake without creating a second one.
	if err := records.Update(parent.File, func(cur *records.Record) {
		parent = cur
		cur.SetString(key, transition)
		cur.SetString("board_pending_notice", "true")
		if reply != "" {
			cur.SetString(replyKey, reply)
		}
		if decision {
			pending := strings.Fields(cur.Str("board_decision_notice"))
			if !slices.Contains(pending, t.ID()) {
				cur.SetString("board_decision_notice", strings.Join(append(pending, t.ID()), " "))
			}
		}
	}); err != nil {
		return err
	}
	return w.dispatchNotice(parent)
}

func (w *watcher) notifyReply(r *records.Record, reply string) error {
	if r == nil || r.Str("status") == "deleted" || terminalTaskState(r.Str("board_task_state")) {
		return nil
	}
	if reply != "" && r.Str("board_sent_notice") == reply {
		return nil
	}
	if r.Str("board_pending_notice") != "true" || (reply != "" && reply != r.Str("board_notice_id")) {
		if err := records.Update(r.File, func(cur *records.Record) {
			cur.SetString("board_pending_notice", "true")
			if reply != "" {
				cur.SetString("board_notice_id", reply)
			}
		}); err != nil {
			return err
		}
		r.SetString("board_pending_notice", "true")
	}
	return w.dispatchNotice(r)
}

// Retries and capacity changes dispatch an existing notice without queuing
// it again. A fresh reply is recorded by notifyReply before reaching here.
func (w *watcher) dispatchNotice(r *records.Record) error {
	if r.Str("status") == "deleted" || terminalTaskState(r.Str("board_task_state")) || rollbackPending(r) || deliveryPending(r) {
		return nil
	}
	if r.Str("board_role") == "lead" {
		return w.dispatchLead(r)
	}
	_, turn, err := w.board.currentExecution(r)
	if err != nil {
		return err
	}
	if turn != ownedTurn {
		parent, err := w.bindingByThread(r.Str("board_parent"))
		if err != nil {
			return err
		}
		if r.Str("board_role") == "worker" && parent != nil && parent.Str("board_role") == "lead" {
			if err := w.notifyReply(parent, ""); err != nil {
				return err
			}
			return records.Update(r.File, func(r *records.Record) { r.SetString("board_pending_notice", "false") })
		}
		return nil // fenced until a ready transition and fresh claim
	}
	return w.wakeBinding(r)
}

func (w *watcher) wakeBinding(r *records.Record) error {
	// A Lead claims the integration turn before it wakes. Its reservation
	// belongs to this turn. Worker reservations are handled by openWorker.
	claimedLead := r.Str("board_role") == "lead" && hasLocalClaim(r)
	if r.Str("status") == "pending" {
		return nil
	}
	if deliveryPending(r) || r.Str("board_running") == "true" || (!claimedLead && r.Str("board_reserved") == "true") {
		return nil
	}
	if !holdsBoardSlot(r) && w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	if r.Str("status") != "active" {
		return w.restartManagedBinding(r)
	}
	win, ok := w.rex.SessionView(r.Str("session_id"))
	if !ok {
		return fmt.Errorf("can't read managed tab")
	}
	window, ok := rex.FindWindow(win.Windows, r.Str("window_id"))
	if !ok {
		return fmt.Errorf("managed tab isn't open")
	}
	blocks := managedBlocks(r, window)
	if len(blocks) == 0 {
		return fmt.Errorf("managed tab has no agent pane")
	}
	name, known := w.foregroundAgent(r.Str("session_id"), blocks)
	if !known || (name != "" && name != r.Str("agent")) {
		return fmt.Errorf("cannot verify managed agent process")
	}
	if name == "" {
		if len(window.Blocks()) != 1 {
			return fmt.Errorf("refusing to restart a shared window")
		}
		return w.restartManagedBinding(r)
	}
	return w.sendBoardPrompt(r, blocks[0])
}
