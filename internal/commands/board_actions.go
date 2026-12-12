package commands

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
	"github.com/pcomans/rex-board/internal/rex"
)

func terminalTaskState(state string) bool {
	return state == "completed" || state == "canceled"
}

func boardName(kind, title, id string) string {
	h := sha256.Sum256([]byte(id))
	name := repos.Slugify(strings.Split(title, "\n")[0])
	if len(name) > 48 {
		name = strings.TrimRight(name[:48], "-")
	}
	if name == "" {
		name = kind
	}
	return fmt.Sprintf("%s-%s-%x", kind, name, h[:4])
}

func (w *watcher) boardAgent(t board.TaskView) (string, error) {
	name := t.Label("agent")
	if name == "" {
		name = w.board.config.DefaultAgent
	}
	list := w.loadAgents()
	if name == "" {
		for _, a := range list {
			if a.Start != "" {
				name = a.Name
				break
			}
		}
	}
	a, ok := agents.Find(list, name)
	if !ok || a.Start == "" {
		return "", fmt.Errorf("Board task %s has no runnable configured agent %q", t.ID(), name)
	}
	return name, nil
}

func (w *watcher) nextProfile(role string) string {
	used := map[string]bool{}
	for _, r := range w.workspaces() {
		if r.Str("board_profile") != "" && !terminalTaskState(r.Str("board_task_state")) {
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

func (w *watcher) turnSlotsUsed() int {
	n := 0
	for _, r := range w.workspaces() {
		if r.Str("board_thread") != "" && (r.Str("board_running") == "true" || r.Str("board_reserved") == "true") {
			n++
		}
	}
	return n
}

func (w *watcher) reserveTurn(r *records.Record) error {
	if r.Str("board_running") == "true" || r.Str("board_reserved") == "true" {
		return nil
	}
	if w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	return records.Update(r.File, func(r *records.Record) { r.SetString("board_reserved", "true") })
}

func (w *watcher) setAgentEnvironment(r *records.Record) {
	w.agentEnv = []string{"BOARD_URL=" + w.board.config.URL, "BOARD_PROFILE=" + r.Str("board_profile"), "BOARD_TASK=" + r.Str("board_task_id")}
	if w.board.config.Scope != "" {
		w.agentEnv = append(w.agentEnv, "VERCEL_ORG_ID="+w.board.config.Scope)
	}
}

func (w *watcher) restoreAgentEnvironment(old []string) { w.agentEnv = old }

func (w *watcher) ensureLead(threadID, taskID string) error {
	if r := w.bindingByThread(threadID); r != nil {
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
	control := filepath.Join(w.state, "control")
	r := records.New(w.stateFile(control, name))
	r.SetString("name", name)
	r.SetString("repo", control)
	r.SetString("path", filepath.Join(control, name))
	r.SetString("agent", agent)
	r.SetString("board_thread", threadID)
	r.SetString("board_task_id", taskID)
	r.SetString("board_role", "lead")
	r.SetString("board_profile", w.nextProfile("lead"))
	r.SetString("status", "pending")
	r.SetString("created_at", epoch.Now())
	if taskID == "" {
		r.SetString("board_conversation", "true")
	}
	if err := r.Write(); err != nil {
		return err
	}
	return w.openLead(r, false)
}

func (w *watcher) openLead(r *records.Record, resume bool) error {
	current, ok := records.Read(r.File)
	if !ok {
		return nil
	}
	r = current
	if !resume && w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil // pending until another turn ends
	}
	if err := os.MkdirAll(r.Str("path"), 0o755); err != nil {
		return err
	}
	name := r.Str("agent")
	command := agents.Words(w.agent(name).Start)
	prompt := leadPrompt(w.board.config, r.Str("board_thread"), r.Str("board_task_id"))
	if resume {
		command = agents.Words(w.agent(name).ResumeCommand(""))
	}
	if len(command) == 0 {
		return fmt.Errorf("Lead %s has no start/resume command", name)
	}
	old := w.agentEnv
	w.setAgentEnvironment(r)
	command = w.managedCommand(command)
	if !resume {
		command = append(command, prompt)
	}
	sid, wid, opened := w.openWorkspace(r.Str("repo"), r.Str("name"), r.Str("path"), command)
	w.agentEnv = old
	if !opened {
		return fmt.Errorf("couldn't open Lead tab")
	}
	return records.Update(r.File, func(r *records.Record) {
		r.SetString("status", "active")
		r.SetString("session_id", sid)
		r.SetString("window_id", wid)
		r.SetString("board_running", fmt.Sprint(!resume))
		r.SetString("board_reserved", fmt.Sprint(resume))
		r.SetString("board_need_prompt", fmt.Sprint(resume))
		if resume {
			r.SetNull("archived_at")
		}
	})
}

func (w *watcher) processWorkerTask(t board.TaskView) error {
	r := w.bindingByThread(t.ID())
	if t.Label("cleanup") == "delete" {
		if r != nil {
			return w.requestCleanup(r)
		}
		return nil
	}
	var err error
	switch t.Task.State {
	case "completed":
		if r != nil {
			err = w.archiveCompletedWorker(r)
		}
	case "blocked", "failed", "canceled":
		if r != nil {
			err = w.fenceWorker(r)
		}
	case "ready":
		err = w.startOrResumeWorker(t)
	case "claimed":
		if r != nil && r.Str("board_claim_actor") != "" && (t.Task.Claim == nil || t.Task.Claim.Actor != r.Str("board_claim_actor")) {
			return w.fenceWorker(r)
		}
		if r != nil && r.Str("board_need_resume") == "true" {
			if err := w.notifyExistingBinding(r); err != nil {
				return err
			}
			return records.Update(r.File, func(r *records.Record) { r.SetString("board_need_resume", "false") })
		}
	}
	if parent := t.Label("parent"); parent != "" && (t.Task.State == "blocked" || t.Task.State == "completed" || t.Task.State == "failed" || t.Task.State == "canceled") {
		return errors.Join(err, w.notifyBoardConversation(parent))
	}
	return err
}

func (w *watcher) startOrResumeWorker(t board.TaskView) error {
	r := w.bindingByThread(t.ID())
	if r != nil && (r.Str("board_running") == "true" || r.Str("board_reserved") == "true") {
		return nil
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
		name := boardName("task", t.Message.Text, t.ID())
		r = records.New(w.stateFile(repo, name))
		r.SetString("name", name)
		r.SetString("repo", repo)
		r.SetString("path", w.ws+"/"+w.repoKey(repo)+"/"+name)
		r.SetString("agent", agent)
		r.SetString("board_thread", t.ID())
		r.SetString("board_task_id", t.ID())
		r.SetString("board_role", "worker")
		r.SetString("board_profile", w.nextProfile("worker"))
		r.SetString("status", "pending")
		r.SetString("created_at", epoch.Now())
		if err := r.Write(); err != nil {
			return err
		}
	}
	if w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	if err := w.reserveTurn(r); err != nil {
		return err
	}
	return w.claimAndStart(r, t)
}

func (w *watcher) claimAndStart(r *records.Record, t board.TaskView) error {
	profile := r.Str("board_profile")
	if profile == "" {
		return fmt.Errorf("Board task %s has no worker profile", t.ID())
	}
	claimed, err := w.board.client.Claim(w.board.ctx, t.ID(), profile, time.Duration(w.board.config.LeaseSeconds)*time.Second)
	if err != nil {
		return records.Update(r.File, func(r *records.Record) {
			r.SetString("board_reserved", "false")
			r.SetString("board_task_state", "ready")
		})
	}
	actor := claimed.Task.Claim.Actor
	w.logf("Board claim %s: actor %s", t.ID(), actor)
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("board_task_state", "claimed")
		r.SetString("board_claim_actor", actor)
		r.SetString("board_reserved", "true")
	}); err != nil {
		return err
	}
	w.logf("Board claim %s: opening %s with %s", t.ID(), r.Str("name"), r.Str("agent"))
	return w.openWorker(r)
}

func (w *watcher) openWorker(r *records.Record) error {
	current, _ := records.Read(r.File)
	r = current
	old := w.agentEnv
	w.setAgentEnvironment(r)
	defer w.restoreAgentEnvironment(old)
	if r.Str("status") == "pending" {
		metadata := map[string]string{}
		for _, key := range []string{"board_thread", "board_task_id", "board_role", "board_profile", "board_claim_actor", "board_task_state", "board_parent", "board_cleanup"} {
			metadata[key] = r.Str(key)
		}
		base, ok := git.DefaultBranch(r.Str("repo"))
		if !ok {
			return fmt.Errorf("can't determine default branch of %s", r.Str("repo"))
		}
		st := w.openBranchWorkspace(r.Str("repo"), r.Str("name"), base, r.Str("agent"), "", workerPrompt(r.Str("board_task_id")))
		if st.Failed() {
			return fmt.Errorf("create Board worker (exit %d): %s", st.Code, st.Msg)
		}
		return records.Update(r.File, func(current *records.Record) {
			current.SetString("status", "active")
			for key, value := range metadata {
				current.SetString(key, value)
			}
			current.SetString("board_running", "true")
			current.SetString("board_reserved", "false")
			current.SetString("board_pending_notice", "false")
		})
	}
	return w.resumeManagedBinding(r)
}

func (w *watcher) processLeadTask(t board.TaskView) error {
	r := w.bindingByThread(t.ID())
	if r == nil {
		if t.Task.State == "claimed" || t.Task.State == "completed" || t.Task.State == "canceled" {
			return nil // never adopt another actor's claim or recover into a terminal parent
		}
		return w.ensureLead(t.ID(), t.ID())
	}
	if t.Task.State == "completed" || t.Task.State == "canceled" {
		return w.closeLead(r)
	}
	// A ready parent is claimed only for its post-dependency integration check.
	// Initial planning/ordinary conversation deliberately uses no worker claim.
	if t.Task.State == "ready" && (len(t.Task.Needs) > 0 || t.Task.Epoch > 0) && r.Str("board_running") != "true" && r.Str("board_reserved") != "true" {
		if err := w.reserveTurn(r); err != nil {
			return err
		}
		claimed, err := w.board.client.Claim(w.board.ctx, t.ID(), r.Str("board_profile"), time.Duration(w.board.config.LeaseSeconds)*time.Second)
		if err != nil {
			return records.Update(r.File, func(r *records.Record) { r.SetString("board_reserved", "false") })
		}
		actor := claimed.Task.Claim.Actor
		if err := records.Update(r.File, func(r *records.Record) {
			r.SetString("board_claim_actor", actor)
			r.SetString("board_task_state", "claimed")
		}); err != nil {
			return err
		}
		return w.notifyHeldBinding(r, true)
	}
	return nil
}

func (w *watcher) processDecisionTask(t board.TaskView) error {
	if parent := t.Label("parent"); parent != "" {
		return w.notifyBoardConversation(parent)
	}
	return nil
}

func (w *watcher) notifyBoardConversation(id string) error {
	r := w.bindingByThread(id)
	if r == nil {
		return nil
	}
	if err := records.Update(r.File, func(r *records.Record) { r.SetString("board_pending_notice", "true") }); err != nil {
		return err
	}
	if r.Str("board_role") == "worker" {
		t, err := w.board.client.Task(w.board.ctx, id)
		if err != nil {
			return err
		}
		if t.Task.State != "claimed" || t.Task.Claim == nil || t.Task.Claim.Actor == "" || t.Task.Claim.Actor != r.Str("board_claim_actor") {
			if parent := r.Str("board_parent"); parent != "" {
				return w.notifyBoardConversation(parent)
			}
			return nil // fenced until a ready transition and fresh claim
		}
	}
	return w.notifyExistingBinding(r)
}

func (w *watcher) notifyExistingBinding(r *records.Record) error {
	return w.notifyHeldBinding(r, false)
}

func (w *watcher) notifyHeldBinding(r *records.Record, held bool) error {
	if r.Str("board_running") == "true" || (!held && r.Str("board_reserved") == "true") {
		return nil
	}
	if !held && w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	if r.Str("status") != "active" {
		return w.resumeManagedBinding(r)
	}
	win, ok := w.rex.SessionView(r.Str("session_id"))
	if !ok {
		return fmt.Errorf("can't read managed tab")
	}
	_, ok = rexWindow(win, r.Str("window_id"))
	if !ok {
		return fmt.Errorf("managed tab isn't open")
	}
	blocks := rexWindowBlocks(win, r.Str("window_id"))
	if len(blocks) == 0 {
		return fmt.Errorf("managed tab has no agent pane")
	}
	process, ok := w.rex.PaneProcess(r.Str("session_id"), blocks[0])
	if !ok || process.Foreground == nil {
		return fmt.Errorf("can't read managed agent process")
	}
	name, _, ok := readProcessesForBoard(w, process.Foreground.PID)
	if !ok || name != r.Str("agent") {
		return w.restartManagedBinding(r)
	}
	if err := w.reserveTurn(r); err != nil {
		return err
	}
	if !w.rex.Send(r.Str("session_id"), blocks[0], wakePrompt(r.Str("board_thread"))+"\r") {
		return records.Update(r.File, func(r *records.Record) { r.SetString("board_reserved", "false") })
	}
	return records.Update(r.File, func(r *records.Record) {
		r.SetString("board_running", "true")
		r.SetString("board_reserved", "false")
		r.SetString("board_pending_notice", "false")
	})
}

func (w *watcher) resumeManagedBinding(r *records.Record) error {
	if r.Str("status") == "pending" {
		if r.Str("board_role") == "lead" {
			return w.openLead(r, false)
		}
		return fmt.Errorf("worker is pending but has no claimed startup")
	}
	return w.restartManagedBinding(r)
}

func (w *watcher) restartManagedBinding(r *records.Record) error {
	if r.Str("status") == "active" {
		if !w.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
			return fmt.Errorf("can't close managed tab before resume")
		}
		if err := records.Update(r.File, func(r *records.Record) {
			r.SetString("status", "closed")
			r.SetString("board_running", "false")
			r.SetString("board_reserved", "false")
		}); err != nil {
			return err
		}
	}
	if r.Str("board_role") == "lead" {
		return w.openLead(r, true)
	}
	if w.turnSlotsUsed() >= w.board.config.MaxActive {
		return nil
	}
	old := w.agentEnv
	w.setAgentEnvironment(r)
	defer w.restoreAgentEnvironment(old)
	if st := w.Restore([]string{id(r)}); st.Failed() {
		return fmt.Errorf("resume worker: %s", st.Msg)
	}
	return records.Update(r.File, func(r *records.Record) {
		r.SetString("board_reserved", "true")
		r.SetString("board_need_prompt", "true")
		r.SetString("board_running", "false")
	})
}

