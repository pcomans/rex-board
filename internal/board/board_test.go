package board

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	return Config{URL: "https://example.invalid/api/board", MaxActive: 2, LeaseSeconds: 300, RenewSeconds: 100,
		Routes: []Route{{Channel: "intake", Role: "lead"}, {Channel: "work", Role: "worker", Repo: "api"}}}
}

func TestLoadConfigDisabledAndDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	if _, ok, err := LoadConfig(path); ok || err != nil {
		t.Fatalf("missing config: ok=%v err=%v", ok, err)
	}
	if err := os.WriteFile(path, []byte(`{"url":"https://example.invalid/api/board","channels":[{"channel":"work","role":"worker"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, ok, err := LoadConfig(path)
	if !ok || err != nil {
		t.Fatalf("load: %v %v", ok, err)
	}
	if c.MaxActive != 2 || c.LeaseSeconds != 300 || c.RenewSeconds != 100 {
		t.Errorf("defaults: %+v", c)
	}
}

func TestConfigRefusesBroadOrUnsafeInput(t *testing.T) {
	for name, edit := range map[string]func(*Config){
		"missing URL":   func(c *Config) { c.URL = "" },
		"malformed URL": func(c *Config) { c.URL = "not a URL" },
		"missing host":  func(c *Config) { c.URL = "https:///board" },
		"wildcard":      func(c *Config) { c.Routes[0].Channel = "work/*" },
		"all":           func(c *Config) { c.Routes[0].Channel = "*" },
		"no channels":   func(c *Config) { c.Routes = nil },
		"prefix":        func(c *Config) { c.Routes[0].Channel = "work/" },
		"hash prefix":   func(c *Config) { c.Routes[0].Channel = "#work" },
		"duplicate":     func(c *Config) { c.Routes = append(c.Routes, c.Routes[0]) },
		"bad role":      func(c *Config) { c.Routes[0].Role = "everybody" },
		"no capacity":   func(c *Config) { c.MaxActive = 0 },
		"long lease":    func(c *Config) { c.LeaseSeconds = 301 },
		"bad renewal":   func(c *Config) { c.RenewSeconds = 300 },
	} {
		c := validConfig()
		edit(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestRoutingLabelsOverrideDefaults(t *testing.T) {
	c := validConfig()
	c.DefaultRepo = "fallback"
	var task TaskView
	task.Message.Channel = "work"
	task.Message.Labels = map[string]string{"role": "lead", "repo": "web"}
	if c.Role(task) != "lead" || c.Repo(task) != "web" {
		t.Errorf("labeled route: role=%s repo=%s", c.Role(task), c.Repo(task))
	}
	task.Message.Labels = nil
	if c.Role(task) != "worker" || c.Repo(task) != "api" {
		t.Errorf("channel route: role=%s repo=%s", c.Role(task), c.Repo(task))
	}
	if _, ok := c.RouteFor("unconfigured"); ok {
		t.Error("an unconfigured channel matched")
	}
}

func TestTaskAndEventJSON(t *testing.T) {
	var listed TaskView
	if err := json.Unmarshal([]byte(`{"message":{"id":"msg_opaque","channel":"work"},"task":{"state":"ready","needs":[]}}`), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.ID() != "msg_opaque" || listed.Task.State != "ready" {
		t.Fatalf("nested task = %+v", listed)
	}
	var hosted TaskView
	if err := json.Unmarshal([]byte(`{"message":{"id":"msg_opaque","labels":{"board.task":"ready"},"task":{"state":"ready"}},"replies":0}`), &hosted); err != nil {
		t.Fatal(err)
	}
	if hosted.ID() != "msg_opaque" || hosted.Task.State != "ready" {
		t.Fatalf("hosted task = %+v", hosted)
	}
	input := `{"task":{"id":"msg_opaque","channel":"work","text":"fix it","labels":{"role":"worker","board.task":"ready"},"by":{"principal":"principal"},"task":{"state":"ready"}},"outcome":"created"}`
	var answer struct {
		Task TaskView `json:"task"`
	}
	if err := json.Unmarshal([]byte(input), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Task.ID() != "msg_opaque" || answer.Task.Label("role") != "worker" {
		t.Errorf("task = %+v", answer.Task)
	}
	var e Event
	if err := json.Unmarshal([]byte(`{"type":"task.claimed","payload":{"id":"msg_opaque","by":{"actor":"actor"}}}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.TaskID() != "msg_opaque" {
		t.Errorf("event task ID = %q", e.TaskID())
	}
}

func TestStateMarks(t *testing.T) {
	for state, mark := range map[string]string{"waiting": "⏸", "ready": "▷", "claimed": "▶", "blocked": "⚠", "completed": "✓", "failed": "✕", "canceled": "■"} {
		if got := Mark(state); got != mark {
			t.Errorf("%s = %q", state, got)
		}
	}
	if Mark("") != "" || Mark("garbage") != "" {
		t.Error("unknown state has an icon")
	}
	if !slices.Contains(KnownMarks(), CleanupMark) {
		t.Error("cleanup marker isn't recognized by the tab parser")
	}
}

func TestClientTaskCalls(t *testing.T) {
	c := NewClient(validConfig())
	var calls [][]string
	c.Run = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if args[0] == "read" {
			return []byte(`{"message":{"id":"msg_opaque","task":{"state":"claimed","epoch":1,"claim":{"actor":"new-owned-claim"}}}}`), nil
		}
		return []byte(`{"task":{"message":{"id":"msg_opaque","channel":"work"},"task":{"state":"claimed","epoch":1,"claim":{"actor":"new-owned-claim","until":"earlier"}}},"claim":{"epoch":1,"until":"later"}}`), nil
	}
	claimed, err := c.Claim(context.Background(), "msg_opaque", "worker", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Task.Claim.Actor != "new-owned-claim" || claimed.Task.Claim.Until != "later" {
		t.Fatalf("claim normalization lost owned claim: %+v", claimed.Task.Claim)
	}
	if _, err := c.Renew(context.Background(), "msg_opaque", "worker", LeaseOwner{claimed.Task.Claim.Actor, 1}, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.Release(context.Background(), "msg_opaque", "worker"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"tasks", "claim", "msg_opaque", "--as", "worker", "--json", "--lease", "300s"},
		{"read", "msg_opaque", "--json"},
		{"tasks", "renew", "msg_opaque", "--as", "worker", "--json", "--lease", "300s"},
		{"tasks", "release", "msg_opaque", "--as", "worker", "--json"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %#v", calls)
	}
}

func TestThreadsReturnsRootsAndNewerCursor(t *testing.T) {
	c := NewClient(Config{URL: "https://example.invalid/boards/b"})
	c.Run = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "read talk --json --limit 50" {
			t.Fatalf("unexpected read: %v", args)
		}
		return []byte(`{"threads":[{"message":{"id":"msg_existing","channel":"talk","text":"A question","deleted":false}}],"cursor":"mxjrxt82.after"}`), nil
	}
	roots, cursor, err := c.Threads(context.Background(), "talk")
	if err != nil || len(roots) != 1 || roots[0].ID != "msg_existing" || cursor != "mxjrxt82.after" {
		t.Fatalf("roots=%+v cursor=%q err=%v", roots, cursor, err)
	}
}

func TestClientTasksPages(t *testing.T) {
	c := NewClient(validConfig())
	var calls int
	c.Run = func(_ context.Context, args ...string) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(`{"tasks":[` + strings.TrimSuffix(strings.Repeat(`{"message":{"id":"x"},"task":{"state":"ready"}},`, 50), ",") + `],"cursor":"next"}`), nil
		}
		found := false
		for _, a := range args {
			found = found || a == "next"
		}
		if !found {
			t.Errorf("second page has no cursor: %v", args)
		}
		return []byte(`{"tasks":[],"cursor":"next"}`), nil
	}
	tasks, err := c.Tasks(context.Background(), "work")
	if err != nil || len(tasks) != 50 || calls != 2 {
		t.Errorf("tasks=%d calls=%d err=%v", len(tasks), calls, err)
	}
}

