package commands

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
)

func terminalTaskState(state string) bool {
	return state == "completed" || state == "canceled"
}

func boardName(kind, title, id string) string {
	h := sha256.Sum256([]byte(id))
	name := repos.Slugify(strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(strings.Split(title, "\n")[0]))
	if len(name) > 48 {
		name = strings.TrimRight(name[:48], "-")
	}
	if name == "" {
		name = kind
	}
	return fmt.Sprintf("%s-%s-%x", kind, name, h[:4])
}

func boardStateFile(state, id string) string {
	h := sha256.Sum256([]byte(id))
	return filepath.Join(state, fmt.Sprintf("board--%x.json", h[:10]))
}

func (w *watcher) boardAgent(t board.TaskView) (string, error) {
	name := t.Label("agent")
	if name == "" {
		name = w.board.config.DefaultAgent
	}
	list := w.loadAgents()
	if name == "" {
		for _, a := range list {
			if validManagedCommand(agents.Words(a.Start)) {
				name = a.Name
				break
			}
		}
	}
	a, ok := agents.Find(list, name)
	if !ok || !validManagedCommand(agents.Words(a.Start)) {
		return "", fmt.Errorf("Board task %s has no runnable configured agent %q", t.ID(), name)
	}
	return name, nil
}

func (w *watcher) nextProfile(role string) string {
	used := map[string]bool{}
	for _, r := range w.workspaces() {
		if r.Str("board_profile") != "" && (!terminalTaskState(r.Str("board_task_state")) || hasLocalClaim(r) || rollbackPending(r)) {
			used[r.Str("board_profile")] = true
		}
	}
	for n := 1; n <= 1024; n++ {
		name := fmt.Sprintf("%s-%d", role, n)
		if !used[name] {
			return name
		}
	}
	return ""
}

func (w *watcher) ensureLead(channel, threadID string) error {
	if r, err := w.bindingByThread(threadID); err != nil {
		return err
	} else if r != nil {
		if r.Str("status") == "pending" && r.Str("board_role") == "lead" {
			return w.dispatchLead(r)
		}
		return nil // replayed root events don't create duplicate turns
	}
	t := board.TaskView{}
	t.Message.ID = threadID
	t.Message.Text = "Board conversation"
	agent, err := w.boardAgent(t)
	if err != nil {
		return err
	}
	name := boardName("lead", "conversation", threadID)
	key := sha256.Sum256([]byte(w.board.identity + "\x00" + channel))
	control := filepath.Join(w.state, "control", fmt.Sprintf("%x", key[:10]))
	r, err := w.newBinding(threadID)
	if err != nil {
		w.logf("%v", err)
		return nil
	}
	r.SetString("board_channel", channel)
	r.SetString("name", name)
	r.SetString("repo", control)
	r.SetString("path", filepath.Join(control, name))
	r.SetString("agent", agent)
	r.SetString("board_thread", threadID)
	r.SetString("board_role", "lead")
	r.SetString("board_profile", w.nextProfile("lead"))
	r.SetString("status", "pending")
	r.SetString("created_at", epoch.Now())
	if err := r.Write(); err != nil {
		return err
	}
	return w.dispatchLead(r)
}

func (w *watcher) openLead(r *records.Record, resume bool) error {
	current, err := records.Load(r.File)
	if err != nil {
		return err
	}
	if leaseOwner(r) != leaseOwner(current) || (current.Str("board_claim_actor") != "" && !leaseActive(current)) {
		return fmt.Errorf("Lead claim changed before launch")
	}
	r = current
	if !resume && !holdsBoardSlot(r) && w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil // pending until another turn ends
	}
	if err := os.MkdirAll(r.Str("path"), 0o755); err != nil {
		return err
	}
	name := r.Str("agent")
	command := agents.Words(w.agent(name).Start)
	prompt := leadPrompt(r.Str("board_channel"), r.Str("board_thread"), r.Str("board_task_id"))
	if resume {
		command = agents.Words(w.agent(name).ResumeCommand(""))
	}
	if !validManagedCommand(command) {
		return fmt.Errorf("Lead %s has no start/resume command", name)
	}
	if !resume {
		if r.Str("board_child_notice") != "" {
			prompt += "\n" + boardWakePrompt(r)
		}
		command = append(command, prompt)
	}
	label := "control"
	if channel := r.Str("board_channel"); channel != "" {
		label += " / " + channel
	}
	sid, wid, opened := w.openManagedWindow(r, r.Str("repo"), label, r.Str("name"), r.Str("path"), command)
	if !opened {
		return fmt.Errorf("couldn't open Lead tab")
	}
	if err := w.publishManagedTab(r, sid, wid, resume); err != nil {
		return err
	}
	if resume {
		w.snapshotSoon()
	}
	return nil
}

