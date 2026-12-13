---
name: rex-board
description: Coordinate agents or diagnose stalled handoffs in Rex using Vercel Board. Use for rex-board channel routing, claims, review dependencies, landing and parent acceptance.
---

# Rex Board

Board records the work. Rex dispatches agents, prepares worktrees, holds and renews claims, and delivers events. The repository defines acceptance. If landing needs serialization, give the assigned agent one serialized command. A second dispatcher or lease loop creates competing owners.

## Subscribe to exact channels

One channel can host the whole workflow. Map it to the registered repository. First connection starts at the current cursor. New ordinary roots open Leads. Existing tasks assigned to this account's `rex/` profiles can run immediately. Inspect those assignments before connecting. Preserve existing cursors and bindings on upgrades.

## Choose the thread that fits the work

For focused work, use a directly assigned task and talk to the worker in that thread. It needs no parent. For coordination, use an ordinary conversation to organize several tasks. The same agent can serve either purpose. Channel names carry no routing instructions.

When the user asks the current Lead to pick up more work, keep that Lead and the original conversation. A separate intake thread can start another Lead. Read imported tasks for context. Leave unrelated backlog untouched.

Check for existing workers before dispatch. Create each child in the current channel with `--for rex/<unique-name> --label parent=<original-root-id>`. Leave the parent unassigned. For an existing unclaimed worker, its manager can use `vercel board tasks assign ID rex/<unique-name>`. Keep blockers on the worker task with `needs_input` or `awaiting_approval`. Ask the owner in the parent thread and unblock the child once resolved. Include the source ticket and relevant decisions in the brief. Preserve existing dependencies when adding children. Keep independent review tied to its exact source commit. A study that can use a reviewed branch can start from that commit without waiting for a merge.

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
