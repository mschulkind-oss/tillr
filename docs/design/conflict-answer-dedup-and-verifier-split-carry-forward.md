---
title: "Deduplicate unanswered conflict-answer dispatches and carry forward verifier split answers"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - drain
  - conflict
  - split
  - spend
  - design
summary: "Settles two independently landable design-seat spend controls (split under F5): (1) deduplicating conflict-answer@v1 dispatches by a canonical normalized conflict + input digest so repeated unanswered dispatches on unchanged inputs park once on whale (ReasonConflictWhale) instead of re-running, and (2) carrying forward verifier split answers (no-split and amended) when item scope and donor/failure evidence have not changed without introducing unmeasured growth thresholds."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ./tillr-item-split.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Deduplicate unanswered conflict-answer dispatches and carry forward verifier split answers

**Status:** 2026-12-22. Accepted design (`stage: DECIDED`) verified against `b1172a41f2ab`. Unbuilt. Zero open questions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents): standing owner rulings ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), [`R-SP2`](./tillr-item-split.md#1-the-ruling), and the 2026-12-16 `S12` amendment in [An oversized item lands in parts, Section 10.5](./tillr-item-split.md#105-no-count-of-attempts-stops-work)) already fix the policy boundaries. Every `D-CAD*` row in the [Decision Ledger](#5-decision-ledger) is a **designer's decision (from an operator request; the owner may overturn this)**; no owner ruling is altered or invented here.

> **In short.** Evaluating the filed request against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) (`P6`) shows flaw `F5`: the request joins two independent spend controls across disjoint drain subsystems that each land and deliver full value alone. This document settles both mechanisms so the parent request splits cleanly into two parallel build parts:
> 1. **`conflict-answer-dedup`:** Persist a canonical `input_digest` on `drain.design-unanswered` and hold once on `ReasonConflictWhale` before re-dispatching `conflict-answer@v1` when an unanswered run already ended on the same conflict and unchanged inputs, while preserving warm-session contradiction repair on changed `ContradictionKey` tuples (`D-CA6`).
> 2. **`verifier-split-carry-forward`:** Persist item-scope and donor/failure-evidence snapshots on `split_calls` (`item.SplitCall`) and carry forward verifier `no-split` and `amended` answers across rebases and non-expanding repairs until item scope, donor size/paths, or refusal failure evidence actually changes, without introducing any unmeasured numeric growth margin (`R-SP2` / `D-SP15`) and without prejudging open [`OQ-SP7`](./tillr-item-split.md#OQ-SP7).

---

## 1. Request audit (`P6`) and ground truth on `b1172a41f2ab`

### 1.1 Flaw catalog audit (`config/tillr/request-flaws.json`)

- **`F5` (several independent behaviors - split only, not amendable):** Clause 1 (deduplicating `conflict-answer@v1` dispatches by normalized conflict + input digest) and Clause 2 (carrying forward verifier split answers when item scope and donor evidence have not changed) touch separate store models (`item.conflict` + `drain.design-unanswered` versus `split_calls` + `item.split-call` / `item.split-answer`), separate planner and settlement paths, and separate test suites. Each part ships with its half of Clause 3's regression tests and is independently useful if the other never lands.
- **`F3` (workflow terminology in Clause 2):** The request prose calls verifier split evaluations `"single-worker@v1 verifier split calls"` and `"another paid single-worker@v1 split evaluation"`. In `b1172a41f2ab`, `splitCallDecision` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) dispatches auxiliary `ReasonSplitCallDesign` (`"split-call-design"`) runs on `Seat: "design"` with `Workflow == nil` (no item workflow attached). Part 2 governs that live `verifierSplitCall` / `splitCallDecision` path.
- **Audit telemetry figures:** The parenthetical 2026-12-22 overnight audit counts in the request header are filer motivation, not measurements build workers may re-query from `.tillr/`.

### 1.2 Live gaps on `b1172a41f2ab`

