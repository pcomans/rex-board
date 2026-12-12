// Package commands is rex-board' commands: workspaces (new, archive,
// restore, forget, list), repos, and the background jobs that keep tab
// labels, closed tabs, the list of running agents and subagent panes up to
// date.
package commands

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/lock"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
	"github.com/pcomans/rex-board/internal/rex"
)

// Workspace tabs are labeled with Board state or conversation icons, an
// optional PR badge, and the task's display name.
const (
	tabMark   = "●"
	staleMark = "🕒" // ends the label of a tab with no recent activity
)

// workspaceMark is the task's Board state, or the ordinary worktree mark.
func workspaceMark(r *records.Record) string {
	if r.Str("board_cleanup") == "delete" {
		return board.CleanupMark
	}
	if m := board.Mark(r.Str("board_task_state")); m != "" {
		return m
	}
	return tabMark
}

// trimWorkspaceMark drops the renderer's prefix, whichever task state was
// shown when the user renamed the tab. It never treats task state as a name.
func trimWorkspaceMark(label string) string {
	for _, m := range append(board.KnownMarks(), tabMark) {
		if rest, ok := strings.CutPrefix(label, m+" "); ok {
			return rest
		}
	}
	return label
}

// paths are the files and folders rex-board uses.
type paths struct {
	self   string // this program, for the processes it starts
	home   string
	ws     string // where workspaces live: $REX_BOARD_HOME
	state  string // workspace records and the background jobs' files
	repos  string // the picker's repos, one folder per line
	spares string // ready checkouts
	claude string // Claude Code's files, for activity and subagents
	fx     string // fx's files, for subagents
	agents string // agents.conf
}

func (p paths) snapshot() string { return p.state + "/snapshot.json" } // panes running an agent on this server
func (p paths) revive() string   { return p.state + "/revive.json" }   // the same, from before a restart, awaiting an answer
func (p paths) declined() string { return p.state + "/revive.declined.json" }
func (p paths) sessions() string { return p.state + "/sessions" } // each repo's session id, by repo key
func (p paths) log() string      { return p.state + "/reconcile.log" }

// App is one run of rex-board: its folders, the Rex it talks to, and the
// terminal it asks questions on.
type App struct {
	paths
	rex      *rex.Rex
	git      string // the git that checks for unsaved work ($REX_BOARD_GIT: tests point it at failing stubs)
	gh       string
	in       *bufio.Reader
	held     []*lock.Lock // background job locks, held until the process ends
	jumped   bool         // a new tab was handed to the waiting palette action
	critical atomic.Bool  // New is making a workspace, and handles signals itself
	board    *boardRuntime
	leaseRex *rex.Rex   // independent connection for expiry while the event loop is busy
	boardMu  sync.Mutex // serialize transport replacement and signal shutdown
	agentEnv []string   // Board context for a newly opened managed agent
}

// Load reads the settings from the environment and makes the state folder.
// A background process never starts a Rex server.
func Load(background bool) (*App, error) {
	home := os.Getenv("HOME")
	os.Setenv("PATH", home+"/.local/bin:/opt/homebrew/bin:/usr/local/bin:"+os.Getenv("PATH"))
	rex.FindOnPath(home)
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	self, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, err
	}
	ws := env("REX_BOARD_HOME", home+"/rex-workspaces")
	a := &App{
		paths: paths{
			self:   self,
			home:   home,
			ws:     ws,
			state:  ws + "/.rex-board",
			repos:  ws + "/.rex-board/repos",
			spares: ws + "/.spares",
			claude: env("CLAUDE_CONFIG_DIR", home+"/.claude"),
			fx:     env("FX_HOME", home+"/.fx"),
			agents: env("REX_BOARD_AGENTS_FILE", env("XDG_CONFIG_HOME", home+"/.config")+"/rex-board/agents.conf"),
		},
		rex: rex.New(background),
		git: env("REX_BOARD_GIT", "git"),
		gh:  env("REX_BOARD_GH", "gh"),
		in:  bufio.NewReader(os.Stdin),
	}
	if background {
		if err := a.loadBoard(a.boardConfigPath()); err != nil {
			return nil, err
		}
	}
	return a, os.MkdirAll(a.state, 0o755)
}

func (a *App) loadBoard(path string) error {
	cfg, enabled, err := board.LoadConfig(path)
	a.boardMu.Lock()
	defer a.boardMu.Unlock()
	if a.board != nil {
		a.board.Stop()
		a.board = nil
	}
	if err == nil && enabled {
		a.board = newBoardRuntime(cfg)
		a.board.client.Vercel = env("REX_BOARD_VERCEL_CLI", "vercel")
	}
	return err
}

