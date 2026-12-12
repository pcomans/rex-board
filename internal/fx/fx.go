// Package fx reads fx's session logs, for subagent panes.
//
// Files and records it relies on (fx 0.0.18, checked against live runs on
// 2026-12-03):
//
//   - $FX_HOME/sessions/v2/<id>/log.jsonl, one record per line with a "kind".
//   - The first record is {"kind":"session_created","workspace":DIR,"role":R}.
//     A subagent's session has role "child".
//   - Turns are "turn_started" and "turn_committed" records; "closed" ends
//     the session. A child is running while its last turn record is
//     turn_started, and taken to have crashed after an hour without a word.
//   - "set" records with key "title" name the session.
//   - "item" records carry a "type" and "data": user (data.text),
//     assistant (data.text, once it's final), tool_running (data.tool_name,
//     data.arguments_json) when a tool starts, tool_call when it's done, and
//     tool_result (data.status "failure" for a failed one).
//
// A log that doesn't parse is skipped quietly: no pane, no activity.
package fx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/lines"
	"github.com/pcomans/rex-board/internal/view"
)

// IdleMinutes is how long a child may go without a word before it's taken
// to have crashed.
const IdleMinutes = 60

// TurnPattern matches the records that start or end a turn.
var TurnPattern = regexp.MustCompile(`"kind":"(turn_started|turn_committed|closed)"`)

// Sessions is where fx keeps its session logs.
func Sessions(fxHome string) string { return filepath.Join(fxHome, "sessions", "v2") }

// A Tracker remembers what it has read from fx logs.
type Tracker struct {
	Lines *lines.Reader
	child map[string]string // log -> its workspace, or "-" if it isn't a child
	turn  map[string]string // log -> its last turn record
}

// NewTracker starts a tracker reading files with r.
func NewTracker(r *lines.Reader) *Tracker {
	return &Tracker{Lines: r, child: map[string]string{}, turn: map[string]string{}}
}

// Workspace is the folder a child session works in, from its log's first
// record, remembered: it never changes. "-" if it isn't a child.
func (t *Tracker) Workspace(log string) string {
	if w, ok := t.child[log]; ok {
		return w
	}
	w := "-"
	if f, err := os.Open(log); err == nil {
		first, _ := bufio.NewReader(f).ReadString('\n')
		f.Close()
		w = childWorkspace(strings.TrimSuffix(first, "\n"))
	}
	t.child[log] = w
	return w
}

func childWorkspace(first string) string {
	var r struct {
		Kind      string `json:"kind"`
		Role      string `json:"role"`
		Workspace string `json:"workspace"`
	}
	if json.Unmarshal([]byte(first), &r) != nil || r.Kind != "session_created" || r.Role != "child" || r.Workspace == "" {
		return "-"
	}
	return r.Workspace
}

// NoteTurns notes a log's last turn record from lines just read from it.
func (t *Tracker) NoteTurns(log string, lines []string) {
	for i := len(lines) - 1; i >= 0; i-- {
		if TurnPattern.MatchString(lines[i]) {
			_, kind, _ := strings.Cut(lines[i], `"kind":"`)
			kind, _, _ = strings.Cut(kind, `"`)
			t.turn[log] = kind
			return
		}
	}
}

// Ended says whether a child has ended: its last turn record isn't
// turn_started, or it hasn't written for an hour.
func (t *Tracker) Ended(log string) bool {
	if k, ok := t.turn[log]; ok && k != "turn_started" {
		return true
	}
	st, err := os.Stat(log)
	if err != nil {
		return true
	}
	return time.Since(st.ModTime()) > IdleMinutes*time.Minute
}

// Recent lists the session logs written in the last hour.
func Recent(fxHome string) []string {
	dir := Sessions(fxHome)
	ents, _ := os.ReadDir(dir)
	var logs []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		log := filepath.Join(dir, e.Name(), "log.jsonl")
		if st, err := os.Stat(log); err == nil && time.Since(st.ModTime()) < IdleMinutes*time.Minute {
			logs = append(logs, log)
		}
	}
	return logs
}

// A record is one line of a log, as far as rex-board reads it.
type record struct {
	Kind  string          `json:"kind"`
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
}

// data is an item's data, as far as rex-board reads it. Missing fields are "".
type data struct {
	Text          string `json:"text"`
	ToolName      string `json:"tool_name"`
	ArgumentsJSON string `json:"arguments_json"`
	Status        string `json:"status"`
}

func (r record) data() (data, bool) {
	var d data
	return d, json.Unmarshal(r.Data, &d) == nil
}

// Title is the title fx gives a session, else the first line of its task
// (60 characters at most), else "subagent". "" if the log doesn't parse.
func Title(log string) string {
	b, err := os.ReadFile(log)
	if err != nil {
		return ""
	}
	title, task := "", ""
	dec := json.NewDecoder(bytes.NewReader(b))
	for dec.More() {
		var r record
		if err := dec.Decode(&r); err != nil {
			return ""
		}
		if r.Kind == "set" && r.Key == "title" {
			var t string
			if json.Unmarshal(r.Value, &t) == nil {
				title = t
			}
		}
		if r.Type == "user" && task == "" {
			if d, ok := r.data(); ok {
				task = d.Text
			}
		}
	}
	if title != "" {
		return title
	}
	if task == "" {
		return "subagent"
	}
	s, _, _ := strings.Cut(task, "\n")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return s
}

// Render is what a subagent pane shows for one log line. fx logs a tool when
// it starts (tool_running) and again when it's done (tool_call); this shows
// the first. Text shows once it's final (assistant).
func Render(line string) []string {
	var r record
	if json.Unmarshal([]byte(line), &r) != nil || r.Kind != "item" {
		return nil
	}
	d, ok := r.data()
	if !ok {
		return nil
	}
	switch r.Type {
	case "user":
		return []string{view.Task(d.Text)}
	case "assistant":
		if s := view.Said(d.Text); s != "" {
			return []string{s}
		}
	case "tool_running":
		var in map[string]any
		_ = json.Unmarshal([]byte(d.ArgumentsJSON), &in) // arguments that don't parse show none
		return []string{view.Tool(d.ToolName, in)}
	case "tool_result":
		if d.Status == "failure" && d.ToolName != "" {
			return []string{view.Failed(d.ToolName + " failed")}
		}
	}
	return nil
}
