package commands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
	"github.com/pcomans/rex-board/internal/rex"
	"github.com/pcomans/rex-board/internal/run"
)

// ---------- closed tabs ----------
// A workspace tab closed outside Archive (the tab's close button, Close
// Session, Claude exiting) is archived if it has no unsaved work, and
// otherwise marked "closed" so Restore can reopen it as it was. Runs on
// Rex's close events and on every slow round.

// Reconcile handles closed workspace tabs, one round at a time.
func (a *App) Reconcile() { a.reconcile(a.readTabs()) }

// reconcile is Reconcile starting from what Rex said in t.
func (a *App) reconcile(t *tabs) {
	a.withLock("reconcile", func() {
		a.reconcileOnce(t)
		t = a.readTabs() // a round asked for while this one ran needs a fresh answer
	})
}

// tabs is what Rex says about its server, sessions and tabs at one moment:
// the server's instance, the session list and each session's tabs, each
// asked once, when first needed. The watcher's round shares one.
type tabs struct {
	rex      *rex.Rex
	inst     *string
	asked    bool
	sessions []rex.Session
	ok       bool
	windows  map[string]windowList
}

type windowList struct {
	list []rex.Window
	ok   bool
}

func (a *App) readTabs() *tabs { return &tabs{rex: a.rex, windows: map[string]windowList{}} }

// instance is the server's instance id, "" if Rex can't say.
func (t *tabs) instance() string {
	if t.inst == nil {
		inst := t.rex.InstanceID()
		t.inst = &inst
	}
	return *t.inst
}

func (t *tabs) list() ([]rex.Session, bool) {
	if !t.asked {
		t.sessions, t.ok = t.rex.Sessions()
		t.asked = true
	}
	return t.sessions, t.ok
}

func (t *tabs) of(sid string) ([]rex.Window, bool) {
	w, seen := t.windows[sid]
	if !seen {
		w.list, w.ok = t.rex.Windows(sid)
		t.windows[sid] = w
	}
	return w.list, w.ok
}

// state says whether a workspace tab is "open", "gone", or "unknown". It's
// "gone" only when Rex answered and the answer shows no such tab. Any
// failure is "unknown", and so is no sessions at all: that's a server that
// just started, not every tab closing.
func (t *tabs) state(sid, wid string) string {
	sessions, ok := t.list()
	if !ok || len(sessions) == 0 {
		return "unknown"
	}
	if !rex.Listed(sessions, sid) {
		return "gone"
	}
	windows, ok := t.of(sid)
	if !ok {
		return "unknown"
	}
	if _, open := rex.FindWindow(windows, wid); open {
		return "open"
	}
	return "gone"
}

// dirUse says whether any of the user's processes has its working directory
// in dir: "busy", "idle", or "unknown" if lsof fails or lists nothing. lsof
// lists only the user's processes. After a non-zero exit the list may be
// missing a process in dir, and an empty list is no answer, since lsof has a
// working directory itself.
func dirUse(dir string) string {
	out, ok := run.Output(exec.Command("lsof", "-a", "-d", "cwd", "-Fn"))
	if !ok || len(out) == 0 {
		return "unknown"
	}
	real := repos.Resolve(dir)
	for _, l := range strings.Split(string(out), "\n") {
		p, ok := strings.CutPrefix(l, "n")
		if !ok {
			continue
		}
		if p == dir || strings.HasPrefix(p, dir+"/") || p == real || strings.HasPrefix(p, real+"/") {
			return "busy"
		}
	}
	return "idle"
}

// keepFolder decides what happens to the folder of a workspace whose tab
// closed: it's kept (the workspace is "closed") unless nothing is using it
// and it has no unsaved work, or it's gone already (then it's "archived").
func keepFolder(hasDir bool, use string, saved git.State) bool {
	return hasDir && (use != "idle" || saved != git.Clean)
}

// newServer is true when the Rex server isn't the one the last round saw,
// and notes the new one. Right after the server changes, its sessions may
// still be coming back, so the round waits instead of reading missing tabs
// as closed. Not knowing counts as new.
func (a *App) newServer(inst string) bool {
	seen := a.state + "/server.instance"
	b, err := os.ReadFile(seen)
	if err == nil && strings.TrimRight(string(b), "\n") == inst {
		return false
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.logf("can't read server.instance: %v", err)
		return true
	}
	if err := writeLine(seen, inst); err != nil {
		a.logf("can't note the Rex server: %v", err)
		return true
	}
	return err == nil // a changed server waits a round; the first one noted doesn't
}

