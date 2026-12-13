package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pcomans/rex-board/internal/agents"
	"github.com/pcomans/rex-board/internal/fx"
)

type smokeBinding struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	WindowID     string `json:"window_id"`
	Block        string `json:"board_block"`
	Conversation string `json:"board_session"`
	Running      string `json:"board_running"`
	Profile      string `json:"board_profile"`
	Status       string `json:"status"`
	SourceBranch string `json:"board_source_branch"`
	Branch       string `json:"branch"`
	Actor        string `json:"board_claim_actor"`
	SessionID    string `json:"session_id"`
	Thread       string `json:"board_thread"`
	TaskID       string `json:"board_task_id"`
}

func smokeBindings(root string) []smokeBinding {
	bindings, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "*--*.json"))
	var out []smokeBinding
	for _, file := range bindings {
		data, _ := os.ReadFile(file)
		var r smokeBinding
		if json.Unmarshal(data, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func workflowIDs(root, parentID string) map[string]bool {
	ids := map[string]bool{parentID: true}
	// Waiting tasks have no local workspace yet.
	data, _ := os.ReadFile(filepath.Join(root, "children.json"))
	var children []string
	if json.Unmarshal(data, &children) == nil {
		for _, child := range children {
			ids[child] = true
		}
	}
	for _, r := range smokeBindings(root) {
		if r.Thread != "" {
			ids[r.Thread] = true
		}
		if r.TaskID != "" {
			ids[r.TaskID] = true
		}
	}
	return ids
}

// approveMatchingBoardPrompts allows only the named synthetic Board workflow.
// Coding agents remain in ask mode. Decline unrelated commands, including
// when fx cannot show a complete command in its permission dialog.
func approveMatchingBoardPrompts(ctx context.Context, root, parent, work string) {
	for _, r := range smokeBindings(root) {
		if r.SessionID == "" {
			continue
		}
		var view struct {
			Windows []struct {
				ID     string `json:"window_id"`
				Layers []struct {
					Blocks []struct {
						ID string `json:"block_id"`
					} `json:"blocks"`
				} `json:"layers"`
			} `json:"windows"`
		}
		out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", r.SessionID, "--json").Output()
		if err != nil || json.Unmarshal(out, &view) != nil {
			continue
		}
		for _, window := range view.Windows {
			if window.ID != r.WindowID {
				continue
			}
			for _, layer := range window.Layers {
				for _, block := range layer.Blocks {
					screenBytes, err := exec.CommandContext(ctx, "rex", "capture", "-s", r.SessionID, "-b", block.ID, "--trim", "--unwrap").Output()
					if err != nil {
						continue
					}
					screen := string(screenBytes)
					if os.Getenv("REX_BOARD_SMOKE_AGENT") == "claude" {
						flat := strings.Join(strings.Fields(screen), "")
						if strings.Contains(flat, "Accessingworkspace:"+r.Path) && strings.HasPrefix(r.Path, root+"/") && strings.Contains(screen, "Yes, I trust this folder") {
							key := "\r"
							if strings.Contains(screen, "❯ No, exit") {
								if !strings.Contains(screen, filepath.Join(root, "repo")) {
									continue
								}
								key = "\x1b[B\r"
							}
							_ = exec.CommandContext(ctx, "rex", "send", "-s", r.SessionID, "-b", block.ID, "--", key).Run()
						}
						continue
					}
					_, dialog, ok := strings.Cut(screen, "Permission needed · Choose one")
					if !ok || !strings.Contains(dialog, "❯ 1. Yes") || !strings.Contains(dialog, "$ # shell.run profile=") {
						continue
					}
					_, after, ok := strings.Cut(dialog, "$ # shell.run profile=")
					if !ok {
						continue
					}
					_, after, ok = strings.Cut(after, "\n")
					if !ok {
						continue
					}
					shown, _, _ := strings.Cut(after, "❯ 1. Yes")
					cmd := fxPendingCommand(root, r.Path, shown)
					key := "3\r"
					if cmd != "" && smokeCommand(cmd, r, workflowIDs(root, parent), parent, work) {
						key = "1\r"
					}
					_ = exec.CommandContext(ctx, "rex", "send", "-s", r.SessionID, "-b", block.ID, "--", key).Run()
				}
			}
		}
	}
}

// fx 0.0.20 wraps commands in Rex. Match the actual pending invocation
// against both the temporary session log and the visible permission dialog.
func fxPendingCommand(root, dir, shown string) string {
	logs, _ := filepath.Glob(filepath.Join(fx.Sessions(filepath.Join(root, "fx")), "*", "log.jsonl"))
	for _, log := range logs {
		data, err := os.ReadFile(log)
		if err != nil {
			continue
		}
		lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
		var session struct{ Kind, Workspace, Role string }
		if json.Unmarshal(lines[0], &session) != nil || session.Kind != "session_created" || session.Role != "root" || session.Workspace != dir {
			continue
		}
		for i := len(lines) - 1; i > 0; i-- {
			var item struct {
				Type string
				Kind string
				Data struct {
					Tool string `json:"tool_name"`
					Args string `json:"arguments_json"`
				}
			}
			if json.Unmarshal(lines[i], &item) != nil || item.Kind == "turn_committed" || item.Type == "tool_result" {
				break
			}
			if item.Type != "tool_running" || item.Data.Tool != "shell" {
				continue
			}
			var args struct{ Action, Command, CWD string }
			if json.Unmarshal([]byte(item.Data.Args), &args) == nil && strings.Join(strings.Fields(shown), "") == strings.Join(strings.Fields(args.Command), "") && args.Action == "run" && (args.CWD == "" || args.CWD == dir) {
				return args.Command
			}
		}
	}
	return ""
}

var smokeGitShow = regexp.MustCompile(`^git show --stat( --format=fuller)? (HEAD|[0-9a-f]{40})( --format=fuller)?$`)

// Accept a single literal command. Never approve a transcript substring,
// shell expansion, redirects, or additional commands on the same line.
func smokeCommand(cmd string, r smokeBinding, ids map[string]bool, parent, work string) bool {
	if strings.ContainsAny(cmd, "\r\n$`") {
		return false
	}
	if r.TaskID != "" && work != "" {
		if smokeGitShow.MatchString(cmd) {
			return true
		}
		switch cmd {
		case "git log", "git log -1 --stat", "git show --stat HEAD", "git diff HEAD^ HEAD", "git diff-tree --no-commit-id -r HEAD", "git status", "git status --short", "git branch --show-current", "git rev-parse HEAD", "git log -1", "git log -1 --oneline", "git log -1 --format=%H", "git log -1 --format=%s", "git log -1 --format='%H %s'", "git log --oneline -1":
			return true
		case "git commit --allow-empty -m 'workflow evidence: implementation'", "git commit --allow-empty -m \"workflow evidence: implementation\"":
			return r.SourceBranch == ""
		}
	}
	switch cmd {
	case "vercel board whoami --json", "vercel board tasks create --help", "vercel board reply --help", "vercel board tasks complete --help", "vercel board read --help":
		return true
	}
	args := agents.Words(cmd)
	if len(args) < 4 || args[0] != "vercel" || args[1] != "board" {
		return false
	}
	// No mixed quotes or partial words. Unquote only literal arguments.
	for i, arg := range args {
		if len(arg) >= 2 && (arg[0] == '\'' || arg[0] == '"') && arg[len(arg)-1] == arg[0] {
			q := arg[0]
			arg = arg[1 : len(arg)-1]
			if q == '"' {
				arg = strings.ReplaceAll(arg, `\"`, " ")
			}
			if strings.IndexByte(arg, q) >= 0 || strings.Contains(arg, `\`) {
				return false
			}
		} else if strings.ContainsAny(arg, "'\";&|<>\\*?[](){}!#~") {
			return false
		}
		args[i] = arg
	}
	if args[len(args)-1] == "--json" {
		args = args[:len(args)-1]
	}
	if n := len(args); n >= 5 && args[n-2] == "--as" && args[n-1] == r.Profile {
		args = args[:n-2]
	}
	if args[2] == "read" {
		return len(args) == 4 && ids[args[3]]
	}
	if args[2] == "reply" {
		return len(args) == 5 && args[3] == r.Thread && !strings.HasPrefix(args[4], "-")
	}
	if args[2] != "tasks" || len(args) < 6 {
		return false
	}
	if args[3] == "complete" {
		return len(args) == 6 && args[4] == r.TaskID && !strings.HasPrefix(args[5], "-")
	}
	if args[3] != "create" || r.TaskID != "" || work == "" {
		return false
	}
	isChild := args[4] == work
	hasParent, source, needs := false, "", ""
	assigned := ""
	switch args[4] {
	case parent:
		return false
	case work:
		if strings.HasPrefix(args[5], "-") {
			return false
		}
		args = args[6:]
	default:
		return false
	}
	for len(args) >= 2 {
		switch args[0] {
		case "--for":
			if !isChild || assigned != "" || (args[1] != "rex/impl" && args[1] != "rex/review") {
				return false
			}
			assigned = args[1]
		case "--needs":
			needs = args[1]
			if !ids[args[1]] {
				return false
			}
		case "--label":
			key, value, ok := strings.Cut(args[1], "=")
			if !ok {
				return false
			}
			switch key {
			case "parent":
				hasParent = true
				if value != parent {
					return false
				}
			case "source_task":
				source = value
				if !ids[value] {
					return false
				}
			case "repo":
				// The synthetic worker channel is already pinned to its repo.
				return false
			default:
				return false
			}
		default:
			return false
		}
		args = args[2:]
	}
	return len(args) == 0 && ((!isChild && needs != "") || (isChild && assigned != "" && hasParent && source == needs))
}

func smokeAgent(t *testing.T, root, parent, work string) string {
	t.Helper()
	model := os.Getenv("REX_BOARD_SMOKE_MODEL")
	if model != "" && !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./_-]*$`).MatchString(model) {
		t.Fatal("invalid smoke model")
	}
	var name, config string
	switch os.Getenv("REX_BOARD_SMOKE_AGENT") {
	case "", "fx":
		name = "fx"
		// Mirror the two installed skills in the isolated fx home. Use the
		// candidate Rex guide even when the installed copy is older.
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		for name, src := range map[string]string{
			"board":     filepath.Join(home, ".agents", "skills", "board"),
			"rex-board": filepath.Join("..", "skills", "rex-board"),
		} {
			if err := os.CopyFS(filepath.Join(root, "fx", "skills", name), os.DirFS(src)); err != nil {
				t.Fatal(err)
			}
		}
		if model == "" {
			model = "deepseek/deepseek-v4.1-flash"
		}
		start := "fx --model " + model + " --effort low --ask"
		config = fmt.Sprintf("fx | %[1]s | %[1]s session resume {id} | %[1]s session resume last |\n", start)
	case "claude":
		name = "Claude Code"
		if model == "" {
			model = "haiku"
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		hook := fmt.Sprintf("REX_SMOKE_ROOT=%s REX_SMOKE_PARENT=%s REX_SMOKE_WORK=%s %s -test.run=^TestSmokePermissionHook$", agents.Quote(root), agents.Quote(parent), agents.Quote(work), agents.Quote(exe))
		settings := filepath.Join(root, "settings.json")
		data, _ := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Bash", "hooks": []any{map[string]string{"type": "command", "command": hook}}}}}})
		if err := os.WriteFile(settings, data, 0600); err != nil {
			t.Fatal(err)
		}
		start := "claude --model " + model + " --effort low --restricted --strict-mcp-config --tools Bash --permission-mode manual --settings " + settings
		config = fmt.Sprintf("Claude Code | %[1]s | %[1]s --resume {id} | %[1]s --continue | -r\n", start)
	default:
		t.Fatal("unknown smoke agent")
	}
	if err := os.WriteFile(filepath.Join(root, "agents.conf"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

// Claude invokes this test binary as a permission hook in the new workspace.
func TestSmokePermissionHook(t *testing.T) {
	root := os.Getenv("REX_SMOKE_ROOT")
	if root == "" {
		t.Skip("only invoked by a live smoke agent")
	}
	var input struct {
		CWD  string `json:"cwd"`
		Tool struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	decision := "deny"
	parent, work := os.Getenv("REX_SMOKE_PARENT"), os.Getenv("REX_SMOKE_WORK")
	if work != "" {
		data, _ := os.ReadFile(filepath.Join(root, "parent"))
		parent = string(data)
	}
	if json.NewDecoder(os.Stdin).Decode(&input) == nil && parent != "" {
		for _, r := range smokeBindings(root) {
			if r.Status == "active" && r.Profile == os.Getenv("BOARD_PROFILE") && filepath.Clean(input.CWD) == r.Path && smokeCommand(input.Tool.Command, r, workflowIDs(root, parent), parent, work) {
				decision = "allow"
			}
		}
	}
	if f, err := os.OpenFile(filepath.Join(root, "permissions.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
		fmt.Fprintf(f, "%s %s %q\n", decision, input.CWD, input.Tool.Command)
		f.Close()
	}
	fmt.Printf(`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"%s","permissionDecisionReason":"Use one literal smoke command at a time. No pipes, redirects, command substitutions, or additional flags. Use vercel board read ID --json, vercel board whoami --json, git log -1, git show --stat HEAD, git rev-parse HEAD or git branch --show-current."}}`, decision)
	os.Exit(0)
}

func stopSmokeWatcher(t *testing.T, watch *exec.Cmd, root string) {
	t.Helper()
	_ = watch.Process.Signal(syscall.SIGTERM)
	_ = watch.Wait()
	for _, r := range smokeBindings(root) {
		if r.SessionID == "" || r.Status != "active" {
			continue
		}
		closeSmokeWindow(t, r)
	}
}

// Close only this test's own window if the session has other tabs.
func closeSmokeWindow(t *testing.T, r smokeBinding) {
	t.Helper()
	out, err := exec.Command("rex", "window", "ls", "-s", r.SessionID, "--json").Output()
	var view struct {
		Windows []struct {
			ID string `json:"window_id"`
		}
	}
	if err != nil || json.Unmarshal(out, &view) != nil {
		t.Errorf("cannot verify test window %s", r.WindowID)
		return
	}
	for _, win := range view.Windows {
		if win.ID != r.WindowID {
			continue
		}
		args := []string{"window", "close", "-s", r.SessionID, r.WindowID}
		if len(view.Windows) == 1 {
			args = []string{"kill", r.SessionID}
		}
		if err := exec.Command("rex", args...).Run(); err != nil {
			t.Errorf("close smoke window: %v", err)
		}
	}
}

func waitForBinding(ctx context.Context, root, id, status string) smokeBinding {
	deadline := time.Now().Add(30 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		for _, r := range smokeBindings(root) {
			if r.Thread == id && r.Status == status {
				return r
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return smokeBinding{}
}

func TestOnlySyntheticSmokeCommands(t *testing.T) {
	r := smokeBinding{Thread: "msg_root", Profile: "lead-1"}
	ids := map[string]bool{"msg_root": true, "msg_impl": true}
	for cmd, want := range map[string]bool{
		"vercel board read msg_root --json":             true,
		"vercel board read msg_other --json":            false,
		"vercel board reply msg_root 'test; literal'":   true,
		"vercel board reply msg_root 'test'; echo more": false,
		"vercel board reply msg_root $(echo bad)":       false,
		"vercel board reply msg_root --file":            false,
		"vercel board tasks create work 'Review' --for rex/review --label parent=msg_root --label source_task=msg_impl --needs msg_impl --json": true,
		"vercel board tasks create work 'Review' --for rex/review --label parent=msg_root --label source_task=msg_impl":                         false,
		"vercel board tasks create work-other 'Review' --label parent=msg_root":                                                                 false,
		"vercel board tasks complete msg_impl 'ok'":                                                                                             false,
		"git commit --allow-empty -m 'workflow evidence: implementation'":                                                                       false,
	} {
		if got := smokeCommand(cmd, r, ids, "msg_root", "work"); got != want {
			t.Errorf("approval %q = %v", cmd, got)
		}
	}
}
