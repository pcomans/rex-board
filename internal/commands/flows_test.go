package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/epoch"
)

// Background rounds against a stand-in Rex.

const (
	whoami    = "whoami --json"
	ls        = "ls --json"
	inst      = `{"instance_id":"i1"}`
	noSession = `{"sessions":[{"session_id":"s9","label":"other"}]}`
)

// view is the stand-in's command line for a session's view.
func view(sid string) string { return "api call -s " + sid + " session.view {}" }

func noteServer(t *testing.T, a *App) {
	t.Helper()
	if err := writeLine(a.state+"/server.instance", "i1"); err != nil {
		t.Fatal(err)
	}
}

func logText(a *App) string { return readTrim(a.log()) }

func TestReconcileArchivesAClosedTab(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: noSession, "window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[]}`}}
	a := testApp(t, s)
	noteServer(t, a)
	repo := gitRepo(t)
	notRepo := t.TempDir()
	stuck := workspace(t, a, notRepo, "stuck", "s1", "w1") // its repo is gone: prune fails
	gone := workspace(t, a, repo, "gone", "s1", "w2")      // its folder is gone already
	a.Reconcile()
	if got := status(t, gone); got != "archived" {
		t.Errorf("a closed tab with no folder is %s", got)
	}
	// One workspace that won't archive doesn't stop the next one.
	if got := status(t, stuck); got != "active" {
		t.Errorf("a workspace whose prune failed is %s", got)
	}
	if l := logText(a); !strings.Contains(l, "stuck: tab closed, but git worktree prune failed; left for the next round") ||
		!strings.Contains(l, "gone: tab closed, folder idle and clean; archived") {
		t.Errorf("log:\n%s", l)
	}
	// One session list per read, not one per workspace.
	if n := s.called(ls); n != 2 {
		t.Errorf("rex ls ran %d times; want 2 (a read and its recheck)", n)
	}
}

func TestReconcileNeverArchivesOnDoubt(t *testing.T) {
	for name, s := range map[string]*standIn{
		"rex fails":       {answers: map[string]string{whoami: inst}},
		"no sessions":     {answers: map[string]string{whoami: inst, ls: `{"sessions":[]}`}},
		"garbage":         {answers: map[string]string{whoami: inst, ls: `<html>`}},
		"tabs unreadable": {answers: map[string]string{whoami: inst, ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`}},
		"back on recheck": {answers: map[string]string{whoami: inst, ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
			"window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","layers":[]}]}`},
			next: map[string][]string{"window ls -s s1 --json": {`{"revision":1,"session_id":"s1","windows":[]}`}}},
		"no server": {answers: map[string]string{ls: noSession}},
	} {
		a := testApp(t, s)
		noteServer(t, a)
		r := workspace(t, a, t.TempDir(), "w", "s1", "w1")
		a.Reconcile()
		if got := status(t, r); got != "active" {
			t.Errorf("%s: workspace is %s", name, got)
		}
	}
}

func TestReconcileWaitsARoundForANewServer(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: `{"instance_id":"i2"}`, ls: noSession}}
	a := testApp(t, s)
	noteServer(t, a)
	r := workspace(t, a, gitRepo(t), "w", "s1", "w1")
	a.Reconcile()
	if got := status(t, r); got != "active" {
		t.Errorf("right after a restart, workspace is %s", got)
	}
	if got := readTrim(a.state + "/server.instance"); got != "i2" {
		t.Errorf("server.instance = %q", got)
	}
	a.Reconcile()
	if got := status(t, r); got != "archived" {
		t.Errorf("a round later, workspace is %s", got)
	}
}

func TestReconcileKeepsUnsavedWork(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: noSession}}
	a := testApp(t, s)
	noteServer(t, a)
	repo := gitRepo(t)
	r := workspace(t, a, repo, "dirty", "s1", "w1")
	dir := r.Str("path")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "dirty", dir, "origin/main").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	os.WriteFile(dir+"/work.txt", []byte("x"), 0o644)
	a.Reconcile()
	if got := status(t, r); got != "closed" || !isDir(dir) {
		t.Errorf("unsaved work: status %s, folder kept %v", got, isDir(dir))
	}
}