// env is an environment variable, or def if it's unset or empty.
func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// seconds reads a number of seconds from the environment.
func seconds(name string, def float64) time.Duration {
	f, err := strconv.ParseFloat(os.Getenv(name), 64)
	if err != nil {
		f = def
	}
	return time.Duration(f * float64(time.Second))
}

// ---------- how commands end ----------

// A Status is how a command ends: exit Code, after "rex-board: Msg" on
// stderr when Msg isn't empty. A refusal ("no workspace named x") is a
// Status, like success; so is a real failure, once it reaches the command.
type Status struct {
	Code int
	Msg  string
}

// shown ends a command with exit 1 whose reason is on the screen already:
// git's error, or the answer to a prompt.
var shown = Status{Code: 1}

func refuse(format string, a ...any) Status { return Status{1, fmt.Sprintf(format, a...)} }

func failure(err error) Status { return Status{1, err.Error()} }

// Failed is true for any exit but 0.
func (s Status) Failed() bool { return s.Code != 0 }

// Report prints the message and returns the exit code.
func (s Status) Report() int {
	if s.Msg != "" {
		fmt.Fprintln(os.Stderr, "rex-board: "+s.Msg)
	}
	return s.Code
}

func info(a ...any) { fmt.Println(a...) }

func infof(format string, a ...any) { fmt.Printf(format+"\n", a...) }

func warnf(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

// readLine reads a line typed at the prompt. ok is false at the end of input.
func (a *App) readLine() (string, bool) {
	l, err := a.in.ReadString('\n')
	if err != nil && l == "" {
		return "", false
	}
	return strings.TrimSuffix(l, "\n"), true
}

// ---------- locks ----------

// onlyOne makes this process the only copy of a background job: it holds
// NAME.lock until it ends. false if another copy holds it. The kernel drops the lock however the holder ends, so it never
// goes stale.
func (a *App) onlyOne(name string) (*lock.Lock, bool) {
	l, ok, err := lock.Try(a.state + "/" + name + ".lock")
	if err != nil {
		a.logf("can't take %s.lock: %v", name, err)
		return nil, false
	}
	if ok {
		a.held = append(a.held, l)
	}
	return l, ok
}

// withLock runs fn under a named lock. A call while it's held asks the
// holder to run fn once more instead of waiting, so bursts of events
// coalesce.
func (a *App) withLock(name string, fn func()) {
	file, again := a.state+"/"+name+".lock", a.state+"/"+name+".again"
	for {
		l, ok, err := lock.Try(file)
		if err != nil {
			a.logf("can't take %s.lock: %v", name, err)
			return
		}
		if !ok {
			if err := touch(again); err != nil { // ask the holder to go again
				a.logf("can't ask for another %s: %v", name, err)
				return
			}
			if l, ok, err = lock.Try(file); err != nil || !ok {
				return // it's still running, so it will
			}
		}
		for {
			if err := os.Remove(again); err != nil && !errors.Is(err, fs.ErrNotExist) {
				a.logf("can't take back the request for another %s: %v", name, err)
				l.Release()
				return
			}
			fn()
			if !exists(again) {
				break
			}
		}
		l.Release()
		// A request can land between the last check and the release.
		if !exists(again) {
			return
		}
	}
}

// ---------- files ----------

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func isDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// touch makes a file, or sets its time to now.
func touch(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	now := time.Now()
	return os.Chtimes(p, now, now)
}

// readTrim is a one-line file's text: "" if it's missing.
func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimRight(string(b), "\n")
}

// writeLine replaces a one-line file.
func writeLine(p, line string) error { return os.WriteFile(p, []byte(line+"\n"), 0o644) }

func appendLine(p, line string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// logf notes a background decision, or a problem nobody is there to see, in
// reconcile.log. If even that fails, there's nowhere left to say so.
func (a *App) logf(format string, v ...any) {
	_ = appendLine(a.log(), epoch.Now()+" "+fmt.Sprintf(format, v...))
}

func (a *App) tilde(p string) string { return repos.Tilde(a.home, p) }

func (a *App) repoKey(repo string) string { return repos.Key(a.home, repo) }

// ---------- agents ----------

func (a *App) loadAgents() []agents.Agent { return agents.Load(a.agents) }

func (a *App) agent(name string) agents.Agent {
	ag, _ := agents.Find(a.loadAgents(), name)
	return ag
}

// managedCommand adds Board identity/context without passing task text through
// a shell. It is empty for ordinary infrastructure commands.
func (a *App) managedCommand(command []string) []string {
	if len(a.agentEnv) == 0 {
		return command
	}
	return append(append([]string{"env"}, a.agentEnv...), command...)
}
