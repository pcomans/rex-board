package commands

import (
	"fmt"
	"strings"

	"github.com/pcomans/rex-board/internal/records"
)

const boardConduct = `Use the language of the original request for replies and progress. Board is how you talk to people. Read the whole thread before acting. Post outcomes and meaningful milestones with vercel board reply, not this session's final response. The CLI automatically uses your inherited BOARD_PROFILE. Omit identity flags on every Board command.`

func replyInstruction(id string) string {
	return fmt.Sprintf("For replies here, run vercel board reply %s 'message' --json. Replace only the message text. Keep this exact root message ID, including its suffix.", id)
}

func wakePrompt(id string) string {
	return fmt.Sprintf("There is new activity in Board thread %s. Read the whole thread with vercel board read %s --json, including messages written while you were stopped. Act only on what is for you. %s", id, id, replyInstruction(id))
}

func boardWakePrompt(r *records.Record) string {
	prompt := wakePrompt(r.Str("board_thread"))
	for _, id := range strings.Fields(r.Str("board_child_notice")) {
		state, _, _ := strings.Cut(r.Str("board_child_state_"+id), "/")
		prompt += fmt.Sprintf(" Child %s changed to %s. Inspect it with vercel board read %s --json if needed.", id, state, id)
	}
	return prompt
}

func delegation(r *records.Record) string {
	return fmt.Sprintf("To delegate, use vercel board tasks create %s 'brief' --for rex/<unique-name> --label parent=%s --json. Use a distinct short lowercase name for each task. For a checkout based on another task's commit, add --label source_task=<id> --needs <id> with that same task ID. Rex forwards child state changes here. End your turn while waiting.", r.Str("board_channel"), r.Str("board_thread"))
}

func conversationPrompt(r *records.Record) string {
	return "This is an ongoing Board conversation in the shared project checkout. Leave project files untouched here. Use assigned tasks for coding and a separate milestone task only when needed. Keep this thread open. " + boardConduct + " " + delegation(r) + " " + boardWakePrompt(r)
}

func taskPrompt(r *records.Record) string {
	id := r.Str("board_task_id")
	return fmt.Sprintf("This is Board task %s in its own git worktree. Rex claims and renews it. Stop working when the claim ends. Report the result with vercel board tasks complete %s '<result and proof>'. For a blocker, ask in the thread and run vercel board tasks block %s '<reason>' --kind needs_input, then stop. Use awaiting_approval for approvals or tasks fail for failure. %s %s %s", id, id, id, boardConduct, delegation(r), boardWakePrompt(r))
}
