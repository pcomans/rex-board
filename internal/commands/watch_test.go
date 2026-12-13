package commands

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// The background process's handling of Rex's events and file changes,
// against a stand-in Rex.

const (
	oneTab    = `{"revision":3,"session_id":"s1","windows":[{"window_id":"w1","label":"● sleepy 🕒","layers":[{"kind":"tiled","blocks":[{"block_id":"b1"}]}]}]}`
	clearName = "api call -s s1 session.set_window_label"
)

// sleepy is a workspace in tab w1 of session s1 with no activity for weeks.
func sleepy(t *testing.T, a *App) *records.Record {
	t.Helper()
	r := workspace(t, a, gitRepo(t), "sleepy", "s1", "w1")
	if err := records.Update(r.File, func(r *records.Record) { r.SetString("created_at", "2026-01-01T00:00:00Z") }); err != nil {
		t.Fatal(err)
	}
	return r
}

func statusEvent(sid, bid, state string, at time.Time) rex.Event {
	return rex.Event{Type: "program_status_changed", Session: sid, Block: bid,
		Status: rex.Status{State: state, UpdatedAt: at.UTC().Format(time.RFC3339)}}
}

func renamedTo(s *standIn) []string {
	var out []string
	for _, c := range s.calls {
		if strings.HasPrefix(c, "window rename -s s1 w1 ") {
			out = append(out, strings.TrimPrefix(c, "window rename -s s1 w1 "))
		}
	}
	return out
}

// An agent reporting work clears a stale tab's clock at once, and the time
// is kept in the record. Idle and done don't count: a resumed agent reports
// idle just by starting, and a turn's done follows its working.
func TestAgentWorkClearsTheClock(t *testing.T) {
	s := &standIn{answers: map[string]string{view("s1"): oneTab, "window rename -s s1 w1 ● sleepy": ""}}
	a := testApp(t, s)
	r := sleepy(t, a)
	w := a.newWatcher()
	w.handle(statusEvent("s1", "b1", "idle", time.Now()))
	w.handle(statusEvent("s1", "b1", "done", time.Now()))
	if got := renamedTo(s); len(got) != 0 {
		t.Errorf("idle or done relabeled the tab: %q", got)
	}
	w.handle(statusEvent("s1", "b1", "working", time.Now()))
	if got := renamedTo(s); len(got) != 1 || got[0] != "● sleepy" {
		t.Errorf("working relabeled the tab %q; want one rename to ● sleepy", got)
	}
	now, _ := records.Read(r.File)
	if now.Str("last_active") == "" {
		t.Error("the activity wasn't kept in the record")
	}
}

// Between slow rounds, a tab keeps the PR badge it shows: only the slow
// round looks badges up.
func TestEventsKeepTheBadge(t *testing.T) {
	s := &standIn{answers: map[string]string{view("s1"): strings.Replace(oneTab, "● sleepy 🕒", "● sleepy · PR#7 open 🕒", 1),
		"window rename -s s1 w1 ● sleepy · PR#7 open": ""}}
	a := testApp(t, s)
	sleepy(t, a)
	a.newWatcher().handle(statusEvent("s1", "b1", "working", time.Now()))
	if got := renamedTo(s); len(got) != 1 || got[0] != "● sleepy · PR#7 open" {
		t.Errorf("renames %q", got)
	}
}

// A report from a pane outside any workspace costs no call to Rex.
func TestOtherPanesCostNothing(t *testing.T) {
	s := &standIn{answers: map[string]string{view("s1"): oneTab}}
	a := testApp(t, s)
	sleepy(t, a)
	w := a.newWatcher()
	w.handle(statusEvent("s9", "b9", "working", time.Now()))
	if len(s.calls) != 0 {
		t.Errorf("a pane in another session made calls: %q", s.calls)
	}
	// A pane Rex hasn't shown yet in a workspace's session reads the view
	// again, once.
	w.handle(statusEvent("s1", "b-new", "working", time.Now()))
	if n := s.called(view("s1")); n != 2 {
		t.Errorf("session.view ran %d times; want 2 (first read, then once for the new pane)", n)
	}
}

// A view is read again only for a newer revision.
func TestViewChangesByRevision(t *testing.T) {
	s := &standIn{answers: map[string]string{view("s1"): oneTab}}
	a := testApp(t, s)
	sleepy(t, a)
	w := a.newWatcher()
	w.window("s1", "w1")
	for _, rev := range []int64{2, 3, 4} {
		w.handle(rex.Event{Type: "session_view_changed", Session: "s1", Revision: rev})
	}
	if n := s.called(view("s1")); n != 2 {
		t.Errorf("session.view ran %d times; want 2 (first read, then revision 4)", n)
	}
	if w.snapDue == nil {
		t.Error("a layout change didn't schedule a snapshot")
	}
}

