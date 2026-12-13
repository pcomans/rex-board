package commands

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/lock"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
	"github.com/pcomans/rex-board/internal/rex"
	"github.com/pcomans/rex-board/internal/run"
)

// ---------- resuming agents after a restart ----------
// Rex restores sessions, tabs and panes across a server restart (same IDs,
// same folders), but each pane comes back as a fresh shell. rex-board
// remembers which panes were running an agent and, after a restart, offers
// to resume each one in its pane.

// A saved list of panes: snapshot.json, revive.json, revive.declined.json.
type paneList struct {
	Instance string `json:"instance"`
	SavedAt  string `json:"saved_at"`
	Panes    []pane `json:"panes"`
}

type pane struct {
	SessionID    string  `json:"session_id"`
	BlockID      string  `json:"block_id"`
	Where        string  `json:"where"`
	Cwd          string  `json:"cwd"`
	Agent        string  `json:"agent"`
	Conversation *string `json:"conversation"` // null when the command line didn't say
}

// readPanes reads a saved list. ok is false if it's missing; err is set if
// it can't be read.
func readPanes(file string) (l paneList, ok bool, err error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return paneList{}, false, nil
	}
	if err != nil {
		return paneList{}, false, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return paneList{}, false, fmt.Errorf("%s: %w", file, err)
	}
	return l, true, nil
}

func writePanes(file string, l paneList) error {
	if l.Panes == nil {
		l.Panes = []pane{}
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return records.WriteFile(file, append(b, '\n'))
}

// reviveCheck sets the saved list aside for the prompt if it came from
// another server instance: the server restarted, and the new server's saves
// mustn't replace it. A newer restart replaces a list still waiting from an
// older one: what ran just before this restart is what matters. inst is the
// running server's instance.
func (a *App) reviveCheck(inst string) {
	saved, ok, err := readPanes(a.snapshot())
	if err != nil {
		a.logf("can't read the saved panes: %v", err)
		return
	}
	if !ok {
		return
	}
	if saved.Instance == inst {
		return
	}
	if len(saved.Panes) > 0 {
		err = os.Rename(a.snapshot(), a.revive())
	} else {
		err = os.Remove(a.snapshot())
	}
	if err != nil {
		a.logf("can't set the saved panes aside: %v", err)
	}
}

// sessionSaved says which sessions to save. Tests restrict this with
// REX_BOARD_ONLY_SESSIONS=<prefix>; otherwise test sessions (rex-board-test-*)
// are skipped.
func sessionSaved(label string) bool {
	if only := os.Getenv("REX_BOARD_ONLY_SESSIONS"); only != "" {
		return strings.HasPrefix(label, only)
	}
	return !strings.HasPrefix(label, "rex-board-test-")
}

// processes is the machine's process table: each process's children and
// command line.
type processes struct {
	children map[int][]int
	args     map[int][]string
}

// readProcesses lists every process, with one ps.
func readProcesses() (processes, bool) {
	out, ok := run.Output(exec.Command("ps", "-axo", "pid=,ppid=,args="))
	if !ok {
		return processes{}, false
	}
	return parseProcesses(string(out)), true
}

func parseProcesses(out string) processes {
	p := processes{children: map[int][]int{}, args: map[int][]string{}}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		p.children[ppid] = append(p.children[ppid], pid)
		_, rest, _ := strings.Cut(strings.TrimLeft(l, " "), f[0])
		_, rest, _ = strings.Cut(strings.TrimLeft(rest, " "), f[1])
		p.args[pid] = agents.Words(strings.TrimLeft(rest, " "))
	}
	return p
}

// agentIn finds the configured agent running in a pane: the pane's process
// or one or two levels below it (workspace tabs run the agent under a small
// wrapper). It returns the agent's name and command line.
func (p processes) agentIn(list []agents.Agent, pid int) (name string, args []string, ok bool) {
	name, q, ok := p.agentPID(list, pid)
	return name, p.args[q], ok
}

func (p processes) agentPID(list []agents.Agent, pid int) (string, int, bool) {
	programs := agents.Programs(list)
	pids := append([]int{pid}, p.children[pid]...)
	for _, c := range p.children[pid] {
		pids = append(pids, p.children[c]...)
	}
	for _, q := range pids {
		if name, ok := agents.InPane(programs, p.args[q]); ok {
			return name, q, true
		}
	}
	return "", 0, false
}

// Snapshot saves which panes run an agent.
func (a *App) Snapshot() { a.saveSnapshot(a.readTabs()) }

// saveSnapshot is Snapshot starting from what Rex said in t.
func (a *App) saveSnapshot(t *tabs) {
	a.withLock("snapshot", func() {
		a.snapshotOnce(t)
		t = a.readTabs() // a save asked for while this one ran needs a fresh answer
	})
}

