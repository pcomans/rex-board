package commands

import (
	"os"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/rex"
)

// The decisions that protect your work, one table each.

func TestTabState(t *testing.T) {
	s := &standIn{answers: map[string]string{
		"window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","layers":[]}]}`,
		"window ls -s s2 --json": `{"error":"busy"}`,
	}}
	listed := []rex.Session{{ID: "s1"}, {ID: "s2"}}
	for _, c := range []struct {
		sessions []rex.Session
		ok       bool
		sid, wid string
		want     string
	}{
		{listed, true, "s1", "w1", "open"},
		{listed, true, "s1", "w2", "gone"},
		{listed, true, "s3", "w1", "gone"},
		{listed, true, "s2", "w1", "unknown"},          // the tab list didn't parse
		{nil, false, "s1", "w1", "unknown"},            // rex failed
		{[]rex.Session{}, true, "s1", "w1", "unknown"}, // a server that just started
	} {
		tb := &tabs{rex: s.rex(), asked: true, sessions: c.sessions, ok: c.ok, windows: map[string]windowList{}}
		if got := tb.state(c.sid, c.wid); got != c.want {
			t.Errorf("state(%v, %s, %s) = %s, want %s", c.sessions, c.sid, c.wid, got, c.want)
		}
	}
	s.calls = nil
	tb := &tabs{rex: s.rex(), asked: true, sessions: listed, ok: true, windows: map[string]windowList{}}
	tb.state("s1", "w1")
	tb.state("s1", "w2")
	if n := s.called("window ls -s s1"); n != 1 {
		t.Errorf("asked for s1's tabs %d times in one read", n)
	}
}

func TestKeepFolder(t *testing.T) {
	for _, c := range []struct {
		hasDir bool
		use    string
		saved  git.State
		keep   bool
	}{
		{true, "idle", git.Clean, false},
		{true, "busy", git.Clean, true},
		{true, "unknown", git.Clean, true},
		{true, "idle", git.Unsaved, true},
		{true, "idle", git.Unknown, true},
		{false, "idle", git.Clean, false},
	} {
		if got := keepFolder(c.hasDir, c.use, c.saved); got != c.keep {
			t.Errorf("keepFolder(%v, %s, %s) = %v", c.hasDir, c.use, c.saved, got)
		}
	}
}

// lsof here is a script that prints list and exits with the given code.
func TestDirUse(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		list string
		exit string
		want string
	}{
		{"p1\nfcwd\nn/elsewhere", "0", "idle"},
		{"p1\nfcwd\nn" + dir + "/sub", "0", "busy"},
		{"p1\nfcwd\nn/elsewhere", "1", "unknown"}, // the list may be missing the process in dir
		{"", "0", "unknown"},                      // lsof couldn't read any process
	} {
		bin := t.TempDir()
		script := "#!/bin/sh\nprintf '%s' '" + c.list + "'\nexit " + c.exit + "\n"
		if err := os.WriteFile(bin+"/lsof", []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		if got := dirUse(dir); got != c.want {
			t.Errorf("lsof printing %q, exit %s: dirUse = %s, want %s", c.list, c.exit, got, c.want)
		}
	}
}

func TestCloseDecision(t *testing.T) {
	two := []rex.Window{{ID: "w1"}, {ID: "w2"}}
	for _, c := range []struct {
		name      string
		listed    bool
		wid       string
		windows   []rex.Window
		windowsOK bool
		want      closing
	}{
		{"other tabs remain", true, "w1", two, true, closeTab},
		{"its tab is the last", true, "w1", []rex.Window{{ID: "w1"}}, true, closeSession},
		{"no tabs left", true, "w1", nil, true, closeSession},
		{"Rex can't list the tabs", true, "w1", nil, false, leaveOpen},
		{"its tab is gone, others remain", true, "w9", two, true, leaveOpen},
		{"session not listed", false, "w1", two, true, leaveOpen},
		{"a session of its own, from before repo sessions", true, "", nil, false, closeSession},
	} {
		if got := closeDecision(c.listed, c.wid, c.windows, c.windowsOK); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestArchiveRefusal(t *testing.T) {
	for _, c := range []struct {
		work git.Work
		want string
	}{
		{git.Work{State: git.Clean}, ""},
		{git.Work{State: git.Unsaved, Unpushed: 2}, ""}, // asked about, not refused
		{git.Work{State: git.Unsaved, Op: "rebase"}, "a rebase is in progress in 'w'"},
		{git.Work{State: git.Unsaved, Detached: true}, "'w' isn't on a branch (detached HEAD)"},
		{git.Work{State: git.Unknown}, "can't tell whether 'w' has unsaved work"},
	} {
		got := archiveRefusal("w", c.work)
		if c.want == "" && got != "" || c.want != "" && !strings.HasPrefix(got, c.want) {
			t.Errorf("archiveRefusal(%+v) = %q, want %q...", c.work, got, c.want)
		}
	}
}

func TestUnsavedSummary(t *testing.T) {
	changes := make([]string, 25)
	for i := range changes {
		changes[i] = "?? f"
	}
	got := unsavedSummary(git.Work{State: git.Unsaved, Changes: changes, Unpushed: 3})
	if strings.Count(got, "    ?? f") != 20 || !strings.HasSuffix(got, "Unpushed commits: 3 (branch never pushed)") {
		t.Errorf("summary:\n%s", got)
	}
	if got := unsavedSummary(git.Work{State: git.Unsaved, Unpushed: 1, Upstream: true}); got != "Unpushed commits: 1" {
		t.Errorf("summary = %q", got)
	}
}

func TestReviveDecision(t *testing.T) {
	id := "s-1"
	claude := agents.Agent{Name: "Claude Code", Start: "claude", Resume: "claude --resume {id}", Continue: "claude --continue"}
	saved := pane{SessionID: "s", BlockID: "b", Where: "alpha / one", Cwd: "/tmp", Agent: "Claude Code", Conversation: &id}
	atShell := rex.Process{Foreground: &rex.Proc{PID: 1, Cwd: "/tmp", Argv0: "-zsh"}, Ancestors: []rex.Proc{{Cwd: "/tmp"}}}
	busy := rex.Process{Foreground: &rex.Proc{PID: 1, Cwd: "/tmp", Argv0: "vim"}}
	moved := rex.Process{Foreground: &rex.Proc{PID: 1, Cwd: "/", Argv0: "zsh"}}
	noID := saved
	noID.Conversation = nil
	for _, c := range []struct {
		name      string
		p         pane
		proc      rex.Process
		answered  bool
		ag        agents.Agent
		resumedIn map[string]string
		line      string
		skip      string
	}{
		{"by id", saved, atShell, true, claude, nil, "claude --resume s-1", ""},
		{"no id: the folder's latest", noID, atShell, true, claude, nil, "claude --continue", ""},
		{"gone", saved, rex.Process{}, false, claude, nil, "", "the pane is gone."},
		{"busy", saved, busy, true, claude, nil, "", "something is running there."},
		{"moved", saved, moved, true, claude, nil, "", "it's in a different folder now."},
		{"resumed elsewhere", saved, atShell, true, claude, map[string]string{"Claude Code s-1": "beta / two"}, "", "that session is resumed in beta / two."},
		{"no resume command", saved, atShell, true, agents.Agent{Name: "x"}, nil, "", "Claude Code has no resume command."},
	} {
		line, skip := reviveDecision(c.p, c.proc, c.answered, c.ag, c.resumedIn)
		if line != c.line || skip != c.skip {
			t.Errorf("%s: got %q, %q", c.name, line, skip)
		}
	}
	if reviveAgent(pane{Agent: "claude"}) != "Claude Code" || reviveAgent(pane{}) != "Claude Code" || reviveAgent(pane{Agent: "pi"}) != "pi" {
		t.Error("reviveAgent is wrong")
	}
}

func TestAgentIn(t *testing.T) {
	// ps -axo pid=,ppid=,args= of a workspace tab: the pane's shell runs
	// the wrapper, which runs the agent.
	p := parseProcesses(`    1     0 /sbin/launchd
  100     1 sh -c "$@"; exec "${SHELL:-/bin/zsh}" -l rex-board-agent claude --resume abc
  101   100 claude --resume abc
  200     1 -zsh
  300     1 sbx exec box -- entrypoint pi --session x1
`)
	list := agents.Parse(agents.Default)
	if name, args, ok := p.agentIn(list, 100); !ok || name != "Claude Code" || strings.Join(args, " ") != "claude --resume abc" {
		t.Errorf("wrapped agent = %q %q %v", name, args, ok)
	}
	if _, _, ok := p.agentIn(list, 200); ok {
		t.Error("found an agent in a plain shell")
	}
	if name, _, ok := p.agentIn(list, 300); !ok || name != "pi" {
		t.Errorf("launched agent = %q %v", name, ok)
	}
}