1. **Conflict-answer repeat gaps:**
   - `DesignEndingKey` in [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go) produces a non-empty `(cause, key)` only for `DesignCauseMissingActor` / `runhistory.RefusalNoOp`, `DesignCauseBlockRemoved`, `runhistory.RefusalGate` (when `Evidence` or `Checks` is non-empty), `runhistory.RefusalFence`, `runhistory.RefusalLand`, and `DesignCauseAnswerContradiction`. Every other unanswered ending (timeout, stream silence, budget exhaustion, settled idle, malformed statement, or unmapped refusal) returns `("", "")`, which `runhistory.RepeatedEnding` ([`tools/tillr-drain/internal/runhistory/returned.go`](../../tools/tillr-drain/internal/runhistory/returned.go)) treats as non-repeating.
   - `settleUnansweredDesignRuns` in [`tools/tillr-drain/drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go) skips `designRepeatOf` when `refusal.Step == RefusalGate` (only its `else` branch checks `designRepeatOf`), and even for non-gate causes `designRepeatOf` triggers only *after* a second paid run finishes.
   - `designBlockRevision` in [`tools/tillr-drain/drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go) hashes `item.DefinitionBodyContent` from `trunkRef` for document-backed items (`BodyRef != ""`), returning `""` for filed requests (`BodyRef == ""`).
   - `conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) performs no input-digest check before dispatching `conflict-answer@v1` (attached via `conflictDesignWorkflow` in [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) and `Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)).
   - `settleUnansweredDesignRuns` intentionally does not record `drain.design-unanswered` for `designInterrupted` runs (`Orphaned`, `AttemptInterrupted`, `run.EndSignal`, `run.EndLeaseReclaimed`, `run.EndRestart`) and skips `hasPiTransportError` runs.