func (a *App) snapshotOnce(t *tabs) {
	inst := t.instance()
	if inst == "" {
		return
	}
	a.reviveCheck(inst)
	prev, _, err := readPanes(a.snapshot())
	if err != nil {
		a.logf("can't read the saved panes: %v", err)
		return
	}
	sessions, ok := t.list()
	if !ok {
		return
	}
	procs, ok := readProcesses()
	if !ok {
		return
	}
	list := a.loadAgents()
	// Only the Board watcher can verify assignments and restore managed tabs.
	managed := make(map[[2]string]bool)
	for _, r := range a.active() {
		if r.Has("board_thread") {
			managed[[2]string{r.Str("session_id"), r.Str("window_id")}] = true
		}
	}
	var panes []pane
	for _, s := range sessions {
		if !sessionSaved(s.Label) {
			continue
		}
		// A session that can't be read aborts the save: a partial list is
		// worse than the last one. A pane that can't answer keeps its last entry.
		view, ok := a.rex.SessionView(s.ID)
		if !ok {
			return
		}
		for _, w := range view.Windows {
			if managed[[2]string{s.ID, w.ID}] {
				continue
			}
			for _, l := range w.Layers {
				if l.Kind != "tiled" {
					continue
				}
				for _, b := range l.Blocks {
					p, ok := a.rex.PaneProcess(s.ID, b.ID)
					if !ok {
						for _, old := range prev.Panes {
							if old.BlockID == b.ID {
								panes = append(panes, old)
							}
						}
						continue
					}
					if p.Foreground == nil || p.Foreground.PID == 0 {
						continue
					}
					name, args, ok := procs.agentIn(list, p.Foreground.PID)
					if !ok {
						continue
					}
					var conv *string
					ag, _ := agents.Find(list, name)
					if c := ag.SessionFromArgs(args); c != "" {
						conv = &c
					}
					tab, _, _ := strings.Cut(w.Label, " · ")
					tab = trimWorkspaceMark(tab)
					panes = append(panes, pane{s.ID, b.ID, s.Label + " / " + tab, p.Cwd(), name, conv})
				}
			}
		}
	}
	if err := writePanes(a.snapshot(), paneList{inst, epoch.Now(), panes}); err != nil {
		a.logf("can't save the panes: %v", err)
	}
}

// reviveAgent is the agent a saved pane ran: Claude Code for lists saved
// before agents were configurable.
func reviveAgent(p pane) string {
	if p.Agent == "" || p.Agent == "claude" {
		return "Claude Code"
	}
	return p.Agent
}

// reviveDecision says what to type into a saved pane to resume its agent,
// or why it's skipped. A pane is used only if Rex brought it back in the same
// folder and it's sitting at a shell, so nothing is typed into a pane that's
// busy or now holds something else. resumedIn maps each known session
// (agent and id) already resumed to where.
func reviveDecision(p pane, proc rex.Process, answered bool, ag agents.Agent, resumedIn map[string]string) (line, skip string) {
	if p.Conversation != nil {
		if where := resumedIn[reviveAgent(p)+" "+*p.Conversation]; where != "" {
			return "", "that session is resumed in " + where + "."
		}
	}
	if !answered {
		return "", "the pane is gone."
	}
	if repos.Resolve(proc.Cwd()) != repos.Resolve(p.Cwd) {
		return "", "it's in a different folder now."
	}
	argv0 := ""
	if proc.Foreground != nil {
		argv0 = strings.TrimPrefix(lastPart(proc.Foreground.Argv0), "-")
	}
	switch argv0 {
	case "zsh", "bash", "fish", "sh":
	default:
		return "", "something is running there."
	}
	conv := ""
	if p.Conversation != nil {
		conv = *p.Conversation
	}
	if line = ag.ResumeCommand(conv); line == "" {
		return "", reviveAgent(p) + " has no resume command."
	}
	return line, ""
}

