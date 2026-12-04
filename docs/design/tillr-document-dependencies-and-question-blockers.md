---
title: "Acting on document dependencies and question blockers without holding on whole documents"
status: accepted
stage: BUILT
created: 2026-12-01
updated: 2026-12-03
tags:
  - tillr
  - vantage
  - drain
  - item
  - view
  - questions
  - dependencies
  - design
summary: "Preserves vantage-check 0.12's structured question blockers (target vs external), extends depends-on question holds to any indexed question fragment without falsely holding settled decisions or headings, delivers trunk-diff change notices for whole-document dependencies without holding anything (2026-11-30 owner ruling), and diagnoses cycles and missing targets explicitly instead of dropping them. All six tasks (ddq1–ddq6) are built on HEAD (e50cef15)."
next: "None — Tasks ddq1 through ddq6 are built on HEAD (67293339, 2127d3a5, 81e0a35e, f47b2a9a, b4cc372c, 56f34a57, e50cef15); ready to graduate to a reference document."
depends-on:
  - ../reference/tillr-per-step-question-holds.md
  - landing-principles.md
  - tillr-queue-mirrors-designs.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
vantage:
  status-chip: true
---

# Acting on document dependencies and question blockers without holding on whole documents

**Status:** 2026-12-03. Accepted, built (verified at `e50cef15`; `MEASURED: go -C tools/tillr test -timeout 60s ./vantage -run 'TestParseVantageIndex|TestDesignUnansweredQuestions|TestResolveFragment'`, `go -C tools/tillr-drain test -timeout 60s ./internal/depgraph ./drain -run 'TestResolveBlockedOn|TestDetectQuestionDependencyCycle|TestMissingTarget'`, `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`, `go -C tools/tillr-item test -timeout 60s ./item -run 'TestSyncProjectsWholeDocumentDependencies|TestDocumentChangeNotices|TestCompanionPlanAcceptsAnyQuestionPrefix|TestShowReturnsStructuredBlockedOn'`, `go -C tools/tillr-drain test -timeout 60s ./internal/depnotice ./drain -run 'TestTrunkDiffEmitsNotices|TestDesignerBriefInjects|TestWholeDocumentDependencyNeverHolds'`, `go -C tools/tillr-drain test -timeout 60s ./internal/questionwhy ./drain -run 'TestWhyNamesTargetChain'`, and `go -C tools/tillr-view test -timeout 60s . -run 'TestWaitingAndQuestionsCarryStructuredBlockersAndNotices'` pass, and `ddq6`'s observatory UI landed in `e50cef15`). All six tasks in the companion plan are landed on trunk: `ddq1` (`67293339`, moved to `tools/tillr/docquestions` with `tools/tillr/vantage` aliases in `2127d3a5`), `ddq2` (`b4cc372c`), `ddq3` (`81e0a35e`), `ddq4` (`f47b2a9a`), `ddq5` (`56f34a57`), and `ddq6` (`e50cef15`); [`OQ-DDQ1`](#OQ-DDQ1)–[`OQ-DDQ4`](#OQ-DDQ4) were settled on 2026-12-02 as Option A designer's decisions under the open-question gate. Baseline measurements verified on `7d6e9401` (`vantage-check 0.12.0`). Ready to graduate to a reference document.

> **In short.** Keeping `vantage-check` 0.12's structured `blockedOn` entries end-to-end, matching any indexed question fragment regardless of prefix, delivering trunk-diff notices (never holds) on whole-document changes, and diagnosing cycles and missing targets turns declared document dependencies into truthful queue state without raising per-tick cost with trunk activity.

**Why it matters.** Across `207` tracked documents on `7d6e9401`, designs already declare `849` `depends-on` entries (`549` whole-document, `300` fragment) and `13` blocked questions carrying `18` `blockedOn` entries (`17` external, `1` target). Dropping structure hides why a question cannot be answered yet (including two-hop chains such as [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) -> [`OQ-TS1`](./tillr-storage.md#OQ-TS1) -> external), while silently skipping a broken target mistakes a missing dependency for an answered question.

**The shape.** Five mechanisms sitting beside [per-step question holds](../reference/tillr-per-step-question-holds.md):

- **Structured blockers (`D-DDQ1`).** `vantage.Blocker` preserves `kind` (`target`, `external`, `unknown`), `target`, `fragment`, and `name` end-to-end across `vantage`, `tillr-drain`, `tillr-item`, and `tillr-view` (including the observatory's Questions page).
- **Prefix-agnostic question fragments (`D-DDQ2`).** A `depends-on` fragment holds an item iff it resolves to an unanswered question in the target document's Vantage `questions[]` list (any prefix); settled `D-*`, `R-*`, heading slugs, `ledgerIds`, and `ids` anchors hold nothing.
- **Whole-document change notices, never holds (`R-DDQ1`, `D-DDQ3`, [`OQ-DDQ1`](#OQ-DDQ1)).** Whole-document `depends-on` entries hold nothing; `tillr item sync` projects them into `document_dependencies`, and trunk advances (`git diff-tree`) record deduplicated advisory notices for dependent designers.
- **Blocked-question traversal and external waits (`D-DDQ4`, [`OQ-DDQ2`](#OQ-DDQ2), [`OQ-DDQ3`](#OQ-DDQ3)).** Target blockers resolve transitively so the waiting line names the root upstream question or external condition; external names wait on the owner alone, with zero timers or expiry fallbacks.
- **Explicit cycle and missing-target diagnostics (`D-DDQ5`, `D-DDQ6`, [`OQ-DDQ4`](#OQ-DDQ4)).** Bounded DFS reports question-level cycles as `dependency-cycle`, and broken document or fragment targets hold as `dependency-target-missing` instead of silently passing.

**Cost.** One lightweight `git diff-tree` per trunk advance (O(changed files), not O(total documents)), two additive SQLite tables (`document_dependencies`, `document_change_notices`), and JSON wire additions on read faces that preserve plain-text compatibility.

**Start at:** [Section 2](#2-keeping-the-blocker-structure-d-ddq1) (the data model) and [Section 4](#4-whole-document-dependencies-and-designer-notices-r-ddq1-d-ddq3).

**Awaits your review:** the pruned open-question decisions [`OQ-DDQ1`](#OQ-DDQ1)–[`OQ-DDQ4`](#OQ-DDQ4) and six designer's decisions (`D-DDQ1` to `D-DDQ6`) in [the ledger](#decision-ledger). The owner may overturn any of them.

**Reads with:** [the companion build plan](./tillr-document-dependencies-and-question-blockers-plan.md) (six single-commit build tasks, `ddq1` to `ddq6`), [per-step question holds](../reference/tillr-per-step-question-holds.md) (the settled intra-document question-hold design this extends), and [landing principles](./landing-principles.md) (the durable rulings every proposal here is checked against).

---

## 1. Shelf placement and measured baseline

### 1.1 Why this is a new design document

[Per-step question holds](../reference/tillr-per-step-question-holds.md) is `status: accepted`, `stage: DECIDED`, `384` lines long, with all four of its build slices shipped and verified. It governs **intra-document** task planning: how a single design's tasks in `<topic>-plan.md` map to questions in `<topic>.md`. This design governs **inter-document** dependencies (`depends-on`), structured question blockers (`blockedOn`), whole-document change notices, cycles, and missing targets, and originally opened four design choices ([`OQ-DDQ1`](#OQ-DDQ1) through [`OQ-DDQ4`](#OQ-DDQ4), settled on 2026-12-02 as Option A designer's decisions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)). Placing that scope inside an already-`DECIDED` document would overload a settled specification. Keeping this as a sibling document linked to [per-step question holds](../reference/tillr-per-step-question-holds.md) preserves both documents' focus.

### 1.2 What exists in the code (`e50cef15`, 2026-12-03)

- **Built (`67293339`, refactored into `docquestions` in `2127d3a5` — Task `ddq1`):** [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go) (re-exported via type aliases in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go)) preserves structured `Blockers` (`[]Blocker` carrying `Kind`, `Name`, `Raw`, `Target`, `Fragment`, and `Display()`), decodes `.index.documents[].ids` into `DocumentQuestions.AnchorIDs` (distinguishing settled HTML-anchored IDs such as [`OQ-TW2`](./tillr-watch.md#OQ-TW2), [`OQ-GR1`](../reference/gate.md#OQ-GR1), and [`OQ-GR7`](../reference/gate.md#OQ-GR7) from missing fragments), matches any indexed question ID prefix in `DesignUnansweredQuestions` without holding on settled `D-*`, `R-*`, heading slugs, `ledgerIds`, or `ids`, and exposes `ResolveFragment`.
- **Built (`b4cc372c` — Task `ddq2`):** [`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go) and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) add transitive `blockedOn` `kind: "target"` chain resolution, bounded-DFS question-cycle detection (`ReasonDependencyCycle`), external-blocker holds (`ReasonQuestionBlockedExternal`), and missing-target/fragment holds (`ReasonDependencyTargetMissing`, routing one `design`-seat repair turn under [`OQ-DDQ4`](#OQ-DDQ4) Option A), registered in `tools/tillr-drain/contract/holds/hold-rules.json` and `tools/tillr-drain/internal/drainmodel/constants.go`.
- **Built (`81e0a35e` — Task `ddq3`):** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) and [`tools/tillr-item/item/dependency_notices.go`](../../tools/tillr-item/item/dependency_notices.go) add `document_dependencies` and `document_change_notices`, project whole-document `depends-on` edges in `tillr item sync` without holding anything, register `item.dependency-notice` in [`contract.json`](../../tools/tillr/eventcontract/contract.json), filter whitespace- and stamp-only diffs, and widen `- **Waits on questions:**` parsing in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) to accept any indexed question ID prefix.
- **Built (`f47b2a9a` — Task `ddq4`):** [`tools/tillr-drain/internal/depnotice/depnotice.go`](../../tools/tillr-drain/internal/depnotice/depnotice.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), and [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) detect substantive trunk changes on `document_dependencies` via `git diff-tree`, record deduplicated notices, and inject/acknowledge `## Dependency documents changed on trunk` in active `design` and `plan` briefs without holding or waking resting/`DECIDED` designs ([`OQ-DDQ1`](#OQ-DDQ1) Option A).
- **Built (`56f34a57` — Task `ddq5`):** [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/internal/questionwhy/questionwhy.go`](../../tools/tillr-drain/internal/questionwhy/questionwhy.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), and [`tools/tillr-view/`](../../tools/tillr-view/) (`questions.go`, `waiting.go`, `status.go`, `payloads.go`) surface structured `blocked_on` objects, transitive target chains, external conditions, cycles, missing targets, and advisory `dependency_notices` across CLI and HTTP API faces.
- **Built (`e50cef15` — Task `ddq6`):** [`tools/tillr-view/web/src/components/BlockerBadges.tsx`](../../tools/tillr-view/web/src/components/BlockerBadges.tsx), [`QuestionsView.tsx`](../../tools/tillr-view/web/src/components/QuestionsView.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), [`DesignRollup.tsx`](../../tools/tillr-view/web/src/components/DesignRollup.tsx), and [`models/types.ts`](../../tools/tillr-view/web/src/models/types.ts) render structured blocker links, external condition chips, cycle/missing diagnostics, and non-blocking advisory notices in the observatory UI (tested by [`question-blockers.test.tsx`](../../tools/tillr-view/web/tests/question-blockers.test.tsx)).

### 1.3 Repository measurements (2026-12-01, commit `7d6e9401`)

Measured on 2026-12-01 against `HEAD` (`7d6e9401`) using `uvx vantage-check index --format json` (`vantage-check 0.12.0`):

```bash
uvx vantage-check index --format json | jq '{
  total_documents: (.index.documents | length),
  total_dependsOn: ([.index.documents[].dependsOn[]?] | length),
  whole_doc_dependsOn: ([.index.documents[].dependsOn[]? | select(.fragment == null or .fragment == "")] | length),
  fragment_dependsOn: ([.index.documents[].dependsOn[]? | select(.fragment != null and .fragment != "")] | length),
  docs_with_dependsOn: ([.index.documents[] | select((.dependsOn // []) | length > 0)] | length),
  docs_with_fragment: ([.index.documents[] | select((.dependsOn // []) | any(.fragment != null and .fragment != ""))] | length),
  total_questions: ([.index.documents[].questions[]?] | length),
  questions_with_blockedOn: ([.index.documents[].questions[]? | select((.blockedOn // []) | length > 0)] | length),
  blockedOn_external: ([.index.documents[].questions[]?.blockedOn[]? | select(.kind == "external")] | length),
  blockedOn_target: ([.index.documents[].questions[]?.blockedOn[]? | select(.kind == "target")] | length)
}'
```

| Metric | Measured count (2026-12-01, `7d6e9401`) |
| :--- | :---: |
| Tracked documents indexed | `207` |
| Total `depends-on` entries | `849` |
| — Whole-document entries (`fragment == null`) | `549` (across `165` documents) |
| — Fragment entries (`fragment != null`) | `300` (across `36` documents) |
| Total indexed questions (`130` open, `13` blocked) | `143` (`100%` `OQ-` prefix; `0` other prefixes) |
| Questions declaring `blockedOn` | `13` (carrying `18` entries total) |
| — `blockedOn` entries with `kind: "external"` | `17` (`14` distinct condition strings) |
| — `blockedOn` entries with `kind: "target"` | `1` ([`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) -> [`tillr-storage.md#OQ-TS1`](./tillr-storage.md#OQ-TS1)) |
| — Legacy bare-string `blockedOn` entries | `0` |
| Missing `depends-on` target documents or fragments | `0` |
| Missing `blockedOn` targets or fragments | `0` |
| Cycles in `blockedOn` graph | `0` |
| Cycles in `depends-on` question-fragment graph | `0` |
| Direct 2-node mutual cycles in whole-document `depends-on` | `16` pairs |

---

## 2. Keeping the blocker structure (`D-DDQ1`)

*Designer's decision (`D-DDQ1`); the owner may overturn this.*

### 2.1 Replacing flattened `[]string` with `vantage.Blocker`

*Built in `67293339` and refactored into [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go) with type aliases in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) in `2127d3a5`.*

Replace `type Blockers []string` with a structured slice `type Blockers []Blocker`:

```go
type BlockerKind string

const (
    BlockerKindTarget   BlockerKind = "target"
    BlockerKindExternal BlockerKind = "external"
    BlockerKindUnknown  BlockerKind = "unknown"
)

type Blocker struct {
    Kind     BlockerKind `json:"kind"`
    Name     string      `json:"name,omitempty"`     // populated for external (and legacy bare strings)
    Raw      string      `json:"raw,omitempty"`      // verbatim reference for target
    Target   string      `json:"target,omitempty"`   // cleaned repo-relative document path
    Fragment string      `json:"fragment,omitempty"` // optional fragment / question id
}
```

- **Decoding rules:**
  - `{"kind": "target", "raw": ..., "target": ..., "fragment": ...}` decodes with `Kind: BlockerKindTarget` and `Target` normalized via `cleanDocumentPath`.
  - `{"kind": "external", "name": ...}` decodes with `Kind: BlockerKindExternal` and trimmed `Name`.
  - Legacy bare JSON strings (`"owner-ready-to-run-a-round"`) decode as `Kind: BlockerKindExternal` with `Name` set, preserving compatibility with older fixtures.
  - Any unrecognized object kind decodes as `Kind: BlockerKindUnknown` with compact JSON in `Name`, keeping the index readable instead of refusing the whole repository.
- **`Display() string`:** Returns `Target + "#" + Fragment` (or `Target`, or `Raw`) for `target`, `Name` for `external`, and `Name` for `unknown`.
- **Index `ids` preservation:** `parseVantageIndex` also stores `.index.documents[].ids` on `VantageIndex` and exposes it as `DocumentQuestions.AnchorIDs` so settled HTML-anchored question IDs ([`OQ-TW2`](./tillr-watch.md#OQ-TW2), [`OQ-GR1`](../reference/gate.md#OQ-GR1), [`OQ-GR7`](../reference/gate.md#OQ-GR7)) are distinguished from missing fragments.

### 2.2 Records and read faces carrying structured blockers

| Component / Face | What it carries | Compatibility |
| :--- | :--- | :--- |
| `tools/tillr/vantage` | `Question.BlockedOn` (`[]Blocker`), `DocumentQuestions.AnchorIDs` | `Blocker.Display()` provides the old string for plain output |
| `tools/tillr-drain` (`internal/questionwhy`, `drain/why.go`) | `WhyRow.QuestionHolds` gains optional `blocked_on: []BlockerDetail` (`kind`, `target`, `fragment`, `name`, `display`) plus `cycle_path` and `missing_target` diagnostic fields | Existing `waiting_on`, `why`, `mover` remain human-readable strings |
| `tools/tillr-item` (`item/show.go`) | `tillr item show --json` emits structured `blocked_on` objects on each question | Plain-text `tillr item show` prints `Blocker.Display()` |
| `tools/tillr-view` (`questions.go`, `waiting.go`, `status.go`, HTTP `/api/v1/*`) | `Question.BlockedOn` emits `[]Blocker`; `WaitingRow` carries structured blocker details and advisory `dependency_notices` | Web client TypeScript models (`types.ts`) accept structured `Blocker` objects (and degrade gracefully on bare strings during rolling deploys) |
| `tools/tillr-view/web` | `src/components/QuestionsView.tsx` renders `blocked_on` badges (closing today's omission); `src/components/ItemDetailPane.tsx`, `src/components/Home.tsx`, `src/components/ItemsPasses.tsx`, and `src/components/DesignRollup.tsx` render clickable target links and external condition chips | Zero manual refresh needed; reads live `/api/v1/*` payloads |

---

## 3. Question fragments of any prefix (`D-DDQ2`)

*Designer's decision (`D-DDQ2`); the owner may overturn this.*

### 3.1 Measured fragment prefixes on `7d6e9401` (2026-12-01)

Grouping all `300` fragment entries in `dependsOn` across the `207` tracked documents on `7d6e9401`:

| Fragment prefix / shape | Count | Resolution in target document | Holds under `D-DDQ2`? |
| :--- | :---: | :--- | :--- |
| `D-*` (settled designer decisions) | `164` | HTML `<a id="D-...">` anchor (not in `questions[]`) | **No** (settled decision) |
| Numbered heading slugs (e.g. `15-land-the-smallest-functional-change`) | `68` | ATX heading slug (not in `questions[]`) | **No** (prose section) |
| `R-*` (settled owner rulings) | `27` | HTML `<a id="R-...">` anchor (not in `questions[]`) | **No** (settled ruling) |
| `OQ-*` — open in `questions[]` | `3` | `tillr-owed-live-proof-plan.md` (later retired upon graduation) -> [`OQ-LP1`](../reference/tillr-owed-live-proof.md#OQ-LP1), [`OQ-LP2`](../reference/tillr-owed-live-proof.md#OQ-LP2), [`OQ-LP3`](../reference/tillr-owed-live-proof.md#OQ-LP3) | **Yes** (already held today) |
| `OQ-*` — compacted in `ledgerIds[]` | `17` | Target document Decision Ledger | **No** (already settled) |
| `OQ-*` — settled in `ids[]` anchors | `6` | `4x` [`tillr-watch.md#OQ-TW2`](./tillr-watch.md#OQ-TW2), `1x` [`gate.md#OQ-GR1`](../reference/gate.md#OQ-GR1), `1x` [`gate.md#OQ-GR7`](../reference/gate.md#OQ-GR7) | **No** (already settled) |
| Named heading / anchor slugs (e.g. `decision-ledger`, `terms`) | `15` | Heading slug or HTML anchor (not in `questions[]`) | **No** (prose anchor) |
| **Total** | **`300`** | **`0` missing; `3` open questions** | **`0` newly held items today** |

**Measured effect on this repository's current documents:** Because all `143` indexed questions in this repository use the `OQ-` prefix and `0` of the `274` non-`OQ-` fragments match any entry in `questions[]`, replacing the hardcoded `OQ-` prefix filter with an index lookup against `questions[]` causes **zero additional items to hold today**. Only the `3` already-open [`OQ-LP1`](../reference/tillr-owed-live-proof.md#OQ-LP1) to [`OQ-LP3`](../reference/tillr-owed-live-proof.md#OQ-LP3) links hold. Conversely, holding on *any* fragment without checking `questions[]` would falsely paralyze `274` settled decision, ruling, and section references.

### 3.2 Exact hold and lift rules

1. **What holds an item:** A `depends-on` fragment `<target>#<fragment>` (of **any** prefix — `OQ-*`, `Q-*`, `RFC-*`, or any future Vantage question ID) holds an item iff `<fragment>` matches a question in `<target>`'s Vantage `questions[]` list (case-insensitive ID match) whose `state != "answered"`.
2. **What does not hold:** Any fragment that is absent from `<target>`'s `questions[]` list and resolves to `<target>`'s `ledgerIds[]`, `ids[]`, an HTML `<a id="<fragment>">` anchor, or an ATX heading slug holds nothing.
3. **What lifts the hold:** The target question's `state` changes to `"answered"` in Vantage's index, or the question is compacted out of `questions[]` into `ledgerIds[]` or `ids[]`.
4. **Scope across item kinds (integrating with [per-step question holds](../reference/tillr-per-step-question-holds.md)):**
   - **Design items (`item-design-<slug>`):** `DesignUnansweredQuestions` evaluates own unanswered questions plus any unanswered question fragment in `<topic>.md`'s `depends-on` list (any prefix). Under [per-step question holds](../reference/tillr-per-step-question-holds.md), `item-design-<slug>` still runs `plan` to cut independent tasks and rests on `question-open` only when `<topic>-plan.md` is current and every remaining task is held.
   - **Companion-plan tasks (`item-<slug>-<local_id>`):** The `plan` run reads `<topic>.md`'s `depends-on` question fragments and records them in `- **Waits on questions:**` only on the tasks that depend on them (lifting the `^OQ-` regex restriction in `companion_plan.go` to accept any Vantage question ID present in the target's `questions[]`). Independent tasks remain unheld.
   - **Legacy / standalone items without recorded `item_question_waits`:** Evaluated against own questions plus `depends-on` question fragments of their `design_doc`.

---

## 4. Whole-document dependencies and designer notices (`R-DDQ1`, `D-DDQ3`)

### 4.1 Owner ruling and measured graph shape

**Owner ruling (`R-DDQ1`, 2026-11-30, verbatim from request):**

> *"a `depends-on` entry naming a whole document holds nothing. Instead, when a design that other documents depend on changes, the designer working on each dependent document is told, and the two are left to settle it between them."*

The 2026-12-01 measurement on `7d6e9401` confirms why this ruling is structurally necessary: `165` documents declare `549` whole-document `depends-on` entries, forming **`16` direct 2-node mutual cycles** (including [`tillr-seat-profiles.md`](./tillr-seat-profiles.md) <-> [`tillr-quota-profile-switching.md`](../reference/tillr-quota-profile-switching.md) and [`tillr-design-to-planning-transition.md`](../reference/tillr-design-to-planning-transition.md) <-> [`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md)). Holding on whole-document entries would deadlock the queue immediately.

### 4.2 Trunk-diff detection and what counts as a change worth a notice (`D-DDQ3`)

*Designer's decision (`D-DDQ3`); the owner may overturn this.*

1. **Zero-cost-per-tick graph projection:** During `tillr item sync`, project whole-document `depends-on` entries into a SQLite table:

   ```sql
   document_dependencies(
       dependent_doc   TEXT NOT NULL,
       dependency_doc  TEXT NOT NULL,
       last_seen_blob  TEXT NOT NULL,
       PRIMARY KEY (dependent_doc, dependency_doc)
   )
   ```

   `last_seen_blob` is initialized from `git ls-tree HEAD <dependency_doc>` on first sync (producing zero backfill storm on rollout).
2. **Trunk-advance detection (O(changed files)):** When `Loop.refreshTrunkCache` (`tools/tillr-drain/drain/heavy_loop.go`) observes trunk moving from `trunkBefore` to `trunkAfter`, `tillr-drain` runs one `git diff-tree -r --name-only <trunkBefore> <trunkAfter>`. Only paths that match a `dependency_doc` row in `document_dependencies` are inspected. Per-tick cost when no dependency document changed is zero.
3. **What counts as a change worth a notice:**
   - **Filtered out (no notice):**
     - Whitespace- or formatting-only diffs (`git diff -w <oldBlob> <newBlob>` is empty).
     - Stamp-only diffs touching only frontmatter `updated:` / `stage-since:` or the `**Status:**` date line with no change to headings, normative body, `Decision Ledger`, `Open Questions`, or `stage`/`status`/`depends-on`.
   - **Worth a notice:** Any substantive diff in `dependency_doc` — added, edited, or removed headings, normative prose, `Decision Ledger` rows (`D-*`, `R-*`), open questions (`OQ-*` added, edited, answered, or compacted), or `stage`/`status`/`depends-on` frontmatter.
   - `last_seen_blob` advances to `newBlob` whether or not a notice is emitted, so the same blob transition is never re-evaluated.

### 4.3 Notice storage, payload, and delivery (`D-DDQ3` and [`OQ-DDQ1`](#OQ-DDQ1))

- **Where recorded:** Stored in SQLite in `document_change_notices`:

  ```sql
  document_change_notices(
      notice_id        TEXT PRIMARY KEY,
      dependent_doc    TEXT NOT NULL,
      dependency_doc   TEXT NOT NULL,
      trunk_sha        TEXT NOT NULL,
      old_blob         TEXT NOT NULL,
      new_blob         TEXT NOT NULL,
      summary          TEXT NOT NULL,
      created_at       TEXT NOT NULL,
      delivered_run_id TEXT NOT NULL DEFAULT '',
      acknowledged_at  TEXT NOT NULL DEFAULT '',
      UNIQUE (dependent_doc, dependency_doc, new_blob)
  )
  ```

  Each newly inserted notice appends an `item.dependency-notice` event to the store event log. The `UNIQUE (dependent_doc, dependency_doc, new_blob)` constraint guarantees idempotency across retries and restarts.
- **What the notice says:**
  - Names `dependency_doc`, `trunk_sha` (short SHA + date), compact `git diff --stat`, changed section headings, and any changed `D-*`/`R-*`/`OQ-*` IDs.
  - Instructs the designer: *"Review whether `<dependent_doc>` requires adjustment after this change to `<dependency_doc>`. Settle any disagreement directly with `<dependency_doc>`'s designer; this notice is advisory and does not hold the queue."*
- **How it is delivered:**
  - When `item-design-<dependent>` is staged on the `design` or `plan` seat (reusing its `desk-<doc>` and `last_designers` session where present), the brief stager appends a `## Dependency documents changed on trunk` section listing all unacknowledged notices for `dependent_doc`, sets `delivered_run_id` when the run starts, and sets `acknowledged_at` when the run finishes cleanly.
  - On `tillr drain why`, `tillr view waiting`, and `tillr item show`, unacknowledged notices appear as an **advisory** line — never in `waiting_on`, never changing `class` or `mover`, and never blocking dispatch.
  - Under [`OQ-DDQ1`](#OQ-DDQ1) Option A (designer's decision; owner may overturn), a substantive change delivers notices into the brief of the next active `design` or `plan` run and records an advisory notice without waking resting or `DECIDED` dependent designs.

---

## 5. Blocked questions: target chains and external names (`D-DDQ4`)

*Designer's decision (`D-DDQ4`, [`OQ-DDQ2`](#OQ-DDQ2) Option A, [`OQ-DDQ3`](#OQ-DDQ3) Option A); the owner may overturn any of these.*

### 5.1 Measured `blockedOn` landscape (2026-12-01, `7d6e9401`)

All `13` blocked questions in the repository carry `18` `blockedOn` entries:

- **`1` `kind: "target"` entry:** [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) in [`tillr-planning-node-model-tiering.md`](./tillr-planning-node-model-tiering.md) is blocked on [`./tillr-storage.md#OQ-TS1`](./tillr-storage.md#OQ-TS1) (and also on external `"first-planned-item-with-pieces-landed"`). In turn, [`OQ-TS1`](./tillr-storage.md#OQ-TS1) is itself blocked on two external names (`"the usage faults fixed"` and `"then the storage trials run on a healthy file system from the repository"`), forming a live two-hop chain.
- **`17` `kind: "external"` entries** (`14` distinct strings), such as `"owner-ready-to-run-a-round"` (`3` questions in [`model-benchmarks-from-drain-records.md`](./model-benchmarks-from-drain-records.md)), `"the owner taking this design out of the Icebox"` (`1` question in [`tillr-autoqa.md`](./tillr-autoqa.md)), and `"the owner taking the AutoQA design out of the Icebox"` (`2` questions in [`tillr-separable-parts.md`](./tillr-separable-parts.md)).

### 5.2 Resolution rules for `kind: "target"` and `kind: "external"`

1. **Transitive resolution of `kind: "target"`:**
   - When an item waits on question `A#Q1` and `Q1.BlockedOn` contains a `kind: "target"` entry `B#Q2`:
     - If `B` or `Q2` does not exist -> report `dependency-target-missing` ([Section 7](#7-cycles-and-missing-targets-d-ddq6)).
     - If `B#Q2` is an unanswered question -> follow `B#Q2`'s own `BlockedOn` list (with a visited set for cycle detection) to identify the root upstream blocker(s).
     - If `B#Q2` is a whole-document target (`fragment == ""`) -> treated as satisfied when `B`'s stage role is `ready` (`DECIDED`), `built`, or `done` and `B` has zero unanswered questions; otherwise `B` (and its first unanswered question, if any) is named as the upstream blocker.
   - **When the target `B#Q2` becomes answered or satisfied:** Under [`OQ-DDQ2`](#OQ-DDQ2) Option A (designer's decision; owner may overturn), answering `B#Q2` lifts the upstream blocker on `A#Q1` so `A#Q1` transitions from `question-blocked` (naming `B#Q2`) to `question-open` (naming `A#Q1` directly for the owner to answer). The item's hold lifts once `A#Q1` itself is answered in `A` (or compacted into `ledgerIds`/`ids`).
2. **External blockers (`kind: "external"`):**
   - External names describe human or operational prerequisites outside Vantage's index. Under [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [Principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr), an external blocker waits on **the owner alone** — never the operator, never a timer, and never a fallback.
   - Under [`OQ-DDQ3`](#OQ-DDQ3) Option A (designer's decision; owner may overturn), the hold lifts when the owner edits the saved design document (answering the question or removing the `blocked-on` condition) or explicitly drops a task's wait with `tillr item wait-question --drop <ref> --reason <why>`, keeping saved Markdown as the sole source of truth.
3. **Mixed `blockedOn` lists (like [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7)):** When a question lists both a `target` and an `external` blocker, all unsatisfied entries are reported together; satisfying only one removes that entry from the waiting line while the remaining entry continues to hold.

---

## 6. What the owner sees (`D-DDQ5`)

*Designer's decision (`D-DDQ5`); the owner may overturn this.*

Every held item's waiting line across `tillr drain why`, `tillr view waiting`, `tillr view status`, and the observatory UI (`Home.tsx`, `ItemsPasses.tsx`, `ItemDetailPane.tsx`, `QuestionsView.tsx`) names the concrete blocker and the mover who can act:

| Hold / advisory state | Reason code | `why` line shown to the owner | `mover` |
| :--- | :--- | :--- | :--- |
| Open question (own or `depends-on` fragment) | `question-open` | `waits on <doc>#<id> ("<title>")` (plus `— <reason>` when from companion plan) | `owner; answer <doc>#<id>` |
| Question blocked on upstream target | `question-blocked` | `<docA>#<qA> blocked on <docB>#<qB> ("<titleB>")` (appending `-> external: "<name>"` if `<qB>` is externally blocked) | `owner; answer <root-target>` (or satisfy external + answer) |
| Question blocked on external name | `question-blocked-external` | `<doc>#<id> blocked on external "<name>"` | `owner; satisfy "<name>" and answer <doc>#<id>` |
| Missing target document or fragment | `dependency-target-missing` | `<source-doc> references missing <target>[#<fragment>]` | `designer; fix broken reference in <source-doc>` (one `design`-seat repair turn under [`OQ-DDQ4`](#OQ-DDQ4) Option A, escalating to `owner` if intentionally deleted) |
| Question dependency cycle | `dependency-cycle` | `cycle: <A#Q1> -> <B#Q2> -> <A#Q1>` | `owner; break question dependency cycle` |
| Whole-document change (advisory, never a hold) | *(none — item stays runnable)* | `notice: dependency <dep-doc> changed at <short-sha>` | *(unchanged)* |

---

## 7. Cycles and missing targets (`D-DDQ6`)

*Designer's decision (`D-DDQ6`, [`OQ-DDQ4`](#OQ-DDQ4) Option A); the owner may overturn these.*

### 7.1 Cycles

- **Whole-document cycles (`16` mutual pairs on `7d6e9401`):** Because whole-document `depends-on` holds nothing (`R-DDQ1`), mutual whole-document edges never deadlock. Notice deduplication by `(dependent_doc, dependency_doc, new_blob)` ensures a notice delivered to `A` never triggers a ping-pong loop: a new notice is emitted only when a substantive commit lands on trunk changing a document's blob SHA.
- **Question-level cycles (`depends-on` question fragments and/or `blockedOn` target edges):** Blocker evaluation runs a bounded DFS maintaining an active path stack (`O(V + E)` over visited nodes, zero loops). When a back-edge closes a cycle (`A#Q1 -> B#Q2 -> A#Q1`), traversal stops on that branch, records `ReasonDependencyCycle` (`dependency-cycle`) with the exact cycle path, and holds every item waiting on any node in the cycle with `mover: owner; break question dependency cycle`.

### 7.2 Missing targets and missing fragments

Silent skipping hides broken dependencies and violates [Landing Principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which). Every `depends-on` and `blockedOn` `target` reference is resolved in five deterministic steps:

1. **Document presence:** Check whether `<target>` exists in the repository tree / Vantage index. If absent -> `dependency-target-missing`.
2. **Active question:** If `<fragment>` is non-empty and matches an ID in `<target>`'s `questions[]` (case-insensitive) -> evaluate as a question (holds if `state != "answered"`, else satisfied).
3. **Compacted / anchored ID:** If `<fragment>` matches `<target>`'s `ledgerIds[]` or `ids[]` (case-insensitive) -> settled ruling/question, satisfied.
4. **Markdown anchor or heading slug:** If `<fragment>` matches an HTML `id="<fragment>"` attribute or an ATX heading slug in `<target>` -> settled decision (`D-*`, `R-*`) or prose section, satisfied.
5. **Unresolved:** Otherwise -> `dependency-target-missing` naming `<source-doc>` and `<target>#<fragment>`.

Measured on `7d6e9401`, steps 1–4 resolve all `300` existing fragment dependencies (`3` in `questions[]`, `17` in `ledgerIds[]`, `6` in `ids[]`, `274` HTML anchors / heading slugs) with **zero false positives**, while catching every genuinely broken target or deleted fragment.

---

## 8. Check against landing principles

| Principle in [`landing-principles.md`](./landing-principles.md) | How this design satisfies it |
| :--- | :--- |
| **Preamble (trunk-activity polarity)** | Whole-document change detection uses one `git diff-tree` per trunk advance (`O(changed files)`), never re-walking all `207` documents per tick. [`OQ-DDQ1`](#OQ-DDQ1) Option A avoids waking `50+` dependents when [`landing-principles.md`](./landing-principles.md) changes. |
| **[§1 A refusal must be a verdict](./landing-principles.md#1-a-refusal-must-be-a-verdict)** | Missing targets and cycles produce explicit diagnostic holds (`dependency-target-missing`, `dependency-cycle`) rather than failing candidate verdicts. |
| **[§4 Every outcome is state-changing](./landing-principles.md#4-every-outcome-is-state-changing)** | Notices deduplicate on `(dependent_doc, dependency_doc, new_blob)` and `last_seen_blob` advances once; holds re-evaluate only when inputs change. |
| **[§5 Only verdicts charge](./landing-principles.md#5-only-verdicts-charge)** | Dependency holds, blocker holds, missing-target holds, and cycle holds never consume standing or attempt budgets. |
| **[§6 A budget escalates, it does not loop](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)** | DFS cycle detection terminates on first back-edge and escalates directly to the owner. |
| **[§7 A surface that hides parked work is a false report](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)** | Every held item names its exact question, upstream chain, external name, missing target, or cycle across `why`, `waiting`, `status`, and the observatory. |
| **[§8 A gate that cannot answer must say which](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)** | `dependency-target-missing`, `dependency-cycle`, `questions-unknown`, `question-open`, `question-blocked`, and `question-blocked-external` are strictly separate states; a missing target is never reported as answered or open. |
| **[§10 Supersession is a verdict, not a stall](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall)** | Answering or compacting a target question lifts the blocker on the next evaluation with no manual step. |
| **[§11 A failure is diagnosed, not waited out](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)** | Zero time limits, zero retry counts, zero expiry timers, and zero silent fallbacks. |
| **[§12 A principle cites the measurement that produced it](./landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it)** | Every count in [§1.3](#13-repository-measurements-2026-12-01-commit-7d6e9401) and [§3.1](#31-measured-fragment-prefixes-on-7d6e9401-2026-12-01) cites its exact command, result, and date (`2026-12-01`). |
| **[§13 A held state names a mover that can still act](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)** | Every hold names an actionable mover (`owner` or `designer`) with the exact act that clears it. |
| **[§16 What the operator can settle is settled inside tillr](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)** | External blockers wait on the owner (never the operator); target resolution and change notices run automatically inside `tillr-drain`. |

---

## Decision Ledger

Per [`decision-provenance-review.md` §6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), `R-DDQ1` records the owner's dated ruling verbatim, and `D-DDQ1`–`D-DDQ6` plus [`OQ-DDQ1`](#OQ-DDQ1)–[`OQ-DDQ4`](#OQ-DDQ4) (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as standard document-dependency engineering) are designer's decisions that the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-DDQ1"></a>`R-DDQ1` | **Owner ruling (2026-11-30, verbatim from request):** *"a `depends-on` entry naming a whole document holds nothing. Instead, when a design that other documents depend on changes, the designer working on each dependent document is told, and the two are left to settle it between them."* | 2026-11-30 | [§4.1](#41-owner-ruling-and-measured-graph-shape) | Built (`81e0a35e`, `f47b2a9a`) |
| <a id="OQ-DDQ1"></a>[`OQ-DDQ1`](#OQ-DDQ1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard doc-dependency engineering; owner may overturn).** Deliver whole-document dependency change notices into the brief of the next active `design` or `plan` run and record an advisory notice without waking resting or `DECIDED` designs (Option A). | 2026-12-02, designer | [§4.3](#43-notice-storage-payload-and-delivery-d-ddq3-and-oq-ddq1) | Built (`f47b2a9a`) |
| <a id="OQ-DDQ2"></a>[`OQ-DDQ2`](#OQ-DDQ2) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard blocker semantics; owner may overturn).** Answering `B#Q2` moves `A#Q1` from `question-blocked` to `question-open` for the owner's answer rather than bypassing `A#Q1` (Option A). | 2026-12-02, designer | [§5](#5-blocked-questions-target-chains-and-external-names-d-ddq4) | Built (`b4cc372c`, `56f34a57`) |
| <a id="OQ-DDQ3"></a>[`OQ-DDQ3`](#OQ-DDQ3) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — single source of truth; owner may overturn).** External blockers lift by editing the saved Markdown document (or `tillr item wait-question --drop`), keeping saved Markdown as the sole source of truth (Option A). | 2026-12-02, designer | [§5](#5-blocked-questions-target-chains-and-external-names-d-ddq4) | Built (`b4cc372c`, `56f34a57`) |
| <a id="OQ-DDQ4"></a>[`OQ-DDQ4`](#OQ-DDQ4) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard obstacle routing; owner may overturn).** When a `depends-on` or `blocked-on` target document or fragment is missing, hold on `dependency-target-missing` and route one `design`-seat repair turn (escalating to owner if intentionally deleted; Option A). | 2026-12-02, designer | [§7.2](#72-missing-targets-and-missing-fragments) | Built (`b4cc372c`) |
| <a id="D-DDQ1"></a>`D-DDQ1` | **Designer's decision; the owner may overturn this.** Replace `vantage.Blockers []string` with structured `[]Blocker` preserving `kind` (`target`, `external`, `unknown`), `target`, `fragment`, and `name`, preserve `.index.documents[].ids` as `DocumentQuestions.AnchorIDs`, and carry structured blockers across `tillr-drain`, `tillr-item`, `tillr-view`, and the observatory UI (including `QuestionsView.tsx`). | 2026-12-01 | [§2](#2-keeping-the-blocker-structure-d-ddq1) | Built (`67293339`, `2127d3a5`, `56f34a57`, `e50cef15`) |
| <a id="D-DDQ2"></a>`D-DDQ2` | **Designer's decision; the owner may overturn this.** A `depends-on` fragment of any prefix holds an item iff it matches an unanswered question in the target document's Vantage `questions[]` list; settled `D-*`, `R-*`, heading slugs, `ledgerIds[]`, and `ids[]` anchors hold nothing, and answering or compacting the target question lifts the hold. | 2026-12-01 | [§3](#3-question-fragments-of-any-prefix-d-ddq2) | Built (`67293339`, `2127d3a5`, `81e0a35e`) |
| <a id="D-DDQ3"></a>`D-DDQ3` | **Designer's decision; the owner may overturn this.** Project whole-document `depends-on` edges into `document_dependencies` during `tillr item sync`, detect substantive trunk changes via O(changed files) `git diff-tree` (filtering whitespace- and stamp-only diffs), record deduplicated notices in `document_change_notices` and `item.dependency-notice` events, and inject unacknowledged notices into dependent designer briefs without ever holding the item. | 2026-12-01 | [§4.2](#42-trunk-diff-detection-and-what-counts-as-a-change-worth-a-notice-d-ddq3), [§4.3](#43-notice-storage-payload-and-delivery-d-ddq3-and-oq-ddq1) | Built (`81e0a35e`, `f47b2a9a`) |
| <a id="D-DDQ4"></a>`D-DDQ4` | **Designer's decision; the owner may overturn this.** Resolve `blockedOn` `kind: "target"` chains transitively (with cycle detection) to expose the root upstream question or external condition, and hold `kind: "external"` blockers on the owner alone with zero time limits, retry counts, or expiry fallbacks. | 2026-12-01 | [§5](#5-blocked-questions-target-chains-and-external-names-d-ddq4) | Built (`b4cc372c`) |
| <a id="D-DDQ5"></a>`D-DDQ5` | **Designer's decision; the owner may overturn this.** Report the exact blocker (`doc#id`, upstream target chain, external condition name, missing target, or cycle path) and actionable mover across `tillr drain why`, `tillr view waiting`, `tillr view status`, and the observatory UI, showing whole-document notices as non-blocking advisories. | 2026-12-01 | [§6](#6-what-the-owner-sees-d-ddq5) | Built (`56f34a57`, `e50cef15`) |
| <a id="D-DDQ6"></a>`D-DDQ6` | **Designer's decision; the owner may overturn this.** Detect question-level cycles via bounded DFS and hold with `dependency-cycle` naming the cycle path (`mover: owner`); check document presence, `questions[]`, `ledgerIds[]`, `ids[]`, and Markdown HTML/heading anchors in order and hold unresolved references with `dependency-target-missing` instead of silently skipping them. | 2026-12-01 | [§7](#7-cycles-and-missing-targets-d-ddq6) | Built (`b4cc372c`) |
