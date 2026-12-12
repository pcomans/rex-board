# rex-board: notes for agents

rex-board runs coding agents side by side in Rex: one tab, folder (a git
worktree) and branch per task, plus background jobs that keep tab labels,
closed tabs, the list of running agents and subagent panes up to date. It
reads other coding agents' files (Claude Code, fx, and others), and the
user's live work runs inside it, so mistakes cost the user work, tokens or
CPU.

## Tenets

1. **Never lose the user's work, and never escalate on doubt.** When a check
   fails or can't tell (Rex or git errors, detached HEAD, a rebase or merge in
   progress), do nothing and say so. Never fall back to something more
   destructive: a failed "is this tab still there?" check must not turn
   "close a tab" into "kill the session". Branches are never deleted, and
   unsaved work gets a WIP commit before a folder is removed.

2. **Tests isolate their repos and clean up.** Use temp folders, a stand-in
   Rex wherever the test doesn't need the real one, and real coding agents,
   never fabricated agent executables. Validate command arguments against the
   agent's schema and use an affordable model for a small, opt-in live smoke.
   Clean up even when a run is interrupted: Rex allows 64 sessions, and
   leftover test sessions fill it. Only the opt-in smoke uses real Board/Rex.

3. **Test with real data and real agents before calling it done.** Fixtures
   are copied from real files, not written from memory. Every agent
   integration gets at least one live run with the real agent before it ships,
   because made-up fixtures pass when the real format has moved on.

4. **Treat agents' files as unstable outside formats.** One adapter per agent,
   documenting the files and records it relies on, the agent version, and the
   evidence. Don't trust a field's name: Claude Code's `finished` flag is also
   set when a subagent is only waiting on background work. When a format
   changes, fail quietly (no pane, no activity) and never block the other
   agents.

5. **Background work must be nearly free.** Each background process has a
   budget (well under 1% CPU when idle), measured as it actually runs, not in a
   test harness. Read files incrementally, keep state in memory between
   passes, and don't start a new process per check.

6. **Only real activity counts.** An agent's bookkeeping (resuming, opening,
   quitting, reporting idle) is not activity. Tab clocks and anything else
   built on activity must not reset because a session was merely opened.

7. **The user owns focus and the screen.** Never take focus or cover the
   user's work uninvited. UI that rex-board opens on its own starts minimized.

8. **Background processes behave.** One copy each, held by a kernel lock.
   Never start a Rex server. A settings change takes effect on a config
   reload, and turning a feature off really stops it.

9. **Fix the root cause; don't program defensively.** Expected outcomes (a
   refused archive, a missing record, a failed lookup the caller handles) are
   return values, not errors or panics. Add no checks for cases that can't
   happen, and no fallbacks nobody asked for.

10. **This is a public repo.** No company-internal names, paths, tickets or
    people in code, tests, commits or docs.

11. **Docs move with the code.** The README changes in the same commit as the
    behavior it describes, in plain language. Help text stays agent-neutral.

## Before you call it done

- `./build.sh` builds `dist/rex-board`; `gofmt -l .` prints nothing, and
  `go vet ./...` and `go test ./internal/...` pass.
- The full test suite (`go test ./e2e/...`, against `dist/rex-board` or
  `$REX_BOARD_BIN`) passes, run on the final code, not on code you edited
  while it ran.
- Anything that reads an agent's files was checked against a live run of that
  agent.
- Background changes were measured on the user's real data.
- No test sessions, folders or processes were left behind.
