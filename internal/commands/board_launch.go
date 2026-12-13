package commands

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/records"
)

// env interprets leading options and assignments itself. Without a program
// it would print the inherited environment in the managed terminal.
func validManagedCommand(command []string) bool {
	return len(command) > 0 && command[0] != "" && !strings.HasPrefix(command[0], "-") && !strings.Contains(command[0], "=")
}

// Rex starts the wrapper first. Only the wrapper for this particular launch
// can pass the barrier, and only after the tab IDs and turn are published.
// A delayed Rex response cannot authorize a new attempt with the same name.
func (a *App) openManagedWindow(r *records.Record, repo, label, name, dir string, command []string) (string, string, bool) {
	if !validManagedCommand(command) {
		return "", "", false
	}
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
	env := []string{"env", "BOARD_URL=" + a.board.config.URL,
		"BOARD_PROFILE=" + r.Str("board_profile"), "BOARD_TASK=" + r.Str("board_task_id")}
	// Only smoke agents share the watcher’s disposable claim and settings directory.
	if config := os.Getenv("XDG_CONFIG_HOME"); os.Getenv("REX_BOARD_SMOKE") == "1" && config != "" {
		env = append(env, "XDG_CONFIG_HOME="+config)
	}
	if r.Str("agent") == "fx" && a.fx != "" {
		env = append(env, "FX_HOME="+a.fx)
	}
	if a.board.config.Scope != "" {
		env = append(env, "VERCEL_ORG_ID="+a.board.config.Scope)
	}
	if r.Str("agent") == "Codex" {
		// Codex 0.177.3 can run tools in a shell that does not inherit
		// the TUI environment. Set only this launch's Board variables.
		args := []string{command[0]}
		for _, assignment := range env[1:] {
			key, value, _ := strings.Cut(assignment, "=")
			args = append(args, "-c", "shell_environment_policy.set."+key+"="+strconv.Quote(value))
		}
		command = append(args, command[1:]...)
	}
	command = append(env, command...)
	wrapper := append([]string{"sh", "-c", `"$1" board-launch "$2" "$3" || exit 1; shift 3; "$@"; exec "${SHELL:-/bin/zsh}" -l`, "rex-board-agent", a.self, r.File, token}, command...)
	sid, wid, ok := a.openRexCommand(repo, label, name, dir, wrapper)
	if !ok {
		a.cancelLaunch(r)
	}
	return sid, wid, ok
}

func sameLaunchBinding(before, cur *records.Record) bool {
	for _, key := range []string{"status", "board_identity", "board_thread", "board_task_id", "board_profile", "board_claim_actor", "board_claim_epoch", "session_id", "window_id", "board_launch"} {
		if before.Str(key) != cur.Str(key) {
			return false
		}
	}
	return launchAuthorized(cur)
}

func launchAuthorized(r *records.Record) bool {
	if isTask(r) || hasLocalClaim(r) {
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

// setManagedTab runs under the record lock for both initial publication
// and restore. The caller has verified the launch ticket and lease.
func setManagedTab(cur *records.Record, sid, wid string, resume bool) {
	cur.SetString("status", "active")
	cur.SetString("session_id", sid)
	cur.SetString("window_id", wid)
	cur.SetNull("archived_at")
	cur.SetNull("board_block")
	cur.SetNull("board_status_at")
	cur.SetNull("board_yielded")
	cur.SetNull("board_turn_at")
	cur.SetString("board_running", fmt.Sprint(!resume))
	cur.SetString("board_reserved", fmt.Sprint(resume))
	cur.SetString("board_need_prompt", fmt.Sprint(resume))
	cur.SetNull("board_need_resume")
	cur.SetNull("board_fresh")
	if isTask(cur) {
		cur.SetString("last_active", epoch.Now())
	}
	if !resume {
		cur.SetNull("board_session")
		markTurnStarted(cur)
		consumeNotices(cur)
	}
}

// Publish the tab and its turn flags together, under the same lock used by
// expireLease. Renewal may extend the deadline during launch. Losing the
// claim must never turn a late Rex response into a new active binding.
func (a *App) publishManagedTab(before *records.Record, sid, wid string, resume bool) error {
	published := false
	err := records.Update(before.File, func(cur *records.Record) {
		if !sameLaunchBinding(before, cur) {
			return
		}
		setManagedTab(cur, sid, wid, resume)
		published = true
	})
	if err == nil && published {
		return nil
	}
	if err == nil {
		err = errors.New("Board binding or claim changed during launch")
	}
	if closeErr := a.rollbackBoardTab(before, sid, wid); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
}

// The launch lost its claim before publication. Keep the exact rejected
// tab separate from the binding, which may already describe a newer claim.
func (a *App) rollbackBoardTab(r *records.Record, sid, wid string) error {
	a.cancelLaunch(r)
	if a.rex.CloseWindow(sid, wid) {
		return nil
	}
	err := records.Update(r.File, func(cur *records.Record) {
		cur.SetString("board_rollback_session", sid)
		cur.SetString("board_rollback_window", wid)
	})
	if a.board != nil {
		a.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
	}
	return errors.Join(fmt.Errorf("could not close unpublished tab %s in %s", wid, sid), err)
}

func rollbackPending(r *records.Record) bool {
	return r.Str("board_rollback_window") != ""
}

func (w *watcher) retryRollback(r *records.Record) error {
	sid, wid := r.Str("board_rollback_session"), r.Str("board_rollback_window")
	if !w.rex.CloseWindow(sid, wid) && w.readTabs().state(sid, wid) != "gone" {
		return fmt.Errorf("cannot confirm closure of unpublished tab %s in %s", wid, sid)
	}
	return records.Update(r.File, func(cur *records.Record) {
		if cur.Str("board_rollback_session") == sid && cur.Str("board_rollback_window") == wid {
			cur.SetNull("board_rollback_session")
			cur.SetNull("board_rollback_window")
		}
	})
}
