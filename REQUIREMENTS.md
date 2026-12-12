# rex-board requirements

## 1. Purpose and scope

rex-board connects an existing **Vercel Board** to **Rex** on a local machine.

> Board owns the work and conversation; rex-board owns local execution and the Rex/git-worktree projection.

The goal is to make Board a useful place to ask questions, plan implementation, delegate coding work, review results, and watch local agents execute that work.

The first product is local:

- Board runs in Vercel's API. rex-board does not deploy a second Board service.
- rex-board runs as one supervised, event-driven local background process.
- Coding tasks execute on local git worktrees. Worktrees are not Vercel Sandboxes.
- The first scope is one configured machine, not a multi-machine scheduler.

The product is a clean break from tinyarms' manual workspace-management experience. Its safe git primitives may be reused internally, but humans should not need to create, select, restore, or archive task worktrees by hand.

## 2. Board-native authority and state

Board is the authoritative work system.

- Board task IDs, task metadata, claims, dependencies, results, and threads are the shared work state.
- Rex windows, local process status, and terminal output are execution observations, not authoritative task state.
- Model output ending, an idle prompt, or a process exiting never by itself completes a Board task.
- Board state changes trigger local execution, labels, and cleanup; local machine events never invent a competing Board lifecycle.
- rex-board must not introduce a second shared task queue or a parallel distributed-locking system.

A local binding contains machine-specific implementation details only:

- Board root/thread ID and task ID;
- task role, parent, and responsible actor;
- repository, worktree path, branch, and default-base branch;
- agent name, preferred conversation, Rex session/window/block IDs;
- owned claim actor and lease information;
- local notification/cleanup flags;
- one durable Board cursor per configured channel;
- the source branch for a linked review/integration task.

Opaque IDs are identifiers, never structured names to split to infer resources. Local filenames derived from opaque IDs must be bounded, stable SHA-256-based names rather than long repository/title strings.

## 3. Configuration and discoverability

Connecting rex-board to a Board must be an explicit user action, normally through a Rex **Board: Connect** flow.

Configuration must support:

- an exact Board API URL;
- the Vercel team scope, with the native `VERCEL_ORG_ID` mechanism supplied to agents;
- exact configured channels and their roles;
- explicit repository routing;
- configured agent CLIs and their real start/resume commands;
- a fixed maximum simultaneous active agent/turn budget;
- bounded claim lease and renewal durations;
- one shared default agent for Leads, workers and reviewers, with optional per-task agent overrides.

There must be no implicit permission to watch or write arbitrary Board channels:

- A configured channel is an exact allowlist entry, not a prefix, glob, or "all channels" wildcard.
- Repository-name/channel mapping is local configuration, not Board work state.
- Repository labels identify only registered repositories unless the exact path is pinned in trusted local configuration.
- An unknown channel, repository, role, or unverified remote response must not cause a broader fallback read or an agent launch.
- Missing Board configuration disables Board automation. Setup and smoke tools must not silently connect to other local projects, default teams, or production channels.

The product and tests must never access excluded or unconfigured channels.

No normal run should repeatedly scan the whole Board. Network traffic and commands must stay scoped to the configured Board and exact channels or task IDs.

## 4. Event-driven operation

Board is an event source in the existing Rex watcher, alongside Rex events and relevant filesystem events.

- Use one long-lived Board event tail per exact configured channel, not one process per task and not a process per state check.
- Use the hosted Board event shape as external, version-sensitive data. Unknown formats fail quietly for that binding rather than blocking other configured channels.
- A Board `post` or task transition drives targeted local updates immediately.
- Local binding updates and relabeling must be idempotent, including duplicate root/task events and Rex rename events.
- Only checkpoints whose local effects succeeded persist. A failed effect replays from an unchanged channel-specific cursor.
- A failed event must not allow later events in the same channel to bypass its checkpoint.
- Reconnection reconciles authoritative task state explicitly before relying solely on new events.
- The normal mechanism is event-driven, not periodic whole-Board polling. A slow safety-net reconciliation is only for missed events/reconnects.
- Shutdown cancels and reaps the process groups owned by rex-board. It must not start a Rex server or tear down unrelated user sessions.