func (w *watcher) processWorkerTask(t board.TaskView) error {
	r, err := w.bindingByThread(t.ID())
	if err != nil {
		return err
	}
	cleanup := t.Label("cleanup") == "delete"
	switch t.Task.State {
	case "completed":
		if r != nil {
			err = w.archiveCompletedWorker(r)
		}
	case "blocked", "failed", "canceled", "waiting":
		if r != nil {
			err = w.fenceWorker(r)
		}
	case "ready":
		if r != nil && hasLocalClaim(r) {
			// The previous lease ended. Stop its tab before reclaiming.
			if err := w.fenceWorker(r); err != nil {
				return err
			}
			r, err = w.bindingByThread(t.ID())
			if err != nil {
				return err
			}
		}
		if !cleanup {
			err = w.startOrResumeWorker(t, r)
		}
	case "claimed":
		if r == nil || !hasLocalClaim(r) {
			return nil
		}
		if !t.Task.HeldBy(leaseOwner(r)) {
			return w.fenceWorker(r)
		}
		if cleanup {
			return w.requestCleanup(r)
		}
		if r.Str("status") == "pending" {
			return w.openWorker(r)
		}
		if r.Str("board_reserved") == "true" && r.Str("status") != "active" {
			return w.openWorker(r)
		}
		if r.Str("board_pending_notice") == "true" && r.Str("status") == "active" && r.Str("board_need_prompt") != "true" && r.Str("board_running") != "true" {
			return w.dispatchNotice(r)
		}
		if r.Str("board_need_resume") == "true" {
			if err := w.wakeBinding(r); err != nil {
				return err
			}
			return records.Update(r.File, func(r *records.Record) { r.SetString("board_need_resume", "false") })
		}
	}
	// Board makes the parent ready after its last prerequisite. Waking it
	// on each success can start an integration turn before it has a claim.
	if t.Label("parent") != "" {
		return errors.Join(err, w.notifyParent(t, ""))
	}
	return err
}

