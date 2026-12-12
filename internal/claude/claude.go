// Package claude reads Claude Code's files: session transcripts, for a
// workspace's last activity, and subagent transcripts, for subagent panes.
//
// Files and records it relies on (Claude Code 2.1.336, checked against live
// runs on 2026-12-03):
//
//   - $CLAUDE_CONFIG_DIR/projects/<folder>/<session>.jsonl, the session
//     transcript. <folder> is the session's folder with every character but
//     letters and digits made '-'. Records with "type" user or assistant are
//     messages and carry a "timestamp"; other records (cost-state,
//     tools-used, ...) are bookkeeping Claude appends just by opening,
//     resuming or quitting.
//   - <folder>/<session>/subagents/agent-<id>.jsonl, a subagent's transcript,
//     and agent-<id>.meta.json beside it, with "description",
//     "requestShape" (background or foreground) and, once a foreground
//     subagent is done, "finished":true.
//   - The session transcript gets a notification each time a background
//     subagent stops, in an attachment's "prompt" or a queue record's
//     "content": <task-id>ID</task-id> ... <status>completed</status>
//     ... <summary>...</summary>. "completed" means finished, or "waiting on
//     its own background work" when the summary says so; meta.json's
//     finished and SubagentHandback can't tell the two apart.
//   - When the parent agent stops a subagent (TaskStop), the session
//     transcript gets a user record whose tool_result content is JSON:
//     {"message":"Successfully stopped task: <id> (...)","task_id":"<id>",...}.
//     No notification follows. (Claude Code 2.1.336.)
//   - A subagent waiting on its own background work gets no further
//     notification if that work dies, and one whose session crashed gets
//     none at all, so one that hasn't written for Dormant seconds counts as
//     ended until it writes again.
//   - sessions/<pid>.json lists each running session: {"pid":..,"sessionId":".."}.
//
// When a format changes, nothing here fails loudly: a record that doesn't
// parse counts as no activity and no news.
package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/lines"
)

// Grace is how many seconds a transcript may be written after its finished
// notification.
const Grace = 5

// Dormant is how many seconds a subagent that hasn't finished may go without
// writing before its pane closes.
const Dormant = 3600

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// ProjectDir is where Claude keeps the transcripts of sessions run in dir.
func ProjectDir(claudeDir, dir string) string {
	return filepath.Join(claudeDir, "projects", nonAlnum.ReplaceAllString(dir, "-"))
}

// NewestTranscript is the most recently changed session transcript for dir.
func NewestTranscript(claudeDir, dir string) (string, bool) {
	files, _ := filepath.Glob(filepath.Join(ProjectDir(claudeDir, dir), "*.jsonl"))
	best, bestTime := "", int64(0)
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if t := st.ModTime().UnixNano(); best == "" || t > bestTime {
			best, bestTime = f, t
		}
	}
	return best, best != ""
}

// LastMessage is when the last message in a session transcript was
// written: not the file's time, since Claude appends bookkeeping records
// just by opening, resuming or quitting. It reads from the end, at most
// MessageLines lines. ok is false if there's no message there, or the last
// one's time can't be read.
func LastMessage(transcript string) (int64, bool) {
	n := 0
	for l := range lines.Backward(transcript) {
		if n++; n > MessageLines {
			break
		}
		var r struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal(l, &r) != nil || r.Type != "user" && r.Type != "assistant" || r.Timestamp == "" {
			continue
		}
		return epoch.Parse(r.Timestamp)
	}
	return 0, false
}

// MessageLines is how far from a transcript's end LastMessage looks.
const MessageLines = 200

// A Note is the latest news about a background subagent: "finished" or
// "waiting", and when it was written.
type Note struct {
	ID, State string
	At        int64
}

var (
	taskID   = regexp.MustCompile(`<task-id>|Successfully stopped task`)
	stopText = "Successfully stopped task: "
	newsRe   = regexp.MustCompile(`<task-id>([^<]*)</task-id>[^\x00]*?<status>([^<]*)</status>(?:[^\x00]*?<summary>([^<]*)</summary>)?`)
	doneRe   = regexp.MustCompile(`^(completed|failed|killed|stopped|cancell?ed|error)$`)
	waitText = "waiting on its own background work"
)

