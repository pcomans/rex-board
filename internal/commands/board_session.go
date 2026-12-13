package commands

import (
	"path/filepath"
	"regexp"

	"github.com/pcomans/rex-board/internal/records"
)

var sessionUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var fxSessionID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// Rex's program_resume_records carries the exact command reported by
// the foreground harness. Extract only known session identifiers.
func sessionID(agent, fxHome string, args []string) string {
	if len(args) != 3 {
		return ""
	}
	program, action, id := filepath.Base(args[0]), args[1], args[2]
	switch agent {
	case "Codex":
		if program == "codex" && action == "resume" && sessionUUID.MatchString(id) {
			return id
		}
	case "Claude Code":
		if program == "claude" && action == "--resume" && sessionUUID.MatchString(id) {
			return id
		}
	case "fx":
		if program == "fx" && action == "--resume" && filepath.Dir(id) == filepath.Join(fxHome, "sessions", "v2") && fxSessionID.MatchString(filepath.Base(id)) && filepath.Base(id) != "last" {
			return filepath.Base(id)
		}
	}
	return ""
}

func (w *watcher) captureSession(r *records.Record, bid string) {
	if r.Has("board_session") || r.Str("status") != "active" {
		return
	}
	sid := r.Str("session_id")
	win, ok := w.window(sid, r.Str("window_id"))
	blocks := managedBlocks(r, win)
	if !ok || len(blocks) != 1 || blocks[0] != bid {
		return
	}
	args := w.rex.ResumeCommand(sid, bid, r.Str("path"))
	id := sessionID(r.Str("agent"), w.fx, args)
	if id == "" {
		return
	}
	name, known := w.foregroundAgent(sid, blocks)
	if !known || name != r.Str("agent") {
		return
	}
	if err := records.Update(r.File, func(cur *records.Record) {
		if !cur.Has("board_session") && sameLaunchBinding(r, cur) {
			cur.SetString("board_session", id)
		}
	}); err != nil {
		w.logf("Board session identity: %v", err)
	}
}
