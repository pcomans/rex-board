package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
)

// recordBranch remembers the folder's current branch before it goes away.
// Nothing changes for a detached HEAD or a missing folder.
func recordBranch(r *records.Record) error {
	b := git.CurrentBranch(r.Str("path"))
	if b == "" {
		return nil
	}
	return records.Update(r.File, func(r *records.Record) { r.SetString("branch", b) })
}

// archiveRefusal says why a workspace's folder can't be removed, or "":
// removing it takes its HEAD along, so commits that aren't on a branch would
// be lost, and it has to be at rest. work is what removing it would lose.
func archiveRefusal(name string, work git.Work) string {
	switch {
	case work.Op != "":
		return fmt.Sprintf("a %s is in progress in '%s'; finish or abort it first", work.Op, name)
	case work.Detached:
		return fmt.Sprintf("'%s' isn't on a branch (detached HEAD), so its commits would be lost; switch to a branch first, e.g. git switch -c NAME", name)
	case work.State == git.Unknown:
		return fmt.Sprintf("can't tell whether '%s' has unsaved work, because git failed; nothing was archived", name)
	}
	return ""
}

// unsavedSummary says what removing a folder would lose.
func unsavedSummary(w git.Work) string {
	var out strings.Builder
	if len(w.Changes) > 0 {
		out.WriteString("Uncommitted changes:\n")
		for i, x := range w.Changes {
			if i == 20 {
				break
			}
			out.WriteString("    " + x + "\n")
		}
	}
	if w.Unpushed > 0 {
		fmt.Fprintf(&out, "Unpushed commits: %d", w.Unpushed)
		if !w.Upstream {
			out.WriteString(" (branch never pushed)")
		}
		out.WriteString("\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

// Archive is `rex-board archive [NAME] [--yes]`: save unsaved work as a WIP
// commit, remove the folder (keeping the branch), close the tab.
func (a *App) Archive(args []string) Status {
	name, yes := "", false
	for _, x := range args {
		if x == "--yes" || x == "-y" {
			yes = true
		} else {
			name = x
		}
	}
	r, st := a.findWS(name)
	if st.Failed() {
		return st
	}
	wsName, dir, repo, sid, wid := r.Str("name"), r.Str("path"), r.Str("repo"), r.Str("session_id"), r.Str("window_id")
	if r.Str("status") == "archived" {
		return refuse("'%s' is already archived", wsName)
	}

	if isDir(dir) {
		if r.Str("board_thread") != "" && !a.boundCheckout(r) {
			return refuse("cannot verify the task checkout before archival")
		}
		if r.Str("board_thread") != "" && dirUse(dir) != "idle" {
			return refuse("a process may still be using '%s'; checkout retained", wsName)
		}
		work := git.Saved(a.git, dir, r.Str("base"))
		if why := archiveRefusal(wsName, work); why != "" {
			return refuse("%s", why)
		}
		if work.State == git.Unsaved {
			fmt.Printf("Archiving '%s' would leave work unsaved:\n\n", wsName)
			fmt.Println(unsavedSummary(work))
			fmt.Printf("Archive anyway? Uncommitted changes go into a WIP commit on '%s'; unpushed commits stay on the branch.\n", wsName)
			if !yes {
				fmt.Print("[y/N] ")
				reply, ok := a.readLine()
				if !ok {
					return shown
				}
				if !strings.HasPrefix(reply, "y") && !strings.HasPrefix(reply, "Y") {
					info("Not archived.")
					return shown
				}
			}
			changes, ok := git.HasChanges(dir) // again: they may have changed while you answered
			if !ok {
				return shown
			}
			if changes {
				short, ok := git.CommitAll(dir, "WIP: archived by rex-board")
				if !ok {
					return refuse("WIP commit failed")
				}
				infof("Saved WIP commit %s.", short)
			}
		}
		if r.Str("board_thread") != "" {
			commit, branch, ok := git.Head(dir)
			if !ok || branch == "" || !a.boundCheckout(r) {
				return refuse("cannot verify the task checkout before archival")
			}
			if err := records.Update(r.File, func(current *records.Record) {
				current.SetString("board_commit", commit)
			}); err != nil {
				return failure(err)
			}
		} else if err := recordBranch(r); err != nil {
			return failure(err)
		}
		if !git.Shown(repo, "worktree", "remove", dir) {
			return refuse("git worktree remove failed")
		}
	}
	if !git.PruneShown(repo) {
		return shown
	}
	var branch string
	err := records.Update(r.File, func(r *records.Record) {
		r.SetString("status", "archived")
		r.SetString("archived_at", epoch.Now())
		r.SetNull("session_id")
		r.SetNull("window_id")
		branch = r.Str("branch")
	})
	if err != nil {
		return failure(err)
	}
	infof("Archived '%s'. Branch '%s' is kept. Restore with: rex-board restore %s", wsName, branch, wsName)
	a.closeWorkspace(sid, wid)
	return Status{}
}

// CloseGuard is shown instead of closing a tab with unsaved work, an
// operation in progress or a detached HEAD: Archive's prompt or refusal.
func (a *App) CloseGuard() Status {
	fmt.Print("This workspace has unsaved work, so its tab wasn't closed.\n\n")
	return a.Archive(nil)
}

// pruneDeadRecords forgets archived workspaces whose branch no longer
// exists: they can't be restored and only block their name. Logged like
// every decision.
func (a *App) pruneDeadRecords() {
	branches := map[string]map[string]bool{} // each repo's, listed once
	for _, r := range a.workspaces() {
		if r.Str("status") != "archived" {
			continue
		}
		repo, branch := r.Str("repo"), r.Str("branch")
		if branch == "" || !isDir(repo) {
			continue
		}
		have, listed := branches[repo]
		if !listed {
			have, _ = git.Branches(repo) // nil if git can't list them: then nothing is forgotten
			branches[repo] = have
		}
		if have == nil || have[branch] {
			continue
		}
		if err := records.Remove(r.File); err != nil {
			a.logf("%s: can't forget it: %v", id(r), err)
			continue
		}
		a.logf("%s: forgot it; branch %s no longer exists", strings.TrimSuffix(filepath.Base(r.File), ".json"), branch)
	}
}

// Forget is `rex-board forget NAME`: remove an archived workspace's record
// (its branch is untouched).
func (a *App) Forget(args []string) Status {
	if len(args) == 0 || args[0] == "" {
		return refuse("usage: rex-board forget NAME")
	}
	name := args[0]
	r, st := a.findWS(name)
	if st.Failed() {
		return st
	}
	switch r.Str("status") {
	case "active":
		return refuse("'%s' is open; archive it first", name)
	case "closed":
		if isDir(r.Str("path")) {
			return refuse("'%s' still has its folder, with unsaved work; restore or archive it first", name)
		}
	}
	if err := records.Remove(r.File); err != nil {
		return failure(err)
	}
	infof("Forgot '%s'. Its branch, if it still exists, is untouched.", name)
	return Status{}
}

func lastPart(p string) string {
	parts := strings.Split(p, "/")
	return parts[len(parts)-1]
}

// pickArchived asks which archived or closed workspace to restore, newest
// first; those with no date last.
func (a *App) pickArchived() (*records.Record, Status) {
	var list []*records.Record
	for _, r := range a.workspaces() {
		if s := r.Str("status"); s == "archived" || s == "closed" {
			list = append(list, r)
		}
	}
	if len(list) == 0 {
		return nil, refuse("no archived or closed workspaces")
	}
	sort.Slice(list, func(i, j int) bool {
		if x, y := list[i].Str("archived_at"), list[j].Str("archived_at"); x != y {
			return x > y
		}
		return list[i].File > list[j].File
	})
	var in strings.Builder
	byFile := map[string]*records.Record{}
	for _, r := range list {
		status := "archived"
		if r.Str("status") == "closed" {
			status = "closed with unsaved work"
		}
		day := r.Str("archived_at")
		if len(day) > 10 {
			day = day[:10]
		}
		fmt.Fprintf(&in, "%-28s %-20s %-26s %s\t%s\n", r.Str("name"), lastPart(r.Str("repo")), status, day, r.File)
		byFile[r.File] = r
	}
	query, chosen, ok := fzfPick("Restore which workspace? ↑↓ or click, Enter to restore. Type to filter.", in.String())
	if !ok {
		return nil, refuse("cancelled")
	}
	if chosen == "" {
		return nil, refuse("nothing matches '%s'", query)
	}
	return byFile[chosen], Status{}
}

// Restore is `rex-board restore [NAME]`: recreate an archived workspace and
// resume its agent.
func (a *App) Restore(args []string) Status {
	var r *records.Record
	var st Status
	if len(args) > 0 && args[0] != "" {
		r, st = a.findWS(args[0])
	} else {
		r, st = a.pickArchived()
	}
	if st.Failed() {
		return st
	}
	if r.Str("board_thread") != "" {
		return refuse("Board workspaces resume through the dispatcher")
	}
	return a.restoreWorkspace(r, "")
}

func (a *App) restoreWorkspace(r *records.Record, freshPrompt string) Status {
	wsName, dir, repo, branch, status := r.Str("name"), r.Str("path"), r.Str("repo"), r.Str("branch"), r.Str("status")
	if status != "archived" && status != "closed" {
		return refuse("'%s' is open already", wsName)
	}
	// Agents keep sessions per folder, and the worktree is back at the same path.
	name := r.Str("agent")
	if name == "" && r.Str("board_role") != "worker" {
		name = "Claude Code"
	}
	agent := a.agent(name)
	command := agents.Words(agent.ResumeCommand(""))
	if freshPrompt != "" {
		command = agents.Words(agent.Start)
		if len(command) == 0 {
			return refuse("no start command for %s", name)
		}
		command = append(command, freshPrompt)
	}
	if r.Str("board_role") == "worker" && !validManagedCommand(command) {
		return refuse("no usable agent command for %s", name)
	}
	if status == "closed" && isDir(dir) {
		// its worktree is still there, unsaved work and all
	} else {
		if !git.HasBranch(repo, branch) {
			return refuse("branch '%s' no longer exists in %s", branch, filepath.Base(repo))
		}
		if exists(dir) {
			return refuse("%s already exists", dir)
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return failure(err)
		}
		if st := a.placeWorktree(repo, dir, branch, []string{branch}, []string{branch}); st.Failed() {
			return st
		}
		a.startSpare(repo)
	}
	if r.Str("board_role") == "worker" && (!a.boundCheckout(r) || a.verifyWorkerLaunch(r) != nil) {
		return refuse("cannot verify the retained checkout or worker lease")
	}
	var sid, wid string
	var ok bool
	if r.Str("board_role") == "worker" {
		sid, wid, ok = a.openManagedWindow(r, repo, a.repoLabel(repo), r.Or("display", "name"), dir, command)
	} else {
		sid, wid, ok = a.openWorkspace(repo, r.Or("display", "name"), dir, command)
	}
	if !ok {
		return refuse("couldn't open a Rex tab")
	}
	if r.Str("board_role") == "worker" {
		if err := a.publishManagedTab(r, sid, wid, freshPrompt == ""); err != nil {
			return failure(err)
		}
	} else {
		err := records.Update(r.File, func(r *records.Record) {
			r.SetString("status", "active")
			r.SetNull("archived_at")
			r.SetString("session_id", sid)
			r.SetString("window_id", wid)
			r.SetNull("board_block")
			r.SetString("last_active", epoch.Now())
		})
		if err != nil {
			return failure(err)
		}
	}
	infof("Restored '%s' at %s", wsName, a.tilde(dir))
	if r.Str("board_role") != "worker" {
		a.selectSession(sid, wid, wsName)
	}
	return Status{}
}

// List is `rex-board list`: workspaces, active, closed with unsaved work, or archived.
func (a *App) List() Status {
	fmt.Printf("%-28s %-22s %-9s %s\n", "NAME", "REPO", "STATUS", "PATH")
	for _, r := range a.workspaces() {
		name := r.Str("name")
		if d := r.Str("display"); d != "" && d != name {
			name = fmt.Sprintf("%s (%s)", name, d)
		}
		fmt.Printf("%-28s %-22s %-9s %s\n", name, lastPart(r.Str("repo")), r.Str("status"), a.tilde(r.Str("path")))
	}
	return Status{}
}
