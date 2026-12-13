package commands

import (
	"fmt"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
)

// Only these transitions can produce a turn. Task events still drive
// fencing, archival and parent notifications independently of admission.
type execution int

const (
	noTurn execution = iota
	discussion
	acquireClaim
	ownedTurn
)

func (b *boardRuntime) executionFor(r *records.Record, t board.TaskView) execution {
	if !b.routed(r) || deliveryPending(r) || rollbackPending(r) || r.Str("status") == "deleted" ||
		t.ID() != r.Str("board_thread") || t.Message.Channel != r.Str("board_channel") || t.Message.Deleted {
		return noTurn
	}
	if r.Str("board_role") == "lead" && t.Task.For != "" {
		return noTurn
	}
	if r.Str("board_role") == "worker" && t.Task.For != "" && t.WorkerProfile() != r.Str("board_profile") {
		return noTurn
	}
	if hasLocalClaim(r) {
		if t.Task.HeldBy(leaseOwner(r)) && leaseActive(r) && leaseDeadline(t.Task.Claim.Until).After(time.Now()) {
			return ownedTurn
		}
		return noTurn
	}
	switch r.Str("board_role") {
	case "worker":
		if t.Task.State == "ready" && t.WorkerProfile() != "" && t.Label("cleanup") != "delete" {
			return acquireClaim
		}
	case "lead":
		switch t.Task.State {
		case "":
			if r.Str("board_task_id") == "" {
				return discussion
			}
		case "ready":
			if integrationReady(t) {
				return acquireClaim
			}
			return discussion
		case "waiting", "blocked", "failed":
			// A Lead can coordinate a dependency or answer without completing the parent.
			return discussion
		}
	}
	return noTurn
}

// Read the root even for a discussion. It may have been promoted while
// a snapshot, reply or resume was waiting in the event loop.
func (b *boardRuntime) currentExecution(r *records.Record) (board.TaskView, execution, error) {
	t, err := b.client.Thread(b.ctx, r.Str("board_thread"))
	if err != nil {
		return t, noTurn, err
	}
	return t, b.executionFor(r, t), nil
}

// Claim calls run synchronously in the single dispatcher. There is no
// interval in which a second dispatch can spend this slot. Persist the
// reservation together with its owner, never in advance of the claim.
func (w *watcher) acquire(r *records.Record, t board.TaskView) (*records.Record, error) {
	if w.board.executionFor(r, t) != acquireClaim || (!holdsBoardSlot(r) && w.turnSlotsUsed() >= w.board.config.MaxActive) {
		return nil, nil
	}
	profile := r.Str("board_profile")
	if profile == "" {
		return nil, fmt.Errorf("Board task %s has no profile", t.ID())
	}
	claimed, err := w.board.client.Claim(w.board.ctx, t.ID(), profile, time.Duration(w.board.config.LeaseSeconds)*time.Second)
	if err != nil {
		return nil, w.claimFailed(r, t, err)
	}
	// Board may have returned this task to the pool between the read
	// and the claim. Never launch or renew a claim for a different assignment.
	if r.Str("board_role") == "worker" && claimed.Task.Claim.Actor != t.Task.For {
		return nil, fmt.Errorf("Board returned an unexpected claim actor for %s", t.ID())
	}
	if claimed.Task.For != t.Task.For {
		return nil, w.board.client.Release(w.board.ctx, t.ID(), profile)
	}
	if err := w.recordClaim(r, claimed); err != nil {
		return nil, err
	}
	cur, ok := records.Read(r.File)
	if !ok {
		return nil, fmt.Errorf("missing claimed binding")
	}
	if w.board.executionFor(cur, claimed) != ownedTurn {
		return nil, fmt.Errorf("Board routing or ownership changed during claim")
	}
	return cur, nil
}

func (a *App) verifyWorkerLaunch(r *records.Record) error {
	if a.board == nil || !validWorkerLease(r) {
		return fmt.Errorf("no active worker claim")
	}
	_, turn, err := a.board.currentExecution(r)
	if err != nil {
		return err
	}
	if turn != ownedTurn || !validWorkerLease(r) {
		return board.ErrClaimLost
	}
	return nil
}

