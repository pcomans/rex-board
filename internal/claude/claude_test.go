package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/lines"
)

// The fixtures are records copied from real Claude Code 2.1.336 files, with
// their text replaced.

func fixture(t *testing.T, name string) []string {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestRender(t *testing.T) {
	var got []string
	for _, l := range fixture(t, "agent-a1b2c3d4e5f6a7b8c.jsonl") {
		got = append(got, Render(l)...)
	}
	want := []string{
		"\x1b[2mReview the change\x1b[0m\n",
		"\x1b[36m▸ Bash\x1b[0m Show the working tree status",
		"Neutral placeholder text.",
		"\x1b[31m  ✗ Exit code 1\x1b[0m",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Render:\n got %q\nwant %q", got, want)
	}
}

// Terminal control sequences in a transcript's text show as characters: an
// OSC 52 clipboard write, a screen clear, an 8-bit CSI, a carriage return
// and a delete, after each text of the fixture.
func TestRenderShowsControlCharacters(t *testing.T) {
	const sent, shown = `\u001b]52;c;eA==\u0007\u001b[2J\u009b1A\r\u007f`, "␛]52;c;eA==␇␛[2J�1A␍␡"
	with := strings.NewReplacer(
		`"Review the change"`, `"Review the change`+sent+`"`,
		`"Bash"`, `"Bash`+sent+`"`,
		`"Show the working tree status"`, `"Show the working tree status`+sent+`"`,
		`"Neutral placeholder text."`, `"Neutral placeholder text.`+sent+`"`,
		`"Exit code 1\n`, `"Exit code 1`+sent+`\n`,
	)
	var got []string
	for _, l := range fixture(t, "agent-a1b2c3d4e5f6a7b8c.jsonl") {
		got = append(got, Render(with.Replace(l))...)
	}
	want := []string{
		"\x1b[2mReview the change" + shown + "\x1b[0m\n",
		"\x1b[36m▸ Bash" + shown + "\x1b[0m Show the working tree status" + shown,
		"Neutral placeholder text." + shown,
		"\x1b[31m  ✗ Exit code 1" + shown + "\x1b[0m",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Render:\n got %q\nwant %q", got, want)
	}
}

func TestRenderSkipsInjectedMessages(t *testing.T) {
	for _, l := range []string{
		`{"type":"user","message":{"content":"<task-notification>\n<task-id>bg1</task-id>\n<status>completed</status>\n</task-notification>"}}`,
		`{"type":"user","message":{"content":"<system-reminder>\nremember\n</system-reminder>\n"}}`,
		`{"type":"user","message":{"content":"[SYSTEM NOTIFICATION] something"}}`,
		`not json`,
	} {
		if got := Render(l); len(got) != 0 {
			t.Errorf("Render(%s) = %q", l, got)
		}
	}
	got := Render(`{"type":"user","message":{"content":"<system-reminder>x</system-reminder>  Do it"}}`)
	if len(got) != 1 || got[0] != "\x1b[2mDo it\x1b[0m\n" {
		t.Errorf("reminder not stripped: %q", got)
	}
}

func TestLastMessage(t *testing.T) {
	// Bookkeeping records don't count; the assistant message does.
	got, ok := LastMessage("testdata/session.jsonl")
	if !ok || got != 1796318363 {
		t.Errorf("LastMessage = %d, %v", got, ok)
	}
	f := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(f, []byte(`{"type":"cost-state"}`+"\n"+`{"type":"tools-used"}`+"\n"), 0o644)
	if _, ok := LastMessage(f); ok {
		t.Error("bookkeeping counted as a message")
	}
	// Only the last MessageLines lines are read.
	msg := `{"type":"user","timestamp":"2026-12-03T00:00:00Z"}` + "\n"
	os.WriteFile(f, []byte(msg+strings.Repeat(`{"type":"cost-state"}`+"\n", MessageLines)), 0o644)
	if _, ok := LastMessage(f); ok {
		t.Error("a message more than MessageLines from the end counted")
	}
	os.WriteFile(f, []byte(msg+strings.Repeat(`{"type":"cost-state"}`+"\n", MessageLines-1)), 0o644)
	if _, ok := LastMessage(f); !ok {
		t.Error("a message MessageLines from the end didn't count")
	}
	// The last message settles it, even when its time can't be read.
	os.WriteFile(f, []byte(msg+`{"type":"assistant","timestamp":"yesterday"}`+"\n"), 0o644)
	if _, ok := LastMessage(f); ok {
		t.Error("a message whose time can't be read counted")
	}
}

func TestNews(t *testing.T) {
	l := fixture(t, "session.jsonl")
	for _, line := range l[2:] { // a queue record, then an attachment
		notes := News(line)
		if len(notes) != 1 || notes[0] != (Note{"a1b2c3d4e5f6a7b8c", "finished", 1796322950}) {
			t.Errorf("News(%s) = %#v", line, notes)
		}
	}
	waiting := `{"type":"attachment","timestamp":"2026-12-03T18:35:50.497Z","attachment":{"type":"queued_command","prompt":"<task-notification><task-id>x</task-id><status>completed</status><summary>Agent \"x\" is waiting on its own background work</summary></task-notification>"}}`
	if notes := News(waiting); len(notes) != 1 || notes[0].State != "waiting" {
		t.Errorf("waiting = %#v", notes)
	}
	// A TaskStop result, copied from a real one with its text replaced.
	stopped := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"{\"message\":\"Successfully stopped task: a9f9f9f9f9f9f9f9f (Tidy the docs)\",\"task_id\":\"a9f9f9f9f9f9f9f9f\",\"task_type\":\"local_agent\",\"command\":\"Tidy the docs\"}"}]},"timestamp":"2026-12-03T00:29:20.108Z"}`
	if notes := News(stopped); len(notes) != 1 || notes[0] != (Note{"a9f9f9f9f9f9f9f9f", "finished", 1796257760}) {
		t.Errorf("stopped = %#v", notes)
	}
	quoted := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"It said Successfully stopped task: a9f9f9f9f9f9f9f9f"}]},"timestamp":"2026-12-03T00:29:20.108Z"}`
	if notes := News(quoted); len(notes) != 0 {
		t.Errorf("quoted stop text gave %#v", notes)
	}
	if notes := News(l[1]); len(notes) != 0 {
		t.Errorf("a message without news gave %#v", notes)
	}
	if notes := News(strings.Replace(waiting, "2026-12-03T18:35:50.497Z", "soon", 1)); len(notes) != 0 {
		t.Errorf("news with a time that can't be read gave %#v", notes)
	}
}