// Revive resumes the agent in each pane that ran it before the restart. The
// list is removed once every pane has been handled: resumed, or skipped for
// good. Panes whose resume couldn't be sent stay in it, for another try.
func (a *App) Revive(args []string) Status {
	file := ""
	if len(args) > 0 {
		file = args[0]
	}
	if file == "" {
		file = a.declined()
		if exists(a.revive()) {
			file = a.revive()
		}
	}
	saved, ok, err := readPanes(file)
	if err != nil {
		return failure(err)
	}
	if !ok {
		return refuse("no saved panes to resume")
	}
	list := a.loadAgents()
	resumed := 0
	var unsent []pane
	resumedIn := map[string]string{}
	for _, p := range saved.Panes {
		name := reviveAgent(p)
		ag, _ := agents.Find(list, name)
		proc, answered := a.rex.PaneProcess(p.SessionID, p.BlockID)
		line, skip := reviveDecision(p, proc, answered, ag, resumedIn)
		if skip != "" {
			infof("Skipped %s: %s", p.Where, skip)
			continue
		}
		if !a.rex.Send(p.SessionID, p.BlockID, line+"\r") {
			infof("Couldn't resume %s in %s: Rex didn't take the command.", name, p.Where)
			unsent = append(unsent, p)
			continue
		}
		infof("Resumed %s in %s", name, p.Where)
		resumed++
		if p.Conversation != nil {
			resumedIn[name+" "+*p.Conversation] = p.Where
		}
	}
	infof("Resumed %d of %d.", resumed, len(saved.Panes))
	if len(unsent) > 0 {
		saved.Panes = unsent
		if err := writePanes(file, saved); err != nil {
			return failure(err)
		}
		infof("Run 'rex-board revive' to try the rest again.")
		return shown
	}
	if file == a.revive() || file == a.declined() {
		if err := os.Remove(file); err != nil {
			return failure(err)
		}
	}
	return Status{}
}

// RevivePrompt waits, after a restart, for the app to show a session, then
// asks there.
func (a *App) RevivePrompt() Status {
	if _, ok := a.onlyOne("revive-prompt"); !ok || a.reviveAsking() {
		return Status{}
	}
	for i := 0; i < 120; i++ {
		if !exists(a.revive()) {
			return Status{}
		}
		sid := os.Getenv("REX_BOARD_PROMPT_SESSION")
		if sid == "" {
			if sessions, _ := a.rex.Sessions(); len(sessions) > 0 {
				sid = sessions[len(sessions)-1].ID
			}
		}
		if sid != "" {
			if view, _ := a.rex.SessionView(sid); view.ActiveWindowID != "" {
				// Popups start with Rex's environment; carry rex-board's own settings over.
				cmd := []string{"env"}
				for _, e := range os.Environ() {
					if strings.HasPrefix(e, "REX_BOARD_") && !strings.HasPrefix(e, "REX_BOARD_PROMPT_SESSION=") {
						cmd = append(cmd, e)
					}
				}
				cmd = append(cmd, "REX_BOARD_HOME="+a.ws, a.self, "ui", "revive")
				l := rex.Shell(view.ActiveWindowID, []float64{0.15, 0.15, 0.7, 0.6}, "rex-board revive", a.home, cmd)
				l.Focus = true // you were asked to answer
				if _, ok := a.rex.OpenLayer(sid, l); ok {
					return Status{}
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
	return Status{}
}

// reviveAsking says whether a revive popup is open already: it holds
// revive-ui.lock while it asks. A lock that can't be checked counts as open,
// so a doubt never stacks up popups.
func (a *App) reviveAsking() bool {
	l, ok, err := lock.Try(a.state + "/revive-ui.lock")
	if err != nil {
		a.logf("can't check revive-ui.lock: %v", err)
		return true
	}
	if ok {
		l.Release()
	}
	return !ok
}

// ReviveUI asks whether to resume the agents that ran before the restart.
// One popup asks at a time.
func (a *App) ReviveUI() Status {
	if _, ok := a.onlyOne("revive-ui"); !ok {
		info("Another popup is already asking.")
		return Status{}
	}
	saved, ok, err := readPanes(a.revive())
	if err != nil {
		return failure(err)
	}
	if !ok {
		info("Nothing to resume.")
		return Status{}
	}
	n := len(saved.Panes)
	// Flag this pane as waiting on you (Rex's program status), so the
	// question shows in the Activity sidebar and as a notification, wherever
	// it opened.
	msg := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("Resume %d coding agents after the restart?", n)))
	fmt.Printf("\x1b]7501;state=blocked:kind=question:app=rex-board:msg=%s\x1b\\", msg)
	at := strings.Replace(strings.Replace(saved.SavedAt, "T", " ", 1), "Z", " UTC", 1)
	fmt.Printf("Rex restarted. Coding agents were running in these panes (saved %s):\n\n", at)
	for _, p := range saved.Panes {
		fmt.Printf("  %s  (%s)\n", p.Where, reviveAgent(p))
	}
	fmt.Printf("\nResume them in all %d? [Y/n] ", n)
	reply, ok := a.readLine()
	if !ok {
		return shown
	}
	if strings.HasPrefix(reply, "n") || strings.HasPrefix(reply, "N") {
		if err := os.Rename(a.revive(), a.declined()); err != nil {
			return failure(err)
		}
		info("Not resumed. Run 'rex-board revive' to resume them later.")
		return Status{}
	}
	return a.Revive([]string{a.revive()})
}