2. **Verifier split carry-forward gaps:**
   - `verifierSplitCall` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) (called from `recordRefusal` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) on `RefusalVerifyNotDone` and `RefusalGate`, and from the pre-verify check in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) selects signals via `splitSignalFor` -> `docintake.SplitSignalFor` ([`tools/tillr-drain/internal/docintake/split.go`](../../tools/tillr-drain/internal/docintake/split.go)), raising `item.SplitSignalS1` on size breach or `item.SplitSignalS12` at `attempt >= item.AttemptSplitLimit` (`4`).
   - Commit `478760ca` replaced `item.S1AnsweredNoSplit` with `verifierNoSplitCovers` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go), which requires exact `call.Status == item.SplitCallStatusNoSplit`, `call.Caller == item.SplitCallerVerifier`, `call.BaseSHA == candidate.BaseSHA`, `call.DonorSHA == candidate.HeadSHA`, and (for `S1`) exact `previous.Files == sig.Files && previous.AddedLines == sig.AddedLines`.
   - Consequently, live verifier split-call suppression has three gaps:
     - `item.SplitCallStatusAmended` (`"amended"`) is never carried forward.
     - Any trunk rebase (`BaseSHA` change) or small repair commit (`HeadSHA` change) invalidates both `S1` and `S12` `no-split` answers, breaking the 2026-12-16 `S12` rule that a `no-split` answer on `S12` holds later `S12` calls for that item ([Section 10.5 of An oversized item lands in parts](./tillr-item-split.md#105-no-count-of-attempts-stops-work)).
     - `item.S1AnsweredNoSplit` in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) is no longer called by live drain routing.

---

## 2. Part 1 (`conflict-answer-dedup`): Deduplicating unanswered `conflict-answer@v1` dispatches

### 2.1 Canonical normalized conflict + input digest (`D-CAD1`)

*Designer's decision (`D-CAD1`, from an operator request; the owner may overturn this).*

Add a pure digest helper (for example `ConflictAnswerInputDigest` in [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go)) that returns a canonical SHA-256 hex digest over five length-delimited or JSON-canonicalized inputs representing everything the `answer` stage receives:

| Input component | Source on `b1172a41f2ab` | Why it is included |
| :--- | :--- | :--- |
| **1. Normalized conflict identity** | `c.ConflictID`, `c.ObstacleKind`, sorted `c.BlockedCriteria`, `c.BodyRef`, and normalized base `c.Text` | Identifies the raised conflict without churning on loop-appended reraise or migration boilerplate (`designReraiseText` in [`design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go), `"Owner escalation is obsolete..."` in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), or whitespace formatting). |
| **2. Item statement revision** | Document-backed (`c.BodyRef != ""`): `designBlockRevision` (digest of `item.DefinitionBodyContent` at `trunkRef`). Filed request (`c.BodyRef == ""`): saved `request_words` hash (`words_hash`) + `item.CurrentEditRevision` ([`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go)) + `item.LatestAmendmentID` ([`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go)). | An in-place edit, amendment, or trunk block update changes the designer's inputs and unlocks a fresh run. |
| **3. Effective staged base / continuation SHA** | `DesignContinuationHead` when resuming a pinned `answer` commit via `prepareDesignContinuation` ([`design_continuation.go`](../../tools/tillr-drain/drain/design_continuation.go)); else `trunkRef` tip SHA when `ConflictAnswerOnTrunk` holds; else `c.ObjectorHeadSHA`. | A new trunk base (on trunk-mode answers) or a new committed `answer` head changes what the designer inspects. |
| **4. Structured check / gate feedback fingerprint** | For `answer-contradiction`: `conflictcheck.ContradictionKey(contradictions)` ([`conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go)). For `RefusalGate`: normalized failing-check ending key from `DesignEndingKey`. Empty when no new structured feedback exists. | Preserves [`D-CA6`](../reference/tillr-conflict-answer-check.md#D-CA6) warm-session repair: a new or shrunk contradiction tuple set changes the digest and dispatches the warm continuation, while an empty-feedback unanswered run keeps the same digest. |
| **5. Design-retry generation** | Maximum `events.seq` (or `0` when none matches) over `drain.retry.design` (`runhistory.DesignRetryKind`, appended with `ObjectType: "run"`, `ObjectID: <supersedes_run_id>`, payload `runhistory.Retry` in [`tools/tillr-drain/internal/runhistory/retries.go`](../../tools/tillr-drain/internal/runhistory/retries.go) carrying `item_id`, `supersedes_run_id`, and optional `reraises_conflict`) where `payload.item_id == c.ItemID` and either `payload.reraises_conflict == c.ConflictID` (which `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go) sets) or (`payload.reraises_conflict == ""` and `payload.supersedes_run_id` matches `c.DesignRunID` or any prior `drain.design-unanswered` mark's `run_id` for `c.ConflictID`). | Ensures an explicit `tillr drain retry` (`AuthorizeDesignRetry`) — as well as legacy/synthetic `drain.retry.design` events without `reraises_conflict` — always starts a fresh generation and dispatches cleanly without assuming a required `conflict_id` field on `runhistory.Retry`. |

Normalization of `c.Text` strips loop-generated suffix paragraphs added after the original obstacle report (matching the prefixes written by `designReraiseText`, `designRepeatQuestion`, `designCycleCeilingQuestion`, `settleConflictAnswerContradiction`, and the obsolete-owner conversion in `conflictDecision`) and collapses surrounding whitespace, leaving the original worker/objector conflict statement intact while letting structured feedback enter strictly through Component 4.

### 2.2 Recording `input_digest`, parking once on `ReasonConflictWhale`, and preserving warm-session repair (`D-CAD2`)

*Designer's decision (`D-CAD2`, from an operator request; the owner may overturn this).*

1. **Persist `input_digest` on `drain.design-unanswered`:** Add `InputDigest string` (`json:"input_digest,omitempty"`) to `desk.DesignUnanswered` in [`tools/tillr-drain/internal/desk/design_unanswered.go`](../../tools/tillr-drain/internal/desk/design_unanswered.go). Every writer of `drain.design-unanswered` (`settleUnansweredDesignRuns` in [`drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go), `settleDesignStatement` in [`drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go), and `settleConflictAnswerContradiction` in [`drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) computes and stores the `InputDigest` of the unanswered run that just settled.
2. **Park once on unchanged inputs at settlement and before dispatch:**
   - **At settlement (`settleUnansweredDesignRuns` and `settleDesignStatement`):** Remove the `RefusalGate` exclusion from `designRepeatOf`, and check whether any unanswered mark for the same `ConflictID` in the current design-retry generation already matches the next dispatch's `InputDigest` (specifically when the run produced no new commit/continuation head and no new structured feedback, so the next dispatch's `InputDigest` equals the settled run's `InputDigest`, OR equals any earlier unanswered mark's `InputDigest` in the same retry generation). When it matches, park the conflict immediately on `whale` (`Status: "whale"`, `WaitingOn: "whale"`, `Mover: "whale"`, `DesignRunID: mark.RunID`, `mark.Reraised = false`, `mark.Repeat = true`, `mark.RepeatOf = matchedRunID`) instead of re-raising to `design`.
   - **At dispatch (`conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)):** Load per-item `desk.DesignUnanswered` marks (and the item's latest `drain.retry.design` seq and scope inputs) into `planDetails` / `planner` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go). Before dispatching a `conflict-answer@v1` run, compute the current `ConflictAnswerInputDigest`. If a prior `drain.design-unanswered` mark for `c.ConflictID` after the latest `drain.retry.design` already carries that exact non-empty `InputDigest` — and this dispatch is not a `BackendMove != nil` failover to a different open backend after an infrastructure failure — do not claim a lane or dispatch; return `ActionHold` with `Seat: "whale"`, `Reason: ReasonConflictWhale`, `DeferredBy: prior.RunID`.
3. **Authority boundary ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) and [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)):** Unanswered-input deduplication holds route strictly to **`whale` (`ReasonConflictWhale`)**, never `ReasonConflictOwner` (`conflict-owner`) or `obstacle-owner`. The hold text names the matched prior unanswered run ID, the input digest, and the clearing moves: change the conflict inputs (amend/edit the item or update the owning design doc), resolve/land manually, split, or run `tillr drain retry --item <id> --run <run-id> --by <actor> --why <what changed>`.
4. **Exemptions preserved:**
   - `designInterrupted` runs (signal, lease reclaim, restart, orphan) and `hasPiTransportError` runs continue not to record `drain.design-unanswered`, so interrupted or transport-errored runs still resume cleanly.
   - `answer-contradiction` returns with a *new* or *shrunk* `ContradictionKey` produce a new `InputDigest` (via Components 3 and 4), so [`D-CA6`](../reference/tillr-conflict-answer-check.md#D-CA6) warm-session continuation remains intact up to identical repeat (`routeDesignRepeat`) or `ContradictionCycleCeiling` (`4`, `routeDesignCycleCeiling`).
   - Legacy `drain.design-unanswered` events lacking `input_digest` (`""`) never match dispatch-time digest dedup and continue using existing `DesignEndingKey` repeat checks.

### 2.3 Part 1 regression-test contract (`D-CAD3`)

*Designer's decision (`D-CAD3`, from an operator request; the owner may overturn this).*

Part 1 must ship unit and drain regression tests covering:
- `ConflictAnswerInputDigest` determinism across loop-appended reraise boilerplate and sensitivity to every real input change (`BodyRef` block digest or filed-request `edit_revision` / `LatestAmendmentID`, staged base/continuation SHA, changed `ContradictionKey`, and `drain.retry.design`).
- A conflict-answer run ending unanswered on unchanged inputs (including `RefusalGate`, `missing-actor`/no-op, and empty-key timeout/unanswered endings) parks once on `ReasonConflictWhale` and does not dispatch a repeat `conflict-answer@v1` run on subsequent planning passes.
- `designInterrupted` and `hasPiTransportError` runs still re-dispatch; a changed `ContradictionKey` + continuation head still dispatches warm-session repair up to `ContradictionCycleCeiling`; and `AuthorizeDesignRetry` (`drain.retry.design`) or an item/block edit changes the digest and dispatches again.
- Mirrored files under `yolo-packs/tillr/` synced via `just pack-sync`.

---

## 3. Part 2 (`verifier-split-carry-forward`): Carrying forward verifier split answers (`no-split` / `amended`)

### 3.1 Policy boundary and non-collision with open [`OQ-SP7`](./tillr-item-split.md#OQ-SP7)

Owner ruling [`R-SP2`](./tillr-item-split.md#1-the-ruling) and [`D-SP15`](./tillr-item-split.md#6-the-signals) forbid unmeasured numeric routing thresholds, and [`OQ-SP7`](./tillr-item-split.md#OQ-SP7) (linked by [`OQ-PFR3`](./partial-delivery-and-forward-progress-ratchets.md#OQ-PFR3)) holds open whether to adopt a `+50%` / `+1,000` added-line growth margin and exclude `split-call` runs from `post_landing_attempt`. Part 2 introduces **zero unmeasured numeric growth margins** and does **not** alter `post_landing_attempt`, `drain-item-fifth-attempt`, or `item.S1AnsweredNoSplit` (preserving `tools/tillr-item/contract/readers/item.txt` and leaving [`OQ-SP7`](./tillr-item-split.md#OQ-SP7) cleanly decidable by the owner). Carry-forward rests solely on **unchanged item scope** and **non-expanding donor/failure evidence**.

### 3.2 Scope and donor/failure-evidence snapshot on `item.SplitCall` (`D-CAD4`)

*Designer's decision (`D-CAD4`, from an operator request; the owner may overturn this).*

Extend `item.SplitCall` in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) and the `split_calls` table in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) (using `store.RegisterColumn` with backward-compatible defaults) with three optional fields:

| Field on `item.SplitCall` | SQLite column on `split_calls` | Value and when stamped |
| :--- | :--- | :--- |
| `ScopeDigest string` (`json:"scope_digest,omitempty"`) | `scope_digest TEXT NOT NULL DEFAULT ''` | Canonical SHA-256 digest of `(edit_revision, effective_amendment_id, landing_cycle_count)` read from `item.CurrentEditRevision`, `item.LatestAmendmentID` (or `call.AmendmentID` when settling `SplitCallStatusAmended`), and the item's count of `land.landing` (`result = 'landed'`) events. Stamped atomically when `AnswerSplitNoSplit` or `MarkSplitCallAmended` settles the call so an `"amended"` answer baselines against the amendment it just recorded. |
| `DonorPaths []string` (`json:"donor_paths,omitempty"`) | `donor_paths BLOB NOT NULL DEFAULT '[]'` | Sorted, deduplicated repo-relative paths changed in `base_sha..donor_sha` (excluding derived `yolo-packs/` copies, matching `measureCandidateSize`). Populated when `verifierSplitCall` builds the pending call and preserved across `RecordSplitCall` / `ReadSplitCalls`. |
| `FailureEvidence []string` (`json:"failure_evidence,omitempty"`) | `failure_evidence BLOB NOT NULL DEFAULT '[]'` | Sorted, deduplicated failure-cause keys from the triggering refusal (`RefusalCauses` / verifier finding places or failing check/test keys; empty for pre-verify size-only calls). Populated by `verifierSplitCall` (taking the refusal's cause keys from `recordRefusal` in [`drain/events.go`](../../tools/tillr-drain/drain/events.go), or empty from the pre-verify check in [`drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)). |

