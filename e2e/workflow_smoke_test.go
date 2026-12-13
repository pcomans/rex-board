package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/board"
)

// TestBoardWorkflowSmoke exercises the whole conversation-first dependency
// graph with real hosted tasks, real Rex agents and a real implementation
// commit: conversation -> implementation -> review -> parent integration check.
func TestBoardWorkflowSmoke(t *testing.T) {
	if os.Getenv("REX_BOARD_SMOKE") != "1" {
		t.Skip("opt-in real multi-step Board workflow")
	}
	b := smokeBoard{os.Getenv("REX_BOARD_SMOKE_URL"), os.Getenv("REX_BOARD_SMOKE_SCOPE"), os.Getenv("REX_BOARD_SMOKE_CHANNEL") + "-workflow"}
	if b.url == "" || b.scope == "" || !strings.HasPrefix(b.channel, "rex-board-") {
		t.Fatal("exact Board URL/scope and a synthetic rex-board channel are required")
	}
	channel := fmt.Sprintf("%s-%d", b.channel, time.Now().UnixNano())

	interrupt, stopInterrupt := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopInterrupt()
	ctx, cancel := context.WithTimeout(interrupt, 6*time.Minute)
	defer cancel()
	root, err := os.MkdirTemp("/private/tmp", "rex-board-workflow-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	logFile, _ := os.Create(filepath.Join(root, "watcher.log"))
	defer logFile.Close()
	failure := func(format string, args ...any) {
		t.Helper()
		log, _ := os.ReadFile(logFile.Name())
		reconcile, _ := os.ReadFile(filepath.Join(root, "workspaces", ".rex-board", "reconcile.log"))
		t.Fatalf(format+"\nwatch:\n%s\nreconcile:\n%s", append(args, log, reconcile)...)
	}

	var privateChannels []string
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		b.cleanupTestChannels(t, cleanupCtx, privateChannels)
	}()
	if _, err := b.run(ctx, "channels", "create", channel, "--private", "--as", "rex-board-smoke"); err != nil {
		t.Fatal(err)
	}
	privateChannels = append(privateChannels, channel)
	if _, err := b.run(ctx, "read", channel, "--limit", "30"); err != nil {
		t.Fatal(err)
	}
	repo, origin := filepath.Join(root, "repo"), filepath.Join(root, "origin.git")
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", origin}, {"init", "-q", "-b", "main", repo}} {
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			failure("git init: %v\n%s", err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("workflow smoke\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gitSmoke(ctx, repo, "-c", "user.name=Smoke", "-c", "user.email=smoke@example.invalid", "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if err := gitSmoke(ctx, repo, "-c", "user.name=Smoke", "-c", "user.email=smoke@example.invalid", "commit", "-q", "-m", "initial"); err != nil {
		t.Fatal(err)
	}
	if err := gitSmoke(ctx, repo, "remote", "add", "origin", origin); err != nil {
		t.Fatal(err)
	}
	if err := gitSmoke(ctx, repo, "push", "-q", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}

	agentsPath := filepath.Join(root, "agents.conf")
	binary := os.Getenv("REX_BOARD_BIN")
	if binary == "" {
		binary = "../dist/rex-board"
	}
	binary, _ = filepath.Abs(binary)
	agentName := smokeAgent(t, root, "", channel)
	configPath := filepath.Join(root, "board.json")
	config := map[string]any{
		"url": b.url, "scope": b.scope, "max_active_agents": 2, "default_agent": agentName, "default_repo": repo,
		"lease_seconds": 300, "renew_seconds": 100,
		"channels": []map[string]string{{"channel": channel, "repo": repo}},
	}
	data, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	watch := exec.Command(binary, "watch")
	watch.Env = append(os.Environ(),
		"REX_BOARD_CONFIG="+configPath,
		"REX_BOARD_AGENTS_FILE="+agentsPath,
		"REX_BOARD_HOME="+filepath.Join(root, "workspaces"),
		"FX_HOME="+filepath.Join(root, "fx"),
		"REX_BOARD_REFRESH_SECONDS=3600",
	)
	watch.Stdout, watch.Stderr = logFile, logFile
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	var parentID string
	defer func() {
		if parentID == "" {
			return
		}
		cleanupCtx, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		out, err := b.run(cleanupCtx, "tasks", channel, "--state", "all")
		var tasks struct{ Tasks []board.TaskView }
		if err != nil || json.Unmarshal(out, &tasks) != nil {
			t.Errorf("list synthetic children: %v", err)
		} else {
			profile := ""
			for _, b := range smokeBindings(root) {
				if b.Thread == parentID {
					profile = b.Profile
				}
			}
			for _, child := range tasks.Tasks {
				if child.Label("parent") == parentID && child.Message.Channel == channel && profile != "" && child.Message.By.Profile == profile {
					if _, err := b.run(cleanupCtx, "delete", child.ID(), "--as", profile); err != nil {
						t.Error(err)
					}
				}
			}
		}
		if _, err := b.run(cleanupCtx, "delete", parentID, "--as", "rex-board-smoke"); err != nil {
			t.Error(err)
		}
	}()

	defer stopSmokeWatcher(t, watch, root)

	for {
		files, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "board", "*.cursor"))
		if len(files) == 1 {
			break
		}
		if ctx.Err() != nil {
			failure("subscription did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	created, err := b.run(ctx, "post", channel, `Use English. Keep all replies and results to a single short line, and put this instruction in both child briefs. Plan exactly one implementation task and one review task in this channel, then reply here with exactly "workflow verified" only after that review succeeds. The implementation worker must create a new empty git commit with the exact message "workflow evidence: implementation" in its worktree, then report its branch and prove the commit. The independent review task must need the implementation, use source_task so its separate checkout includes that implementation commit, inspect actual git log evidence, and reply "review passed" before completion. Do not implement the task in the Lead control folder, use no other Board channel, make no other file changes, and do not push or merge. Omit repo labels because this channel selects the correct repository. Use single literal commands without pipes, redirects, chaining or shell variables. Use vercel board tasks create CHANNEL "task text" --for rex/impl --label parent=ID --json with positional CHANNEL. Use --for rex/review for the reviewer instead. No other commands or flags except those needed for dependencies and reporting. Use vercel board whoami --json for your handle. Include --json on task creation, use separate --label and --needs flags. Give both workers these constraints: one literal command at a time, never use pipes, command chaining, redirection, or variables. Use only git branch --show-current and git log -1 for implementation proof. Review with git show --stat HEAD. Report the full commit ID and include it in the task result. Keep this thread an ordinary conversation. Never promote it or recreate children. End each turn while waiting. When notified, read both child threads. Only when both tasks have completed and you verify the evidence, reply here with exactly "workflow verified".`, "--as", "rex-board-smoke")
	if err != nil {
		t.Fatal(err)
	}
	var posted struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := json.Unmarshal(created, &posted); err != nil || posted.Message.ID == "" {
		failure("parent post: %s", created)
	}
	parentID = posted.Message.ID
	if err := os.WriteFile(filepath.Join(root, "parent"), []byte(parentID), 0600); err != nil {
		t.Fatal(err)
	}
	var parent board.TaskView
	parentDone := false

	for !parentDone {

		if data, err := b.run(ctx, "tasks", channel, "--state", "all"); err == nil {
			var page struct{ Tasks []board.TaskView }
			if json.Unmarshal(data, &page) == nil {
				var ids []string
				for _, task := range page.Tasks {
					if task.Label("parent") == parentID && task.Message.Channel == channel {
						ids = append(ids, task.ID())
					}
				}
				if len(ids) > 0 {
					body, _ := json.Marshal(ids)
					if err := os.WriteFile(filepath.Join(root, "children.json"), body, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		approveMatchingBoardPrompts(ctx, root, parentID, channel)
		if ctx.Err() != nil {
			failure("conversation did not verify the workflow: %v", ctx.Err())
		}
		out, err := b.run(ctx, "read", parentID)
		if err != nil {
			failure("read parent: %v", err)
		}
		if json.Unmarshal(out, &parent) != nil || parent.ID() != parentID {
			failure("parent shape: %s", out)
		}
		if parent.Task.State != "" {
			failure("ordinary root became task")
		}
		var discussion struct{ Replies []board.Message }
		if err := json.Unmarshal(out, &discussion); err != nil {
			failure("read discussion: %v", err)
		}
		conversation := waitForBinding(ctx, root, parentID, "active")
		parentDone = slices.ContainsFunc(discussion.Replies, func(m board.Message) bool {
			return m.Text == "workflow verified" && m.By.Profile != "" && m.By.Profile == conversation.Profile
		})
		if parentDone {
			break
		}
		time.Sleep(2 * time.Second)
	}

	list, err := b.run(ctx, "tasks", channel, "--state", "all")
	if err != nil {
		failure("list child tasks: %v", err)
	}
	var children struct{ Tasks []board.TaskView }
	if json.Unmarshal(list, &children) != nil {
		failure("parse tasks")
	}
	children.Tasks = slices.DeleteFunc(children.Tasks, func(t board.TaskView) bool { return t.ID() == parentID })
	if len(children.Tasks) != 2 {
		failure("expected exactly two children: %s", list)
	}
	impl, review := children.Tasks[0], children.Tasks[1]
	if impl.Label("source_task") != "" {
		impl, review = review, impl
	}
	for _, child := range children.Tasks {
		if child.WorkerProfile() == "" || child.Label("parent") != parentID || child.Task.State != "completed" || child.Task.Result == "" {
			failure("unexpected child: %+v", child)
		}
	}
	if impl.WorkerProfile() != "rex/impl" || review.WorkerProfile() != "rex/review" || review.Label("source_task") != impl.ID() || !slices.Contains(review.Task.Needs, impl.ID()) {
		failure("invalid review dependencies: parent=%v, children=%s", parent.Task.Needs, list)
	}
	implementation := waitForBinding(ctx, root, impl.ID(), "archived")
	reviewer := waitForBinding(ctx, root, review.ID(), "archived")

	conversation := waitForBinding(ctx, root, parentID, "active")
	if conversation.TaskID != "" || conversation.Path != repo || conversation.Actor != "" || len(smokeBindings(root)) != 3 {
		failure("expected one persistent ordinary conversation: %+v", smokeBindings(root))
	}
	if implementation.Branch == "" || reviewer.Branch == "" || reviewer.SourceBranch != implementation.Branch || implementation.Branch == reviewer.Branch || implementation.Path == reviewer.Path {
		failure("incorrect review binding: implementation=%+v reviewer=%+v", implementation, reviewer)
	}
	var commit string
	for _, binding := range []smokeBinding{implementation, reviewer} {
		if _, err := os.Stat(binding.Path); !os.IsNotExist(err) {
			failure("checkout still present: %s", binding.Path)
		}
		out, err := exec.CommandContext(ctx, "git", "-C", repo, "log", "-1", "--format=%H %s", "refs/heads/"+binding.Branch).CombinedOutput()
		hash, subject, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if err != nil || subject != "workflow evidence: implementation" || (commit != "" && commit != hash) {
			failure("branch %s: expected implementation %s, got %s, %v", binding.Branch, commit, out, err)
		}
		commit = hash
	}
	out, err := b.run(ctx, "read", review.ID())
	var thread struct{ Replies []board.Message }
	if err != nil || json.Unmarshal(out, &thread) != nil || !slices.ContainsFunc(thread.Replies, func(r board.Message) bool { return strings.Contains(strings.ToLower(r.Text), "review passed") }) {
		failure("missing independent approval: %v %s", err, out)
	}
	if gitSmoke(ctx, repo, "diff", "--quiet", "main", commit) != nil {
		failure("implementation was not empty")
	}
	t.Logf("independent review confirmed implementation %s on separate branches, both archived and conversation remains open", commit)
}
