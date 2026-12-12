package fx

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/lines"
)

// testdata/log.jsonl is records copied from a real fx 0.0.18 child session
// log, with their text replaced.

func TestRender(t *testing.T) {
	b, err := os.ReadFile("testdata/log.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		got = append(got, Render(l)...)
	}
	want := []string{
		"\x1b[2mAudit the docs\nin detail\x1b[0m\n",
		"\x1b[36m▸ shell\x1b[0m README.md",
		"Neutral placeholder text.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Render:\n got %q\nwant %q", got, want)
	}
	failure := `{"kind":"item","type":"tool_result","data":{"tool_name":"shell","status":"failure"}}`
	if got := Render(failure); len(got) != 1 || got[0] != "\x1b[31m  ✗ shell failed\x1b[0m" {
		t.Errorf("failure = %q", got)
	}
}

// Terminal control sequences in a log's text show as characters: an OSC 52
// clipboard write, a screen clear, an 8-bit CSI, a carriage return and a
// delete, after each text of the fixture.
func TestRenderShowsControlCharacters(t *testing.T) {
	const sent, shown = `\u001b]52;c;eA==\u0007\u001b[2J\u009b1A\r\u007f`, "␛]52;c;eA==␇␛[2J�1A␍␡"
	b, err := os.ReadFile("testdata/log.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	with := strings.NewReplacer(
		`in detail"`, `in detail`+sent+`"`,
		`"shell"`, `"shell`+sent+`"`,
		`README.md\"`, `README.md`+strings.ReplaceAll(sent, `\`, `\\`)+`\"`, // JSON inside JSON
		`"Neutral placeholder text."`, `"Neutral placeholder text.`+sent+`"`,
	)
	var got []string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		got = append(got, Render(with.Replace(l))...)
	}
	got = append(got, Render(`{"kind":"item","type":"tool_result","data":{"tool_name":"shell`+sent+`","status":"failure"}}`)...)
	want := []string{
		"\x1b[2mAudit the docs\nin detail" + shown + "\x1b[0m\n",
		"\x1b[36m▸ shell" + shown + "\x1b[0m README.md" + shown,
		"Neutral placeholder text." + shown,
		"\x1b[31m  ✗ shell" + shown + " failed\x1b[0m",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Render:\n got %q\nwant %q", got, want)
	}
}

func TestTracker(t *testing.T) {
	log := filepath.Join(t.TempDir(), "s1", "log.jsonl")
	os.MkdirAll(filepath.Dir(log), 0o755)
	b, _ := os.ReadFile("testdata/log.jsonl")
	l := strings.Split(string(b), "\n")
	// Up to the tool call: the turn is running.
	os.WriteFile(log, []byte(strings.Join(l[:5], "\n")+"\n"), 0o644)
	tr := NewTracker(lines.NewReader())
	if w := tr.Workspace(log); w != "/Users/someone/rex-workspaces/demo/task" {
		t.Errorf("Workspace = %q", w)
	}
	tr.NoteTurns(log, tr.Lines.New(log, TurnPattern))
	if tr.Ended(log) {
		t.Error("a running turn has ended")
	}
	if Title(log) != "Docs audit" {
		t.Errorf("Title = %q", Title(log))
	}
	os.WriteFile(log, b, 0o644)
	tr.NoteTurns(log, tr.Lines.New(log, TurnPattern))
	if !tr.Ended(log) {
		t.Error("a committed turn hasn't ended")
	}
}

func TestWorkspaceOfRootOrBrokenLog(t *testing.T) {
	dir := t.TempDir()
	tr := NewTracker(lines.NewReader())
	for name, first := range map[string]string{
		"root":   `{"kind":"session_created","workspace":"/w","role":"root"}`,
		"broken": `not json`,
	} {
		log := filepath.Join(dir, name+".jsonl")
		os.WriteFile(log, []byte(first+"\n"), 0o644)
		if w := tr.Workspace(log); w != "-" {
			t.Errorf("%s: Workspace = %q", name, w)
		}
	}
}

func TestTitleFallsBackToTask(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log.jsonl")
	os.WriteFile(log, []byte(`{"kind":"session_created","role":"child"}`+"\n"+
		`{"kind":"item","type":"user","data":{"text":"`+strings.Repeat("x", 70)+`\nsecond line"}}`+"\n"), 0o644)
	if got := Title(log); got != strings.Repeat("x", 60) {
		t.Errorf("Title = %q", got)
	}
}