func TestOlderThreadsKeepFirstCursor(t *testing.T) {
	c := NewClient(validConfig())
	c.Run = func(_ context.Context, args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "read talk --json --limit 50":
			return []byte(`{"threads":[{"message":{"id":"new","channel":"talk"}}],"cursor":"initial","older":"before"}`), nil
		case "read talk --json --limit 50 --before before":
			return []byte(`{"threads":[{"message":{"id":"old","channel":"talk"}}],"cursor":"later","older":null}`), nil
		}
		t.Fatalf("unexpected arguments %v", args)
		return nil, nil
	}
	roots, cursor, err := c.Threads(context.Background(), "talk")
	if err != nil || len(roots) != 2 || roots[1].ID != "old" || cursor != "initial" {
		t.Fatalf("roots=%v cursor=%s err=%v", roots, cursor, err)
	}
}

func TestRenewRequiresExactActor(t *testing.T) {
	c := NewClient(validConfig())
	for _, actor := range []string{"", "other+worker", "owner+other", "owner+worker"} {
		c.Run = func(_ context.Context, args ...string) ([]byte, error) {
			var task TaskView
			task.Message.ID = "msg_opaque"
			task.Task = Task{State: "claimed", Epoch: 1, Claim: &Claim{Actor: actor, Until: "later"}}
			if args[0] == "read" {
				return json.Marshal(task)
			}
			return json.Marshal(map[string]TaskView{"task": task})
		}
		_, err := c.Renew(context.Background(), "msg_opaque", "worker", LeaseOwner{"owner+worker", 1}, 5*time.Minute)
		if (err == nil) != (actor == "owner+worker") {
			t.Errorf("renewal for %q: %v", actor, err)
		}
	}
}

func TestOversizedTailRecordReapsTransport(t *testing.T) {
	c := NewClient(validConfig())
	c.Vercel = filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(c.Vercel, []byte("#!/bin/sh\nhead -c 2200000 /dev/zero\nsleep 20\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, done := c.Tail(ctx, "work", "")
	if err := <-done; err == nil || ctx.Err() != nil {
		t.Fatalf("oversized record did not stop tail promptly: %v", err)
	}
}

func TestRenewCannotAdoptReplacementClaim(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		before, after, calls int
	}{
		{"already reclaimed", 2, 2, 1}, {"reclaimed during renewal", 1, 2, 2}, {"unknown epoch", 0, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(validConfig())
			calls := 0
			c.Run = func(_ context.Context, args ...string) ([]byte, error) {
				calls++
				var task TaskView
				task.Message.ID = "msg_opaque"
				task.Task = Task{State: "claimed", Epoch: tc.before, Claim: &Claim{Actor: "owner+worker", Until: "later"}}
				if args[0] == "read" {
					return json.Marshal(task)
				}
				task.Task.Epoch = tc.after
				return json.Marshal(map[string]TaskView{"task": task})
			}
			if _, err := c.Renew(context.Background(), "msg_opaque", "worker", LeaseOwner{"owner+worker", 1}, time.Minute); err != ErrClaimLost || calls != tc.calls {
				t.Fatalf("renew returned %v after %d calls", err, calls)
			}
		})
	}
}
