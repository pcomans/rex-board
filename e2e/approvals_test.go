package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// approveSyntheticBoardCommands allows only Board operations against the root
// owned by this test. Other commands (including file edits, git, deployment,
// cleanup, or access to any other thread) remain unanswered in ask mode.
func approveSyntheticBoardCommands(ctx context.Context, root, taskID string) {
	bindings, _ := filepath.Glob(filepath.Join(root, "workspaces", ".rex-board", "*--*.json"))
	for _, binding := range bindings {
		data, _ := os.ReadFile(binding)
		var record struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(data, &record) != nil || record.SessionID == "" {
			continue
		}
		var view struct {
			Windows []struct {
				Layers []struct {
					Blocks []struct {
						ID string `json:"block_id"`
					} `json:"blocks"`
				} `json:"layers"`
			} `json:"windows"`
		}
		out, err := exec.CommandContext(ctx, "rex", "window", "ls", "-s", record.SessionID, "--json").Output()
		if err != nil || json.Unmarshal(out, &view) != nil {
			continue
		}
		for _, window := range view.Windows {
			for _, layer := range window.Layers {
				for _, block := range layer.Blocks {
					screenBytes, err := exec.CommandContext(ctx, "rex", "capture", "-s", record.SessionID, "-b", block.ID, "--trim", "--unwrap").Output()
					if err != nil {
						continue
					}
					screen := strings.Join(strings.Fields(string(screenBytes)), " ")
					allowed := strings.HasPrefix(taskID, "msg_") && strings.Contains(screen, "Permission needed") &&
						(strings.Contains(screen, "vercel board read "+taskID+" --json") ||
							strings.Contains(screen, "vercel board reply "+taskID) ||
							strings.Contains(screen, "vercel board tasks complete "+taskID))
					if allowed {
						_ = exec.CommandContext(ctx, "rex", "send", "-s", record.SessionID, "-b", block.ID, "--", "1\r").Run()
					}
				}
			}
		}
	}
}