// A foreground subagent has ended once its meta.json says finished
// (testdata/agent-a0f0f0f0f0f0f0f0f.meta.json is a real one from an older
// Claude Code, its text replaced), whatever the news says.
func TestForegroundEnded(t *testing.T) {
	dir := t.TempDir()
	subs := filepath.Join(ProjectDir(dir, "/work/space"), "conv1", "subagents")
	os.MkdirAll(subs, 0o755)
	os.MkdirAll(filepath.Join(dir, "sessions"), 0o755)
	os.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(os.Getpid())+".json"), []byte(`{"pid":1,"sessionId":"conv1"}`), 0o644)
	log := filepath.Join(subs, "agent-a0f0f0f0f0f0f0f0f.jsonl")
	meta := strings.TrimSuffix(log, ".jsonl") + ".meta.json"
	os.WriteFile(log, nil, 0o644)
	b, _ := os.ReadFile("testdata/agent-a0f0f0f0f0f0f0f0f.meta.json")
	os.WriteFile(meta, []byte(strings.Replace(string(b), `,"finished":true`, "", 1)), 0o644)

	tr := NewTracker(dir, lines.NewReader())
	tr.RefreshLive()
	if tr.Ended(log) {
		t.Error("a running foreground subagent has ended")
	}
	os.WriteFile(meta, b, 0o644)
	if !tr.Ended(log) {
		t.Error("a finished foreground subagent hasn't ended")
	}
	if Title(log) != "Trace the request path" {
		t.Errorf("Title = %q", Title(log))
	}
}

