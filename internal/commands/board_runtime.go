package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
)

// The watcher serializes dispatch. Lease supervision runs independently so a
// slow checkout cannot delay another worker's renewal or expiration.
type boardRuntime struct {
	config   board.Config
	identity string
	client   *board.Client
	input    chan boardInput
	ctx      context.Context
	cancel   context.CancelFunc

	mu      sync.Mutex
	started bool
	leases  map[string]*leaseGuard
	retries map[string]bool
	wg      sync.WaitGroup
}

// The event loop owns failed. Discard buffered work from a failed tail,
// including its snapshots. A replacement starts at the saved checkpoint.
// Board cursors are opaque and need not repeat byte-for-byte on replay.
type boardTail struct {
	cancel context.CancelFunc
	failed bool
}

func (t *boardTail) fail() {
	if t != nil {
		t.failed = true
		t.cancel()
	}
}

type boardInput struct {
	tail            *boardTail
	channel         string
	event           board.Event
	snapshot        *board.TaskView
	retryID         string
	capacityChanged bool
}

func boardIdentity(config board.Config) string {
	h := sha256.Sum256([]byte(config.URL + "\x00" + config.Scope))
	return hex.EncodeToString(h[:16])
}

func newBoardRuntime(config board.Config) *boardRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	return &boardRuntime{
		config: config, identity: boardIdentity(config), client: board.NewClient(config),
		input: make(chan boardInput, 256), ctx: ctx, cancel: cancel,
		leases: map[string]*leaseGuard{}, retries: map[string]bool{},
	}
}

// Stop cancels and reaps every transport tail; normal service shutdown never
// starts a Rex server or tears down unrelated tabs.
func (b *boardRuntime) Stop() {
	b.cancel()
	b.wg.Wait()
}

func bindingPath(state, identity, id string) string {
	return boardStateFile(state, identity+"\x00"+id)
}

// Directory scans also see backups and renamed records. Only the file
// addressed by this Board and root can participate in execution.
func canonicalBinding(r *records.Record) bool {
	id, identity := r.Str("board_thread"), r.Str("board_identity")
	return id != "" && identity != "" && r.File == bindingPath(filepath.Dir(r.File), identity, id)
}

func (w *watcher) bindingFile(id string) string {
	return bindingPath(w.state, w.board.identity, id)
}

// Records from before Board scoping do not prove which URL or team they
// belong to. Preserve them and avoid duplicating work for the same root.
func (w *watcher) newBinding(id string) (*records.Record, error) {
	file := w.bindingFile(id)
	for _, path := range []string{file, boardStateFile(w.state, id)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("cannot create a second binding for %s: verify existing record %s", id, path)
		}
	}
	r := records.New(file)
	r.SetString("board_identity", w.board.identity)
	return r, nil
}

func (b *boardRuntime) cursorFile(channel string) string {
	h := sha256.Sum256([]byte(b.identity + "\x00" + channel))
	return filepath.Join("board", hex.EncodeToString(h[:8])+".cursor")
}

// Never adopt an unverified binding from another connection.
func (b *boardRuntime) routed(r *records.Record) bool {
	channel := r.Str("board_channel")
	_, ok := b.config.RouteFor(channel)
	return ok && r.Str("board_identity") == b.identity && canonicalBinding(r)
}