// News reads the notifications in a session transcript line. A line that
// doesn't parse, or whose time can't be read, has none.
func News(line string) []Note {
	var r struct {
		Timestamp  string `json:"timestamp"`
		Attachment struct {
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
		Content json.RawMessage `json:"content"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &r) != nil {
		return nil
	}
	var at int64
	if r.Timestamp != "" {
		t, ok := epoch.Parse(r.Timestamp)
		if !ok {
			return nil
		}
		at = t
	}
	var notes []Note
	var parts []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(r.Message.Content, &parts) == nil {
		for _, p := range parts {
			var text string
			var stop struct {
				Message string `json:"message"`
				TaskID  string `json:"task_id"`
			}
			if p.Type == "tool_result" && json.Unmarshal(p.Content, &text) == nil &&
				json.Unmarshal([]byte(text), &stop) == nil && stop.TaskID != "" &&
				strings.HasPrefix(stop.Message, stopText+stop.TaskID) {
				notes = append(notes, Note{stop.TaskID, "finished", at})
			}
		}
	}
	for _, raw := range []json.RawMessage{r.Attachment.Prompt, r.Content, r.Message.Content} {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			continue // missing, or not text (a message's list of parts)
		}
		for _, m := range newsRe.FindAllStringSubmatch(s, -1) {
			state := "waiting"
			if doneRe.MatchString(m[2]) && !strings.Contains(m[3], waitText) {
				state = "finished"
			}
			notes = append(notes, Note{m[1], state, at})
		}
	}
	return notes
}

// A Tracker follows running sessions and their subagents, reading each
// session transcript once, incrementally, and remembering what it learned.
type Tracker struct {
	Dir   string // $CLAUDE_CONFIG_DIR
	Lines *lines.Reader
	news  map[string]Note
	shape map[string]string // subagent transcript -> background|foreground
	live  map[string]bool   // session ids running now
}

// NewTracker starts a tracker for the Claude folder dir, reading files with r.
func NewTracker(dir string, r *lines.Reader) *Tracker {
	return &Tracker{Dir: dir, Lines: r, news: map[string]Note{}, shape: map[string]string{}, live: map[string]bool{}}
}

var sessionIDRe = regexp.MustCompile(`"sessionId":"([^"]+)"`)

// RefreshLive notes the sessions running now: Claude lists each in
// sessions/<pid>.json, and its process must still be alive.
func (t *Tracker) RefreshLive() {
	t.live = map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(t.Dir, "sessions", "*.json"))
	for _, f := range files {
		pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".json"))
		if err != nil || syscall.Kill(pid, 0) != nil {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue // it ended just now
		}
		if m := sessionIDRe.FindSubmatch(b); m != nil {
			t.live[string(m[1])] = true
		}
	}
}

// ReadNews notes the latest notification about each subagent in a session
// transcript. These files grow large, so only what's new is read.
func (t *Tracker) ReadNews(transcript string) {
	for _, l := range t.Lines.New(transcript, taskID) {
		for _, n := range News(l) {
			t.news[n.ID] = n
		}
	}
}

// SessionOf is the session transcript a subagent transcript belongs to:
// .../projects/<folder>/<session>/subagents/agent-<id>.jsonl ->
// .../projects/<folder>/<session>.jsonl
func SessionOf(log string) string { return filepath.Dir(filepath.Dir(log)) + ".jsonl" }

var shapeRe = regexp.MustCompile(`"requestShape":"([^"]*)"`)

// Ended says whether a subagent has ended. A foreground subagent has ended
// once meta.json says finished. A background one has ended when the latest
// news says finished (or stopped) and it hasn't written since, when it
// hasn't written for Dormant seconds, or when its session isn't running any
// more.
func (t *Tracker) Ended(log string) bool {
	if !t.live[filepath.Base(filepath.Dir(filepath.Dir(log)))] {
		return true
	}
	meta := strings.TrimSuffix(log, ".jsonl") + ".meta.json"
	if t.shape[log] == "" {
		if b, err := os.ReadFile(meta); err == nil {
			if m := shapeRe.FindSubmatch(b); m != nil {
				t.shape[log] = string(m[1])
			}
		}
	}
	if t.shape[log] == "foreground" {
		b, err := os.ReadFile(meta)
		return err == nil && strings.Contains(string(b), `"finished":true`)
	}
	id := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(log), ".jsonl"), "agent-")
	n := t.news[id]
	st, err := os.Stat(log)
	if err != nil {
		return n.State == "finished"
	}
	// Quiet wins over everything else, so this process and the pane agree
	// even when the pane saw less of the news.
	if time.Now().Unix()-st.ModTime().Unix() > Dormant {
		return true
	}
	return n.State == "finished" && st.ModTime().Unix() <= n.At+Grace // resumed if it has written since
}

// Subagents lists the subagent transcripts of the running sessions in dir.
func (t *Tracker) Subagents(dir string) []string {
	var logs []string
	proj := ProjectDir(t.Dir, dir)
	if _, err := os.Stat(proj); err != nil {
		return nil // no Claude sessions here
	}
	for id := range t.live {
		found, _ := filepath.Glob(filepath.Join(proj, id, "subagents", "agent-*.jsonl"))
		logs = append(logs, found...)
	}
	return logs
}

// Title is a subagent's task, from meta.json, or "subagent". "" if
// meta.json can't be read.
func Title(log string) string {
	b, err := os.ReadFile(strings.TrimSuffix(log, ".jsonl") + ".meta.json")
	if err != nil {
		return ""
	}
	var m struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	if m.Description != "" {
		return m.Description
	}
	return "subagent"
}