### 3.3 Carry-forward rule replacing exact-SHA `verifierNoSplitCovers` (`D-CAD5`)

*Designer's decision (`D-CAD5`, from an operator request; the owner may overturn this).*

Replace `verifierNoSplitCovers` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) with `verifierSplitAnswerCovers`, invoked by `verifierSplitCall` on every `RefusalVerifyNotDone`, `RefusalGate`, and pre-verify split evaluation. `verifierSplitAnswerCovers` scans `item.ReadSplitCalls(r, candidate.ItemID)` for any prior call where:
- `call.Caller == item.SplitCallerVerifier`, AND
- `call.Status == item.SplitCallStatusNoSplit || call.Status == item.SplitCallStatusAmended`.

A prior answered call suppresses dispatching a new split call when **both** conditions hold:

1. **Item scope is unchanged:**
   - When `call.ScopeDigest != ""`: the item's current `ScopeDigest` (`CurrentEditRevision`, `LatestAmendmentID`, `landing_cycle_count`) equals `call.ScopeDigest`.
   - When `call.ScopeDigest == ""` (legacy rows written before this change): fall back to exact `call.BaseSHA == candidate.BaseSHA && call.DonorSHA == candidate.HeadSHA` so pre-existing history never suppresses unexpectedly.
2. **Donor and failure evidence have not expanded beyond what the answer already saw:**
   - **No new failure cause:** When current `FailureEvidence` is non-empty, every key in current `FailureEvidence` is already present in `call.FailureEvidence` (subset check; if the prior call was a pre-verify size-only call with empty `FailureEvidence` and the new refusal brings concrete verifier/gate failure causes, those count as new failure evidence).
   - **No newly touched paths (both `S1` and `S12`):** When `len(call.DonorPaths) > 0`, every path in current `DonorPaths` is already present in `call.DonorPaths` (subset check).
   - **For `sig.Signal == item.SplitSignalS12`:** The prior answered call carried `item.SplitSignalS12` (or `item.SplitSignalS1`). While item scope, `DonorPaths`, and `FailureEvidence` do not expand and the candidate remains below `S1`'s limits (`!S1Holds`), changing `BaseSHA`, `HeadSHA`, line counts within the already-evaluated `DonorPaths`, or the attempt ordinal alone does **not** trigger another `S12` split evaluation (restoring [Section 10.5 of An oversized item lands in parts](./tillr-item-split.md#105-no-count-of-attempts-stops-work)).
   - **For `sig.Signal == item.SplitSignalS1`:** The prior answered call carried `item.SplitSignalS1` and candidate size has not grown (`sig.Files <= previous.Files && sig.AddedLines <= previous.AddedLines`), in addition to the `DonorPaths` and `FailureEvidence` subset checks above.

