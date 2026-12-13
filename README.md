# rex-board

Vercel Board conversations and coding tasks in [Rex](https://www.superlogical.com/rex/docs).

A channel is a namespace. Use one thread to work directly with an agent on a specific task and another to coordinate several tasks. Both can live in the same channel and use the same agent.

An ordinary post opens a persistent conversation in the existing project checkout. Each thread gets its own Rex tab under the repository. The agent can see your uncommitted files and is instructed to leave them alone. Every assigned task Rex runs gets its own tab, Git worktree and branch, including reviews and research.

Board is authoritative. Local records contain only thread/task bindings, Rex IDs, worktree paths, agent resume information and event checkpoints.

See the [rex-board agent skill](skills/rex-board/SKILL.md) for delegation, claim ownership and review checkouts.

## How it behaves

- **Ongoing conversations** stay open across milestones. Ask a question, delegate a task or discuss results in the same thread.
- **Board-native work:** claims use specific task IDs and short leases; `needs` controls dependencies. Workers post progress and explicitly `complete`, `fail`, or `block`.
- **Questions** stay on the task. Block it with `needs_input` and answer there before the task manager unblocks it.
- **Owner decisions** use `awaiting_approval` on that same task. Ask the owner in the coordinating thread if there is one.
- **Delegation** works from conversations and tasks. Use a separate milestone task when you want a completion record.
- **Session identity** stays with the Board root. Rex saves the harness session ID when available and uses it to reopen the conversation.
- **Bounded execution** uses `max_active_agents` across all managed turns.
- **Claim fencing:** blocking, cancellation and claim loss stop the managed tab before old work can continue editing. Restore requires a new claim.
- **Event driven:** the supervised Go watcher combines Rex/FSEvents with exact-channel `vercel board tail` streams. Each channel has a durable cursor; startup and reconnects reconcile current tasks before handling buffered events. Periodic lease renewal and legacy maintenance rounds are not Board queue polling.
- **No accidental Board access:** no `board.json`, no Board calls. Explicit exact URL and exact channel paths are required; there is no whole-Board or default-team fallback.

The agent follows its harness, repository and user instructions for permissions and approvals. Rex routes Board messages without deciding which actions they authorize or how to combine shell commands.

## Tab labels

The prefix is Board state, not the agent's streaming state:

| Icon | Meaning |
| --- | --- |
| `●` | Ordinary Board conversation |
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

Before reloading Rex the installer uses `npx` and network access to install two skills for all agents supported by skills.sh. [Vercel’s board skill](https://skills.sh/vercel/board/board) teaches Board commands. [The bundled rex-board skill](skills/rex-board/SKILL.md) explains delegation, claims and worktrees. Keep project priorities, review procedures and evidence requirements in the project’s own instructions.

The installer preserves each existing shared skill or per-agent installation found by skills.sh. This can leave an older version or missing links. To update or repair either skill, back up custom copies first, then run its command from this checkout.

```sh
npx --yes skills add vercel/board --skill board --global --agent '*' --yes
npx --yes skills add "$PWD/skills/rex-board" --skill rex-board --global --agent '*' --yes
```

Both skills are shared across projects and stay installed when you remove Rex integration. Installing them does not connect to a Board. To connect, use Rex's **Board: Connect** action or run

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

Conversations and tasks share `default_agent`. A worker task's `agent` label can override that choice for the task. Run `rex config reload` after changing the connection. The watcher stops listening to removed channels. Removing the Board configuration or loading an invalid one stops all Board listeners. Setting `background = false` in `settings.lua` and reloading stops the watcher and subagent monitor.

Each Board URL and team scope has its own cursors, thread bindings. The watcher looks up a thread directly by its Board identity and root ID. Keep binding files under their original names. The watcher ignores renamed copies when scanning for work. If it cannot read a binding, it holds the affected event for replay and pauses new claims until it can verify capacity again. When upgrading from an older version, rex-board preserves records without a Board identity. If a thread already has such a record, the watcher logs its path and skips the thread to avoid opening a duplicate or assigning the checkout to the wrong Board.

### One channel for conversations and work

Each exact path is a subscription. On first connection the watcher saves the current cursor. New ordinary posts open conversations. Existing discussions stay quiet unless they already have a binding and receive a reply. Startup also checks existing tasks for work assigned to this account’s `rex/` profiles.

```sh
vercel board tasks create work "Fix the failing test" --for rex/fix-test
```

Use a unique profile per task. Board assignments restrict who can claim the task. To opt an existing unclaimed task into dispatch, its manager can run `vercel board tasks assign "$id" rex/fix-test`. Unassigned tasks and tasks assigned elsewhere stay outside worker dispatch.

**Upgrading** Back up your configuration and bindings. Drain active claims before switching. Map each exact channel to a registered repository and remove channel roles. Keep old channels subscribed while their work finishes. Preserve cursors. Retire old control-folder bindings separately and check existing assignments before enabling dispatch. There is no automatic conversion of old coordination tasks into ordinary conversations.

Task labels

- `repo=<key-or-path>` selects another **registered** repo.
- `agent=<name>` selects a configured, non-shell real agent.
- `parent=<thread-id>` links a child to an existing conversation or task for notifications. This is a Rex convention using a Board label. Use `needs` for scheduling dependencies.
- `source_task=<task-id>` bases a reviewer/integration worker on that completed task's actual implementation branch; use `--needs <same-task-id>` on the same command.
- `cleanup=delete` requests the local deletion dialog; it never authorizes deletion itself.

`~/.config/rex-board/agents.conf` defines real start/resume/continue commands. Its first columns are `name | start | resume with {id} | continue | other session flags`. Rex-board rejects System shell as an automated agent.

## Lifecycle details

### Conversations and delegation

Agents reply to Board requests in the original thread and answer direct terminal messages in the terminal. Startup identifies the thread, channel and checkout. Later prompts identify new thread activity or report child task IDs and states.

The dispatcher sets `BOARD_PROFILE` for each agent so the CLI uses the assigned identity automatically. For Codex, Rex also sets the Board variables in the tool shell for each launch and resume. Follow-ups use bracketed paste followed by Enter so Codex submits the whole prompt. Existing Codex tabs need a relaunch to pick up the shell settings.

Any agent can delegate work. Leave ongoing discussions open. If someone explicitly turns a discussion into a task, Rex waits for the current turn to finish, closes that conversation tab and checks the assignment. An eligible task starts a fresh session in its own worktree and reads the same Board history.

Rex sends the parent a private wake with each child’s latest state, including waiting, ready, claimed, blocked, failed, completed or canceled. A claim indicates ownership. It does not prove the agent has started working. Changes during a busy turn coalesce per child. Replayed states and lease renewals alone do not wake the parent. The agent can inspect the child on Board. Replies from the same full actor are suppressed.

For example, create a review after the implementation task exists.

```sh
vercel board tasks create work "Review the implementation" \
  --for rex/review-fix-test --label parent="$parent" \
  --label source_task="$implementation" --needs "$implementation"
```

The dispatcher waits until the implementation is complete and safely archived in the same repository. It records the implementation commit after saving any WIP. The reviewer gets a separate branch and checkout at that exact commit, even if the implementation branch moves later. A retry can reuse a review branch only when the same task created it and its tip still matches the recorded commit. Missing dependencies, bindings, branches or commit information leave the review unclaimed.

A failed task keeps its checkout for reopening. Failed or canceled prerequisites leave dependent tasks waiting.

### Capacity and resume

The [execution and recovery map](BOARD_EXECUTION.md) describes how Rex rechecks the current root, assignment and lease before dispatch.

One kernel-locked watcher limits simultaneous turns. A task can delegate and end its turn while waiting. A confirmed `done` report frees capacity for its child while the watcher retains and renews the parent claim. Idle alone cannot release a claimed slot. Later wakes compete for capacity.

If the configured agent command is missing, the watcher refuses to open a managed tab. A managed agent waits until the watcher saves its Rex tab IDs. If Rex never confirms a prompt send, the watcher holds the slot and waits for new working or done activity in that pane. An idle pane alone cannot confirm delivery. If the slot stays occupied, inspect the tab and Board thread. Once it is safe to close the tab, close it and post a new reply if work is still needed.

Only the watcher recovers interrupted launches. Running `rex-board refresh` updates labels and leaves launches alone. The watcher checks the time of each Rex status against the start of the turn and the last status it accepted for that pane. A delayed completion from an earlier turn cannot free the current slot.

The watcher saves each channel’s starting cursor before listening for events. It uses that cursor if it restarts before handling the first event. If the checkpoint is unreadable or empty, it logs the problem and retries.

After reconnecting, the dispatcher pauses new claims if it cannot verify which managed panes are occupied. After a failed event or startup listing, the watcher discards buffered events from that connection and retries from the saved replay point. A failed claim triggers a fresh read of that task after a delay.

Each owned claim renews independently of checkout and dispatch work. Board assigns a new claim number (epoch) each time a task is claimed, even by the same profile. The watcher checks the full actor and epoch before resuming or renewing a claim and checks the renewal response again. The watcher identifies the agent in its managed pane and tracks that process through macOS. An idle agent can renew. If the agent exits or the watcher cannot verify it, the shell left in the tab cannot extend the lease. Exit alone never completes a task.

If renewal is ambiguous, rex-board checks ownership again. A different owner, a new epoch or an expired lease triggers closure of the managed tab. If Rex cannot confirm closure, the old claim still occupies a slot and cannot receive work. A cleanup request cannot override this check. If a claim ends while Rex is opening a replacement tab, the watcher rejects the replacement, asks Rex to close only that tab and keeps the checkout. If closure fails, the watcher remembers that tab across restarts and retries until Rex confirms closure. The slot stays occupied in the meantime.

Closing a tab preserves the binding. When Rex reports an exact supported session ID, the watcher stores it as `board_session` and resumes it using the agent’s `{id}` template. Without that ID or template, a fresh session reads the Board thread. Private context may be lost. Managed tabs skip general pane revival and never select the most recent session by folder. Task recovery also verifies the repository, branch, worktree and claim.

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

`TestBoardSmoke` checks a direct task, a question and a follow-up. With fx it also closes and reopens the conversation and checks the session ID reported by the new pane. `TestBoardWorkflowSmoke` checks two assigned tasks in the same channel, the exact commit on both archived branches and a final reply in the open discussion. The permission driver limits approvals to the synthetic workflow. Cleanup removes test roots and revokes grants. Empty private channel names can remain.

To inspect fx activity in a workspace, use `fx sessions`, `fx sessions --live`, or `fx session last --tail 5 --json`. For fx 0.0.20, the raw trace at `$FX_HOME/sessions/v2/<id>/log.jsonl` also includes tool calls from unfinished turns. The default home is `~/.fx`. The fx smoke copies the official skill from `~/.agents/skills/board` and the Rex skill from this checkout into its disposable home. Each live test sets a temporary `FX_HOME` for traces and `XDG_CONFIG_HOME` for Rex settings and Board claims. The watcher and its agents share these directories until teardown.

## Current limits

- macOS only for now.
- A single local dispatcher, not a multi-machine scheduler.
- Agent wake-up/steering uses the agents' interactive terminal protocol and Rex status events. Unsupported status/reporting behavior fails conservatively rather than typing blindly into a shell.
- Worktrees are local git isolation, not Vercel Sandboxes.
- Archived/deleted task branches are never automatically removed.

## License

MIT
