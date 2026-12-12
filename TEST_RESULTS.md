# rex-board acceptance results

**All 36 cases have passing evidence across the baseline and targeted retests.** This is cumulative coverage. The two lease recovery findings from re-review have since been fixed and retested.

## Lease recovery retest

- **Worker exit.** The live fx probe used DeepSeek V4.1 Flash with a 40-second lease and 10-second renewal interval. After two renewals, the worker acknowledged a mid-turn reply once and went idle. Terminating just that process left the wrapper shell open. The deadline stopped advancing and the old binding closed at expiry. Six seconds later the watcher obtained a new claim, opened a different tab in the same checkout and resumed the conversation. The replacement renewed successfully. The probe passed in 95.09 seconds.
- **Restore race.** A stand-in Rex ran expiry while the worker's replacement window was opening. Only the new window received a close request. The binding stayed closed, without a reservation or pending prompt, and the worktree retained its uncommitted edits. Separate checks covered a deadline that elapsed before timer cleanup and a valid concurrent renewal.

Formatting, build, vet, internal, CLI, local end-to-end and targeted race checks passed. The ordinary hosted smoke passed in 42.85 seconds. The workflow passed in 116.71 seconds with implementation and review branches at `76de0f0ef0a7729e7d9fec081d50e735405a0da3`. Both checkouts archived and the parent closed. All ten test channels had no live roots or remaining test grants. No smoke processes or temporary workspaces remained and Rex returned to two sessions.

## Remaining acceptance checks and re-review

These targeted checks started at `c51eec9` and used isolated temporary Go overlays, real Rex, fx with DeepSeek V4.1 Flash at low effort, private Board channels and the local Board web app. The initial T22 probe inherited Claude Haiku and stopped with a wakeup visible in the input. It was interrupted and cleaned up. Only the fx runs count toward the live results below.

| Case | Result | Observed behavior |
| --- | --- | --- |
| T18 | Pass on retest | A completed review supplied only “ok”. The initial Lead rejected the proof in prose but completed the parent anyway. With the revised instructions it identified the missing commit, test command and outcome, reported them in the parent thread and ended its turn with the parent still claimed. This is agent behavior. Board has no independent evidence validator. |
| T22 | Pass on retest | Posted a distinct reply after the worker posted its plan and before its first turn ended. The next turn read the same thread and acknowledged it once. Idle and forced process exit left the task claimed. The repeat waited 28 seconds after exit. A separate regression test reproduced and fixed a queued notice being skipped at full capacity when an archived record sorted first. |
| T29 | Pass | Sampled the private Lead and worker pages with Playwright during the live workflow. Compared dependency IDs, task states and ordering with CLI reads, Rex window labels and binding records. Planning preceded waiting, implementation preceded review and both children completed before parent integration. The claim marker survived worker idle. Labels converged after event delivery. Both workers archived and the single parent closed. |

Formatting, build, vet, internal tests, CLI tests, local end-to-end tests and race checks for Board and commands passed. An earlier ordinary run stopped when fx tried an unsupported profile flag. The permission rules stayed unchanged. On the final build, the ordinary hosted smoke passed in 64.10 seconds and the workflow passed in 146.19 seconds. The reviewer and implementer had separate branches at `9f5273eed756badc3c730f3712b959b1f5b8aae1`.

Readback across the 103 synthetic channel paths found no live roots or remaining test grants. Board still lists empty channel names. Rex returned to its two original sessions, with no smoke processes or workspaces left.

### Original review findings before the lease fixes

- A forced fx exit left a shell and an active tab. The watcher renewed the dead worker’s 60-second lease, advancing its deadline by 21 seconds after process exit. An open tab alone cannot establish that a worker is still present.
- A restored worker can lose its lease between the pre-launch check and publication of the new tab. The expiry handler sees a closed record and clears the claim. The restore path can then mark the tab active without rechecking ownership. This is a code review finding, not a live reproduction.

## Review follow-up

