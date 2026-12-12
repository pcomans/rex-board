# rex-board

Vercel Board conversations and coding tasks in [Rex](https://www.superlogical.com/rex/docs).

A new intake thread gets a persistent Lead/control tab. For an ordinary question, Lead reads and replies in that Board thread; it does not create a task or worktree. When implementation is requested, Lead promotes the same thread with `vercel board tasks create <id>`, creates child tasks, and records dependencies on the parent. Coding workers each get a Rex tab, git worktree and branch.

Board is authoritative. Local records contain only thread/task bindings, Rex IDs, worktree paths, agent resume information and event checkpoints.

## How it behaves

- **Conversation-first intake:** a person can ask a question without queuing coding work. Later replies return to the same Lead session.
- **Board-native work:** claims use specific task IDs and short leases; `needs` controls dependencies. Workers post progress and explicitly `complete`, `fail`, or `block`.
- **Questions:** a worker blocks with `needs_input`. Its Lead answers in the worker thread and unblocks it when it owns/manages that task.
- **Owner decisions:** Lead creates a separate decision task and blocks it `awaiting_approval`; the answer becomes the recorded task result.
- **Verification:** when dependencies finish, Lead resumes for an integration check. Completed children alone are not proof of a correct integrated result.
- **Task affinity:** a task keeps its worktree and preferred agent conversation. If that conversation cannot resume, a fresh one starts in the same worktree and reads the entire Board thread.
- **Bounded execution:** `max_active_agents` limits simultaneous turns across Lead and all workers, not the number of saved conversations or worktrees.
- **Claim fencing:** blocking, cancellation and claim loss stop the managed tab before old work can continue editing. Restore requires a new claim.
- **Event driven:** the supervised Go watcher combines Rex/FSEvents with exact-channel `vercel board tail` streams. Each channel has a durable cursor; startup/reconnect reconciles current task state. Periodic lease renewal and legacy maintenance rounds are not Board queue polling.
- **No accidental Board access:** no `board.json`, no Board calls. Explicit exact URL and exact channel paths are required; there is no whole-Board or default-team fallback.

Board messages are context, not authorization for destructive actions. Approving a merge, deploy, publish or deletion still needs verified human intent.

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

A claimed agent may be between turns; Rex separately reports model working/idle/done states. PR badges remain on coding workers.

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
    { "channel": "intake", "role": "lead" },
    { "channel": "work", "role": "worker", "repo": "/absolute/path/to/repo" },
    { "channel": "decisions", "role": "decision" }
  ]
}
```

The URL identifies the Board. Scope is included when required by Vercel's noninteractive authentication. Channel paths are exact: no `#` prefix, trailing slash, subtree wildcard, or unlisted production channel. Use a private synthetic channel for development.

Task labels:

- `role=lead|worker|decision` overrides the channel's default role.
- `repo=<key-or-path>` selects another **registered** repo.
- `agent=<name>` selects a configured, non-shell real agent.
- `parent=<task-id>` routes results/questions to the responsible Lead binding.
- `lead=<full-board-handle>` records the responsible Lead actor for collaborators.
- `cleanup=delete` requests the local deletion dialog; it never authorizes deletion itself.

`~/.config/rex-board/agents.conf` defines real start/resume/continue commands. Its first columns are `name | start | resume with {id} | continue | other session flags`. Rex-board rejects System shell as an automated agent.

## Lifecycle details

### Intake and promotion

Lead reads the whole original thread. If it only needs an answer, it replies as its own profile and remains available for follow-up. If it needs coding work, Lead creates small worker tasks first, with routing/parent labels, and promotes the original thread with its `needs` already installed. Parent completion requires the final integration check.

Worker failure leaves the checkout available for in-place reopen. Parent dependencies do not become ready on failed/canceled children; Lead must reopen, fix or revise the plan.

### Capacity and resume

There is one kernel-locked watcher/dispatcher per machine. Durable worktrees are unlimited; active execution is bounded. Idle tabs consume no turn slot when their agent reports status. Starting or restoring always requires capacity. Replayed Board events are idempotent through task/thread bindings.

### Archive versus delete

A completed worker uses safe archival: uncommitted work becomes a WIP commit, the worktree is removed, its tab closes and its branch remains. Existing git-state/process refusals are honored.

Deletion is separate and destructive. Use **Board: Delete Current Worktree**, or request it with `cleanup=delete`. A minimized, nonfocused Rex dialog shows uncommitted/unpushed work and warns that ignored files are also removed. After a fresh process/git check, the local user types `delete`; only then is the checkout removed. Branches and Board history remain. Cancellation alone never triggers deletion.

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

```sh
./build.sh
gofmt -l .
go vet ./...
go test ./internal/... ./cmd/rex-board
```

Unit tests cover configuration validation, real CLI JSON shapes, task-state labels, exact reply-root routing, bounded claims, claim-loss fencing and deletion using real dirty git worktrees. No fake coding-agent CLI is added.

The live smoke path uses a private disposable Board channel, a temporary repo/session and a real affordable coding-agent model. It is opt-in and never points at a production channel. Coding agents run in normal `ask` mode; the local test driver approves only exact Board reads/replies/completion for its own synthetic thread, never arbitrary file edits or other commands:

```sh
REX_BOARD_SMOKE=1 \
REX_BOARD_SMOKE_URL='https://your-board.example/api/board' \
REX_BOARD_SMOKE_SCOPE='your-team' \
REX_BOARD_SMOKE_CHANNEL='rex-board-smoke-private' \
go test ./e2e/... -run TestBoardSmoke -v
```

Do not run live smoke against work or conversations you care about. Board rules, real network access, model access and available Vercel/Rex versions are required.

## Current limits

- macOS only for now.
- A single local dispatcher, not a multi-machine scheduler.
- Agent wake-up/steering uses the agents' interactive terminal protocol and Rex status events. Unsupported status/reporting behavior fails conservatively rather than typing blindly into a shell.
- Worktrees are local git isolation, not Vercel Sandboxes.
- Archived/deleted task branches are never automatically removed.

## License

MIT