// A background subagent ends when its session's latest news says finished
// and it hasn't written since, or when its session stops running.
func TestTrackerEnded(t *testing.T) {
	dir := t.TempDir()
	proj := ProjectDir(dir, "/work/space")
	subs := filepath.Join(proj, "conv1", "subagents")
	os.MkdirAll(subs, 0o755)
	os.MkdirAll(filepath.Join(dir, "sessions"), 0o755)
	copyFile(t, "testdata/agent-a1b2c3d4e5f6a7b8c.jsonl", filepath.Join(subs, "agent-a1b2c3d4e5f6a7b8c.jsonl"))
	copyFile(t, "testdata/agent-a1b2c3d4e5f6a7b8c.meta.json", filepath.Join(subs, "agent-a1b2c3d4e5f6a7b8c.meta.json"))
	log := filepath.Join(subs, "agent-a1b2c3d4e5f6a7b8c.jsonl")
	os.WriteFile(SessionOf(log), nil, 0o644)
	before := time.Unix(1796322950-60, 0) // a minute before the finished news
	os.Chtimes(log, before, before)

	tr := NewTracker(dir, lines.NewReader())
	tr.RefreshLive()
	if !tr.Ended(log) {
		t.Error("a subagent of a session that isn't running hasn't ended")
	}
	os.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(os.Getpid())+".json"), []byte(`{"pid":1,"sessionId":"conv1"}`), 0o644)
	tr.RefreshLive()
	if got := tr.Subagents("/work/space"); len(got) != 1 || got[0] != log {
		t.Errorf("Subagents = %q", got)
	}
	tr.ReadNews(SessionOf(log))
	recent := time.Now()
	os.Chtimes(log, recent, recent)
	if tr.Ended(log) {
		t.Error("ended without news")
	}
	quiet := time.Now().Add(-(Dormant + 60) * time.Second)
	os.Chtimes(log, quiet, quiet)
	if !tr.Ended(log) {
		t.Error("no news and quiet for longer than Dormant, but not ended")
	}
	os.Chtimes(log, before, before)
	f, _ := os.OpenFile(SessionOf(log), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(fixture(t, "session.jsonl")[3] + "\n")
	f.Close()
	tr.ReadNews(SessionOf(log))
	if !tr.Ended(log) {
		t.Error("finished, and quiet since, but not ended")
	}
	now := time.Now()
	os.Chtimes(log, now, now)
	if tr.Ended(log) {
		t.Error("written after the finished news, but taken as ended")
	}
	// Written after the news, but not for an hour: ended, as its pane,
	// which may not have seen the news, also decides.
	quietResumed := now.Add(-(Dormant + 60) * time.Second)
	os.Chtimes(log, quietResumed, quietResumed)
	if !tr.Ended(log) || !NewTracker(dir, lines.NewReader()).endedFresh(log) {
		t.Error("resumed, then quiet for longer than Dormant, but not ended")
	}
	os.Chtimes(log, now, now)
	waiting := `{"type":"attachment","timestamp":"` + now.UTC().Format(time.RFC3339) + `","attachment":{"type":"queued_command","prompt":"<task-notification><task-id>a1b2c3d4e5f6a7b8c</task-id><status>completed</status><summary>Agent \"x\" is waiting on its own background work</summary></task-notification>"}}`
	f, _ = os.OpenFile(SessionOf(log), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(waiting + "\n")
	f.Close()
	tr.ReadNews(SessionOf(log))
	if tr.Ended(log) {
		t.Error("waiting on its background work, but taken as ended")
	}
	old := now.Add(-(Dormant + 60) * time.Second)
	os.Chtimes(log, old, old)
	if !tr.Ended(log) {
		t.Error("waiting and quiet for longer than Dormant, but not ended")
	}
	if Title(log) != "Review the change" {
		t.Errorf("Title = %q", Title(log))
	}
}

func copyFile(t *testing.T, from, to string) {
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(to, b, 0o644)
}

// endedFresh is Ended for a tracker that has seen no news, as a pane's does.
func (t *Tracker) endedFresh(log string) bool {
	t.RefreshLive()
	return t.Ended(log)
}