func (w *watcher) fenceWorker(r *records.Record) error {
	if r.Str("status") != "active" {
		return records.Update(r.File, func(r *records.Record) {
			r.SetString("board_running", "false")
			r.SetString("board_reserved", "false")
		})
	}
	if !w.closeWorkspace(r.Str("session_id"), r.Str("window_id")) {
		return fmt.Errorf("can't fence worker %s", r.Str("name"))
	}
	if err := records.Update(r.File, func(r *records.Record) {
		r.SetString("status", "closed")
		r.SetString("board_running", "false")
		r.SetString("board_reserved", "false")
		r.SetString("board_claim_actor", "")
	}); err != nil {
		return err
	}
	w.processNextBoardTasks()
	return nil
}

func (w *watcher) archiveCompletedWorker(r *records.Record) error {
	if r.Str("status") == "archived" || r.Str("status") == "deleted" {
		return nil
	}
	w.logf("Board worker %s: fencing for completed archive", r.Str("name"))
	if r.Str("status") == "active" {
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
		r.SetString("status", "closed")
		r.SetString("board_running", "false")
		r.SetString("board_reserved", "false")
	}); err != nil {
		return err
	}
	if !alreadyClosed {
		w.processNextBoardTasks()
	}
	return nil
}

func rexWindow(view rex.View, id string) (rex.Window, bool) {
	return rex.FindWindow(view.Windows, id)
}

