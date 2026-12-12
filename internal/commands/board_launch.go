package commands

import (
	"crypto/rand"
	"time"

	"github.com/pcomans/rex-board/internal/records"
)

// Rex starts the wrapper first. Only the wrapper for this particular launch
// can pass the barrier, and only after the tab IDs and turn are published.
// A delayed Rex response cannot authorize a new attempt with the same name.
func (a *App) openManagedWindow(r *records.Record, repo, label, name, dir string, command []string) (string, string, bool) {
	token := rand.Text()
	started := false
	err := records.Update(r.File, func(cur *records.Record) {
		if !sameLaunchBinding(r, cur) || rollbackPending(cur) || cur.Str("status") == "active" {
			return
		}
		cur.SetString("board_launch", token)
		started = true
	})
	if err != nil || !started {
		return "", "", false
	}
	r.SetString("board_launch", token)
	wrapper := append([]string{"sh", "-c", `"$1" board-launch "$2" "$3" || exit 1; shift 3; "$@"; exec "${SHELL:-/bin/zsh}" -l`, "rex-board-agent", a.self, r.File, token}, command...)
	sid, wid, ok := a.openRexCommand(repo, label, name, dir, wrapper)
	if !ok {
		a.cancelLaunch(r)
	}
	return sid, wid, ok
}

func sameLaunchBinding(before, cur *records.Record) bool {
	for _, key := range []string{"status", "board_identity", "board_thread", "board_task_id", "board_role", "board_claim_actor", "board_claim_epoch", "session_id", "window_id", "board_launch"} {
		if before.Str(key) != cur.Str(key) {
			return false
		}
	}
	return launchAuthorized(cur)
}

func launchAuthorized(r *records.Record) bool {
	if r.Str("board_role") == "worker" || hasLocalClaim(r) {
		return leaseActive(r)
	}
	return true
}

func (a *App) cancelLaunch(r *records.Record) {
	if err := records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_launch") == r.Str("board_launch") && cur.Str("status") != "active" {
			cur.SetNull("board_launch")
		}
	}); err != nil {
		a.logf("Board launch cancellation: %v", err)
	}
}

// BoardLaunch runs in the Rex wrapper, before the agent. Read only during
// startup and consume the ticket once under the same lock as lease expiry.
func BoardLaunch(args []string) Status {
	if len(args) != 2 || args[1] == "" {
		return Status{Code: 1}
	}
	file, token := args[0], args[1]
	until := time.Now().Add(30 * time.Second)
	for {
		r, ok := records.Read(file)
		if !ok || r.Str("board_launch") != token || !launchAuthorized(r) {
			return Status{Code: 1}
		}
		if r.Str("status") == "active" || !time.Now().Before(until) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	allowed := false
	err := records.Update(file, func(cur *records.Record) {
		if cur.Str("board_launch") != token {
			return
		}
		allowed = cur.Str("status") == "active" && cur.Str("session_id") != "" && cur.Str("window_id") != "" && launchAuthorized(cur)
		cur.SetNull("board_launch")
	})
	if err != nil || !allowed {
		return Status{Code: 1}
	}
	return Status{}
}