**What counts as new evidence and re-enables a split call:**
- Any item scope change: `items.edit_revision` incremented (`EditItem`), a newer `request_amendments` row recorded beyond the answered call's `ScopeDigest`, or a new landing cycle after an intervening `land.landing`.
- Any newly touched path outside `call.DonorPaths` (on either `S1` or `S12`).
- Any donor size growth on `S1` (`sig.Files > previous.Files || sig.AddedLines > previous.AddedLines`), or a previously sub-limit `S12` candidate growing across the `S1` limits into an `S1` breach (in-place line edits inside the same `DonorPaths` that remain below `S1` limits do not re-trigger `S12`).
- Any new failure evidence: a refusal failure cause not present in `call.FailureEvidence` (including the first concrete verifier/gate failure causes after a pre-verify size-only `no-split`).

**Interaction with [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md):** When `verifierSplitAnswerCovers` suppresses a repeat split call on unchanged scope and evidence, `verifierSplitCall` returns `(nil, nil)`, so `recordRefusal` proceeds cleanly without re-dispatching `ReasonSplitCallDesign` and without blocking downstream convergence routing (`D-MC3`).

### 3.4 Part 2 regression-test contract (`D-CAD6`)

*Designer's decision (`D-CAD6`, from an operator request; the owner may overturn this).*

