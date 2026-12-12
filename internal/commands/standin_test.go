package commands

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// A standIn is a Rex for tests: it answers from a table, keyed by the
// command line, and records every call. Answers in next come first, one per
// call. A missing answer is a failure.
type standIn struct {
	answers map[string]string
	next    map[string][]string
	calls   []string
}

func (s *standIn) rex() *rex.Rex {
	return &rex.Rex{Run: func(_ bool, args ...string) ([]byte, bool) {
		line := strings.Join(args, " ")
		s.calls = append(s.calls, line)
		if q := s.next[line]; len(q) > 0 {
			s.next[line] = q[1:]
			return []byte(q[0]), true
		}
		out, ok := s.answers[line]
		return []byte(out), ok
	}}
}

// called counts the calls that start with prefix.
func (s *standIn) called(prefix string) int {
	n := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// testApp is an App on temp folders, talking to s.
func testApp(t *testing.T, s *standIn) *App {
	t.Helper()
	ws := t.TempDir()
	ws, _ = filepath.EvalSymlinks(ws)
	a := &App{
		paths: paths{self: "/bin/false", home: t.TempDir(), ws: ws, state: ws + "/.rex-board", repos: ws + "/.rex-board/repos",
			spares: ws + "/.spares", claude: t.TempDir(), fx: t.TempDir(), agents: t.TempDir() + "/agents.conf"},
		rex: s.rex(),
		git: "git",
		gh:  "false",
		in:  bufio.NewReader(strings.NewReader("")),
	}
	if err := os.MkdirAll(a.state, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BOARD_CONFIRM_SECONDS", "0")
	t.Setenv("REX_BOARD_STALE_DAYS", "3") // exercise the internal activity logic; production defaults off
	t.Setenv("WS_RESULT", "")
	return a
}

// workspace writes an active workspace's record.
func workspace(t *testing.T, a *App, repo, name, sid, wid string) *records.Record {
	t.Helper()
	return workspaceAt(t, a, repo, name, sid, wid, a.stateFile(repo, name))
}

func workspaceAt(t *testing.T, a *App, repo, name, sid, wid, file string) *records.Record {
	t.Helper()
	r := records.New(file)
	r.SetString("name", name)
	r.SetString("repo", repo)
	r.SetString("path", a.ws+"/"+a.repoKey(repo)+"/"+name)
	r.SetString("branch", name)
	r.SetString("base", "main")
	r.SetString("session_id", sid)
	r.SetString("window_id", wid)
	r.SetString("status", "active")
	r.SetString("created_at", "2026-12-01T00:00:00Z")
	if err := r.Write(); err != nil {
		t.Fatal(err)
	}
	return r
}

func status(t *testing.T, r *records.Record) string {
	t.Helper()
	now, ok := records.Read(r.File)
	if !ok {
		t.Fatalf("%s is gone", r.File)
	}
	return now.Str("status")
}

// gitRepo makes a repo with one commit on main, and origin/main.
func gitRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	origin, r := dir+"/origin.git", dir+"/src/alpha"
	for _, args := range [][]string{
		{"init", "-q", "--bare", "-b", "main", origin},
		{"init", "-q", "-b", "main", r},
		{"-C", r, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "one"},
		{"-C", r, "remote", "add", "origin", origin},
		{"-C", r, "push", "-q", "origin", "main"},
		{"-C", r, "fetch", "-q", "origin"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return r
}