// A tab renamed in Rex gives the workspace its new name, at once.
func TestRenameIsAdopted(t *testing.T) {
	s := &standIn{answers: map[string]string{
		view("s1"):                        `{"revision":4,"session_id":"s1","windows":[{"window_id":"w1","label":"mine","layers":[]}]}`,
		"window rename -s s1 w1 ● mine 🕒": "",
	}}
	a := testApp(t, s)
	r := sleepy(t, a)
	w := a.newWatcher()
	w.handle(rex.Event{Type: "window_label_changed", Session: "s1", Window: "w1"})
	if now, _ := records.Read(r.File); now.Str("display") != "mine" {
		t.Errorf("display = %q", now.Str("display"))
	}
	if got := renamedTo(s); len(got) != 1 || got[0] != "● mine 🕒" {
		t.Errorf("renames %q", got)
	}
	// Another tab's rename, in this session or another, costs no call.
	s.calls = nil
	w.handle(rex.Event{Type: "window_label_changed", Session: "s1", Window: "w2"})
	w.handle(rex.Event{Type: "window_label_changed", Session: "s9", Window: "w1"})
	if len(s.calls) != 0 {
		t.Errorf("renaming other tabs made calls: %q", s.calls)
	}
}

// A dropped event may have been a close or an agent's report: the tabs
// are reconciled, and agents' states read again.
func TestDroppedEventReadsAgain(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: noSession, view("s1"): oneTab,
		"block call -s s1 -b b1 program_status {}": `{"records":[]}`}}
	a := testApp(t, s)
	noteServer(t, a)
	r := sleepy(t, a)
	a.newWatcher().handle(rex.Event{Type: "event_dropped"})
	if s.called("block call -s s1 -b b1 program_status") != 1 {
		t.Errorf("agents' states weren't read again: %q", s.calls)
	}
	if got := status(t, r); got != "archived" {
		t.Errorf("a tab gone when an event was dropped is %s", got)
	}
}

// Renaming a tab keeps the PR badge the last round found, though the new
// name has none.
func TestRenameKeepsTheBadge(t *testing.T) {
	s := &standIn{answers: map[string]string{
		view("s1"): `{"revision":4,"session_id":"s1","windows":[{"window_id":"w1","label":"mine","layers":[]}]}`,
		"window rename -s s1 w1 ● mine · PR#7 open 🕒": "",
	}}
	a := testApp(t, s)
	r := sleepy(t, a)
	w := a.newWatcher()
	w.badges[r.Str("path")] = badge{text: "PR#7 open"}
	w.handle(rex.Event{Type: "window_label_changed", Session: "s1", Window: "w1"})
	if got := renamedTo(s); len(got) != 1 || got[0] != "● mine · PR#7 open 🕒" {
		t.Errorf("renames %q", got)
	}
}

// A close event only starts a reconcile, which asks Rex: a tab Rex still
// shows is never treated as gone, whatever the event said.
func TestCloseEventAsksRex(t *testing.T) {
	s := &standIn{answers: map[string]string{whoami: inst, ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
		"window ls -s s1 --json": `{"revision":1,"session_id":"s1","windows":[{"window_id":"w1","layers":[]}]}`}}
	a := testApp(t, s)
	noteServer(t, a)
	r := sleepy(t, a)
	w := a.newWatcher()
	w.handle(rex.Event{Type: "window_closed", Session: "s1"})
	if got := status(t, r); got != "active" {
		t.Errorf("a tab Rex still shows was %s after a close event", got)
	}
	// Rex failing is no answer either.
	s.answers = map[string]string{}
	w.handle(rex.Event{Type: "session_destroyed", Session: "s1"})
	if got := status(t, r); got != "active" {
		t.Errorf("Rex failing after a close event left it %s", got)
	}
	// Gone, and gone again on the recheck: archived.
	s.answers = map[string]string{whoami: inst, ls: noSession}
	w.handle(rex.Event{Type: "session_destroyed", Session: "s1"})
	if got := status(t, r); got != "archived" {
		t.Errorf("a closed tab is %s", got)
	}
}

