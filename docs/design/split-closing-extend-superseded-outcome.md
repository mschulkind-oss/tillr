---
title: "Allow split-closing-extend to settle a split parent as superseded instead of wedging on missing split-extension.json"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-24
tags:
  - tillr
  - drain
  - split
  - closing-extend
  - design
summary: "Adds an explicit structured superseded outcome to split-extension.json on split-closing-extend when all unmet parent criteria from recorded closing-check findings were superseded by mechanically verified landed trunk references, adds a split_closed terminal state to candidate-landing.sm, and settles the parent atomically in SQLite (authoritative commit point) via item.RecordFinding, item.Close, and drain.split-closing-closed alongside a derived closing-superseded.json audit receipt without wedging in needs-you."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/authority-not-approval.md
  - tillr-item-split.md
vantage:
  status-chip: true
---

# Allow `split-closing-extend` to settle a split parent as superseded instead of wedging on missing `split-extension.json`

**Status:** 2026-12-24. Partly built. `e790406c` landed the superseded exit on trunk. Still to build under `scse1`: refusing every commit the parent or its parts ever landed ([Section 2.2](#22-scope-boundary-finding-coverage-landed-evidence-verification-and-trust-boundary-d-scse2)), complete refusal messages, one brief correction ([Section 3.3](#33-authoritative-commit-point-derived-receipt-brief-updates-and-read-projections-d-scse5)) and the missing tests. Verified on `05e99e555029`; the diagnosis in Section 1 describes the older tree `56364aadd508`.

**Design settlement:** This design is at `status: accepted`, `stage: DECIDED` with zero unanswered questions. The [companion plan](./split-closing-extend-superseded-outcome-plan.md) is accepted at the same stage and lists what is already on trunk and what remains.

> **In short.** When every required part of a split parent had landed but a later landed decision on trunk superseded the parent's remaining criteria, `split-closing-extend` had no legal output before `e790406c` except adding a new part, so a design run that refused to regress trunk exited without writing `split-extension.json` and wedged the parent in `needs-you`. Adding a strict `"outcome": "superseded"` JSON contract to `split-extension.json` — requiring recorded unmet closing-check findings, complete criterion coverage, and mechanically verified landed trunk references, with SQLite (`item.RecordFinding`, `item.Close`, `drain.split-closing-closed`) as the sole authoritative commit point and `closing-superseded.json` as a derived audit receipt — resolves the parent cleanly, unblocks downstream dependents, and keeps the closure auditable and losslessly reversible.

**Why it matters.** On 2026-12-22, consumer report Flapboard `TILLR-457` (`forms-auto-qa`) recorded split parent `item-ec2-experiment-resumable-runner-err1` after all 6/6 required parts landed: its closing check flagged `c2`–`c4` as unmet because later landed item `err6` had superseded those criteria on trunk. The `closing-extend` design run correctly declined to file a contradicting split part and exited `0` without writing `split-extension.json`, wedging the parent in `needs-you` (`missing split-extension.json: no such file or directory`) until manual operator intervention — violating [Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next).

**The shape.** One new mutually exclusive `"outcome": "superseded"` payload in `split-extension.json` (valid only on `split-closing-extend`), one new `split_closed` terminal state and `SplitExtendSuperseded` transition in [`candidate-landing.sm`](../../tools/tillr-drain/internal/candland/candidate-landing.sm), one atomic `WriteTx` settlement in `settleExtend` ([`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go)) using existing `item.RecordFinding` and `item.Close`, and matching event-replay support in `ReadState` and [`tools/tillr-view/split.go`](../../tools/tillr-view/split.go).

**Cost.** Adds one event kind (`drain.split-closing-closed`), one derived audit receipt (`closing-superseded.json`), one ancestry callback (`Env.IsCommitAncestor`), one optional `Env.OnClose` hook callback, and one `statemap` terminal state (`split_closed`). Zero changes to `tools/tillr-item` schema or lifecycle rules, zero changes to `split-defective-repair`, and zero loosening of `MissingOutput` holds when a run omits `split-extension.json`.

**Start at [Section 2](#2-structured-superseded-outcome-and-validation-d-scse1-d-scse2)** — the `split-extension.json` schema and strict criterion-coverage rules.

**Needs your ruling:** None. All decisions below are **designer's decisions** (synthesized from the filed consumer request under standing [operating rulings](../reference/operating-rulings.md) and [Authority, not approval](../reference/authority-not-approval.md)), not owner rulings; the owner may overturn any entry in [Section 6](#6-decision-ledger).

**Reads with:** [`split-closing-extend-superseded-outcome-plan.md`](./split-closing-extend-superseded-outcome-plan.md) (the single-slice build plan), [An oversized item lands in parts](./tillr-item-split.md#75-when-the-parent-is-finished) (split-closing extension and circuit-breaker context), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Diagnosis on `56364aadd508`

Inspecting [`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) and [`tools/tillr-drain/internal/candland/candidate-landing.sm`](../../tools/tillr-drain/internal/candland/candidate-landing.sm) at `56364aadd508` establishes why `split-closing-extend` wedges when parent criteria are superseded after all required parts land:

1. **The extension brief and parser admit only part additions on `split-closing-extend`.**
   - `FormatExtensionBrief` instructs the design seat unconditionally to *"Write a SplitExtension JSON object to `<outPath>` adding at least one new required part"*.
   - `parseExtensionOrOwnerDecision` accepts only a `SplitExtension` (top-level keys `replaces`, `parts`, `coverage`) or `owner_decision` (`{"owner_decision": true, "question": "..."}`), and `settleExtend` rejects `owner_decision` on `split-closing-extend` as an invalid refusal (`owner_decision is only valid when repairing a defective required part`).
   - `settleExtend` enforces `after > before` (`extension added no new split parts`), so an empty `parts` list is also refused.
2. **A design seat that refuses to implement superseded criteria has no valid exit.**
   - When all required parts of a split parent have landed and a later landed commit or item on trunk has superseded the unmet criteria flagged by `drain.split-closing-finding`, adding a new part would contradict or regress later landed work.
   - Because no structured close/superseded outcome exists, a design run that declines to write `split-extension.json` hits `os.ReadFile(extOut)` error → `SettleSplitExtendInput{MissingOutput: true}` → `SplitExtendRunFailed` → `HoldSplitExtendOperator`, wedging the parent in `StateBlocked` (`class: "needs you"`, `mover: "drain; ... missing split-extension.json"`).
3. **Why standing rulings settle the authority boundary without an owner OQ.**
   - Under [Authority, not approval](../reference/authority-not-approval.md#placing-an-operation), closing a split parent whose parts have all landed and whose remaining unmet criteria were superseded by mechanically verified landed trunk references destroys no unpublished work: every part's landed commits remain on trunk, the closure commits an auditable evidence packet atomically in SQLite with the state change, and `item.Reopen` can restore the parent to `blocked` with its split wait intact if the owner overturns the design seat's judgment. That satisfies Placement Test 2 (**Delegated**).
   - Under [Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), routine lifecycle resolution belongs inside `tillr` rather than stopping on `needs you / drain;`.
   - Under [Operating ruling 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions is preferred when standing rulings decide the boundary without contradicting any owner ruling (`R-SP1`, [`OQ-SP1`](./tillr-item-split.md#OQ-SP1), `R-SP2`, and [`OQ-SP3`](./tillr-item-split.md#OQ-SP3) are untouched; [`D-SP9`](./tillr-item-split.md#D-SP9) is a designer's decision).

---

## 2. Structured `superseded` outcome and validation (`D-SCSE1`, `D-SCSE2`)

### 2.1 `split-extension.json` schema for `outcome: "superseded"` (`D-SCSE1`)

Keep the single declared deliverable path (`<durableDir>/split-extension.json`) unchanged so staging, preflight checks, and existing `SplitExtension` callers remain fully backward-compatible. Extend `parseExtensionOrOwnerDecision` (refactored as a pure parser `parseExtensionOutput`) to recognize a third, mutually exclusive top-level JSON shape whenever the top-level object contains an `"outcome"` key:

```json
{
  "outcome": "superseded",
  "reason": "Parent criteria c2-c4 were superseded by later landed item err6, which replaced the resume contract on trunk.",
  "superseded_criteria": ["c2", "c3", "c4"],
  "evidence": [
    "commit:<landed-sha>",
    "item:<superseding-item-id>"
  ]
}
```

**Strict parsing rules (all enforced purely before any store write):**

1. **Existing hygiene guards stay first:** `utf8.Valid`, `CheckSplitJSONSurrogates`, `UniqueJSON` (no duplicate keys at any depth), and single-JSON-object check (no trailing tokens).
2. **Mutual exclusivity:** Decoding the superseded payload into a dedicated struct (`supersededOutcomeOutput`) uses `dec.DisallowUnknownFields()`, permitting **only** `outcome`, `reason`, `superseded_criteria`, and `evidence`. Mixing `"outcome"` with `"parts"`, `"coverage"`, `"replaces"`, or `"owner_decision"` fails with an explicit schema refusal (`InvalidExtension`).
3. **Canonical outcome value:** `"outcome"` must equal `"superseded"` exactly (case-sensitive; no alias values such as `"close-parent"` or `"no-change"`). Any other value returns a schema refusal naming `"superseded"` as the only valid `outcome`.
4. **Required fields:**
   - `"reason"` must be non-empty after `strings.TrimSpace` and explain how the cited landed reference(s) superseded the listed criteria.
   - `"superseded_criteria"` must be a non-empty array of unique, non-empty trimmed strings (reject empty arrays, whitespace-only entries, and duplicates).
   - `"evidence"` must be a non-empty array of unique, non-empty trimmed **typed pointers** matching one of three forms (rejecting freeform prose strings, unknown prefixes, and duplicates):
     - `commit:<hex-sha>` where `<hex-sha>` matches `^[0-9a-fA-F]{7,40}$`;
     - `item:<item-id>` where `<item-id>` is a non-empty token containing no whitespace;
     - `doc:<repo-relative-path>` where `<repo-relative-path>` is a non-empty clean relative path (not absolute, no `..` traversal segment).
   - At least one entry in `"evidence"` must be a `commit:<hex-sha>` or `item:<item-id>` pointer (`doc:<path>` is supporting context only and cannot alone satisfy the landed-reference requirement). Any format violation routes through `refuseExtend` (`InvalidExtension`), which automatically retries the design seat with the exact refusal message in `Prior Extension Refusals` rather than parking on a dead mover.
5. **No silent fallback on missing file:** If `split-extension.json` does not exist on disk, `settleExtend` continues to route through `SettleSplitExtendInput{MissingOutput: true}` → `HoldSplitExtendOperator`. A missing output file is never inferred to mean `"superseded"`.

### 2.2 Scope boundary, finding coverage, landed-evidence verification, and trust boundary (`D-SCSE2`)

- **Valid only on `split-closing-extend` (`StateSplitExtending`):**
  - On `split-defective-repair` (`len(defectiveParts) > 0`, `StateSplitDefectiveExtending`), at least one required part failed to land and the design seat already has `owner_decision` under [`D-SP16`](./tillr-item-split.md#D-SP16). If a `split-defective-repair` run emits `"outcome": "superseded"`, `settleExtend` refuses it with `SettleSplitExtendInput{Superseded: true, RepeatSameRefusal: repeatReason(reason)}` and reason `"outcome \"superseded\" is only valid on split-closing-extend, not defective-part repair; emit a replacement SplitExtension or owner_decision"`, following `StateSplitDefectiveExtending`'s refusal and repeat-refusal hold transitions.
- **Mandatory recorded closing-check findings and full criterion coverage (pure `validateSupersededOutcome`):**
  - `"outcome": "superseded"` is **forbidden when no unmet closing-check findings exist**: `validateSupersededOutcome` unconditionally requires `st.Finding != nil && len(st.Finding.Findings) > 0`. If `st.Finding == nil` or `len(st.Finding.Findings) == 0`, settlement refuses with `InvalidExtension` (`"outcome \"superseded\" requires recorded unmet closing-check findings"`).
  - Every ID in `superseded_criteria` must match a stored criterion ID of the parent; unknown IDs fail with an `InvalidExtension` refusal listing them.
  - Every `CriterionID` in `st.Finding.Findings` must appear in `superseded_criteria`; any omitted finding criterion fails with an `InvalidExtension` refusal naming the unaddressed criterion ID(s). Each of these two refusals lists every offending ID at once, so one retry can fix them all before the 3-refusal circuit breaker trips.
  - **Partial-supersession boundary:** If a closing check flags `c2` (superseded) and `c3` (genuinely missing work), `"outcome": "superseded"` is **forbidden** because `c3` still requires a delivered part; the design seat must extend the split for the remaining work rather than silently dropping `c3`.
- **Mechanical verification of landed references (no unsupported assertions):**
  - Before entering `WriteTx`, `settleExtend` resolves the current trunk tip `trunkSHA` via `env.RevParse(ctx, env.Root, env.TrunkRef)` (failing with an infrastructure error to `Advance` if `env.RevParse` fails or returns empty, or if `env.IsCommitAncestor == nil` — never failing open). Because `trunkSHA` succeeded against `env.Root`, Git availability and repository validity are established before checking agent-supplied pointers.
  - `settleExtend` mechanically verifies **every** pointer in `evidence` (not just the first) and requires at least one verified landed `commit:` or `item:` reference:
    1. **Every `commit:<hex-sha>`:**
       - Resolve `<hex-sha>^{commit}` via `env.RevParse(ctx, env.Root, sha+"^{commit}")` to a full 40-character lowercase commit OID. If `ctx.Err() != nil`, return `ctx.Err()` to `Advance`; otherwise an unresolvable object fails with an `InvalidExtension` refusal.
       - Verify ancestry on trunk via a new `env.IsCommitAncestor(ctx, env.Root, fullSHA, trunkSHA) (bool, error)` callback, wired in `advanceSplitClosingChecks` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) to existing `containsCommit` (`lanepool.ContainsCommit` via [`tools/tillr-drain/drain/lanepool_bridge.go`](../../tools/tillr-drain/drain/lanepool_bridge.go), which uses `git merge-base --is-ancestor`, distinguishes exit `1` non-ancestry `(false, nil)` from Git infrastructure errors `(false, err)`, and translates through recorded trunk rewrites via `fixer.RewriteTranslate`). A `(false, nil)` result fails with an `InvalidExtension` refusal (`"evidence commit <sha> is not an ancestor of trunk <trunkSHA>"`); a `(false, err)` result returns an infrastructure error to `Advance`.
       - Canonicalize each verified commit pointer to `commit:<fullSHA>` (and reject duplicates produced by canonicalizing short and long forms of the same commit) before recording in `items.finding`, `ClosedPayload`, and `closing-superseded.json`.
       - Inside `WriteTx`, verify `<fullSHA>` is **not** a commit that `parent` or any of its split parts (every entry in `statement.Parts`, replaced parts included) has **ever** landed; self-citation fails with `InvalidExtension`. The set is every non-empty `trunk_after` from those items' `landings` rows with `result = 'landed'`, whatever their `kind` or revert status, plus every replacement reached by following `trunk_rewrites` from `old_sha` to `new_sha`. `landings[].Commit` from `readInputs` is not enough: it holds only each part's current landing, so an earlier or reverted landing that is still a trunk ancestor would pass. Rows with any other `result` must be left out, because a refused or conflicted landing records the trunk tip it saw, which is another item's commit and may be the very commit that supersedes the criteria. Settlement intentionally does **not** require `<fullSHA>` to post-date the parent's final split-part landing, because a superseding decision frequently lands on trunk while a multi-part split is still in flight (as when an unrelated fix lands between part 3 and part 6 of a 6-part split).
    2. **Every `item:<item-id>` (verified inside `WriteTx` under the write lock):**
       - Verify `<item-id>` is neither `parent` itself nor any of `parent`'s own split-part item IDs (`item.SplitPartID(parent, p.Label)` across all `statement.Parts`, including replaced parts); self-citation fails with `InvalidExtension`.
       - Verify against `items` that `item_id` exists in the store and has `state == "landed"`. An unknown or non-landed item fails with `InvalidExtension` (noting that after an ephemeral store rebuild where an older landed item is no longer in `state.db`, the design seat must cite its landed `commit:<sha>` from Git history instead).
    3. **Every `doc:<repo-relative-path>` (supporting context only, verified before `WriteTx`):**
       - Verify the cleaned repo-relative path exists in `trunkSHA`'s Git tree via `env.RevParse(ctx, env.Root, trunkSHA+":"+cleanPath)` (if `ctx.Err() != nil`, return `ctx.Err()`; otherwise a missing path fails with `InvalidExtension`). A payload carrying only `doc:` pointers fails with `InvalidExtension` because at least one verified `commit:` or `item:` landed reference is required.
  - Every schema, coverage, self-citation, or unverified-reference failure routes through `refuseExtend` (`InvalidExtension`), counting toward the existing 3-refusal circuit breaker ([`D-SP20`](./tillr-item-split.md#D-SP20)) and `RepeatSameRefusal`, and feeding the exact refusal reason into the next retry brief's `Prior Extension Refusals` list.
- **Explicit trust boundary for semantic supersession:**
  - Mechanical settlement proves **(1)** unmet closing-check findings exist and every finding criterion is named in `superseded_criteria`, and **(2)** every cited `commit:`/`item:`/`doc:` pointer actually exists and landed on trunk outside the parent's own split parts.
  - Whether those verified landed decisions **semantically supersede** the parent's unmet criteria (i.e., that implementing the unmet criteria would contradict or regress the cited landed work rather than merely filling a gap) cannot be proved mechanically from Git ancestry alone.
  - **The `design` seat is explicitly trusted to make that semantic supersession judgment** once mechanical verification passes. Under [Authority, not approval](../reference/authority-not-approval.md#placing-an-operation), this is a **Delegated** operation (Placement Test 2): every part's landed commits remain on trunk, the canonicalized verified landed pointers and `reason` are committed durably in SQLite and the audit receipt, and the owner can overturn the judgment losslessly with `tillr item reopen <parent>`.

---

## 3. Atomic parent settlement, state machine, and projections (`D-SCSE3`, `D-SCSE4`, `D-SCSE5`)

### 3.1 Terminal item state: `closed` with `item.Finding` rather than `resolved-elsewhere` or `landed` (`D-SCSE3`)

When a valid `"outcome": "superseded"` settles a `split-closing-extend` run, the split parent transitions to **`closed`** via existing [`item.RecordFinding`](../../tools/tillr-item/item/lifecycle.go) followed by [`item.Close`](../../tools/tillr-item/item/lifecycle.go) inside a single store `WriteTx`.

**Why `closed` + `item.Finding` wins over the two alternatives:**

- **Why not `landed`:** `checkTerminalEvidence` and `checkLandedCriteria` in [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) require every non-live-run criterion to carry a passing `done` verdict plus a landing or `drain.graph-completed` receipt. The closing check returned `not-done` on the superseded criteria; marking the parent `landed` (or emitting `drain.graph-completed`) would either fail `landed-criteria-unmet` or falsely claim the superseded criteria were satisfied.
- **Why not `resolved-elsewhere`:** In [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json), `resolved-elsewhere` has only one outgoing transition: back to `in-queue`. Reopening a split parent from `resolved-elsewhere` would move it into `in-queue` and strip its `waiting_on.source = "split"` wait — violating [`D-SP1`](./tillr-item-split.md#72-parts-and-the-parent) (*"never dispatched to a plan or build step again"*). In addition, `checkStateReceipt` in [`tools/tillr-item/item/finished_receipt.go`](../../tools/tillr-item/item/finished_receipt.go) restricts `resolves_via` to a single `item:<id>`, `commit:<hex>`, or `doc:<path>` pointer (rejecting an `item:<id>` absent after an ephemeral store rebuild), and `RequiredPartSatisfied` in [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) does not treat `resolved-elsewhere` as a satisfied nested part.
- **Why `closed` + `item.Finding` fits every existing invariant untouched:**
  1. `item.RecordFinding` records `Cause: "superseded"`, `Evidence: strings.Join(canonicalEvidence, "; ")`, `WhyNoChange: sup.Reason`, `EvaluatedHead: trunkSHA`, and `WorkerRun: runID` on `items.finding`.
  2. Calling `item.Close(ctx, tx, parent, "superseded: "+sup.Reason, closedBy, at)` in the same `WriteTx` sees `p.Finding != nil`, so `refuseOpenDependents` permits closing even when open `blocked_by` dependents exist.
  3. `item.Close` atomically saves `closed_from = "blocked"` (preserving `waiting_on`), clears active holds and condition waits, records the `"close"` lifecycle event, and runs `releaseWaitersOnClose` to unblock downstream `waiting_on: item:<parent>` waiters whose other blockers are satisfied.
  4. `readiness.EdgeSatisfied` in [`tools/tillr-drain/readiness/readiness.go`](../../tools/tillr-drain/readiness/readiness.go) treats `targetState == "closed" && hasFinding` as satisfying both `blocked_by` and `after` edges.
  5. `RequiredPartSatisfied` in [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) already treats `hasFinding && state == "closed" && !item.IsDefectiveClose(state, closeReason)` as satisfied when a split parent is itself a required part of a grandparent split.
  6. `item.Reopen` restores `closed_from` (`blocked` with split `waiting_on` intact) and clears `finding` if the owner ever overturns the design seat's decision.

**Actor and `EvaluatedHead` details:**

- `closedBy` is `"run=" + runID + ";route=" + started.Route` when `started.Route != ""` (matching `settleCheck`'s judge actor), falling back to `"run=" + runID` when `started.Route == ""`.
- `trunkSHA` is resolved via `env.RevParse(ctx, env.Root, env.TrunkRef)` before entering `WriteTx` — the exact trunk tip against which every `commit:` and `doc:` pointer in `evidence` was verified — ensuring `EvaluatedHead` is always non-empty and matches the verified trunk snapshot.

### 3.2 `candidate-landing.sm` state-machine transition (`D-SCSE4`)

Extend [`tools/tillr-drain/internal/candland/candidate-landing.sm`](../../tools/tillr-drain/internal/candland/candidate-landing.sm) and [`tools/tillr-drain/internal/candland/handlers.go`](../../tools/tillr-drain/internal/candland/handlers.go), then regenerate [`zz_generated_transitions.go`](../../tools/tillr-drain/internal/candland/zz_generated_transitions.go) and [`docs/reference/candidate-landing-transitions.md`](../reference/candidate-landing-transitions.md):

- **New terminal state:** `state split_closed terminal` — *"Split parent closing extension declared all unmet parent criteria superseded by later landed decisions; structured finding, closing-superseded receipt, and drain.split-closing-closed recorded, and item state closed."*
- **Extended event input:** add `Superseded bool` to `event settle_split_extend`.
- **New transition from `split_extending`:**
  ```text
  from split_extending on settle_split_extend -> split_closed
    guard  SplitExtendSuperseded
    effect CloseSplitParentSuperseded
    actor  drain
    code   "settleExtend in tools/tillr-drain/internal/splitclosing/split_closing.go"
  ```
- **Guard exclusivity in `handlers.go`:**
  - `SplitExtendSuperseded`: `!in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidExtension && !in.OwnerDecision && in.Superseded`.
  - `SplitExtendApplied`: add `&& !in.Superseded`.
  - `CloseSplitParentSuperseded`: returns `SettleSplitExtendOutput{Action: "close-superseded"}`.
  - On `StateSplitDefectiveExtending`, `NeedsRefusal` includes `in.Superseded` (`!in.OwnerDecision && (in.InvalidExtension || in.MissingReplaces || in.Superseded)`), `SplitDefectiveRepeatRefusal` includes `in.Superseded`, and `SplitDefectiveExtendApplied` adds `&& !in.Superseded`.

### 3.3 Authoritative commit point, derived receipt, brief updates, and read projections (`D-SCSE5`)

- **New event kind:** `ClosedKind = "drain.split-closing-closed"` defined in [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) and registered in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go). Payload (`ClosedPayload`) records `item_id`, `run_id`, `statement_hash`, `trunk_sha`, `outcome` (`"superseded"`), `reason`, `superseded_criteria`, canonicalized `evidence`, `parts` (the landed `[]item.SplitPartLanding`), and `record` (path to the receipt file). Include `ClosedKind` in `nextRunID`'s event-count query alongside the existing four `drain.split-closing-*` kinds.
- **Authoritative record vs. derived audit receipt:**
  - **SQLite (`state.db`) is the sole authoritative commit point.** A parent is settled as superseded if and only if the single `s.WriteTx` commits `item.RecordFinding`, `item.Close`, and `tx.Append(ClosedKind)`. Every live drain decision (`Advance`, `currentRun`, `ReadState`, `RunningLanes`, `why`, `tillr-view`) reads SQLite exclusively.
  - **`<runDir>/closing-superseded.json`** (`filepath.Join(drainmodel.RunDir(env.Root, runID), "closing-superseded.json")`) is a **derived, non-authoritative audit receipt** referenced by `ClosedPayload.Record`. No settlement or reader treats its existence on disk as proof of closure or as an idempotency key. Never emit `drain.graph-completed` or write `closing-check.json` on this path.
  - **Exact write order and orphan-receipt recovery:** Inside `s.WriteTx`, `settleExtend` runs `currentRun`, re-validates criteria and `item:` store state under the write lock, runs `candland.Step`, `item.RecordFinding`, `item.Close`, and `tx.Append(ClosedKind)`, and calls `WriteAtomicJSON(recordPath, recordBody)` **last** inside the callback (tracking `wroteReceipt = true`) right before returning `nil`. Placing `WriteAtomicJSON` after every SQL statement ensures that validation, lifecycle, or event-append errors never create the file. If `WriteAtomicJSON` itself fails, its deferred temp-file cleanup leaves no partial file and SQLite rolls back. Because `WriteAtomicJSON` cannot roll back an already-renamed file if SQLite's `COMMIT` subsequently fails:
    1. When `s.WriteTx` returns an error after `wroteReceipt == true`, `settleExtend` runs a best-effort `_ = os.Remove(recordPath)` before returning the original `WriteTx` error to `Advance` (and `Advance` skips `env.ConsumeRun(runID)` on error so the finished run stays available for retry).
    2. If the process is killed (e.g., `SIGKILL`) between `WriteAtomicJSON` and SQLite `COMMIT`, WAL recovery rolls back the uncommitted transaction and leaves `<runDir>/closing-superseded.json` on disk without a matching `drain.split-closing-closed` event. That orphaned file has **zero authority**: on the next `Advance` tick or restart, SQLite still shows `items.state = 'blocked'` and unsettled `st.Started` for `runID`, so `settleExtend` re-runs for `runID`, ignores any pre-existing `closing-superseded.json`, re-validates `split-extension.json` from scratch, atomically replaces `<runDir>/closing-superseded.json` via `WriteAtomicJSON` (temp file + `os.Rename`), and commits SQLite. If `runID` is instead retired by a refusal or operator hold (or superseded via `tillr drain retry`), the unreferenced orphan file affects no reader and cannot collide with later runs because `nextRunID` allocates a new `runID` whose `<runDir>` does not exist on disk.
    3. If the process crashes *after* SQLite `COMMIT` (before `ConsumeRun` or `Env.OnClose`), both SQLite (`state='closed'`, `ClosedKind`) and `<runDir>/closing-superseded.json` are already durable; on restart `Advance` skips the closed parent, `ReadState` marks `runID` settled, and `RunningLanes` omits the lane.
- **Post-commit close hook:** Add optional `OnClose func(ctx context.Context, itemID string)` to `splitclosing.Env`; wire it in `advanceSplitClosingChecks` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) to invoke `l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, itemID, "closed", "")` after `WriteTx` commits (best-effort post-commit side effect, matching `completeNoChangeExit` in [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)).
- **Projection updates:**
  - `ReadState` in [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go): include `ClosedKind` in `EventsForObjects`; for matching `StatementHash`, record `st.Closed = &cp`, clear `st.Held = nil`, and mark `settledRuns[p.RunID] = true` so `st.Started` becomes `nil` and `RunningLanes` immediately releases the finished run's lane for collection. On any later `StartedKind` for the same `StatementHash` (for example after an owner runs `tillr item reopen <parent>`), clear `st.Closed = nil` alongside `st.Held = nil`.
  - [`tools/tillr-view/split.go`](../../tools/tillr-view/split.go): include `"drain.split-closing-closed"` in `readSplitClosingStates`, `readSplitClosingStatesFor`, and `applySplitClosingEvent` (clearing `st.Held = nil`) so the independent view reducer stays aligned with `ReadState`.
- **Brief updates (`FormatExtensionBrief` and `extensionSchemaContract` only):**
  - Update `FormatExtensionBrief` (leaving `FormatDefectiveBrief` untouched) to present both valid deliverables in `split-extension.json`: (1) a `SplitExtension` adding at least one required part, or (2) a `"outcome": "superseded"` JSON object **only** when every unmet criterion in the closing-check findings was superseded by later landed decisions on trunk so adding a part would contradict or regress later landed work. The brief's `## Settled decisions` line that asks for at least one new required part applies only to the first deliverable and must say so.
  - Update `extensionSchemaContract` so initial and retry briefs state the required fields (`outcome`, `reason`, `superseded_criteria`, `evidence`), full coverage of every recorded finding criterion, the typed evidence pointer formats (`commit:<sha>`, `item:<id>`, `doc:<repo-relative-path>`) with at least one landed `commit:<sha>` or landed `item:<id>` outside the parent and its own parts (noting `commit:<sha>` survives store rebuilds), and mutual exclusivity with `parts`/`coverage`/`replaces`/`owner_decision`.

---

## 4. State ownership, concurrency, failure modes, and invariants

### 4.1 One-writer ownership and pure vs. effectful split

| State artifact | Single writer | Pure decision | Effectful shell |
| :--- | :--- | :--- | :--- |
| `split-extension.json` | `split-closing-extend` design run | `parseExtensionOutput`, `validateSupersededOutcome` (built as `validateSupersededSchema` for the JSON shape and `validateSupersededStore` for the checks that read the store) in `split_closing.go` | `os.ReadFile(extOut)`, `env.RevParse`, `env.IsCommitAncestor` |
| Split-extend transition routing | `candland` state machine | `candland.Step` (`SplitExtendSuperseded`, `CloseSplitParentSuperseded`) | `settleExtend` switches on `res.To` |
| Authoritative closure (`items.finding`, `items.state = closed`, waiter releases, `drain.split-closing-closed`) | `settleExtend` inside one `s.WriteTx` | `validateSupersededOutcome`, `candland.Step` | `item.RecordFinding`, `item.Close`, `tx.Append` |
| Derived audit receipt (`<runDir>/closing-superseded.json`) | `settleExtend` (last step before `WriteTx` commit; non-authoritative) | `ClosedPayload` construction | `WriteAtomicJSON` (with best-effort `os.Remove` on `WriteTx` error; atomically overwritten on retry) |
| Post-close lifecycle hook | `advanceSplitClosingChecks` via `Env.OnClose` | `closed == true` after `WriteTx` commit | `l.runLifecycleHooks(..., LifecycleHookClose, parent, "closed", "")` |
| Read projections (`why`, `view`, `RunningLanes`) | Read-only consumers (SQLite only) | `ReadState`, `applySplitClosingEvent`, `readiness.EdgeSatisfied` | SQLite `ReadTx` queries |

### 4.2 Trigger, concurrency, existing state, failure paths, and forbidden behavior

- **Trigger:** Runs strictly inside `settleExtend` when a finished `split-closing-extend` run (`exit == 0`, terminal record present) produces a readable `split-extension.json` containing top-level `"outcome"`.
- **Concurrency & ordering:** `advanceSplitClosingChecks` serializes under `l.splitClosing.advanceMu`. Git object and ancestry verification (`env.RevParse`, `env.IsCommitAncestor`) runs before `s.WriteTx` so no subprocess runs under the SQLite write lock. Inside one SQLite `WriteTx`, `settleExtend` executes `currentRun(tx, started)`, `readInputs(tx.Reader(), parent)`, `validateSupersededOutcome` (checking recorded findings, criterion coverage, commit/item self-citations against `parent`, `statement.Parts`, and every commit those items ever landed, and every `item:` pointer's `state == "landed"` in `items`), `candland.Step`, `item.RecordFinding`, `item.Close`, `tx.Append(ClosedKind)`, and finally `WriteAtomicJSON`. A duplicate or stale settlement sees `currentRun == false` and returns `(false, nil)` with zero SQLite or filesystem writes; concurrent landing claims are refused by `item.Close`'s `refuseClaimedLanding`.
- **Defaults:** Reuses existing `candland.SplitExtendRefusalLimit` (`3` consecutive refusals, [`D-SP20`](./tillr-item-split.md#D-SP20)) and `extensionRefusalHistoryLimit` (`5` distinct refusal reasons in retry briefs); introduces no new numeric thresholds or timers (`R-SP2`).
- **Existing state on ship day:** Existing `drain.split-closing-*` events, `SplitExtension` JSON files, and `owner_decision` JSON files remain valid unchanged. Any split parent already wedged on `missing split-extension.json` recovers on `tillr drain retry`, which dispatches a fresh `split-closing-extend` run carrying the updated brief.
- **Failure paths and crash recovery:**
  - Any parse, schema, missing-findings, unknown-criterion, omitted-finding-criterion, untyped/unverified-evidence, or self-citation error leaves SQLite and `<runDir>` untouched and routes to `refuseExtend` (`InvalidExtension`), surfacing the exact reason in the next retry brief and tripping `RepeatSameRefusal` or the 3-refusal circuit breaker if repeated.
  - Any Git infrastructure error (`env.RevParse` on `env.TrunkRef`, missing `env.IsCommitAncestor`, `ctx.Err()`, or non-ancestry Git failure) returns an error to `Advance` without consuming the run or mutating state.
  - Any `item.RecordFinding`, `item.Close`, or `tx.Append` failure inside `WriteTx` rolls back SQLite before `WriteAtomicJSON` is ever called; any `WriteAtomicJSON` error cleans up its temp file and rolls back SQLite.
  - If SQLite `COMMIT` fails after `WriteAtomicJSON` succeeds, SQLite rolls back authoritatively while `settleExtend` runs best-effort `os.Remove(recordPath)` and returns the error to `Advance` without calling `ConsumeRun`. If a hard crash leaves an orphaned `closing-superseded.json` on disk without a matching `drain.split-closing-closed` event in SQLite, that file has no authority; retry/restart settlement ignores it, re-validates `split-extension.json`, and atomically overwrites it on the next commit (and if `runID` is retired instead, `nextRunID` allocates a fresh directory for later attempts).
- **Forbidden behavior:**
  - Never treat a missing `split-extension.json` as `"superseded"`.
  - Never emit `drain.graph-completed` or transition the parent to `landed` or `resolved-elsewhere` on `"outcome": "superseded"`.
  - Never accept `"outcome": "superseded"` on `split-defective-repair`.
  - Never close a parent when `st.Finding == nil`, `len(st.Finding.Findings) == 0`, or any `not-done` criterion from `st.Finding.Findings` is omitted from `superseded_criteria`.
  - Never accept untyped prose evidence, `doc:`-only evidence without a verified `commit:` or `item:` landed reference, unlanded/nonexistent commits or items, or self-citations of the parent or its own split parts/commits.
  - Never treat `<runDir>/closing-superseded.json` as authoritative without a committed `drain.split-closing-closed` event in SQLite.
  - Never mix `"outcome": "superseded"` with `parts`, `coverage`, `replaces`, or `owner_decision`.

---

## 5. What done looks like

An operator or automated verification pass observes all of the following when a `split-closing-extend` design run writes `{"outcome": "superseded", "reason": "...", "superseded_criteria": [...], "evidence": ["commit:<landed-sha>", ...]}` to `split-extension.json`:

1. `tillr item show <parent>` reports `state: "closed"`, `close_reason: "superseded: <reason>"`, `closed_by` naming the `closing-extend` run and route, `closed_from: "blocked"`, and a populated `finding` (`cause: "superseded"`, canonicalized `evidence`, `why_no_change`, `evaluated_head`, `worker_run`).
2. `tillr drain why <parent>` reports `state: "closed"`, `class: "done"`, `mover: "no further work: closed"` — never `needs you`.
3. `<runDir>/closing-superseded.json` exists on disk, `drain.split-closing-closed` is recorded in `events`, `drain.graph-completed` is absent for the run, `ReadState` has `Started == nil` and `Held == nil`, `RunningLanes` omits the finished lane, and subsequent `Advance` passes return `worked = false, pending = false`.
4. Downstream items with `blocked_by` edges or `waiting_on: item:<parent>` are unblocked automatically (`readiness.EdgeSatisfied == true` and waiters released), and a nested grandparent split sees the closed-with-finding parent as satisfied (`RequiredPartSatisfied == true`).
5. `tillr item reopen <parent>` restores the parent to `blocked` with its split wait intact and clears `finding`, and a subsequent `Advance` pass dispatches a fresh `split-closing-extend` run (clearing `st.Closed` on the new `StartedKind`).
6. Invalid superseded payloads — missing `reason`/`evidence`/`superseded_criteria`, zero recorded closing-check findings, unknown or omitted finding criteria, untyped prose evidence, `doc:`-only evidence, nonexistent or off-trunk `commit:` SHAs, unlanded/nonexistent `item:` IDs, self-citations of the parent or its own split parts/commits, mixed `parts` + `outcome`, wrong `outcome` value, or `outcome: "superseded"` on `split-defective-repair` — refuse cleanly via `refuseExtend` without closing the parent or writing `closing-superseded.json`, and omitting `split-extension.json` still holds on `missing split-extension.json`.
7. An orphaned `<runDir>/closing-superseded.json` left by a simulated failed settlement has no effect on `ReadState` or `why` while SQLite lacks `drain.split-closing-closed`, and retrying settlement for that run re-validates `split-extension.json`, atomically overwrites the receipt, and commits cleanly.
8. `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` and `go run -C tools/tillr ./cmd/pack-sync-check` both pass with zero drift.

---

## 6. Decision Ledger

Every row below is a **designer's decision** synthesized from the consumer request under standing [operating rulings](../reference/operating-rulings.md) and [Authority, not approval](../reference/authority-not-approval.md); none is an owner ruling, and the owner may overturn any row.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SCSE1"></a>[`D-SCSE1`](#D-SCSE1) | **Designer's decision, from an operator request; the owner may overturn it.** Extend `split-extension.json` with one mutually exclusive `"outcome": "superseded"` payload carrying required non-empty `reason`, unique non-empty `superseded_criteria`, and unique non-empty typed `evidence` pointers (`commit:<7..40 hex>`, `item:<id>`, or `doc:<repo-relative-path>`, with at least one `commit:` or `item:` entry; `DisallowUnknownFields`, strict UTF-8 / surrogate / unique-key / single-object checks). Keep `MissingOutput` holding on operator when `split-extension.json` is absent. **Rejected:** accepting synonyms such as `"close-parent"` alongside `"superseded"`; treating a missing `split-extension.json` with exit `0` as an implicit close (violates no silent fallbacks); allowing arbitrary untyped prose strings in `evidence` (permits unsupported assertions to close parents and release dependents). | 2026-12-23, designer, from an operator request | [Section 2.1](#21-split-extensionjson-schema-for-outcome-superseded-d-scse1) | `e790406c` |
| <a id="D-SCSE2"></a>[`D-SCSE2`](#D-SCSE2) | **Designer's decision, from an operator request; the owner may overturn it.** Permit `"outcome": "superseded"` exclusively on `split-closing-extend` (`StateSplitExtending`), refusing it on `split-defective-repair` (`StateSplitDefectiveExtending`, which keeps `owner_decision` under [`D-SP16`](./tillr-item-split.md#D-SP16)). Require recorded unmet closing-check findings (`st.Finding != nil && len(st.Finding.Findings) > 0`), require `superseded_criteria` to name only valid parent criteria and cover every `CriterionID` in `st.Finding.Findings`, and mechanically verify every `evidence` pointer (`commit:` resolves to a commit object, is an ancestor of `trunkSHA` via `Env.IsCommitAncestor`, and is not a commit the parent or any of its split parts ever landed, counting earlier, reverted, early and rewritten landings but not refused or conflicted ones; `item:` is not the parent or its own part and has `state == "landed"` in SQLite; `doc:` exists in `trunkSHA`'s tree and cannot alone satisfy the landed-reference requirement). Explicitly delegate semantic judgment that the verified landed decision supersedes those unmet criteria to the `design` seat under [Authority, not approval](../reference/authority-not-approval.md#placing-an-operation) (auditable and losslessly reversible via `item.Reopen`). Route every validation failure through `refuseExtend` (`InvalidExtension`, counted by `RepeatSameRefusal` and [`D-SP20`](./tillr-item-split.md#D-SP20)). **Rejected:** permitting closure with zero closing-check findings; accepting unverified evidence strings; checking self-citation against each part's current landing only (an earlier or reverted part landing is still a trunk ancestor and would pass); requiring a second LLM judge to re-verify the design seat's semantic supersession judgment when `item.Reopen` already makes the decision reversible. | 2026-12-23, designer, from an operator request; own-landing history clarified 2026-12-24 | [Section 2.2](#22-scope-boundary-finding-coverage-landed-evidence-verification-and-trust-boundary-d-scse2) | partly, `e790406c`; own-landing history and complete refusal messages remain |
| <a id="D-SCSE3"></a>[`D-SCSE3`](#D-SCSE3) | **Designer's decision, from an operator request; the owner may overturn it.** Settle a valid `"outcome": "superseded"` atomically inside one `s.WriteTx` via `item.RecordFinding` (`Cause: "superseded"`, canonicalized `Evidence`, `WhyNoChange`, `EvaluatedHead` = verified `trunkSHA`, `WorkerRun`) followed by `item.Close` (`"superseded: " + reason`, actor `"run=<runID>;route=<route>"`), transitioning the split parent to `closed` without emitting `drain.graph-completed`. This satisfies `readiness.EdgeSatisfied`, bypasses `refuseOpenDependents`, releases `waiting_on: item:<parent>` waiters, satisfies `RequiredPartSatisfied` for nested splits, and preserves lossless `item.Reopen` back to `blocked`. **Rejected:** transitioning to `landed` (unmet criteria fail `checkLandedCriteria` and lie about verdicts); transitioning to `resolved-elsewhere` (reopen returns to `in-queue` rather than `blocked`, losing the split wait, and `resolves_via` accepts only one pointer); plain `item.Close` without `item.RecordFinding` (fails `close-has-open-dependents` and leaves `blocked_by` unmet). | 2026-12-23, designer, from an operator request | [Section 3.1](#31-terminal-item-state-closed-with-itemfinding-rather-than-resolved-elsewhere-or-landed-d-scse3) | `e790406c` |
| <a id="D-SCSE4"></a>[`D-SCSE4`](#D-SCSE4) | **Designer's decision, from an operator request; the owner may overturn it.** Add `state split_closed terminal`, `Superseded bool` on `event settle_split_extend`, and `from split_extending on settle_split_extend -> split_closed` (`guard SplitExtendSuperseded`, `effect CloseSplitParentSuperseded`) in [`candidate-landing.sm`](../../tools/tillr-drain/internal/candland/candidate-landing.sm), with mutually exclusive guards in [`handlers.go`](../../tools/tillr-drain/internal/candland/handlers.go) and regenerated [`zz_generated_transitions.go`](../../tools/tillr-drain/internal/candland/zz_generated_transitions.go) and [`docs/reference/candidate-landing-transitions.md`](../reference/candidate-landing-transitions.md). **Rejected:** overloading `split_landed` (conflates passing closing check with superseded closure) or bypassing `candland.Step` in `settleExtend`. | 2026-12-22, designer, from an operator request | [Section 3.2](#32-candidate-landingsm-state-machine-transition-d-scse4) | `e790406c` |
| <a id="D-SCSE5"></a>[`D-SCSE5`](#D-SCSE5) | **Designer's decision, from an operator request; the owner may overturn it.** Make SQLite (`items.finding`, `items.state = closed`, `drain.split-closing-closed` in one `WriteTx`) the sole authoritative commit point and `<runDir>/closing-superseded.json` a derived, non-authoritative audit receipt written via `WriteAtomicJSON` as the final step before `WriteTx` commits (with best-effort `os.Remove` on `WriteTx` error, and idempotent overwrite on retry/restart if a hard crash leaves an unreferenced orphan). Invoke optional post-commit `Env.OnClose` (`LifecycleHookClose`) from `advanceSplitClosingChecks`, include `ClosedKind` in `nextRunID`, replay `ClosedKind` in `splitclosing.ReadState` (settling `Started`, releasing `RunningLanes`, and clearing `st.Closed` on any subsequent `StartedKind` after reopen) and [`tools/tillr-view/split.go`](../../tools/tillr-view/split.go), and update `FormatExtensionBrief` plus `extensionSchemaContract` to document `"outcome": "superseded"` and typed landed evidence rules. **Rejected:** claiming filesystem writes roll back with SQLite; treating `closing-superseded.json` as an idempotency key or authority; writing the receipt after `WriteTx` commits (which could leave a committed event pointing to a permanently missing receipt); reusing `closing-check.json` or `drain.graph-completed`. | 2026-12-23, designer, from an operator request | [Section 3.3](#33-authoritative-commit-point-derived-receipt-brief-updates-and-read-projections-d-scse5) | `e790406c`, except the `## Settled decisions` brief line |
