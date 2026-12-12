// Package board is rex-board's adapter for Vercel Board's CLI and unstable
// external JSON records. It relies on Vercel CLI 69.0.0, checked against a
// hosted Board in a private synthetic channel on 2026-12-12.
//
// The CLI records used are:
//   - vercel board tasks CHANNEL --state all --json: { tasks, cursor }, where
//     each task is { message, task }.
//   - vercel board tasks claim|renew ID --as PROFILE --json: { task }.
//   - vercel board tail CHANNEL --json: one event object per line.
//
// Task and message IDs are opaque strings. Local code must never construct
// them, and loses no unrelated fields because it never rewrites messages.
package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

// Message is the part of a Board message rex-board reads.
type Message struct {
	ID      string            `json:"id"`
	Channel string            `json:"channel"`
	Text    string            `json:"text"`
	Labels  map[string]string `json:"labels"`
	Deleted bool              `json:"deleted"`
	Task    *Task             `json:"task"`
	By      struct {
		Actor     string `json:"actor"`
		Principal string `json:"principal"`
		Profile   string `json:"profile"`
	} `json:"by"`
}

// Task is Board's authoritative task record.
type Task struct {
	State  string   `json:"state"`
	Owner  string   `json:"owner"`
	For    string   `json:"for"`
	Needs  []string `json:"needs"`
	Epoch  int      `json:"epoch"`
	Claim  *Claim   `json:"claim"`
	Result string   `json:"result"`
	Reason string   `json:"reason"`
}

// The same profile can reclaim the same task. Only a new claim changes
// the epoch. Renewing the current lease changes its deadline.
type LeaseOwner struct {
	Actor string
	Epoch int
}

func (t Task) HeldBy(owner LeaseOwner) bool {
	return owner.Actor != "" && owner.Epoch > 0 && t.State == "claimed" && t.Claim != nil &&
		t.Claim.Actor == owner.Actor && t.Epoch == owner.Epoch
}

// Claim identifies a task lease. Tokens are deliberately not represented:
// rex-board never stores or prints them.
type Claim struct {
	Actor string `json:"actor"`
	Until string `json:"until"`
}

// TaskView is one task in tasks or read output.
type TaskView struct {
	Message Message `json:"message"`
	Task    Task    `json:"task"`
}

// UnmarshalJSON accepts both CLI task shapes: list/read wraps a root in
// "message", while create/claim/renew returns that root directly.
func (t *TaskView) UnmarshalJSON(data []byte) error {
	var nested struct {
		Message *Message `json:"message"`
		Task    Task     `json:"task"`
	}
	if err := json.Unmarshal(data, &nested); err != nil {
		return err
	}
	if nested.Message != nil {
		t.Message = *nested.Message
	} else if err := json.Unmarshal(data, &t.Message); err != nil {
		return err
	}
	t.Task = nested.Task
	if t.Message.Task != nil && t.Task.State == "" {
		t.Task = *t.Message.Task
	}
	if t.Task.State == "" {
		t.Task.State = t.Message.Labels["board.task"]
	}
	return nil
}

func (t TaskView) ID() string               { return t.Message.ID }
func (t TaskView) Label(name string) string { return t.Message.Labels[name] }

// Route says how threads in one exact channel are run. Prefixes are not
// accepted: following an explicit channel can never accidentally include the
// rest of a team's Board.
type Route struct {
	Channel string `json:"channel"`
	Role    string `json:"role"` // lead, worker, or decision
	Repo    string `json:"repo,omitempty"`
}

// Config is read from board.json. Automation is disabled when it is absent.
type Config struct {
	URL          string  `json:"url"`
	Scope        string  `json:"scope,omitempty"`
	MaxActive    int     `json:"max_active_agents,omitempty"`
	DefaultAgent string  `json:"default_agent,omitempty"`
	DefaultRepo  string  `json:"default_repo,omitempty"`
	Routes       []Route `json:"channels"`
	LeaseSeconds int     `json:"lease_seconds,omitempty"`
	RenewSeconds int     `json:"renew_seconds,omitempty"`
}

// LoadConfig reads an explicit Board configuration. Missing means disabled.
func LoadConfig(path string) (Config, bool, error) {
	var c Config
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, false, fmt.Errorf("read Board config: %w", err)
	}
	if c.MaxActive == 0 {
		c.MaxActive = 2
	}
	if c.LeaseSeconds == 0 {
		c.LeaseSeconds = 300
	}
	if c.RenewSeconds == 0 {
		c.RenewSeconds = c.LeaseSeconds / 3
	}
	if err := c.Validate(); err != nil {
		return c, false, err
	}
	return c, true, nil
}

