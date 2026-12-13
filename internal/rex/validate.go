package rex

import (
	"encoding/json"
	"errors"
	"slices"
)

// Every answer and event rex-board acts on is decoded once, here, into one
// of this package's types, and is invalid if a field a decision depends on
// is missing, null or of another type. An invalid answer is no answer
// (ok is false), and an invalid event is skipped: neither is ever acted on.
// Fields nothing reads aren't checked.

var errInvalid = errors.New("invalid Rex message")

// decodeRequired decodes the JSON object b into v, a pointer to a struct
// without an UnmarshalJSON of its own. It fails if b isn't an object, or one
// of the required keys is missing or null. It returns b's fields, for
// further checks.
func decodeRequired(b []byte, v any, required ...string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errInvalid // null
	}
	for _, k := range required {
		if f, ok := m[k]; !ok || string(f) == "null" {
			return nil, errInvalid
		}
	}
	return m, json.Unmarshal(b, v)
}

func (s *Session) UnmarshalJSON(b []byte) error {
	type plain Session
	_, err := decodeRequired(b, (*plain)(s), "session_id", "label")
	return err
}

// A view's windows are left out when the session has none, as the server
// does for a session whose last tab closed; null is invalid.
func (v *View) UnmarshalJSON(b []byte) error {
	type plain View
	m, err := decodeRequired(b, (*plain)(v), "revision", "session_id")
	if err == nil && string(m["windows"]) == "null" {
		err = errInvalid
	}
	return err
}

// A window's label isn't required: the server may leave it out, and a tab
// without one is one rex-board leaves alone.
func (w *Window) UnmarshalJSON(b []byte) error {
	type plain Window
	_, err := decodeRequired(b, (*plain)(w), "window_id", "layers")
	return err
}

func (l *Layer) UnmarshalJSON(b []byte) error {
	type plain Layer
	_, err := decodeRequired(b, (*plain)(l), "kind", "blocks")
	return err
}

func (k *Block) UnmarshalJSON(b []byte) error {
	type plain Block
	_, err := decodeRequired(b, (*plain)(k), "block_id")
	return err
}

// A process answer must be an object; its processes are left out when
// there are none.
func (p *Process) UnmarshalJSON(b []byte) error {
	type plain Process
	_, err := decodeRequired(b, (*plain)(p))
	return err
}

func (p *Proc) UnmarshalJSON(b []byte) error {
	type plain Proc
	_, err := decodeRequired(b, (*plain)(p), "pid")
	return err
}

// states are the states a program can report. Any other is invalid.
var states = []string{"idle", "working", "done", "blocked", "error"}

func (s *Status) UnmarshalJSON(b []byte) error {
	type plain Status
	if _, err := decodeRequired(b, (*plain)(s), "state", "updated_at"); err != nil {
		return err
	}
	if !slices.Contains(states, s.State) {
		return errInvalid
	}
	return nil
}

// ---- events

// eventOutcome is what became of a server event.
type eventOutcome int

const (
	eventOK      eventOutcome = iota
	eventUnknown              // a type rex-board doesn't follow, skipped
	eventInvalid              // a type it follows, but malformed: skipped and logged
)

// parseEvent decodes an event message's payload. The Event's Type names the
// event even when it's unknown or invalid.
func parseEvent(p json.RawMessage) (Event, eventOutcome) {
	var top struct {
		Type    string
		Payload json.RawMessage
	}
	if _, err := decodeRequired(p, &top, "type"); err != nil {
		return Event{Type: "(untyped)"}, eventInvalid
	}
	e := Event{Type: top.Type}
	var err error
	switch top.Type {
	case "session_created":
	case "session_destroyed":
		var v struct {
			SessionID string `json:"session_id"`
		}
		_, err = decodeRequired(top.Payload, &v, "session_id")
		e.Session = v.SessionID
	case "event_dropped":
		var v struct {
			SessionID string `json:"session_id"` // left out for an event about the whole server
		}
		_, err = decodeRequired(top.Payload, &v)
		e.Session = v.SessionID
	case "session_event":
		return parseSessionEvent(top.Payload)
	default:
		return e, eventUnknown
	}
	if err != nil {
		return e, eventInvalid
	}
	return e, eventOK
}

// parseSessionEvent decodes a session's event, and a block's event inside it.
func parseSessionEvent(p json.RawMessage) (Event, eventOutcome) {
	var s struct {
		SessionID string `json:"session_id"`
		Event     json.RawMessage
	}
	var in struct {
		Type    string
		Payload json.RawMessage
	}
	if _, err := decodeRequired(p, &s, "session_id", "event"); err != nil {
		return Event{Type: "session_event"}, eventInvalid
	}
	if _, err := decodeRequired(s.Event, &in, "type"); err != nil {
		return Event{Type: "session_event"}, eventInvalid
	}
	e := Event{Type: in.Type, Session: s.SessionID}
	var err error
	switch in.Type {
	case "window_closed":
	case "session_view_changed":
		var v struct{ Revision int64 }
		_, err = decodeRequired(in.Payload, &v, "revision")
		e.Revision = v.Revision
	case "session_label_changed":
		var v struct{ Label string }
		_, err = decodeRequired(in.Payload, &v, "label")
		e.Label = v.Label
	case "window_label_changed":
		var v struct {
			WindowID string `json:"window_id"`
		}
		_, err = decodeRequired(in.Payload, &v, "window_id")
		e.Window = v.WindowID
	case "block_event":
		var b struct {
			BlockID string `json:"block_id"`
			Name    string
			Payload json.RawMessage
		}
		if _, err := decodeRequired(in.Payload, &b, "block_id", "name"); err != nil {
			return e, eventInvalid
		}
		if b.Name == "program_resume_changed" {
			e.Type, e.Block = b.Name, b.BlockID
			return e, eventOK
		}
		if b.Name != "program_status_changed" {
			return Event{Type: b.Name}, eventUnknown
		}
		var v struct{ Record Status }
		e.Type, e.Block = b.Name, b.BlockID
		_, err = decodeRequired(b.Payload, &v, "record")
		e.Status = v.Record
	default:
		return e, eventUnknown
	}
	if err != nil {
		return e, eventInvalid
	}
	return e, eventOK
}
