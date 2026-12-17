---
title: "Pause the outer worker wall-clock timeout during live tillr-run offer-check"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-17
next: "Implement D-OCW1 through D-OCW3 in tools/tillr-run/run/ and run just pack-sync for item-request-c600f92353."
tags:
  - tillr
  - run
  - offer-check
  - timeout
  - design
summary: "Generalizes pauseableWall across ending capabilities for runs with an explicit outer wall (Request.TimeoutMS > 0 when ExecOptions.WallContext == nil) and pauses monitor.wall while a fresh offer-check-active.json heartbeat marker exists, superseding 3d56c8b3's hard-wall-unchanged behavior while preserving offerCheckGateTimeout, OfferCheckStaleAfter, D-RW1, and OQ-GTC1."
depends-on:
  - ./blocking-mcp-landing-tool.md
  - ./momentum-principle.md
  - ../reference/run-wall-ruling.md
  - ../reference/gate-test-capacity.md
vantage:
  status-chip: true
---

# Pause the outer worker wall-clock timeout during live `tillr-run offer-check`

**Status:** 2026-12-17. Nothing specified here is built yet on `e99398fcadc9`. [`D-OCW1`](#D-OCW1), [`D-OCW2`](#D-OCW2), and [`D-OCW3`](#D-OCW3) in the [Decision Ledger](#decision-ledger) are designer's decisions from an operator request (`item-request-c600f92353`, answering `conflict-run-item-request-c600f92353-a21-n1`), which the owner may overturn.

> **In short.** When a worker run carries an explicit outer wall-clock timeout (`Request.TimeoutMS > 0`, `--timeout`), `tillr-run exec` must pause that outer wall while `tillr-run offer-check` holds a fresh `offer-check-active.json` heartbeat marker, just as commit `3d56c8b3` pauses the stream-silence watchdog. Generalizing `pauseableWall` across all ending capabilities (when `ExecOptions.WallContext == nil`) and synchronizing `monitor.wall` through a shared `syncWallPause` helper stops slow compilations or affected Go test runs during `offer-check` from killing healthy workers as `run-unjudged`, while keeping `offerCheckGateTimeout` (30m) and `OfferCheckStaleAfter` (60s) intact.

**Why it matters.** Commit `3d56c8b3` stopped the stream-silence watchdog from killing a healthy worker during a quiet `tillr-run offer-check`, but explicitly left the outer run wall unchanged. Under concurrent Go test suites — where owner ruling [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1) forbids cross-run slot pools and owner ruling [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4) requires that *"don't let 'load is high' cause failures that would otherwise finish just fine"* — an explicit outer `--timeout` can expire mid-`offer-check` and terminate a healthy worker as `StateTimedOut` / `EndTimeLimit` (`run-unjudged`).

**The shape.** Three localized changes in [`tools/tillr-run/run/`](../../tools/tillr-run/run/):
1. `newExecWallContext` in [`tools/tillr-run/run/blocking_pause.go`](../../tools/tillr-run/run/blocking_pause.go) creates a `*pauseableWall` whenever `withTimeout == nil`, regardless of `endingCapability`, while `shouldPauseForBlockingCall` remains strictly gated to `EndingCallBlocks`.
2. A shared `syncWallPause` helper alongside `syncSilencePause` holds `monitor.wall` paused whenever `monitor.blockingPaused || monitor.offerCheckPaused` holds, and `waitForPause` in [`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go) checks both `updateBlockingPause()` and `updateOfferCheckPause()` before treating `wallCh` as a timeout.
3. The two unit tests asserting the superseded behavior (`TestOfferCheckMarkerPausesSilenceWatchdogPastThreshold` subtest `"hard wall still fires during a live offer check"` in [`tools/tillr-run/run/offer_check_pause_test.go`](../../tools/tillr-run/run/offer_check_pause_test.go) and `TestEndingNonCallBlocksKeepsSilenceActiveAndHasNoPauseableWall` in [`tools/tillr-run/run/blocking_pause_test.go`](../../tools/tillr-run/run/blocking_pause_test.go)) are updated to verify the new contract, followed by `just pack-sync`.

**Cost.** Zero store schema changes, zero new CLI flags, zero new markers or background threads, and zero changes to `offerCheckGateTimeout` or lane lease mechanics.

**Start at [Section 2](#2-generalizing-pauseablewall-and-synchronizing-offer-check-pauses):** the exact runtime rules for `newExecWallContext`, `syncWallPause`, `waitForPause`, and unit test updates.

**Needs your ruling:** None. Standing owner rulings — the [momentum principle](./momentum-principle.md) (2026-11-12), [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4) (2026-11-17), and [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1) (2026-11-25) — govern the boundary; [`D-RW1`](../reference/run-wall-ruling.md#no-default-wall) and [Section 5.2 of `blocking-mcp-landing-tool.md`](./blocking-mcp-landing-tool.md#52-worker-timers) are designer decisions rather than owner rulings. Under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain, and [`D-OCW1`](#D-OCW1)–[`D-OCW3`](#D-OCW3) stay explicitly marked as designer decisions that the owner may overturn.

**Reads with:** [The run wall reference](../reference/run-wall-ruling.md) (`D-RW1`–`D-RW4`), [Blocking MCP landing tool design](./blocking-mcp-landing-tool.md#52-worker-timers) (`call-blocks` post-offer timer pause), [Gate test concurrency reference](../reference/gate-test-capacity.md) (`R-GTC4` and [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1)), and [The momentum principle](./momentum-principle.md).

---

## 1. Diagnosis and reconciliation with the live tree

Verified on `e99398fcadc9` on 2026-12-17:

1. **Why `conflict-run-item-request-c600f92353-a21-n1` blocked the worker.** The builder inspecting `tools/tillr-run/run/` found two explicit code/test assertions and two design passages that conflicted with the request's outer-wall pause clause:
   - Commit `3d56c8b3` added `OfferCheckActiveFile` (`"offer-check-active.json"`), `BeginOfferCheck`, `offerCheckRunning`, `updateOfferCheckPause`, and `syncSilencePause` in [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go), intentionally pausing only `monitor.silence` (`"The hard run wall is unchanged"`), and pinned that behavior in `TestOfferCheckMarkerPausesSilenceWatchdogPastThreshold` subtest `"hard wall still fires during a live offer check"` ([`tools/tillr-run/run/offer_check_pause_test.go`](../../tools/tillr-run/run/offer_check_pause_test.go)).
   - Commit `e3fdebb9` introduced `pauseableWall` and `newExecWallContext` in [`tools/tillr-run/run/blocking_pause.go`](../../tools/tillr-run/run/blocking_pause.go) gated strictly to `endingCapability == EndingCallBlocks && withTimeout == nil`, and pinned that gate in `TestEndingNonCallBlocksKeepsSilenceActiveAndHasNoPauseableWall` ([`tools/tillr-run/run/blocking_pause_test.go`](../../tools/tillr-run/run/blocking_pause_test.go)).
   - [`docs/reference/run-wall-ruling.md`](../reference/run-wall-ruling.md#no-default-wall) (`D-RW1`, designer's decision) defines the run wall as an optional per-backend or per-request bound (`timeout_ms == 0` is unbounded) whose expiry classifies as `AttemptUnjudged`.
   - [`docs/design/blocking-mcp-landing-tool.md`](./blocking-mcp-landing-tool.md#52-worker-timers) (proposed `stage: DESIGN` document, zero settled owner rulings) describes the `call-blocks` post-offer pause starting after `landing-offer.json` is written and notes: *"It does not pause safety ceilings around the drain, gate, judge, or tool call."*
2. **None of those four items is an owner ruling forbidding an `offer-check` outer-wall pause.** `D-RW1`–`D-RW4` are explicitly designer decisions (*"`D-RW1` to `D-RW4` are the designer's decisions; the owner may overturn any of them"*), [`blocking-mcp-landing-tool.md`](./blocking-mcp-landing-tool.md) has zero settled owner rulings, and `3d56c8b3`'s scope choice is ordinary code history. By contrast, two standing owner rulings favor pausing an outer worker wall during a live `offer-check`:
   - The [momentum principle](./momentum-principle.md) (owner ruling, 2026-11-12) forbids budgets that stop valid work in progress.
   - [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4) (owner ruling, 2026-11-17) rules: *"target budgets, watch for stalls, but don't let 'load is high' cause failures that would otherwise finish just fine."*
3. **Why `tillr-run exec` is the sole outer-wall owner during a run.** Backend adapters (`run-pi`, `run-claude`, `run-muse`, `run-agy`) wrap commands in `tillr-run wall` only when `TILLR_RUN_EXEC_ID` is unset (`tools/tillr-run/README.md`). Inside a drain worker run (`tillr-run exec`), `TILLR_RUN_EXEC_ID` is set and `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) enforces `Request.TimeoutMS` via `newExecWallContext` and `waitForPause`.
4. **Why the cross-run flock/slot semaphore stays out of scope.** The second half of the saved request asked for a shared bounded lock/slot semaphore under `.tillr/` across `offer-check`, `change-gate`, and `heavy-proof`. Owner ruling [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1) (2026-11-25, option A) explicitly deleted the cross-run slot pool and forbids machine-wide concurrency ceilings across test processes. That half remains forbidden under this operator request unless the owner overturns [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1).

---

## 2. Generalizing `pauseableWall` and synchronizing `offer-check` pauses

### 2.1 `newExecWallContext` provides `pauseableWall` across ending capabilities (`D-OCW1`)

In [`tools/tillr-run/run/blocking_pause.go`](../../tools/tillr-run/run/blocking_pause.go), `newExecWallContext` currently returns a `*pauseableWall` only when `endingCapability == EndingCallBlocks && withTimeout == nil`, falling back to `context.WithTimeout` (`wall == nil`) for `EndingFooter`, `EndingCallSuspends`, `EndingCallThenMessage`, and `""`. Because `tillr-run offer-check` executes inside worker runs regardless of ending capability (including `call-suspends` and `call-blocks`), `newExecWallContext` must instead:

- return a cancellable context and `newPauseableWall(duration, wallCancel)` whenever `withTimeout == nil`, for every `endingCapability`;
- continue delegating to `withTimeout(ctx, duration)` with `wall == nil` whenever a caller injects a non-nil `ExecOptions.WallContext` (preserving deterministic timeout tests in `end_cause_test.go`, `budget_test.go`, and `children_test.go`).

**Capability boundary preserved for `call-blocks`:** `shouldPauseForBlockingCall(endingCapability, durableDir)` remains gated strictly to `endingCapability == EndingCallBlocks`. A `landing-offer.json` record on a `footer`, `call-suspends`, `call-then-message`, or empty-capability run still sets `blockingPaused = false` and never pauses either `monitor.wall` or `monitor.silence`.

**Update to `blocking_pause_test.go`:** Update `TestEndingNonCallBlocksKeepsSilenceActiveAndHasNoPauseableWall` in [`tools/tillr-run/run/blocking_pause_test.go`](../../tools/tillr-run/run/blocking_pause_test.go) so it asserts that for non-`call-blocks` capabilities (`EndingFooter`, `EndingCallSuspends`, `EndingCallThenMessage`, `""`):
- `newExecWallContext(context.Background(), 5*time.Minute, capability, nil)` returns a non-nil `*pauseableWall` whose timer is running (`wall.ch != nil`, `!wall.startedAt.IsZero()`); and
- `monitor.updateBlockingPause()` returns `false` and leaves both `monitor.wall` and `monitor.silence` active (`wall.ch != nil`, `silence.ch != nil`) when `landing-offer.json` is present.

### 2.2 Synchronizing `monitor.wall` with `blockingPaused` and `offerCheckPaused` (`D-OCW2`)

In [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go) and [`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go), introduce `(*settledMonitor).syncWallPause()` symmetrically to `(*settledMonitor).syncSilencePause()`:

- When `m.wall == nil`, `syncWallPause()` is a no-op.
- When `m.blockingPaused || m.offerCheckPaused` is true, `syncWallPause()` calls `m.wall.pause()`.
- When both `m.blockingPaused` and `m.offerCheckPaused` are false, `syncWallPause()` calls `m.wall.resume()`.

Both `updateBlockingPause()` and `updateOfferCheckPause()` update their respective boolean field and then call both `m.syncWallPause()` and `m.syncSilencePause()`. Because `(*pauseableWall).pause()` is idempotent while already paused (`w.startedAt.IsZero()`) and `(*pauseableWall).resume()` is idempotent while already running (`!w.startedAt.IsZero()`), overlapping `blockingPaused` and `offerCheckPaused` windows keep `m.wall` paused until both conditions clear and preserve remaining wall time accurately across pauses.

In `waitForPause` ([`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go)), update both `case <-wallCh:` branches (the outer wait loop and the pause-request inner loop) to mirror `case <-silenceCh:`:

1. Check `done` first so a natural exit wins over a simultaneous timeout tick.
2. Re-evaluate both `blocked := monitor.updateBlockingPause()` and `offer := monitor.updateOfferCheckPause()`.
3. If `blocked || offer` holds, continue waiting without marking `monitor.wallTimedOut` or cancelling `monitor.wall` (updating `wallCh = monitor.wall.ch` in the pause-request inner loop).
4. Only when neither pause reason holds does `wallCh` set `monitor.wallTimedOut = true`, call `monitor.wall.cancel()`, terminate the run's process group, and let `Exec` record `StateTimedOut` / `EndTimeLimit`.

**Update to `offer_check_pause_test.go`:** Commit `3d56c8b3`'s subtest `"hard wall still fires during a live offer check"` in `TestOfferCheckMarkerPausesSilenceWatchdogPastThreshold` ([`tools/tillr-run/run/offer_check_pause_test.go`](../../tools/tillr-run/run/offer_check_pause_test.go)) is intentionally superseded. Replace/expand coverage in `tools/tillr-run/run/offer_check_pause_test.go` (and end-to-end `Exec` tests if added) to verify:
1. A live `offer-check` marker (`BeginOfferCheck(durable)`) pauses `monitor.wall` past its original short duration (`wall.ch == nil`, `wall.startedAt.IsZero()`) and does not fire while the marker is fresh.
2. Calling `endCheck()` resumes `monitor.wall` with its remaining budget preserved, and `wall.ch` fires once that remaining time elapses.
3. A stale marker (older than `OfferCheckStaleAfter`) does not pause `monitor.wall`, so `wall.ch` still fires if an offer-check process dies without removing its marker.
4. When both a `call-blocks` pending offer and an `offer-check` marker overlap, ending the `offer-check` (`endCheck()`) keeps both `monitor.wall` and `monitor.silence` paused until the blocking call receives its answer or settlement.