// Validate rejects broad or ambiguous configurations before any Board call.
func (c Config) Validate() error {
	u, err := url.Parse(c.URL)
	switch {
	case c.URL == "":
		return errors.New("Board config: url is required")
	case err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "":
		return errors.New("Board config: expected an absolute HTTP or HTTPS Board URL")
	case c.MaxActive < 1 || c.MaxActive > 32:
		return errors.New("Board config: max_active_agents must be between 1 and 32")
	case c.LeaseSeconds < 30 || c.LeaseSeconds > 300:
		return errors.New("Board config: lease_seconds must be between 30 and 300")
	case c.RenewSeconds < 1 || c.RenewSeconds >= c.LeaseSeconds:
		return errors.New("Board config: renew_seconds must be positive and shorter than the lease")
	case len(c.Routes) == 0:
		return errors.New("Board config: at least one exact channel is required")
	}
	seen := map[string]bool{}
	for _, r := range c.Routes {
		switch r.Role {
		case "lead", "worker", "decision":
		default:
			return fmt.Errorf("Board config: channel %q role must be lead, worker, or decision", r.Channel)
		}
		if r.Channel == "" || strings.HasPrefix(r.Channel, "#") || strings.HasPrefix(r.Channel, "-") || strings.HasSuffix(r.Channel, "/") || strings.ContainsAny(r.Channel, " \t\r\n*?[]") {
			return fmt.Errorf("Board config: channel %q must be one exact channel path", r.Channel)
		}
		if seen[r.Channel] {
			return fmt.Errorf("Board config: duplicate channel %q", r.Channel)
		}
		seen[r.Channel] = true
	}
	return nil
}

// RouteFor matches only an explicitly configured channel.
func (c Config) RouteFor(channel string) (Route, bool) {
	for _, r := range c.Routes {
		if r.Channel == channel {
			return r, true
		}
	}
	return Route{}, false
}

// PinnedRepoPath distinguishes trusted config paths from task-label paths.
// Only the former may be registered implicitly by the dispatcher.
func (c Config) PinnedRepoPath(repo string) bool {
	if repo == c.DefaultRepo && repo != "" {
		return true
	}
	for _, r := range c.Routes {
		if r.Repo == repo && repo != "" {
			return true
		}
	}
	return false
}

// Role is a task's explicit role label, or its channel default.
func (c Config) Role(t TaskView) string {
	if r := t.Label("role"); r != "" {
		return r
	}
	r, _ := c.RouteFor(t.Message.Channel)
	return r.Role
}

// Repo is a task's repo label, channel mapping, then configured default.
func (c Config) Repo(t TaskView) string {
	if r := t.Label("repo"); r != "" {
		return r
	}
	r, _ := c.RouteFor(t.Message.Channel)
	if r.Repo != "" {
		return r.Repo
	}
	return c.DefaultRepo
}

// Event is the common shape of Board tail output. Specific payloads retain
// only fields used for routing and idempotent re-reads.
type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Cursor  string `json:"cursor"`
	Payload struct {
		ID string `json:"id"`
		Re string `json:"re"`
		By struct {
			Actor   string `json:"actor"`
			Profile string `json:"profile"`
		} `json:"by"`
	} `json:"payload"`
	Message *Message `json:"message"`
}

// TaskID returns the opaque root/task ID an event concerns, when it has one.
func (e Event) TaskID() string {
	if e.Payload.ID != "" {
		return e.Payload.ID
	}
	if e.Payload.Re != "" {
		return e.Payload.Re
	}
	if e.Message != nil {
		return e.Message.ID
	}
	return ""
}

// Marks are Board state icons. "claimed" means a live execution lease, not
// whether the model is currently in a turn; Rex reports the latter itself.
var Marks = map[string]string{
	"waiting":   "⏸",
	"ready":     "▷",
	"claimed":   "▶",
	"blocked":   "⚠",
	"completed": "✓",
	"failed":    "✕",
	"canceled":  "■",
}

func Mark(state string) string { return Marks[state] }

// CleanupMark overrides the task-state icon while deletion awaits local
// confirmation in Rex. It is a request, never proof of approval.
const CleanupMark = "⌫"

// KnownMarks is stable for label parsing and tests.
func KnownMarks() []string {
	out := []string{CleanupMark}
	for _, m := range Marks {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}
