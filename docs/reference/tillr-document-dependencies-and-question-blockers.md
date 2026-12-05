---
title: "Acting on document dependencies and question blockers without holding on whole documents"
status: accepted
stage: CURRENT
verified: 2026-12-05
verified_commit: 5151a154abcb2493d73a17aeefbad65e3d1fe2c5
covers:
  - tools/tillr/docquestions/docquestions.go
  - tools/tillr/vantage/vantage.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-item/item/schema.go
  - tools/tillr-item/item/dependency_notices.go
  - tools/tillr-item/item/companion_plan.go
  - tools/tillr-item/item/show.go
  - tools/tillr-item/rollup/rollup.go
  - tools/tillr-drain/internal/depgraph/depgraph.go
  - tools/tillr-drain/internal/depnotice/depnotice.go
  - tools/tillr-drain/internal/questionwhy/questionwhy.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/contract/holds/hold-rules.json
  - tools/tillr-view/questions.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/status.go
  - tools/tillr-view/payloads.go
  - tools/tillr-view/web/src/models/types.ts
  - tools/tillr-view/web/src/components/BlockerBadges.tsx
  - tools/tillr-view/web/src/components/QuestionsView.tsx
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
  - tools/tillr-view/web/src/components/DesignRollup.tsx
tags:
  - tillr
  - vantage
  - drain
  - item
  - view
  - questions
  - dependencies
  - reference
summary: "How tillr preserves structured question blockers (target vs external) end-to-end, holds on any indexed depends-on question fragment regardless of prefix without falsely holding settled decisions or headings, delivers O(changed files) trunk-diff designer notices for whole-document dependencies without holding anything, and diagnoses question cycles and missing targets across CLI, HTTP, and observatory surfaces."
vantage:
  status-chip: true
---

# Acting on document dependencies and question blockers without holding on whole documents

