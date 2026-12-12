package claude

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pcomans/rex-board/internal/view"
)

var (
	reminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>\s*`)
	notice   = regexp.MustCompile(`<task-notification>|^\[SYSTEM NOTIFICATION`)
)

// A part is one part of a message's content: text, a tool call, or a tool's
// result. Missing fields are empty.
type part struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   map[string]any  `json:"input"` // each tool has its own
	IsError bool            `json:"is_error"`
	Content json.RawMessage `json:"content"` // text, or a list of parts
}

// Render is what a subagent pane shows for one transcript line: the task,
// what the subagent says, each tool it calls, and failed tool calls. Not the
// reminders and background-task notices Claude injects as user messages.
func Render(line string) []string {
	var r struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"` // text, or a list of parts
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &r) != nil {
		return nil
	}
	var text string
	var parts []part
	if json.Unmarshal(r.Message.Content, &text) != nil {
		_ = json.Unmarshal(r.Message.Content, &parts) // neither: nothing to show
	}
	var out []string
	switch r.Type {
	case "assistant":
		for _, p := range parts {
			switch p.Type {
			case "text":
				if s := view.Said(p.Text); s != "" {
					out = append(out, s)
				}
			case "tool_use":
				out = append(out, view.Tool(p.Name, p.Input))
			}
		}
	case "user":
		if text != "" {
			text = reminder.ReplaceAllString(text, "")
			if text != "" && !notice.MatchString(text) {
				out = append(out, view.Task(text))
			}
			break
		}
		for _, p := range parts {
			if p.Type == "tool_result" && p.IsError {
				out = append(out, view.Failed(p.result()))
			}
		}
	}
	return out
}

// result is a tool result's text: its parts' texts joined by spaces.
func (p part) result() string {
	var s string
	if json.Unmarshal(p.Content, &s) == nil {
		return s
	}
	var list []part
	_ = json.Unmarshal(p.Content, &list) // neither: no text
	texts := make([]string, len(list))
	for i, x := range list {
		texts[i] = x.Text
	}
	return strings.Join(texts, " ")
}