Part 2 must ship unit and drain regression tests in [`tools/tillr-item/item/split_test.go`](../../tools/tillr-item/item/split_test.go) and [`tools/tillr-drain/drain/split_call_test.go`](../../tools/tillr-drain/drain/split_call_test.go) / [`tools/tillr-drain/drain/split_test.go`](../../tools/tillr-drain/drain/split_test.go) proving:
- Consecutive verifier or pre-verify attempts after a `no-split` answer on `S12` or non-growing `S1` with unchanged item scope, subset `DonorPaths`, and subset `FailureEvidence` do **not** record a new `item.split-call` or dispatch `ReasonSplitCallDesign`, even when `BaseSHA` and `HeadSHA` advance.
- A verifier `amended` split answer (`SplitCallStatusAmended`) carries forward under its post-amendment `ScopeDigest` without immediately re-triggering on unchanged donor/failure evidence.
- Each form of new evidence — an in-place edit (`edit_revision`), a later amendment, a newly touched path outside `call.DonorPaths` (on `S1` or `S12`), donor size growth on `S1` (or `S12` escalating into `S1`), a new refusal failure cause, or a new landing cycle — **does** record a fresh pending `item.split-call`, while sub-limit line edits within the same `DonorPaths` do not re-trigger `S12`.
- Legacy `split_calls` rows with empty `scope_digest` remain safe (exact-SHA fallback), and `just pack-sync` keeps mirrored `yolo-packs/tillr/` files in sync.

---

## 4. Non-goals and invariants

- **No numeric retry cap or unmeasured growth percentage:** Neither part adds an arbitrary attempt cap or unmeasured size-growth margin (`R-SP2` / `D-SP15`). Open [`OQ-SP7`](./tillr-item-split.md#OQ-SP7) stays untouched for the owner.
- **No `conflict-owner` or `obstacle-owner` holds:** Deduplicated unanswered conflict-answer runs route strictly to `ReasonConflictWhale` ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)).
- **No `item.S1AnsweredNoSplit` signature breakage:** The exported reader in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) remains intact for contract compatibility.
- **No `<!-- tillr: item ... -->` blocks:** Both split parts are ordinary filed requests with no document item blocks.

---

## 5. Decision Ledger

