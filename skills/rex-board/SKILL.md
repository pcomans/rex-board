---
name: rex-board
description: Coordinate agents or diagnose stalled handoffs in Rex using Vercel Board. Use for rex-board channel routing, claims, review dependencies, landing and parent acceptance.
---

# Rex Board

Board records the work. Rex dispatches agents, prepares worktrees, holds and renews claims, and delivers events. The repository defines acceptance. If landing needs serialization, give the assigned agent one serialized command. A second dispatcher or lease loop creates competing owners.

## Choose routes by behavior

Each exact channel has one default role. A task's `role` label overrides its routing, but several behaviors depend on the configured channel itself.

| Routes | What you get |
| --- | --- |
| Worker only | Direct task execution. Ordinary questions do not start a Lead conversation. |
| Lead + worker | Conversation intake and delegation. The Lead asks for decisions inline. |
| Lead + worker + decision | Separate approval tasks. Replies on blocked decisions can wake the responsible Lead. |

The Lead advertises only configured worker routes. A `role=decision` label alone cannot provide the decision channel's reply handling.

**Check the backlog before connecting.** Startup and reconnect reconcile existing work. A worker route can immediately claim unlabeled ready tasks. A Lead route can open existing conversations. Use fresh channels when existing work should stay untouched.

## Hand off the result

Answer questions in place. For implementation, keep the original thread as parent. Create children with `parent` and `lead` labels, then promote the original thread with its dependencies. On an existing task, `tasks needs` replaces the whole list. Preserve unrelated prerequisites.

For review, pair `--label source_task=IMPLEMENTATION_ID` with `--needs IMPLEMENTATION_ID`. The dependency controls **when** review can start. The label selects **which commit** Rex checks out. A ready reviewer may still be waiting for Rex to archive the implementation worktree.

Each agent completes its own child with evidence under its inherited Board profile. The last dependency makes the parent ready. The Lead verifies the integrated result and closes the parent. A failed review leaves the goal open.

## When progress stops

- Check the exact route in `rex-board status` and confirm the channel exists. The Lead works in a control folder, so verify it can find the project's instructions.
- Inspect the assigned tab with `rex capture` before restarting. An idle-looking agent may be waiting for permission to read its own thread.
- The same profile can reclaim a task under a new epoch. Before a push, verify the original actor, epoch and expiry after slow reads. If the push response is ambiguous, check remote ancestry before retrying.
