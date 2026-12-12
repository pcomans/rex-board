package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
	"github.com/pcomans/rex-board/internal/run"
)

// New is `rex-board new [REPO] [NAME|BRANCH|PR-URL] [--agent NAME] [--prompt TEXT]`.
func (a *App) New(args []string) Status {
	agentChoice, prompt := "", ""
	var pos []string
	for i := 0; i < len(args); i++ {
		x := args[i]
		switch {
		case x == "--agent" || x == "--prompt":
			v := ""
			if i+1 < len(args) {
				v = args[i+1]
			}
			i++
			if x == "--agent" {
				agentChoice = v
			} else {
				prompt = v
			}
		case strings.HasPrefix(x, "--agent="):
			agentChoice = strings.TrimPrefix(x, "--agent=")
		case strings.HasPrefix(x, "--prompt="):
			prompt = strings.TrimPrefix(x, "--prompt=")
		default:
			pos = append(pos, x)
		}
	}
	pos = append(pos, "", "")
	repo, name := pos[0], pos[1]
	if repos.IsPRURL(repo) {
		return a.newFromPR(repo, agentChoice, prompt)
	}
	var st Status
	switch {
	case repo == "":
		if repo, st = a.pickRepo(); st.Failed() {
			return st
		}
		if url, ok := strings.CutPrefix(repo, "pr:"); ok {
			return a.newFromPR(url, agentChoice, prompt)
		}
	case isPath(repo) || isDir(repo):
		if repo, st = a.addRepo(repo); st.Failed() {
			return st
		}
	default:
		if repo, st = a.findRepo(repo); st.Failed() {
			return st
		}
	}
	if name == "" {
		fmt.Printf("Workspace name, branch or PR URL for %s: ", filepath.Base(repo))
		var ok bool
		if name, ok = a.readLine(); !ok {
			return shown
		}
	}
	if name == "" {
		return refuse("a name is required")
	}
	// A PR URL opens that PR's workspace, if it's in the repo picked.
	if repos.IsPRURL(name) {
		owner, ghRepo, _ := repos.PRParts(name)
		if r, _ := a.repoForGitHub(owner, ghRepo); r != repo {
			return refuse("that PR is in github.com/%s/%s, not %s; paste it at the repo picker instead", owner, ghRepo, filepath.Base(repo))
		}
		return a.newFromPR(name, agentChoice, prompt)
	}
	base, ok := git.DefaultBranch(repo)
	if !ok {
		return refuse("can't tell the default branch of %s", filepath.Base(repo))
	}
	// An existing branch, here or on origin, is opened as is; anything else
	// becomes a new branch.
	if git.HasBranch(repo, name) || git.OnOrigin(repo, name) {
		return a.openBranchWorkspace(repo, name, base, agentChoice, "", prompt)
	}
	name = repos.Slugify(name)
	if name == "" {
		return refuse("a name is required")
	}
	if !git.ValidBranchName(name) {
		return refuse("'%s' isn't a valid branch name", name)
	}
	return a.openBranchWorkspace(repo, name, base, agentChoice, "", prompt)
}

// newFromPR opens a workspace on a pull request's branch. Pushing from it
// updates the PR.
func (a *App) newFromPR(url, agentChoice, prompt string) Status {
	url = strings.TrimSuffix(url, "/")
	owner, ghRepo, number := repos.PRParts(url)
	repo, ok := a.repoForGitHub(owner, ghRepo)
	if !ok {
		return refuse("no repo in the picker has origin github.com/%s/%s; add its folder with: rex-board repo add PATH", owner, ghRepo)
	}
	cmd := exec.Command(a.gh, "pr", "view", number, "--repo", owner+"/"+ghRepo,
		"--json", "number,title,state,headRefName,baseRefName,isCrossRepository")
	cmd.Dir = repo
	out, ok := run.Output(cmd)
	var pr struct {
		Title, HeadRefName, BaseRefName string
		IsCrossRepository               *bool
	}
	if !ok || json.Unmarshal(out, &pr) != nil || pr.HeadRefName == "" || pr.IsCrossRepository == nil {
		return refuse("couldn't look up %s with gh", url)
	}
	if *pr.IsCrossRepository {
		return refuse("PR #%s comes from a fork, which rex-board doesn't check out; use gh pr checkout %s in a workspace", number, number)
	}
	infof("PR #%s: %s (%s)", number, pr.Title, pr.HeadRefName)
	return a.openBranchWorkspace(repo, pr.HeadRefName, pr.BaseRefName, agentChoice, number, prompt)
}

