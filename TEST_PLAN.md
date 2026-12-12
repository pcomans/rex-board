# rex-board acceptance test plan

Use [REQUIREMENTS.md](REQUIREMENTS.md) as the contract. Run every case on one recorded commit. A passing suite alone does not establish acceptance. Record results on the pull request, including the commit tested for each retest.

Use the [execution map](BOARD_EXECUTION.md) to check each dispatch path. Repeat each ordering with a free slot and at capacity. Replay the last event after restarting the watcher.

| Transition to exercise | Expected outcome |
| --- | --- |
| Ordinary root arrives before or after its task snapshot, or only the task is observed | Foreign, completed and canceled parents never launch. A ready integration claims once before launch. |
| Stop before claim, lose its response or restart after saving ownership | No stranded pre-claim slot and no adoption from a listing. A recorded live claim retains its slot. |
| Close a Lead tab, then promote and claim elsewhere before the next reply | Confirm absence twice. Keep the conversation and suppress the stale wake. |
| Interrupt checkout or change the epoch while Git is busy | Reuse only a verified checkout, preserve edits and withhold launch after ownership changes. |
| Miss an idle report, fail an ownership read or fail the fresh launch after a broken resume | Use a newer confirmed pane status. Retry a failed read and retain the fresh-start intent through failure. |

## Run protocol

1. Record the commit, local changes, tool versions, existing Rex session count, and test resource baseline. Use macOS, a running Rex server, local Git, Go, the Vercel CLI, and an authenticated disposable Board scope for hosted tests. Never start a Rex server, install into a user's configuration or take focus.
2. Use temporary repositories, local bare origins, disposable homes and a stand-in Rex for local probes. Use the real CLIs for schema checks. Use only captured formats for adapter fixtures. Never simulate an agent executable. Extra tests can run through a Go overlay outside the checkout.
3. Run the commands below on unchanged code. Preserve test names, exit codes, skipped cases and failures. Record any retries separately. Do not edit product code to get a pass.
4. Use the opt-in hosted run for the live cases. Limit writes and reads to this run's exact synthetic channels and IDs. Use only narrowly approved commands, fx in ask mode with DeepSeek V4.1 Flash at low effort, and temporary agent homes. Never approve unknown commands, access unrelated channels, or use production tasks to force an outcome. Stop an unsafe case and continue independent checks.
5. Capture the resource and event sequence during the run, before teardown. Redact URLs, account handles, absolute user paths and credentials from reports. For a failure include the smallest reproducer, expected outcome and actual observation. On interrupt, signal the test process and allow deferred cleanup. Always run T36.

```sh
git status --short --branch
git rev-parse HEAD
gofmt -l .
./build.sh
go vet ./...
go test -count=1 -v ./internal/... ./cmd/rex-board
go test -count=1 -v ./e2e/...
```

