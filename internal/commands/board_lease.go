package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/records"
)

func leaseOwner(r *records.Record) board.LeaseOwner {
	epoch, _ := strconv.Atoi(r.Str("board_claim_epoch"))
	return board.LeaseOwner{Actor: r.Str("board_claim_actor"), Epoch: epoch}
}

// Keep the local reservation until Rex confirms the old execution stopped,
// even if the Board state has already advanced.
func hasLocalClaim(r *records.Record) bool {
	return r.Str("board_claim_actor") != ""
}

func ownsLease(r *records.Record) bool {
	return hasLocalClaim(r) && leaseOwner(r).Epoch > 0 && r.Str("board_task_state") == "claimed" && r.Str("board_fencing") != "true"
}

func validWorkerLease(before *records.Record) bool {
	r, ok := records.Read(before.File)
	return ok && leaseOwner(r) == leaseOwner(before) && leaseActive(r)
}

func leaseActive(r *records.Record) bool {
	return ownsLease(r) && leaseDeadline(r.Str("board_until")).After(time.Now())
}

func clearLease(r *records.Record) {
	r.SetNull("board_claim_actor")
	r.SetNull("board_claim_epoch")
	r.SetNull("board_fencing")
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
	if t.Task.Epoch <= 0 || !leaseDeadline(claim.Until).After(time.Now()) {
		err := fmt.Errorf("missing or expired lease")
		if update := w.claimFailed(r, t, err); update != nil {
			return update
		}
		return err
	}
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("board_task_state", "claimed")
		r.SetString("board_claim_actor", claim.Actor)
		r.SetInt("board_claim_epoch", t.Task.Epoch)
		r.SetNull("board_fencing")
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
		b.superviseLease(ctx, a, r, &leaseProcess{})
		b.mu.Lock()
		if guard := b.leases[r.File]; guard != nil && guard.ctx == ctx {
			delete(b.leases, r.File)
		}
		b.mu.Unlock()
	}()
}

// Compare actor, epoch and deadline under the record lock. An old timer must
// never affect a tab opened under a subsequent claim by the same profile.
func sameLease(r *records.Record, owner board.LeaseOwner, until string) bool {
	return hasLocalClaim(r) && leaseOwner(r) == owner && r.Str("board_until") == until
}

// Rex reports the wrapper as the foreground process. Track the actual
// child with a kernel exit notification so each renewal need not run ps.
// A queue belongs to one tab launch and one lease supervisor.
type leaseProcess struct {
	window string
	queue  *os.File
}

func (p *leaseProcess) close() {
	if p.queue != nil {
		p.queue.Close()
		p.queue = nil
	}
}

func (p *leaseProcess) track(pid int) bool {
	fd, err := syscall.Kqueue()
	if err != nil {
		return false
	}
	syscall.CloseOnExec(fd)
	var event syscall.Kevent_t
	syscall.SetKevent(&event, pid, syscall.EVFILT_PROC, syscall.EV_ADD)
	event.Fflags = syscall.NOTE_EXIT | syscall.NOTE_EXEC
	if _, err := syscall.Kevent(fd, []syscall.Kevent_t{event}, nil, nil); err != nil {
		syscall.Close(fd)
		return false
	}
	p.queue = os.NewFile(uintptr(fd), "agent exit")
	return true
}

func (p *leaseProcess) alive() bool {
	var event [1]syscall.Kevent_t
	n, err := syscall.Kevent(int(p.queue.Fd()), nil, event[:], &syscall.Timespec{})
	// Remember exit, even after consuming the event. A login shell (or a
	// new process reusing the PID) cannot inherit this launch's claim.
	if n > 0 {
		p.close()
	}
	return err == nil && n == 0
}

// The wrapper stays open in a login shell after an agent exits. Idle agents
// still own their slot, but a window or a last-known status is not proof of life.
// Use the independent Rex connection, never the watcher's mutable event view.
func (a *App) leaseAgentPresent(r *records.Record, p *leaseProcess) bool {
	if wid := r.Str("window_id"); wid == p.window {
		return p.queue != nil && p.alive()
	}
	p.close()
	sid, bid := r.Str("session_id"), r.Str("board_block")
	if bid == "" {
		view, ok := a.leaseRex.SessionView(sid)
		if !ok {
			return false
		}
		win, ok := rexWindow(view, r.Str("window_id"))
		blocks := managedBlocks(r, win)
		if !ok || len(blocks) != 1 {
			return false
		}
		bid = blocks[0]
	}
	proc, ok := a.leaseRex.PaneProcess(sid, bid)
	if !ok || proc.Foreground == nil || proc.Foreground.PID <= 0 {
		return false
	}
	procs, ok := readProcesses()
	if !ok {
		return false
	}
	name, pid, found := procs.agentPID(a.loadAgents(), proc.Foreground.PID)
	if !found || name != r.Str("agent") || !p.track(pid) {
		return false
	}
	p.window = r.Str("window_id")
	return p.alive()
}