// A folder with no changes and no unpushed commits is still kept while it
// holds git state that removing it would lose.
func TestClosingATabKeepsGitState(t *testing.T) {
	for name, c := range map[string]struct {
		setup []string // git arguments, run in the folder
		log   string
	}{
		// Picking a commit the branch has already stops with nothing to commit.
		"mid-cherry-pick": {[]string{"cherry-pick", "HEAD"}, "cherry-pick in progress"},
		"detached HEAD":   {[]string{"switch", "-q", "--detach"}, "detached HEAD"},
	} {
		s := &standIn{answers: map[string]string{whoami: inst, ls: noSession}}
		a := testApp(t, s)
		noteServer(t, a)
		repo := gitRepo(t)
		r := workspace(t, a, repo, "w", "s1", "w1")
		dir := r.Str("path")
		if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "w", dir, "origin/main").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		// The cherry-pick stops, so git exits non-zero; the switch succeeds.
		if err := exec.Command("git", append([]string{"-C", dir}, c.setup...)...).Run(); (err != nil) != (name == "mid-cherry-pick") {
			t.Fatalf("%s: git %v: %v", name, c.setup, err)
		}
		if st := a.CheckClose([]string{"w1"}); st.Code != 3 {
			t.Errorf("%s: check-close exits %d", name, st.Code)
		}
		a.Reconcile()
		if got := status(t, r); got != "closed" || !isDir(dir) {
			t.Errorf("%s: status %s, folder kept %v", name, got, isDir(dir))
		}
		if l := logText(a); !strings.Contains(l, "w: tab closed; folder kept (in use: idle, saved: unsaved, "+c.log+")") {
			t.Errorf("%s: log:\n%s", name, l)
		}
	}
}

func TestCloseWorkspace(t *testing.T) {
	for name, c := range map[string]struct {
		answers map[string]string
		want    string // the closing call, or ""
	}{
		"other tabs": {map[string]string{ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
			"window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","layers":[]},{"window_id":"w2","layers":[]}]}`, "window close -s s1 w1": ""}, "window close -s s1 w1"},
		"last tab": {map[string]string{ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
			"window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","layers":[]}]}`, "kill s1": ""}, "kill s1"},
		"tabs unreadable": {map[string]string{ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`}, ""},
		"rex fails":       {map[string]string{}, ""},
	} {
		s := &standIn{answers: c.answers}
		testApp(t, s).closeWorkspace("s1", "w1")
		closing := ""
		for _, call := range s.calls {
			if strings.HasPrefix(call, "kill") || strings.HasPrefix(call, "window close") {
				closing = call
			}
		}
		if closing != c.want {
			t.Errorf("%s: closed with %q, want %q", name, closing, c.want)
		}
	}
}

// A refresh asks Rex for the sessions once, each session's view once, and
// each pane's status once.
func TestRefreshAsksRexOncePerRound(t *testing.T) {
	var windows []string
	answers := map[string]string{ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`}
	s := &standIn{answers: answers}
	a := testApp(t, s)
	repo := gitRepo(t)
	for i := 1; i <= 3; i++ {
		workspace(t, a, repo, fmt.Sprint("w", i), "s1", fmt.Sprint("w", i))
		windows = append(windows, fmt.Sprintf(`{"window_id":"w%d","label":"● w%d","layers":[{"kind":"tiled","blocks":[{"block_id":"b%d"}]}]}`, i, i, i))
		answers[fmt.Sprintf("block call -s s1 -b b%d program_status {}", i)] = `{"records":[{"state":"working","updated_at":"` + epoch.Now() + `"}]}`
	}
	answers[view("s1")] = `{"revision":1,"session_id":"s1","windows":[` + strings.Join(windows, ",") + `]}`
	a.Refresh()
	if n := s.called(ls); n != 1 {
		t.Errorf("rex ls ran %d times", n)
	}
	if n := s.called(view("s1")); n != 1 {
		t.Errorf("session.view ran %d times", n)
	}
	if n := s.called("block call"); n != 3 {
		t.Errorf("program_status ran %d times for 3 panes", n)
	}
	if n := s.called("window rename"); n != 0 {
		t.Errorf("renamed tabs whose labels were right: %q", s.calls)
	}
}