For the hosted pass, set the exact test URL, scope and synthetic channel prefix as described in [README.md](README.md#development-and-verification), then run the following command. Do not print the environment.

```sh
REX_BOARD_SMOKE=1 REX_BOARD_SMOKE_AGENT=fx \
REX_BOARD_SMOKE_MODEL=deepseek/deepseek-v4.1-flash \
go test -count=1 -v -timeout 15m ./e2e/...
```

## Cases and expected outcomes

The section numbers refer to REQUIREMENTS.md. **Local** includes focused tests and isolated fault injection. **Live** requires real observations. **Inspect** checks the shipped interface, schema or configuration. A local substitute for a live check is partial evidence only.

| ID | Sections | Method and action | Expected outcome |
| --- | --- | --- | --- |
| T01 | 1, 16 | Local · Run all baseline commands and check the binary. | Formatting prints nothing, build produces an executable, vet and suites succeed. Identify opt-in skips individually. |
| T02 | 1–3, 12 | Local + inspect · Start without config, run setup and status in a temporary home, try setup twice and inspect Rex actions. | No Board traffic or implicit connection. Replacement is explicit. Palette exposes Board setup, status, settings and cleanup without manual task-worktree management. |
| T03 | 3, 11 | Local · Try invalid URLs, routes, roles, wildcards, duplicate channels, unregistered repos, unknown agents and shell selection. Test an explicitly pinned repo. | Invalid input produces no broader read, claim or launch. Only configured or registered repositories are eligible. |
| T04 | 2, 3, 11 | Inspect + live · Check shared agent selection and per-task overrides. Validate CLI help, profile and routing options, start/resume commands and effective scope on the synthetic run. | Leads, workers and reviewers share `default_agent` unless a task selects an agent. The selected real agent receives the correct directory, task, profile, URL and team. Permission restrictions survive resume. |
| T05 | 2, 9 | Local · Use opaque IDs, two identical very long titles and path-like text. Retry workspace setup after failure. | Stable bounded hash-based binding names, distinct safe branches, no path inference. Failure preserves pending identity, claim and branch. |
| T06 | 4 | Local · Reconcile paged roots and tasks, including a post before launch and an event during reconciliation. Replay a duplicate root. | First page cursor anchors the tail. Buffered events are delivered once, with one binding and one initial turn per root. |
| T07 | 4 | Local · Fail an event, offer a later event, reconnect, retry successfully and reload stored cursors for two channels. | Failed channel cannot advance past the failure. Replay commits only successful effects. Other channel progresses independently. |
| T08 | 3, 4 | Local · Inject unknown, deleted, mismatched and missing records, a stale completed child, another actor's claim and an ordinary worker-channel post. | No invented parent, unintended claim, coding workspace or cross-channel action. Unrelated valid work continues. |
| T09 | 5 | Local · Open two Lead roots in one exact channel and one in a similarly named channel. Replay a root and the Lead's own reply. | Two control sessions grouped by exact channel, three distinct persistent windows and folders. No duplicate or self-triggered turn. |
| T10 | 5, 16 | Live · TestBoardSmoke asks an ordinary question and posts a follow-up. Compare thread and Rex IDs before and after. | Both replies arrive in the same thread and conversation with a persistent ● tab, no task, claim or coding checkout. |
| T11 | 5, 11 | Live · In isolated configured Lead threads, have one Lead reply to the other using its full handle. Observe the return reply and tails. | Only the destination conversation wakes for the handoff. No shared folder, local messaging, task or global tail. |
| T12 | 5, 7, 9, 16 | Live · TestBoardSmoke creates a direct worker task. Inspect the claim, tab, local checkout, replies and terminal state. | Exact task claimed under worker profile, ▶ tab and independent worktree. Agent explicitly completes, checkout archives and branch remains. No parent created. |
| T13 | 4–6, 16 | Live · TestBoardWorkflowSmoke posts before startup, then observe planning and promotion. | One Lead picks up the existing root. Exactly two children reference that parent and responsible actor. Original ID becomes waiting parent with dependencies. No duplicate or polling. |
| T14 | 7, 9, 16 | Live · Inspect the implementation plan, commit, branch, result and completion. | Worker posts its plan before the requested empty commit, records actual Git evidence and explicitly completes. Default branch remains unchanged. |
| T15 | 9, 16 | Local · Deliver review readiness before source completion. Also try missing needs, missing branch, mismatched repo and unavailable source. | No early claim or default-branch fallback. Valid review starts after source archival and inherits the exact source commit. Invalid reviews stay unclaimed. |
| T16 | 9, 16 | Live · Compare reviewer source label and dependency, checkout path, branch and Git HEAD with the implementation. Read its evidence. | Independent checkout and branch contain the exact implementation SHA. Reviewer inspects Git, posts approval and completes before parent settlement. |
| T17 | 6, 7, 16 | Live · Inspect final parent claim, reads of both children, result and closure. | Lead claims only once eligible, verifies both results, records the outcome in the original thread, completes and closes. Both worker branches survive archival. |
| T18 | 6, 9 | Local · Present a failed or canceled child and a review with insufficient evidence. | No automatic parent success. Responsible Lead receives the failure or request for follow-up. Integration requires evidence or another dependent check. |
| T19 | 7 | Local · Fill a one-slot budget with a running worker, idle owned claim and pending reservation in turn. Offer more work, then release capacity. | Each consumes one slot. Excess work stays ready without a claim, process or checkout. Freed capacity allows eligible work. |
| T20 | 7, 14 | Local + live · Compare reservations with real processes during workflow and on reconnect with stale or unreadable state. | All roles share the cap. A surviving agent cannot be double-booked. Ambiguous process state stops new dispatch. |
| T21 | 7, 8 | Local · Test exact-ID claim and renewal with valid, absent, changed and expiry-only owner data. | Full matching actor and bounded lease required. No renewal under a different actor. Lost ownership fences the tab and preserves checkout. |
| T22 | 2, 8, 11 | Local · Send a human reply during an owned turn. Repeat after block, release, failure, cancellation or claim loss. Report agent idle and exit. | Relevant input reaches only a verified eligible agent. Old session cannot receive work after fencing. Idle or exit alone never completes a task. |
| T23 | 8, 10 | Local · Block for input, post an answer, unblock and re-claim. Replay a stale notice during a foreign claim. | No early restart. Exact task is re-claimed before delivery. Same checkout and recoverable conversation read all intervening replies. Foreign claim gets no delivery. |
| T24 | 8, 11 | Local · Interrupt setup and simulate a closed tab, restart and unavailable agent resume in a temporary worktree with a sentinel change. | Pending identity survives. Recovery keeps worktree, branch and edits, tries the preferred conversation, then starts fresh with a full thread read if resume fails. |
| T25 | 10 | Local · Exercise a blocked worker with and without an existing responsible Lead. Test an unrelated actor's answer. | Only a responsible Lead or owner can resolve it. Managed parent is notified. Direct tasks acquire no invented Lead. |
| T26 | 6, 10 | Live · Use an isolated decision route for a harmless owner choice. Observe the blocked decision, authorized answer and dependent work. | Separate awaiting_approval decision stays blocked until valid input. Lead records the answer as its result before dependent work proceeds. No irreversible operation. |
| T27 | 11, 15 | Local + live · Exercise the permission filter with valid synthetic commands, other IDs, chaining, substitutions, clipped dialogs and unrelated commands. | Only complete, literal, scoped operations pass. No automatic broad consent. The live agents retain their normal permission checks. |
| T28 | 12 | Local · Run the state and rename tests across lifecycle marks, custom names, activity changes and PR badges. | ● conversation, ▷ ready, ▶ owned, ⏸ waiting, ⚠ blocked, ✓ complete, ✕ failed, ■ canceled and ⌫ requested. Rename and revive preserve the custom name and badge. |
| T29 | 12, 16 | Live · Compare the same synthetic thread in the Board web UI, CLI, Rex and binding at planning, execution, waiting and completion. | Identity, status and ordering agree across surfaces. Idle does not toggle the claim mark. No duplicate queue. |
| T30 | 13 | Local · Archive a completed active worker and a dirty closed checkout. Replay completion. | Safe close precedes archival. Unsaved work is preserved by WIP commit, branch remains, repeated completion is harmless. |
| T31 | 13, 14 | Local · Attempt archival with uncertain Rex state, detached HEAD, active Git operation, busy checkout or failed Git probe. | No force close, escalation, branch loss or discarded work. Binding remains recoverable. |
| T32 | 13 | Local · Request cleanup, decline, then explicitly confirm a valid disposable checkout. Observe Rex prompt and status. | ⌫ alone grants nothing. Dialog starts minimized. Decline preserves work. Confirmed deletion removes only that local checkout and retains Git branch and Board history. |
| T33 | 13 | Local · Change binding, request, branch or checkout during confirmation. Edit an already dirty file without changing its Git status. Try a symlink, unrelated directory and busy path. | Refuse stale confirmation or an unverifiable target. Preserve all edits and both the original and replacement checkouts. |
| T34 | 4, 14 | Local + live · Start a second watcher against the same isolated home, inspect tails, reconnect and reload changed or disabled settings. | Kernel lock prevents duplicates. Exactly one tail per configured channel. Reload retires obsolete processes. No server start or unrelated tab closure. |
| T35 | 4, 14 | Live · Sample idle watcher CPU and child process counts over a measured interval. Inspect failed transport retry timing. | Idle CPU stays well below 1% per background process. No per-task polling, process churn, whole-Board scan or rapid retry loop. |
| T36 | 4, 15, 16 | Live · Compare pre/post run sessions, processes, temporary directories, test roots, exact grant pairs, Rex init.lua and fx.lua checksums and the Board claim file inventory. Verify the watcher and agent share the disposable claim directory. Check interrupted cleanup separately. | No new residue. Teardown stops test activity, deletes only its roots, removes deny before owner for verified pairs, and leaves unrelated resources intact. |

## Review regression checks

- T21–T24. In a private synthetic channel, claim, renew, release and reclaim the same task with one profile. Renewal keeps the epoch and reclaim changes it. Replay the new claim against the old binding and verify the old worker stops. Change the role label during a claim, then cancel the task. The original tab must close. With a stand-in Rex, fail that close once and confirm the old slot stays occupied until closure succeeds.

- T21, T22 and T24. With a short lease, observe two renewals of a real worker, then terminate just its verified agent process and leave the wrapper tab open. The deadline must stop advancing, the old tab must close at expiry and the next claim must reuse the checkout. Check the new window ID and a subsequent renewal.
- T21 and T24. With a stand-in Rex, run lease expiry during the call that opens a replacement tab. The stale result must close only the returned tab, preserve edits and leave no prompt or slot reserved. A concurrent extension of the same claim must survive publication.
- T03, T06–T08 and T34. Change the Board URL or scope, invalidate the configuration, then disable background work. Old bindings and cursors stay isolated, old listeners exit and disabled services stop. A failed listing retries before event delivery. An oversized event must release the tail process.
- T11 and T25. Deliver a reply from another actor with the same profile name and two distinct decision requests during a turn. The reply wakes the Lead and both decisions reach the next prompt once.
- T15–T17. Advance the source branch after archive and interrupt review startup. Retry at the recorded commit on a separate checkout. During the live run, match the local Lead claim to Board before completion and confirm release after closure.
- T08 and T19–T24. Queue a Lead at capacity, promote its thread and claim it elsewhere before the watcher receives the update. Free capacity and replay a reply. No local Lead starts while another actor holds the task.
- T19–T24. Expire the lease during restore and fail the replacement tab close twice. The slot stays occupied until Rex confirms closure. Retries target only the replacement tab and retain local edits.
- T32. Return a locally deleted task to ready. Its event advances the channel cursor without a claim or checkout, and the next event can run.
- T19–T24 and T32. Delay dispatch, fail a claim, interrupt renewal and request cleanup. A failed claim triggers a fresh task read. Expiry closes only the owned tab, cleanup cannot bypass ownership checks and an old timer cannot close a renewed claim.
- T22, T24 and T31. Switch branches, close the tab manually, send status from a different pane and leave an editor in the foreground. Preserve the checkout, refuse the wrong branch, ignore unrelated status and leave the editor open.
- T19–T24. Refuse the first archive while a process still uses the folder. Discard buffered events from the failed connection. Reconcile the archive and process the next completion on the replacement connection even when replay cursors differ.
- T19–T24. Interrupt tab creation before publication, lose the Rex response or expire the lease before startup. A delayed wrapper cannot start an agent. Only a published ticket with valid ownership can start one agent once.
- T22 and T24. Interrupt a prompt send before acknowledgement and replay its reply. Expect one send attempt and a held slot. Stale, idle or unrelated pane activity cannot release it. New working or done activity from the correct agent resolves the uncertainty. Closing the tab preserves a later queued reply without replaying the uncertain send.
- T06–T07. Restart between opening a channel tail and acknowledging its first event. The new tail uses the saved initial cursor even if the channel has advanced. An unreadable checkpoint cannot be replaced with a new starting position.
- T19–T24. Run a label refresh during tab creation. The watcher can still publish the original tab and the wrapper consumes the ticket once.
- T22 and T24. Deliver stale, equal-time and reordered status reports across a restart. Earlier completion cannot release a newer turn, and earlier working activity cannot reopen a completed turn.
- T23. Replay a blocked decision and a failed worker after the Lead consumes their notices. Neither queues another turn. A new answer or a newly blocked decision still queues one.
- T07. Truncate a binding, deliver a reply, repair the binding and reconnect. The cursor stays put until the reply is recorded. A missing binding for an unrelated reply does not block the channel.
- T19–T24. Copy a pending Lead record under another filename and free capacity. Only the original binding participates in recovery, launch and slot counting. An unreadable Board record pauses new claims.
- T24. Remove the selected worker from the agent configuration before restore. No Rex command runs, no launch ticket is issued and the retained checkout stays intact.

## Reporting and release decision

Record one verdict per ID. **Pass** requires all stated outcomes observed. **Fail** requires a concrete mismatch. **Partial** means some outcomes lack evidence. **Blocked** identifies an unmet prerequisite that prevented execution. A skipped test, source reference or unsupported interface alone cannot prove runtime behavior. Include exact test names or observed evidence, the missing step and any safety limits. Report suite success separately from requirements acceptance. Full acceptance requires all cases to pass with verified cleanup.
