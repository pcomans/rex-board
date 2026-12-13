package commands

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

func (w *watcher) verifyDelivery(r *records.Record) error {
	if isTask(r) && !w.boundCheckout(r) {
		return fmt.Errorf("cannot verify worker checkout")
	}
	if (isTask(r) || r.Str("board_claim_actor") != "") && !validWorkerLease(r) {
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
	if !r.Has("board_session") && (r.Str("board_block") == "" || s.State == "done") {
		w.captureSession(r, bid)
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
		if s.State == "done" || s.State == "working" {
			cur.SetString("board_yielded", fmt.Sprint(s.State == "done"))
		}
		applied = true
	})
	if err != nil {
		w.logf("Board status: %v", err)
	}
	return err == nil && applied
}

// processNextBoardTasks fills newly available execution capacity from current
// Board state and from durable pending conversation bindings created by earlier root
// events. It does not persist a shadow queue.
func (w *watcher) processNextBoardTasks() {
	if w.board == nil {
		return
	}
	for _, r := range w.workspaces() {
		if !w.board.routed(r) {
			continue
		}
		if !isTask(r) && r.Str("board_task_state") != "" && r.Str("status") == "active" && !holdsBoardSlot(r) {
			w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
			continue
		}
		if r.Str("board_pending_notice") == "true" && r.Str("status") != "archived" && r.Str("status") != "deleted" {
			if err := w.dispatchNotice(r); err != nil {
				w.logf("Board pending notice %s: %v", r.Str("name"), err)
			}
			continue
		}
		if r.Str("board_running") == "true" || r.Str("board_reserved") == "true" {
			continue
		}
		// dispatchConversation checks capacity for a new turn. Keep scanning even at
		// capacity, since a later notice can use its owner's existing slot.
		if r.Str("status") == "pending" && !isTask(r) {
			if err := w.dispatchConversation(r); err != nil {
				w.logf("%s: %v", r.Str("name"), err)
			}
		}
	}
	for _, route := range w.board.config.Routes {
		if w.turnSlotsUsed() >= w.board.config.MaxActive {
			return
		}
		tasks, err := w.board.client.ReadyTasks(w.board.ctx, route.Channel)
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

// A floating cleanup dialog or a user's split pane cannot speak for the
// managed conversation. Never guess which split is the original terminal.
func managedBlocks(r *records.Record, win rex.Window) []string {
	var tiled []string
	for _, layer := range win.Layers {
		if layer.Kind != "tiled" {
			continue
		}
		for _, b := range layer.Blocks {
			tiled = append(tiled, b.ID)
		}
	}
	if id := r.Str("board_block"); id != "" {
		if slices.Contains(tiled, id) {
			return []string{id}
		}
		return nil
	}
	if len(tiled) != 1 {
		return nil
	}
	return tiled
}

// Only an identified agent or an idle wrapper shell is safe to act on.
func (w *watcher) foregroundAgent(sid string, blocks []string) (string, bool) {
	if len(blocks) == 0 {
		return "", false
	}
	p, ok := w.rex.PaneProcess(sid, blocks[0])
	if !ok || p.Foreground == nil {
		return "", false
	}
	pid := p.Foreground.PID
	procs, ok := readProcesses()
	if !ok || len(procs.args[pid]) == 0 {
		return "", false
	}
	name, _, found := procs.agentIn(w.loadAgents(), pid)
	return name, found || idleLoginShell(procs, pid)
}

// The managed wrapper execs the login shell with -l on exit.
// A foreground editor, a shell script or a shell with jobs is not idle.
func idleLoginShell(p processes, pid int) bool {
	args := p.args[pid]
	if len(args) != 2 || args[1] != "-l" || len(p.children[pid]) != 0 {
		return false
	}
	switch filepath.Base(args[0]) {
	case "bash", "zsh", "fish", "sh", "ksh":
		return true
	}
	return false
}

// A failed CLI resume may return to the shell without any status event.
// Recheck once with the normal post-layout snapshot, never on a polling loop.
func (w *watcher) checkResumes() {
	if w.board == nil {
		return
	}
	for _, r := range w.activeCached() {
		if r.Str("board_need_prompt") != "true" || !w.board.routed(r) {
			continue
		}
		w.retryResume(r)
	}
}
