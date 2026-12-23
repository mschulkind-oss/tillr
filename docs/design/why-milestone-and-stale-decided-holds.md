---
title: "Expose roadmap_milestone in tillr-drain why and distinguish live open Vantage OQs from stale DECIDED holds"
author: "Agent"
date: 2026-12-23
updated: 2026-12-23
status: accepted
stage: DECIDED
tags: [tillr, drain, why, roadmap, vantage, questions, design]
summary: "Splits the two independent behaviors from the TILLR-461 consumer UX report under F5 and settles the tillr-drain why JSON and human-output contract for both: exposing items.roadmap_milestone on WhyRow and classifying live open Vantage OQs separately from stale waiting_on / needs-you holds on already-DECIDED documents whose own and referenced Vantage OQs are settled. Four designer decisions, zero open questions."
depends-on:
  - tillr-utility-contracts/tillr-drain.md
  - ../reference/tillr-per-step-question-holds.md
  - ../reference/plan-step-skip-and-overlapping-pieces.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Expose `roadmap_milestone` in `tillr-drain why` and distinguish live open Vantage OQs from stale `DECIDED` holds

**Status:** Decided, zero open questions. Nothing here is built yet; the build scope for both split parts is in [section 5](#5-build-scope-and-unit-tests-d-wms4).

**Provenance:** this design answers a filed operator request derived from consumer UX report `TILLR-461-stale-roadmap-milestone-rank-breaks-cutoff` (`2026-12-22`). [`D-WMS1`](#D-WMS1) through [`D-WMS4`](#D-WMS4), and every field name, constant value, formatting choice, and rejected alternative below, are the designer's decisions (`2026-12-23`, from an operator request). They are not owner rulings, and the owner may overturn any of them.

**Terms.** A *`WhyRow`* is one per-item row produced by `drain.Why` / `drain.WhyForItem` (`WhyRow` in [`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go), aliased in [`tools/tillr-drain/drain/whyview_bridge.go`](../../tools/tillr-drain/drain/whyview_bridge.go)). The drain's runtime waiting class for owner-facing holds is `"needs you"` with a space (`Classes` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and `WhyPresentation` in [`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go)); `"needs-you"` in the consumer report is the Observatory UI glyph spelling ([`docs/reference/observatory-design.md`](../reference/observatory-design.md)). A *settled `DECIDED` document* is a design document present in the repository whose Vantage stage role is `vantage.StageRoleReady` (`"ready"`, the default role of `stage: DECIDED` in [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go)) and whose own and `#OQ-*` dependency-fragment unanswered Vantage question set (`DesignUnansweredQuestions`) is empty.

## 1. Ground truth on `25c97e14` and P6 request audit

Direct inspection of `HEAD` (`25c97e145419d2adc5a3a7951c94b9733e2f6f85`) establishes four facts that correct the worker's conflict report and settle the request shape:

1. **`RoadmapMilestone` already reaches the drain, but stops before `WhyRow`.** `items.roadmap_milestone` is stored by `tillr-item` (`RoadmapMilestone` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go)), selected and scanned by `itemSelect` and `scanItemRow` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) into `planner.ItemRow.RoadmapMilestone` ([`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go)), and aliased as `itemRow` in [`tools/tillr-drain/drain/planner_bridge.go`](../../tools/tillr-drain/drain/planner_bridge.go). `WhyRow` has no `RoadmapMilestone` field yet, and `whyRowLabel` in [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) does not display it.
2. **`designDocumentHolds` and `questionState` do NOT emit `question-open` for a zero-question `DECIDED` design.** In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `designDocumentHolds` evaluates `questionState` only for ready design items (`it.State == lc.Ready`). When `questionState` sees zero unanswered own and dependency questions for a design item, it calls `decidedDesignState`, which returns either no hold or `ReasonWaitsOnPieces` while a current `DECIDED` companion plan has unfinished companion tasks. The worker's conflict brief misattributed the stale holds to `designDocumentHolds`.
3. **Two real mechanisms produce stale `waiting_on` / `"needs you"` holds on already-`DECIDED` documents whose Vantage OQs are settled:**
   - **Persisted store `blocked` + `items.waiting_on` holds (`class_source: "store"`, `reason: "blocked"`, `class: "needs you"`, `waiting_on: ["owner"]`).** When `items.state` is `blocked` with `WaitingOn{Waiter: "owner"}`, `namedWaitHold` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) holds the item on `ReasonBlocked` before `questionState` runs, and [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) upgrades `row.Class` to `"needs you"` with `row.ClassSource = "store"`. A `design-audit` hold (`Source: item.DesignAuditWaitSource`, `Reason: "open-questions: ..."`) persists in the store until `tillr-item sync` runs `planExistingDesignMirrorTransition` ([`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)); any non-icebox owner hold with `Source: ""` or `Source: "state"` is not matched by `isAutoManageableDesignHold` and persists even after `tillr-item sync`.
   - **Stale saved Vantage question index (`class_source: "planner"`, `reason: "question-open"`, `class: "needs you"`).** When `tillr-drain why` runs without `--questions-cmd` or `--questions-index`, `whyFace` in [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) loads any saved index via `drain.LoadSavedQuestionsIndexAny` even when `savedSHA != sha` (`QuestionsIndexStatus.Stale == true`, tested by `TestWhyUsesStaleSavedQuestionsIndex` in [`tools/tillr-drain/drain/why_cli_test.go`](../../tools/tillr-drain/drain/why_cli_test.go)). If the document was settled to `stage: DECIDED` with zero unanswered OQs after `savedSHA`, the planner still reports `ReasonQuestionOpen` from the older index.
