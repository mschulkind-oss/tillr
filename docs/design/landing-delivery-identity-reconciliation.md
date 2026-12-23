---
title: "Reconcile landing-call delivery identity across session sources and brief fallbacks"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - landing-call
  - settlement
  - design
summary: "Read the run's immutable staged session first in (*Loop).validateLandingOffer (matching (*Loop).captureSession), keep (*Loop).stageLandingAnswer and (*Loop).reconcileLandingDelivery symmetric when a resumed turn runs under a different session than call.SessionID by resolving delivery identity from the delivery run's staged session and returning nil without fabricating call.delivered when no landing-answer.json was staged, preserve hard errors on item/worktree or staged-answer session corruption, and clear pre-existing session-only landing-delivery-identity settle-failed holds automatically."
depends-on:
  - ./landing-principles.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-landing-call.md
vantage:
  status-chip: true
---

# Reconcile landing-call delivery identity across session sources and brief fallbacks

**Status:** 2026-12-23. Decided; nothing here is built. Tree claims were checked on `0cccf9aa` by reading the named functions. [`D-LDI1`](#D-LDI1) through [`D-LDI3`](#D-LDI3) are **designer's decisions**, written from an operator-filed request; the owner may overturn any of them.

> **In short.** Three concrete drain defects combine to produce `settle: landing delivery identity changed` holds when `call.SessionID` differs from `d.Returned.WorkerSession.SessionID` on the same `(worktree, item)`:
>
> - `(*Loop).validateLandingOffer` reads mutable lane metadata instead of preferring the run's immutable `RunDir` session copy the way `(*Loop).captureSession` and `(*Loop).captureLandedWorkerSession` do.
> - Commit `8b3db8fb` taught `(*Loop).stageLandingAnswer` to fall back to brief delivery without writing `landing-answer.json` whenever `!d.RunRequest.SessionTurn || spec.SessionID != call.SessionID`, but never aligned `(*Loop).reconcileLandingDelivery`, which still compares `call.SessionID` against `d.Returned.WorkerSession.SessionID` before checking whether a `tool-result` replay was staged and ignores the delivery run's actual staged session.
> - No periodic release helper clears already-recorded session-only `landing delivery identity changed` `settle-failed` holds.
>
> This design settles all three points: prefer immutable `RunDir` session identity in `validateLandingOffer` (`D-LDI1`), resolve delivery identity from the delivery run's staged session and treat unstaged mismatched-session continuations as a no-op in `reconcileLandingDelivery` without fabricating `call.delivered` while keeping hard faults for worktree/item or staged-answer mismatches (`D-LDI2`), and clear pre-existing session-only `landing delivery identity changed` `settle-failed` holds automatically (`D-LDI3`).

**Why it matters.** Letting `stageLandingAnswer` dispatch a run under a fallback form and then holding settlement as `ReasonSettleFailed` strands finished work in violation of [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), while overwriting `call.SessionID`, dropping the session check on staged `tool-result` deliveries, or recording an unverified `call.delivered` event would break transcript truthfulness under [`D-LC6`](../reference/tillr-landing-call.md#D-LC6).

**Needs your ruling:** None. Standing rulings settle every policy choice: [`D-LC6`](../reference/tillr-landing-call.md#D-LC6) (immutable call record and truthful delivery recording), [Section 4.1](../reference/tillr-landing-call.md#41-one-record-per-call-one-writer) (`call.delivered` records a verified persisted delivery), [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act). Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain.

**Reads with:** [A landing is a suspended tool call](../reference/tillr-landing-call.md) and [Landing principles](./landing-principles.md).

---

## 1. Diagnosis on `0cccf9aa`

Checked on `0cccf9aa`, 2026-12-23, by reading the named functions.

1. **Clarification on the worker's `fresh-session` reading.** A true `fresh-session` dispatch sets `d.RunRequest.SessionTurn = false`, so `(*Loop).reconcileLandingDelivery` (`tools/tillr-drain/drain/landing_call.go`) already exits early on `!d.RunRequest.SessionTurn`. The fault occurs on a `SessionTurn == true` continuation run (such as a `-r1` resumed run produced by `drainmodel.ResumedRunID`) where `call.SessionID` and `d.Returned.WorkerSession.SessionID` differ while `worktree` and `item` match.
2. **Asymmetric session-ID sources between offer intake and worker-session capture.** `(*LaneStager).Stage` (`tools/tillr-drain/drain/stage.go`) writes `SessionIDFile` (`session-id`) to both `metadataDir` (`laneDir`, or `run.NodeDir` for `ReadOnlyGroup`) and the run's immutable directory `RunDir(s.Root, spec.RunID)`.
   - `(*Loop).captureSession` and `(*Loop).captureLandedWorkerSession` (`tools/tillr-drain/drain/worker_session.go`) read `ReadSessionID(RunDir(l.cfg.Root, writerID))` first and fall back to mutable `laneDir` only when the per-run snapshot is absent on a resumed or staged-nothing run. For evaluator/writer candidates, `captureSession` also restores the captured session back into `laneDir/session-id`.
   - `(*Loop).validateLandingOffer` (`tools/tillr-drain/drain/landing_call.go`) reads only `ReadSessionID(artifactDir)` (mutable `laneDir`, or `run.NodeDir` for `ReadOnlyGroup`) and never consults `RunDir(l.cfg.Root, rec.RunID)`. Whenever mutable `laneDir/session-id` diverges from `RunDir(rec.RunID)/session-id`, `call.offered` records the lane's handle while `WorkerSession` records the run's handle; on the next pass `workerSessionReason` sees `laneDir/session-id == WorkerSession.SessionID`, returns `"resumed-worker"`, and sets `SessionTurn = true`.
3. **Asymmetry between `stageLandingAnswer` and `reconcileLandingDelivery`.**
   - In `tools/tillr-drain/drain/landing_call.go`, `(*Loop).stageLandingAnswer` (amended in `8b3db8fb`) checks `if !d.RunRequest.SessionTurn || spec.SessionID != call.SessionID`. When `spec.SessionID != call.SessionID` — whether from diverged offer/capture identity or from `(*Loop).stageDispatches` (`tools/tillr-drain/drain/loop.go`) choosing a different session via `conflict.ObjectorSessionID`, `(*Loop).stageNodeSession`, `(*Loop).stageWorkerSession`, or `(*Loop).stageInfrastructureSession` — `stageLandingAnswer` intentionally writes neither `landing-answer.json` nor `landing-transcript`, places `answer.Text` on `spec.Returned.Detail`, and returns `nil`. On a `SessionTurn == true` run, `spec.Returned.Detail` is rendered into `BriefFile` rather than `d.RunRequest.ResumePrompt`, so the resumed prompt is not guaranteed to carry `answer.Text`.
   - When that run exits, `(*Loop).settle` (`tools/tillr-drain/drain/loop.go`) calls `(*Loop).reconcileLandingDelivery`. `reconcileLandingDelivery` calls `(*Loop).returnedLandingAnswer` (which joins `call.offered` and `call.answered` by `run_id`, not `session_id`), sets `session := d.Returned.WorkerSession.SessionID` (ignoring the delivery run's actual staged session in `RunDir(l.cfg.Root, d.RunRequest.RunID)`), and rejects `call.SessionID != session` before checking whether `landing-answer.json` was ever staged. `(*Loop).holdExaminationFailure` (`tools/tillr-drain/drain/item_fault.go`) turns that error into a stuck `ReasonSettleFailed` (`settle-failed`) hold.
4. **No automatic clearing for pre-existing holds.** The periodic release sweep in `tools/tillr-drain/drain/heavy_loop.go` clears specific historical `settle-failed` classes (such as `(*Loop).releaseCallAlreadyAnsweredSettleFaults` and `(*Loop).releaseRebasedBaseSettleFaults`), but nothing clears pre-existing session-only `landing delivery identity changed` holds.

---

## 2. Prefer immutable `RunDir` session identity at offer intake (`D-LDI1`)

In `(*Loop).validateLandingOffer` (`tools/tillr-drain/drain/landing_call.go`), resolve the offer's `SessionID` from the run's immutable staging copy first, aligning offer intake with `(*Loop).captureSession` and `(*Loop).captureLandedWorkerSession`:

1. When `l.cfg.Root != ""`, call `ReadSessionID(RunDir(l.cfg.Root, rec.RunID))`.
   - If the read succeeds with a non-empty session ID, use it as `call.SessionID`.
   - If the read fails with an error other than `os.IsNotExist`, return that error rather than masking an I/O fault.
2. When `l.cfg.Root == ""` or `RunDir(l.cfg.Root, rec.RunID)/session-id` is absent or empty (for example, a crash-resume run that skipped `Stage`, or unit-test fixtures that write only `laneDir/session-id`), fall back to `ReadSessionID(artifactDir)` (where `artifactDir` remains `run.NodeDir(laneDir, rec.RunID)` when `d.RunRequest.ReadOnlyGroup != ""`, and `laneDir` otherwise).
3. If the resolved session ID is still empty, preserve the existing `Externalf("landing offer for %s has no staged session", rec.RunID)` error.

**Why `call.SessionID` stays immutable.** Under [`D-LC6`](../reference/tillr-landing-call.md#D-LC6), a recorded `call.offered` event is immutable and names the harness session whose transcript holds the unanswered `tool_use` for `call.CallID`. Never rewrite `call.SessionID` to a later session ID: a different session's transcript cannot hold or replay `call.CallID`.

---

## 3. Keep `stageLandingAnswer` and `reconcileLandingDelivery` symmetric (`D-LDI2`)

### 3.1. Staging fallback for mismatched `SessionTurn` (`(*Loop).stageLandingAnswer`)

In `(*Loop).stageLandingAnswer` (`tools/tillr-drain/drain/landing_call.go`), keep the rule that `landing-answer.json` and `landing-transcript` are written only when `d.RunRequest.SessionTurn && spec.SessionID == call.SessionID` (with matching `call.ItemID` and `call.Worktree`):

- When `!d.RunRequest.SessionTurn || spec.SessionID != call.SessionID`:
  - Continue setting `spec.Returned.Detail = answer.Text` and writing neither `landing-answer.json` nor `landing-transcript`.
  - When `d.RunRequest.SessionTurn && spec.SessionID != call.SessionID` (a resumed continuation running in a different session than the one that parked `call.CallID`), also ensure `d.RunRequest.ResumePrompt` carries `answer.Text`: if `d.RunRequest.ResumePrompt == ""`, set it to `answer.Text`; otherwise, when `!strings.Contains(d.RunRequest.ResumePrompt, answer.Text)`, append `"\n\n" + answer.Text`. Because `d.RunRequest` is a pointer on `Decision`, this requires no signature change on `stageLandingAnswer`.
- Remove the unreachable redundant `spec.SessionID != call.SessionID` clause from the subsequent `call.ItemID != d.ItemID || call.Worktree != l.laneTarget(d.LaneID)` guard.

### 3.2. Delivery reconciliation (`(*Loop).reconcileLandingDelivery`)

In `(*Loop).reconcileLandingDelivery` (`tools/tillr-drain/drain/landing_call.go`), resolve identity from the delivery run itself and honor the `stageLandingAnswer` fallback contract:

1. **Entry guard and answer lookup.** Keep early exit when `!d.RunRequest.SessionTurn || d.Returned == nil`. Look up `call, answer, err := l.returnedLandingAnswer(ctx, d)`; if `err != nil || answer.CallID == "" || call.Capability != run.EndingCallSuspends`, return `err`.
2. **Authoritative delivery session.** Determine `deliverySession` for `d.RunRequest.RunID`:
   - When `l.cfg.Root != ""`, read `ReadSessionID(RunDir(l.cfg.Root, d.RunRequest.RunID))`; return any non-`os.IsNotExist` error.
   - If absent or empty (for example, a direct unit test that does not run `LaneStager.Stage`, or a crash-resume run with no per-run copy), fall back to `d.Returned.WorkerSession.SessionID` when `d.Returned.WorkerSession != nil`.
   - If `deliverySession == ""`, return `nil` (matching the existing empty-session early exit).
3. **Unconditional worktree and item guard.** If `call.Worktree != l.laneTarget(d.LaneID) || call.ItemID != d.ItemID`, return the existing `Externalf("landing delivery identity changed for %s: call=(session %q, worktree %q, item %q), returned=(session %q, worktree %q, item %q)", ...)` error. Cross-item and cross-worktree mismatches remain hard faults.
4. **Session mismatch branch (`call.SessionID != deliverySession`, same worktree and item).** Inspect `filepath.Join(dir, landingAnswerFile)` via `os.Stat`:
   - **If `landing-answer.json` exists:** a `tool-result` replay was staged for `call.CallID`, yet the delivery run ran under a different session. Return a distinct error: `Externalf("staged landing answer session mismatch for %s: call %s expected session %q, run staged session %q", d.RunRequest.RunID, call.CallID, call.SessionID, deliverySession)`. Using a distinct error prefix keeps this genuine corruption fault outside the automatic release matcher in [`D-LDI3`](#D-LDI3), preventing any clear/re-hold loop ([Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)).
   - **If `os.Stat` returns another non-`os.IsNotExist` error:** return that error.
   - **If `landing-answer.json` does not exist (`os.IsNotExist`):** `stageLandingAnswer` did not stage a `tool-result` replay for `call.CallID` because this run did not reopen `call.SessionID` (either a historical pre-`D-LDI1` mismatched-session run whose `ResumePrompt` was not guaranteed to carry `answer.Text`, or a continuation on another session). Return `nil` **without recording `call.delivered`**, matching how `reconcileLandingDelivery` already returns `nil` without writing `call.delivered` when `!d.RunRequest.SessionTurn` or when `landing-transcript` is absent.
     - **Why no `call.delivered` is written here.** [Section 4.3](../reference/tillr-landing-call.md#43-delivery-forms) defines `fresh-session` as a new session whose brief carries the answer and pinned refs, not an already-resumed existing session, and the absence of `landing-answer.json` does not establish that a historical run's `ResumePrompt` delivered `answer.Text` or that `call.SessionID` persisted a `tool_result`. Leaving `call.CallID` without a fabricated `call.delivered` event preserves truthfulness under [Section 4.1](../reference/tillr-landing-call.md#41-one-record-per-call-one-writer) and [`D-LC6`](../reference/tillr-landing-call.md#D-LC6): `landingState` and `storelog.SessionHoldsCall` scope open calls by `call.SessionID` (so the active `deliverySession` is unaffected while the unreopened `call.SessionID` transcript truthfully keeps its compaction guard), and `(*Loop).settle` proceeds directly to `(*Loop).intakeLandingOffer` to examine the finished run's actual outcome.
5. **Matching session (`call.SessionID == deliverySession`).** Keep the existing `landing-delivery` (`message` vs `tool-result`), `landing-transcript`, `awaitSurvivingRunProcesses`, `landingResultPersisted(transcript, deliverySession, answer)`, and `call.delivered` (`Form: "tool-result"` or `"message"`) path unchanged, passing `deliverySession` to `landingResultPersisted`.

---

## 4. Clear pre-existing session-only `settle-failed` holds automatically (`D-LDI3`)

Add a targeted periodic release helper in `tools/tillr-drain/drain/landing_call.go` (designer's suggested name: `(*Loop).releaseLandingDeliveryIdentitySettleFaults`) and call it from the fault-release sweep in `tools/tillr-drain/drain/heavy_loop.go` alongside `(*Loop).releaseCallAlreadyAnsweredSettleFaults`:

1. Match active faults with `f.Reason == ReasonSettleFailed` where `f.Detail` matches the exact `reconcileLandingDelivery` format:
   - Contains `"landing delivery identity changed for "` with both `call=(session "...", worktree "...", item "...")` and `returned=(session "...", worktree "...", item "...")` tuples;
   - Parsed `call.worktree == returned.worktree` (non-empty) and `call.item == returned.item` (non-empty);
   - Parsed `call.session != returned.session` (both non-empty).
2. Clear each matching fault inside a store write transaction via `clearItemFault(tx, f, at)` and log the clearance with `l.reportf`, leaving cross-worktree mismatches, cross-item mismatches, staged-answer session mismatches (`staged landing answer session mismatch for ...`), and all other `ReasonSettleFailed` faults untouched.
3. On the next pass, the cleared item re-settles through `(*Loop).reconcileLandingDelivery` under [`D-LDI2`](#D-LDI2): if the finished run had no staged `landing-answer.json`, `reconcileLandingDelivery` returns `nil` without recording `call.delivered` and lets `(*Loop).settle` examine the run's actual outcome without re-holding; if `RunDir` matched `call.SessionID`, it reconciles against `deliverySession` and settles cleanly. Because genuine staged-answer session mismatches emit a distinct error string that the release matcher does not match, no fault can enter a clear/re-hold loop.

---

## 5. Build scope and verification

- **Files to change:**
  - `tools/tillr-drain/drain/landing_call.go` — update `(*Loop).validateLandingOffer` (`D-LDI1`), `(*Loop).stageLandingAnswer` and `(*Loop).reconcileLandingDelivery` (`D-LDI2`), and add `(*Loop).releaseLandingDeliveryIdentitySettleFaults` (`D-LDI3`).
  - `tools/tillr-drain/drain/heavy_loop.go` — invoke `(*Loop).releaseLandingDeliveryIdentitySettleFaults` in the periodic fault-release sweep alongside `(*Loop).releaseCallAlreadyAnsweredSettleFaults`.
  - Tests in `tools/tillr-drain/drain/landing_call_test.go` (run `just pack-sync` as well if required by the repository's pack-sync check).
- **Regression tests (written first and seen failing):**
  1. **Offer session precedence (`D-LDI1`):** when `RunDir(root, runID)/session-id` holds session `B` while mutable `laneDir/session-id` holds session `A`, `validateLandingOffer` records `call.SessionID == B` (matching `captureSession`). When `RunDir` has no `session-id`, `validateLandingOffer` still falls back to `laneDir/session-id` (or `run.NodeDir` for `ReadOnlyGroup`).
  2. **Stage/settle symmetry on mismatched `SessionTurn` (`D-LDI2`):** when `d.RunRequest.SessionTurn == true` and `spec.SessionID != call.SessionID` (same worktree and item), `stageLandingAnswer` writes neither `landing-answer.json` nor `landing-transcript`, ensures `d.RunRequest.ResumePrompt` carries `answer.Text`, and `reconcileLandingDelivery` returns `nil` without recording `call.delivered` for `call.CallID`.
  3. **Delivery run staged session precedence (`D-LDI2`):** when `RunDir(root, deliveryRunID)/session-id` equals `call.SessionID` while `d.Returned.WorkerSession.SessionID` differs, `reconcileLandingDelivery` uses `RunDir`'s session ID and reconciles `tool-result` delivery cleanly against that session's transcript.
  4. **Hard guards preserved (`D-LDI2`):** `reconcileLandingDelivery` still returns an error when `call.Worktree != laneTarget`, when `call.ItemID != d.ItemID`, or when `landing-answer.json` IS staged in `dir` yet `deliverySession != call.SessionID` (emitting the distinct `staged landing answer session mismatch` detail).
  5. **Automatic fault clearing (`D-LDI3`):** `releaseLandingDeliveryIdentitySettleFaults` clears a pre-existing `ReasonSettleFailed` fault whose detail carries a session-only `landing delivery identity changed` error (equal `worktree` and `item`, differing `session`), and preserves cross-worktree mismatches, cross-item mismatches, `staged landing answer session mismatch` faults, and unrelated `ReasonSettleFailed` faults.

---

## 6. Decision Ledger

All rows are **designer's decisions**, written on 2026-12-23 from an operator-filed request. The owner may overturn any of them.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LDI1"></a>`D-LDI1` | **Designer's decision (the owner may overturn this):** In `(*Loop).validateLandingOffer`, read `ReadSessionID(RunDir(l.cfg.Root, rec.RunID))` first (returning non-`IsNotExist` errors), falling back to `ReadSessionID(artifactDir)` only when `l.cfg.Root == ""` or the per-run snapshot is absent/empty. Keep `call.SessionID` immutable after `call.offered`. | Reading only mutable `laneDir/session-id` (diverges from `captureSession` / `captureLandedWorkerSession` whenever lane metadata is overwritten). Replacing `call.SessionID` on an existing `call.offered` record with a newer session ID (violates [`D-LC6`](../reference/tillr-landing-call.md#D-LC6) and claims `call.CallID` belongs to a transcript that never parked it). | Designer, from operator request, 2026-12-23 | Matches `(*LaneStager).Stage` and `(*Loop).captureSession` / `(*Loop).captureLandedWorkerSession`; preserves [`D-LC6`](../reference/tillr-landing-call.md#D-LC6). |
| <a id="D-LDI2"></a>`D-LDI2` | **Designer's decision (the owner may overturn this):** In `(*Loop).stageLandingAnswer`, keep brief fallback when `!d.RunRequest.SessionTurn || spec.SessionID != call.SessionID` and also ensure `d.RunRequest.ResumePrompt` carries `answer.Text` when `SessionTurn` is true on a different session. In `(*Loop).reconcileLandingDelivery`, resolve `deliverySession` from `RunDir(l.cfg.Root, d.RunRequest.RunID)` with fallback to `d.Returned.WorkerSession.SessionID`; keep hard errors for worktree/item mismatches and for `call.SessionID != deliverySession` when `landing-answer.json` exists (with a distinct `staged landing answer session mismatch` error); when `call.SessionID != deliverySession` with matching worktree/item and no `landing-answer.json` staged, return `nil` without recording `call.delivered`. | Dropping the session check unconditionally in `reconcileLandingDelivery` and comparing only worktree and item (would silently mis-reconcile or drop genuine staged `tool-result` session corruption). Recording `call.delivered` with `Form: "fresh-session"` or `"message"` when `landing-answer.json` is absent ([Section 4.3](../reference/tillr-landing-call.md#43-delivery-forms) defines `fresh-session` as a new session with a full brief rather than an existing resumed session, and absence of `landing-answer.json` does not prove delivery on historical runs). | Designer, from operator request, 2026-12-23 | [Section 4.1](../reference/tillr-landing-call.md#41-one-record-per-call-one-writer), [Section 4.3](../reference/tillr-landing-call.md#43-delivery-forms), [`D-LC6`](../reference/tillr-landing-call.md#D-LC6), [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), and symmetry with `8b3db8fb` and `!d.RunRequest.SessionTurn`. |
| <a id="D-LDI3"></a>`D-LDI3` | **Designer's decision (the owner may overturn this):** Add `(*Loop).releaseLandingDeliveryIdentitySettleFaults` in `tools/tillr-drain/drain/landing_call.go` and invoke it from the periodic fault-release sweep in `tools/tillr-drain/drain/heavy_loop.go` to clear active `ReasonSettleFailed` faults whose detail reports a session-only `landing delivery identity changed` error (equal `worktree` and `item`, differing `session`), leaving cross-worktree, cross-item, staged-answer mismatch, and unrelated faults held. | Clearing all `landing delivery identity changed` faults regardless of worktree/item equality (would mask real cross-lane or cross-item corruption). Requiring manual `tillr drain clear-fault` (contradicts the request's requirement that `settle-failed` clears automatically and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)). | Designer, from operator request, 2026-12-23 | Follows `(*Loop).releaseCallAlreadyAnsweredSettleFaults` and `(*Loop).releaseRebasedBaseSettleFaults`; satisfies [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act). |