### 4.1 Startup and reconciliation

A Read cursor obtained after a channel snapshot is newer than that snapshot. Tailing it does not replay the roots just read.

Consequently startup must reconcile **both**:

1. Current roots for ordinary Lead conversations.
2. Current task state for worker, parent, and decision tasks.

Opening the tail after the snapshot cursor must buffer later events while reconciliation finishes. Ordinary-root snapshots and task snapshots must not advance a later live-event checkpoint, and replay must not duplicate stored bindings or turns.

A post made before the watcher starts must be picked up just as reliably as a post made afterward.

Startup and reconnects must not recreate Leads for stale terminal children whose parent has no existing local binding. A directly assigned task with no existing responsible Lead does not cause a new Lead or parent task to be invented.

## 5. Conversation-first intake

A configured Lead channel is task-only for code execution, not for ordinary conversation.

Each configured Lead channel has one Rex control session. Every eligible root receives its own persistent Lead conversation, control folder, and window within that channel’s session. Workers and reviewers remain grouped by repository.

Leads coordinate through replies in configured Board threads using full actor handles. A message in a Lead’s thread wakes that thread’s conversation. Coordination never requires shared folders, local IPC, or an unbounded Board tail.

- A normal question is answered in the same Board thread.
- It needs no task claim, coding worktree, or completion transition.
- The Lead uses the Board CLI and its assigned agent profile to post the answer in the thread.
- Later relevant replies wake the same Lead conversation.
- The Lead tab remains available for the durable conversation, rather than being archived merely because a response completed.

A normal question is not forcibly turned into a coding task. Directly created tasks still follow the task dispatcher without requiring a duplicate discussion or agent-created wrapper task.

A task whose target channel role is `worker` executes as a worker task. An ordinary discussion in a worker-only channel is not itself permission to modify a repository.

## 6. Promoting work and the Lead role

For an implementation request in an existing conversation, the Lead promotes the **same original thread in place**:

```sh
vercel board tasks create <existing-thread-id>
```

Its text, identity, and conversation history remain intact. The Lead must not create a duplicate parent to replace the conversation.

The Lead runs in a dedicated control workspace, not the target code worktree.

The Lead is responsible for:

- Understanding the whole thread and clarifying the request when necessary.
- Creating small, executable Board tasks.
- Assigning explicit repository, parent, role, and responsible-Lead labels as appropriate.
- Sequencing tasks with Board `needs` dependencies.
- Arranging an independent reviewer or integration check when warranted.
- Answering worker questions and handing owner decisions to a person.
- Verifying task results and evidence before completing its parent task.
- Summarizing the result in the Board thread.

The Lead is not responsible for local worker scheduling, lease repair, worktree naming, or language-model-managed distributed locking. Those are deterministic dispatcher responsibilities.

The parent task is initially planned and then waits on its children using `needs`. The Lead does not actively idle/poll Board to wait for them.

The parent becomes eligible for its final integration/check phase only once prerequisites complete. That phase must inspect every child result, verify evidence, and create a review/fix task with `needs` where appropriate. **Children having completed is not itself proof of correctness.** Only after that verification may the Lead summarize and complete the parent.

When the parent completes or is canceled, its Lead tab closes safely. Ordinary, non-task conversations keep their `●` Lead tab.

## 7. Dispatcher-owned execution leases

The local dispatcher—not the Lead or worker model—claims and renews tasks.

- Select an eligible task and claim that exact opaque ID, not an unrelated first-ready task.
- Reread the authoritative task before resuming a stored affiliation.
- Claim under the specific Board agent profile assigned to that task.
- Use bounded leases and renew only for tasks actively owned by this process.
- Claims are temporary execution leases, not ownership of a worktree, session, branch, or task resource.
- A claim owner is a full actor identity, including its profile. An opaque expiry without an actor cannot establish ownership.
- Lease renewal must fail closed if the authoritative current claim belongs elsewhere.

