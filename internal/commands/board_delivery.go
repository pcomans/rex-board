package commands

import (
	"fmt"
	"time"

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
		text = boardWakePrompt(cur) + "\r"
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

// Idle alone is also emitted on startup. It cannot establish that a
// command crossed the terminal boundary. Never infer delivery from a
// different pane, an old report, or an unrecognized process.
func (w *watcher) reconcileDelivery(r *records.Record, bid string, s rex.Status) bool {
	if bid != r.Str("board_block") || (s.State != "working" && s.State != "done") {
		return false
	}
	at := r.Str("board_send_at")
	sent, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || !leaseDeadline(s.UpdatedAt).After(sent) {
		return false
	}
	resolved := false
	err = records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_send_at") != at || cur.Str("board_block") != bid || !sameLaunchBinding(r, cur) {
			return
		}
		cur.SetNull("board_send_at")
		cur.SetString("board_turn_at", at)
		cur.SetString("board_reserved", "false")
		cur.SetString("board_running", fmt.Sprint(s.State == "working"))
		resolved = true
	})
	if err != nil {
		w.logf("Board delivery recovery: %v", err)
	}
	return err == nil && resolved
}
