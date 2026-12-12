package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	root, err := os.MkdirTemp("", "rex-board-live-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	logFile, _ := os.Create(filepath.Join(root, "watcher.log"))
	defer logFile.Close()
	var logMu sync.Mutex
	logLines := func() string {
		logMu.Lock()
		defer logMu.Unlock()
		data, _ := os.ReadFile(logFile.Name())
		reconcile, _ := os.ReadFile(filepath.Join(root, "workspaces", ".rex-board", "reconcile.log"))
		return string(data) + "\n" + string(reconcile)
	}
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf(format+"\nwatcher log:\n%s", append(args, logLines())...)
	}

	leadChannel := b.channel + "-intake"
	if _, err := b.run(ctx, "channels", "create", b.channel, "--private", "--as", "rex-board-smoke"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.run(ctx, "channels", "create", leadChannel, "--private", "--as", "rex-board-smoke"); err != nil {
		t.Fatal(err)
	}
	// Read the new channel before posting anything, following its conventions.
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
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("live smoke\n"), 0o644); err != nil {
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

	model := os.Getenv("REX_BOARD_SMOKE_MODEL")
	if model == "" {
		model = "moonshotai/kimi-k3-fast"
	}
	agents := fmt.Sprintf("fx | fx --model %s --effort low --ask | fx --model %s --effort low --ask session resume {id} | fx --model %s --effort low --ask session resume last |\n", model, model, model)
	agentsPath := filepath.Join(root, "agents.conf")
	if err := os.WriteFile(agentsPath, []byte(agents), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "board.json")
	config := map[string]any{
		"url": b.url, "scope": b.scope, "max_active_agents": 1, "default_agent": "fx", "default_repo": repo,
		"lease_seconds": 300, "renew_seconds": 100,
		"channels": []map[string]string{{"channel": b.channel, "role": "worker", "repo": repo}, {"channel": leadChannel, "role": "lead"}},
	}
	data, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	created, err := b.run(ctx, "tasks", "create", b.channel,
		"Synthetic smoke task: reply in this Board thread with exactly 'smoke ok', make no file changes, then complete the task with the result. Do not use any other channel.",
		"--label", "role=worker", "--label", "repo="+repo, "--as", "rex-board-smoke")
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
		_, _ = b.run(cleanupCtx, "delete", taskID, "--as", "rex-board-smoke")
	}()

	watch := exec.CommandContext(ctx, binary, "watch")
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
	defer func() {
		if watch.Process != nil {
			_ = watch.Process.Kill()
			_, _ = watch.Process.Wait()
		}
		records, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "*.json"))
		for _, file := range records {
			data, _ := os.ReadFile(file)
			var record struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(data, &record) == nil && record.SessionID != "" {
				_ = exec.Command("rex", "kill", record.SessionID).Run()
			}
		}
	}()

	completed := false
	claimedIconSeen := false
	for !completed {
		approveSyntheticBoardCommands(ctx, root, taskID)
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
			bindings, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "*--*.json"))
			for _, binding := range bindings {
				data, _ := os.ReadFile(binding)
				var record struct {
					Name      string `json:"name"`
					SessionID string `json:"session_id"`
				}
				if json.Unmarshal(data, &record) != nil || record.SessionID == "" {
					continue
				}
				out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", record.SessionID, "--json").Output()
				if err == nil && strings.Contains(string(out), "▶ "+record.Name) {
					claimedIconSeen = true
				}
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

	pattern := filepath.Join(root, "workspaces", ".rex-board", "*--*.json")
	matches, _ := filepath.Glob(pattern)
	if len(matches) != 1 {
		fail("expected one task binding; have %v", matches)
	}
	data, _ = os.ReadFile(matches[0])
	var record map[string]any
	if json.Unmarshal(data, &record) != nil || record["status"] != "archived" {
		fail("worker wasn't safely archived: %s", data)
	}
	branch, _ := record["branch"].(string)
	if branch == "" || gitSmoke(ctx, repo, "rev-parse", "--verify", branch) != nil {
		fail("task branch wasn't retained: %v", record)
	}
	if !claimedIconSeen {
		fail("live Rex tab never rendered the claimed Board icon")
	}

	// Ordinary intake conversation: real Lead answer, no task promotion or
	// coding worktree. The durable Lead/control tab stays for follow-up.
	posted, err := b.run(ctx, "post", leadChannel,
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
	conversationID := post.Message.ID
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_, _ = b.run(cleanupCtx, "delete", conversationID, "--as", "rex-board-smoke")
	}()
	answered := false
	for !answered {
		approveSyntheticBoardCommands(ctx, root, conversationID)
		if ctx.Err() != nil {
			fail("ordinary Lead did not answer: %v", ctx.Err())
		}
		out, err := b.run(ctx, "read", conversationID)
		if err != nil {
			fail("read ordinary thread: %v", err)
		}
		var thread struct {
			Replies []struct {
				Text string `json:"text"`
			} `json:"replies"`
		}
		if json.Unmarshal(out, &thread) != nil {
			fail("ordinary thread shape: %s", out)
		}
		for _, reply := range thread.Replies {
			answered = answered || strings.Contains(reply.Text, "intake ok")
		}
		if !answered {
			time.Sleep(2 * time.Second)
		}
	}
	bindings, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "*--*.json"))
	foundLead := false
	for _, binding := range bindings {
		data, _ := os.ReadFile(binding)
		var record struct {
			Name        string `json:"name"`
			Thread      string `json:"board_thread"`
			TaskID      string `json:"board_task_id"`
			Role        string `json:"board_role"`
			Status      string `json:"status"`
			SessionID   string `json:"session_id"`
			WorktreeDir string `json:"path"`
		}
		if json.Unmarshal(data, &record) != nil || record.Thread != conversationID {
			continue
		}
		out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", record.SessionID, "--json").Output()
		foundLead = err == nil && record.Role == "lead" && record.TaskID == "" && record.Status == "active" && strings.Contains(string(out), "● "+record.Name)
	}
	if !foundLead {
		fail("ordinary thread has no persistent live Lead tab")
	}
}