### 2.3 Preserved safety ceilings and non-goals (`D-OCW3`)

Pausing the outer worker wall during a live `offer-check` preserves every external safety bound and standing ruling:

- **`offerCheckGateTimeout` remains active.** `runGateProcessGroup` in [`tools/tillr-run/claude/gate_process.go`](../../tools/tillr-run/claude/gate_process.go) continues to enforce `offerCheckGateTimeout` (30 minutes), killing the offer-check gate's process group if the gate hangs. That is the check timeout bounding the pause window.
- **`OfferCheckStaleAfter` bounds crashed offer-checks.** `offerCheckRunning` in [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go) requires `time.Since(info.ModTime()) < OfferCheckStaleAfter` (60 seconds, refreshed every `OfferCheckHeartbeat` = 5 seconds by `BeginOfferCheck`). If the offer-check process dies without running its deferred cleanup, the marker expires within 60 seconds and `monitor.wall` resumes.
- **`D-RW1`–`D-RW4` remain intact.** There is still no default run wall (`Request.TimeoutMS == 0` stays unbounded with `leased_until = NULL`), and when an explicit outer wall fires outside a paused window it still records `StateTimedOut` / `EndTimeLimit` (`AttemptUnjudged`).
- **Drain, gate, judge, and MCP ceilings are untouched.** [Section 5.2 of `blocking-mcp-landing-tool.md`](./blocking-mcp-landing-tool.md#52-worker-timers) continues to govern the post-offer `call-blocks` pause window, and no safety ceiling around the drain, candidate gate, judge, or MCP transport is paused.
- **Mirrored pack files stay synchronized.** Any change under `tools/tillr-run/` must be mirrored under `yolo-packs/tillr/files/local/share/tillr/tillr-run/` by running `just pack-sync` in the same build commit.

---

## 3. State ownership, invariants, and verification

- **One writer for the marker:** `BeginOfferCheck` (called by `tillr-run offer-check` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)) is the sole writer and remover of `OfferCheckActiveFile`. `settledMonitor` only reads `os.Stat` on that path.
- **One goroutine owns `monitor.wall`:** `waitForPause` in [`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go) is the sole goroutine that calls `updateBlockingPause`, `updateOfferCheckPause`, `syncWallPause`, `pause`, `resume`, and `stop` on `monitor.wall` once `waitForPause` starts, avoiding data races on `pauseableWall` fields.
- **Forbidden behaviors:**
  - Never add a cross-run flock, slot file, or semaphore under `.tillr/` across `offer-check`, `change-gate`, and `heavy-proof` (forbidden by owner ruling [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1)).
  - Never let `landing-offer.json` pause `monitor.wall` or `monitor.silence` on a non-`call-blocks` ending capability.
  - Never relax `offerCheckGateTimeout` or `OfferCheckStaleAfter`, and never reintroduce a default run wall (`D-RW1`).
- **Observable done state:**
  - Targeted unit tests in `tools/tillr-run/run` pass, including updated `offer_check_pause_test.go` and `blocking_pause_test.go` assertions covering live pause, remaining-time resumption, stale-marker expiry, overlap with `call-blocks`, and non-`call-blocks` capability isolation.
  - `just pack-sync` produces a clean mirror under `yolo-packs/tillr/files/local/share/tillr/tillr-run/`.

---

## Decision Ledger

All entries below are **designer's decisions** (synthesized from operator request `item-request-c600f92353` and standing rulings on 2026-12-17), not owner rulings. The owner may overturn any entry.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OCW1"></a>`D-OCW1` | **Designer's decision (from operator request `item-request-c600f92353`; the owner may overturn).** Create `*pauseableWall` in `newExecWallContext` (`tools/tillr-run/run/blocking_pause.go`) for every ending capability whenever `withTimeout == nil`, while keeping `shouldPauseForBlockingCall` strictly gated to `EndingCallBlocks` and preserving `ExecOptions.WallContext` injection for deterministic tests. Update `TestEndingNonCallBlocksKeepsSilenceActiveAndHasNoPauseableWall` in `tools/tillr-run/run/blocking_pause_test.go` to assert that non-`call-blocks` runs have a pauseable wall that is still unaffected by `landing-offer.json`. **Rejected:** limiting `pauseableWall` to `EndingCallBlocks` (leaves `call-suspends` and `footer` worker runs killed mid-`offer-check`). | 2026-12-17 | [Section 2.1](#21-newexecwallcontext-provides-pauseablewall-across-ending-capabilities-d-ocw1) | Not built |
| <a id="D-OCW2"></a>`D-OCW2` | **Designer's decision (from operator request `item-request-c600f92353`; the owner may overturn).** Synchronize `monitor.wall` via `syncWallPause()` alongside `syncSilencePause()` so `monitor.wall` pauses whenever `blockingPaused || offerCheckPaused` holds and resumes only when both clear, and check both `updateBlockingPause()` and `updateOfferCheckPause()` on both `case <-wallCh:` branches in `waitForPause` (`tools/tillr-run/run/pause.go`). Intentionally supersedes `3d56c8b3`'s `"The hard run wall is unchanged"` behavior and its `"hard wall still fires during a live offer check"` subtest in `tools/tillr-run/run/offer_check_pause_test.go`. **Rejected:** independent direct `wall.pause()`/`wall.resume()` calls in `updateBlockingPause` and `updateOfferCheckPause` (prematurely resumes the wall when overlapping pauses end out of order). | 2026-12-17 | [Section 2.2](#22-synchronizing-monitorwall-with-blockingpaused-and-offercheckpaused-d-ocw2) | Not built |
| <a id="D-OCW3"></a>`D-OCW3` | **Designer's decision (from operator request `item-request-c600f92353`; the owner may overturn).** Keep `offerCheckGateTimeout` (30m in `tools/tillr-run/claude/gate_process.go`), `OfferCheckStaleAfter` (60s in `tools/tillr-run/run/offer_check_pause.go`), `D-RW1`–`D-RW4` (`docs/reference/run-wall-ruling.md`), drain/gate/judge/MCP ceilings, and owner ruling [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1) (no cross-run flock/slot semaphore under `.tillr/`) unchanged; mirror `tools/tillr-run/` changes with `just pack-sync`. **Rejected:** pausing `offerCheckGateTimeout` or removing stale-marker expiry (would allow a hung or dead offer-check to hold a lane indefinitely). | 2026-12-17 | [Section 2.3](#23-preserved-safety-ceilings-and-non-goals-d-ocw3) | Not built |
