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

## Keep one Lead for an ongoing conversation

When the user asks the current Lead to pick up more work, keep that Lead and the original conversation. A separate intake thread can start another Lead. Leave imported tasks marked `role=backlog` in place and read their original discussion and dependencies for context. Remove that label only when the user wants a separate Lead.

Check for existing workers before dispatch. For each new piece, create children on the configured worker channel with `role=worker`, the current conversation's root ID as `parent`, and the current Lead's full handle as `lead`. Include the source ticket and relevant decisions in the brief. Preserve existing dependencies when adding children. Keep independent review tied to its exact source commit. A study that can use a reviewed branch can start from that commit without waiting for a merge.

If extra Leads already exist, verify their thread and window IDs, claims and children. Prevent redispatch before closing only the requested windows. Reuse existing worker tasks, update ownership and dependencies, and verify the result. A closed window can still hold a lease. Report queued work as queued until execution is confirmed.

## Hand off the result

Answer questions in place. For implementation, keep the original thread as parent. Create children with `parent` and `lead` labels, then promote the original thread with its dependencies. On an existing task, `tasks needs` replaces the whole list. Preserve unrelated prerequisites.

For review, pair `--label source_task=IMPLEMENTATION_ID` with `--needs IMPLEMENTATION_ID`. The dependency controls **when** review can start. The label selects **which commit** Rex checks out. A ready reviewer may still be waiting for Rex to archive the implementation worktree.

Each agent completes its own child with evidence under its inherited Board profile. The last dependency makes the parent ready. The Lead verifies the integrated result and closes the parent. A failed review leaves the goal open.

## When the agent cannot read Board

The watcher and the agent run in different environments. A healthy watcher can deliver a thread ID while the agent cannot read it. Check the assigned tab with `rex capture`. Try `vercel board read THREAD_ID --json` there with the inherited profile. A connector may use a different identity. Its 403 says nothing about the CLI credential.

If the CLI reports an unreachable API, check sandbox network access before changing credentials. When the owner wants Codex auto mode, use `codex --approve-for-me`, `codex resume --approve-for-me {id}` and `codex resume --approve-for-me --last` in the corresponding agent command fields. This keeps the workspace sandbox and routes permission requests to automatic review. A reviewer setting alone cannot enable requests that the launch policy forbids.

A successful read proves visibility. If the launch environment is in doubt, compare the profile from `vercel board whoami --json` inside the agent with the Rex binding. A null profile can mean writes would appear under the user’s name. Stop before writing and restore the inherited `BOARD_PROFILE`. Changing team scope does not restore the agent identity.

After a configuration change, reload Rex and verify the agent actually read the thread. Existing conversations retain their agent when the default changes. On resume, a prompt visible in the composer may still be waiting for Enter.

## When progress stops

- Check the exact route in `rex-board status` and confirm the channel exists. The Lead works in a control folder, so verify it can find the project's instructions.
- The same profile can reclaim a task under a new epoch. Before a push, verify the original actor, epoch and expiry after slow reads. If the push response is ambiguous, check remote ancestry before retrying.
