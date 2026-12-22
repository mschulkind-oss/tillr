---
title: "Register alert triage runs before ClaimTriage and guard stale-claim recovery with a claim CAS"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - tillr-drain
  - watch
  - triage
  - design
summary: "dispatchAlertTriage registers the triage run ID in memory before Evaluator.ClaimTriage commits active_triage_run_id and keeps it registered through pre-launch failure cleanup, closing the concurrent window where recoverStaleTriageClaims in the background GC goroutine misclassifies a live claim as missing from runs. recoverStaleTriageClaims re-checks active status and passes ExpectedActiveRunID to Evaluator.RecordTriageFailure for an atomic compare-and-swap on active_triage_run_id."
depends-on:
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Register alert triage runs before `ClaimTriage` and guard stale-claim recovery with a claim CAS

**Status:** 2026-12-22. Decided; not built. [`D-ATC1`](#D-ATC1) through [`D-ATC3`](#D-ATC3) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to a drain-filed stale-claim request, and the owner may overturn any of them. No new owner ruling is quoted here; existing owner rulings [`OQ-AT3`](../reference/tillr-alert-triage-seat.md#OQ-AT3) and [`R-AT5`](../reference/tillr-alert-triage-seat.md#R-AT5) are referenced from [the alert triage seat reference](../reference/tillr-alert-triage-seat.md).

> **In short.** `dispatchAlertTriage` commits `active_triage_run_id` in `alert_episodes` via `Evaluator.ClaimTriage` before calling `stageTriageBrief` and before calling `registerActiveTriage`, while `tillr-run` inserts the `runs` row only later inside `claimLaneWithExec`. Because the background GC actor (`startGCActor`) runs `recoverStaleTriageClaims` concurrently with scheduling-goroutine dispatch (`passMode` and `waitForTrigger`), a GC pass inside that window sees a durable `active_triage_run_id` that is neither in `triageActive` nor in `runs`, classifies it as `"triage run <id> is missing from runs table"`, files a stale-claim defect item, and escalates the live episode. Registering the run in `triageActive` strictly before `ClaimTriage`, holding that registration across staging-failure cleanup, and guarding `recoverStaleTriageClaims` with an atomic `ExpectedActiveRunID` compare-and-swap in `Evaluator.RecordTriageFailure` eliminate the race without timers or cross-package coupling.

**Why it matters.** A build run on 2026-12-22 stopped on drain-filed request `"Fix stale alert triage claim for rule drain-resolved-elsewhere-after-run"` (`alrt-66dca9856c598343f9c4da6c452cf584`, `triage-alrt-66dca9856c598343f9c4da6c452cf584-1797569554092-4`) because `recoverStaleTriageClaims` already handles `!found`, historical store evidence for that specific episode sits under `.tillr/` (denied to the `build` seat), and [the alert triage seat reference](../reference/tillr-alert-triage-seat.md) (`D-AT4`, [Section 3.3](../reference/tillr-alert-triage-seat.md#33-transition-driven-claim-and-dispatch), and [Section 5.1](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops)) did not settle which mechanism closes the dispatch-versus-recovery race.

**Needs your ruling:** None. Standing rulings ([`OQ-AT3`](../reference/tillr-alert-triage-seat.md#OQ-AT3), [`D-AT1`](../reference/tillr-alert-triage-seat.md#D-AT1)) and standard concurrency practice settle the ordering and compare-and-swap contract below.

**Reads with:** [Alert triage seat](../reference/tillr-alert-triage-seat.md) ([`D-AT4`](../reference/tillr-alert-triage-seat.md#D-AT4), [`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15), [Section 3.3](../reference/tillr-alert-triage-seat.md#33-transition-driven-claim-and-dispatch), and [Section 5.1](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops)) and [Request amendment](../reference/tillr-request-amendment.md) ([principles P1 to P8](../reference/tillr-request-amendment.md#11-standing-principles)).

---

## 1. Diagnosis

Checked on `3537bed9b836` on 2026-12-22 by reading the named files and functions:

1. **Unregistered durable-claim window in `dispatchAlertTriage`.** In [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), `(*Loop).dispatchAlertTriage` acquires a slot (`allocateTriageSlotAvoiding`) and ad-hoc cap (`tryAcquireAdHocCapSlot`), then calls `eval.ClaimTriage(ctx, ep.AlertID, runID)` ([`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go)), which commits `active_triage_run_id = runID` and `triage_state = 'triaging'` to `alert_episodes`. Only after `stageTriageBrief` completes (reading the template, querying correlation context and topics, running `git rev-parse HEAD`, assembling `contextdag.BuildAlertEvidenceBundle`, and writing `brief.md` and archive files) does `dispatchAlertTriage` call `l.registerActiveTriage(runID, slot)` and spawn the goroutine calling `l.cfg.Steps.Run(ctx, req)`.
2. **The `runs` row is written much later by `tillr-run`.** Production `(*ProcessSteps).Run` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) spawns `tillr-run exec`; `run.Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) inserts the `runs` row (`StateRunning`) and acquires the lane lease together in `claimLaneWithExec` only after pre-claim setup finishes. Throughout the entire `ClaimTriage` to `registerActiveTriage` window, `alert_episodes.active_triage_run_id` is set, `l.isTriageRunActive(runID)` returns `false`, and `run.StatusRecord` returns `!found`.
3. **Recovery runs concurrently with dispatch on the background GC goroutine.** `(*Loop).startGCActor` ([`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go)) executes `(*Loop).runGCStepMode` in a background goroutine under `l.actors.GCMu`, calling `l.recoverStaleTriageClaims(ctx)`. Meanwhile, `passMode` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) and `waitForTrigger` ([`tools/tillr-drain/drain/trigger.go`](../../tools/tillr-drain/drain/trigger.go)) call `l.dispatchAlertTriage(ctx)` on the main scheduling goroutine without acquiring `l.actors.GCMu`. A background `recoverStaleTriageClaims` pass that overlaps `ClaimTriage` through `stageTriageBrief` observes `!l.isTriageRunActive(runID)` and `!found`, classifies the live claim as `"triage run %s is missing from runs table"`, files `"Fix stale alert triage claim for rule %s"`, and escalates the episode via `RecordTriageFailure`.
4. **Staging-failure cleanup can also race or fail silently.** When `stageTriageBrief` fails in `dispatchAlertTriage`, the current code releases the ad-hoc cap and triage slot before calling `eval.RecordTriageFailure(ctx, ...)`, passes the caller's potentially canceled `ctx`, and discards the returned error (`_ = eval.RecordTriageFailure(...)`). If `ctx` is canceled or the write fails, `active_triage_run_id` remains set with no `runs` row.
5. **Unchecked TOCTOU in `recoverStaleTriageClaims` and `RecordTriageFailure`.** `recoverStaleTriageClaims` checks `l.isTriageRunActive(c.ActiveRunID)` inside its read transaction, closes `rdStore`, opens `wStore`, files a defect item (`fileTriageDefectForRule`), and calls `eval.RecordTriageFailure` without re-checking `isTriageRunActive` or verifying that `active_triage_run_id` still names `sc.claim.ActiveRunID`. `Evaluator.RecordTriageFailure` ([`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go)) executes `UPDATE alert_episodes SET ... active_triage_run_id=NULL ... WHERE alert_id=?` unconditionally, so a stale recovery pass can overwrite a claim that has since been registered, settled, or superseded.

---

## 2. The contract

### 2.1 Register active triage before `ClaimTriage` and hold through cleanup (`D-ATC1`)

In `(*Loop).dispatchAlertTriage` ([`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)):

- **Register before claiming.** Immediately after `l.tryAcquireAdHocCapSlot` succeeds and strictly before calling `eval.ClaimTriage(ctx, ep.AlertID, runID)`, call `l.registerActiveTriage(runID, slot)`. Because `registerActiveTriage` locks and unlocks `l.triageMu` before `ClaimTriage` commits `active_triage_run_id = runID`, any concurrent `recoverStaleTriageClaims` pass that subsequently reads `active_triage_run_id = runID` from SQLite and acquires `l.triageMu` in `l.isTriageRunActive(runID)` is guaranteed by happens-before ordering to observe `true` and skip the claim.
- **Unregister cleanly on `ClaimTriage` failure.** If `eval.ClaimTriage` returns an error, remove `runID` from `l.triageActive` and `slot` from `l.triageSlots` under `l.triageMu` and call `l.releaseAdHocCapSlot(runID)` without signaling `l.triageWake` or `l.signalGCWake()` (so claim contention such as `ErrTriageAlreadyClaimed` does not spin the wake loop).
- **Keep registered during `stageTriageBrief` failure cleanup.** If `l.stageTriageBrief` returns an error, keep `runID` in `l.triageActive` until failure cleanup completes. Run `eval.RecordTriageFailure` with `cleanupCtx := context.WithoutCancel(ctx)` and log any returned error via `l.reportf` instead of discarding it, so a canceled loop context does not leave an orphan `active_triage_run_id` with no `runs` row. Only after `RecordTriageFailure` returns, unregister `runID` from `l.triageActive`, release `slot`, and release the ad-hoc cap. When `ctx.Err() != nil` during `stageTriageBrief` failure, skip `fileTriageDefectForRule` (normal shutdown cancellation is not a staging defect) while still clearing the claim via `RecordTriageFailure`.
- **Normal launch unchanged after staging.** Once `stageTriageBrief` succeeds, `runID` is already registered in `l.triageActive`; record cooldown, increment `l.triageWG`, and start the worker goroutine, whose `finishAlertTriage` defers `l.releaseTriageRun(runID, slot)` after completion settlement as before.

**Rejected alternatives:**

1. *A time-based grace period in `recoverStaleTriageClaims` before treating `!found` as stale.* Rejected under [`OQ-AT3`](../reference/tillr-alert-triage-seat.md#OQ-AT3) and standing no-arbitrary-timer practice: a timer hides the race under slow staging instead of eliminating it and delays deterministic startup recovery of orphaned claims.
2. *Moving `stageTriageBrief` ahead of `ClaimTriage`.* Rejected because it performs store queries, `git rev-parse`, evidence bundle assembly, and brief writes for episodes already claimed by another pass, and still leaves a narrow race window between `ClaimTriage` returning and `registerActiveTriage` acquiring `l.triageMu`.
3. *Inserting a synthetic `runs` row inside `ClaimTriage` or `dispatchAlertTriage`.* Rejected under [`D-AT1`](../reference/tillr-alert-triage-seat.md#D-AT1) (`tools/tillr/watch` carries zero `tillr-run` imports) and single-writer ownership (`tillr-run`'s `claimLaneWithExec` atomically owns the lane lease and `runs` row).
4. *Acquiring `l.actors.GCMu` around `dispatchAlertTriage` in `passMode` and `waitForTrigger`.* Rejected because `runGCStepMode` holds `l.actors.GCMu` across worktree collection and ref pruning; taking `GCMu` on the scheduling goroutine would block main-loop dispatch behind GC walks.

### 2.2 Guard `recoverStaleTriageClaims` with an atomic claim compare-and-swap (`D-ATC2`)

1. **Conditional `RecordTriageFailure` in [`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go).**
   - Define `ErrTriageClaimChanged = errors.New("alert triage claim changed")`.
   - Add `ExpectedActiveRunID string` to `TriageFailureOptions`.
   - Inside `Evaluator.RecordTriageFailure`'s `ws.WriteState` transaction, when `strings.TrimSpace(opts.ExpectedActiveRunID) != ""`, add `AND active_triage_run_id = ?` to the `UPDATE alert_episodes ... WHERE alert_id = ?` clause and check `RowsAffected()`. When `0` rows are updated, return `fmt.Errorf("%w: alert %s (expected active run %s)", ErrTriageClaimChanged, alertID, opts.ExpectedActiveRunID)` without appending `watch.alert.triaged` or `watch.alert.escalated` events.
   - When `ExpectedActiveRunID` is empty, `RecordTriageFailure` keeps its existing unconditional behavior for callers that escalate unclaimed episodes (closed-backend fast escalation) or runs finishing after settlement.
2. **CAS-first recovery in `(*Loop).recoverStaleTriageClaims` ([`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)).**
   - For each candidate `sc` in `stale`, re-check `if l.isTriageRunActive(sc.claim.ActiveRunID) { continue }` before taking any write action.
   - Call `eval.RecordTriageFailure` **before** `fileTriageDefectForRule`, passing `ExpectedActiveRunID: sc.claim.ActiveRunID` (with `ItemID: ""` and `OutcomeKind: ""`, which `RecordTriageFailure` already leaves optional as diagnostic-only metadata).
   - If `RecordTriageFailure` returns `watch.ErrTriageClaimChanged`, skip `sc` without logging an error and without filing a defect item; if it returns any other error, log via `l.reportf` and skip defect filing.
   - Only when `RecordTriageFailure` returns `nil` — meaning this recovery pass atomically won the `active_triage_run_id = sc.claim.ActiveRunID` compare-and-swap and cleared the claim — call `fileTriageDefectForRule` (when `l.cfg.Root == "" || invariants.IsTillrSourceRepo(l.cfg.Root)`).

**Rejected:** reading `watch.ReadTriageEpisodeState` and calling `fileTriageDefectForRule` before `RecordTriageFailure`. Because `items` and `alert_episodes` are updated in separate transactions (and in separate SQLite files when a watch sidecar is active via `watch.HasSidecar`), a claim can settle or change between the re-read and defect filing; the later compare-and-swap would reject the episode update without undoing the already-filed `"triage-stale-claim:*"` item. Running `RecordTriageFailure` with `ExpectedActiveRunID` first makes the single SQLite `UPDATE ... WHERE alert_id = ? AND active_triage_run_id = ?` the sole linearization point: at most one recovery pass can clear a given stale claim, and a claim that has already settled or changed produces neither an episode mutation, nor failure events, nor a defect item. (The filed defect item still names the alert ID, rule ID, subject key, and run ID and deduplicates by `triage-stale-claim:<rule_id>`; only the optional diagnostic `ItemID` / `OutcomeKind` on `RecordTriageFailure`'s bundle header and event body is omitted.)

---

## 3. Verification and scope (`D-ATC3`)

### 3.1 Required regression tests

- **Concurrent recovery during staging (`tools/tillr-drain/drain/alert_triage_test.go`).** A deterministic test that pauses `dispatchAlertTriage` after `ClaimTriage` and before `Steps.Run` (inside `stageTriageBrief`), runs `recoverStaleTriageClaims` concurrently while no `runs` row exists, and asserts that the live claim is not escalated as stale, no `"triage-stale-claim:*"` item is filed, and the episode completes normally once staging resumes.
- **Pre-launch failure cleanup (`tools/tillr-drain/drain/alert_triage_test.go`).**
  - A test where `ClaimTriage` fails (such as `ErrTriageAlreadyClaimed`) asserting `isTriageRunActive(runID)` is `false` and the triage slot and ad-hoc cap are released.
  - A test where `stageTriageBrief` fails (including with a canceled `ctx`) asserting `active_triage_run_id` is cleared in the store, `isTriageRunActive(runID)` is `false` afterward, and a subsequent `recoverStaleTriageClaims` finds no stale claim (and no defect item is filed when failure occurred under a canceled context).
- **Atomic `ExpectedActiveRunID` compare-and-swap (`tools/tillr/watch/` and `tools/tillr-drain/drain/alert_triage_test.go`).**
  - A unit test for `Evaluator.RecordTriageFailure` asserting that setting `ExpectedActiveRunID` clears and escalates the episode when `active_triage_run_id` matches, and returns `ErrTriageClaimChanged` without mutating `alert_episodes` or appending `watch.alert.triaged` / `watch.alert.escalated` events when `active_triage_run_id` is `NULL` or holds a different run ID.
  - A test for `recoverStaleTriageClaims` confirming that when `active_triage_run_id` is settled or changed before recovery writes, `RecordTriageFailure` returns `ErrTriageClaimChanged` and no `"triage-stale-claim:*"` defect item is filed.

### 3.2 Out of scope for this item (`P3`)

- **Outside-work triage (`dispatchOutsideWorkTriage` / `RecoverStaleOutsideWorkTriageClaims`).** `dispatchOutsideWorkTriage` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) carries the analogous `claimOutsideWorkTriage` to `registerActiveTriage` window, but the saved request words name only an alert episode's `active_triage_run_id`; per [`P3`](../reference/tillr-request-amendment.md#11-standing-principles), outside-work triage is left for a separate follow-up rather than added to this item's build scope.
- **`ProcessSteps.Run` pre-spawn vs post-spawn cancellation distinction.** Changing `(*ProcessSteps).Run` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) or `finishAlertTriage`'s early return on canceled `ctx` (which preserves detached `tillr-run exec` faces already spawned) is out of scope for this item.
- **Historical `.tillr/` forensic lookup.** Inspecting `.tillr/` for `alrt-66dca9856c598343f9c4da6c452cf584` is denied to `build` by [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) and settled by the item's `F2` amendment.
- **Reference graduation.** [`docs/reference/tillr-alert-triage-seat.md`](../reference/tillr-alert-triage-seat.md) (`stage: CURRENT`) stays unchanged until the build commit lands on trunk, so reference documentation never describes unbuilt behavior.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-ATC1"></a>`D-ATC1` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** `dispatchAlertTriage` calls `registerActiveTriage(runID, slot)` after `tryAcquireAdHocCapSlot` and strictly before `eval.ClaimTriage`, unregisters cleanly without waking on `ClaimTriage` failure, and keeps `runID` registered across `stageTriageBrief` failure cleanup using `context.WithoutCancel(ctx)` for `RecordTriageFailure` (skipping defect filing when `ctx.Err() != nil`). **Rejected:** a grace timer in `recoverStaleTriageClaims`, staging before `ClaimTriage`, inserting a synthetic `runs` row from `drain`/`watch`, or taking `l.actors.GCMu` around `dispatchAlertTriage`. | 2026-12-22, designer | Closes the in-process claim-to-registration race completely by mutex-to-SQLite happens-before ordering while preserving [`OQ-AT3`](../reference/tillr-alert-triage-seat.md#OQ-AT3), [`D-AT1`](../reference/tillr-alert-triage-seat.md#D-AT1), and non-blocking main-loop dispatch. |
| <a id="D-ATC2"></a>`D-ATC2` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** Add `ExpectedActiveRunID` and `ErrTriageClaimChanged` to `watch.TriageFailureOptions` / `Evaluator.RecordTriageFailure` for an atomic `AND active_triage_run_id = ?` compare-and-swap; in `recoverStaleTriageClaims`, re-check `isTriageRunActive` and run `RecordTriageFailure` with `ExpectedActiveRunID` **first** (omitting optional diagnostic `ItemID` / `OutcomeKind`), calling `fileTriageDefectForRule` only when that compare-and-swap returns `nil`. **Rejected:** re-reading `ReadTriageEpisodeState` and filing the defect before `RecordTriageFailure`. | 2026-12-22, designer | Makes the SQLite compare-and-swap the sole linearization point across both single-store and sidecar setups, so a superseded or already-settled claim is never overwritten, never emits failure events, and never files a duplicate or orphan stale-claim defect item. |
| <a id="D-ATC3"></a>`D-ATC3` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** Keep this item's build scope strictly to alert triage dispatch, alert stale-claim recovery, `RecordTriageFailure` CAS, and their tests; leave `dispatchOutsideWorkTriage`, `ProcessSteps.Run` cancellation classification, and `docs/reference/tillr-alert-triage-seat.md` graduation out of scope. | 2026-12-22, designer | Honors [`P3`](../reference/tillr-request-amendment.md#11-standing-principles) (adding no unasked work) and early document landing (reference stays true to trunk). |