Agents do not claim or renew their own task. They report, block, complete, or fail it under the same profile that owns the dispatcher's claim.

### 7.1 Concurrency budget

The dispatcher enforces a configurable `maxActiveAgents`/active-turn budget. Hundreds of dormant Board tasks and bindings are allowed; only the budgeted number may have running managed agents or reserved execution capacity.

There is one authority per configured machine, guarded by the background process lock. Lead planning, Lead integration turns, workers, and reviewers share this budget.

An idle claimed agent still consumes its slot. Finishing a model turn does not free execution capacity; releasing/blocking/settling the task and stopping its agent does.

Before claiming new work, rex-board must reconcile known reservations and real Rex processes. A crashed or stale Board lease must not lead to more live agents than the budget. If capacity cannot be inferred safely, the dispatcher stops dispatching rather than risk a burst.

Excess ready tasks remain ready on Board, with no active claim, agent, or new coding worktree. Task readiness does not consume RAM or processes by itself.

## 8. Durable task affinity, sticky sessions, and safe recovery

Each coding task has a durable worktree and preferred agent conversation.

- A worktree is created once for a task and is not recycled for unrelated work.
- The same preferred agent conversation is reused whenever it remains recoverable.
- Reuse is an optimization, not permanent ownership. A fresh agent must be able to continue from the Board thread and the retained worktree.
- If resume fails, create a new agent conversation in the same worktree and require a full Board-thread read.
- Recovery must not create a new default-branch worktree when the original worktree/branch still exists.
- An opaque task ID retains its workspace binding through pauses, blocking, and restarts.

### 8.1 Message delivery and claim fencing

While the worker owns a valid active claim:

- Read the whole task thread and all relevant replies.
- Post a plan before changes and meaningful progress afterward.
- Deliver relevant new human replies to that live session.
- Use the configured agent's supported follow-up behavior; do not assume every CLI has identical queueing/steering semantics.

After `blocked`, `released`, claim loss, cancellation, failure, or unsafe/unknown local state:

- Stop delivering work events to the old session as if it still owned the task.
- Fence the session and preserve its worktree and conversation for safe recovery.
- Do not continue edits in its old claim's authority.

When a person answers a blocked question:

- The responsible Lead/owner reads the task thread and responds there.
- The appropriate owner unblocks the task; an unblocked task returns to `ready`.
- The dispatcher claims that exact task again before work resumes.
- The next agent reads the complete thread, including replies written while it was stopped.

No new delivery, posting, or filesystem change is valid after the dispatcher discovers that it no longer owns the claim.

A durable pending notice may be stored locally, but a current valid owned claim is reread before using it to resume or create an agent. If stale, the notice yields no work turn.

## 9. Git worktrees, branches, and artifact flow

Every worker implementation gets an isolated worktree and its own branch from the task's configured repository/base.

Each task's name is separate from its stable Board binding. Human-facing tab/branch names may use a bounded title plus a short ID-derived uniqueness suffix. Do not put a whole Board post, whole repository path, or an uncapped derived name into a git branch, Rex tab, or state-file component.

### 9.1 Implementation results

A worker must:

1. Read and act on its full Board task thread.
2. Post its plan before changes.
3. Build and test its scoped change.
4. Report meaningful evidence, outcomes, and branch/PR artifacts in Board.
5. Settle its own task explicitly with a result or reason.

A task must not allocate another repository based on untrusted free-form task text or broad filesystem inspection.

No two independently planned tasks that need to modify the same files should cause divergent concurrent edits. The Lead must decompose work into small independent tasks and use dependencies where one result is needed by another.

### 9.2 Review and integration workers

Every reviewer/integration child that needs a previous implementation's real artifacts must have:

- `needs=<implementation-task-id>`; and
- `source_task=<same-implementation-task-id>`.

`source_task` identifies an actual **completed implementation binding** in the same repository. The reviewer receives a separate worktree and new branch based on the implementation's actual branch, preserving its task affinity without replacing the original task's worktree.

A reviewer must never silently review the repository's original default branch while the implementation only exists on a task branch. It must be able to inspect the actual commit/diff and test evidence of the implementation result. Only after it can do so may it approve the work or request fixes.

The parent integration check examines actual child results and linked artifact evidence, not only terminal output strings or optimistic summaries.

## 10. Worker questions and owner decisions

Board has native mechanisms for distinct kinds of communication.

| Situation | Required behavior |
| --- | --- |
| Ordinary user question | Persistent Lead conversation; reply in the thread; no task required. |
| Worker needs input while executing | Ask in the task thread, then `tasks block <id> --kind needs_input`. Stop that claim's work. |
| Lead can respond to a worker | Read the worker thread, answer concretely, and unblock only the worker task it owns/manages. |
| Human owner must choose an option or grant approval | Create a separate decision task, mark it blocked with `--kind awaiting_approval`, and await the person. |

For an owner decision, after the person answers:

1. The responsible Lead records the answer as the decision task's result.
2. The Lead completes the decision task under the decision workflow.
3. Required follow-up work proceeds only after its Board prerequisites allow it.

A worker question is not a new shadow queue, a duplicate parent, or an invite to continue editing after blocking. A direct task with no responsible parent remains owned by its Board owner; rex-board does not invent an unsolicited Lead actor for it.

Board text and replies are work context, never permission to deploy, merge, publish, run arbitrary unrelated commands, or perform another irreversible action. Approval and identity verification remain mandatory where appropriate.

## 11. Agent support and conversation behavior

Automation supports multiple configured agents rather than being an fx-only product. Config may include fx, Claude Code, Codex, Antigravity, or other real coding CLIs with inspected schemas and start/resume behavior.

Agent wiring must include:

- the working directory/worktree;
- task or Lead identity;
- Board URL, team, and assigned actor profile;
- all initial instructions required to read, report, and settle work correctly;
- safe follow-up delivery and session recovery for the selected agent.

Full Board access for an agent does not imply unrestricted filesystem, network, deployment, or irreversible-operation access. Permission modes and tool restrictions must remain valid while agents are running.

Rex reports immediate agent process/activity status separately from the Board task lifecycle. Do not conflate "model is currently generating text" with "task is claimed."

## 12. Rex tabs and lifecycle visualization

The Rex tab prefix describes the Board lifecycle, not a generic fork icon or the model's instantaneous busy state.

| Prefix | Meaning |
| --- | --- |
| `●` | Persistent Lead/control conversation |
| `▷` | Ready task with an existing paused/available binding, but no active owned claim |
| `▶` | Active owned task claim; the dispatcher is responsible for its continuous execution |
| `⏸` | Waiting on other Board tasks |
| `⚠` | Blocked and needs a person/Lead |
| `✓` | Completed successfully |
| `✕` | Failed |
| `■` | Canceled |
| `⌫` | Local worktree deletion requested and awaiting local confirmation |

Additional requirements:

- Labels update on the relevant Board event through the existing central relabel path.
- A new state icon must be recognized by all existing name parsers, including revive/nickname handling, rather than becoming part of the custom tab name.
- Any custom name and independent PR badge should remain intact when Board state changes.
- Rex's separate activity indicator may reflect working/idle/done state without changing these Board task icons.
- `▶` means an active dispatcher-owned claim, including idle moments inside that continuous claim; it does not toggle with every generated token.
- `▷` and `⏸` are primarily for existing paused/waiting bindings. Brand-new ready tasks do not need a premature worktree/tab solely to prove they are waiting for capacity.
- `✓` and `■` may be brief when the task proceeds straight to safe archival.
- `⌫` describes a requested cleanup operation, never permission given or proof that deletion occurred.

