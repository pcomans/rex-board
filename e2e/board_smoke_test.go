package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/rex"
)

type smokeBoard struct {
	url, scope, channel string
}

func (b smokeBoard) run(ctx context.Context, args ...string) ([]byte, error) {
	args = append(append([]string{"board"}, args...), "--url", b.url, "--scope", b.scope, "--json")
	cmd := exec.CommandContext(ctx, "vercel", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("vercel %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

func (b smokeBoard) cleanupTestChannels(t *testing.T, ctx context.Context, channels []string) {
	t.Helper()
	if len(channels) == 0 {
		return
	}
	identity, err := b.run(ctx, "whoami", "--as", "rex-board-smoke")
	var me struct{ Actor string }
	if err != nil || json.Unmarshal(identity, &me) != nil || me.Actor == "" {
		t.Errorf("cannot verify smoke identity: %v", err)
		return
	}
	out, err := b.run(ctx, "grants", "list")
	if err != nil {
		t.Errorf("list test grants: %v", err)
		return
	}
	var response struct {
		Grants []struct {
			ID, By string
			Can    map[string]any `json:"can"`
		} `json:"grants"`
	}
	if json.Unmarshal(out, &response) != nil {
		t.Errorf("parse test grants: %s", out)
		return
	}
	paths := map[string]bool{}
	for _, channel := range channels {
		if !strings.HasPrefix(channel, "rex-board-") {
			t.Fatalf("refusing cleanup of unrelated channel %q", channel)
		}
		paths[channel+"/"] = true
	}
	type grant struct {
		id   string
		deny bool
	}
	byPath := map[string][]grant{}
	for _, g := range response.Grants {
		if len(g.Can) != 1 || g.By != me.Actor {
			continue
		}
		for path, permissions := range g.Can {
			if !paths[path] {
				continue
			}
			deny, ok := permissions.([]any)
			byPath[path] = append(byPath[path], grant{id: g.ID, deny: ok && len(deny) == 0})
		}
	}
	for _, channel := range channels {
		grantIDs := byPath[channel+"/"]
		if len(grantIDs) != 2 || grantIDs[0].deny == grantIDs[1].deny {
			t.Errorf("expected two private test grants for %s, got %d", channel, len(grantIDs))
			continue
		}
		// Revoke the deny grant while the owner's grant still exists.
		sort.Slice(grantIDs, func(i, j int) bool { return grantIDs[i].deny && !grantIDs[j].deny })
		for _, g := range grantIDs {
			if _, err := b.run(ctx, "grants", "revoke", g.id, "--as", "rex-board-smoke", "--lock-me-out"); err != nil {
				t.Errorf("revoke test grant %s: %v", g.id, err)
				break
			}
		}
	}
}

// Only this disposable repo has a permission driver that checks one literal
// command at a time. Agents need this before their first Board read.
func stageSmokeInstructions(ctx context.Context, repo string) error {
	const instructions = "This private test channel starts empty. Read only your thread and its requested children. Channel listings are disabled. The test runner approves one literal command at a time. Run vercel board read ID --json on the exact thread ID first. Use your inherited BOARD_PROFILE and reply to your exact root ID, including the suffix. No pipes, redirection, variables or command chaining. Keep each reply on one line."
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte(instructions+"\n"), 0644); err != nil {
		return err
	}
	return gitSmoke(ctx, repo, "add", "AGENTS.md")
}

func gitSmoke(ctx context.Context, repo string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return nil
}

// TestBoardSmoke is deliberately opt-in. It uses a real hosted Board, real
// Rex, real git worktrees and real fx (low-cost model), never an agent stub.
// The channel must be a private synthetic path, never a production channel.
func TestBoardSmoke(t *testing.T) {
	if os.Getenv("REX_BOARD_SMOKE") != "1" {
		t.Skip("set REX_BOARD_SMOKE=1 for the real hosted smoke test")
	}
	b := smokeBoard{os.Getenv("REX_BOARD_SMOKE_URL"), os.Getenv("REX_BOARD_SMOKE_SCOPE"), os.Getenv("REX_BOARD_SMOKE_CHANNEL")}
	if b.url == "" || b.scope == "" || !strings.HasPrefix(b.channel, "rex-board-") || strings.HasSuffix(b.channel, "/") {
		t.Fatal("set exact REX_BOARD_SMOKE_URL/SCOPE and a synthetic rex-board-* CHANNEL")
	}
	b.channel = fmt.Sprintf("%s-%d", b.channel, time.Now().UnixNano())
	binary := os.Getenv("REX_BOARD_BIN")
	if binary == "" {
		binary = "../dist/rex-board"
	}
	binary, _ = filepath.Abs(binary)
	if st, err := os.Stat(binary); err != nil || st.Mode()&0o111 == 0 {
		t.Fatalf("real rex-board binary required: %s", binary)
	}

	interrupt, stopInterrupt := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopInterrupt()
	ctx, cancel := context.WithTimeout(interrupt, 4*time.Minute)
	defer cancel()
	root, err := os.MkdirTemp("/private/tmp", "rex-board-live-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	logFile, _ := os.Create(filepath.Join(root, "watcher.log"))
	defer logFile.Close()
	logLines := func() string {
		data, _ := os.ReadFile(logFile.Name())
		reconcile, _ := os.ReadFile(filepath.Join(root, "workspaces", ".rex-board", "reconcile.log"))
		return string(data) + "\n" + string(reconcile)
	}
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf(format+"\nwatcher log:\n%s", append(args, logLines())...)
	}

	var privateChannels []string
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		b.cleanupTestChannels(t, cleanupCtx, privateChannels)
	}()
	if _, err := b.run(ctx, "channels", "create", b.channel, "--private", "--as", "rex-board-smoke"); err != nil {
		t.Fatal(err)
	}
	privateChannels = append(privateChannels, b.channel)
	if _, err := b.run(ctx, "read", b.channel, "--limit", "30"); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(root, "repo")
	origin := filepath.Join(root, "origin.git")
	for _, command := range [][]string{
		{"init", "-q", "--bare", "-b", "main", origin},
		{"init", "-q", "-b", "main", repo},
	} {
		cmd := exec.CommandContext(ctx, "git", command...)
		if out, err := cmd.CombinedOutput(); err != nil {
			fail("git init: %v\n%s", err, out)
		}
	}
	if err := stageSmokeInstructions(ctx, repo); err != nil {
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
	created, err := b.run(ctx, "tasks", "create", b.channel,
		"Synthetic smoke task: reply in this Board thread with exactly 'smoke ok', make no file changes, then complete the task with the result. Do not use any other channel.",
		"--for", "rex/smoke", "--label", "repo="+repo, "--as", "rex-board-smoke")
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal(created, &answer); err != nil || answer.Task.ID == "" {
		fail("can't parse created task: %s", created)
	}
	taskID := answer.Task.ID
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		if _, err := b.run(cleanupCtx, "delete", taskID, "--as", "rex-board-smoke"); err != nil {
			t.Error(err)
		}
	}()

	agentName := smokeAgent(t, root, taskID, "")
	configPath := filepath.Join(root, "board.json")
	config := map[string]any{
		"url": b.url, "scope": b.scope, "max_active_agents": 1, "default_agent": agentName, "default_repo": repo,
		"lease_seconds": 300, "renew_seconds": 100,
		"channels": []map[string]string{{"channel": b.channel, "repo": repo}},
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
		"REX_BOARD_STALE_DAYS=0",
		"REX_BOARD_REFRESH_SECONDS=3600",
	)
	watch.Stdout = logFile
	watch.Stderr = logFile
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	var conversationID string
	defer func() {
		if conversationID == "" {
			return
		}
		cleanupCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		if _, err := b.run(cleanupCtx, "delete", conversationID, "--as", "rex-board-smoke"); err != nil {
			t.Error(err)
		}
	}()
	defer stopSmokeWatcher(t, watch, root)

	completed := false
	claimedIconSeen := false
	for !completed {
		approveMatchingBoardPrompts(ctx, root, taskID, "")
		if ctx.Err() != nil {
			fail("task did not complete: %v", ctx.Err())
		}
		out, err := b.run(ctx, "read", taskID)
		if err != nil {
			fail("read smoke task: %v", err)
		}
		var thread struct {
			Message struct {
				Task struct {
					State string `json:"state"`
				} `json:"task"`
			} `json:"message"`
			Replies []struct {
				Text string `json:"text"`
			} `json:"replies"`
		}
		if err := json.Unmarshal(out, &thread); err != nil {
			fail("task response shape: %v: %s", err, out)
		}
		state := thread.Message.Task.State
		if state == "claimed" && !claimedIconSeen {
			for _, r := range smokeBindings(root) {
				if r.TaskID != taskID || r.SessionID == "" {
					continue
				}
				out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", r.SessionID, "--json").Output()
				claimedIconSeen = err == nil && strings.Contains(string(out), "▶ "+r.Name)
			}
		}
		if state == "failed" || state == "canceled" {
			fail("smoke task %s: %s", state, out)
		}
		for _, reply := range thread.Replies {
			if strings.Contains(reply.Text, "smoke ok") {
				completed = state == "completed"
			}
		}
		if !completed {
			time.Sleep(2 * time.Second)
		}
	}

	task := waitForBinding(ctx, root, taskID, "archived")
	if len(smokeBindings(root)) != 1 || task.Branch == "" || gitSmoke(ctx, repo, "rev-parse", "--verify", task.Branch) != nil {
		fail("missing archive or retained branch: %+v", task)
	}
	if !claimedIconSeen {
		fail("live Rex tab never rendered the claimed Board icon")
	}

	// Ordinary intake conversation: real conversation answer, no task promotion or
	// coding worktree. The durable conversation tab stays for follow-up.
	posted, err := b.run(ctx, "post", b.channel,
		"Synthetic ordinary question: reply in this thread with exactly 'intake ok'. Do not make this a task and create no coding work.",
		"--as", "rex-board-smoke")
	if err != nil {
		t.Fatal(err)
	}
	var post struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if json.Unmarshal(posted, &post) != nil || post.Message.ID == "" {
		fail("can't parse ordinary thread: %s", posted)
	}
	conversationID = post.Message.ID
	var conversation smokeBinding
	answers := []string{"intake ok", "follow-up ok"}
	if agentName == "fx" {
		if task.Conversation == "" {
			fail("no exact fx session captured for task")
		}
		answers = append(answers, "resume ok")
	}
	for _, answer := range answers {
		reopen := answer == "resume ok"
		if reopen {
			for conversation.Running == "true" && ctx.Err() == nil {
				time.Sleep(200 * time.Millisecond)
				conversation = waitForBinding(ctx, root, conversationID, "active")
			}
			if conversation.Conversation == "" || conversation.Conversation == task.Conversation || conversation.WindowID == "" {
				fail("no exact session for ordinary conversation")
			}
			closeSmokeWindow(t, conversation)
			if closed := waitForBinding(ctx, root, conversationID, "closed"); closed.Conversation != conversation.Conversation {
				fail("closed conversation lost session identity")
			}
		}
		if conversation.Thread != "" {
			// The permission driver only authorizes replies to this exact root.
			followUp := "Please reply to the original thread root " + conversationID + " with exactly '" + answer + "'. This is still an ordinary question."
			if _, err := b.run(ctx, "reply", conversationID, followUp, "--as", "rex-board-smoke"); err != nil {
				fail("follow-up: %v", err)
			}
		}
		for {
			approveMatchingBoardPrompts(ctx, root, conversationID, "")
			out, err := b.run(ctx, "read", conversationID)
			var thread struct {
				Message struct{ Task any }
				Replies []struct{ Text string }
			}
			if err != nil || json.Unmarshal(out, &thread) != nil || thread.Message.Task != nil {
				fail("read ordinary thread: %v %s", err, out)
			}
			answered := false
			for _, reply := range thread.Replies {
				if strings.TrimSpace(reply.Text) == answer {
					answered = true
				}
			}
			if answered {
				break
			}
			time.Sleep(time.Second)
		}
		current := waitForBinding(ctx, root, conversationID, "active")
		if current.Path != repo || current.TaskID != "" || current.Branch != "" || len(smokeBindings(root)) != 2 {
			fail("unexpected ordinary binding: %+v", current)
		}
		out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", current.SessionID, "--json").Output()
		if err != nil || !strings.Contains(string(out), "● "+current.Name) || strings.Contains(string(out), "control / ") {
			fail("missing conversation tab: %v %s", err, out)
		}
		if reopen && (conversation.WindowID == current.WindowID || conversation.Conversation != current.Conversation) {
			fail("did not reopen exact session")
		}
		if reopen {
			args := rex.New(true).ResumeCommand(current.SessionID, current.Block, current.Path)
			if len(args) != 3 || filepath.Base(args[2]) != conversation.Conversation {
				fail("reopened agent did not report the saved session")
			}
		}
		if !reopen && conversation.Thread != "" && (conversation.WindowID != current.WindowID || conversation.SessionID != current.SessionID || conversation.Path != current.Path) {
			fail("ordinary conversation changed on follow-up")
		}
		conversation = current
	}
}