func (w *watcher) startOrResumeWorker(t board.TaskView, r *records.Record) error {
	// Explicit local deletion leaves a tombstone, not a broken checkout.
	// Let the ready event checkpoint without recreating or claiming it.
	if r != nil && r.Str("status") == "deleted" {
		return nil
	}
	if r != nil && (r.Str("board_running") == "true" || r.Str("board_reserved") == "true") {
		return nil
	}
	profile := t.WorkerProfile()
	if profile == "" {
		return nil
	}
	if r == nil || r.Str("board_profile") != profile {
		actor, err := w.board.client.Actor(w.board.ctx, profile)
		if err != nil {
			return err
		}
		if actor != t.Task.For {
			return nil
		}
		if r != nil {
			if hasLocalClaim(r) || r.Str("status") == "active" {
				return nil
			}
			if err := records.Update(r.File, func(cur *records.Record) { cur.SetString("board_profile", profile) }); err != nil {
				return err
			}
			r.SetString("board_profile", profile)
		}
	}
	if r == nil {
		repoName := w.board.config.Repo(t)
		repo, st := w.findRepo(repoName)
		if st.Failed() && isDir(repoName) && w.board.config.PinnedRepoPath(repoName) {
			repo, st = w.addRepo(repoName)
		}
		if st.Failed() {
			w.logf("Board worker %s: %s", t.ID(), st.Msg)
			return nil
		}
		agent, err := w.boardAgent(t)
		if err != nil {
			return err
		}
		name := boardName("task", t.Message.Text, w.board.identity+"\x00"+t.ID())
		r, err = w.newBinding(t.ID())
		if err != nil {
			w.logf("%v", err)
			return nil
		}
		r.SetString("name", name)
		r.SetString("repo", repo)
		r.SetString("path", w.ws+"/"+w.repoKey(repo)+"/"+name)
		r.SetString("agent", agent)
		r.SetString("board_channel", t.Message.Channel)
		r.SetString("board_thread", t.ID())
		r.SetString("board_task_id", t.ID())
		r.SetString("board_role", "worker")
		r.SetString("board_profile", profile)
		r.SetString("board_parent", t.Label("parent"))
		r.SetString("status", "pending")
		r.SetString("created_at", epoch.Now())
	}
	if r.Str("status") == "pending" && exists(r.Str("path")) && !w.preparedCheckout(r) {
		w.logf("Board %s: interrupted checkout cannot be verified, left untouched", r.Str("name"))
		return nil
	}
	if r.Str("status") != "pending" && r.Str("status") != "archived" && !w.boundCheckout(r) {
		w.logf("Board %s: cannot verify retained checkout", r.Str("name"))
		return nil
	}
	if r.Str("status") == "pending" {
		sourceID := t.Label("source_task")
		if sourceID != "" {
			source, err := w.bindingByThread(sourceID)
			if err != nil {
				return err
			}
			// Ready can arrive before the source completion event. Never
			// block that event's cursor. Archival dispatches ready tasks
			// again after the final branch (including any WIP) is saved.
			if !slices.Contains(t.Task.Needs, sourceID) || source == nil || source.Str("board_role") != "worker" ||
				source.Str("repo") != r.Str("repo") || source.Str("board_task_state") != "completed" || source.Str("status") != "archived" ||
				source.Str("board_commit") == "" || source.Str("branch") == "" || !git.HasBranch(r.Str("repo"), source.Str("branch")) {
				w.logf("Board review %s: waiting for archived implementation dependency %s in the same repo", t.ID(), sourceID)
				return nil
			}
			r.SetString("board_source_branch", source.Str("branch"))
			r.SetString("board_source_commit", source.Str("board_commit"))
		} else if r.Str("board_source_branch") != "" {
			return nil
		}
		if err := r.Write(); err != nil {
			return err
		}
	}
	return w.claimAndStart(r, t)
}

func (w *watcher) claimAndStart(r *records.Record, t board.TaskView) error {
	cur, err := w.acquire(r, t)
	if err != nil || cur == nil {
		return err
	}
	return w.openWorker(cur)
}

func (w *watcher) openWorker(r *records.Record) error {
	current, ok := records.Read(r.File)
	if !ok {
		return fmt.Errorf("cannot read claimed binding %s", r.File)
	}
	r = current
	if r.Str("status") == "pending" && exists(r.Str("path")) {
		if !w.preparedCheckout(r) {
			w.logf("Board %s: interrupted checkout cannot be verified, left untouched", r.Str("name"))
			return nil
		}
		if err := records.Update(r.File, func(cur *records.Record) {
			cur.SetString("status", "closed")
			cur.SetString("board_fresh", "true")
		}); err != nil {
			return err
		}
		return w.openWorker(r)
	}
	if r.Str("status") == "pending" {
		base, ok := git.DefaultBranch(r.Str("repo"))
		if !ok {
			return fmt.Errorf("can't determine default branch of %s", r.Str("repo"))
		}
		st := w.createBranchWorkspace(r.Str("repo"), r.Str("name"), base, r.Str("agent"), "", workerPrompt(r.Str("board_task_id")), r)
		if st.Failed() {
			return fmt.Errorf("create Board worker (exit %d): %s", st.Code, st.Msg)
		}
		return nil
	}
	return w.restartManagedBinding(r)
}

func integrationReady(t board.TaskView) bool {
	return t.Task.State == "ready" && (len(t.Task.Needs) > 0 || t.Task.Epoch > 0)
}