// pickAgent chooses an agent: by name, or with the picker when there are several.
func (a *App) pickAgent(name string) (string, Status) {
	names := agents.Names(a.loadAgents())
	if len(names) == 0 {
		return "", refuse("no agents in %s", a.agents)
	}
	if name != "" {
		for _, n := range names {
			if n == name {
				return name, Status{}
			}
		}
		return "", refuse("no agent named '%s' in %s", name, a.agents)
	}
	if len(names) == 1 {
		return names[0], Status{}
	}
	var in strings.Builder
	for _, n := range names {
		in.WriteString(n + "\t" + n + "\n")
	}
	_, chosen, ok := fzfPick("Agent for this workspace: ↑↓ or click, Enter to pick.", in.String())
	if !ok {
		return "", refuse("cancelled")
	}
	if chosen == "" {
		return "", refuse("no agent chosen")
	}
	return chosen, Status{}
}

// openBranchWorkspace opens a workspace on a branch: one that exists
// locally or on origin, or a new one made from origin/<base>. A workspace
// already on the branch is shown, or restored if archived. The workspace is
// named after the branch. A prompt is the new agent's first message.
func (a *App) openBranchWorkspace(repo, branch, base, agentChoice, pr, prompt string) Status {
	return a.createBranchWorkspace(repo, branch, base, agentChoice, pr, prompt, nil)
}