func (a *App) reconcileOnce(now *tabs) {
	inst := now.instance()
	if inst == "" || a.newServer(inst) {
		return
	}
	var candidates []*records.Record
	for _, r := range a.active() {
		if now.state(r.Str("session_id"), r.Str("window_id")) == "gone" {
			candidates = append(candidates, r)
		}
	}
	if len(candidates) == 0 {
		return
	}
	// Ask again a little later: one answer isn't enough to delete anything.
	time.Sleep(seconds("REX_BOARD_CONFIRM_SECONDS", 5))
	again := a.readTabs()
	for _, c := range candidates {
		r, ok := records.Read(c.File)
		if !ok || r.Str("status") != "active" || r.Str("window_id") != c.Str("window_id") || r.Str("session_id") != c.Str("session_id") {
			continue // archived, restored or forgotten meanwhile
		}
		name := r.Str("name")
		if tab := again.state(r.Str("session_id"), r.Str("window_id")); tab != "gone" {
			a.logf("%s: tab %s on recheck, left alone", name, tab)
			continue
		}
		if err := a.tabClosed(r); err != nil {
			a.logf("%s: tab closed, but %v; left for the next round", name, err)
		}
	}
	// A repo session left with no tabs is closed too, as Archive does.
	ents, err := os.ReadDir(a.sessions())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.logf("can't list the repo sessions: %v", err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sid := readTrim(a.sessions() + "/" + e.Name())
		if windows, ok := a.rex.Windows(sid); ok && len(windows) == 0 {
			a.rex.KillSession(sid)
		}
	}
}

// tabClosed keeps or archives a workspace whose tab has closed.
func (a *App) tabClosed(r *records.Record) error {
	name, dir, repo := r.Str("name"), r.Str("path"), r.Str("repo")
	if r.Str("board_role") == "worker" || r.Str("board_role") == "lead" {
		// A closed terminal is not a completion event. Keep the branch binding
		// and the checkout until Board authorizes archival or a new turn.
		return records.Update(r.File, func(cur *records.Record) {
			if cur.Str("window_id") != r.Str("window_id") || cur.Str("session_id") != r.Str("session_id") || cur.Str("status") != "active" {
				return
			}
			resume := !deliveryPending(cur) || cur.Str("board_pending_notice") == "true"
			closedAt(cur, "closed", epoch.Now())
			cur.SetNull("board_launch")
			cur.SetNull("board_send_at")
			cur.SetNull("board_need_prompt")
			cur.SetNull("board_block")
			cur.SetString("board_running", "false")
			cur.SetString("board_reserved", "false")
			cur.SetString("board_need_resume", fmt.Sprint(resume))
		})
	}
	if err := recordBranch(r); err != nil {
		return fmt.Errorf("can't note its branch (%v)", err)
	}
	use, work := "idle", git.Work{State: git.Clean}
	hasDir := isDir(dir)
	if hasDir {
		use, work = dirUse(dir), git.Saved(a.git, dir, r.Str("base"))
	}
	now := epoch.Now()
	if keepFolder(hasDir, use, work.State) {
		if err := records.Update(r.File, func(r *records.Record) { closedAt(r, "closed", now) }); err != nil {
			return err
		}
		saved := string(work.State)
		switch {
		case work.Op != "":
			saved += ", " + work.Op + " in progress"
		case work.Detached:
			saved += ", detached HEAD"
		}
		a.logf("%s: tab closed; folder kept (in use: %s, saved: %s)", name, use, saved)
		info("closed " + name + " (folder kept)")
		return nil
	}
	if hasDir && !git.RemoveWorktree(repo, dir) {
		return errors.New("git worktree remove failed")
	}
	if !git.Prune(repo) {
		return errors.New("git worktree prune failed")
	}
	if err := records.Update(r.File, func(r *records.Record) { closedAt(r, "archived", now) }); err != nil {
		return err
	}
	a.logf("%s: tab closed, folder idle and clean; archived", name)
	info("archived " + name)
	return nil
}

func closedAt(r *records.Record, status, at string) {
	r.SetString("status", status)
	r.SetString("archived_at", at)
	r.SetNull("session_id")
	r.SetNull("window_id")
}

// CheckClose exits 3 if closing this tab would lose unsaved workspace work,
// an operation in progress or a detached HEAD.
func (a *App) CheckClose(args []string) Status {
	wid := ""
	if len(args) > 0 {
		wid = args[0]
	}
	for _, r := range a.active() {
		if r.Str("window_id") != wid {
			continue
		}
		// Refuse on any doubt.
		if dir := r.Str("path"); isDir(dir) && git.Saved(a.git, dir, r.Str("base")).State != git.Clean {
			info(r.Str("name"))
			return Status{Code: 3}
		}
		return Status{}
	}
	return Status{}
}
