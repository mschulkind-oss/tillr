---
title: "One exact unblock command per hold class and retry ceiling reset/raise - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - hold-unblock-ergonomics.md
summary: "Four build tasks that bring the partial version shipped in 77b70fb1 up to the design. hue1 fixes how a raised token ceiling is checked, stored and read. hue2 adds the shared holdrules.UnblockCommand resolver. hue3 uses it in tillr drain why. hue4 uses it in tillr-view waiting and the HTTP why API."
---

# Implementation plan: one exact unblock command per hold class, and retry ceiling reset/raise

**Design:** [`hold-unblock-ergonomics.md`](./hold-unblock-ergonomics.md)
**Tree surveyed at:** `a5cb7273` (2026-12-25)

**What wins when sources disagree.** The design wins on behavior. The tree wins on small facts, such as a renamed helper. This plan is advice. Stop and report, without committing, if a named symbol is gone, a new test does not fail first as described, or the work needs a file outside the task.

## Ground truth

**A partial version has already shipped.** The design was surveyed at `b9f002c0` and says "not built". Commit `77b70fb1` (2026-12-24) then added the flags, the `unblock_command` field and `why --fix`. It differs from the design, so these tasks replace parts of it.

| Area | In the tree now | The design requires |
| :--- | :--- | :--- |
| Resolver | `whyUnblockCommand` in [`drain/why.go`](../../tools/tillr-drain/drain/why.go) handles four holds and otherwise copies command text out of `mover` | One `holdrules.UnblockCommand` over 11 classes ([`D-HUE1`](./hold-unblock-ergonomics.md#D-HUE1)) |
| Operator fields | Fills in `--by operator` and a stock reason | `<who>` and `<reason>` |
| `lane-holds-unlanded-change` | Suggests `tillr drain set-aside` | No command |
| Breaker command | Always proposes 30,000,000 when the reason contains `tokens in generation`, a phrase that attempt-only trips also contain | Doubles the current ceiling, only for a token trip ([Section 3.3](./hold-unblock-ergonomics.md#33-exact-rendered-command-for-retry-circuit-breaker)) |
| Raise check | `AuthorizeRetry` in [`drain/retries.go`](../../tools/tillr-drain/drain/retries.go) compares with the default only, with no upper limit | Above the item's current ceiling and at most 150,000,000 ([`D-HUE2`](./hold-unblock-ergonomics.md#D-HUE2)) |
| Raise storage | A new event kind, `drain.retry-token-ceiling`; the last event wins | Fields on two existing events; the ceiling never goes down ([`D-HUE3`](./hold-unblock-ergonomics.md#D-HUE3)) |
| Raise on a design or stage retry | Accepted, then lost: both paths return before the event is written | Works on design retries |
| `--reset-attempts` | Accepted, never stored | Stored on the retry's event |
| `tillr-view` | `waitingRow.UnblockCommand` is filled only from planner JSON, and is printed inside a table cell cut at 512 characters | Filled on every read path ([`D-HUE4`](./hold-unblock-ergonomics.md#D-HUE4)) and printed in full on its own line |

**Two commands in the design are incomplete.** The programs refuse them as written in [Section 2.2](./hold-unblock-ergonomics.md#22-precedence-and-exact-command-per-hold-class). Apply the rule in [Section 2.1](./hold-unblock-ergonomics.md#21-resolver-contract-unblockclass-unblockinput-unblockcommand) that a mandatory flag is never dropped:

- `tillr item apply --store <path>` exits with `apply needs --store <path>, --input <record> and --now <RFC3339>`. Emit `tillr item apply --store '<store>' --input <record> --now "$(date -u +%Y-%m-%dT%H:%M:%SZ)"`.
- `tillr drain workflow check` with no path prints its help and exits 2. Emit `tillr drain workflow check <workflow>`.

## Map

| Path | Change | Task |
| :--- | :--- | :--- |
| `tools/tillr-drain/internal/runhistory/repeated_ending.go` | Cap, `ReadTokenCeilingsForItems`, evaluator wiring | `hue1` |
| `tools/tillr-drain/internal/runhistory/retries.go` | `ResetAttempts` and `TokenCeiling` on `Retry` | `hue1` |
| `tools/tillr-drain/drain/retries.go`, `internal/desk/design_retry.go`, `main.go` | Checks, stored fields, help text | `hue1` |
| `tools/tillr-drain/holdrules/unblock.go`, `unblock_test.go` | New: the resolver and its tests | `hue2` |
| `tools/tillr-drain/drain/why.go`, `drain/why_unblock_test.go`, `why.go` | Resolver inputs, text output; `whyUnblockCommand` removed | `hue3` |
| `tools/tillr-drain/readiness/readiness.go` | Accessor for the latest run and its acknowledgment | `hue4` |
| `tools/tillr-view/waiting.go`, `why_pass.go`, `contract/expects` | Resolver inputs, text output, contract | `hue4` |
| `yolo-packs/tillr/` | Mirror, in the same commit as each source change | all |

## Reuse and traps

- **`holdrules` imports nothing else from its module, and must stay that way.** `faults` and `readiness` import it, so importing them back is a cycle. Copy the quoting rule of `quote` in [`faults/read.go`](../../tools/tillr-drain/faults/read.go), and compare the two in a test outside `holdrules`. Do the same for the strings `escalated` (`alarms.PhaseEscalated`) and `operator-session` (`operatorSession` in `alarms/closed_mover.go`).
- **Use a separate `reasonUnblockClass` map, not a new `Rule` field.** The rows of `holdrules.Rules` are unkeyed struct literals, so a new field breaks every row.
- **Look reasons up through `resolve`.** Recorded reasons carry details, such as `retry-circuit-breaker: …`.
- **Acknowledgments already have owners in the drain:** `desk.AcceptedAck`, `acceptedBuildRetryCommand` (`drain/retry_brief.go`) and `acceptedConflictRetryCommand` (`drain/why.go`). Take the value from them; do not parse it out of a rendered command.
- **Old ceiling events may exist.** Stores used since `77b70fb1` can hold `drain.retry-token-ceiling` events. Keep the kind registered and keep reading it, but stop writing it. This removes nothing from the contract files and adds no kind.
- **Other code writes `drain.verify-triage.reset` with an empty payload.** The reader must accept missing fields.
- **`markWhyRowBehindCutoff` changes `Reason`.** Compute the command before it runs.
- **Alarms are read late in `whyFromPass`.** The rows are built first, so move the alarm read up.
- **The contract's `why` examples may change.** If `TestContractWhyExamples` fails only because `unblock_command` changed, regenerate the examples with `TILLR_CONTRACT_UPDATE=1`; do not edit them by hand.
- **Decode JSON in tests.** Go can escape `<` and `>`, so matching `<who>` in raw JSON can fail.
- **Rewrite these tests to the new behavior; do not relax them until they pass:** `TestWhyUnblockCommandNamesOneExactActionPerObservedHold`, the 20,000,000 event check in `TestAuthorizeRetryClosesBypassedConflictAndReRaisesOnRepeat`, and the raise step in `TestReadCircuitBreakerStatesForItems`.
- **Another plan edits the same code.** `trhg1` and `trhg2` in the [trunk rewrite plan](./trunk-rewrite-hold-guidance-plan.md) also change `holdrules`, `drain/why.go`, `waiting.go` and `why_pass.go`. Either order works. A `trunk-rewritten` row has no `unblock_command` in both plans; keep `recovery` if it is there.
- **Before each commit** run `just format` and `just pack-sync`, and commit the mirror with the source.

**Out of scope:** a `tillr drain unblock` command, stopping a run when it reaches the ceiling, any database schema change, any new event kind, and any change to who owns a hold.

## Tasks

### Task hue1: Check, store and read raised retry ceilings correctly

Implement [`D-HUE2`](./hold-unblock-ergonomics.md#D-HUE2) and [`D-HUE3`](./hold-unblock-ergonomics.md#D-HUE3):

1. Add `MaxCircuitBreakerTokenCeiling int64 = 150_000_000` and `ReadTokenCeilingsForItems` to `repeated_ending.go`. The reader takes the highest value from `token_ceiling` on `drain.verify-triage.reset`, `token_ceiling` on `drain.retry.design`, and `max_tokens` on the old `drain.retry-token-ceiling`. It limits the result to the range from the default to the cap. `ReadCircuitBreakerStatesForItems` uses it in place of its own query.
2. In `AuthorizeRetry`, check the raise before any branch can return. Refuse a negative value, a value at or below the current ceiling, and a value above the cap. The second refusal names the current ceiling and, below the cap, the next value to try: `min(2*current, cap)`.
3. Store `reset_attempts` and `token_ceiling` in `resetFields` for a build retry, and as `ResetAttempts` and `TokenCeiling` on `runhistory.Retry` for a design retry. Omit unset fields. Stop writing `drain.retry-token-ceiling`.
4. When the retry goes to `authorizeStageRetry`, refuse both flags with a usage error. The run it names never started, and that path returns before either value is stored, so accepting them would lose the request silently. Check before the `run-release-failed` branch releases the lane.
5. Update `retryHelp` in `main.go` with the bounds. Leave plain `retry`, the duplicate-retry refusal and the `--re-gate` refusals as they are.

Write the design-retry test first. It fails today because the raise is lost.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/runhistory ./internal/desk ./drain . -run 'Test.*(CircuitBreaker|TokenCeiling|AuthorizeRetry|AuthorizeDesignRetry|RetryHelp|RetryFace|Contract)' && just pack-sync-test`
- **Criteria:**
  - **c1:** A test in `tools/tillr-drain/drain` authorizes a build retry with `ResetAttempts` and `RaiseTokenCeiling: 30_000_000`. It asserts that the `drain.verify-triage.reset` payload has `"reset_attempts": true` and `"token_ceiling": 30000000`, and that no `drain.retry-token-ceiling` event is written.
  - **c2:** A test in `tools/tillr-drain/drain` or `tools/tillr-drain/internal/desk` authorizes a design retry with the same two values. It asserts that the `drain.retry.design` payload carries both and that `ReadCircuitBreakerStatesForItems` then reports a ceiling of 30,000,000.
  - **c3:** Tests in `tools/tillr-drain/internal/runhistory` show that the ceiling stays at 30,000,000 after a plain retry and after a later, lower recorded value; that an old `drain.retry-token-ceiling` event still counts; that empty payloads are accepted; and that a recorded value above 150,000,000 reads as 150,000,000.
  - **c4:** Tests show usage errors, with nothing written, for a negative raise, a raise equal to the current ceiling after an earlier raise (naming that ceiling and the next value), a raise above 150,000,000, either flag with `--re-gate`, and either flag on a stage retry.
  - **c5:** A test shows that a plain `retry` still starts a new breaker generation, that its payload has neither new field, and that a duplicate retry of the same run is still refused.
  - **c6:** No event kind, table or column is added, `drain.retry-token-ceiling` stays registered, and the retry help states both bounds.

### Task hue2: Add the shared hold unblock command resolver

Implement [`D-HUE1`](./hold-unblock-ergonomics.md#D-HUE1) in a new `tools/tillr-drain/holdrules/unblock.go`, with no caller yet:

1. Add `UnblockClass` with the 11 named classes, `UnblockInput` with the fields in [Section 2.1](./hold-unblock-ergonomics.md#21-resolver-contract-unblockclass-unblockinput-unblockcommand), `UnblockClassFor` and `UnblockCommand`.
2. List every key of `holdrules.Rules` in `reasonUnblockClass`, including the automatic ones. The table in [Section 2.2](./hold-unblock-ergonomics.md#22-precedence-and-exact-command-per-hold-class) assigns the classes; a reason it does not name is `UnblockClassAutomatic`.
3. Follow the table's order: circuit breaker first, then any input with `FaultSeq > 0`, then the class of the reason.
4. Use the two completed commands from [Ground truth](#ground-truth).
5. When a value is missing:
   - store, root, lost tip or current tip: use `<store>`, `<root>`, `<lost>` or `<current>` where the command requires the flag;
   - run ID on a retry command: return `""`, because a retry must name the run it replaces.
6. For the breaker, use `BreakerTrippedBy` and `BreakerTokenCeiling` when set. Otherwise parse the text that `CircuitBreakerState.Reason()` writes, `… tokens in generation (ceiling: <n> attempts / <m> tokens)`. A token trip is one where the token count is at or above `<m>`.

Internal structure is the builder's choice. The rendered strings are not.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./holdrules . -run 'Test.*(Unblock|Contract)' && just pack-sync-test`
- **Criteria:**
  - **c1:** A test in `tools/tillr-drain/holdrules/unblock_test.go` fails when a key of `holdrules.Rules` has no entry in `reasonUnblockClass`, when an entry has no matching rule, or when a class is not one of the 11.
  - **c2:** Table tests compare the full command string for every class and case listed for the resolver in [Section 4.2](./hold-unblock-ergonomics.md#42-required-unit-tests-d-hue5), including each case that returns `""`.
  - **c3:** Breaker tests cover an attempt trip, a token trip at 15,000,000 (raise to 30,000,000), one at 30,000,000 (raise to 60,000,000), one at 100,000,000 (raise to 150,000,000), one at the cap (`--reset-attempts` only), a trip on both, and both acknowledgments. They repeat the attempt and token trips with only the recorded reason text, and the attempt trip proposes no raise.
  - **c4:** Tests show that an active fault wins over the reason's own class, that the breaker wins over an active fault, that a fault reason without a sequence returns `""`, and that no command contains `--all-matching` or `git reset`.
  - **c5:** Tests show that a value containing a single quote is quoted exactly as `faults.Hold.ClearCommand` quotes it, that a missing required store gives `<store>`, that a retry without a run ID returns `""`, and that `<item>` never appears when the item is known.
  - **c6:** A test outside `holdrules` compares the phase and mover strings with the values the `alarms` package produces, and `holdrules` still imports no other package of the module.

### Task hue3: Show the shared unblock command in `tillr drain why`

Use the resolver for the planner's rows, as [Section 4.1](./hold-unblock-ergonomics.md#41-structured-field-and-untruncated-text-rendering-d-hue4) says:

1. In `whyInternal`, build `UnblockInput` from the facts the planner holds: fault, condition, breaker state, latest finished run and its acknowledgment, wait, conflict, question state, backend alarm and rewrite tips. Read breaker states once for all held rows, not once per row.
2. Delete `whyUnblockCommand` and its copying of commands out of `mover`. This also removes the `set-aside` suggestion for `lane-holds-unlanded-change`. The `mover` text itself does not change.
3. In `whyFace`, print `  unblock: <command>` in full under every held row that has one, in the queue output and the single-item output.
4. Keep `why --fix`. It prints the same command. Change its help to say that text in angle brackets must be replaced before running.
5. Update the `why` text in the [`tillr-drain` README](../../tools/tillr-drain/README.md).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `hue1`, `hue2`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain . -run 'Test.*(WhyUnblock|WhyFix|WhyForItem|WhyFolds|ConditionWhy|Contract)' && just pack-sync-test`
- **Criteria:**
  - **c1:** `drain/why_unblock_test.go` is rewritten to drive the `why` read against a store, and asserts the exact `unblock_command` for a token breaker trip, a durable fault with its sequence, a blocked item, a condition wait, a paused intake source and a retryable `conflict-whale`.
  - **c2:** The same file asserts that `lane-holds-unlanded-change`, a live open question, an open dependency and an automatic wait have no `unblock_command` key in JSON and no `unblock:` line in text.
  - **c3:** A test records a raise to 30,000,000, trips the breaker on tokens again, and asserts that the row proposes `--raise-token-ceiling 60000000`. It then passes that value to `AuthorizeRetry` and asserts that the retry is accepted.
  - **c4:** A test runs `tillr-drain why` for the queue and for one item with a command longer than 512 characters, and asserts that both print the whole command, including `--by <who> --why <reason>`.
  - **c5:** A test asserts that `why --fix` prints the row's `unblock_command` and still fails, naming the mover, when there is none.
  - **c6:** For each command form the resolver can return, a test in `tools/tillr-drain` or `tools/tillr-item` asserts that the owning program accepts its subcommand and flags once the placeholders are filled in.
  - **c7:** `whyUnblockCommand` no longer exists, `mover` texts are unchanged, and the existing `why` performance tests pass.

### Task hue4: Show the shared unblock command in `tillr-view` waiting and why

Fill and print the command on the paths that do not run the planner:

1. **History:** in `assembleWaitingRows`, call the resolver when the row is appended, after every override, using the faults, conflicts, states, conditions and latest run it already reads. A row that an active run has turned into `moving` gets no command.
2. **Recorded pass:** in `whyFromPass`, read faults with `faults.ReadForItems` inside the existing read transaction, read alarms before building rows, and pass both to `whyPassRecordedRow` with the latest finished run.
3. **Acknowledgment:** `tillr-view` cannot import `runhistory`. Add one exported accessor on `readiness.History` that returns an item's latest run and the acknowledgment a retry of it needs, from the `latest`, `judged`, `gateFailed` and `unjudged` data already loaded.
4. **Live and planner fallback:** keep the planner's value. `normalizeWaitingMover` must not change it.
5. **Text:** in `printWaitingWithQuiet`, take the command out of the mover cell and print `  unblock: <command>` in full below the row. Table lines keep their 1024-byte limit; the `unblock:` line is not a table line.
6. Add the `holdrules` symbols used here to [`contract/expects`](../../tools/tillr-view/contract/expects) and to [`contract/readers/holdrules.txt`](../../tools/tillr-drain/contract/readers/holdrules.txt).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `hue3`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Test(Waiting|Why|Contract|AlarmWaiting)' && go -C tools/tillr-drain test ./readiness . -run 'Test.*(RetryAck|Contract)' && just pack-sync-test`
- **Criteria:**
  - **c1:** Tests assert the exact `unblock_command` in `waiting --history` JSON for a breaker trip, a durable fault, a blocked item, a condition wait and a paused intake source, and no such key for an automatic wait or an item with an active run.
  - **c2:** Tests built on `whyPassHarness` assert the same cases for `GET /api/v1/why` from a recorded pass, including the exact fault sequence, and the latest run where the decision recorded none.
  - **c3:** A recorded-pass test asserts that a closed backend gets the `probe-backend` command only when its alarm is escalated to `operator-session`, and that the alarm's own command text never appears in `unblock_command`.
  - **c4:** Tests assert that live `waiting` and the planner fallback return the planner's `unblock_command` unchanged.
  - **c5:** A test prints `waiting`, live and with `--history`, for a command longer than 512 characters, and asserts one full `unblock:` line below the row, no command in the mover cell, and table lines still under 1024 bytes.
  - **c6:** A test in `tools/tillr-drain/readiness` covers the accessor for a run with a failed gate, a run cut short without a verdict, and a run that needs no acknowledgment.
  - **c7:** Existing row fields and summary counts are unchanged, and the contract and pack mirror checks pass.