func (b *boardRuntime) checkpoint(a *App, channel, cursor string) error {
	if cursor == "" {
		return nil
	}
	path := filepath.Join(a.state, b.cursorFile(channel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return records.WriteFile(path, []byte(cursor+"\n"))
}

// Only a missing file means first use. A failed read must never reset
// the replay point to the current end of the channel.
func (b *boardRuntime) readCursor(a *App, channel string) (string, error) {
	data, err := os.ReadFile(filepath.Join(a.state, b.cursorFile(channel)))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	cursor := strings.TrimSpace(string(data))
	if cursor == "" {
		return "", errors.New("empty Board checkpoint")
	}
	return cursor, nil
}

// Start begins one exact tail per configured channel. Repeated Rex reconnects
// don't create more Board tails.
func (b *boardRuntime) Start(a *App) <-chan boardInput {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started || b.ctx.Err() != nil {
		return b.input
	}
	b.started = true
	for _, r := range a.workspaces() {
		if b.routed(r) && rollbackPending(r) {
			b.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		}
		if b.routed(r) && hasLocalClaim(r) {
			b.startLeaseLocked(a, r)
		}
	}
	for _, route := range b.config.Routes {
		b.wg.Add(1)
		go func(channel string) {
			defer b.wg.Done()
			b.follow(a, channel)
		}(route.Channel)
	}
	return b.input
}

func (b *boardRuntime) follow(a *App, channel string) {
	ctx := b.ctx
	route, _ := b.config.RouteFor(channel)
	var initial string
	for {
		if ctx.Err() != nil {
			return
		}
		cursor, err := b.readCursor(a, channel)
		var roots []board.Message
		if err == nil && (route.Role == "lead" || (cursor == "" && initial == "")) {
			var latest string
			if route.Role == "lead" {
				roots, latest, err = b.client.Threads(ctx, channel)
			} else {
				latest, err = b.client.Cursor(ctx, channel)
			}
			if err == nil && cursor == "" && initial == "" {
				initial = latest
			}
		}
		if err == nil && cursor == "" {
			// Save the baseline before a tail or snapshot can have effects.
			// Retain it across write failures, even if newer roots appear.
			cursor = initial
			err = b.checkpoint(a, channel, cursor)
		}
		if err != nil {
			a.logf("Board %s: %v", channel, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}

		a.logf("Board %s: following saved cursor", channel)
		tailCtx, cancelTail := context.WithCancel(ctx)
		tail := &boardTail{cancel: cancelTail}
		// Open replay before reconciling: events written while current tasks are
		// listed are buffered. Listing after this cursor can duplicate a wakeup,
		// but the task binding makes that harmless.
		events, ended := b.client.Tail(tailCtx, channel, cursor)
		tasks, err := b.client.Tasks(ctx, channel)
		if err != nil {
			a.logf("Board tasks %s: %v", channel, err)
			// Keep the original replay point. Never consume newer events
			// while the baseline task listing is unavailable.
			cancelTail()
			<-ended
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		} else {
			a.logf("Board %s: reconciled %d tasks", channel, len(tasks))
			for i := range tasks {
				t := tasks[i]
				a.logf("Board %s: transport task %s state=%q", channel, t.ID(), t.Task.State)
				select {
				case b.input <- boardInput{tail: tail, channel: channel, snapshot: &t}:
				case <-ctx.Done():
					cancelTail()
					return
				}
			}
		}
		if len(roots) > 0 {
			// A channel cursor is newer than the roots returned with it. Feed
			// ordinary discussions explicitly; unlike tasks, they have no other
			// initial snapshot from Tasks above.
			for _, message := range roots {
				if message.ID == "" || message.Channel != channel || message.Deleted || message.Task != nil || message.Labels["board.task"] != "" {
					continue
				}
				e := board.Event{Type: "message.posted"}
				e.Message = &message
				select {
				case b.input <- boardInput{tail: tail, channel: channel, event: e}:
				case <-ctx.Done():
					cancelTail()
					return
				}
			}
		}
		for events != nil {
			select {
			case e, ok := <-events:
				if !ok {
					events = nil
					continue
				}
				select {
				case b.input <- boardInput{tail: tail, channel: channel, event: e}:
				case <-ctx.Done():
					cancelTail()
					return
				}
			case err := <-ended:
				if err != nil {
					a.logf("Board tail %s: %v", channel, err)
				}
				ended = nil
			}
		}
		cancelTail()
		// Disconnected paths continue from the durable checkpoint after a cheap
		// backoff. A healthy tail never causes periodic task-list polling.
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return
		}
	}
}

// handleBoard is one event-loop effect. Its cursor is committed only after the
// handler's durable local updates and idempotent dispatch succeed.
func (w *watcher) handleBoard(in boardInput) {
	rt := w.board
	if in.capacityChanged {
		w.processNextBoardTasks()
		return
	}
	if in.retryID != "" {
		delete(rt.retries, in.retryID)
		r, err := w.bindingByThread(in.retryID)
		if err != nil {
			w.logf("Board retry %s: %v", in.retryID, err)
			rt.retryTask(in.channel, in.retryID)
			return
		}
		if r != nil && rollbackPending(r) {
			if err := w.retryRollback(r); err != nil {
				w.logf("Board rollback: %v", err)
				rt.retryTask(in.channel, in.retryID)
				return
			}
			w.processNextBoardTasks()
			return
		}
		if r != nil && r.Str("status") == "active" && r.Str("board_need_prompt") == "true" {
			w.retryResume(r)
			return
		}
		if r != nil && r.Str("board_role") == "lead" {
			if err := w.dispatchLead(r); err != nil {
				w.logf("Board retry %s: %v", in.retryID, err)
			}
			return
		}
		task, err := rt.client.Task(rt.ctx, in.retryID)
		if err == nil && task.Message.Channel == in.channel {
			err = w.processBoardTask(task)
		}
		if err != nil {
			w.logf("Board retry %s: %v", in.retryID, err)
			rt.retryTask(in.channel, in.retryID)
		}
		return
	}
	if in.tail != nil && in.tail.failed {
		return // no later event may pass a failed effect's cursor
	}
	if in.snapshot != nil {
		w.logf("Board snapshot %s: %s", in.snapshot.ID(), in.snapshot.Task.State)
	} else {
		w.logf("Board event %s: %s", in.channel, in.event.Type)
	}
	if rt == nil || in.channel == "" {
		return
	}
	var err error
	if in.snapshot != nil {
		t := *in.snapshot
		if t.Message.Channel != in.channel {
			return
		}
		// A concurrent dispatch may have claimed the task while this
		// snapshot waited in the input buffer. Never fence on that stale view.
		var r *records.Record
		r, err = w.bindingByThread(t.ID())
		if err == nil && r != nil && hasLocalClaim(r) {
			t, err = rt.client.Task(rt.ctx, t.ID())
		}
		if err == nil && t.Message.Channel == in.channel {
			err = w.processBoardTask(t)
		}
	} else if id := in.event.TaskID(); id != "" {
		e := in.event
		switch e.Type {
		case "message.posted":
			err = w.processBoardMessage(in.channel, e)
		default:
			var t board.TaskView
			t, err = rt.client.Task(rt.ctx, id)
			if err == nil && t.Message.Channel == in.channel {
				err = w.processBoardTask(t)
			}
		}
	}
	if err != nil {
		in.tail.fail()
		w.logf("Board event %s %s: %v; cursor not advanced; tail will replay", in.channel, in.event.Type, err)
		return
	}
	if err := rt.checkpoint(w.App, in.channel, in.event.Cursor); err != nil {
		in.tail.fail()
		w.logf("Board cursor %s: %v", in.channel, err)
		return
	}
}

func (w *watcher) processBoardMessage(channel string, e board.Event) error {
	if e.Message == nil || e.Message.Deleted || (e.Message.Channel != "" && e.Message.Channel != channel) {
		return nil
	}
	id := e.Message.ID
	if e.Payload.Re != "" {
		id = e.Payload.Re
	}
	if id == "" {
		return errors.New("posted event has no message ID")
	}
	route, ok := w.board.config.RouteFor(channel)
	if !ok {
		return nil
	}
	if e.Message.Labels["board.task"] != "" || e.Message.Task != nil {
		t, err := w.board.client.Task(w.board.ctx, id)
		if err != nil {
			return err
		}
		if t.Message.Channel != channel {
			return nil
		}
		return w.processBoardTask(t)
	}
	if route.Role != "lead" || e.Payload.Re != "" {
		r, err := w.bindingByThread(id)
		if err != nil {
			return err
		}
		if r != nil && e.Payload.By.Profile != "" && r.Str("board_profile") == e.Payload.By.Profile {
			author := e.Payload.By.Actor
			if author == "" {
				author = e.Message.By.Actor
			}
			actor := r.Str("board_claim_actor")
			if actor == "" && author != "" {
				var err error
				actor, err = w.board.client.Actor(w.board.ctx, r.Str("board_profile"))
				if err != nil {
					return err
				}
			}
			if author != "" && actor == author {
				return nil
			}
		}
		// Decisions have no local workspace. Their replies carry the root
		// ID, but the responsible parent is a label on the root itself.
		if r == nil && e.Payload.Re != "" && route.Role == "decision" {
			t, err := w.board.client.Thread(w.board.ctx, id)
			if err != nil {
				return err
			}
			if t.Message.Channel != channel || t.Message.Deleted || t.Task.State != "blocked" || w.board.config.Role(t) != "decision" {
				return nil
			}
			return w.notifyParent(t, e.Message.ID, true)
		}
		return w.notifyReply(r, e.Message.ID)
	}
	return w.ensureLead(channel, id, "")
}

func (w *watcher) processBoardTask(t board.TaskView) error {
	if t.ID() == "" {
		return errors.New("task has no root ID")
	}
	if _, ok := w.board.config.RouteFor(t.Message.Channel); !ok {
		return nil
	}
	if t.Message.Deleted || board.Mark(t.Task.State) == "" {
		return nil
	}
	r, err := w.bindingByThread(t.ID())
	if err != nil {
		return err
	}
	if r != nil && rollbackPending(r) {
		return fmt.Errorf("waiting for unpublished tab closure")
	}
	role := w.board.config.Role(t)
	// Labels route new work. Lifecycle events still belong to the original
	// tab, even if the owner has since edited or removed the role label.
	if r != nil && r.Str("board_role") != "" && r.Str("board_role") != role {
		if t.Task.State == "ready" || t.Task.State == "claimed" {
			// Don't start a different role or re-open the old one.
			if !hasLocalClaim(r) || t.Task.HeldBy(leaseOwner(r)) {
				return nil
			}
			if err := w.syncBoardBinding(t); err != nil {
				return err
			}
			if r.Str("board_role") == "lead" {
				return w.closeLead(r)
			}
			return w.fenceWorker(r)
		}
		role = r.Str("board_role")
	}
	if role != "lead" && role != "worker" && role != "decision" {
		return nil
	}
	if err := w.syncBoardBinding(t); err != nil {
		return err
	}
	switch role {
	case "lead":
		return w.processLeadTask(t)
	case "worker":
		return w.processWorkerTask(t)
	default:
		return w.processDecisionTask(t)
	}
}

func (w *watcher) syncBoardBinding(t board.TaskView) error {
	r, err := w.bindingByThread(t.ID())
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("board_channel", t.Message.Channel)
		r.SetString("board_task_id", t.ID())
		r.SetString("board_task_state", t.Task.State)
		if hasLocalClaim(r) && !t.Task.HeldBy(leaseOwner(r)) {
			r.SetString("board_fencing", "true")
		}
		r.SetString("board_cleanup", t.Label("cleanup"))
		r.SetString("board_parent", t.Label("parent"))
		if t.Label("cleanup") == "" {
			r.SetString("board_cleanup_prompted", "false")
		}
	}); err != nil {
		return err
	}
	current, ok := records.Read(r.File)
	if !ok {
		return fmt.Errorf("cannot read updated binding for %s", t.ID())
	}
	w.relabel(current, false)
	return nil
}

func (w *watcher) bindingByThread(id string) (*records.Record, error) {
	if id == "" || w.board == nil {
		return nil, nil
	}
	file := w.bindingFile(id)
	r, err := records.Load(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Board binding %s: %w", file, err)
	}
	if r.Str("board_identity") != w.board.identity || r.Str("board_thread") != id || r.Str("board_channel") == "" {
		return nil, fmt.Errorf("invalid Board binding identity in %s", file)
	}
	if !w.board.routed(r) {
		return nil, nil
	}
	return r, nil
}