Every row below is a **designer's decision (from an operator request; the owner may overturn this)** settled on 2026-12-22 within standing owner rulings ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), [`R-SP2`](./tillr-item-split.md#1-the-ruling), and the 2026-12-16 `S12` amendment).

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAD1"></a>[`D-CAD1`](#D-CAD1) | **Designer's decision (from an operator request; the owner may overturn this):** Define `ConflictAnswerInputDigest` over normalized conflict identity (stripping loop-generated reraise boilerplate), item statement revision (`designBlockRevision` for document blocks; `words_hash` + `edit_revision` + `LatestAmendmentID` for filed requests), effective staged base/continuation SHA, structured check/gate feedback fingerprint (`ContradictionKey` / gate ending key), and latest matching `drain.retry.design` generation (`runhistory.Retry` with `item_id == c.ItemID` and `reraises_conflict == c.ConflictID`, or empty `reraises_conflict` with `supersedes_run_id` matching `c.DesignRunID` or a prior unanswered mark on `c.ConflictID`). **Rejected:** Hashing raw `c.Text` (churns on every reraise footer); keying only on `ConflictID` (would block valid edits, amendments, and changed contradictions); assuming a required `conflict_id` field on `runhistory.Retry`. | 2026-12-22, designer | [Section 2.1](#21-canonical-normalized-conflict--input-digest-d-cad1) | No |
| <a id="D-CAD2"></a>[`D-CAD2`](#D-CAD2) | **Designer's decision (from an operator request; the owner may overturn this):** Record `input_digest` on `drain.design-unanswered`, remove the `RefusalGate` repeat-check exclusion, and hold once on `ReasonConflictWhale` (never `conflict-owner`) at settlement and in `conflictDecision` before re-dispatching `conflict-answer@v1` when an unanswered mark in the current retry generation already matches `InputDigest` (exempting `designInterrupted`, `hasPiTransportError`, changed `ContradictionKey` warm continuations, and `BackendMove` failovers). **Rejected:** Routing to `conflict-owner` (forbidden by Operating Ruling 2.6); checking repeats only after paying for a second run. | 2026-12-22, designer | [Section 2.2](#22-recording-input_digest-parking-once-on-reasonconflictwhale-and-preserving-warm-session-repair-d-cad2) | No |
| <a id="D-CAD3"></a>[`D-CAD3`](#D-CAD3) | **Designer's decision (from an operator request; the owner may overturn this):** Require unit and drain regression tests for digest stability/sensitivity, single-hold `ReasonConflictWhale` deduplication across gate/no-op/empty-key unanswered endings, preserved interrupted/transport/warm-contradiction behavior, and `drain.retry.design` / input-change release. | 2026-12-22, designer | [Section 2.3](#23-part-1-regression-test-contract-d-cad3) | No |
| <a id="D-CAD4"></a>[`D-CAD4`](#D-CAD4) | **Designer's decision (from an operator request; the owner may overturn this):** Persist backward-compatible `scope_digest`, `donor_paths`, and `failure_evidence` columns on `split_calls` (`item.SplitCall`), stamping `scope_digest` at `AnswerSplitNoSplit` and `MarkSplitCallAmended` (against the newly recorded `AmendmentID` on amended calls). **Rejected:** Re-deriving historical git diffs at every refusal (fragile after ref cleanup and expensive). | 2026-12-22, designer | [Section 3.2](#32-scope-and-donorfailure-evidence-snapshot-on-itemsplitcall-d-cad4) | No |
| <a id="D-CAD5"></a>[`D-CAD5`](#D-CAD5) | **Designer's decision (from an operator request; the owner may overturn this):** Replace exact-SHA `verifierNoSplitCovers` with `verifierSplitAnswerCovers` covering both `SplitCallStatusNoSplit` and `SplitCallStatusAmended` when `ScopeDigest` is unchanged, `FailureEvidence` has no new cause, `DonorPaths` stays a subset of the answered donor (for both `S1` and `S12`), and for `S1` candidate size is non-growing (`Files`/`AddedLines` <= answered snapshot); sub-limit line edits within the same `DonorPaths` do not re-trigger `S12` unless the diff crosses into `S1`. **Rejected:** Keeping exact `BaseSHA`/`DonorSHA` matching (causes `no-split -> no-split` loops on rebases and minor fixes); re-triggering `S12` on every sub-limit line edit in the same files; adopting an unmeasured `+50%` / `+1,000`-line growth margin without an owner ruling on [`OQ-SP7`](./tillr-item-split.md#OQ-SP7). | 2026-12-22, designer | [Section 3.3](#33-carry-forward-rule-replacing-exact-sha-verifiernosplitcovers-d-cad5) | No |
| <a id="D-CAD6"></a>[`D-CAD6`](#D-CAD6) | **Designer's decision (from an operator request; the owner may overturn this):** Require unit and drain regression tests proving `no-split` and `amended` carry-forward across advancing `BaseSHA`/`HeadSHA` (including sub-limit `S12` edits within the same `DonorPaths`), re-triggering on scope change / new changed path (on `S1` or `S12`) / `S1` donor growth or `S12`-to-`S1` escalation / new failure cause / new landing cycle, legacy empty-`scope_digest` safety, and `just pack-sync` mirror parity. | 2026-12-22, designer | [Section 3.4](#34-part-2-regression-test-contract-d-cad6) | No |

---

## 6. Build map and traps (three slices)

To keep each build turn bounded for the ordinary `build` seat, the work delivers in three slices (two sequential slices for Part 1 plus one independent slice for Part 2):

1. **Slice 1 (`conflict-answer-digest`, [`D-CAD1`](#D-CAD1), [`D-CAD2`](#D-CAD2) step 1, [`D-CAD3`](#D-CAD3)):**
   - Add a pure input struct, `ConflictAnswerInputDigest`, and the `drain.retry.design` generation lookup helper in [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go).
   - Add `InputDigest string` (`json:"input_digest,omitempty"`) to `desk.DesignUnanswered` in [`tools/tillr-drain/internal/desk/design_unanswered.go`](../../tools/tillr-drain/internal/desk/design_unanswered.go) and populate it in `settleUnansweredDesignRuns` ([`tools/tillr-drain/drain/design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go)), `settleDesignStatement` ([`tools/tillr-drain/drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go)), and `settleConflictAnswerContradiction` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)).
   - Add unit tests in `tools/tillr-drain/internal/desk/` covering boilerplate normalization, all five digest components (including empty `reraises_conflict` fallback), and `input_digest` JSON round-trip. Run `just pack-sync`.
2. **Slice 2 (`conflict-answer-dedup-hold`, [`D-CAD2`](#D-CAD2), [`D-CAD3`](#D-CAD3); follows `conflict-answer-digest`):**
   - Remove the `RefusalGate` exclusion from `designRepeatOf` in `settleUnansweredDesignRuns` and park on `ReasonConflictWhale` when settlement would re-raise with an already-unanswered `InputDigest` in the current design-retry generation.
   - Load per-item `desk.DesignUnanswered` marks, statement-revision inputs, and latest matching `drain.retry.design` generation into `planDetails` / `planner` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), and enforce the dispatch-time `ReasonConflictWhale` hold in `conflictDecision` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) when `BackendMove == nil`.
   - Add drain regression tests in `tools/tillr-drain/drain/` covering single-hold deduplication, preserved `designInterrupted` / `hasPiTransportError` / `BackendMove` / changed-`ContradictionKey` warm continuations (`D-CA6`), legacy empty-`input_digest` marks, and `drain.retry.design` / input-change release. Run `just pack-sync`.
3. **Slice 3 (`verifier-split-carry-forward`, [`D-CAD4`](#D-CAD4), [`D-CAD5`](#D-CAD5), [`D-CAD6`](#D-CAD6); independent):**
   - Register backward-compatible `scope_digest`, `donor_paths`, and `failure_evidence` columns on `split_calls` via `store.RegisterColumn` in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), add matching `omitempty` fields on `item.SplitCall` in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go), and stamp `ScopeDigest` in `AnswerSplitNoSplit` and `MarkSplitCallAmended` (against `call.AmendmentID` on amended calls) while keeping `item.S1AnsweredNoSplit` intact.
   - Populate `DonorPaths` and `FailureEvidence` in `verifierSplitCall` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go), fed by `recordRefusal` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) and empty from pre-verify in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) and replace `verifierNoSplitCovers` with `verifierSplitAnswerCovers` (preserving exact-SHA fallback on legacy empty-`scope_digest` rows).
   - Add unit and drain regression tests in [`tools/tillr-item/item/split_test.go`](../../tools/tillr-item/item/split_test.go), [`tools/tillr-drain/drain/split_call_test.go`](../../tools/tillr-drain/drain/split_call_test.go), and [`tools/tillr-drain/drain/split_test.go`](../../tools/tillr-drain/drain/split_test.go). Run `just pack-sync`.

**Traps to avoid:**
- **Do not hash raw `c.Text`:** strip loop-generated reraise, repeat, cycle-ceiling, contradiction, obsolete-owner, and `tillr drain retry` footers before hashing (`D-CAD1`).
- **Do not query `drain.retry.design` with `object_type = 'item'`:** `AuthorizeDesignRetry` ([`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go)) appends `runhistory.DesignRetryKind` with `ObjectType: "run"` and `ObjectID: &req.RunID`. Match `payload.item_id == c.ItemID` with `payload.reraises_conflict == c.ConflictID` (or empty `reraises_conflict` and `supersedes_run_id` matching `c.DesignRunID` or a prior unanswered mark on `c.ConflictID`).
- **Never emit `ReasonConflictOwner` (`conflict-owner`):** route dedup holds strictly to `ReasonConflictWhale` ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)).
- **Do not add unmeasured growth margins or alter `post_landing_attempt`:** leave [`OQ-SP7`](./tillr-item-split.md#OQ-SP7) and `item.S1AnsweredNoSplit` (`tools/tillr-item/contract/readers/item.txt`) untouched.
