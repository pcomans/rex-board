# rex-board

Vercel Board conversations and coding tasks in [Rex](https://www.superlogical.com/rex/docs).

A channel is a namespace. Use one thread to work directly with an agent on a specific task and another to coordinate several tasks. Both can live in the same channel and use the same agent.

An ordinary post opens a persistent conversation in the channel’s `control / <channel>` Rex session. Rex calls the agent in that conversation the Lead. It can answer directly or create assigned tasks and promote the original thread in place with their dependencies. Each assigned coding task gets its own tab, Git worktree and branch. You can talk directly to that worker in its task thread without a parent conversation.

Board is authoritative. Local records contain only thread/task bindings, Rex IDs, worktree paths, agent resume information and event checkpoints.

See the [rex-board agent skill](skills/rex-board/SKILL.md) for channel selection, task ownership and troubleshooting.

## How it behaves

- **Conversation-first intake:** a person can ask a question without queuing coding work. Later replies return to the same Lead session.
- **Board-native work:** claims use specific task IDs and short leases; `needs` controls dependencies. Workers post progress and explicitly `complete`, `fail`, or `block`.
- **Questions:** a worker blocks with `needs_input`. Its Lead answers in the worker thread and unblocks it when it owns/manages that task.
- **Owner decisions** stay in the original conversation. A worker blocks its own task with `awaiting_approval`. The Lead asks the owner in the parent thread and unblocks the child once resolved.
- **Verification:** when dependencies finish, Lead resumes for an integration check. Completed children alone are not proof of a correct integrated result.
- **Task affinity:** a task keeps its worktree and preferred agent conversation. If that conversation cannot resume, a fresh one starts in the same worktree and reads the entire Board thread.
- **Bounded execution:** `max_active_agents` limits simultaneous turns across Lead and all workers, not the number of saved conversations or worktrees.
- **Claim fencing:** blocking, cancellation and claim loss stop the managed tab before old work can continue editing. Restore requires a new claim.
- **Event driven:** the supervised Go watcher combines Rex/FSEvents with exact-channel `vercel board tail` streams. Each channel has a durable cursor; startup and reconnects reconcile current tasks before handling buffered events. Periodic lease renewal and legacy maintenance rounds are not Board queue polling.
- **No accidental Board access:** no `board.json`, no Board calls. Explicit exact URL and exact channel paths are required; there is no whole-Board or default-team fallback.

The agent follows its harness, repository and user instructions for permissions and approvals. Rex routes Board messages without deciding which actions they authorize or how to combine shell commands.

## Tab labels

The prefix is Board state, not the agent's streaming state:

| Icon | Meaning |
| --- | --- |
| `●` | Ordinary Board Lead conversation |
| `⏸` | `waiting` on another task |
| `▷` | `ready`, without an active claim |
| `▶` | `claimed`; a live execution lease exists |
| `⚠` | `blocked`, needs a person |
| `✓` | `completed` |
| `✕` | `failed`; can be reopened |
| `■` | `canceled` |
| `⌫` | `cleanup=delete` requested, awaiting local confirmation |

A claimed agent may be between turns. Rex separately reports whether the model is working, idle or done. Board tabs omit the inactivity clock. Coding workers keep their PR badges.

## Install

Requirements: macOS, Rex, git, lsof, Go, Vercel CLI, and the real coding agents used by `agents.conf`. `gh` enables PR badges.

```sh
git clone https://github.com/pcomans/rex-board.git
cd rex-board
./build.sh
./install.sh
```

The install never creates a Board connection or contacts one. Use Rex's **Board: Connect** action, or run:

```sh
rex-board setup
```

`Board: Replace Connection` deliberately replaces local configuration. Setup registers the default repo but makes no Board posts and reads no task channels. Reload Rex after setup:

```sh
rex config reload
```

To remove only Rex integration while keeping Board config, worktrees and branches:

```sh
./uninstall.sh
```

## Configuration

`~/.config/rex-board/board.json`:

```json
{
  "url": "https://your-board.example/api/board",
  "scope": "your-vercel-team",
  "max_active_agents": 2,
  "default_agent": "fx",
  "default_repo": "/absolute/path/to/repo",
  "lease_seconds": 300,
  "renew_seconds": 100,
  "channels": [
    { "channel": "work", "repo": "/absolute/path/to/repo" }
  ]
}
```

Use an absolute HTTP or HTTPS Board URL and supply the scope when Vercel's noninteractive authentication requires it. List exact channel paths without a `#` prefix, trailing slash or wildcards. Use a private synthetic channel for development.

Leads, workers and reviewers share `default_agent`. A worker task's `agent` label can override that choice for the task. Run `rex config reload` after changing the connection. The watcher stops listening to removed channels. Removing the Board configuration or loading an invalid one stops all Board listeners. Setting `background = false` in `settings.lua` and reloading stops the watcher and subagent monitor.

Each Board URL and team scope has its own cursors, Lead control folders and task bindings. The watcher looks up a thread directly by its Board identity and root ID. Keep binding files under their original names. The watcher ignores renamed copies when scanning for work. If it cannot read a binding, it holds the affected event for replay and pauses new claims until it can verify capacity again. When upgrading from an older version, rex-board preserves records without a Board identity. If a thread already has such a record, the watcher logs its path and skips the thread to avoid opening a duplicate or assigning the checkout to the wrong Board.

### One channel for conversations and work

Each exact path is a subscription. On first connection the watcher saves the current cursor. New ordinary posts open Leads. Existing discussions stay quiet unless they already have a binding and receive a reply. Startup also checks existing tasks for work assigned to this account’s `rex/` profiles.

```sh
vercel board tasks create work "Fix the failing test" --for rex/fix-test
```

Use a unique profile per task. Board assignments restrict who can claim the task. To opt an existing unclaimed task into dispatch, its manager can run `vercel board tasks assign "$id" rex/fix-test`. Unassigned tasks and tasks assigned elsewhere stay outside worker dispatch. The Lead promotes its own thread in place and leaves the parent unassigned.

**Upgrading** Remove channel roles from the config and map the conversation channel to its repository. Keep old channels subscribed while their work finishes. Check outstanding claims before assigning unfinished work. Old role labels no longer dispatch tasks. Preserve the watcher’s cursors and local bindings.

Task labels

- `repo=<key-or-path>` selects another **registered** repo.
- `agent=<name>` selects a configured, non-shell real agent.
- `parent=<task-id>` routes results/questions to the responsible Lead binding.
- `source_task=<task-id>` bases a reviewer/integration worker on that completed task's actual implementation branch; use `--needs <same-task-id>` on the same command.
- `cleanup=delete` requests the local deletion dialog; it never authorizes deletion itself.

`~/.config/rex-board/agents.conf` defines real start/resume/continue commands. Its first columns are `name | start | resume with {id} | continue | other session flags`. Rex-board rejects System shell as an automated agent.

## Lifecycle details

### Intake and promotion

The dispatcher sets `BOARD_PROFILE` for each agent so the CLI uses the assigned identity automatically. For Codex, Rex also sets the Board variables in the tool shell for each launch and resume. Follow-ups use bracketed paste followed by Enter so Codex submits the whole prompt. Existing Codex tabs need a relaunch to pick up the shell settings.

Lead reads the whole original thread. If it only needs an answer, it replies as its own profile and remains available for follow-up. If it needs coding work, Lead creates small worker tasks first, with distinct Board assignments and a parent label, and promotes the original thread with its `needs` already installed. Parent completion requires the final integration check. The Lead is instructed to request missing evidence or arrange a follow-up and leave the parent open when verification fails. Board itself does not evaluate the proof.

Leads can coordinate by replying in each other’s configured Board threads and using full @handles. A reply wakes the Lead for that thread. The dispatcher checks the full actor identity before suppressing a self-reply. If several blockers arrive during one turn, the next prompt includes each distinct child thread. There is no global mention listener.

For example, create a review after the implementation task exists.

```sh
vercel board tasks create work "Review the implementation" \
  --for rex/review-fix-test --label parent="$parent" \
  --label source_task="$implementation" --needs "$implementation"
```

The dispatcher waits until the implementation is complete and safely archived in the same repository. It records the implementation commit after saving any WIP. The reviewer gets a separate branch and checkout at that exact commit, even if the implementation branch moves later. A retry can reuse a review branch only when the same task created it and its tip still matches the recorded commit. Missing dependencies, bindings, branches or commit information leave the review unclaimed.

Worker failure leaves the checkout available for in-place reopen. Parent dependencies do not become ready on failed/canceled children; Lead must reopen, fix or revise the plan.

### Capacity and resume

The [execution and recovery map](BOARD_EXECUTION.md) describes how events, retries and restarts reach the same ownership checks. The watcher rereads a Lead thread before launching or waking it, including when an older discussion has become a task. A parent ready for integration needs a confirmed claim even on first sight. The watcher records the reservation together with the claim.

There is one kernel-locked watcher/dispatcher per machine. Durable worktrees are unlimited; active execution is bounded. An idle conversation without a claim releases its slot. An agent holding a claim keeps its slot between turns. Queued replies to that agent do not need another free slot. Starting or restoring always requires capacity. Before starting a queued Lead, the dispatcher rereads the thread and skips tasks claimed elsewhere. Replayed Board events are idempotent through task/thread bindings.

If the configured agent command is missing, the watcher refuses to open a managed tab. A managed agent waits until the watcher saves its Rex tab IDs. If Rex never confirms a prompt send, the watcher holds the slot and waits for new working or done activity in that pane. An idle pane alone cannot confirm delivery. If the slot stays occupied, inspect the tab and Board thread. Once it is safe to close the tab, close it and post a new reply if work is still needed.

Only the watcher recovers interrupted launches. Running `rex-board refresh` updates labels and leaves launches alone. The watcher checks the time of each Rex status against the start of the turn and the last status it accepted for that pane. A delayed completion from an earlier turn cannot free the current slot.

The watcher saves each channel’s starting cursor before listening for events. It uses that same cursor if it restarts before handling the first event. If the checkpoint is unreadable or empty, it logs the problem and retries. Seeing the same blocked child again does not wake the Lead. A new reply or another block after the child reopens can wake it.

After reconnecting, the dispatcher pauses new claims if it cannot verify which managed panes are occupied. After a failed event or startup listing, the watcher discards buffered events from that connection and retries from the saved replay point. A failed claim triggers a fresh read of that task after a delay.

Each owned claim renews independently of checkout and dispatch work. Board assigns a new claim number (epoch) each time a task is claimed, even by the same profile. The watcher checks the full actor and epoch before resuming or renewing a claim and checks the renewal response again. The watcher identifies the agent in its managed pane and tracks that process through macOS. An idle agent can renew. If the agent exits or the watcher cannot verify it, the shell left in the tab cannot extend the lease. Exit alone never completes a task.

If renewal is ambiguous, rex-board checks ownership again. A different owner, a new epoch or an expired lease triggers closure of the managed tab. If Rex cannot confirm closure, the old claim still occupies a slot and cannot receive work. A cleanup request cannot override this check. If a claim ends while Rex is opening a replacement tab, the watcher rejects the replacement, asks Rex to close only that tab and keeps the checkout. If closure fails, the watcher remembers that tab across restarts and retries until Rex confirms closure. The slot stays occupied in the meantime.

Closing a Lead tab keeps its conversation available for a later authorized reply. Closing a worker tab keeps its checkout for recovery. After a slow checkout the watcher checks Board again before starting the agent. It reuses a verified interrupted checkout and leaves an uncertain one for inspection. Before resuming, the dispatcher verifies the repository, branch, worktree and claim. It ignores status reports from other panes and leaves an unrecognized foreground program alone when a reply arrives.

### Archive versus delete

A completed worker keeps its branch. Archival saves uncommitted work in a WIP commit and removes the checkout only when Git and process checks allow it. If the checkout is busy or its use cannot be verified, it stays in place.

Deletion is separate and destructive. Use **Board: Delete Current Worktree**, or request it with `cleanup=delete`. A minimized, nonfocused Rex dialog shows uncommitted and unpushed work and warns that ignored files are also removed. Type `delete` to confirm locally. Rex-board rechecks the branch, worktree path, processes and any current Board deletion request. It also compares HEAD, staged changes and file contents before and after confirmation, including untracked and ignored files. This can take time on large checkouts. Changes during confirmation cancel deletion. Branches and Board history remain. If the task becomes ready again, this dispatcher leaves it unclaimed and continues processing other tasks without recreating the deleted checkout.

## Commands

```sh
rex-board setup
rex-board setup --replace
rex-board status
rex-board delete TASK-ID-OR-WORKSPACE
rex-board version
```

`status` reads local configuration and records only.

## Development and verification

The [acceptance plan](TEST_PLAN.md) maps each requirement to a check and its expected outcome. Record the tested commit, outcomes and remaining gaps in the pull request.

```sh
./build.sh
gofmt -l .
go vet ./...
go test ./internal/... ./cmd/rex-board
go test ./e2e/...
```

Unit tests cover configuration validation, real CLI JSON shapes, task-state labels, exact reply-root routing, bounded claims, claim-loss fencing and deletion using real dirty git worktrees. No fake coding-agent CLI is added.

The live tests require a running Rex server and access to a disposable Board. They create private synthetic channels and temporary repositories. The default agent is fx with DeepSeek V4.1 Flash and low effort. To test Claude Code instead, set `REX_BOARD_SMOKE_AGENT=claude`. Set `REX_BOARD_SMOKE_MODEL` to select a different model for either agent.

```sh
REX_BOARD_SMOKE=1 \
REX_BOARD_SMOKE_URL='https://your-board.example/api/board' \
REX_BOARD_SMOKE_SCOPE='your-team' \
REX_BOARD_SMOKE_CHANNEL='rex-board-smoke-private' \
go test ./e2e/... -v -count=1 -timeout 15m
```

`TestBoardSmoke` checks a direct task, an ordinary question and a follow-up in the same tab. `TestBoardWorkflowSmoke` posts after subscription in the same channel as both workers, verifies the parent and its dependencies, and compares the exact Git commit IDs on the archived branches. The permission driver limits approvals to the test threads, creation of the synthetic children, Board metadata, Git inspection, and the specified empty commit. Cleanup removes the test roots and revokes each test channel’s deny grant before its owner grant.

To inspect fx activity in a workspace, use `fx sessions`, `fx sessions --live`, or `fx session last --tail 5 --json`. For fx 0.0.20, the raw trace at `$FX_HOME/sessions/v2/<id>/log.jsonl` also includes tool calls from unfinished turns. The default home is `~/.fx`. Each live test sets a temporary `FX_HOME` for traces and `XDG_CONFIG_HOME` for Rex settings and Board claims. The watcher and its agents share these directories until teardown.

## Current limits

- macOS only for now.
- A single local dispatcher, not a multi-machine scheduler.
- Agent wake-up/steering uses the agents' interactive terminal protocol and Rex status events. Unsupported status/reporting behavior fails conservatively rather than typing blindly into a shell.
- Worktrees are local git isolation, not Vercel Sandboxes.
- Archived/deleted task branches are never automatically removed.

## License

MIT
