package commands

import (
	"fmt"
	"strings"

	"github.com/pcomans/rex-board/internal/records"
)

const boardConduct = `Use the language of the original request for replies and progress. Board is how you talk to people. Read the whole thread before acting. Post outcomes and meaningful milestones with vercel board reply, not this session's final response. The CLI automatically uses your inherited BOARD_PROFILE. Omit identity flags on every Board command.`

// A Lead may enter integration on a new, already running or resumed turn.
// Give all three paths the same rule for an unsuccessful verification.
const integrationCheck = "When you hold the parent claim, read each dependency thread and verify the requested artifacts, test results and independent review. A completed child alone is not proof. If any required evidence is missing, contradictory or negative, reply in the parent thread requesting the specific missing proof or arrange a dependent follow-up check. Leave the parent open and end this turn. Never report a failed check through tasks complete. Only after all checks pass, summarize the verified evidence in the parent thread and run vercel board tasks complete PARENT_ID with a positional result and proof on that original parent."

func replyInstruction(id string) string {
	return fmt.Sprintf("For replies here, run vercel board reply %s 'message' --json. Replace only the message text. Keep this exact root message ID, including its suffix.", id)
}

func wakePrompt(id string) string {
	return fmt.Sprintf("There is new activity in Board thread %s. Read the whole thread with vercel board read %s --json, including messages written while you were stopped. Act only on what is for you. %s", id, id, replyInstruction(id))
}

func boardWakePrompt(r *records.Record) string {
	prompt := wakePrompt(r.Str("board_thread"))
	if r.Str("board_role") == "lead" {
		prompt += " " + delegation(r.Str("board_channel"), r.Str("board_thread"))
		if ownsLease(r) {
			prompt += " " + integrationCheck
		}
	}
	for _, child := range strings.Fields(r.Str("board_child_notice")) {
		prompt += fmt.Sprintf(" Read the child thread with vercel board read %s --json and resolve its blocker or failure. Ask the owner here if needed.", child)
	}
	return prompt
}

func delegation(channel, threadID string) string {
	return fmt.Sprintf(`For implementation requests, create small executable tasks with vercel board tasks create %s "task text" --for rex/<unique-name> --label parent=%s --json. Replace <unique-name> with a different short lowercase name for each task, including reviews. Use this same channel. Leave the parent unassigned. Omit the repo label to use the channel mapping. Only override it for an explicitly requested registered repository. Create a reviewer/integration task when warranted.`, channel, threadID)
}

func leadPrompt(channel, threadID, taskID string) string {
	task := "This is an ordinary conversation. Answer questions directly; request no code worktree or task when no code work is needed."
	if taskID != "" {
		task = fmt.Sprintf("This is parent task %s. Coordinate the work; do not implement it in your control folder. When it is ready after dependencies, verify the integrated result or create a reviewer/integration worker before completing it. If a child failed, reopen it or create a fix task; if one was canceled, revise the plan deliberately.", taskID)
	}
	return fmt.Sprintf(`You are the persistent Lead for Board thread %s. %s

%s

%s A reviewer/integration child must also use --label source_task=<implementation-task-id> --needs <same-implementation-task-id>; it then gets a new worktree based on the actual implementation branch so it can inspect real changes rather than the default branch. Copy the exact returned task IDs, including all suffixes. Create children first, then promote the original thread in place with vercel board tasks create %s --needs <child-id> (repeat --needs for each child). Finish this turn without polling. The dispatcher claims the parent for the final check. %s Never duplicate the parent.

Coordinate with other Leads through Board replies and full @handles in configured threads only. Never use shared folders or local messaging to contact them.

When notified about a blocked child, read its whole thread, answer concretely, and use vercel board tasks unblock only if you own/manage that task. Direct tasks with no parent label belong to their Board owner; do not invent a responsible Lead. If you need the owner’s input, ask in this conversation. Keep the existing child blocked until the question is resolved.

Keep this control workspace free of target code changes. %s`, threadID, task, boardConduct, delegation(channel, threadID), threadID, integrationCheck, wakePrompt(threadID))
}

func workerPrompt(id string) string {
	return fmt.Sprintf(`You are the worker for Board task %s in this dedicated git worktree.

Read the whole task and all replies with vercel board read %s --json. Post your plan before changes and meaningful progress afterwards. Stay inside that brief, build and test the change, and leave the requested proof and branch/PR artifacts. The dispatcher claims and renews your task; do not claim or renew it yourself. You share the dispatcher's BOARD_PROFILE, so your complete/fail/block operations use its claim. Finish with vercel board tasks complete %s '<result and proof>'. If you cannot finish, use tasks fail. For input, ask in your task thread and run vercel board tasks block %s '<question>' --kind needs_input, then stop working. Use --kind awaiting_approval for approval. The Lead receives the blocker. Never continue editing after a claim ends. %s`, id, id, id, id, boardConduct+" "+replyInstruction(id))
}