func (a *App) createBranchWorkspace(repo, branch, base, agentChoice, pr, prompt string, pendingBoard *records.Record) Status {
	for _, r := range a.workspaces() {
		if r.Str("status") == "pending" || r.Str("repo") != repo || r.Str("branch") != branch {
			continue
		}
		ws := r.Str("name")
		// Its agent is already running, or resumes its own conversation.
		if prompt != "" {
			return refuse("branch %s already has the workspace '%s', so the prompt wasn't sent", branch, ws)
		}
		if r.Str("status") == "active" {
			infof("It's already open as '%s'.", ws)
			a.selectSession(r.Str("session_id"), r.Str("window_id"), ws)
			return Status{}
		}
		infof("It was a workspace before; restoring '%s'.", ws)
		return a.Restore([]string{id(r)})
	}
	if holder := git.Holder(repo, branch); holder != "" {
		return refuse("branch %s is checked out at %s", branch, a.tilde(holder))
	}

	name := repos.Slugify(strings.ReplaceAll(branch, "/", "-"))
	dir := a.ws + "/" + a.repoKey(repo) + "/" + name
	sf := a.stateFile(repo, name)
	sourceRef := ""
	if exists(dir) {
		return refuse("%s already exists", dir)
	}
	if pendingBoard != nil {
		sf = pendingBoard.File
		if pendingBoard.Str("board_source_branch") != "" {
			sourceRef = pendingBoard.Str("board_source_commit")
			if sourceRef == "" {
				return refuse("missing implementation commit")
			}
		}
	} else if exists(sf) {
		return refuse("a workspace named '%s' already exists for %s", name, filepath.Base(repo))
	}

	agentName, st := a.pickAgent(agentChoice)
	if st.Failed() {
		return st
	}
	start := a.managedCommand(agents.Words(a.agent(agentName).Start))
	if prompt != "" {
		if len(start) == 0 {
			return refuse("%s has no agent to send the prompt to", agentName)
		}
		start = append(start, prompt) // one argument, never parsed by a shell
	}
	how := ""
	switch {
	case sourceRef != "":
		if tip, ok := git.BranchTip(repo, branch); ok && (pendingBoard.Str("board_review_created") != branch || tip != sourceRef) {
			return refuse("review branch %s does not match a previous setup attempt", branch)
		}
		how = "from " + sourceRef
	case git.HasBranch(repo, branch):
		how = "on " + branch
	case git.OnOrigin(repo, branch):
		info("Fetching " + branch + "…")
		if !git.FetchBranch(repo, branch) {
			return refuse("couldn't fetch %s from origin", branch)
		}
		how = "on " + branch
	default:
		how = "from origin/" + base
		infof("Fetching origin/%s for %s…", base, filepath.Base(repo))
		if errText, ok := git.FetchBase(repo, base); !ok {
			warnf("%s", errText)
			return refuse("git fetch of origin/%s failed", base)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return failure(err)
	}
	madeBranch := !git.HasBranch(repo, branch)

	// If any step below fails or is interrupted, remove the folder, the tab
	// and the record, so a retry doesn't trip over a half-made workspace. The
	// branch stays: rex-board never deletes a branch.
	sigs := make(chan os.Signal, 1)
	a.critical.Store(true)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	interrupted := func() bool { return len(sigs) > 0 }
	sid, wid, opened := "", "", false
	st = func() Status {
		var st Status
		switch {
		case !madeBranch:
			st = a.placeWorktree(repo, dir, branch, []string{branch}, []string{branch})
		case strings.HasPrefix(how, "on"):
			st = a.placeWorktree(repo, dir, branch, []string{"-c", branch, "--track", "origin/" + branch}, []string{"--track", "-b", branch, "DIR", "origin/" + branch})
		default:
			ref := "origin/" + base
			if sourceRef != "" {
				ref = sourceRef
			}
			st = a.placeWorktree(repo, dir, ref, []string{"--no-track", "-c", branch, ref}, []string{"--no-track", "-b", branch, "DIR", ref})
		}
		if st.Failed() || interrupted() {
			return st
		}
		if pendingBoard != nil {
			head, actual, ok := git.Head(dir)
			owner, owned := git.RepoOf(dir)
			if !ok || !owned || owner != repo || actual != branch || git.Holder(repo, branch) != dir || (sourceRef != "" && head != sourceRef) {
				return refuse("cannot verify the new task checkout")
			}
			// Checkpoint the verified checkout before opening Rex. If the
			// watcher exits, a retry can prove which worktree it created.
			if err := records.Update(sf, func(cur *records.Record) {
				cur.SetString("branch", branch)
				cur.SetString("base", base)
				if sourceRef != "" && madeBranch {
					cur.SetString("board_review_created", branch)
				}
			}); err != nil {
				return failure(err)
			}
		}
		a.startSpare(repo)
		if pendingBoard != nil && pendingBoard.Str("board_role") == "worker" {
			if err := a.verifyWorkerLaunch(pendingBoard); err != nil {
				return refuse("cannot verify worker after checkout: %v", err)
			}
		}
		if sid, wid, opened = a.openWorkspace(repo, name, dir, start); !opened {
			return refuse("couldn't open a Rex tab")
		}
		if interrupted() {
			return Status{}
		}
		publish := func(r *records.Record) {
			r.SetString("name", name)
			r.SetString("repo", repo)
			r.SetString("path", dir)
			r.SetString("branch", branch)
			r.SetString("base", base)
			if n, err := strconv.Atoi(pr); err == nil {
				r.SetInt("pr", n)
			} else {
				r.SetNull("pr")
			}
			r.SetString("agent", agentName)
			r.SetString("session_id", sid)
			r.SetString("window_id", wid)
			r.SetString("status", "active")
			r.SetString("created_at", epoch.Now())
			r.SetNull("archived_at")
		}
		if pendingBoard != nil {
			// Preserve a renewal that raced a slow fetch. Never republish an
			// expired claim from the snapshot used to begin workspace setup.
			published := false
			err := records.Update(sf, func(cur *records.Record) {
				if cur.Str("status") != "pending" || cur.Str("board_task_id") != pendingBoard.Str("board_task_id") {
					return
				}
				if cur.Str("board_role") == "worker" && (!leaseActive(cur) || leaseOwner(cur) != leaseOwner(pendingBoard)) {
					return
				}
				publish(cur)
				markTurnStarted(cur)
				cur.SetString("board_reserved", "false")
				cur.SetString("board_pending_notice", "false")
				published = true
			})
			if err != nil {
				return failure(err)
			}
			if !published {
				return refuse("Board binding changed during setup")
			}
			return Status{}
		}
		r := records.New(sf)
		publish(r)
		if err := r.Write(); err != nil {
			return failure(err)
		}
		return Status{}
	}()
	signal.Stop(sigs)
	a.critical.Store(false)
	if interrupted() {
		st = Status{Code: 130}
	}
	if st.Failed() {
		code := st.Report()
		if opened && pendingBoard != nil {
			if err := a.rollbackBoardTab(pendingBoard, sid, wid); err != nil {
				return failure(err)
			}
		} else if opened && !a.closeWorkspace(sid, wid) {
			return refuse("cannot close unfinished tab, checkout retained")
		}
		if pendingBoard == nil {
			if err := os.Remove(sf); err != nil && !errors.Is(err, fs.ErrNotExist) {
				warnf("rex-board: %v", err)
			}
		} else if opened {
			if err := records.Update(sf, func(cur *records.Record) {
				if cur.Str("window_id") == wid && cur.Str("session_id") == sid {
					cur.SetString("status", "pending")
					cur.SetString("board_running", "false")
					cur.SetNull("session_id")
					cur.SetNull("window_id")
				}
			}); err != nil {
				return failure(err)
			}
		}
		removed := !exists(dir)
		if !removed && pendingBoard != nil {
			removed = git.Holder(repo, branch) == dir && git.Shown(repo, "worktree", "remove", dir)
		} else if !removed {
			removed = git.RemoveWorktree(repo, dir)
		}
		if git.Prune(repo) && removed {
			warnf("rex-board: undid the unfinished workspace '%s'", name)
		} else {
			warnf("rex-board: couldn't fully undo the unfinished workspace '%s'; check %s", name, a.tilde(dir))
		}
		if madeBranch && git.HasBranch(repo, branch) {
			warnf("rex-board: left the branch %s in place", branch)
		}
		return Status{Code: code}
	}
	prNote := ""
	if pr != "" {
		prNote = " (PR #" + pr + ")"
	}
	info("Created " + name + " " + how + prNote)
	if len(a.agentEnv) == 0 {
		a.selectSession(sid, wid, name)
	}
	return Status{}
}
