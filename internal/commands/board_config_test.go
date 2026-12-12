package commands

import (
	"bufio"
	"strings"
	"testing"

	"github.com/pcomans/rex-board/internal/board"
)

func TestSetupIsExplicitAndDoesNotTouchBoard(t *testing.T) {
	a := testApp(t, &standIn{})
	repo := gitRepo(t)
	answers := strings.Join([]string{"https://example.invalid/api/board", "team", "work", repo, "intake", "decisions", "2", ""}, "\n")
	a.in = bufio.NewReader(strings.NewReader(answers))
	if st := a.Setup(nil); st.Failed() {
		t.Fatal(st.Msg)
	}
	path := a.boardConfigPath()
	cfg, ok, err := board.LoadConfig(path)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if cfg.URL != "https://example.invalid/api/board" || cfg.Scope != "team" || len(cfg.Routes) != 3 {
		t.Fatalf("config = %+v", cfg)
	}
	// Existing settings aren't silently replaced.
	if st := a.Setup(nil); !st.Failed() {
		t.Fatal("Setup overwrote an existing connection without --replace")
	}
	// The watcher uses the same explicit config variable as Setup/status.
	t.Setenv("REX_BOARD_CONFIG", path)
	loaded, err := Load(true)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.board == nil || loaded.board.config.URL != cfg.URL {
		t.Fatalf("watcher Board config = %+v", loaded.board)
	}
}
