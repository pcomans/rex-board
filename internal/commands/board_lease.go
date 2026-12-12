package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
)

func ownsLease(r *records.Record) bool {
	return r.Str("board_claim_actor") != "" && r.Str("board_task_state") == "claimed"
}

func validWorkerLease(file string) bool {
	r, ok := records.Read(file)
	return ok && leaseActive(r)
}

func leaseActive(r *records.Record) bool {
	return ownsLease(r) && leaseDeadline(r.Str("board_until")).After(time.Now())
}

func clearLease(r *records.Record) {
	r.SetNull("board_claim_actor")
	r.SetNull("board_until")
	r.SetString("board_running", "false")
	r.SetString("board_reserved", "false")
	r.SetString("board_need_prompt", "false")
	r.SetString("board_need_resume", "false")
}

func leaseDeadline(until string) time.Time {
	deadline, _ := time.Parse(time.RFC3339Nano, until)
	return deadline
}

// A claim can race another dispatcher. Re-read just this task after backoff,
// rather than repeatedly claiming a stale ready snapshot or polling all work.
func (b *boardRuntime) retryTask(channel, id string) {
	if b.retries[id] {
		return
	}
	b.retries[id] = true
	time.AfterFunc(5*time.Second, func() {
		select {
		case <-b.ctx.Done():
		case b.input <- boardInput{channel: channel, retryID: id}:
		}
	})
}

func (w *watcher) claimFailed(r *records.Record, t board.TaskView, err error) error {
	w.logf("Board claim %s: %v", t.ID(), err)
	w.board.retryTask(t.Message.Channel, t.ID())
	return records.Update(r.File, func(r *records.Record) { clearLease(r); r.SetString("board_task_state", "ready") })
}

func (w *watcher) recordClaim(r *records.Record, t board.TaskView) error {
	claim := t.Task.Claim
	if !leaseDeadline(claim.Until).After(time.Now()) {
		err := fmt.Errorf("missing or expired lease")
		if update := w.claimFailed(r, t, err); update != nil {
			return update
		}
		return err
	}
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("board_task_state", "claimed")
		r.SetString("board_claim_actor", claim.Actor)
		r.SetString("board_until", claim.Until)
		if r.Str("board_role") == "lead" {
			r.SetString("board_pending_notice", "true")
		}
		r.SetString("board_reserved", "true")
	}); err != nil {
		return err
	}
	b := w.board
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started && b.ctx.Err() == nil {
		current, ok := records.Read(r.File)
		if !ok {
			return fmt.Errorf("missing claim record")
		}
		b.startLeaseLocked(w.App, current)
	}
	return nil
}

type leaseGuard struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (b *boardRuntime) startLeaseLocked(a *App, r *records.Record) {
	if previous := b.leases[r.File]; previous != nil {
		previous.cancel()
	}
	ctx, cancel := context.WithCancel(b.ctx)
	b.leases[r.File] = &leaseGuard{ctx, cancel}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer cancel()
		b.superviseLease(ctx, a, r)
		b.mu.Lock()
		if guard := b.leases[r.File]; guard != nil && guard.ctx == ctx {
			delete(b.leases, r.File)
		}
		b.mu.Unlock()
	}()
}

// Compare both actor and deadline under the record lock. An old timer must
// never affect a tab opened under a subsequent claim by the same profile.
func sameLease(r *records.Record, actor, until string) bool {
	return ownsLease(r) && r.Str("board_claim_actor") == actor && r.Str("board_until") == until
}

func (b *boardRuntime) superviseLease(ctx context.Context, a *App, r *records.Record) {
	actor, until := r.Str("board_claim_actor"), r.Str("board_until")
	interval := time.Duration(b.config.RenewSeconds) * time.Second
	for {
		deadline := leaseDeadline(until)
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(interval, time.Until(deadline))):
		}
		current, ok := records.Read(r.File)
		if !ok || !sameLease(current, actor, until) {
			return
		}
		lost := !time.Now().Before(deadline)
		// Pending and closed workers cannot renew an idle reservation forever.
		if !lost && current.Str("status") != "active" {
			continue
		}
		if !lost {
			id := r.Str("board_task_id")
			call, cancel := context.WithDeadline(ctx, deadline)
			next, err := b.client.Renew(call, id, r.Str("board_profile"), actor, time.Duration(b.config.LeaseSeconds)*time.Second)
			if errors.Is(err, board.ErrClaimLost) {
				lost = true
			} else if err != nil {
				t, readErr := b.client.Task(call, id)
				if readErr == nil {
					lost = t.Task.State != "claimed" || t.Task.Claim == nil || t.Task.Claim.Actor != actor
					if !lost {
						next = t.Task.Claim.Until
					}
				}
				a.logf("Board renewal %s: %v", id, err)
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
			if !lost && leaseDeadline(next).After(deadline) {
				updated := false
				if err := records.Update(r.File, func(cur *records.Record) {
					if sameLease(cur, actor, until) {
						cur.SetString("board_until", next)
						updated = true
					}
				}); err == nil {
					if !updated {
						return
					}
					until = next
					continue
				}
			}
			if !lost {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err := a.expireLease(r.File, actor, until); err == nil {
			select {
			case b.input <- boardInput{capacityChanged: true}:
			case <-ctx.Done():
			}
			return
		} else {
			a.logf("Board fence %s: %v", r.Str("name"), err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (a *App) expireLease(file, actor, until string) error {
	var failure error
	err := records.Update(file, func(r *records.Record) {
		if !sameLease(r, actor, until) {
			return
		}
		if r.Str("status") == "active" {
			// Only this exact tab. Never destroy an entire session from a timer.
			if !a.leaseRex.CloseWindow(r.Str("session_id"), r.Str("window_id")) {
				failure = fmt.Errorf("could not close expired worker")
				return
			}
			r.SetString("status", "closed")
		}
		clearLease(r)
	})
	if err != nil {
		return err
	}
	return failure
}