// Root events, capacity changes, retries and replies converge
// here. Only a pending binding can start without a notice or integration.
func (w *watcher) dispatchLead(r *records.Record) error {
	if deliveryPending(r) || rollbackPending(r) || r.Str("board_running") == "true" || r.Str("board_need_prompt") == "true" ||
		(!holdsBoardSlot(r) && w.turnSlotsUsed() >= w.board.config.MaxActive) {
		return nil
	}
	t, turn, err := w.board.currentExecution(r)
	if err != nil {
		w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		return err
	}
	if turn == noTurn {
		if t.Message.Channel == r.Str("board_channel") && !t.Message.Deleted && terminalTaskState(t.Task.State) {
			return w.processBoardTask(t)
		}
		return nil
	}
	if t.Task.State != "" {
		if err := w.syncBoardBinding(t, r); err != nil {
			return err
		}
	}
	if turn == acquireClaim {
		r, err = w.acquire(r, t)
		if err != nil || r == nil {
			return err
		}
	}
	if r.Str("status") == "pending" {
		return w.openLead(r, false)
	}
	if r.Str("board_pending_notice") != "true" && turn != acquireClaim {
		return nil
	}
	return w.wakeBinding(r)
}

// An idle event or failed resume can arrive after a promotion. Read the
// current owner before sending anything or replacing the resumed process.
func (w *watcher) resumeAllowed(r *records.Record) (*records.Record, bool) {
	t, turn, err := w.board.currentExecution(r)
	if err != nil {
		w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		return nil, false
	}
	if turn == noTurn && r.Str("board_role") == "lead" && t.Message.Channel == r.Str("board_channel") && !t.Message.Deleted && (t.Task.State == "claimed" || terminalTaskState(t.Task.State)) {
		if err := w.processBoardTask(t); err != nil {
			w.logf("Board resume: %v", err)
			w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		}
		return nil, false
	}
	if turn == acquireClaim && r.Str("board_role") == "lead" {
		if err := w.syncBoardBinding(t, r); err != nil {
			return nil, false
		}
		current, err := w.acquire(r, t)
		return current, err == nil && current != nil
	}
	return r, turn == discussion || turn == ownedTurn
}

// Older versions wrote a reservation before calling Board. A non-active
// record without a claim, launch rollback or prompt has no execution to
// reserve. A ready snapshot must still acquire the task normally.
func orphanReservation(r *records.Record) bool {
	return r.Str("board_reserved") == "true" && r.Str("status") != "active" &&
		!hasLocalClaim(r) && !rollbackPending(r) && r.Str("board_need_prompt") != "true" && r.Str("board_running") != "true"
}

func markTurnStarted(r *records.Record) {
	r.SetString("board_running", "true")
	r.SetString("board_turn_at", time.Now().UTC().Format(time.RFC3339Nano))
}

func (w *watcher) preparedCheckout(r *records.Record) bool {
	if r.Str("branch") != r.Str("name") || !w.boundCheckout(r) || dirUse(r.Str("path")) != "idle" {
		return false
	}
	head, _, ok := git.Head(r.Str("path"))
	if !ok {
		return false
	}
	if source := r.Str("board_source_commit"); source != "" {
		return head == source && r.Str("board_review_created") == r.Str("branch")
	}
	return true
}

// A claimed worker can be idle between turns. Its lease still consumes
// capacity, and delivering a reply to it doesn't need a second slot.
func holdsBoardSlot(r *records.Record) bool {
	return r.Str("board_thread") != "" && (r.Str("board_running") == "true" || r.Str("board_reserved") == "true" ||
		hasLocalClaim(r) || rollbackPending(r) || deliveryPending(r))
}

func (w *watcher) turnSlotsUsed() int {
	workspaces, err := w.scanWorkspaces()
	if err != nil && w.board != nil {
		w.logf("Board capacity unknown: %v", err)
		return w.board.config.MaxActive
	}
	n := 0
	for _, r := range workspaces {
		if w.uncertain[r.File] && r.Str("status") == "active" {
			return w.board.config.MaxActive
		}
		if holdsBoardSlot(r) {
			n++
		}
	}
	return n
}
