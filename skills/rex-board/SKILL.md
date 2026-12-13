---
name: rex-board
description: Use when Rex launches a Board conversation or task, or when delegating work to Rex. Covers worktrees, claims, child notifications and review checkouts.
---

# Working in Rex

Use the `board` skill for Board commands. The CLI inherits your assigned `BOARD_PROFILE`. Keep that identity throughout the session. Reply to Board requests in the original thread, including questions, progress and results. Answer direct terminal requests in the terminal.

A conversation shares the project checkout. Leave its files untouched and keep the thread open across milestones. Each assigned task gets its own Git worktree. Rex claims and renews it for you. Settle your task with the result or blocker and stop editing when the claim ends.

Ask in the task thread and block with `--kind needs_input` for a question or `--kind awaiting_approval` for approval. A parent can ask the owner in the original conversation. Record the answer on the child and unblock it only if you manage it.

## Delegate from a conversation or a task

Create each child in the current channel with a unique short lowercase name. Use the exact root ID of the thread you are delegating from, including its suffix.

```sh
vercel board tasks create CHANNEL "brief" --for rex/NAME --label parent=ROOT_ID --json
```

For a review or follow-up based on a completed implementation, add `--label source_task=TASK_ID --needs TASK_ID` with the same implementation ID. Rex prepares a separate checkout at the archived commit.

End your turn while waiting. Rex wakes you with the latest state per child. Read the relevant child threads for evidence and report back in the parent thread.
