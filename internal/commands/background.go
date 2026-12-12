package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pcomans/rex-board/internal/claude"
	"github.com/pcomans/rex-board/internal/fx"
	"github.com/pcomans/rex-board/internal/lines"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
	"github.com/pcomans/rex-board/internal/run"
	paneview "github.com/pcomans/rex-board/internal/view"
)

// Start starts the background processes in their own sessions. Processes
// Rex starts from init.lua can be killed by Rex later, so the config calls
// this instead. Each exits at once if a copy is already running.
func (a *App) Start() Status {
	// Rex runs start on config reload. Notify the lock holder as well as
	// starting a watcher if none exists. No PID lookup or signaling.
	if err := os.MkdirAll(a.state+"/reload", 0o700); err != nil {
		return failure(err)
	}
	path := a.boardConfigPath()
	disabled := os.Getenv("REX_BOARD_BACKGROUND") == "0"
	if disabled {
		path = ""
	}
	if err := records.WriteFile(a.state+"/reload/config", []byte(path)); err != nil {
		return failure(err)
	}
	if disabled {
		a.stopSubagents()
		return Status{}
	}
	run.Detach(a.self, "watch")
	if os.Getenv("REX_BOARD_SUBAGENTS") == "1" {
		run.Detach(a.self, "subagents")
	} else {
		a.stopSubagents()
	}
	return Status{}
}

// ---- Subagents: each running Claude Code or fx subagent gets a minimized
// floating pane in its workspace tab, showing its transcript as it's written.
// The pane closes when the subagent ends, and a new one opens if it's resumed.
// See the claude and fx packages for what each agent's files say.
//
// The subagents process finds running subagents without a pane and opens one.
// Each pane's own program decides when its subagent has ended. Each pass runs
// every 2 seconds, so everything is read once, incrementally, and remembered.

type subagentWatch struct {
	*App
	claude   *claude.Tracker
	fx       *fx.Tracker
	newsRead map[string]bool // session transcripts read this pass
}

func (a *App) newSubagentWatch() *subagentWatch {
	r := lines.NewReader()
	return &subagentWatch{App: a, claude: claude.NewTracker(a.paths.claude, r), fx: fx.NewTracker(r)}
}

func isFx(log string) bool { return filepath.Base(log) == "log.jsonl" }

// shownFile records that a subagent has a pane (or had one you closed).
func (a *App) shownFile(wid, log string) string {
	d := a.state + "/subagents/" + strings.TrimPrefix(wid, "window:") + "/"
	if isFx(log) {
		return d + "fx-" + filepath.Base(filepath.Dir(log))
	}
	return d + strings.TrimSuffix(filepath.Base(log), ".jsonl")
}

// running lists the transcripts of the subagents running in dir that don't
// have a pane, among Claude's and these recent fx logs. Cheap checks first:
// most candidates are long over.
func (s *subagentWatch) running(dir, wid string, fxLogs []string) []string {
	var found []string
	for _, log := range s.claude.Subagents(dir) {
		if exists(s.shownFile(wid, log)) {
			continue
		}
		if session := claude.SessionOf(log); !s.newsRead[session] {
			s.claude.ReadNews(session)
			s.newsRead[session] = true
		}
		if !s.claude.Ended(log) {
			found = append(found, log)
		}
	}
	for _, log := range fxLogs {
		if s.fx.Workspace(log) != dir || exists(s.shownFile(wid, log)) {
			continue
		}
		s.fx.NoteTurns(log, s.fx.Lines.New(log, fx.TurnPattern))
		if !s.fx.Ended(log) {
			found = append(found, log)
		}
	}
	return found
}

// newsFrom is how far into a Claude subagent's session transcript the news
// has been read, for its pane to read on from; 0 for fx, which has none.
func (s *subagentWatch) newsFrom(log string) string {
	if isFx(log) {
		return "0"
	}
	return strconv.FormatInt(s.claude.Lines.At(claude.SessionOf(log)), 10)
}

// subagentTitle is a subagent's title, for its pane's label and first line:
// one line, with its control characters shown as characters.
func subagentTitle(log string) string {
	if isFx(log) {
		return paneview.Short(fx.Title(log))
	}
	return paneview.Short(claude.Title(log))
}

// SubagentView is the pane's program: it prints the transcript as it grows,
// and exits (closing the pane) once the subagent has ended, removing SHOWN so
// that a resumed subagent gets a new pane. A pane you close is killed, so
// SHOWN stays and that subagent gets no other.
func (a *App) SubagentView(args []string) Status {
	if len(args) < 3 {
		return Status{}
	}
	log, shown := args[0], args[1]
	from, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil {
		return Status{}
	}
	fmt.Printf("\x1b[1m%s\x1b[0m\n", subagentTitle(log))
	r := lines.NewReader()
	show := func(l []string, render func(string) []string) {
		for _, line := range l {
			for _, out := range render(line) {
				fmt.Println(out)
			}
		}
	}
	if isFx(log) {
		t := fx.NewTracker(r)
		for {
			l := r.New(log, nil)
			show(l, fx.Render)
			t.NoteTurns(log, l)
			if t.Ended(log) {
				break
			}
			time.Sleep(time.Second)
		}
	} else {
		t := claude.NewTracker(a.paths.claude, r)
		session := claude.SessionOf(log)
		// News from where the subagents process saw it running: anything
		// later, even news written before this pane started, counts.
		r.StartAt(session, from)
		for {
			show(r.New(log, nil), claude.Render)
			t.RefreshLive()
			t.ReadNews(session)
			if t.Ended(log) {
				break
			}
			time.Sleep(time.Second)
		}
	}
	if err := os.Remove(shown); err != nil {
		fmt.Printf("\n\x1b[31m%v\x1b[39m", err)
	}
	fmt.Print("\n\x1b[32m✓ ended\x1b[39m\n")
	time.Sleep(3 * time.Second)
	return Status{}
}

