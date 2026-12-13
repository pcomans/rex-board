# Board execution and recovery

Board owns task state. Rex reports tabs and processes. A local binding records which conversation and checkout belong to a thread. The watcher serializes dispatch, while each claim has an independent expiry timer.

## Invariants

1. A root ID belongs to one Board connection and one exact configured channel. Directory scans and direct lookups use the same filename derived from Board identity and root ID. An unreadable binding fails the event and leaves its cursor unchanged. New ordinary roots open conversations from the subscription cursor. Only native assignments to local `rex/` profiles select workers. An assignment cannot transfer a running conversation or suppress cancellation.
2. Read the current root before launch and wake. Finish the current conversation turn before switching to a task. Never transfer a private session across that boundary.
3. Workers require a live claim for every launch and delivery. Match the full actor, epoch and unexpired lease. A claim seen only in a Board listing confers no local authority.
4. Each turn or reservation consumes one slot. A claimed task yields its slot only after confirmed completion of the turn. Keep renewing the lease. Recheck capacity for subsequent wakes. Rejected tabs retain capacity until closure is confirmed.
5. A closed tab does not settle a task. Retain the checkout, branch and conversation. Unverified checkouts stay untouched. A locally deleted checkout stays deleted.
6. A task transition can stop execution even when no new turn is allowed. Save the initial channel cursor before opening the first tail. After that, only a successful event handler advances the cursor. A retry targets the original thread. A failed effect cancels that tail and discards its buffered inputs. The new tail starts at the last saved checkpoint. Recovery never depends on seeing the same opaque cursor again.

## Entry points

| Input | Decision and effect |
| --- | --- |
| Startup, Rex reconnect or settings reload | Only the locked watcher recovers launches and reconciles reservations. A one-shot refresh reads activity for labels. Keep uncertain capacity. Recover pending prompts and persisted rollback attempts. Start lease supervision for recorded claims. |
| Task snapshot, tail event or cursor replay | Route by exact channel and root. Recheck local claims against Board before applying queued snapshots. A stale discussion cannot authorize work. |
| Ordinary post, capacity change or retry | Read the root through `dispatchConversation`. Only a current discussion may use the shared checkout. Replays cannot start a second turn. |
| Reply or child transition | Remember reply IDs and each child’s state and epoch. Combine pending changes per child. Deliver privately to an eligible bound parent. |
| Worker ready or claim retry | Validate checkout and review prerequisites. Use the shared claim operation. Check ownership again after checkout and before opening Rex. |
| Managed pane idle or failed resume | Recheck current ownership. Deliver a pending prompt to the verified agent or start fresh in a verified checkout after the old process exited. A read failure retries the exact pane and thread. |
| Agent exit, renewed lease, expiry or reassignment | Agent exit stops renewal. Compare actor, epoch and deadline under the record lock. Close only the affected tab on loss. A prior timer cannot close a replacement. |
| Live status or reconnect snapshot | Verify the pane and compare the report time to both the current turn and last accepted status under the record lock. A new pane starts its own history. |
| Manual close or rejected launch | Confirm absence before marking closed. Preserve the exact IDs of a rejected tab if closing it fails. Retry closure before freeing its slot. |
| Completion, cancellation or cleanup | Archive completed tasks when safe. Stop canceled tasks. Keep ordinary conversations open. Require local confirmation for deletion. |

## Task transitions

| Current root | Action |
| --- | --- |
| Ordinary | Discuss on new post or bound reply in the project checkout. |
| Ready | Check the full assignment, prerequisites and capacity. Claim by ID. |
| Waiting, blocked or failed | Stop and retain the checkout. |
| Claimed here | Require current ownership, assignment and capacity to wake. |
| Claimed elsewhere or different epoch | Stop prior execution. |
| Completed or canceled | Archive on completion, retain on cancellation. |
| Unknown, deleted or unrouted | No launch. |

An open tab belongs to its session and window IDs. Bind a reported harness ID only from the managed pane, matching working directory and recognized agent. Reopen by that ID or read the exact Board history in a fresh session. Generic pane snapshots exclude managed windows.

## Interruption boundaries

The event loop cannot issue a second claim during a synchronous claim call. The watcher saves the reservation with its confirmed actor and epoch. If interrupted before saving, it treats the remote claim as foreign until the task becomes ready. Older inactive reservations without claims, prompts or pending closure can be cleared during reconciliation.

A verified checkout is recorded before opening Rex. A retry checks its repository, path, branch, process use and review commit. A crash before verification leaves the directory for inspection. Board, Rex and the local record have no shared transaction. Recovery uses a sequence of durable steps with narrowly scoped compensation.

| Boundary | Recovery |
| --- | --- |
| Before opening Rex | Verify that the command names an agent program before adding environment settings or saving a launch ticket. Build the command with the Board settings for this binding. Rex starts a wrapper that waits up to 30 seconds for publication. |
| Lost Rex response or interrupted publication | Cancel the unpublished ticket on failure or restart. A delayed wrapper exits without starting an agent. Retry from current Board state. |
| Tab published | New and restored tabs save their IDs and turn state together under the record lock. The wrapper consumes its ticket once under the record lock after checking the tab IDs and any required lease. If the wrapper exits before starting the agent, reconcile the published tab through Rex. |
| Before sending a wake | Record the pane, timestamp and last queued reply ID, reserve capacity and consume the queued notices together. A replay of that reply does not cause another send. |
| Missing send acknowledgement | Keep the reservation. Only newer working or done activity from the verified agent in that pane resolves the uncertainty. Queue later replies separately. Confirmed closure releases the delivery hold without scheduling the uncertain prompt again. |

Activity is evidence of a turn. It cannot prove which text the agent saw. An interruption just before sending can leave a wake undelivered. Retrying automatically could duplicate work.

## Board contract

The [task documentation](https://github.com/vercel/board/blob/main/packages/board/docs/01-board/11-tasks.md) describes promotion, dependency readiness and claim expiry. A failed or canceled child leaves dependents waiting. The [CLI reference](https://github.com/vercel/board/blob/main/packages/board/docs/04-reference/01-cli.md) distinguishes the channel cursor for tail replay from task pagination.

The [CLI claim store](https://github.com/vercel/board/blob/main/packages/board/src/cli/claims.ts) keeps proof by Board, task and profile. The [server](https://github.com/vercel/board/blob/main/packages/board/src/server/tasks.ts) checks epoch, token and expiry on claim writes. The watcher never copies the token. Another local process using the same profile can replace the stored proof between a read and a write. The watcher checks the renewal response too. This cannot make two CLI calls atomic. The [SDK](https://github.com/vercel/board/blob/main/packages/board/docs/04-reference/02-board.md#tasks) accepts explicit epoch and token proof. The CLI keeps the token private, so switching renewal alone to the SDK would require access to that private store.

The wire adapter follows the installed CLI and hosted responses. Treat IDs as opaque even when upstream examples show numbers.
