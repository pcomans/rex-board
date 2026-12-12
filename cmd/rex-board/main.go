// Command rex-board runs Vercel Board conversations and tasks in Rex.
package main

import (
	"fmt"
	"os"

	"github.com/pcomans/rex-board/internal/commands"
)

const help = `rex-board: Vercel Board conversations and coding tasks in Rex.

  rex-board setup                  connect a Board, exact channels and local repos
  rex-board setup --replace        replace the existing local Board connection
  rex-board status                 show local routes, cursors and active turns
  rex-board delete [TASK]          locally confirm deletion of a task worktree
  rex-board version                print rex-board's version and commit (also --version)

New intake threads get persistent Lead/control tabs. Lead answers ordinary
questions in place, or promotes the thread into a parent task and creates
worker tasks. Each worker gets its own git worktree and Rex tab. Board task
state gates execution; local max_active_agents limits simultaneous turns.

Configuration: ~/.config/rex-board/board.json (created by setup).
No Board is contacted until that explicit file exists.

Internal maintenance commands: start, watch, refresh, reconcile, snapshot,
subagents, subagent-view.

Environment:
  REX_BOARD_HOME         worktrees and local bindings (default ~/rex-workspaces)
  REX_BOARD_AGENTS_FILE  real agent commands (default ~/.config/rex-board/agents.conf)
  REX_BOARD_CONFIG       Board connection (default ~/.config/rex-board/board.json)
  REX_BOARD_SUBAGENTS    1 to give running subagents minimized floating panes

`

func main() {
	os.Exit(dispatch(os.Args[1:]).Report())
}

func dispatch(args []string) commands.Status {
	cmd := "help"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "board-launch":
		return commands.BoardLaunch(args)
	case "version", "--version":
		fmt.Println(commands.Version())
		return commands.Status{}
	}
	if asksForHelp(args) {
		fmt.Print(help)
		return commands.Status{}
	}
	var background bool
	switch cmd {
	case "watch", "reconcile", "snapshot", "refresh", "spare", "subagents", "subagent-view":
		background = true
	}
	app, err := commands.Load(background)
	if err != nil {
		return commands.Status{Code: 1, Msg: err.Error()}
	}
	switch cmd {
	case "setup":
		return app.Setup(args)
	case "status":
		return app.BoardStatus()
	case "delete":
		return app.Delete(args)
	case "refresh":
		return app.Refresh()
	case "spare":
		return app.Spare(args)
	case "reconcile":
		app.Reconcile()
	case "watch":
		return app.Watch()
	case "start":
		return app.Start()
	case "subagents":
		return app.Subagents(args)
	case "subagent-view":
		return app.SubagentView(args)
	case "snapshot":
		app.Snapshot()
	case "ui":
		return app.UI(args)
	case "help", "-h", "--help":
		fmt.Print(help)
	default:
		return commands.Status{Code: 1, Msg: fmt.Sprintf("unknown command '%s' (see rex-board help)", cmd)}
	}
	return commands.Status{}
}

// asksForHelp says whether a command's arguments include -h or --help, other
// than as the value of an option that takes one.
func asksForHelp(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--agent", "--prompt":
			i++
		case "-h", "--help":
			return true
		}
	}
	return false
}