**Status:** Verified 2026-12-03 against `e25baf8e7d71c47a2b072386c4b15cf2e833465b`. All six build
slices are landed on `main` (`67293339`, `2127d3a5`, `81e0a35e`, `f47b2a9a`, `b4cc372c`,
`56f34a57`, `e50cef15`). In [Why it's this way](#6-why-its-this-way), only
[`R-DDQ1`](#R-DDQ1) in [Settled by the owner](#settled-by-the-owner) (quoting the owner's dated
words verbatim) is an owner ruling; every row in
[The designer's decisions](#the-designers-decisions) ([`OQ-DDQ1`](#OQ-DDQ1)–[`OQ-DDQ4`](#OQ-DDQ4)
and [`D-DDQ1`](#D-DDQ1)–[`D-DDQ6`](#D-DDQ6)) is a designer's decision that the owner may overturn.

Tillr acts on inter-document `depends-on` links and `blockedOn` question blockers without holding
the queue on whole-document dependencies: structured blockers (`target`, `external`, `unknown`)
travel end-to-end from document parsing to the observatory UI, any indexed `depends-on` question
fragment holds regardless of ID prefix while settled decisions and headings hold nothing,
whole-document changes emit `O(changed files)` trunk-diff advisory notices for active designer
briefs, and cycles or missing targets surface as explicit diagnostic holds.

| Component | Lives in |
| :--- | :--- |
| Structured `Blocker`, `AnchorIDs`, prefix-agnostic `DesignUnansweredQuestions`, and `ResolveFragment` | [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go), re-exported via [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) |
| Whole-document `document_dependencies` and `document_change_notices` tables, `tillr item sync` projection, whitespace/stamp diff filter, and prefix-agnostic plan waits | [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/dependency_notices.go`](../../tools/tillr-item/item/dependency_notices.go), [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) |
| Transitive `blockedOn` resolution, bounded-DFS cycle detection, external holds, and missing-target holds | [`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) |
| `O(changed files)` `git diff-tree` trunk-diff notice emission and passive brief delivery/acknowledgment | [`tools/tillr-drain/internal/depnotice/depnotice.go`](../../tools/tillr-drain/internal/depnotice/depnotice.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) |
| CLI and HTTP structured blocker, cycle, missing-target, and advisory notice surfaces | [`tools/tillr-drain/internal/questionwhy/questionwhy.go`](../../tools/tillr-drain/internal/questionwhy/questionwhy.go), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), [`tools/tillr-item/rollup/rollup.go`](../../tools/tillr-item/rollup/rollup.go), [`tools/tillr-view/questions.go`](../../tools/tillr-view/questions.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go) |
| Observatory UI blocker badges, target links, external chips, diagnostics, and advisory notices | [`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts), [`tools/tillr-view/web/src/components/BlockerBadges.tsx`](../../tools/tillr-view/web/src/components/BlockerBadges.tsx), [`QuestionsView.tsx`](../../tools/tillr-view/web/src/components/QuestionsView.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), [`DesignRollup.tsx`](../../tools/tillr-view/web/src/components/DesignRollup.tsx) |

**Reads with:** [per-step question holds](./tillr-per-step-question-holds.md) (the
intra-document task-level question-hold design this complements),
[the queue mirrors the designs](../design/tillr-queue-mirrors-designs.md),
[landing principles](../design/landing-principles.md), and
[operating rulings](./operating-rulings.md#22a-open-question-gate-for-design-documents).

---

## 1. Structured blockers and wire surfaces (`D-DDQ1`)

[`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go)
(aliased in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go)) represents
`Question.BlockedOn` as `Blockers` (`[]Blocker`) instead of flattened strings:

- **`BlockerKind` values:** `target` (normalized repo-relative `Target`, optional `Fragment`, and
  verbatim `Raw`), `external` (trimmed `Name`), and `unknown` (compact JSON in `Name` so
  unrecognized shapes keep the index readable). Legacy bare JSON strings decode as `external` with
  `Name` populated.
- **`Blocker.Display()`:** Returns `Target + "#" + Fragment` (or `Target`, or `Raw`) for `target`,
  and `Name` for `external` and `unknown`.
- **`DocumentQuestions.AnchorIDs`:** Preserves `.index.documents[].ids` so settled HTML-anchored
  question IDs (such as [`OQ-TW2`](../design/tillr-watch.md#OQ-TW2),
  [`OQ-GR1`](./gate.md#OQ-GR1), and [`OQ-GR7`](./gate.md#OQ-GR7)) are distinguished from missing
  fragments.

| Surface | What it carries |
| :--- | :--- |
| `tillr drain why` ([`questionwhy.go`](../../tools/tillr-drain/internal/questionwhy/questionwhy.go), [`why.go`](../../tools/tillr-drain/drain/why.go)) | `WhyRow.QuestionHolds` carries `blocked_on` (`[]rollup.BlockerDetail`), `cycle_path`, and `missing_target`; `WhyRow` carries non-blocking `dependency_notices` while keeping `waiting_on`, `why`, and `mover` readable |
| `tillr item show` ([`show.go`](../../tools/tillr-item/item/show.go)) | `--json` emits structured `blocked_on` objects on each question; plain output prints `Blocker.Display()` |
| `tillr view` CLI & `/api/v1/*` ([`questions.go`](../../tools/tillr-view/questions.go), [`waiting.go`](../../tools/tillr-view/waiting.go), [`status.go`](../../tools/tillr-view/status.go), [`payloads.go`](../../tools/tillr-view/payloads.go)) | `Question.BlockedOn` emits `[]rollup.BlockerDetail`; waiting/status payloads carry structured blocker details, cycle/missing diagnostics, and advisory `dependency_notices` |
| Observatory UI ([`BlockerBadges.tsx`](../../tools/tillr-view/web/src/components/BlockerBadges.tsx), [`QuestionsView.tsx`](../../tools/tillr-view/web/src/components/QuestionsView.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), [`DesignRollup.tsx`](../../tools/tillr-view/web/src/components/DesignRollup.tsx)) | Renders clickable target links, distinct external-condition chips, cycle/missing diagnostics, and non-blocking advisory notices across Questions, Item Detail, Home, Items/Passes, and Design Rollup views (gracefully rendering legacy bare-string `blocked_on` entries during rolling deploys) |

---

## 2. Prefix-agnostic question fragments (`D-DDQ2`)

1. **Hold rule:** A `depends-on` fragment `<target>#<fragment>` of **any** prefix (`OQ-*`, `Q-*`,
   `RFC-*`, or any future question ID) holds an item iff `<fragment>` matches a question in
   `<target>`'s indexed `questions[]` list (case-insensitive) whose `state != "answered"`.
2. **Non-holding fragments:** Any fragment absent from `questions[]` that resolves to
   `ledgerIds[]`, `ids[]`, an HTML `<a id="<fragment>">` anchor, or an ATX heading slug holds
   nothing.
3. **Lift rule:** Answering the target question (`state == "answered"`) or compacting it out of
   `questions[]` into `ledgerIds[]` or `ids[]` lifts the hold on the next evaluation.
4. **Scope:**
   - **Design items (`item-design-<slug>`):** `DesignUnansweredQuestions` evaluates own unanswered
     questions plus unanswered `depends-on` question fragments of any prefix; under
     [per-step question holds](./tillr-per-step-question-holds.md), the design item still
     runs `plan` to cut independent tasks and rests on `question-open` only when `<topic>-plan.md`
     is current and every remaining task is held.
   - **Companion-plan tasks (`item-<slug>-<local_id>`):**
     [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) accepts any question ID
     prefix present in the target document's `questions[]` in `- **Waits on questions:**` bullets.

---

## 3. Whole-document dependencies and designer notices (`R-DDQ1`, `D-DDQ3`, [`OQ-DDQ1`](#OQ-DDQ1))

Under owner ruling [`R-DDQ1`](#R-DDQ1), a whole-document `depends-on` entry (`fragment == ""`)
**never holds any item**, including across mutual whole-document cycles.

1. **Graph projection at sync (`tillr item sync`):**
   [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) and
   [`dependency_notices.go`](../../tools/tillr-item/item/dependency_notices.go) maintain
   `document_dependencies(dependent_doc, dependency_doc, last_seen_blob)` initialized from
   `git ls-tree HEAD <dependency_doc>` on first sync (zero backfill storm on rollout).
2. **`O(changed files)` trunk-diff detection:** When `Loop.refreshTrunkCache`
   ([`heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) observes trunk moving from
   `trunkBefore` to `trunkAfter`,
   [`internal/depnotice/depnotice.go`](../../tools/tillr-drain/internal/depnotice/depnotice.go)
   runs one `git diff-tree -r --name-only <trunkBefore> <trunkAfter>`, inspects only paths matching
   `document_dependencies.dependency_doc`, and advances `last_seen_blob`.
3. **Substantive-change filter:** Pure whitespace diffs (`git diff -w` empty) and stamp-only edits
   (frontmatter `updated:` / `stage-since:` or `**Status:**` date lines) are filtered out without
   emitting a notice. Substantive changes to headings, normative prose, `Decision Ledger`,
   `Open Questions`, or `stage`/`status`/`depends-on` insert a deduplicated row into
   `document_change_notices` (`UNIQUE (dependent_doc, dependency_doc, new_blob)`) and append an
   `item.dependency-notice` event ([`contract.json`](../../tools/tillr/eventcontract/contract.json)).
4. **Passive brief delivery ([`OQ-DDQ1`](#OQ-DDQ1) Option A):** When `item-design-<dependent>` is
   staged on `design` or `plan` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)), the brief
   stager appends `## Dependency documents changed on trunk` with `trunk_sha`, diffstat, and
   changed headings/IDs, sets `delivered_run_id` on launch, and stamps `acknowledged_at` on clean
   run completion. Substantive changes never wake resting or `DECIDED` dependent designs and never
   add `waiting_on`.

---

## 4. Blocked questions: target chains and external names (`D-DDQ4`, [`OQ-DDQ2`](#OQ-DDQ2), [`OQ-DDQ3`](#OQ-DDQ3))

[`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go)
evaluates `blockedOn` entries during `planner.questionState`
([`plan.go`](../../tools/tillr-drain/drain/plan.go)):

- **Transitive `kind: "target"` chains:** Follows `A#Q1 -> B#Q2` (including multi-hop chains ending
  in an external condition) with a visited set for cycle detection. Whole-document `blockedOn`
  targets are satisfied when the target's stage role is `ready`, `built`, or `done` with zero
  unanswered questions. Under [`OQ-DDQ2`](#OQ-DDQ2) Option A, answering `B#Q2` transitions `A#Q1`
  from `question-blocked` to `question-open` rather than bypassing unanswered `A#Q1`.
- **External blockers (`kind: "external"`):** Held on the owner alone (`question-blocked-external`)
  with zero timers, retry counts, or expiry fallbacks. Under [`OQ-DDQ3`](#OQ-DDQ3) Option A, the
  hold lifts when the owner edits the saved Markdown document (answering the question or removing
  the `blocked-on` condition) or drops a task's wait via `tillr item wait-question --drop`.
- **Mixed lists:** All unsatisfied `target` and `external` entries are reported together;
  satisfying one removes only that entry while remaining blockers keep holding.

---

## 5. Cycles, missing targets, and what the owner sees (`D-DDQ5`, `D-DDQ6`, [`OQ-DDQ4`](#OQ-DDQ4))

Every `depends-on` and `blockedOn` `target` reference is classified in five deterministic steps by
`ResolveFragment` ([`docquestions.go`](../../tools/tillr/docquestions/docquestions.go)):

1. **Document presence:** Absent from tree/index -> `dependency-target-missing`.
2. **Active question:** Fragment matches `<target>`'s `questions[]` (case-insensitive) -> holds iff
   `state != "answered"`.
3. **Compacted / anchored ID:** Fragment matches `ledgerIds[]` or `ids[]` -> settled, satisfied.
4. **Markdown anchor / heading slug:** Fragment matches HTML `id="<fragment>"` or ATX heading slug
   in `<target>` -> settled, satisfied.
5. **Unresolved:** Otherwise -> `dependency-target-missing` naming `<source-doc>` and
   `<target>#<fragment>`.

Bounded DFS (`O(V + E)`) halts on the first back-edge in question-level `depends-on` / `blockedOn`
edges and holds every item waiting on a cycle node with `dependency-cycle`.

| Hold / advisory state | Reason code | `why` line shown to the owner | `mover` |
| :--- | :--- | :--- | :--- |
| Open question (own or `depends-on` fragment) | `question-open` | `waits on <doc>#<id> ("<title>")` (plus `— <reason>` when from companion plan) | `owner; answer <doc>#<id>` |
| Question blocked on upstream target | `question-blocked` | `<docA>#<qA> blocked on <docB>#<qB> ("<titleB>")` (appending `-> external: "<name>"` if `<qB>` is externally blocked) | `owner; answer <root-target>` (or satisfy external + answer) |
| Question blocked on external name | `question-blocked-external` | `<doc>#<id> blocked on external "<name>"` | `owner; satisfy "<name>" and answer <doc>#<id>` |
| Missing target document or fragment | `dependency-target-missing` | `<source-doc> references missing <target>[#<fragment>]` | `designer; fix broken reference in <source-doc>` (one `design`-seat repair turn under [`OQ-DDQ4`](#OQ-DDQ4) Option A, escalating to `owner` if intentionally deleted) |
| Question dependency cycle | `dependency-cycle` | `cycle: <A#Q1> -> <B#Q2> -> <A#Q1>` | `owner; break question dependency cycle` |
| Whole-document change (advisory, never a hold) | *(none — item stays runnable)* | `notice: dependency <dep-doc> changed at <short-sha>` | *(unchanged)* |

---

## 6. Why it's this way

**Baseline measurements that motivated the design (2026-12-01 at `7d6e9401`, `uvx vantage-check index --format json` with `vantage-check 0.12.0`):**
Across `207` tracked documents, designs declared `849` `depends-on` entries (`549` whole-document
across `165` documents forming `16` direct 2-node mutual cycles, and `300` fragment entries across
`36` documents: `164` `D-*`, `68` numbered heading slugs, `27` `R-*`, `3` open `OQ-*`, `17`
compacted `ledgerIds[]`, `6` settled `ids[]`, and `15` named slugs) plus `13` blocked questions
carrying `18` `blockedOn` entries (`17` `external` across `14` distinct strings and `1` `target`
forming a two-hop chain [`OQ-PT7`](../design/tillr-planning-node-model-tiering.md#OQ-PT7) -> [`OQ-TS1`](../design/tillr-storage.md#OQ-TS1) -> external). Holding on whole-document entries would
have deadlocked the queue on those `16` mutual cycles, while holding on every fragment without
checking `questions[]` would have paralyzed `274` settled decision, ruling, and heading links.

### Settled by the owner

| ID | Ruling | Date |
| :--- | :--- | :--- |
| <a id="R-DDQ1"></a>`R-DDQ1` | **Owner ruling (verbatim from request):** *"a `depends-on` entry naming a whole document holds nothing. Instead, when a design that other documents depend on changes, the designer working on each dependent document is told, and the two are left to settle it between them."* | 2026-11-30, owner |

### The designer's decisions

Every row below is the designer's decision (never an owner ruling) and the owner may overturn it.

| ID | Decision | Date | Built |
| :--- | :--- | :--- | :--- |
| <a id="OQ-DDQ1"></a>[`OQ-DDQ1`](#OQ-DDQ1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Deliver whole-document dependency change notices into the brief of the next active `design` or `plan` run and record an advisory notice without waking resting or `DECIDED` designs (Option A). | 2026-12-02, designer | `f47b2a9a` |
| <a id="OQ-DDQ2"></a>[`OQ-DDQ2`](#OQ-DDQ2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Answering `B#Q2` moves `A#Q1` from `question-blocked` to `question-open` for the owner's answer rather than bypassing `A#Q1` (Option A). | 2026-12-02, designer | `b4cc372c`, `56f34a57` |
| <a id="OQ-DDQ3"></a>[`OQ-DDQ3`](#OQ-DDQ3) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** External blockers lift by editing the saved Markdown document (or `tillr item wait-question --drop`), keeping saved Markdown as the sole source of truth (Option A). | 2026-12-02, designer | `b4cc372c`, `56f34a57` |
| <a id="OQ-DDQ4"></a>[`OQ-DDQ4`](#OQ-DDQ4) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** When a `depends-on` or `blocked-on` target document or fragment is missing, hold on `dependency-target-missing` and route one `design`-seat repair turn (escalating to `owner` if intentionally deleted; Option A). | 2026-12-02, designer | `b4cc372c` |
| <a id="D-DDQ1"></a>`D-DDQ1` | Replace `vantage.Blockers []string` with structured `[]Blocker` preserving `kind` (`target`, `external`, `unknown`), `target`, `fragment`, and `name`, preserve `.index.documents[].ids` as `DocumentQuestions.AnchorIDs`, and carry structured blockers across `tillr-drain`, `tillr-item`, `tillr-view`, and the observatory UI (including `QuestionsView.tsx`). | 2026-12-01, designer | `67293339`, `2127d3a5`, `56f34a57`, `e50cef15` |
| <a id="D-DDQ2"></a>`D-DDQ2` | A `depends-on` fragment of any prefix holds an item iff it matches an unanswered question in the target document's Vantage `questions[]` list; settled `D-*`, `R-*`, heading slugs, `ledgerIds[]`, and `ids[]` anchors hold nothing, and answering or compacting the target question lifts the hold. | 2026-12-01, designer | `67293339`, `2127d3a5`, `81e0a35e` |
| <a id="D-DDQ3"></a>`D-DDQ3` | Project whole-document `depends-on` edges into `document_dependencies` during `tillr item sync`, detect substantive trunk changes via `O(changed files)` `git diff-tree` (filtering whitespace- and stamp-only diffs), record deduplicated notices in `document_change_notices` and `item.dependency-notice` events, and inject unacknowledged notices into dependent designer briefs without ever holding the item. | 2026-12-01, designer | `81e0a35e`, `f47b2a9a` |
| <a id="D-DDQ4"></a>`D-DDQ4` | Resolve `blockedOn` `kind: "target"` chains transitively (with cycle detection) to expose the root upstream question or external condition, and hold `kind: "external"` blockers on the owner alone with zero time limits, retry counts, or expiry fallbacks. | 2026-12-01, designer | `b4cc372c` |
| <a id="D-DDQ5"></a>`D-DDQ5` | Report the exact blocker (`doc#id`, upstream target chain, external condition name, missing target, or cycle path) and actionable mover across `tillr drain why`, `tillr view waiting`, `tillr view status`, and the observatory UI, showing whole-document notices as non-blocking advisories. | 2026-12-01, designer | `56f34a57`, `e50cef15` |
| <a id="D-DDQ6"></a>`D-DDQ6` | Detect question-level cycles via bounded DFS and hold with `dependency-cycle` naming the cycle path (`mover: owner`); check document presence, `questions[]`, `ledgerIds[]`, `ids[]`, and Markdown HTML/heading anchors in order and hold unresolved references with `dependency-target-missing` instead of silently skipping them. | 2026-12-01, designer | `b4cc372c` |