func rexWindowBlocks(view rex.View, id string) []string {
	win, _ := rex.FindWindow(view.Windows, id)
	return win.Blocks()
}

func readProcessesForBoard(w *watcher, pid int) (string, []string, bool) {
	procs, ok := readProcesses()
	if !ok {
		return "", nil, false
	}
	return procs.agentIn(w.loadAgents(), pid)
}

func (w *watcher) renewBoardClaims() {
	for _, r := range w.workspaces() {
		if r.Str("board_claim_actor") == "" || r.Str("board_task_state") != "claimed" || r.Str("status") == "archived" || r.Str("status") == "deleted" {
			continue
		}
		if err := w.board.client.Renew(w.board.ctx, r.Str("board_task_id"), r.Str("board_profile"), time.Duration(w.board.config.LeaseSeconds)*time.Second); err != nil {
			t, readErr := w.board.client.Task(w.board.ctx, r.Str("board_task_id"))
			if readErr != nil {
				w.logf("Board renew %s failed (%v); lease unreadable (%v), retrying", r.Str("name"), err, readErr)
				continue
			}
			if t.Task.State != "claimed" || t.Task.Claim == nil || t.Task.Claim.Actor != r.Str("board_claim_actor") {
				w.logf("Board renew %s: claim no longer owned; fencing", r.Str("name"))
				var fenceErr error
				if r.Str("board_role") == "lead" {
					fenceErr = w.closeLead(r)
				} else {
					fenceErr = w.fenceWorker(r)
				}
				if fenceErr != nil {
					w.logf("Board fence %s: %v", r.Str("name"), fenceErr)
				}
			}
		}
	}
}
