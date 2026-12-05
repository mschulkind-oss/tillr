---
title: "Shared-cause keying and landing reset for drain-repeated-refusal"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: fe64192683ca8fcdad4d39e94b571dc41c96d9f2
covers:
  - tools/tillr-drain/internal/runhistory/refusal.go
  - tools/tillr-drain/drain/events.go
  - tools/tillr-drain/drain/judge.go
  - tools/tillr-watch/rules/drain-repeated-refusal.toml
  - tools/tillr/watch/rules.go
  - tools/tillr/watch/lint_rules.go
  - tools/tillr/watch/pattern.go
  - tools/tillr/watch/tillr_source.go
tags: [tillr, watch, alerting, drain, refusals, reference]
summary: "How drain-repeated-refusal groups drain.refusal events across distinct items by shared cause (case plus assertion text on named gate cases, normalized finding paths on not-done verifier returns, and step-level pipeline faults) and resets all active cause subjects when a candidate lands via broadcast_events."
vantage:
  status-chip: true
---

# Shared-cause keying and landing reset for `drain-repeated-refusal`

**Status:** Verified 2026-12-01 against `fe64192683ca8fcdad4d39e94b571dc41c96d9f2`. The design decisions ([`D-TW-RRS1`](#D-TW-RRS1)–[`D-TW-RRS5`](#D-TW-RRS5)) are operator-request and designer rulings; the owner may overturn any of them.

The `drain-repeated-refusal` watch rule detects when two distinct queue items are refused for the same underlying cause with no landed commit between them. Each `drain.refusal` payload records a non-null `refusal_causes` array computed from the refusal step, gate check cases, or verifier finding paths. The watch engine fans each refusal out over `refusal_causes` (`for_each`) and groups episodes by `cause`, while `broadcast_events` delivers subject-less `land.landing` events to reset and clear every active cause subject when a landing succeeds.

| Component | Lives in |
| :--- | :--- |
| Gate cause extraction (`GateRefusalCauses`) | `tools/tillr-drain/internal/runhistory` |
| Refusal cause computation and verifier-path keying (`computeRefusalCauses`, `verifyReturnCauses`) | `tools/tillr-drain/drain` |
| Judge refusal ordering (`holdJudge`) | `tools/tillr-drain/drain` |
| Rule definition (`drain-repeated-refusal`) | `tools/tillr-watch/rules` |
| Broadcast event validation, evaluation, and episode pre-seeding (`BroadcastEvents`, `observeBroadcastRecord`, `deriveRule`) | `tools/tillr/watch` |

**Reads with:** [`tillr-watch.md`](../../design/tillr-watch.md) ([`D-TW22`](../../design/tillr-watch.md#D-TW22), [`D-TW50`](../../design/tillr-watch.md#D-TW50), [`D-TW66`](../../design/tillr-watch.md#D-TW66), [`D-TW73`](../../design/tillr-watch.md#D-TW73), [`D-TW76`](../../design/tillr-watch.md#D-TW76), [`D-TW81`](../../design/tillr-watch.md#D-TW81)), [`decision-record-files.md`](../../design/tillr-watch/decision-record-files.md) ([`R-TW-DR1`](../../design/tillr-watch/decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)), [`tillr-watch-alert-workflow.md`](../tillr-watch-alert-workflow.md), and [`landing-principles.md`](../../design/landing-principles.md) ([§15](../../design/landing-principles.md#15-land-the-smallest-functional-change)).

---

## 1. Invariants and scope boundaries

Four invariants govern how refusal causes are keyed and cleared:

1. **Only shared faults share a cause key.** Two candidates failing different assertions inside the same multi-invariant test (such as `TestArchitecture`) or receiving `not-done` verifier findings on different files must never increment the same cause subject.
2. **Always emit a non-null `refusal_causes` array.** Every `drain.refusal` payload serializes `refusal_causes` as a JSON array (`[]` when excluded), never `null` or omitted. In `observeForEachRecord` (`tools/tillr/watch`), an empty slice loops zero times with zero skipped records, whereas `null` or a missing field increments `Skipped` ([`D-TW22`](../../design/tillr-watch.md#D-TW22), [`D-TW81`](../../design/tillr-watch.md#D-TW81)).
3. **Explicit stream declaration over implicit fallbacks.** Rules that clear or reset per-subject state from subject-less events declare `broadcast_events` in `[rule.when]` rather than suppressing `Skipped` when `group_by` or `for_each` fields are absent ([`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)).
4. **Diagnostic guidance only.** Watch rules execute no remedies ([`OQ-TW2`](../../design/tillr-watch.md#OQ-TW2)) and never describe a firing alarm as `"expected"` or `"normal"` ([`D-TW73`](../../design/tillr-watch.md#D-TW73)).

### What this mechanism does not cover

- **Drain-internal `RepeatedRefusalThreshold` (`tools/tillr-drain/drain`):** `Loop.noteRefusedItem` still counts distinct refused items globally inside a single drain run before `resetRefusedItems` on a landing; it does not use `refusal_causes`.
- **Squash-conflict rules:** `land-squash-conflict`, `land-repeated-squash-conflicts`, and `drain-repeated-item-conflicts` own conflict alerting (`tools/tillr-watch/rules`); `drain-repeated-refusal` emits `[]` for `"conflict"`.
- **Operator alert response:** Remediation actions (filing a fixer, pausing dispatch, or settling an episode) follow [`tillr-watch-alert-workflow.md`](../tillr-watch-alert-workflow.md).

---

## 2. Shared-cause classification on `drain.refusal`

Every `drain.refusal` event carries a `refusal_causes` array of `RefusalCause` objects (`{"cause": "<key>"}`). A **cause key** *(coined in [`D-TW-RRS1`](#D-TW-RRS1))* is a deterministic string identifying one failure mode so `drain-repeated-refusal` fires only when two distinct `item_id` values emit the same key without an intervening landing.

### 2.1 Step-to-cause mapping

`computeRefusalCauses` (`tools/tillr-drain/drain`) maps every `drain.refusal` step to zero or more cause keys:

| Refusal step(s) | Producer (`tools/tillr-drain`) | Emitted `cause` key(s) | Reason |
| :--- | :--- | :--- | :--- |
| `"gate"` with named failing cases (`Name != ""`) | `recordRefusal` via `GateRefusalCauses` (`internal/runhistory`) | `"gate:" + id + ":" + name + ":" + assertion` per case with non-empty trimmed first-line `Assertion`, sorted, deduplicated, and capped at `maxNamedGateRefusalCauses` (`1`) cause per failing check `id`; omitted when `Assertion` is empty | Separates unrelated candidate mistakes inside multi-invariant tests such as `TestArchitecture` while bounding per-check alert fanout when one red check fails multiple assertions. |
| `"gate"` with failing check(s) naming zero cases | `recordRefusal` via `GateRefusalCauses` (`internal/runhistory`) | `"gate:" + id` per case-less non-wrapper failing check, sorted and deduplicated | Catches shared regressions on case-less checks while omitting `"gate:*"` adapter wrapper entries. |
| `"gate"` with zero non-wrapper checks | `recordRefusal` via `GateRefusalCauses` (`internal/runhistory`) | `"gate:no-verdict"` | Missing or unreadable gate verdicts across items indicate a shared gate-harness fault. |
| `"verify-not-done"`, `"eval-failed"` | `recordRefusal`, `returnMissingCandidate`, `holdJudge` via `verifyReturnCauses` (`drain`) | `"verify-not-done:" + path` per unique repo-relative path normalized by `normalizeFindingPath` (`VerifyFeedback.Findings[].Findings[].Paths`), sorted and deduplicated; `[]` when no `file:` path exists | Counts `not-done` verifier or compatibility-judge returns only when two distinct items receive findings on the same file. |
| `"staging"` | `recordItemRefusal` (`drain`) | `"staging:" + reason` when `Reason` is non-empty, otherwise `"staging"` | Separates git/worktree staging failures from malformed item metadata. |
| `"fence"`, `"land"`, `"no-op"`, `"node-output-missing"`, `"report-missing"`, `"verify-no-verdict"`, `"plan-wrong"`, `"delivery-order"`, `"words-missing"`, `"words-altered"`, `"idea-no-outcome"`, `"design-zero-oq-stage-mismatch"` | `recordRefusal`, `recordMissingVerify` (`drain`) | `"<step>"` (single element) | Step-level pipeline, runner, stager, verifier-missing, or lander faults not owned by a `threshold = 1` rule. |
| `"trunk-already-red"`, `"tooling-defect"`, `"conflict"`, `"reverted"`, `"plan-output-unparseable"`, `"judge-unreadable"`, `"judge-blocked"`, `"judge-defective"`, `"judge-defective-evidence-mismatch"`, `"judge-defective-close-refused"` | `recordTrunkRefusal`, `holdBehindDefect`, `recordConflict`, `recordConflictRestart`, `appendRevert`, `recordRefusal`, `holdJudge` (`drain`) | `[]` | Excluded: acquitted behind a fixer/defect item, owned by conflict/revert/`threshold = 1` rules, or per-item review dispositions. |

### 2.2 Gate case-plus-assertion keying and verifier path keying

- **Gate cases (`GateRefusalCauses` in `tools/tillr-drain/internal/runhistory`):** For each failing check, `GateRefusalCauses` inspects named `FailingCase` entries. When a case has a non-empty trimmed first line of `Assertion`, it collects `"gate:" + id + ":" + name + ":" + assertion`. When a named case has an empty `Assertion`, it emits nothing for that case. Collected case keys for each failing check `id` are sorted, deduplicated, and bounded to at most `maxNamedGateRefusalCauses` (`1`) cause key per check `id` so one red check failing `N` test assertions opens at most one `drain-repeated-refusal` alert. Only when a failing check has zero named cases does it emit `"gate:" + id`. When checks exist (`sawCheck`) and all named cases lacked assertion text, it returns `[]` rather than `"gate:no-verdict"`.

> [!WARNING]
> Do not add a fallback to `"gate:" + id + ":" + name` or `"gate:" + id` when a named `FailingCase` has empty `Assertion`. Falling back to test name alone collapses distinct candidate rule failures inside `TestArchitecture` and violates [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2).

- **Verifier returns vs. verifier faults (`verifyReturnCauses` in `tools/tillr-drain/drain`):** `item.VerdictFinding` (`tools/tillr-item/item`) classifies candidate defects (`"gap"`, `"regression"`, `"unasked-change"`), never evaluator faults. Both `"verify-not-done"` and compatibility-judge `"eval-failed"` represent `not-done` candidate returns; `holdJudge` assigns `payload.VerifyFeedback` before calling `computeRefusalCauses` so `verifyReturnCauses` extracts every `file:` locator normalized via `normalizeFindingPath` (stripping `"file:"`, `:line`, and leading `"./"`). Actual verifier machinery failures emit dedicated refusal steps: `"verify-no-verdict"` (counted at `threshold = 2`) and `"judge-unreadable"` (alerted at `threshold = 1` by `drain-judge-unreadable`).

> [!WARNING]
> Do not move `computeRefusalCauses` into a `MarshalJSON` method on `refusalPayload`. `holdJudge` embeds `refusalPayload` inside an anonymous struct alongside `WriterRunID`; a promoted `MarshalJSON` method on `refusalPayload` would silently drop `writer_run_id`. Call `computeRefusalCauses` explicitly at each emitter.

---

## 3. Landing reset via `broadcast_events`

`drain-repeated-refusal` reads both `"drain.refusal"` and `"land.landing"`. Because `land.landing` carries no `refusal_causes` or `cause` field, `[rule.when]` declares `broadcast_events = ["land.landing"]` (`When.BroadcastEvents` in `tools/tillr/watch`).

### 3.1 Rule validation and runtime evaluation

- **Schema and lint (`LoadRules` and `lintRuleFile` in `tools/tillr/watch`):** `broadcast_events` must be a non-empty list of unique non-empty event kinds, all listed in `reads.events`, with at least one non-broadcast event kind remaining in `reads.events`. It is forbidden on `lag_behind`, projection-only `predicate_match`, and `group_by = "global"`, and requires `reset` or `clear_when`. `ruleDefinitionDigestInput` includes `BroadcastEvents` so changing it advances the rule's digest and cleanly resolves pre-upgrade episodes.
- **Pre-seeding active episodes (`deriveCached`, `deriveFromSource`, `TillrStoreSource.deriveRule`):** Whenever `len(names) >= 2`, `ForEach != ""`, or `len(BroadcastEvents) > 0`, evaluation pre-seeds `subjects` from unresolved `alert_episodes` so a subsequent `land.landing` resolves open episodes with `resolved_reason = "condition-cleared"` even if their triggering refusals aged out of the window.
- **Runtime dispatch (`observeBroadcastRecord` in `tools/tillr/watch`):** When an event's kind is in `BroadcastEvents`, `observeBroadcastRecord` iterates over every tracked subject in scope and evaluates `clear_when` and `reset` without evaluating `match` or incrementing `Skipped`. A `land.landing` with `result == "landed"` clears all tracked cause subjects; `squash-conflict` and `refused` landings evaluate `false` and leave all subjects intact with `Skipped == 0`.
- **Cross-cause isolation:** Because `drain-repeated-refusal` sets an explicit `reset` expression, `observeForEachRecord` does not clear absent cause subjects when an unrelated cause arrives; an item failing `"gate:go-build"` leaves another item's pending `"gate:documents"` episode intact until a landing succeeds.

---

## 4. Current values

Verified at `fe64192683ca8fcdad4d39e94b571dc41c96d9f2`. The prose above explains what each setting is for; this table holds the concrete values.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| `drain-repeated-refusal` `for_each` | `"refusal_causes"` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `group_by` | `"cause"` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `broadcast_events` | `["land.landing"]` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `distinct_by` | `"item_id"` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `threshold` | `2` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `window` | `"24h"` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `drain-repeated-refusal` `reset` / `clear_when` | `'event.kind == "land.landing" and event.result == "landed"'` | `tools/tillr-watch/rules/drain-repeated-refusal.toml` |
| `maxNamedGateRefusalCauses` | `1` | `tools/tillr-drain/internal/runhistory/refusal.go` |
| `maxShardRefusalCauses` | `8` | `tools/tillr-drain/internal/runhistory/refusal.go` |
| `RefusalCause` JSON tag | `` `json:"cause"` `` | `tools/tillr-drain/internal/storelog` |
| `refusalPayload.RefusalCauses` JSON tag | `` `json:"refusal_causes"` `` (no `omitempty`) | `tools/tillr-drain/drain/events.go` |

---

## 5. Why it's this way

These operator-request and designer decisions explain the choices a maintainer might otherwise undo; the owner may overturn any of them.

| ID | Ruling |
| :--- | :--- |
| <a id="D-TW-RRS1"></a>**[D-TW-RRS1](#D-TW-RRS1)** | Key `drain-repeated-refusal` at `threshold = 2` distinct items per shared `refusal_causes` key (amended by [`D-TW-RRS5`](#D-TW-RRS5)) and emit `[]` for acquitted, conflict, revert, `threshold = 1`, and per-item judge review refusals instead of grouping globally or by raw `step`. |
| <a id="D-TW-RRS2"></a>**[D-TW-RRS2](#D-TW-RRS2)** | Record `refusal_causes` as a non-null JSON array across all `drain.refusal` emitters via an explicit `computeRefusalCauses` helper (not `MarshalJSON`) so `for_each = "refusal_causes"` credits multi-cause refusals independently without dropping `writer_run_id` or incrementing `Skipped`. |
| <a id="D-TW-RRS3"></a>**[D-TW-RRS3](#D-TW-RRS3)** | Require explicit `broadcast_events` in `[rule.when]` (validated at load/lint, hashed in `definitionHash`, and pre-seeding unresolved episodes) rather than implicitly broadcasting missing `group_by`/`for_each` fields, so `squash-conflict` and `refused` landings keep `Skipped == 0`. |
| <a id="D-TW-RRS4"></a>**[D-TW-RRS4](#D-TW-RRS4)** | Ship `refusal_causes`, `broadcast_events`, and the `drain-repeated-refusal` rule update together as one functional slice while leaving `drain.RepeatedRefusalThreshold`, conflict rules, and alert playbooks separate. |
| <a id="D-TW-RRS5"></a>**[D-TW-RRS5](#D-TW-RRS5)** | Key named gate cases strictly on `"gate:" + id + ":" + name + ":" + assertion` with no test-name-only fallback when `Assertion` is empty ([`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)), bounded to at most `maxNamedGateRefusalCauses` (`1`) sorted cause key per failing check `id` so one red check failing `N` assertions does not fan out into `N` `drain-repeated-refusal` alerts, and key `"verify-not-done"` / `"eval-failed"` solely on normalized finding file paths (`"verify-not-done:" + path`, or `[]` when none exist) while keeping verifier faults on `"verify-no-verdict"` and `"judge-unreadable"`. |