func (w *watcher) processLeadTask(t board.TaskView) error {
	r, err := w.bindingByThread(t.ID())
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	if r.Str("board_claim_actor") != "" && t.Task.State != "claimed" {
		if err := w.closeLead(r); err != nil {
			return err
		}
		if t.Task.State == "ready" {
			w.board.retryTask(t.Message.Channel, t.ID())
		}
		return nil
	}
	if t.Task.State == "completed" || t.Task.State == "canceled" {
		return w.closeLead(r)
	}
	if t.Task.State == "claimed" && !t.Task.HeldBy(leaseOwner(r)) {
		if hasLocalClaim(r) || (r.Str("board_need_prompt") == "true" && t.Task.Claim != nil && t.Task.Claim.Actor != "") {
			return w.closeLead(r)
		}
		return nil
	}
	if integrationReady(t) || r.Str("status") == "pending" || (t.Task.HeldBy(leaseOwner(r)) && r.Str("board_pending_notice") == "true") {
		return w.dispatchLead(r)
	}
	return nil
}

func (w *watcher) restartManagedBinding(r *records.Record) error {
	// A verified exit before the resume prompt was delivered means the
	// preferred conversation failed to start. Do not loop on the same ID.
	fresh := r.Str("board_fresh") == "true" || r.Str("board_need_prompt") == "true"
	if r.Str("board_role") == "worker" && (!validWorkerLease(r) || (r.Str("status") != "archived" && !w.boundCheckout(r))) {
		return fmt.Errorf("cannot verify the retained worker checkout")
	}
	if r.Str("status") == "active" {
		if !w.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
			return fmt.Errorf("can't close managed tab before resume")
		}
		if err := records.Update(r.File, func(r *records.Record) {
			r.SetString("status", "closed")
			r.SetNull("board_need_prompt")
			r.SetNull("board_block")
			r.SetString("board_pending_notice", "true")
			r.SetString("board_need_resume", "true")
			if fresh {
				r.SetString("board_fresh", "true")
			}
			r.SetString("board_running", "false")
			r.SetString("board_reserved", "false")
		}); err != nil {
			return err
		}
	}
	if r.Str("board_role") == "lead" {
		err := w.openLead(r, !fresh)
		if err != nil {
			w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		}
		return err
	}
	if !holdsBoardSlot(r) && w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	var prompt string
	if fresh {
		prompt = workerPrompt(r.Str("board_task_id"))
	}
	current, ok := records.Read(r.File)
	if !ok || current.Str("board_role") != "worker" || !w.board.routed(current) || leaseOwner(current) != leaseOwner(r) || !leaseActive(current) {
		return fmt.Errorf("cannot verify worker before restore")
	}
	if st := w.restoreWorkspace(current, prompt); st.Failed() {
		w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
		return fmt.Errorf("resume worker: %s", st.Msg)
	}
	if !fresh {
		w.snapshotSoon()
	}
	return nil
}

func (w *watcher) fenceWorker(r *records.Record) error {
	if r.Str("status") != "active" {
		return records.Update(r.File, func(r *records.Record) {
			clearLease(r)
		})
	}
	if !w.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
		return fmt.Errorf("can't fence worker %s", r.Str("name"))
	}
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("status", "closed")
		clearLease(r)
	}); err != nil {
		return err
	}
	if r.Str("board_task_state") != "completed" && r.Str("board_task_state") != "ready" {
		w.processNextBoardTasks()
	}
	return nil
}

func (w *watcher) archiveCompletedWorker(r *records.Record) error {
	if r.Str("status") == "archived" || r.Str("status") == "deleted" {
		return nil
	}
	w.logf("Board worker %s: fencing for completed archive", r.Str("name"))
	if r.Str("status") == "active" || hasLocalClaim(r) {
		if err := w.fenceWorker(r); err != nil {
			return err
		}
	}
	if st := w.Archive([]string{id(r), "--yes"}); st.Failed() {
		return fmt.Errorf("archive completed worker (exit %d): %s", st.Code, st.Msg)
	}
	w.processNextBoardTasks()
	return nil
}

func (w *watcher) closeLead(r *records.Record) error {
	alreadyClosed := r.Str("status") != "active"
	if !alreadyClosed && !w.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
		return fmt.Errorf("can't close Lead tab")
	}
	if err := records.Update(r.File, func(r *records.Record) {
		clearLease(r)
		r.SetString("status", "closed")
	}); err != nil {
		return err
	}
	if !alreadyClosed {
		w.processNextBoardTasks()
	}
	return nil
}
