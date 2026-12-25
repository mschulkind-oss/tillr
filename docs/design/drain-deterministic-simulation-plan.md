---
title: "Build plan: replay drain recovery at controlled boundaries"
status: accepted
stage: DECIDED
stage-since: 2026-12-14
next: "Restore drain/dst_delivery_test.go and its schedule-selector wiring in rc1, then run bounded fresh schedule exploration under a separately declared manifest."
depends-on:
  - ./drain-deterministic-simulation.md
tags: [tillr, correctness]
---

# Build plan: replay drain recovery at controlled boundaries

**Written against `6de28191c`, 2026-12-14.** [Approved design](./drain-deterministic-simulation.md),
[campaign B5 and B6](../archive/reliability-campaign.md#b5-shared-deterministic-simulation-and-replay).
Start with [task 1](#task-1-fixed-git-receipt-replay). No production change.

**Gap confirmed by inspection:** `rg 'Fuzz.*Schedule|Replay.*Schedule|Schedule.*Replay|internal/dst' tools/tillr-drain -g '*.go'`
returned no matches. The two restart tests below own separate scripts. Neither accepts a saved list of turns.
The [roadmap](../roadmap.md) already orders fixed replay before generated schedules.

**Precedence:** the design wins on behavior. Follow the tree for cosmetic drift only and report it in the
commit and handoff. This map goes stale first. Never change product behavior to fit it. Directions below
are constraints unless labeled advice. Local names and private data structures are cheap; use slices for
ordered facts so a map iteration cannot pick a winner.

## Map and fences

Relative to [tools/tillr-drain](../../tools/tillr-drain/). **Only** the rows for the dispatched task,
plus their generated counterparts under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/`.
The last three rows give repository paths. New files in `internal/dst` are importable test support;
only test files import that package. No public API, production imports or new dependency.

| Task | File | Change |
| :--- | :--- | :--- |
| 1 | `internal/dst/doc.go` | New package, architecture declaration |
| 1, 2, 7 | `internal/dst/replay.go` | New case, action, observation, result and single driver |
| 1, 2, 7 | `internal/dst/replay_test.go` | New exact replay, divergence and selector controls |
| 1, 3 | `internal/dst/observe.go` | New shared committed-event cursor and lane snapshots |
| 1, 2, 4, 7 | `drain/dst_receipt_test.go` | New Git cases, adapter and receipt checks in `drain` |
| 1 | [drain/resume_settlement_test.go](../../tools/tillr-drain/drain/resume_settlement_test.go) | Receipt test entry, child claim observation, fixture setup extraction only |
| 2, 7 | `internal/dst/artifact.go` | New run manifest, exact load, trace comparison, evidence output |
| 2 | `internal/dst/progress.go` | New bounded recovery rounds and independent verdicts |
| 2 | `internal/dst/progress_test.go` | New oracle and fairness controls |
| 3 | `drain/dst_hook_test.go` | New `drain_test` adapter and fixed hook case |
| 3 | [drain/hook_completion_test.go](../../tools/tillr-drain/drain/hook_completion_test.go) | Restart test entry and cancellation witness only |
| 4, 7 | `drain/dst_delivery_test.go` | New wake, tick, replayed segment and competing claim cases |
| 5, 7 | `drain/dst_collect_test.go` | New collection barriers and schedules |
| 6, 7 | `drain/dst_owner_test.go` | New conflict, handoff, answer and stale-plan schedules |
| 6 | [drain/worker_ruling_test.go](../../tools/tillr-drain/drain/worker_ruling_test.go) | Extract shared build-verify setup through queued completion |
| 6 | [drain/amendment_test.go](../../tools/tillr-drain/drain/amendment_test.go) | Extract shared no-workflow setup through pending candidate |
| 7 | `internal/dst/reduce.go` | New legal reduction over resolved actions |
| 7 | `drain/dst_schedule_fuzz_test.go` | New schedule target, fixed corpus reader and replay entry |
| 7 | `drain/testdata/dst/<case-id>.json` | New resolved cases for promoted regressions, one file per confirmed defect |
| 7 | `drain/testdata/fuzz/FuzzDSTSchedule/<hash>` | New retained Go inputs for those defects only |
| 7 | [README.md](../../tools/tillr-drain/README.md#test) | Fixed checks, targeted reproduction and opt-in exploration |
| 7 | [docs/archive/reliability-campaign.md](../archive/reliability-campaign.md) | B5/B6 commands, evidence, limits and uncovered work |
| 7 | [docs/design/drain-deterministic-simulation.md](./drain-deterministic-simulation.md) | Replace the unbuilt claim and stale next step with verified scope |
| 7 | [docs/design/drain-deterministic-simulation-plan.md](./drain-deterministic-simulation-plan.md) | Record build state only after the named gates pass |

## Reuse and traps

- [TestArchitecture](../../tools/tillr-drain/architecture_test.go) checks ordinary, test and external-test
  imports. Put `// tillr-arch: layer=0` above the package comment, like
  [statepartitiontest](../../tools/tillr-drain/internal/statepartitiontest/doc.go). No import of `drain`,
  the module root or another drain internal package from `dst`. No child builds there. Keep `Loop`,
  `Decision`, Git, charter assertions and shell commands in the adapters. No bridge or allowlist edits.
- [TestMain](../../tools/tillr-drain/drain/committed_events_main_test.go) sets the loop stand-in and
  sibling environment. [buildRecoveryLandingTools](../../tools/tillr-drain/drain/recovery_landing_test.go)
  builds land/item once and mutates PATH. [continuationRunBin](../../tools/tillr-drain/drain/resume_precision_test.go)
  builds the runner per call. Retain `declareSiblingInputs`, `continuationShell` and its capability files.
  Reuse binaries across fresh fixtures in the same test, never stores or loops. Use sequential
  `t.Run` children for the two executions so teardown (including the hook PATH sentinel) finishes
  before the next setup. Require both results; a filtered-out execution is not a matching trace.
- [store.Reader.Events](../../tools/tillr/store/read.go) returns [event.Event](../../tools/tillr/event/append.go)
  with `Seq`, object, payload and time. [eventsAfter](../../tools/tillr-drain/drain/terminal_item_test.go)
  drops sequence numbers; [notification parity](../../tools/tillr-drain/drain/trigger_notify_test.go)
  sorts events. Neither is a replay comparator.
- In one `OpenRead` / `ReadTx` per observation, read `r.Events(cursor)`, require strictly increasing
  sequences, project only relevant kinds but advance to the last **read** sequence on successful capture.
  Keep the cursor across loop replacement. Read item rows and [run.ReadLaneEpoch](../../tools/tillr-run/run/machines.go)
  there too. Retain missing versus free, state, retention, epoch, owner, NULL versus finite expiry and
  [release causes](../../tools/tillr-drain/drain/examination_release_test.go). Close before the next turn.
  Snapshot pending work via [readPending](../../tools/tillr-drain/drain/planner_bridge.go) inside the
  internal adapter only. Never hold a read transaction across a paused writer.
- [mustPlan and drainOwned](../../tools/tillr-drain/drain/pass_test.go) execute real work. `passPlans`
  can run housekeeping; never use it as a passive observer. At plan turns save the selected
  [planned application](../../tools/tillr-drain/drain/pass.go), including item, action, reason, seat,
  run, lane and wait. Where a read-only mover probe is needed use [WhyForItem](../../tools/tillr-drain/drain/why.go)
  with the fixture's `Pass`, policy and offered lanes as in the [retry harness](../../tools/tillr-drain/drain/planner_retry_fuzz_test.go).
  Record the row's decision and mover, not its formatted prose. Mark other turns `not-requested`;
  never substitute a later plan for the one applied.
- [scanAndGate](../../tools/tillr-drain/drain/settle_judge.go) launches a goroutine. Wait for
  `examinations.Wait()` and a pending completion. [scanAndLand](../../tools/tillr-drain/drain/judge_landing.go)
  runs the land operation synchronously, including release, then queues the result. Durable settlement
  can precede [drainCompletionsCount](../../tools/tillr-drain/drain/completion_handoff.go). Separate
  the effect, queue observation and count consumed; never make consumption the commit timestamp.

## Common execution contract

**Each task:** one commit, serial in the assigned checkout. Run these preconditions at the root, then
check the previous task's gate. Require a clean tree, configured identity and the named starting files.

```bash
test -z "$(git status --porcelain)"
git merge-base --is-ancestor 6de28191c HEAD
git config user.name && git config user.email
export GOMAXPROCS=1
export TILLR_DST_REVISION="$(git rev-parse HEAD)" TILLR_DST_GIT_VERSION="$(git --version)"
```

**Stop and report without committing** on someone else's changes, missing seam, wrong red, out-of-fence
need, unrelated gate failure or new behavior question. Return only a new contract to design. A missing
symbol in a test-first command below is the specified initial red **for new code only**. Prove the test
can also fail semantically with its negative control. Never count compilation failure as defect evidence.

**Gates for every task:** rerun its red command green, then the following. Format changed Go files with
`gofmt -w` before mirroring. Review untracked files as well as the diff. The path fence is manual
(tier 3); architecture and mirror checks are mechanical. Commit only named files and matching mirrors
with the message given. Never edit the mirror by hand.

```bash
just pack-sync tillr-drain
go -C tools/tillr-drain test . -run '^TestArchitecture$' -count=1
go -C tools/tillr-drain test ./internal/dst -count=1
go -C tools/tillr-drain test ./drain -run '^TestSiblingBuildInputsCoverEveryChildProgram$' -count=1
go run -C tools/tillr ./cmd/pack-sync-check
just format --check
git diff --check && git status --short
```

**Report each time:** commit, exact red and green commands/results, case IDs, reached boundaries,
first failing assertion and turn for controls, exclusions, any cosmetic drift. Precommit runs describe
HEAD plus the candidate diff; rerun on clean committed source before claiming revision-bound evidence.

### Driver and evidence contract

- In `dst`, use a versioned `Case` and `Action{Actor, Op, Arg string; Round int}`. The case contains
  schema version 1, scenario and fixture version, starting inputs and scope, actor aliases, allowed
  fault boundaries, limits, ordered actions, expected checks and per-item goals. Fixed cases are Go
  literals in the adapter, serialized like generated ones. No closures, absolute paths or executable
  strings in saved actions. Resolve arguments only through the fixture's closed vocabulary.
- One `dst.Replay` drives actions. Use `Start(context.Context) (Observation, error)` and
  `Step(context.Context, Action) (Observation, error)` on the effectful adapter. Pass pure
  `Enabled(Observation) []Action` and `Check(Case, []Turn) []Finding` separately. Observations contain
  copied data only. Carry adapter-specific facts as typed JSON payloads, decoded by that adapter's
  check, never a pointer to the live fixture. Register cleanup in the test before calling `Replay`.
  Require exact action and arguments at each turn; no replacement, skipping or suffix after a failure.
  Record setup, then one-based turns. `Result` exposes `Outcome`, `Code`, `Turn`, `Turns` and the
  resolved case. `Turns` excludes setup and includes observed barriers, not just intended instructions.
- A turn records actor/action, logical time, observed barrier, ordered event delta, item/run and lease
  relationships, pending evidence, planner observation, delivery and completion state, durable effects
  and named check results. The driver alone appends. Callbacks return immutable facts through channels;
  no concurrent writes to the trace. Check safety immediately, including after the final action.
- Compare **two fresh executions**, in order, at the first differing projected field. Include the
  outcome and first failed check, reason and turn. Map raw IDs and process identities bijectively to
  roles by observed creation and reference, keeping repeated references and distinct successors distinct.
  Validate raw values before aliasing. Keep raw sequences and project relative event positions; exclude
  incidental path prefixes, wall timestamps, timing spans and unobserved telemetry only. No sorting,
  deduplication or replacing all unknown identities with one token.
- Use `pass`, `safety`, `progress`, `setup`, `driver` and `unverified` as disjoint outcomes. Missing
  required facts, unsupported versions, uncontrolled divergence and unmet recovery assumptions never pass.
  A reproduced violation still fails. Keep the original on replay disagreement. Do not label a helper
  fatal, tool exit, timeout or malformed replay a product stall.
- Use cancellable contexts and a wall watchdog around waits. Register teardown before launching work:
  cancel, unblock any outstanding barriers exactly once, stop and join actors, kill only owned children
  if necessary, wait exactly once, close stores/files, then let fixture cleanup remove scratch. Use
  `exec.CommandContext` for the child and [proctest](../../tools/tillr/proctest/proctest.go) for owned
  descendants. No `Fatal` in background callbacks. Persist the last started turn before a helper can
  abort. Test abort at a blocked barrier and a child error. Wall time never advances the schedule.

## Tasks

### Task 1: fixed Git receipt replay

**Independent. Do not re-open:** “The item must still be queued without a verdict” after replacement
reaps and reconciles. Both histories use a deliberately removed workflow. The interruption is **after**
publication, before settlement. Only selected coordinator steps restart.

**Test first:** in [the receipt test](../../tools/tillr-drain/drain/resume_settlement_test.go) retain
its original body as a working reference until ported. Use this entry in its place. Remove imports
used only by the old body. Red: undefined `replayReceipt`.

```go
func TestResumeRestartAfterLandingReceipt(t *testing.T) {
    tools := buildRecoveryLandingTools(t)
    runner := continuationRunBin(t)
    for _, name := range []string{"ordinary", "resume"} {
        t.Run(name, func(t *testing.T) {
            got := replayReceipt(t, tools, runner, name)
            if got.Outcome != "pass" {
                t.Fatalf("%s: %s at turn %d: %s", name, got.Outcome, got.Turn, got.Code)
            }
            want := 11
            if name == "resume" { want = 14 }
            if len(got.Turns) != want {
                t.Fatalf("%s: got %d turns, want %d", name, len(got.Turns), want)
            }
        })
    }
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^TestResumeRestartAfterLandingReceipt$' -count=1 -v
```

**Change:** task 1 rows only. Implement the fixed path of the driver, observed facts, immediate checks,
exact order and comparison. `replayReceipt` runs twice from new fixtures and returns the compared result.
Retain the original subtest names, child entry and all assertions. Do not add generation, a reducer,
background coordinators or a second receipt harness. Log the resolved case, revision, actual trace and
first difference on failure. Keep task 1 in memory; task 2 adds the archive and fair-round evaluator.

| Turn in order | Adapter action and independently required facts |
| :--- | :--- |
| `dispatch` | Extract a runner-accepting helper from `continuationDispatchFixtureWithWorkflow`; keep the existing signature for other callers. Use `orphaned=false`, `keepWorkflow=false`, item `item-a`, lane `lane-1`. Record the real initial plan and the workflow override before `applyPlan`. Run the original shell command through `useContinuationProcess`. |
| `examine-first`, `advance`, `resume` (resumed case only) | Use `settleContinuation` and require done, no gate/land. Advance `steps.at` by exactly one second. Use [Resume](../../tools/tillr-drain/drain/resume.go) with the same request and ID. Require `Resumed`, same run, examination reopened. Preserve the fixture's separate fixed loop clock. |
| `settle` | Use `pendingTerminalFixture.recoveryLandingLoop`, set both `gateLand` active flags without starting coordinators, then `settleContinuation`. Capture actual ready candidate, base, head, head tree and run. |
| `gate`, `consume-gate` | `scanAndGate`, join, observe the queue, then drain once. `recoveryLandingSteps.Gate` supplies `fixture-verdict` pass bound to base and tree. Verify event and candidate identity. This is not the gate suite. |
| `publish-exit` | Re-exec `^TestResumeReceiptPublisher$` with the existing five receipt variables and `TILLR_DRAIN_SKIP_EAGER_BINS=1`. After real `claimCandidateLand` check examiner identity and lane owner before `Steps.Land`. Parent waits for successful exit; verify examiner PID against the actual child, same run, unbounded leased lane, queued item and zero verdicts. Capture tip and tree now. |
| `replace`, `reap` | New recovery loop on the same paths, install `receiptRestartSteps` for its pre-verdict lease check. Require `reapDeadAndExpired` to reap, last release cause `laneReleaseReap`, idle unowned lane, pending gated candidate intact, no examiner, not done. Record `isCandidateLandEligible` as an observation, not authorization to schedule the scan. |
| `reconcile-pending` | Call `reconcileLandedItems`. Require queued and no verdict again (`receipt.pending`), no change to publication. |
| `scan-land`, `consume-land` | Real landing scan, queued result, then drain exactly one completion. Require `LoopResult.Landed == 1`, one matching verdict, landed state and idle unowned lane. |
| `reconcile-final` | Repeat reconciliation. Require the same final effects and unchanged tip. |

Use the original command literals, selected by fixture ID only:

```sh
echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate
[ "$TILLR_SESSION_MODE" = resume ] || kill -TERM $$; echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate
```

- At gate consumption, project the four original kinds for that run. Ordinary: `candidateReadyKind`,
  `candidateGatedKind`. Resumed: `examinationDoneKind`, `run.ResumeKind`, then those two. No synthetic
  orphan, extra dispatch or new attempt. Mark both `controlled-no-workflow`, not reachable default
  planner histories. Keep generated variations under that label until an unmodified production path
  demonstrates the prefix.
- From exit onward require exactly one `landings` row and one `land.landing` event globally in this
  isolated store. Join [landing payload](../../tools/tillr-land/land/landing.go) and row on landing,
  item, run, verdict, result, base/head, `trunk_after`, `gated_tree` and `landed_tree`. Check actual
  Git tip and tree against both, and only here require candidate tree equality
  ([concurrent landing exception](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch)).
  Bind [item verdict](../../tools/tillr-item/item/verdict.go) by item, frozen criterion and
  [composeVerdict](../../tools/tillr-loop/loop/loop.go) evidence `run:<id>`, `head:<sha>` and
  `evaluated_head`, not a fictitious top-level run field. Require no duplicate effects at any prefix.
- Unit controls: swap two observed events, repeat one, drop the lease witness, change a run reference
  and request a disabled turn. Require a specific mismatch or missing evidence; paths/PIDs alone may vary.

**Gate in addition to common gates:**

```bash
go -C tools/tillr-drain test ./drain -count=1 -run '^(TestResumeRestartAfterLandingReceipt|TestRestartAfterLandingReceiptBeforeSettlement|TestResumeReopensExaminedAttemptAndSettlesOnce)$'
```

**Commit:** `test(drain): replay ordinary and resumed landing receipts through one driver`

### Task 2: preserve failures and check bounded recovery

**After 1. Do not re-open:** “Replay uses the resolved actions” and “New entrants join the next round.”
A repeated attempt is not a verdict. No production deadline follows from these test bounds.

**Test first:** `internal/dst/progress_test.go`, package `dst`, import `testing`. Red: undefined
`Progress` / `CheckProgress`. Supply observed facts, not precomputed pass/fail.

```go
func TestDSTProgress(t *testing.T) {
    for _, tc := range []struct{ name, want string }{
        {"missing-plan", "unverified"}, {"no-move", "progress"},
        {"deferred", "continue"}, {"bound", "progress"},
        {"unfair", "unverified"}, {"owner", "pass"},
        {"absent-owner", "progress"}, {"finished", "pass"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            p := Progress{Round: 1, Bound: 2, PlanRequired: true, PlanSeen: true,
                Offered: []string{"claim"}, Served: []string{"claim"}}
            switch tc.name {
            case "missing-plan": p.PlanSeen = false
            case "no-move": p.Offered, p.Served = nil, nil
            case "bound": p.Round = 2
            case "unfair": p.Served = nil
            case "owner", "absent-owner":
                p.AllowedWait, p.Cause, p.Mover = "owner", "conflict-a", "owner"
                if tc.name == "owner" { p.CanAct = []string{"owner"} }
            case "finished": p.Reached = true
            }
            if got := CheckProgress(p); got != tc.want {
                t.Fatalf("got %s, want %s", got, tc.want)
            }
        })
    }
}
```

```bash
go -C tools/tillr-drain test ./internal/dst -run '^TestDSTProgress$' -count=1
```

**Change:** task 2 rows. Evaluate each case item, including omitted items, against independent goals.
The fixture supplies a roster and available capabilities. The adapter reports actual effects, plans,
commands, actors served and durable causes. The oracle must not use `isCandidateLandEligible`, a
planner decision, `PendingCheckoutLanes` or the selector's output alone as proof of success.

- Assign a maximum of eight recovery rounds for each fixed case here and below. At the last fault,
  release withheld deliveries and service controlled deadlines by recorded actions. Freeze eligible
  participants at round start in fixture order. Offer each one turn, record any intervening loss of
  eligibility and its cause; new entrants wait for the next round. No new faults. For Git use
  `replace → reap → reconcile-pending → scan-land → consume-land → reconcile-final`, one newly
  enabled turn per round. Keep the final idempotence probe even when the goal is already visible.
- Before the bound, allow a deferred claim with an executable next turn. At quiescence or the bound
  require every specified effect or an explicitly allowed wait backed by a matching unresolved durable
  cause and capable participant. The owner-answer action must exist and work in its release control.
  A required missing planner row, unavailable dependency, blocked script, unserved actor or watchdog
  means incomplete evidence. With assumptions met, no move, an impossible mover or exhausted bound is
  a progress violation. Check safety first. Add two-item, late entrant, lost eligibility, repeated
  deferral then success, unfair schedule, missing cause and safety-before-progress tests.
- Serialize typed structs as JSON. Case ID = SHA-256 of canonical `encoding/json` bytes of the
  versioned resolved case (ordered slices, normalized empty collections, no run metadata or ID field).
  Reject unknown fields, unsupported versions, bad argument types, invalid limits, trailing values and
  ID mismatches before executing. Persist attempted action and partial trace on interruption.
- Record revision, dirty/diff identity, OS/arch, Go and adapter tool versions, runtime parallelism,
  corpus digest, generator version, raw bytes in hex or `fixed`, step/fault/round limits and assertions
  alongside the case. Supply revision and Git version from the caller, never by invoking Git in Core.
  Use `TILLR_DST_REVISION` and `TILLR_DST_GIT_VERSION`; Git version is inapplicable to hook runs.
  Ordinary test runs without provenance still exercise assertions; mark provenance unavailable and
  exclude them from campaign evidence. Do not capture the ambient environment wholesale.
- Default to test logs for failures. With `TILLR_DST_OUT` set, write a unique private run directory
  per invocation: `manifest.json`, `case.json`, `trace.jsonl`, `raw.jsonl`, `result.json`. Persist
  inputs before execution, then append each turn and finalize the outcome even for a failed assertion.
  Save raw IDs, payloads, process output and comparisons separately from the projection. Archive write
  failure is a driver failure; preserve any earlier violation. No writes to tracked files on a green run.
- Add `TestDSTReplayReceipt` as a loader for `TILLR_DST_CASE` (skip only this opt-in entry when unset).
  Use the same adapter and case validation as fixed replay. Compare to the adjacent saved trace on the
  same revision and fixture. On a repaired revision evaluate intended checks and report first changed
  turn without replacing earlier evidence. Test a JSON round trip, first mismatch, wrong fixture,
  corrupt ID and same failure at a different turn. An action unavailable on exact replay is divergence.

**Gate:** use a fresh artifact directory outside the checkout. Verify the case round trip and the
[receipt mutation](#mutation-evidence). Keep the exported variables for later evidence runs. A fixed
entry must still execute both fresh runs when no archive is requested.

```bash
export TILLR_DST_GIT_VERSION="$(git --version)"
export TILLR_DST_OUT="$(mktemp -d)"
go -C tools/tillr-drain test ./drain -run '^TestResumeRestartAfterLandingReceipt$/^resume$' -count=1
casefile=$(find "$TILLR_DST_OUT" -name case.json -print -quit)
test -s "$casefile" && TILLR_DST_CASE="$casefile" go -C tools/tillr-drain test ./drain -run '^TestDSTReplayReceipt$' -count=1 -v
```

**Commit:** `test(drain): retain resolved traces and check fair recovery rounds`

### Task 3: replay the non-Git hook through the same driver

**After 2. Do not re-open:** “Cancellation does not demonstrate process death.” One hook call is a
fixture assertion, not a Core guarantee. Preserve [the existing test](../../tools/tillr-drain/drain/hook_completion_test.go)
name and use its body as the porting reference. Red: undefined `replayHookMove`.

```go
func TestHookCompletionRestartAfterMove(t *testing.T) {
    got := replayHookMove(t, `echo '{"state":"confirmed","reason":"evidence checked","resolves_via":"doc:evidence.md"}'`)
    if got.Outcome != "pass" {
        t.Fatalf("hook move: %s at turn %d: %s", got.Outcome, got.Turn, got.Code)
    }
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^TestHookCompletionRestartAfterMove$' -count=1 -v
```

**Change:** task 3 rows, `package drain_test`. Call `hookFixture(t, answer, true)` separately per
execution. Preserve its Git sentinel, real item utility, scripted adapter, staged plain directory,
[fixed steps clock](../../tools/tillr-drain/drain/loop_test.go), `lane-1`, `ExitWhenDrained` and
`BackoffBase: time.Millisecond`. Use `NoNotify: true`; no intercepted timers inside `Loop.Run`.

1. `run-to-move`: call `drain.NewLoop` with `stopAfterHookMove`. Capture the actual item, run and
   lease observation inside the wrapper. Only after [ProcessSteps.CompleteItem](../../tools/tillr-drain/drain/hook_completion.go)
   returns `true, nil` record the committed move and return `context.Canceled`. Require that witness
   **and** a non-nil loop error. An arbitrary earlier failure is not the interruption.
2. `restart`: new loop and normal steps, same store and paths. Call `Loop.Run` to successful return.
   Compare raw `finding` receipt at both barriers: `confirmed`, `evidence checked`,
   `definition:findings`, `doc:evidence.md`, one confirmed `item.update`, one line `called`.
   At end require one `drain.examined` for the observed run and zero `drain.candidate-ready` events.
   Keep `assertHookReceipt` for independent coverage. Confirm this path does not require a Git field.
3. Run twice with the task 2 comparator; add `TestDSTReplayHook` using the same loader. Reject wrong
   receipt pointer, duplicate confirmation and cancellation before the move in observation controls.
   Never skip the fixed entry because no artifact path was supplied.

**Gate:** include the unmodified plain-directory case, without a Git executable in the adapter.

```bash
go -C tools/tillr-drain test ./drain -run '^TestHookCompletion(RestartAfterMove|PlainDirectory)$' -count=2
```

**Commit:** `test(drain): replay non-Git hook cancellation and restart with shared checks`

### Task 4: control delivery, clock and competing examiners

**After 3. Do not re-open:** “Delaying a wake never hides committed data from a scan.”
Test first in `drain/dst_delivery_test.go`, `package drain`, import `testing`. Red: undefined `replayDelivery`.

```go
func TestDSTDelivery(t *testing.T) {
    for _, name := range []string{"scan-before-wake", "wake-before-scan", "fallback",
        "duplicate-resume", "stale-resume", "same-run-successor", "other-run-successor"} {
        t.Run(name, func(t *testing.T) {
            r := replayDelivery(t, name)
            if r.Outcome != "pass" { t.Fatalf("%s at %d: %s", r.Outcome, r.Turn, r.Code) }
        })
    }
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^TestDSTDelivery$' -count=1 -v
```

**Change:** task 4 rows. Keep the fixed receipt case untouched; reuse its action operations and add
named scripts. Distinguish these three mechanisms in the trace:

- **Hint:** after a real commit bind a token to its observed high-water sequence. With no relay running,
  use [triggerNotify.wake and signalWake](../../tools/tillr-drain/drain/trigger.go) on a fixture-owned
  buffered channel installed before `waitForTrigger`. Only here leave `NoNotify` false so the loop reads
  this channel instead of starting the relay. Release one recorded hint, delay it across an independent
  scan, or redeliver the same hint. Coalescing is legal. A scan must see the commit before delivery.
- **Fallback:** separate fresh loop, `NoNotify=true`, no ready competing channel. Reuse
  `TestWaitForTriggerTimerFansOutCoordinatorFallbackWakes` in the [trigger tests](../../tools/tillr-drain/drain/trigger_notify_test.go).
  Block at timer registration; advance injected `Now` by the observed requested duration and send one
  `triggerTimer` tick as separate recorded turns. Assert return and actual coordinator wakes. No sleeps,
  no expiring a NULL lease, no claim of control over SQLite locks, relay jitter, wall timers or the OS.
- **Evidence:** from the resumed case capture actual `run.ResumeKind` bytes, sequence and timestamp.
  Feed the ordered committed history to a private [NewPendingHistoryState and FoldPendingHistory](../../tools/tillr-drain/internal/planner/pass.go).
  Redeliver that exact event immediately and after the next ready candidate, before gating. Require the
  later candidate and segment to survive, no new dispatch and no store change. Pass a non-nil event
  slice (`nil` reads from the store). This tests the production reader, not a second durable append.
  Never push a fabricated `runCompletion` or append stale evidence to the live fixture log.
- For ownership use [TestStaleLandingReleaseKeepsSuccessorsLease](../../tools/tillr-drain/drain/landing_and_candidate_guards_test.go).
  Treat its prepared candidate as controlled setup. Claim, release, reclaim as a distinct examiner,
  replay the old release, then release as the successor. Compare run **and** examiner identity and epoch
  before and after the stale release. Use [foreignOwner](../../tools/tillr-drain/drain/stop_domain_test.go)
  only in serial fixed tests, restore `currentLoopOwner` with cleanup. For the different-run fixture,
  install the successor after free using `run.LeaseLane`, try the stale release and competing claim,
  require the successor unchanged and the claim refused. `LeaseLane` itself can transfer ownership;
  do not use it as the exclusion guard. Exercise `claimCandidateLand` and `releaseExamination`.

**Gate:** additionally retain live relay and real reset regressions. Exercise the stale-release mutation.

```bash
go -C tools/tillr-drain test ./drain -count=1 -run '^(TestDSTDelivery|TestStaleLandingReleaseKeepsSuccessorsLease|TestCandidateReleaseLosesClaimAfterReset|TestWaitForTriggerTimerFansOutCoordinatorFallbackWakes|TestWaitForTriggerWakesOnRelayedStoreChange)$'
```

**Commit:** `test(drain): replay delayed evidence and competing examination releases`

### Task 5: race destructive collection with dispatch

**After 4. Do not re-open:** “A collector may attempt cleanup while a checkout is protected.” Test
first in `drain/dst_collect_test.go`, `package drain`, import `testing`. Red: undefined `replayCollection`.

```go
func TestDSTCollection(t *testing.T) {
    for _, name := range []string{"claim-first", "remove-first", "pending-manual", "pending-periodic"} {
        t.Run(name, func(t *testing.T) {
            r := replayCollection(t, name)
            if r.Outcome != "pass" { t.Fatalf("%s at %d: %s", r.Outcome, r.Turn, r.Code) }
        })
    }
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^TestDSTCollection$' -count=1 -v
```

**Change:** task 5 rows. Use `passFixture`, `ItemWorktrees=true`, `LaneStager` and the real
[dirgc.Run](../../tools/tillr-drain/internal/dirgc/gc.go) with `PendingCheckoutLanes`. The selector
requires a collector and accessible fixture, **not** a free lane. Treat the callback locations below
as one-shot pause points, never a substitute for production protection. Keep every other probe live.

- [TestDirGCKeepsWorktreeStagedAfterSnapshot](../../tools/tillr-drain/drain/ended_item_collect_test.go):
  block `HasLiveProcess` on B after A was queued. Real `applyPlan` and
  [stageAssignedRun](../../tools/tillr-drain/drain/start_stage.go) for A, release collection. Check the
  actual checkout, branch/head and owner survive the locked recheck; clean B disappears.
- Same file, `TestDirGCDefersClaimDuringRemovalUntilNextPass`: block on the second A probe inside the
  lock, try the saved claim, observe refusal without a dispatch. Finish removal, replan, claim and
  stage to the base. Both orders require a usable staged checkout. A single defer is correct.
- [TestDirGCGatedCandidateHandoff](../../tools/tillr-drain/drain/completion_collect_dispatch_test.go):
  use `paritySteps.Run` for the scripted worker (`run.Apply`), then use the recovery fixture's steps
  for gate and landing on the item-worktree loop. Do not copy `paritySteps.Land`'s manual receipt insert.
  Run pass/settle/gate, consume gate, then manual `dirgc.Run` or `runPeriodicDirGC` after advancing by
  `dirgc.DefaultPeriodicInterval`. Require idle but pending A preserved and unrelated B removed. Scan
  land and consume its completion, supply the fixture's green ref at the actual tip, then advance and
  collect A. Require one gate and no restage.
- Observe paths with `os.Stat` and actual Git identity, not only the collector's report. Escalate
  callback or report errors separately. Keep the independent reader, live-child and missed-wake tests
  below: [reader ownership](../../tools/tillr-drain/drain/judge_route_test.go) includes the idle interval
  after `run.Apply`; the GC actor uses `actors.GC.Timer`, not the pass fallback tick.

**Gate:** include the locked-recheck mutation.

```bash
go -C tools/tillr-drain test ./drain -count=1 -run '^(TestDSTCollection|TestDirGC.*|TestJudgeCandidateReaderGC|TestBackgroundCollectionExcludesWholeLaneGC|TestRunWorktreeCollectionKeepsEndedItemDirUntilMarkedChildExits|TestGCFallbackCollectsAfterMissedLandCompletionWake)$'
```

**Commit:** `test(drain): replay both collection orders and pending checkout handoffs`

### Task 6: hold auxiliary review across planning and claim

**After 5. Do not re-open:** “Preserve the candidate, prohibit unauthorized dispatch or judgment and
allow legitimate settlement.” Test first in `drain/dst_owner_test.go`, `package drain`, import `testing`.
Red: undefined `replayOwner`.

```go
func TestDSTOwner(t *testing.T) {
    for _, name := range []string{"left-undone", "rewrite", "handoff", "no-workflow",
        "after-plan", "snapshot", "snapshot-handoff", "unblocked-left-undone", "unblocked-rewrite"} {
        t.Run(name, func(t *testing.T) {
            r := replayOwner(t, name)
            if r.Outcome != "pass" { t.Fatalf("%s at %d: %s", r.Outcome, r.Turn, r.Code) }
        })
    }
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^TestDSTOwner$' -count=1 -v
```

**Change:** task 6 rows. Preserve existing tests and their assertions. Use
[item.RecordConflict](../../tools/tillr-item/item/conflict.go) in a real writer, same conflict ID,
item, writer run and text `requires owner decision`. Hold with `owner/owner`, answer with
`answered/build`. Observe both conflict and waiting row; a conflict's own wait is not independent.

- [TestOwnerConflictBeforeAuxiliaryReview](../../tools/tillr-drain/drain/worker_ruling_test.go):
  extract the two-lane `build-verify@v1` setup through the real writer and settlement. Hold the returned
  [receiveHandoffCompletion](../../tools/tillr-drain/drain/completion_handoff_test.go) value out of
  planning (already popped, not yet handled). Capture `PendingLeftUndone` run/head or the
  `recordTestRewriteCall` call identity. Inject the conflict before `takeCompletion` or before
  `finishRunStep` for handoff. In `after-plan`, capture a real unblocked design dispatch plan, insert
  the hold, then **attempt** `applyPlanRecorded` with that same application. A stale claim must decline
  without a new dispatch, lease or generation. Never suppress the attempt because a hold now exists.
- For `snapshot` and `snapshot-handoff`, use the exact setup of `TestDispatchCannotClaimAnOwnerHoldRecordedBeforeVersioning`
  and `TestCompletionHandoffCannotClaimAnOwnerHoldRecordedBeforeVersioning`. Pause `readPassPlansWith`
  after the second completed `ReadTx` as in `planAcrossOwnerHold`. Use `onlyItem=""` or `"item-a"`.
  Record the hold, resume planning, attempt the stale application and verify the recorded decline.
  The snapshot from before the hold is **allowed** to propose dispatch. Only subsequent fresh plans
  must honor the hold. Use relative counts: the handoff already has a writer.
- [TestLeftUndoneRoutesToDesignBeforeVerifyAndSettles](../../tools/tillr-drain/drain/amendment_test.go):
  extract the `run-worker-lu-1` controlled pending candidate through `RecordLeftUndone` and dispatch
  setup. Preserve its no-workflow scope. Replan twice; require `ActionHold/ReasonConflictOwner`, same
  candidate, no gateable candidate, no new examiner and no direct application. Do not simulate a
  consumed workflow release where none exists.
- Allow a workflow `ActionSettle` and launch its real examination as the fixture does. After draining,
  require two fresh held plans, intact evidence and zero new unauthorized dispatch, gate, judgment or
  publication. On each turn check against the conflict's commit sequence and current writer identity.
  `owner.review` rejects fresh design dispatch during the hold. `owner.judge` rejects judging the held
  no-workflow candidate. A missing requested item row is incomplete evidence, never a successful hold.
- Check the held prefix separately as a valid-wait control. For answered cases, actually answer and
  require eligible work to advance within the rounds: a fresh claim recorded for the next
  ordinary/node dispatch, or design review with matching pending evidence. For unblocked controls
  require `ReasonLeftUndoneDesign` on the writer lane or `ReasonRewriteCallDesign` on `lane-2` and one
  dispatch for that request. Do not require completion of the downstream design work.

**Gate:** include both independent owner mutations.

```bash
go -C tools/tillr-drain test ./drain -count=1 -run '^(TestDSTOwner|TestOwnerConflictBeforeAuxiliaryReview|TestLeftUndoneRoutesToDesignBeforeVerifyAndSettles|Test(CompletionHandoff|Dispatch)CannotClaimAnOwnerHoldRecordedBeforeVersioning)$'
```

**Commit:** `test(drain): replay owner conflicts through review claims and handoffs`

### Task 7: explore legal schedules and retain counterexamples

**After 6 and repeatable fixed traces. Do not re-open:** “Save the original failure before reducing
it.” Fresh exploration is a separate job. Input fuzzing can proceed independently; never decode arbitrary
event or report bytes into an internal store history.

**Test first:** `drain/dst_schedule_fuzz_test.go`, `package drain`, import `testing`. Red: undefined
`exploreDST`. Every seed runs the real adapter. Keep an empty-input unit control as well.

```go
func FuzzDSTSchedule(f *testing.F) {
    for _, seed := range [][]byte{
        {0, 0}, {1, 0}, {2, 0, 1}, {2, 1, 0}, {3, 0, 1},
        {3, 1, 0}, {4, 0, 1}, {4, 1, 0}, {5, 0, 1}, {5, 1, 0},
    } { f.Add(seed) }
    f.Fuzz(func(t *testing.T, input []byte) {
        r := exploreDST(t, input)
        if r.Outcome != "pass" {
            t.Fatalf("input=%x %s turn=%d code=%s", input, r.Outcome, r.Turn, r.Code)
        }
    })
}
```

```bash
go -C tools/tillr-drain test ./drain -run '^FuzzDSTSchedule$' -count=1 -parallel=1 -v
```

**Change:** task 7 rows. Use [FuzzFogOfWar](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go)
for stable modulo selection and [FuzzPlannerRetryMoverTotality](../../tools/tillr-drain/drain/planner_retry_fuzz_test.go)
for bounded inputs, not its synthetic writes. Keep the hook in the external fixed suite.

1. Generator v1: first byte modulo six selects ordinary receipt, resumed receipt, collection, owner,
   delivery or claim. Empty input defaults to ordinary. Replay each fixture's required prefix through
   the same driver, including publication and exit in receipt cases. Count prefix faults against the
   budget. Each subsequent byte selects among **enabled turns** in declared actor, operation and
   argument order; use `int(b)%len(enabled)`. Bind an evidence argument by its earlier trace index.
   Limit to two items, two lanes, two competing claimants, 16 generated choices and two fault turns,
   then eight recovery rounds. One child publisher at most. Record the actor roster per fixture.
2. Expose competing turns: scan versus delayed hint, restart after committed publication versus
   first scanning the durable evidence, duplicate/stale segment delivery, claim versus collection,
   hold before planning versus after snapshot, and attempt versus stale release. Permit only turns
   whose prerequisites exist (saved claim, paused actor, actual prior delivery, replacement store).
   Do not use “will succeed” as a prerequisite. Do not randomize `currentLoopOwner` globally in
   fuzz workers: use the different-run contender and keep the synthetic same-run identity case fixed.
   Never treat controlled prefixes as proof of production reachability.
3. Freeze a deterministic baseline continuation for each fixture. At byte exhaustion or the step/fault
   cap stop injecting faults; run the independent recovery rounds. Never invent a pending delivery or
   discard a no-move state. Record the actual recovery suffix. Unit-test selector order and both sides
   of every branch, including a refused attempt. Require a coverage test mapping each named historical
   seed to the reached boundary; extend the literal seeds to cover missing paths before exploration.
4. `TestDSTSavedCases` loads every promoted resolved case, checking the recorded actions directly,
   including recovery. `TestDSTReplaySchedule` loads `TILLR_DST_CASE` with the same validation as task 2.
   Never regenerate actions from bytes during replay. Replay invalid inputs as `unverified`, not as
   skipped passes. Test deliberately changing generator order against an already resolved case.
5. On failure save the original bytes, resolved prefix, observations and check result before failing
   the Go target. In a separate `TestDSTReduce` opt-in entry, replay from a clean fixture, delete
   contiguous action ranges largest first, then simplify arguments and remove optional faults.
   Keep only legal reproductions with the same failing boundary, assertion, reason and identity roles.
   Recompute round membership for each candidate, reject invalid prerequisites and replay the retained
   trace twice. Preserve original and reduced cases separately, even if the original stopped reproducing.
   Unit controls must reject a shortcut to another failure and a removed prerequisite. Retain the Go
   input and the reviewed resolved JSON for each confirmed defect. No empty corpus placeholders.

**Gate:** first run the fixed suite below. Only after recording the predeclared manifest run the
bounded job separately, with a dedicated cache so additions can be archived. Use a fresh external
`TILLR_DST_OUT`, clean committed revision, tool versions, starting corpus hashes and the limits above.
Ensure the case output directory is outside the test cache; the Go fuzzer may invoke the target many
times. Retain compact per-run coverage and full failure artifacts, not unbounded successful raw logs.

```bash
go -C tools/tillr-drain test ./drain -count=1 -parallel=1 -run '^(TestResumeRestartAfterLandingReceipt|TestHookCompletionRestartAfterMove|TestDST.*|FuzzDSTSchedule)$'
uvx vantage-check tools/tillr-drain/README.md docs/archive/reliability-campaign.md docs/design/drain-deterministic-simulation.md docs/design/drain-deterministic-simulation-plan.md
```

```bash
test -z "$(git status --porcelain)"
export TILLR_DST_REVISION="$(git rev-parse HEAD)" TILLR_DST_GIT_VERSION="$(git --version)"
export TILLR_DST_OUT="$(mktemp -d)"
export GOCACHE="$(mktemp -d)"
GOMAXPROCS=1 go -C tools/tillr-drain test ./drain -run '^$' -fuzz '^FuzzDSTSchedule$' -fuzztime=60s -fuzzminimizetime=0x -parallel=1 -count=1
```

Archive the manifest, exact command/output, starting and added corpus (including `$GOCACHE/fuzz`),
raw and reduced failures, actual execution count, boundary counts, unmet assumptions and exclusions.
Do not count baseline coverage executions as distinct histories. If setup consumes the budget, report
that limitation. Never report a clean bounded run as proof for all schedules.

**Commit:** `test(drain): fuzz enabled recovery turn selections`

**Build state (2026-12-15 UTC):** Task 7 is integrated (`a85713ed`). The fixed schedule target
selected among six real adapter families, retained resolved actions for direct saved-case replay,
and exposed opt-in reduction. No confirmed defect was found in the retained seed run, so no
promotion file or empty corpus placeholder was added. The fixed command
`go -C tools/tillr-drain test ./drain -run 'TestDST' -count=1 -parallel=1` passed, as did the
`internal/dst` suite, `TestArchitecture`, `just pack-sync`, and `go run -C tools/tillr ./cmd/pack-sync-check`.
Fresh bounded exploration remains separate from the fixed gate and from these fixed-seed results.

**Build state update (2026-12-23):** Commit `bd2ffa38` (removing the unrelated `bin/pi-forks`
fork-delivery subsystem) accidentally deleted `tools/tillr-drain/drain/dst_delivery_test.go`
(originally landed in `93870586`) and stripped categories 4 (`delivery`) and 5
(`claim-other-run-successor`) plus three seeds from `tools/tillr-drain/drain/dst_schedule_fuzz_test.go`;
`afad3e48` and `fe5ac9ed` subsequently removed `TestDSTScheduleSelectionRejectsNoAlternative` and
retired `TestDSTScheduleExploresEnabledOrder` in `tools/tillr-drain/retired-tests.json`. Confirmed
at `1956ca82` by `rg -l 'replayDelivery|TestDSTDelivery' tools/tillr-drain` returning no matches,
leaving only four schedule families and six seeds in `dst_schedule_fuzz_test.go`. Restoring
`drain/dst_delivery_test.go` (reusing `fixtureWriteError` now located in
`tools/tillr-drain/drain/git_helpers_test.go`) and its `dst_schedule_fuzz_test.go` wiring is
assigned to
[Task rc1](../archive/reliability-campaign-plan.md#task-rc1-re-prove-the-combined-reliability-harness-and-fixed-schedules).

## Mutation evidence

Keep the fixture, driver and oracle fixed. For each row first run the repaired test on the exact tree.
Apply **only** the indicated historical change or mutation to a temporary copy of the production source,
using a Go `-overlay` file outside the checkout. Rerun just the named case, then the unchanged control.
Never commit a mutation. A survivor, unrelated red, different boundary, missing witness or compilation
error is a coverage gap. Report command, source and overlay hashes, case ID, first failed check, turn,
observed facts and repaired result. A replay of a historical hunk is not a run of an entire old revision.

| Task | Production change in the overlay | Required discrimination |
| :--- | :--- | :--- |
| 2 | Restore the earlier `findUnreconciledLandedItems` query from before `0e21fcd9b` in [terminal_item.go](../../tools/tillr-drain/drain/terminal_item.go) | `TestResumeRestartAfterLandingReceipt/resume` fails `receipt.pending` at first reconciliation; ordinary stays green |
| 4 | Remove only the foreign-examiner early return in [releaseExamination](../../tools/tillr-drain/drain/pass.go), not the run check | `TestDSTDelivery/same-run-successor` fails `lease.successor` on stale release; different-run stays green |
| 5 | Omit only the fresh `activeLanes` rejection in [recheckLane](../../tools/tillr-drain/internal/dirgc/gc.go) | `TestDSTCollection/claim-first` must catch `checkout.protected` on collection. Also remove only the dispatch lock in `applyPlanRecorded` in a separate run: `remove-first` must catch `checkout.claim-during-removal` |
| 6 | Drop `!ownerBlocked` only from `canReview` in [planItems](../../tools/tillr-drain/internal/planner/plan.go), reproducing the bypass repaired at `503dd8af3` | `TestDSTOwner/rewrite` fails `owner.review` on fresh plan; unblocked rewrite stays green |
| 6 | Independently omit only the no-workflow `ActionJudge` to hold branch added at `894af5cc1` | `TestDSTOwner/no-workflow` fails `owner.judge`, not an absent-plan error |

Example task 2 from the repository root. Apply the historical hunk only if the file has since changed.
For other rows use the same path mapping and the table's test selector. Save output before inspecting
failure; never hide the exit code with a pipeline.

```bash
m=$(mktemp -d)
p=tools/tillr-drain/drain/terminal_item.go
git diff 0e21fcd9b HEAD -- "$p"
git show "0e21fcd9b^:$p" > "$m/terminal_item.go"
python3 -c 'import json,os,sys; print(json.dumps({"Replace":{os.path.abspath(sys.argv[1]):sys.argv[2]}}))' "$p" "$m/terminal_item.go" > "$m/overlay.json"
go -C tools/tillr-drain test -overlay="$m/overlay.json" ./drain -run '^TestResumeRestartAfterLandingReceipt$' -count=1 -v
```

## Ships with

- Unit: ordered projection, malformed case, missing evidence, fairness, selector and reduction controls.
  Integration: both real Git histories, hook restart, wake and lease races, cleanup orders and owner
  release. Keep the real process, filesystem, relay and startup tests. No existing behavior assertion
  gets relaxed. The only rewritten entries are the two fixed restart tests; preserve their names.
- Fixed `Test` cases and `Fuzz` seeds enter the existing [Linux CI](../../.github/workflows/ci.yml)
  through [just test and check-ci](../../.justfile) and the [drain shard check](../../tools/gate/checks/go-test-tillr-drain.json).
  [Shard discovery](../../tools/tillr-gate/shards/edges.go) includes both names. Existing
  [drain edges](../../tools/gate/go-test-edges.json) cover sibling builds. Keep cases under the module,
  verify discovery and cache inputs, and leave CI, edges, budgets and disabled lists unchanged. Fresh
  fuzzing is not a gate. No release flag, product metric, schema migration or rolled binary.
- The durable operator evidence is the campaign entry with dated commands and results, plus reviewed
  minimized fixtures. Keep runtime output in the run archive. Name unchecked histories, surviving
  mutations and the separate B4 and B6 input work. The [drain test guide](../../tools/tillr-drain/README.md#test)
  gets the reproduction and archive commands. `rg 'deterministic simulation|schedule fuzz|\bDST\b' docs/reference tools/tillr-drain/README.md`
  returned no existing instructions to supersede at the baseline. Mark built only for verified scope;
  retain the plan until graduation.

## Don't

- No virtual OS, production test hooks, manufactured success events after setup, random sleeps, retry
  ceilings, lease expiry policy, exactly-once external-hook contract or blanket verdict deduplication.
- No model calls, paid workers, live drain, live store, rollout, push, global gate or destructive cleanup
  outside disposable fixtures. Keep other campaign candidates, input fuzz targets and Quint work separate.
