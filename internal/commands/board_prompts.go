package commands

import (
	"fmt"
	"strings"

	"github.com/pcomans/rex-board/internal/records"
)

const boardConduct = "Use the board and rex-board skills. Reply to Board messages in their thread and direct terminal messages here."

func childUpdates(r *records.Record) string {
	var updates []string
	for _, id := range strings.Fields(r.Str("board_child_notice")) {
		state, _, _ := strings.Cut(r.Str("board_child_state_"+id), "/")
		updates = append(updates, fmt.Sprintf("Child task %s is now %s.", id, state))
	}
	return strings.Join(updates, " ")
}

func boardWakePrompt(r *records.Record) string {
	updates := childUpdates(r)
	// A resumed agent must also catch up on replies written while offline.
	if updates != "" && !r.Has("board_notice_id") && r.Str("board_need_prompt") != "true" {
		return updates
	}
	return strings.TrimSpace(fmt.Sprintf("New activity in Board thread %s. Read the whole thread and act if needed. %s", r.Str("board_thread"), updates))
}

func conversationPrompt(r *records.Record) string {
	return strings.TrimSpace(fmt.Sprintf("%s Read the whole thread %s in %s. Leave this shared checkout untouched. Delegate changes to assigned tasks. %s",
		boardConduct, r.Str("board_thread"), r.Str("board_channel"), childUpdates(r)))
}

func taskPrompt(r *records.Record) string {
	return strings.TrimSpace(fmt.Sprintf("%s Read the whole thread for task %s in %s. Work in this dedicated Git worktree. Rex claims and renews the task. Complete, block or fail it yourself. Stop work when the claim ends. %s",
		boardConduct, r.Str("board_task_id"), r.Str("board_channel"), childUpdates(r)))
}