// A file changing in a workspace is activity; git's own files and files
// git ignores aren't.
func TestFileChangesClearTheClock(t *testing.T) {
	s := &standIn{answers: map[string]string{view("s1"): oneTab, "window rename -s s1 w1 ● sleepy": ""}}
	a := testApp(t, s)
	r := sleepy(t, a)
	dir := r.Str("path")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	os.WriteFile(dir+"/.git/info/exclude", []byte("dist/\n.claude/\n"), 0o644)
	w := a.newWatcher()
	w.filesChanged([]string{dir + "/.git/index", a.state + "/x.json", a.spares + "/alpha"}, true)
	if got := renamedTo(s); len(got) != 0 {
		t.Errorf("git or rex-board files relabeled the tab: %q", got)
	}
	w.filesChanged([]string{dir + "/dist/app.js", dir + "/.claude/scheduled_tasks.lock", dir}, true)
	if got := renamedTo(s); len(got) != 0 {
		t.Errorf("ignored files relabeled the tab: %q", got)
	}
	w.filesChanged([]string{dir + "/src"}, true)
	if got := renamedTo(s); len(got) != 1 || got[0] != "● sleepy" {
		t.Errorf("a changed file relabeled the tab %q", got)
	}
}

// A slow round puts the clock on a tab with no activity, and keeps it off
// one whose agent works.
func TestRefreshStale(t *testing.T) {
	s := &standIn{answers: map[string]string{ls: `{"sessions":[{"session_id":"s1","label":"alpha"}]}`,
		view("s1"): strings.Replace(oneTab, " 🕒", "", 1), "window rename -s s1 w1 ● sleepy 🕒": ""}}
	a := testApp(t, s)
	sleepy(t, a)
	a.Refresh()
	if got := renamedTo(s); len(got) != 1 || got[0] != "● sleepy 🕒" {
		t.Errorf("renames %q", got)
	}
	s.calls = nil
	s.answers["block call -s s1 -b b1 program_status {}"] = `{"records":[{"state":"working","updated_at":"` + epoch.Now() + `"}]}`
	a.Refresh()
	if got := renamedTo(s); len(got) != 0 {
		t.Errorf("a working agent's tab was relabeled %q", got)
	}
}

// A Board tab keeps the user's rename and PR badge but drops any old clock.
func TestBoardStateChangesTheTabMark(t *testing.T) {
	for _, tc := range []struct{ role, state, want string }{
		{"lead", "", "● mine"},
		{"lead", "waiting", "⏸ mine"},
		{"worker", "claimed", "▶ mine · PR#7 open"},
	} {
		t.Run(tc.role+"-"+tc.state, func(t *testing.T) {
			label := "▷ mine"
			if tc.role == "worker" {
				label += " · PR#7 open"
			}
			s := &standIn{answers: map[string]string{
				view("s1"):                          strings.Replace(oneTab, "● sleepy", label, 1),
				"window rename -s s1 w1 " + tc.want: "",
			}}
			a := testApp(t, s)
			r := sleepy(t, a)
			r.SetString("board_thread", "msg_thread")
			if tc.role == "worker" {
				r.SetString("board_task_id", "msg_thread")
			}
			r.SetString("board_task_state", tc.state)
			r.SetString("created_at", "2020-01-01T00:00:00Z")
			if err := r.Write(); err != nil {
				t.Fatal(err)
			}
			a.newWatcher().relabel(r, false)
			if got := renamedTo(s); len(got) != 1 || got[0] != tc.want {
				t.Errorf("renames %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorkspaceOf(t *testing.T) {
	dirs := []string{"/ws/alpha/a", "/ws/alpha/ab", "/ws/alpha/a/nested"}
	for p, want := range map[string]int{
		"/ws/alpha/a":              0,
		"/ws/alpha/a/src/x.go":     0,
		"/ws/alpha/ab/y":           1,
		"/ws/alpha/a/nested/z":     2,
		"/ws/alpha/abc":            -1,
		"/ws/alpha/a/.git":         -1,
		"/ws/alpha/a/.git/objects": -1,
		"/ws/alpha/a/.github/ci":   0,
		"/ws/.rex-board/w.json":    -1,
		"/ws/.spares/alpha/x":      -1,
		"/elsewhere":               -1,
	} {
		i, ok := workspaceOf(p, dirs)
		if !ok {
			i = -1
		}
		if i != want {
			t.Errorf("workspaceOf(%s) = %d; want %d", p, i, want)
		}
	}
}

// A refresh interval that isn't positive is the default: a ticker can't
// take it.
func TestRoundEvery(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 300 * time.Second, "x": 300 * time.Second, "0": 300 * time.Second,
		"-5": 300 * time.Second, "2": 2 * time.Second, "0.5": 500 * time.Millisecond} {
		t.Setenv("REX_BOARD_REFRESH_SECONDS", v)
		if got := roundEvery(); got != want {
			t.Errorf("REX_BOARD_REFRESH_SECONDS=%q: %v; want %v", v, got, want)
		}
	}
}
