package commands

import (
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/rex"
)

func TestBoardSessionID(t *testing.T) {
	const id = "12345678-1234-1234-1234-123456789012"
	for _, tt := range []struct{ agent, command, want string }{
		{"Codex", "/bin/codex resume " + id, id},
		{"Codex", "codex resume --last", ""},
		{"Codex", "codex resume " + id + " --last", ""},
		{"Claude Code", "claude --resume " + id, id},
		{"fx", "fx --resume /fx/sessions/v2/abc_123", "abc_123"},
		{"fx", "fx --resume /other/sessions/v2/abc_123", ""},
		{"fx", "fx --resume /fx/sessions/v2/last", ""},
		{"fx", "fx --resume /fx/sessions/v2/--last", ""},
	} {
		if got := sessionID(tt.agent, "/fx", strings.Fields(tt.command)); got != tt.want {
			t.Errorf("%s got %q", tt.command, got)
		}
	}
}

func TestBoardSharedCheckoutResume(t *testing.T) {
	w, task := testBoardWatcher(t, &standIn{answers: map[string]string{ls: `{"sessions":[]}`}}, 1)
	var launch string
	run := w.rex.Run
	w.rex.Run = func(bg bool, args ...string) ([]byte, bool) {
		if args[0] == "new" {
			launch = strings.Join(args, " ")
			return []byte(`{"session_id":"s-open","initial_windows":[{"window_id":"w-open"}]}`), true
		}
		return run(bg, args...)
	}
	for root, id := range map[string]string{"msg_first": "12345678-1234-1234-1234-123456789012", "msg_second": "12345678-1234-1234-1234-123456789013", "msg_unknown": ""} {
		w.board.config.MaxActive = 1
		if err := w.ensureConversation("work", root); err != nil {
			t.Fatal(err)
		}
		r := w.testBinding(t, root)
		if r.Str("path") != task.Str("repo") {
			t.Fatal("expected project checkout")
		}
		r.SetString("agent", "Codex")
		r.SetString("status", "closed")
		if id != "" {
			r.SetString("board_session", id)
		}
		if err := r.Write(); err != nil {
			t.Fatal(err)
		}
		w.board.config.MaxActive = 5
		launch = ""
		if err := w.restartManagedBinding(r); err != nil {
			t.Fatal(err)
		}
		want := id
		if want == "" {
			want = root
		}
		if strings.Contains(launch, "--last") || !strings.Contains(launch, want) {
			t.Fatalf("wrong resume for %s: %s", root, launch)
		}
	}
}

func TestBoardPromotionDropsSession(t *testing.T) {
	w, _ := testBoardWatcher(t, &standIn{}, 1)
	if err := w.ensureConversation("work", "msg_one"); err != nil {
		t.Fatal(err)
	}
	r := w.testBinding(t, "msg_one")
	r.SetString("board_session", "private")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	var v board.TaskView
	v.Message.ID, v.Message.Channel = "msg_one", "work"
	v.Task.Owner, v.Task.For, v.Task.State = "local", "local+rex/new", "ready"
	if err := w.processBoardTask(v); err != nil {
		t.Fatal(err)
	}
	cur := w.testBinding(t, "msg_one")
	if !isTask(cur) || cur.Str("path") == r.Str("repo") || cur.Has("board_session") || cur.Str("board_profile") != "rex/new" {
		t.Fatal("task inherited the conversation")
	}
}

func TestDoneYieldsSlotButRetainsClaim(t *testing.T) {
	w, r := testBoardWatcher(t, &standIn{}, 1)
	for i, state := range []string{"idle", "done", "working"} {
		if !w.applyBoardStatus(r, "pane", rex.Status{State: state, UpdatedAt: []string{"2026-01-01T00:00:01Z", "2026-01-01T00:00:02Z", "2026-01-01T00:00:03Z"}[i]}) {
			t.Fatal(state)
		}
		r = w.testBinding(t, "msg_running")
		if !validWorkerLease(r) || holdsBoardSlot(r) != (state != "done") {
			t.Fatalf("unexpected claim or slot on %s", state)
		}
	}
}