// show gives a subagent its own floating pane in its tab, minimized: Rex
// lines up minimized panes itself, and you open the ones you want to watch.
// shown is made first, so the pane's program can remove it however early it
// ends, and is removed if no pane opened.
func (s *subagentWatch) show(sid, wid, log, shown string) {
	if err := os.MkdirAll(filepath.Dir(shown), 0o755); err != nil {
		s.logf("subagent pane for %s: %v", log, err)
		return
	}
	if err := touch(shown); err != nil {
		s.logf("subagent pane for %s: %v", log, err)
		return
	}
	// The pane runs in Rex's environment, so it gets the agent folders this
	// process reads; otherwise it would look in the defaults.
	cmd := []string{"env", "CLAUDE_CONFIG_DIR=" + s.paths.claude, "FX_HOME=" + s.paths.fx, s.self, "subagent-view", log, shown, s.newsFrom(log)}
	l := rex.Shell(wid, []float64{0.5, 0.05, 0.48, 0.9}, "◇ "+subagentTitle(log), "", cmd)
	layer, ok := s.rex.OpenLayer(sid, l)
	if !ok {
		if err := os.Remove(shown); err != nil { // no pane: try again next pass
			s.logf("subagent pane for %s: %v", log, err)
		}
		return
	}
	// Without the layer's id it can't be minimized, but it's open: shown
	// stays, so it isn't opened again.
	if layer == "" || !s.rex.Minimize(sid, layer) {
		s.logf("subagent pane for %s: opened, but couldn't minimize it", log)
	}
}

// once gives each running subagent without a pane one, in tabs Rex lists.
func (s *subagentWatch) once() {
	dir := s.state + "/subagents"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.logf("subagent panes: %v", err)
		return
	}
	list := s.active()
	if len(list) == 0 {
		return
	}
	s.claude.RefreshLive()
	s.newsRead = map[string]bool{}
	fxLogs := fx.Recent(s.paths.fx)
	t := s.readTabs()
	live := map[string]bool{}
	for _, r := range list {
		sid, wid := r.Str("session_id"), r.Str("window_id")
		live[strings.TrimPrefix(wid, "window:")] = true
		logs := s.running(r.Str("path"), wid, fxLogs)
		if len(logs) == 0 || t.state(sid, wid) != "open" {
			continue
		}
		for _, log := range logs {
			s.show(sid, wid, log, s.shownFile(wid, log))
		}
	}
	ents, _ := os.ReadDir(dir) // made above
	for _, e := range ents {
		if !live[e.Name()] && !strings.HasPrefix(e.Name(), ".") {
			if err := os.RemoveAll(dir + "/" + e.Name()); err != nil {
				s.logf("subagent panes: %v", err)
			}
		}
	}
}

// Subagents keeps subagent panes up to date, every 2 seconds. One instance.
// With --once it makes one pass.
func (a *App) Subagents(args []string) Status {
	a.dropOldSubagentFiles()
	s := a.newSubagentWatch()
	if len(args) > 0 && args[0] == "--once" {
		s.once()
		return Status{}
	}
	if _, ok := a.onlyOne("subagents"); !ok {
		return Status{}
	}
	if err := writeLine(a.state+"/subagents.pid", fmt.Sprint(os.Getpid())); err != nil {
		return failure(err)
	}
	for {
		s.once()
		time.Sleep(seconds("REX_BOARD_SUBAGENT_SECONDS", 2))
	}
}

// dropOldSubagentFiles removes the plain file per tab that earlier versions
// kept in the subagents folder, where each tab's folder goes now: nothing
// reads them, and one in its place fails every pane for that tab.
func (a *App) dropOldSubagentFiles() {
	dir := a.state + "/subagents"
	ents, _ := os.ReadDir(dir) // none yet is fine
	for _, e := range ents {
		if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".") {
			if err := os.Remove(dir + "/" + e.Name()); err != nil {
				a.logf("subagent panes: %v", err)
			}
		}
	}
}

// stopSubagents stops the subagents process, if the pid file names it.
func (a *App) stopSubagents() {
	pid, err := strconv.Atoi(readTrim(a.state + "/subagents.pid"))
	if err != nil {
		return // none was started
	}
	out, ok := run.Output(exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)))
	if ok && strings.HasSuffix(run.Trim(out), "rex-board subagents") {
		syscall.Kill(pid, syscall.SIGTERM) // it may have just ended
	}
}
