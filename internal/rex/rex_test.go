package rex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The answers in testdata were captured from a live Rex server (API
// revision 31) with read-only calls, and scrubbed of names and paths.
// events.jsonl follows the event reference the server serves at /llms.txt,
// with ids and a program status record from the captured answers.

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit is b, a JSON document, with the field at path (dot-separated keys
// and list indexes) set to v, or removed if v is drop.
func edit(t *testing.T, b []byte, path string, v any) []byte {
	t.Helper()
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	keys := strings.Split(path, ".")
	at := doc
	for _, k := range keys[:len(keys)-1] {
		switch c := at.(type) {
		case map[string]any:
			at = c[k]
		case []any:
			i, _ := strconv.Atoi(k)
			at = c[i]
		}
	}
	last := keys[len(keys)-1]
	switch c := at.(type) {
	case map[string]any:
		if v == drop {
			delete(c, last)
		} else {
			c[last] = v
		}
	case []any:
		i, _ := strconv.Atoi(last)
		c[i] = v
	default:
		t.Fatalf("no %s in %s", path, b)
	}
	out, _ := json.Marshal(doc)
	return out
}

var drop = &struct{}{}

// cli is a Rex whose rex CLI answers every call with answer.
func cli(answer []byte) *Rex {
	return &Rex{Run: func(bool, ...string) ([]byte, bool) { return answer, true }}
}

// A change to an answer, and whether the answer stays valid.
type change struct {
	path string
	to   any
	ok   bool
}

func TestSessions(t *testing.T) {
	b := fixture(t, "session-list.json")
	if s, ok := cli(b).Sessions(); !ok || len(s) != 3 || s[0].Label != "alpha" || !strings.HasPrefix(s[0].ID, "session:") {
		t.Fatalf("Sessions = %v, %v", s, ok)
	}
	for _, c := range []change{
		{"sessions", drop, false}, {"sessions", nil, false}, {"sessions", "x", false},
		{"sessions.0.session_id", drop, false}, {"sessions.0.session_id", nil, false}, {"sessions.0.session_id", 7, false},
		{"sessions.0.label", drop, false}, {"sessions.0.label", 7, false},
		{"sessions.0", "x", false}, {"sessions", []any{}, true},
	} {
		if _, ok := cli(edit(t, b, c.path, c.to)).Sessions(); ok != c.ok {
			t.Errorf("%s = %v: ok = %v; want %v", c.path, c.to, ok, c.ok)
		}
	}
}

func TestSessionView(t *testing.T) {
	b := fixture(t, "session-view.json")
	var raw struct {
		SessionID string `json:"session_id"`
	}
	json.Unmarshal(b, &raw)
	sid := raw.SessionID
	v, ok := cli(b).SessionView(sid)
	if !ok || v.Revision != 9 || len(v.Windows) != 1 || len(v.Windows[0].Layers) != 4 || len(v.Windows[0].Blocks()) != 4 || v.ActiveWindowID != v.Windows[0].ID {
		t.Fatalf("SessionView = %+v, %v", v, ok)
	}
	for _, c := range []change{
		{"revision", drop, false}, {"revision", "9", false}, {"revision", nil, false},
		{"session_id", drop, false}, {"session_id", 7, false}, {"session_id", "session:other", false},
		{"windows", nil, false}, {"windows", "x", false}, {"windows", drop, true},
		{"windows.0.window_id", drop, false}, {"windows.0.window_id", 7, false},
		{"windows.0.layers", drop, false}, {"windows.0.layers", nil, false}, {"windows.0.layers", "x", false},
		{"windows.0.label", drop, true}, {"windows.0.label", 7, false},
		{"windows.0.layers.1.kind", drop, false}, {"windows.0.layers.1.kind", 7, false},
		{"windows.0.layers.1.blocks", drop, false}, {"windows.0.layers.1.blocks", nil, false},
		{"windows.0.layers.1.blocks.0.block_id", drop, false}, {"windows.0.layers.1.blocks.0.block_id", nil, false},
		{"windows.0.layers.1.blocks.0.block_id", 7, false},
		{"active_window_id", drop, true}, {"label", drop, true},
	} {
		if _, ok := cli(edit(t, b, c.path, c.to)).SessionView(sid); ok != c.ok {
			t.Errorf("%s = %v: ok = %v; want %v", c.path, c.to, ok, c.ok)
		}
	}
	// A session whose last tab closed: the server leaves windows out.
	b = fixture(t, "session-view-no-windows.json")
	json.Unmarshal(b, &raw)
	if v, ok := cli(b).SessionView(raw.SessionID); !ok || len(v.Windows) != 0 {
		t.Errorf("no windows: SessionView = %+v, %v", v, ok)
	}
}

// window ls answers with the session's view, windows always listed.
func TestWindows(t *testing.T) {
	b := fixture(t, "window-ls-no-windows.json")
	var raw struct {
		SessionID string `json:"session_id"`
	}
	json.Unmarshal(b, &raw)
	if w, ok := cli(b).Windows(raw.SessionID); !ok || w == nil || len(w) != 0 {
		t.Errorf("Windows = %v, %v; want none, ok", w, ok)
	}
	if _, ok := cli(b).Windows("session:other"); ok {
		t.Error("another session's windows were taken")
	}
	for _, c := range []change{{"session_id", drop, false}, {"revision", drop, false}, {"windows", nil, false}} {
		if _, ok := cli(edit(t, b, c.path, c.to)).Windows(raw.SessionID); ok != c.ok {
			t.Errorf("%s = %v: ok = %v; want %v", c.path, c.to, ok, c.ok)
		}
	}
}

func TestProgramStatus(t *testing.T) {
	b := fixture(t, "program-status.json")
	if s, ok := cli(b).ProgramStatus("s", "b"); !ok || len(s) != 1 || s[0].State != "done" || s[0].UpdatedAt == "" {
		t.Fatalf("ProgramStatus = %v, %v", s, ok)
	}
	for _, c := range []change{
		{"records", drop, false}, {"records", nil, false}, {"records", "x", false}, {"records", []any{}, true},
		{"records.0.state", drop, false}, {"records.0.state", 7, false}, {"records.0.state", "sleeping", false},
		{"records.0.state", "working", true},
		{"records.0.updated_at", drop, false}, {"records.0.updated_at", nil, false}, {"records.0.updated_at", 7, false},
		{"records.0.app", drop, true},
	} {
		if _, ok := cli(edit(t, b, c.path, c.to)).ProgramStatus("s", "b"); ok != c.ok {
			t.Errorf("%s = %v: ok = %v; want %v", c.path, c.to, ok, c.ok)
		}
	}
}

func TestPaneProcess(t *testing.T) {
	b := fixture(t, "process.json")
	if p, ok := cli(b).PaneProcess("s", "b"); !ok || p.Foreground == nil || p.Foreground.PID != 2586 || p.Cwd() != "/Users/me/rex-workspaces/alpha/fix-login" {
		t.Fatalf("PaneProcess = %+v, %v", p, ok)
	}
	for _, c := range []change{
		{"foreground.pid", drop, false}, {"foreground.pid", "1", false}, {"foreground", "x", false},
		{"ancestors.0.pid", nil, false}, {"ancestors", "x", false},
		{"foreground", nil, true}, {"foreground.cwd", drop, true},
	} {
		if _, ok := cli(edit(t, b, c.path, c.to)).PaneProcess("s", "b"); ok != c.ok {
			t.Errorf("%s = %v: ok = %v; want %v", c.path, c.to, ok, c.ok)
		}
	}
	if _, ok := cli([]byte("null")).PaneProcess("s", "b"); ok {
		t.Error("null is a process")
	}
}

func TestInstanceID(t *testing.T) {
	b := fixture(t, "whoami.json")
	if id := cli(b).InstanceID(); id != "97b97083-6d89-46ff-adf2-7692f40847c3" {
		t.Errorf("InstanceID = %q", id)
	}
	for _, to := range []any{drop, nil, 7} {
		if id := cli(edit(t, b, "instance_id", to)).InstanceID(); id != "" {
			t.Errorf("instance_id = %v: InstanceID = %q", to, id)
		}
	}
}

// Over the socket the same checks hold: server.status, and a view with
// windows null or left out.
func TestOverTheSocket(t *testing.T) {
	s := newStandIn(t)
	status := json.RawMessage(fixture(t, "server-status.json"))
	s.set("server.status", func(json.RawMessage) (any, bool) { return status, true })
	r := &Rex{sock: &socket{}}
	defer r.conn().Close()
	if id := r.InstanceID(); id != "97b97083-6d89-46ff-adf2-7692f40847c3" {
		t.Errorf("InstanceID = %q", id)
	}
	view := json.RawMessage(fixture(t, "session-view-no-windows.json"))
	s.set("session.view", func(json.RawMessage) (any, bool) { return view, true })
	var raw struct {
		SessionID string `json:"session_id"`
	}
	json.Unmarshal(view, &raw)
	if w, ok := r.Windows(raw.SessionID); !ok || len(w) != 0 {
		t.Errorf("no windows: Windows = %v, %v", w, ok)
	}
	for _, bad := range []string{`null`, `{}`, `{"revision":3,"session_id":"` + raw.SessionID + `","windows":null}`} {
		s.set("session.view", func(json.RawMessage) (any, bool) { return json.RawMessage(bad), true })
		if w, ok := r.Windows(raw.SessionID); ok {
			t.Errorf("view %s: Windows = %v, ok", bad, w)
		}
	}
}

// events are the messages in events.jsonl, by event type.
func events(t *testing.T) map[string][]byte {
	t.Helper()
	m := map[string][]byte{}
	sc := bufio.NewScanner(bytes.NewReader(fixture(t, "events.jsonl")))
	for sc.Scan() {
		var e struct {
			Payload json.RawMessage
		}
		json.Unmarshal(sc.Bytes(), &e)
		ev, _ := parseEvent(e.Payload)
		m[ev.Type] = append([]byte(nil), e.Payload...)
	}
	return m
}

func TestEvents(t *testing.T) {
	const sid, wid, bid = "session:01a241b8-abf1-7e53-af36-f9e1a85a665e", "window:01a241b8-ac1a-7007-9313-70eb002ef1bc", "block:01a241b8-abf1-7ee4-acc8-41ea215d46e6"
	m := events(t)
	for typ, want := range map[string]Event{
		"session_created":        {Type: "session_created"},
		"session_destroyed":      {Type: "session_destroyed", Session: sid},
		"event_dropped":          {Type: "event_dropped", Session: sid},
		"window_closed":          {Type: "window_closed", Session: sid},
		"session_view_changed":   {Type: "session_view_changed", Session: sid, Revision: 10},
		"session_label_changed":  {Type: "session_label_changed", Session: sid, Label: "alpha"},
		"window_label_changed":   {Type: "window_label_changed", Session: sid, Window: wid},
		"program_status_changed": {Type: "program_status_changed", Session: sid, Block: bid, Status: Status{State: "done", UpdatedAt: "2026-12-04T07:42:43.912006-08:00"}},
	} {
		if got, outcome := parseEvent(m[typ]); outcome != eventOK || got != want {
			t.Errorf("%s: %+v, %v; want %+v", typ, got, outcome, want)
		}
	}
	const in, block, status = "payload.event.payload.", "payload.event.payload.payload.", "payload.event.payload.payload.record."
	for _, c := range []struct {
		typ, path string
		to        any
		want      eventOutcome
	}{
		{"session_destroyed", "payload.session_id", drop, eventInvalid},
		{"session_destroyed", "payload.session_id", 7, eventInvalid},
		{"session_destroyed", "payload", drop, eventInvalid},
		{"event_dropped", "payload.session_id", drop, eventOK}, // an event about the whole server
		{"event_dropped", "payload.session_id", 7, eventInvalid},
		{"event_dropped", "payload", "x", eventInvalid},
		{"window_closed", "payload.session_id", drop, eventInvalid},
		{"window_closed", "payload.session_id", nil, eventInvalid},
		{"window_closed", "payload.event", drop, eventInvalid},
		{"window_closed", "payload.event.type", 7, eventInvalid},
		{"session_view_changed", in + "revision", drop, eventInvalid},
		{"session_view_changed", in + "revision", "10", eventInvalid},
		{"session_view_changed", "payload.event.payload", nil, eventInvalid},
		{"session_label_changed", in + "label", drop, eventInvalid},
		{"session_label_changed", in + "label", 7, eventInvalid},
		{"window_label_changed", in + "window_id", drop, eventInvalid},
		{"window_label_changed", in + "window_id", nil, eventInvalid},
		{"window_label_changed", in + "label", drop, eventOK}, // not read
		{"program_status_changed", in + "block_id", drop, eventInvalid},
		{"program_status_changed", in + "block_id", 7, eventInvalid},
		{"program_status_changed", in + "name", drop, eventInvalid},
		{"program_status_changed", in + "name", "bell", eventUnknown},
		{"program_status_changed", block + "record", drop, eventInvalid},
		{"program_status_changed", block + "record", "x", eventInvalid},
		{"program_status_changed", status + "state", drop, eventInvalid},
		{"program_status_changed", status + "state", "sleeping", eventInvalid},
		{"program_status_changed", status + "state", 7, eventInvalid},
		{"program_status_changed", status + "updated_at", drop, eventInvalid},
		{"program_status_changed", status + "updated_at", nil, eventInvalid},
		{"window_closed", "payload.event.type", "window_created", eventUnknown},
		{"session_created", "type", "session_moved", eventUnknown},
		{"session_created", "type", drop, eventInvalid},
	} {
		if _, got := parseEvent(edit(t, m[c.typ], c.path, c.to)); got != c.want {
			t.Errorf("%s with %s = %v: %v; want %v", c.typ, c.path, c.to, got, c.want)
		}
	}
	if _, got := parseEvent(json.RawMessage(`null`)); got != eventInvalid {
		t.Errorf("null: %v", got)
	}
}

// Where $REX_BOARD_REX stands in for Rex, a background process never
// dials the server: what would answer there sees no connection.
func TestStandInNeverDials(t *testing.T) {
	s := newStandIn(t)
	t.Setenv("REX_BOARD_REX", "/usr/bin/false")
	r := New(true)
	if r.OverSocket() {
		t.Fatal("a background Rex with a stand-in talks over the socket")
	}
	if _, ok := r.Sessions(); ok {
		t.Error("the failing stand-in answered")
	}
	s.mu.Lock()
	n := len(s.conns)
	s.mu.Unlock()
	if n != 0 {
		t.Errorf("the server saw %d connections", n)
	}
	t.Setenv("REX_BOARD_REX", "")
	if !New(true).OverSocket() || New(false).OverSocket() {
		t.Error("without a stand-in, only a background Rex talks over the socket")
	}
}

// The config's rex path reaches every process Rex starts, without
// switching the socket off.
func TestRexCLIGoesOnPath(t *testing.T) {
	t.Setenv("REX_BOARD_REX", "")
	t.Setenv("REX_BOARD_REX_CLI", "/opt/rex-cli/bin/rex")
	t.Setenv("PATH", "/usr/bin:/bin")
	FindOnPath(t.TempDir())
	if p := os.Getenv("PATH"); p != "/opt/rex-cli/bin:/usr/bin:/bin" {
		t.Errorf("PATH = %s", p)
	}
	if !New(true).OverSocket() {
		t.Error("the rex path switched the socket off")
	}
}