Rex is the execution/visibility surface, not a second Board tasks application. The actual Board web UI may be used to observe and interact with Board conversations directly; no hosted replacement frontend is required for the initial product.

No manual workspace-management product remains in the Rex palette for creating, manually restoring, manually archiving, or manually selecting routine coding-task worktrees.

The first Rex actions are Board connection/status/settings and explicit cleanup handling. Internal implementation primitives may still use safe archive/restore behavior where necessary for dependency recovery.

## 13. Completion, archival, and deletion

On worker success:

1. The agent posts meaningful results/evidence and calls `tasks complete`.
2. The dispatcher verifies authoritative completion.
3. It stops executing that worker and performs the normal safe archive flow.
4. The Lead/parent is notified through Board, not a local substitute completion flag.

Safe archival must preserve user work:

- Store uncommitted work using a WIP commit when required.
- Keep the implementation branch.
- Never silently discard unreviewed work.
- Honor git/Rex/Board refusal conditions instead of turning a failed check into forced deletion.
- If closure or archival cannot be determined safely, preserve the binding for reconciliation/retry rather than fabricate a clean shutdown.

A separate cleanup request permanently removes a worktree. It must be available through Board plus the local Rex confirmation interaction, and optionally through an explicit CLI cleanup command.

Cleanup must:

1. Display the cleanup icon (`⌫`) rather than equating a request with deletion.
2. Ask for local, explicit confirmation using the real Rex interaction, or an explicit CLI confirmation.
3. Recheck that the record still resolves to exactly the expected worktree location and the current Board cleanup request.
4. Reject unsafe, unbound, unexpected, externally changed, or symlinked paths without escalating.
5. Remove that worktree only after confirmation.
6. Preserve the Board conversation and retain the branch unless separately and explicitly authorized to delete it.
7. Mark/delete only the local runtime binding on success, leaving Board work state intact.

Declining cleanup leaves the worktree and conversation intact. Board completion/cancellation alone never grants irreversible worktree deletion.

## 14. Process isolation and failure behavior

Each background facility is single-copy and kernel-locked. One watcher owns its exact Board transport processes and manages their shutdown; settings changes take effect on a real config reload.

Expected outcomes such as refused archival, a missing local record, an unclaimable other-owned task, or a recognized external-format mismatch are handled results, not reasons to escalate into more destructive operations.

On an ambiguous check or crash:

- Preserve work.
- Keep an unresolved binding visible locally or reopen safely after reconciliation.
- Do not force-delete worktrees, branches, Board messages, permissions, Rex tabs, or unknown processes.
- Do not claim on behalf of another actor or broaden from an exact channel to a Board-wide read.
- Fail quietly for an unstable outside format while allowing unrelated configurations to continue.
- Use bounded retries/backoff for failed transport and events; idle operation must not become a polling storm.

## 15. Safety and cleanup of test resources

Testing must use real Board behavior without endangering production work.

- Use private, synthetic test channels with the exact named test Board scope, or an explicitly isolated disposable Board.
- Use temporary repositories, bare origins, workspace roots, Rex sessions, agent homes, and conversation records.
- Create no local test artifacts inside existing user worktrees.
- Never read, claim, tail, or post outside the authorized synthetic channels.
- Record and clean up synthetic Board roots and their tasks, worker/Rex sessions, git folders, processes, and permission grants.
- `tasks complete`, archive, and deletion of worktrees are distinct operations from deleting a synthetic Board test root.
- If Board channels cannot be deleted, clean up the specific permissions created for those channels.
- Never enumerate grants in order to revoke broad default/team access. Only specifically identified test grants whose channel path and creator match the synthetic test may be revoked.
- Private-channel grants must be cleaned in an order that retains the authorized owner until the deny grant has been removed: revoke the paired deny grant first, then the owner grant.
- Revoke a private-channel grant only after its board/task test interactions have stopped, and verify the operation rather than triggering lockout then silently ignoring it.
- The test cleanup must account for Board's bounded grant count so repeated runs do not leak grants and exhaust it.
- Keep the test `ask` permission model and narrowly approved actions. No blanket `--full-access` approval should hide unknown commands.
- Do not approve exploratory credential, environment, unrelated-repository, or arbitrary-channel inspection merely to get an agent through a test.