// The PR badge is looked up on every slow round, except a merged PR's,
// which is looked up again only once the branch or commit changed.
func TestBadges(t *testing.T) {
	a := testApp(t, &standIn{})
	count := t.TempDir() + "/calls"
	gh := t.TempDir() + "/gh"
	os.WriteFile(gh, []byte("#!/bin/sh\necho x >> "+count+"\necho \"$GH_ANSWER\"\n"), 0o755)
	a.gh = gh
	calls := func() int { return strings.Count(readTrim(count), "x") }
	t.Setenv("GH_ANSWER", `{"number":7,"state":"OPEN","isDraft":true}`)
	b := badges{}
	w, other := t.TempDir(), t.TempDir()
	if got := b.get(a, w, "main", "c1"); got != "PR#7 draft" {
		t.Errorf("badge = %q", got)
	}
	b.get(a, w, "main", "c1")
	if calls() != 2 {
		t.Errorf("looked up %d times in two rounds", calls())
	}
	t.Setenv("GH_ANSWER", `{"number":7,"state":"MERGED","isDraft":false}`)
	if got := b.get(a, w, "main", "c1"); got != "PR#7 merged" || calls() != 3 {
		t.Errorf("merged: %q, %d lookups", got, calls())
	}
	b.get(a, w, "main", "c1")
	if calls() != 3 {
		t.Error("looked up a merged PR again")
	}
	b.get(a, w, "main", "c2")
	if calls() != 4 {
		t.Error("a new commit didn't look a merged PR up again")
	}
	t.Setenv("GH_ANSWER", `not json`)
	if got := b.get(a, other, "x", "c"); got != "" {
		t.Errorf("a broken answer gave %q", got)
	}
}

func TestReviveKeepsTheListUntilEveryPaneIsHandled(t *testing.T) {
	s := &standIn{answers: map[string]string{
		"block call -s s1 -b b1 process {}":         `{"foreground":{"pid":2147483646,"cwd":"/tmp","argv0":"zsh"}}`,
		"block call -s s1 -b b2 process {}":         `{"foreground":{"pid":2,"cwd":"/tmp","argv0":"zsh"}}`,
		"send -s s1 -b b1 -- claude --resume one\r": "",
	}}
	a := testApp(t, s)
	one, two := "one", "two"
	saved := paneList{"i0", "2026-12-01T00:00:00Z", []pane{
		{"s1", "b1", "alpha / a", "/tmp", "Claude Code", &one},
		{"s1", "b2", "alpha / b", "/tmp", "Claude Code", &two},
	}}
	if err := writePanes(a.revive(), saved); err != nil {
		t.Fatal(err)
	}
	if st := a.Revive(nil); st.Code != 1 {
		t.Errorf("a send failed: %+v", st)
	}
	if left, ok, _ := readPanes(a.revive()); !ok || len(left.Panes) != 1 || left.Panes[0].BlockID != "b2" {
		t.Errorf("left to resume: %+v", left)
	}
	s.answers["send -s s1 -b b2 -- claude --resume two\r"] = ""
	s.calls = nil
	if st := a.Revive(nil); st.Failed() || exists(a.revive()) {
		t.Errorf("all sent: %+v, list kept %v", st, exists(a.revive()))
	}
	if s.called("send -s s1 -b b1") != 0 {
		t.Error("resumed b1 twice")
	}
	os.WriteFile(a.revive(), []byte("{broken"), 0o644)
	if st := a.Revive(nil); !st.Failed() || !exists(a.revive()) {
		t.Errorf("a broken list: %+v, kept %v", st, exists(a.revive()))
	}
}

func TestSnapshotKeepsAPaneThatCantAnswer(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
		"api call -s s1 session.view {}":    `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","label":"● one","layers":[{"kind":"tiled","blocks":[{"block_id":"b1"},{"block_id":"b2"}]}]}]}`,
		"block call -s s1 -b b2 process {}": `{"foreground":{"pid":2147483646,"cwd":"/","argv0":"zsh"}}`,
	}}
	a := testApp(t, s)
	t.Setenv("REX_BOARD_ONLY_SESSIONS", "")
	conv := "c1"
	old := paneList{"i1", "2026-12-01T00:00:00Z", []pane{{"s1", "b1", "alpha / one", "/w", "Claude Code", &conv}}}
	writePanes(a.snapshot(), old)
	a.Snapshot()
	got, ok, err := readPanes(a.snapshot())
	if !ok || err != nil || len(got.Panes) != 1 || got.Panes[0].BlockID != "b1" || *got.Panes[0].Conversation != "c1" {
		b, _ := json.Marshal(got)
		t.Errorf("snapshot = %s, %v, %v", b, ok, err)
	}

	r := workspace(t, a, gitRepo(t), "managed", "s1", "w1")
	r.SetString("board_thread", "msg_one")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	a.Snapshot()
	if got, ok, err := readPanes(a.snapshot()); err != nil || !ok || len(got.Panes) != 0 {
		t.Fatal("generic revive retained a managed pane")
	}
}