4. **P6 flaw audit (`config/tillr/request-flaws.json`):** `F5` (several independent behaviors, split-only and not amendable; [request amendment §2.1](../reference/tillr-request-amendment.md#21-the-flaw-catalog-f1f7)) holds because exposing `roadmap_milestone` on each `WhyRow` (`c5`) and distinguishing live open Vantage OQs from stale holds on already-`DECIDED` docs (`c6`) could each land independently if the other never shipped. No `F1`, `F2`, `F4`, or `F7` flaw blocks either part; the minor `F3` spelling nuance (`needs-you` vs runtime class `"needs you"`) is resolved by preserving the contracted `"needs you"` class vocabulary under [`D-UC28`](./tillr-utility-contracts/tillr-drain.md#16-names-others-match-on).

## 2. What standing rules already decide (zero open questions)

No owner open question is needed ([Operating rulings, Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) because standing rulings and existing contracts settle every policy boundary:

- **`F5` splits rather than amends.** `config/tillr/request-flaws.json` marks `F5` non-amendable (`RecordAmendment` refuses `F5`), so the conflict answer pairs this design commit with `split-statement.json`.
- **Keep the five-column human table layout and contracted `class`/`reason` vocabulary.** [`D-UC28`](./tillr-utility-contracts/tillr-drain.md#16-names-others-match-on) (a designer's decision the owner may overturn) fixes `why --json`'s many-to-one `class`/`reason` names (`"needs you"`, `"blocked"`, `"question-open"`) and the plain-text five-column table (`place\tlabel\tposition\treason\tmover`). Both parts fit inside those boundaries by adding optional `omitempty` JSON fields on `WhyRow` and formatting inside the existing label and table-reason columns.
- **Icebox is strictly owner-only parking.** [Operating rulings §2.1](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only) forbids auto-clearing or mislabeling an `## Icebox` hold even on a `DECIDED` zero-OQ document.
- **Owner product decisions live in Vantage OQs, not opaque store holds.** [Operating rulings §2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) and [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) route genuine owner product choices to Vantage `OQ-*` directives and non-OQ external waits to named conditions (`ReasonConditionWait`), so a persisted non-icebox `blocked` + `waiting_on: {waiter: "owner"}` hold on an already-`DECIDED` zero-OQ document is legitimately classified as stale in `why` without silently mutating store state.
- **Unmarked prose waits stay live.** Owner ruling [`OQ-PSH1`](../reference/tillr-per-step-question-holds.md#7-why-its-this-way) keeps unmarked prose section waits active on dependent tasks, so a task held solely on an unmarked prose section is never labeled a stale Vantage OQ hold.

## 3. F5 split and `roadmap_milestone` on `WhyRow` (`D-WMS1`, `D-WMS2`)

<a id="D-WMS1"></a>**`D-WMS1` (designer's decision).** Split the filed request under `F5` into two independent required parts with no `follows` dependency between them:

- `why-roadmap-milestone` (owns `c5`): expose `roadmap_milestone` on each `WhyRow` in `tillr-drain why` (`--json` and human output), with unit tests in `tools/tillr-drain`.
- `why-stale-decided-holds` (owns `c6`): distinguish live open Vantage OQs from stale `waiting_on` / `"needs you"` holds on already-`DECIDED` docs whose Vantage OQs are settled in `tillr-drain why` (`--json` and human output), with unit tests in `tools/tillr-drain`.

<a id="D-WMS2"></a>**`D-WMS2` (designer's decision).** Expose `roadmap_milestone` across `tillr-drain why` without changing storage or the five-column table geometry:

1. **JSON field on `whyview.WhyRow`:** Add ``RoadmapMilestone string `json:"roadmap_milestone,omitempty"` `` to `WhyRow` in [`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go), matching `items.roadmap_milestone` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go). Omitting empty values preserves existing JSON fixtures for unmilestoned items (standalone requests, fixers, legacy stores).
2. **Row projection:** In [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), copy `RoadmapMilestone: it.RoadmapMilestone` when constructing each `WhyRow` from `itemRow`.
3. **Human output:**
   - In the queue table (`whyRowLabel` in [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go)), keep five tab-separated columns (`place\tlabel\tposition\treason\tmover`). When `row.RoadmapMilestone` is non-empty, collapse internal whitespace with `strings.Join(strings.Fields(row.RoadmapMilestone), " ")` and append ` [<milestone>]` to the formatted label (for example, `item-id (title) [M1]`, `item-id (parent title · part a) [M1]`, or `item-id [M1]` when `Title` is empty). When `row.RoadmapMilestone` is empty, return the exact existing label unchanged so tests such as `TestWhyJSONAndTableCarryRequestTitleAndFiler` remain unaffected.
   - In single-item detail mode (`tillr-drain why <item-id>`), `whyFace` already encodes `WhyRow` as indented JSON, so `roadmap_milestone` appears automatically when non-empty.

*Rejected alternative (designer's decision).* Adding a sixth tab-separated column to the queue table was rejected because [`D-UC28`](./tillr-utility-contracts/tillr-drain.md#16-names-others-match-on) preserves the five-column table layout and adding a column would break human-table parsers and leave an empty column on every unmilestoned request or fixer.

## 4. Distinguishing live open Vantage OQs from stale `DECIDED` holds (`D-WMS3`)

<a id="D-WMS3"></a>**`D-WMS3` (designer's decision).** Keep planner hold decisions untouched and distinguish live open Vantage OQs from stale `DECIDED` holds on `WhyRow` in `tillr-drain why`:

1. **Planner holds do not change.** `planner.questionState`, `planner.designDocumentHolds`, and `namedWaitHold` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) remain unchanged. Persisted `items.state = blocked` + `items.waiting_on` records continue to hold dispatch until cleared by `tillr-item sync` or `tillr-item state`, and `row.Reason`, `row.Class` (`"needs you"`), `row.ClassSource`, `row.WaitingOn`, and `row.Decision` remain faithful to the planner and store.
2. **JSON field and closed value set on `whyview.WhyRow`:** Add exported constants in [`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go) (re-exported in [`tools/tillr-drain/drain/whyview_bridge.go`](../../tools/tillr-drain/drain/whyview_bridge.go)) and one optional field on `WhyRow`:

   ```go
   const (
       QuestionHoldLiveOpenOQ   = "live-open-oq"
       QuestionHoldStaleDecided = "stale-decided-hold"
   )

   // On WhyRow:
   QuestionHoldState string `json:"question_hold_state,omitempty"`
   ```

   Non-held rows, ready/moving/done rows, Icebox holds, diagnostic holds (`ReasonDesignDocMissing`, `ReasonQuestionsUnknown`, `ReasonQuestionRemoved`), non-owner `blocked` waits, and unrelated holds leave `QuestionHoldState` empty (omitted from JSON).

3. **Live Vantage source selection (no `uvx` subprocess):**
   - Add `StageRole(path string) (string, error)` and `DesignUnansweredQuestions(path string) ([]Question, error)` forwarding methods on `SavedVantageQuestions` in [`tools/tillr-drain/internal/docintake/questions.go`](../../tools/tillr-drain/internal/docintake/questions.go) so every production `QuestionSource` (`vantage.VantageQuestions`, `docquestions.TreeQuestions`, and `docintake.SavedVantageQuestions`) exposes the same optional inspection methods.
   - Add an optional `LiveQuestions docintake.QuestionSource` (`json:"-"`) field on `planner.Pass` ([`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go)). In `whyFace` ([`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go)), set `tick.LiveQuestions = docquestions.NewTreeQuestions(*root)` only when `questionsIndexStatus != nil && questionsIndexStatus.Stale` (an implicit stale saved index, without `--questions-cmd` or `--questions-index`). Because `docquestions.NewTreeQuestions` parses Markdown in pure Go, this never starts an index subprocess and keeps `TestWhyUsesStaleSavedQuestionsIndex` passing.
   - Inside [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), choose `liveSource := tick.LiveQuestions`; when nil, fall back to `questions`.

4. **Exact classification rules in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go):**
   - **Hard exclusions (always leave `QuestionHoldState` empty):**
     - `d.Action != ActionHold`;
     - Icebox holds (`d.Reason == ReasonIcebox`, `strings.HasPrefix(d.Reason, "icebox: ")`, or `waiting != nil && waiting.Reason == ReasonIcebox`);
     - diagnostic holds (`ReasonDesignDocMissing`, `ReasonQuestionsUnknown`, `ReasonQuestionRemoved`).
   - **Document state helper (`docIsDecidedZeroOQs(liveSource, it)`):**
     - Requires `liveSource != nil`, `it.DesignDoc != ""`, and `liveSource.Document(it.DesignDoc)` returning `Present == true` with no error.
     - Reads `role` via optional `StageRole(it.DesignDoc)` (or `LoadedIndex().StageRole(it.DesignDoc)` when implemented).
     - Reads unanswered Vantage OQs via optional `DesignUnansweredQuestions(it.DesignDoc)` (covering both own unanswered OQs and `#OQ-*` dependency-fragment OQs), falling back to `Document(it.DesignDoc).Questions` filtered for `q.State != vantage.QuestionAnswered`.
     - For a non-design item with recorded `it.QuestionWaits != nil`, also iterates `it.QuestionWaits.Refs` (each an `item.QuestionRef` in [`tools/tillr-item/item/question_waits.go`](../../tools/tillr-item/item/question_waits.go)) and checks every marked OQ ref (`ref.QuestionID != ""`, across `ref.DocPath`): if any marked ref is present in the referenced document's index with `State != vantage.QuestionAnswered` (and not settled in `LedgerIDs` or `AnchorIDs`), marks `hasLiveOpenOQ = true`.
     - Returns `hasLiveOpenOQ = len(designUnanswered) > 0 || recordedHasOpenOQ`, `decidedZeroOQs = (role == vantage.StageRoleReady) && !hasLiveOpenOQ`, `ok = true`. On any lookup error or absent document, returns `ok = false` (never guessing `"stale-decided-hold"`).
   - **Case A — Question-hold decisions (`d.Reason` is `ReasonQuestionOpen`, `ReasonQuestionBlocked`, or `ReasonQuestionBlockedExternal`):**
     - `Decision.QuestionRefs` ([`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go)) is `[]string` of canonical `<doc>#<id>` or `<doc>#<heading-slug>` strings (`item.QuestionRef.Canonical()`). To distinguish marked Vantage OQs from unmarked prose section waits in `d.QuestionRefs`, index `it.QuestionWaits.Refs` by `w.Canonical()` into a `map[string]item.QuestionRef` (mirroring `questionwhy.Holds` in [`tools/tillr-drain/internal/questionwhy/questionwhy.go`](../../tools/tillr-drain/internal/questionwhy/questionwhy.go)): a canonical entry `canonical` in `d.QuestionRefs` is an unmarked prose wait iff `w, matched := byCanonical[canonical]` holds with `matched && w.QuestionID == ""`; any entry that either matches `w.QuestionID != ""` or is not an unmarked prose entry in `byCanonical` (such as a dependency-graph marked ref) is a marked question ref (`hasMarkedQuestionRef(d.QuestionRefs, it.QuestionWaits)`).
     - For a non-design item with `it.QuestionWaits != nil` and `len(d.QuestionRefs) > 0` where every `canonical` in `d.QuestionRefs` resolves to an unmarked prose `item.QuestionRef` (`matched && w.QuestionID == ""`), leave `QuestionHoldState` empty (per [`OQ-PSH1`](../reference/tillr-per-step-question-holds.md#7-why-its-this-way)).
     - Otherwise, if `docIsDecidedZeroOQs` returns `ok && decidedZeroOQs`, set `row.QuestionHoldState = whyview.QuestionHoldStaleDecided`.
     - Otherwise, if `(ok && hasLiveOpenOQ) || d.QuestionID != "" || hasMarkedQuestionRef(d.QuestionRefs, it.QuestionWaits)`, set `row.QuestionHoldState = whyview.QuestionHoldLiveOpenOQ`.
   - **Case B — Persisted store owner holds (`d.Reason == ReasonBlocked` with `waiting != nil && waiting.Waiter == "owner"` and `waiting.Reason != ReasonIcebox` and `it.DesignDoc != ""`):**
     - If `docIsDecidedZeroOQs` returns `ok && decidedZeroOQs`, set `row.QuestionHoldState = whyview.QuestionHoldStaleDecided`.
     - Else if `ok && hasLiveOpenOQ`, set `row.QuestionHoldState = whyview.QuestionHoldLiveOpenOQ`.
     - Else leave `row.QuestionHoldState` empty.

5. **Human output annotations (preserving five-column layout and `"owner"` mover contract):**
   - When `row.QuestionHoldState == whyview.QuestionHoldStaleDecided`:
     - Set `row.SetTableReason(row.TableReason() + " [stale hold: DECIDED, OQs settled]")` (keeping machine-readable `row.Reason` unchanged).
     - Append `" (stale hold: design doc is DECIDED with all OQs settled)"` to `row.Why`.
     - When `d.Reason == ReasonBlocked`, set `row.Mover` keeping the contracted `"owner"` mover prefix ([`tillr-drain.md` §3](./tillr-utility-contracts/tillr-drain.md#3-contract-and-private)):
       - if `waiting.Source == item.DesignAuditWaitSource`: `"owner (stale hold: run tillr-item sync to release)"`;
       - otherwise: `"owner (stale hold: doc is DECIDED with settled OQs; clear with tillr-item state " + it.ItemID + " in-queue)"`.
     - When `d.Reason == ReasonQuestionOpen` (stale saved index), keep `row.Mover` unchanged so existing `TestWhyUsesStaleSavedQuestionsIndex` assertions remain intact.
   - When `row.QuestionHoldState == whyview.QuestionHoldLiveOpenOQ`:
     - When `d.Reason == ReasonBlocked` (for example, a `design-audit` wait on a doc whose OQs are still open), set `row.SetTableReason(row.TableReason() + " [live open OQ]")` so the human table visibly separates `blocked [live open OQ]` from `blocked [stale hold: DECIDED, OQs settled]`.
     - When `d.Reason` is `ReasonQuestionOpen`, `ReasonQuestionBlocked`, or `ReasonQuestionBlockedExternal`, keep `row.TableReason()` unchanged (`question-open`, etc.) because the reason name already states a live open question and existing human-table tests match it.

*Rejected alternatives (designer's decision).* (a) Changing `namedWaitHold` in the planner to ignore persisted `blocked` holds on `DECIDED` docs was rejected because store-owned `blocked` state belongs to `tillr-item` (`sync` / `state`), not silent planner bypasses, and `why` must still show why the item is not dispatching. (b) Replacing `row.Class` (`"needs you"`) with a new waiting class was rejected because [`D-UC28`](./tillr-utility-contracts/tillr-drain.md#16-names-others-match-on) contracts the closed `holdrules.Classes` set across `tillr-drain` and `tillr-view`.

## 5. Build scope and unit tests (`D-WMS4`)

<a id="D-WMS4"></a>**`D-WMS4` (designer's decision).** Each split part changes only its scoped files under `tools/tillr-drain` and ships with unit tests in `tools/tillr-drain`:

1. **Part `why-roadmap-milestone` (`c5`):**
   - Files: `tools/tillr-drain/internal/whyview/why.go`, `tools/tillr-drain/drain/why.go`, `tools/tillr-drain/why.go`.
   - Unit tests: verify `why --json` exposes `roadmap_milestone` on milestoned rows and omits it when empty; verify human queue table appends `[<milestone>]` inside the five-column label cell (and keeps unmilestoned labels unchanged); verify single-item `why <item-id>` includes `roadmap_milestone`.
2. **Part `why-stale-decided-holds` (`c6`):**
   - Files: `tools/tillr-drain/internal/whyview/why.go`, `tools/tillr-drain/drain/whyview_bridge.go`, `tools/tillr-drain/internal/docintake/questions.go`, `tools/tillr-drain/internal/planner/types.go`, `tools/tillr-drain/why.go`, `tools/tillr-drain/drain/why.go`.
   - Unit tests:
     - live `ReasonQuestionOpen` hold on a `DESIGN` doc with an open Vantage OQ emits `question_hold_state: "live-open-oq"`;
     - persisted `blocked` + `waiting_on` (`Waiter: "owner"`, `Source: "design-audit"`) on a doc with a live open Vantage OQ emits `question_hold_state: "live-open-oq"` and `[live open OQ]` in human table output;
     - persisted `blocked` + `waiting_on` (`Waiter: "owner"`, both `Source: "design-audit"` and legacy `Source: "state"` / `""`) on an already-`DECIDED` doc with zero unanswered OQs emits `question_hold_state: "stale-decided-hold"`, keeps `reason: "blocked"` and `class: "needs you"`, shows `[stale hold: DECIDED, OQs settled]` in human table output, and sets the corresponding `tillr-item sync` vs `tillr-item state` mover;
     - stale saved Vantage index producing `ReasonQuestionOpen` on a doc that is already `stage: DECIDED` with zero unanswered OQs on disk emits `question_hold_state: "stale-decided-hold"` without starting an index subprocess;
     - `stage: DECIDED` doc with zero own OQs but an unanswered `#OQ-*` dependency-fragment OQ (or recorded task wait on an open OQ in another doc) emits `question_hold_state: "live-open-oq"`, never `"stale-decided-hold"`;
     - `stage: DECIDED` zero-OQ doc parked in `## Icebox` (`waiting_on.Reason == "icebox"`) leaves `question_hold_state` empty;
     - unrelated holds and ready rows leave `question_hold_state` empty.

## Decision ledger

| ID | Decision | Date and author | Status |
| :--- | :--- | :--- | :--- |
| `D-WMS1` | Split the filed request under `F5` into two independent required parts: `why-roadmap-milestone` (`c5`) and `why-stale-decided-holds` (`c6`), with no `follows` edge | 2026-12-23, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-WMS2` | Add `RoadmapMilestone string` (`json:"roadmap_milestone,omitempty"`) to `whyview.WhyRow`, populate it from `ItemRow.RoadmapMilestone` in `drain/why.go`, and append `[<milestone>]` in `whyRowLabel` when non-empty while keeping the five-column table layout (`D-UC28`) | 2026-12-23, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-WMS3` | Keep planner holds and contracted `class`/`reason` vocabulary unchanged; add `QuestionHoldState` (`"live-open-oq"` \| `"stale-decided-hold"`, `json:"question_hold_state,omitempty"`) on `WhyRow`, forward `StageRole`/`DesignUnansweredQuestions` on `SavedVantageQuestions`, use pure-Go `TreeQuestions` via `Pass.LiveQuestions` when a stale saved index is active, exclude Icebox and prose-only waits from stale classification, and annotate human table reason/why/mover | 2026-12-23, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-WMS4` | Scoped build files and seven-case unit-test matrix in `tools/tillr-drain` for the two split parts | 2026-12-23, designer's decision from an operator request; the owner may overturn it | Decided |
