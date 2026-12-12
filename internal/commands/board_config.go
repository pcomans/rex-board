package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pcomans/rex-board/internal/board"
	"github.com/pcomans/rex-board/internal/records"
)

func (a *App) boardConfigPath() string {
	return env("REX_BOARD_CONFIG", env("XDG_CONFIG_HOME", a.home+"/.config")+"/rex-board/board.json")
}

func (a *App) ask(label, def string) (string, bool) {
	if def != "" {
		fmt.Printf("%s [%s]: ", label, def)
	} else {
		fmt.Printf("%s: ", label)
	}
	answer, ok := a.readLine()
	answer = strings.TrimSpace(answer)
	if answer == "" {
		answer = def
	}
	return answer, ok
}

// Setup connects rex-board without reading or writing any Board channel. The
// first explicit worker channel must be named; no default Board is inferred.
func (a *App) Setup(args []string) Status {
	path := a.boardConfigPath()
	if exists(path) && len(args) == 0 {
		return refuse("Board config already exists at %s; edit it or rerun: rex-board setup --replace", path)
	}
	url, _ := a.ask("Board URL (exact .../api/board or hosted board URL)", "")
	scope, _ := a.ask("Vercel scope (recommended for noninteractive CLI)", "")
	worker, _ := a.ask("Worker task channel (exact path, no trailing slash)", "")
	repo, _ := a.ask("Default registered repo path", "")
	lead, _ := a.ask("Lead intake channel (blank for none)", "")
	decision, _ := a.ask("Decision channel (blank for none)", "")
	maxText, _ := a.ask("Maximum simultaneous agent turns", "2")
	max, err := strconv.Atoi(maxText)
	if err != nil {
		return failure(err)
	}
	if worker == "" {
		return refuse("a worker channel is required")
	}
	if repo == "" {
		return refuse("a default repo is required for new workers")
	}
	if !isDir(repo) {
		return refuse("not a folder: %s", repo)
	}
	routes := []board.Route{{Channel: worker, Role: "worker", Repo: repo}}
	if lead != "" {
		routes = append(routes, board.Route{Channel: lead, Role: "lead"})
	}
	if decision != "" {
		routes = append(routes, board.Route{Channel: decision, Role: "decision"})
	}
	cfg := board.Config{URL: url, Scope: scope, MaxActive: max, LeaseSeconds: 300, RenewSeconds: 100, DefaultAgent: "fx", DefaultRepo: repo, Routes: routes}
	if err := cfg.Validate(); err != nil {
		return failure(err)
	}
	if _, st := a.addRepo(repo); st.Failed() {
		return st
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return failure(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return failure(err)
	}
	if err := records.WriteFile(path, append(b, '\n')); err != nil {
		return failure(err)
	}
	infof("Wrote %s. Reload Rex with 'rex config reload' to start the dispatcher.", path)
	return Status{}
}

// Status reads local state only, so checking it can never mutate a Board.
func (a *App) BoardStatus() Status {
	cfg, ok, err := board.LoadConfig(a.boardConfigPath())
	if err != nil {
		return failure(err)
	}
	if !ok {
		return refuse("no Board configured; run rex-board setup")
	}
	fmt.Printf("Board: %s\nActive-turn limit: %d\n", cfg.URL, cfg.MaxActive)
	for _, route := range cfg.Routes {
		fmt.Printf("%-8s %s", route.Role, route.Channel)
		if route.Repo != "" {
			fmt.Printf(" repo=%s", route.Repo)
		}
		fmt.Println()
	}
	fmt.Printf("Active turns now: %d\n", a.newWatcher().turnSlotsUsed())
	return Status{}
}