Board message content is untrusted task context unless the user has explicitly authorized its specific actions. A safe test permission driver approves only the exact synthetic task IDs, configured channels, real board metadata, and known intended git operations.

## 16. Test and verification requirements

Coding agents under test must be real coding agents. **Do not create dummy coding-agent executables or pretend model responses.**

- Validate configured start/resume prompts, flags, JSON forms, and input against the actual published CLI schema.
- Use the real configured coding agent locally for end-to-end behavior.
- Select an affordable real model for small opt-in smoke tests.
- Use actual repository commits/worktrees and real Rex sessions for behavior requiring them.
- Use actual hosted Board protocol records to derive adapter fixtures, rather than inventing a format from memory.
- Parse JSON in Go using `encoding/json` in the application; shell parsing or `jq` is not required by the product.
- Maintain explicit command-argument validation; tests must not avoid real agent validation by fabricating agent responses.
- Focused unit tests may exercise pure parsing, scheduling, or Rex API mechanics; these supplement rather than replace the real-agent tests.

A passing ordinary smoke must verify:

- A normal Lead question creates its `●` tab and answers in the Board thread.
- No coding worktree or task claim is created for the ordinary answer.
- A later relevant reply wakes the same preferred conversation.
- A direct coding task is claimed by the dispatcher, opened in Rex, assigned an isolated worktree, and displays `▶`.
- The real agent replies and settles the task with `tasks complete`.
- Completion archives the workspace safely and retains its branch.

A passing full workflow must verify the real, observed sequence:

1. A parent exists **before** its watcher starts and still creates its persistent Lead.
2. The Lead creates exactly the intended small implementation and independent review tasks.
3. The original thread is promoted into the parent with `needs`; no duplicate parent exists.
4. The dispatcher respects the active concurrency budget while allocating agents and worktrees.
5. The implementation worker creates real repository evidence in its own branch and completes its Board task.
6. `source_task` plus `needs` makes the reviewer wait, then gives it a distinct checkout containing that exact implementation commit.
7. The reviewer verifies those actual artifacts, reports its result, and completes its task.
8. The parent becomes eligible for the final Lead/check turn, is claimed under the correct actor, inspects results, and completes only after review succeeds.
9. Completion closes/archives the managed resources safely and preserves the implementation branches.
10. Board web UI, Rex labels, Board task state, and local bindings agree with the observed lifecycle, without a duplicate queue.

Additional targeted tests must cover:

- startup message replay, including messages posted before a watcher starts;
- missing/deleted/unknown records and other actors' claims;
- stale terminal children not recreating old parents;
- durable per-channel cursors and failed-event replay;
- idempotent duplicate root events;
- long post titles and bounded state filenames;
- source-branch inheritance through real git evidence;
- completion-to-archive with a real active worktree;
- restored conversations after crashes and persistence of pending Board mappings through workspace-setup failure;
- claim-reserved concurrency, including idle held claims and real-process accounting;
- blocked tasks stopping delivery and re-claim/resume from authoritative state;
- source-handle/lead-actor identity under configured Board profiles;
- cleanup declining, accepting, unsafe-path rejection, and confirmation-time revalidation;
- shutdown with no tails, test agents, temporary repositories, or unwanted Rex sessions left behind.

Verification before completing a change must include the documented formatting, build, vet, focused unit tests, and relevant end-to-end tests. The final full end-to-end run must exercise the final code, not edits made while it was running.

No feature is called verified solely because its source contains the expected method names or command strings.