// Publish the tab and its turn flags together, under the same lock used by
// expireLease. Renewal may extend the deadline during launch. Losing the
// claim must never turn a late Rex response into a new active binding.
func (a *App) publishManagedTab(before *records.Record, sid, wid string, resume bool) error {
	published := false
	err := records.Update(before.File, func(cur *records.Record) {
		for _, key := range []string{"status", "board_identity", "board_thread", "board_task_id", "board_role", "board_claim_actor", "board_claim_epoch", "session_id", "window_id"} {
			if cur.Str(key) != before.Str(key) {
				return
			}
		}
		if (cur.Str("board_role") == "worker" || cur.Str("board_claim_actor") != "") && !leaseActive(cur) {
			return
		}
		cur.SetString("status", "active")
		cur.SetString("session_id", sid)
		cur.SetString("window_id", wid)
		cur.SetNull("archived_at")
		cur.SetNull("board_block")
		cur.SetString("board_running", fmt.Sprint(!resume))
		cur.SetString("board_reserved", fmt.Sprint(resume))
		cur.SetString("board_need_prompt", fmt.Sprint(resume))
		cur.SetNull("board_need_resume")
		cur.SetNull("board_fresh")
		if cur.Str("board_role") == "worker" {
			cur.SetString("last_active", epoch.Now())
		}
		if !resume {
			markTurnStarted(cur)
			cur.SetNull("board_decision_notice")
			cur.SetString("board_pending_notice", "false")
		}
		published = true
	})
	if err == nil && published {
		return nil
	}
	if err == nil {
		err = errors.New("Board binding or claim changed during launch")
	}
	if closeErr := a.rollbackBoardTab(before, sid, wid); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
}

// The launch lost its claim before publication. Keep the exact rejected
// tab separate from the binding, which may already describe a newer claim.
func (a *App) rollbackBoardTab(r *records.Record, sid, wid string) error {
	if a.rex.CloseWindow(sid, wid) {
		return nil
	}
	err := records.Update(r.File, func(cur *records.Record) {
		cur.SetString("board_rollback_session", sid)
		cur.SetString("board_rollback_window", wid)
	})
	if a.board != nil {
		a.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
	}
	return errors.Join(fmt.Errorf("could not close unpublished tab %s in %s", wid, sid), err)
}

func rollbackPending(r *records.Record) bool {
	return r.Str("board_rollback_window") != ""
}

func (w *watcher) retryRollback(r *records.Record) error {
	sid, wid := r.Str("board_rollback_session"), r.Str("board_rollback_window")
	if !w.rex.CloseWindow(sid, wid) && w.readTabs().state(sid, wid) != "gone" {
		return fmt.Errorf("cannot confirm closure of unpublished tab %s in %s", wid, sid)
	}
	return records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_rollback_session") == sid && cur.Str("board_rollback_window") == wid {
			cur.SetNull("board_rollback_session")
			cur.SetNull("board_rollback_window")
		}
	})
}

func (b *boardRuntime) superviseLease(ctx context.Context, a *App, r *records.Record, process *leaseProcess) {
	defer process.close()
	unverified := false
	owner, until := leaseOwner(r), r.Str("board_until")
	interval := time.Duration(b.config.RenewSeconds) * time.Second
	for {
		deadline := leaseDeadline(until)
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(interval, time.Until(deadline))):
		}
		current, ok := records.Read(r.File)
		if !ok || !sameLease(current, owner, until) {
			return
		}
		lost := !ownsLease(current) || !time.Now().Before(deadline)
		// Pending and closed workers cannot renew an idle reservation forever.
		if !lost && current.Str("status") != "active" {
			continue
		}
		if !lost {
			id := r.Str("board_task_id")
			if !a.leaseAgentPresent(current, process) {
				if !unverified {
					a.logf("Board %s: cannot verify live agent, suspending renewal until the agent is verified or the lease expires", id)
				}
				unverified = true
				continue
			}
			unverified = false
			call, cancel := context.WithDeadline(ctx, deadline)
			next, err := b.client.Renew(call, id, r.Str("board_profile"), owner, time.Duration(b.config.LeaseSeconds)*time.Second)
			if errors.Is(err, board.ErrClaimLost) {
				lost = true
			} else if err != nil {
				t, readErr := b.client.Task(call, id)
				if readErr == nil {
					lost = !t.Task.HeldBy(owner)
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
					if !sameLease(cur, owner, until) {
						return
					}
					if !ownsLease(cur) {
						lost = true
						return
					}

					cur.SetString("board_until", next)
					updated = true
				}); err == nil {
					if updated {
						until = next
						continue
					}
					if !lost {
						return
					}
				}
			}
			if !lost {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err := a.expireLease(r.File, owner, until); err == nil {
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

func (a *App) expireLease(file string, owner board.LeaseOwner, until string) error {
	var failure error
	err := records.Update(file, func(r *records.Record) {
		if !sameLease(r, owner, until) {
			return
		}
		if r.Str("status") == "active" {
			// Only this exact tab. Never destroy an entire session from a timer.
			if !a.leaseRex.CloseWindow(r.Str("session_id"), r.Str("window_id")) {
				r.SetString("board_fencing", "true")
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