The [review checks](TEST_PLAN.md#review-regression-checks) supplement the original run. This was a targeted retest. The three remaining live checks were subsequently run as described above.

- Formatting, build, vet, internal, CLI and local end-to-end checks passed. An isolated watcher retired its old listener on invalid reload, loaded a valid replacement in the same process and exited when background work was disabled.
- Using real fx with DeepSeek V4.1 Flash, `TestBoardSmoke` passed in 45.15 seconds. The first workflow run completed both children and closed the parent, then failed because the test expected a closed Lead to retain its claim. The test now compares the active local claim with Board and checks that closure clears it.

- The workflow rerun passed in 87.91 seconds. Separate implementation and review branches both pointed to `ea1dfd2c57f5689b5806ce6bca3d45bbd64f3ea0`. Both checkouts were archived and the parent closed. The watcher used 0.65 CPU seconds during 75.07 seconds of active workflow sampling.
- Race checks passed for the Board and commands packages. After teardown, all eight synthetic channels had no live roots or matching grants. All ten observed test sessions were gone, with no remaining smoke processes or temporary workspaces.

## Earlier PR retest

The retest targeted the failures from the baseline below. Eight reproduced bugs were fixed. T04 changed by agreement to one shared default. Thread-level harness and model selection is tracked separately in [issue #2](https://github.com/pcomans/rex-board/issues/2).

Formatting, build, vet, internal, CLI and local end-to-end checks passed. The [36-case plan](TEST_PLAN.md) was run in full on the baseline. The PR retest covered the repository suites and selected supplementary probes.

- `TestBoardWorkflowSmoke` passed in 84.82 seconds. The separate implementation and reviewer branches both pointed to the empty evidence commit `56646bbaada5161279f9850fb69d0b8c9e7e4c87`. Both checkouts were archived and the parent closed.
- In the first `TestBoardSmoke` run, fx tried to reply to an individual follow-up ID. The test only allowed the root, so the command was denied. The run was interrupted through the cleanup handler. With the original root named in the synthetic request, the isolated retry passed in 41.60 seconds. Permissions stayed unchanged.
- During 49.45 seconds of idle time in the first run, the watcher used 0.14 CPU seconds (about 0.28% of one core). Neither of the two channel listeners accumulated measurable CPU time over that interval.
- Final cleanup verification covered all 22 synthetic channels across the baseline and retests. None had live roots or matching grants. Rex returned to its two existing sessions. No test process or smoke worktree remained.

| Case | Retest evidence |
| --- | --- |
| T03 | The configuration loader rejected malformed URLs and wildcard channels before starting a transport. |
| T04 | `TestSharedBoardAgent` verified a shared `default_agent` and explicit agent selection. The configuration loader still rejects separate role keys. |
| T20 | With an unreadable Rex process lookup, the dispatcher preserved the running turn and made no excess claim. |
| T21 | Renewal rejected a missing or different actor, even with the correct task ID. |
| T24 | The first launch tried the saved session. After a verified failed resume, recovery started a fresh conversation with a full-thread read. The original branch, claim and uncommitted file survived. |
| T26 | In the hosted decision test, a reply on the blocked decision alone woke the idle Lead. The answer became the decision result and the dependent task became ready. |
| T31 | A real process in the disposable checkout prevented automatic archival. The directory and closed binding remained. |
| T33 | Editing the same untracked file during confirmation canceled deletion and retained the new contents. Withdrawing the Board request also canceled deletion. |
| T34 | After removing the configuration and invoking the reload entrypoint, the original watcher kept its PID and stopped retrying the retired channel. A duplicate watcher exited. |

## Baseline at [e5a0909](https://github.com/pcomans/rex-board/commit/e5a0909749459449356c4bb24c1abd4c738811ba)

**24 passed, 9 failed and 3 were partially verified.** All counts and observations below describe the original run. T04 used the earlier requirement for independent Lead and worker defaults.

GPT-6.2 Sol executed the checks with Go 1.27.5 on macOS on December 11, 2026 (Pacific time). Hosted tests used Vercel CLI 69.0.0, the existing Rex server and fx 0.0.20 with DeepSeek V4.1 Flash, low effort and ask mode. Temporary Go overlays added probes without changing the binary or checked-in tests. The local probes used disposable Git repositories and a stand-in Rex. Names beginning with TestAcceptance, TestDeep, TestSol, TestDialog, TestDelivery, TestConfirmation or TestLive identify supplementary probes, which are described below and are outside the checked-in suite.

### What passed in the repository suite

- Formatting was clean. Build and vet succeeded. The 125 top-level internal and CLI tests passed across 13 packages. The first sandbox run could not bind temporary Rex sockets. The rerun with local socket access passed.
- The ordinary end-to-end invocation ran the permission test and skipped the two opt-in smokes and Claude hook. The hosted invocation passed both smokes and the permission test in 145.56 seconds. The Claude hook was inactive for fx.
- TestBoardSmoke passed in 39.73 seconds. TestBoardWorkflowSmoke passed in 105.75 seconds. The temporary repository's default branch stayed at `acca3c8`. The reviewer and implementation branches both resolved to `07589a0ea70e713f85f3d0c1330b4eb5bf355ecb`. This proves checkout identity for an empty evidence commit. It does not establish review quality on a nonempty change.

### Reproduced failures

| ID | Reproduction and observation | Expected result on retest |
| --- | --- | --- |
| T33 | Start deletion with an untracked file. While the confirmation prompt is open, replace that file’s contents without changing its name or Git status. Confirm the original prompt. Deletion succeeded and the new content was lost in the disposable checkout. | Refuse the stale confirmation and leave the changed checkout intact. |
| T31 | Start a process with its working directory inside a closed disposable checkout. Verify the busy check, then deliver completion. Explicit deletion refused. Automatic archival returned success, marked the binding archived and removed the occupied directory. | Preserve the busy checkout, branch and binding for a safe retry. |
| T20 | With a one-slot limit and a running ordinary Lead, make the foreground lookup unreadable, resynchronize and present a ready task. Occupied slots dropped to zero and the dispatcher attempted the second claim. | Keep capacity reserved while ownership of a running process is uncertain. |
| T21 | Feed a successful renewal response for the correct task ID with a missing or different actor. Both returned success. The separate claim-loss event test correctly fenced the worker. | Require the full owned actor on renewal or recheck authoritative ownership before accepting the lease. |
| T34 | Start an isolated watcher, remove the temporary config, then invoke the same start entrypoint used on Rex reload. The original PID retried the retired route five seconds later. Duplicate locking itself worked. | Retire the disabled transport on reload and keep one watcher. |
| T24 | Verify fx reports a missing saved session. In an isolated checkout, simulate the failed resume with a real non-agent foreground PID and resynchronize. The dispatcher issued two resume launches. The branch and uncommitted sentinel survived. | Start a fresh conversation in the retained worktree with a full-thread read once resume is known to have failed. |
| T03 | Validate configurations containing `*`, `work/*`, `work/**` or a malformed URL. All passed validation. No network access was attempted with them. | Refuse malformed URLs and wildcard routes before starting transport. |
| T04 | Try independent Lead and worker defaults through the configuration loader. It rejected `default_lead_agent`. The shipped configuration provides one shared default and per-task agent overrides. | Allow both role defaults as required by §3. The specific choice of setting names remains open. |
| T26 | Use a separate blocked color decision and a waiting dependent. After the responsible Lead acknowledged waiting and went idle, post the test owner's answer to the decision thread alone. The watcher received that message. After 45 seconds the Lead remained idle, the decision blocked and the dependent waiting. | Notify the responsible Lead, verify the answer and record it as the decision result before allowing dependent work. |

### Evidence by case

Each ID maps to the steps and expected outcomes in the plan. A failed assertion applies to the tested condition. It does not imply the failure occurred on a user's live work.

| Case | Verdict | Observation |
| --- | --- | --- |
| T01 | Pass | Formatting, binary, vet and all repository suites passed after the socket-access rerun. |
| T02 | Pass | Isolated setup, local status, refusal to overwrite and explicit replacement worked. The Rex integration exposes Connect, Replace Connection, Dispatcher Status and Delete Current Worktree. |
| T03 | Fail | TestAcceptance03 accepted wildcard patterns and malformed URLs. Unregistered repository, unknown agent and shell rejection worked. |
| T04 | Fail | Only the shared default is supported. Real fx parsed interactive resume commands. The help-only invocation behaved differently, so the interactive result was used. |
| T05 | Pass | Long equal titles with distinct opaque IDs had distinct bounded names. TestFailedNewPreservesPendingBoardBinding and branch preservation passed. |
| T06 | Pass | TestDelivery06 injected an event during reconciliation. The old root preceded the buffered event. Paging and duplicate replay tests passed. |
| T07 | Pass | A failed tab open retained the prior cursor and stopped the next root. A separate channel advanced. Duplicate replay opened one window and both checkpoints survived reload. |
| T08 | Pass | TestAcceptance08 and the stale-child and reply-routing tests observed no unexpected binding, parent or launch for invalid or foreign records. |
| T09 | Pass | TestLeadControlSessionPerExactChannel opened two sessions and three separate windows for three roots. Duplicate and self-reply checks passed. |
| T10 | Pass | The live Lead answered twice in the same thread, window, control folder and session with no task or coding branch. |
| T11 | Pass | TestLiveMention observed two real Lead sessions. The second Lead sent a full-handle reply to the first. The first answered in its original window. See the retry notes below. |
| T12 | Pass | Direct task displayed ▶, replied, completed, archived and retained its branch. Exactly one binding existed before ordinary intake. |
| T13 | Pass | Existing root picked up on startup. Lead created exactly two children with parent and Lead labels, then promoted that root with both dependencies and ended its turn. |
| T14 | Pass | The implementation trace showed the plan before the Git commit, followed by branch and log inspection, proof and explicit task completion. |
| T15 | Pass | Early readiness deferred until archival. Missing needs, absent source, nonexistent branch and wrong repository produced no review launch. |
| T16 | Pass | Separate checkout and branch had the source SHA. Reviewer ran `git show --stat HEAD`, replied “review passed” and completed. |
| T17 | Pass | The Lead's second turn read the parent and both children, posted its summary and completed under the claimed profile. Parent closed and both branches remained. |
| T18 | Partial | Blocked, failed and canceled children notified the existing Lead without advancing the parent. An empty review result also left the parent waiting. A live Lead’s response to inadequate evidence remains unverified. |
| T19 | Pass | One-slot tests covered a running worker, idle owned claim and pending reservation. Excess work stayed unclaimed without a checkout. Release and re-claim probes succeeded. |
| T20 | Fail | The normal hosted run stayed within two slots. TestSol20AmbiguousRexPaneCapacity reproduced a second claim attempt on an unreadable process lookup. |
| T21 | Fail | Exact ID and bounded lease arguments passed. An expiry alone could not establish an initial claim. Renewal accepted both missing and mismatched actors. |
| T22 | Partial | The busy worker queued the reply and invalidated claims prevented pending delivery. Idle kept the claim. Delivery during an active real model turn and an unexpected exit were not both observed. |
| T23 | Pass | TestDeep19and23 recorded claim → resume → authoritative read → full-thread prompt in the same checkout. Blocked and foreign-claim probes sent nothing. |
| T24 | Fail | TestSol24UnavailableResumeKeepsCheckoutAndStartsFresh preserved edits but repeated resume instead of starting fresh. |
| T25 | Pass | Blocked child notified its existing parent. An unrelated reply could not start the closed worker or create a Lead for a direct task. |
| T26 | Fail | A verified answer reached the decision channel without waking its responsible Lead. |
| T27 | Pass | Known commands passed. Other IDs, chaining, substitutions, a wrong workspace and a clipped dialog were refused. TestDialog27 replayed a captured real fx invocation. |
| T28 | Pass | State mapping, cleanup override, rename and badge tests passed. All nine prefixes stripped cleanly without changing the custom name or badge. |
| T29 | Partial | CLI, Rex and binding observations agreed on the hosted workflow. No isolated web view scoped exclusively to these test threads was available. The broader Board was left unopened. |
| T30 | Pass | Active completion archived. TestDeep30 verified a dirty file directly from the retained branch after a WIP commit and repeated completion. |
| T31 | Fail | Uncertain Rex, detached HEAD and in-progress Git checks passed. A verified busy checkout was removed on completion. |
| T32 | Pass | Stand-in Rex recorded a nonfocused layer and minimization. A real dirty checkout survived decline. Explicit local confirmation removed the checkout and retained the branch. |
| T33 | Fail | Main checkout, symlink, changed identity, switched branch, busy path, locally withdrawn and unverifiable Board requests were refused. TestConfirmation33/file reproduced stale confirmation deleting newer contents. |
| T34 | Fail | Kernel lock and exact-channel tail counts passed. Removal of configuration followed by the reload entrypoint did not retire the previous route. |
| T35 | Pass | Across 58 samples in 50.9 seconds, including 42.1 seconds without active slots, the watcher peaked at 0.3% CPU and three fixed tail processes reported 0.0%. Local failed transport retried after five seconds. |
| T36 | Pass | Independent readback covered 14 exact test channels. No live roots or matching grants remained. Rex returned to two pre-existing sessions. No test process or smoke workspace remained. Separate interrupt tests reaped the watcher, PID file, transport and child process. |

### Retry notes and remaining checks

The first supplemental run stopped before the handoff when fx proposed an unsupported profile flag. The next two attempts exposed a test-harness mismatch. Board stored the full handle in the message as `@[actor]`. The driver compared it to the original spelling and denied the send. The final probe accepted only the exact original handle or the exact actor returned for that test profile by `whoami`, still checking the thread ID, raw trace and permission dialog. TestLiveMention then passed in 47.49 seconds. These adjustments affected only the temporary probe.

The baseline left three checks for the later targeted run.

- **T18** Give the Lead a completed review with missing proof and observe whether it requests evidence or schedules a follow-up before it closes the parent.
- **T22** Send a reply during a real worker turn, check delivery exactly once, then interrupt the agent and verify that exit alone cannot settle the task.
- **T29** Use a fully disposable Board or a web view restricted to the test threads. Compare the web UI to Rex and the API while the synthetic tasks are still live.
