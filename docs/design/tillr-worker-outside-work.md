---
title: "A running worker names work outside its item, and the drain files it once within an owner-set limit"
status: in-review
stage: DESIGN
updated: 2026-11-30
tags:
  - tillr
  - drain
  - item
  - run
  - request
  - intake
  - design
summary: "Gives a worker finishing its item a structured `outside_work` field on ending tools (`land`, `no_change`) and a matching `OUTSIDE-WORK:` footer block before `RESULT: done` so unrelated defects and follow-ups are named without editing unasked files or touching `.tillr/` from a lane. `tillr-drain` settles entries in one `store.WriteTx` via `item.RecordOutsideWork` and a shared `item_followups` provenance table (shared with request-amendment follow-ups), deduplicates against open items by canonical `dedup_key`, normalized title, and report digest without spending cap slots, and holds excess distinct reports as `held-at-limit` on item, run, CLI, and Observatory surfaces rather than dropping them."
next: "Rule OQ-OW1 (default outside-work limit shape and ceiling) and OQ-OW2 (initial queue placement and readiness of worker-filed items); Slices 1 through 3 can build with explicit `[outside_work]` configuration under OQ-PR8 while compiled-in defaults and unattended queue placement wait on OQ-OW1 and OQ-OW2."
depends-on:
  - ./landing-principles.md
  - ./landing-principles.md#5-only-verdicts-charge
  - ./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report
  - ./landing-principles.md#15-land-the-smallest-functional-change
  - ./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr
  - ../reference/authority-not-approval.md
  - ../reference/authority-not-approval.md#terms
  - ../reference/authority-not-approval.md#what-owner-only-is-for
  - ../reference/tillr-store-contention.md
  - ./tillr-request-amendment.md
  - ./tillr-request-amendment.md#62-deferring-a-case
  - ./tillr-request-amendment.md#72-the-left-undone-list
  - ./tillr-intake-paths.md
  - ./tillr-intake-paths.md#4-one-field-records-the-door
  - ./tillr-landing-call.md
  - ./operator-decisions-inside-tillr.md
  - ./tillr-live-drain-config.md
  - ./tillr-vocabulary.md#5-the-words
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../tillr/decision-provenance-review.md#6-how-this-stops-happening
vantage:
  status-chip: true
---

# A running worker names work outside its item, and the drain files it once within an owner-set limit

**Status:** 2026-11-30. Proposed; nothing of worker outside-work filing is built at `65fd8d131fa7` (`rg -n 'outside_work|OutsideWork|OUTSIDE-WORK|item_followups|request_followups' tools/` returns nothing on 2026-11-30; [`request.go`](../../tools/tillr-item/item/request.go) already stores `filed_by` and `dedup_key` on `request_words`, [`defect.go`](../../tools/tillr-drain/drain/defect.go) already files `OBSTACLE: tooling` defects, and [`amendment.go`](../../tools/tillr-item/item/amendment.go) registers `request_rewrite_calls`, `request_amendments`, and `request_criterion_replacements` while refusing `deferred_cases` as `deferral-not-built` pending Slice 5 of [`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md)). Every mechanism, schema, deduplication rule, limit disposition, and test contract below ([`D-OW1`](#D-OW1) through [`D-OW6`](#D-OW6) in the [Decision Ledger](#decision-ledger)) is recorded from an operator request as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). No owner ruling is claimed here; [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2) await the owner's ruling.

> **In short.** A worker that finishes its item and also spotted an unrelated defect or follow-up names it in a structured `outside_work` list on its ending call (`land` or `no_change`, or `OUTSIDE-WORK:` before `RESULT: done` on footer runs), never by calling `tillr item` from a lane. `tillr-drain` settles the list inside one `store.WriteTx` through a shared `item_followups` provenance table, deduplicates against open items without spending cap slots, and keeps reports made past the owner's limit visible as `held-at-limit` rather than dropping them or delaying the reporting candidate.

**Why it matters.** Observed in a consumer repository on 2026-11-26: without a structured worker channel, either the operating agent reads run reports and files follow-ups by hand ([`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)), or a consumer wraps `tillr item list` and `tillr item request` in a lane-side shell helper that reaches across the worker store boundary.

**The shape.** One optional `outside_work` array on run endings ([§2](#2-how-a-running-worker-names-outside-work)), one single-writer settlement step in `tillr-drain` calling `item.RecordOutsideWork` over a shared `item_followups` table ([§3](#3-who-files-it-and-how-provenance-shares-records-with-amendment-follow-ups)), and deterministic open-item deduplication plus `held-at-limit` retention under `[outside_work]` ([§4](#4-duplicate-rule-against-open-items-and-behavior-past-the-owners-limit)).

**Cost.** Optional `outside_work` fields on ending adapters and footer extraction, one `item_followups` table in `tools/tillr-item/item/` shared with [`tillr-request-amendment.md`](./tillr-request-amendment.md) Slice 5, one internal package `tools/tillr-drain/internal/outsidework/` respecting [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go), `[outside_work]` settings in [`.tillr.toml`](../../.tillr.toml), and CLI/Observatory read and promotion faces. Zero extra model runs and zero delay on the reporting candidate.

**Start at** [§3](#3-who-files-it-and-how-provenance-shares-records-with-amendment-follow-ups) for the shared `item_followups` record, then [§4](#4-duplicate-rule-against-open-items-and-behavior-past-the-owners-limit) for open-item deduplication and limit handling.

**Needs your ruling:** [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2) (plus six designer's decisions [`D-OW1`](#D-OW1) to [`D-OW6`](#D-OW6) in the [Decision Ledger](#decision-ledger), which the owner may overturn).

**Reads with:** [request amendment](./tillr-request-amendment.md) and [its companion plan](./tillr-request-amendment-plan.md) (whose deferred-case follow-ups share `item_followups` while keeping distinct closing rules), [intake paths](./tillr-intake-paths.md) (the `request` door and `intake_source`), [the landing call](./tillr-landing-call.md) (`land` and `no_change` offers), [operator decisions inside tillr](./operator-decisions-inside-tillr.md) (removing manual report-reading work), [live drain capacity](./tillr-live-drain-config.md) (runtime config overrides), [landing principles](./landing-principles.md), and [authority, not approval](../reference/authority-not-approval.md).

**Words.** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, and **whale** (**operator**) keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words) and [authority, not approval](../reference/authority-not-approval.md#terms). **Filed request**, **amendment**, **left-undone list**, **deferred case**, and **follow-up** keep their definitions in [request amendment](./tillr-request-amendment.md). Three terms are coined here:

- **Outside-work report** *(coined here)*: a structured entry attached to a finished worker run naming a defect or follow-up outside the reporting item's own scope. It is not an `OBSTACLE: tooling` report (which blocks the reporting item on a broken tool) and not a `left_undone` entry (which names an unbuilt part of the reporting item's own request).
- **Follow-up provenance link** *(coined here)*: an append-only row in `item_followups` recording which source item and run (or design amendment) originated or corroborated a follow-up report, its deduplication key, and its disposition. It is not a `blocked_by` or `after` scheduling edge in `item_edges`.
- **Held-at-limit report** *(coined here)*: a distinct outside-work report recorded in `item_followups` with `disposition = "held-at-limit"` and `target_item_id = NULL` because filing it would exceed the owner's configured outside-work limit. It is kept in the store and shown on item, run, CLI, and Observatory surfaces until promoted or dismissed; it is never dropped.

---

## 1. The 2026-11-26 Observation and What Exists Today

On 2026-11-26, a consumer repository hit a recurring gap: a worker finishing its assigned item discovered an unrelated defect or follow-up elsewhere in the tree. Standard request criterion `c1` (`requestCriteria` in [`request.go`](../../tools/tillr-item/item/request.go)) rightly forbids fixing unasked work inside the item's own commit (*"nothing the words do not ask for is changed"*), and the worker's deny-list forbids touching `.tillr/` from a lane worktree. Without a structured channel, the worker could only mention the finding in prose, leaving the operating agent to read every finished report and run `tillr item request` by hand — or tempting consumers to wrap `tillr item list` and `tillr item request` in a lane shell script that pierces the store boundary.

Several neighboring pieces already exist in the tree (`65fd8d131fa7`), and none covers a worker that *succeeded* on its own item and also found unrelated work:

| Mechanism | Where it lives | What it handles | Why it does not cover outside work |
| :--- | :--- | :--- | :--- |
| **`FileRequest` provenance and `--dedup-key`** | [`request.go`](../../tools/tillr-item/item/request.go), [`show.go`](../../tools/tillr-item/item/show.go) | Writes `request_words(item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit)` in one `store.Tx`; `findOpenByDedupKey` deduplicates `<rule_id>:<cause_key>` against open items (`isOpenState`) while letting closed items re-file | Callable by the CLI and internal Go callers, never directly by a lane worker; does not match open items whose title matches without a shared `dedup_key`, does not record multi-run origin rows, and enforces no worker flood limit |
| **`OBSTACLE: tooling` defect filing** | `fileDefectItem` in [`defect.go`](../../tools/tillr-drain/drain/defect.go) | Computes `DefectItemIDFor(command, paths)`, files or attaches one `defect-<hash>` item (`drain.fixer-attached`), and holds the reporting item behind `writeBlockedByEdge` | Requires the worker to fail its run (`RESULT: blocked`) and blocks the reporting item until the defect lands |
| **Worker `left_undone` list** | [Request amendment §7.2](./tillr-request-amendment.md#72-the-left-undone-list) (Task `s4` in [`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md), not yet built) | Carries sentences or criteria *of the worker's own request* that hit a flaw (`F1`, `F2`, `F3`, `F7`), routing the candidate to `design` before `verify` | Scoped to the current item's own words (`readings[].quote` must match `request_words` byte-for-byte), and holds the candidate for a `design` turn before verification |
| **Amendment `deferred_cases` follow-ups** | [Request amendment §6.2](./tillr-request-amendment.md#62-deferring-a-case) (Task `s5` in [`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md); [`amendment.go`](../../tools/tillr-item/item/amendment.go) currently refuses `deferred_cases` with `deferral-not-built`) | The `design` seat carves named cases out of an oversized/unbounded request and files follow-up requests in the amendment's `store.Tx`; only the owner releases one | Carves scope *out of* what was asked on the current item; holds parent rollup at `"landed; K of N deferred cases landed"` until every deferred case lands |
| **Worker `outside_work` (this design)** | Ending adapters + `tools/tillr-item/item/` + `tools/tillr-drain/internal/outsidework/` | A worker finishing its run (`land`, `no_change`, or `RESULT: done`) reports unrelated defects or follow-ups; `tillr-drain` files at most one open item per distinct report within the owner's limit | Never blocks, holds, re-routes, or delays the reporting item's candidate, verification, gate, or landing |

---

## 2. How a Running Worker Names Outside Work

*Designer's decision ([`D-OW1`](#D-OW1), from an operator request); the owner may overturn this.*

### 2.1 One structured entry shape (`OutsideWorkEntry`)

Whether a run ends through a suspending tool call or a report footer, each outside-work report decodes to the same JSON object:

```json
{
  "title": "tillr-gate runner drops stderr snippet when a check times out with zero stdout",
  "words": "Observed while reading tools/tillr-gate/runner.go: when a check hits timeout_ms with empty stdout and non-empty stderr, buildFailureSummary reads only stdoutBuf and writes an empty summary line. Preserve the last 4 KiB of stderrBuf on timeout and add a unit test in runner_test.go.",
  "cause_key": "tools/tillr-gate/runner.go:timeout-empty-stdout",
  "paths": ["tools/tillr-gate/runner.go", "tools/tillr-gate/runner_test.go"],
  "criteria": [
    "Timed-out checks with empty stdout and non-empty stderr retain the bounded stderr tail in the recorded check summary."
  ],
  "seat": "build"
}
```

Field rules and bounds:

- **`title`** (`string`, required): trimmed single-line summary, `1..200` UTF-8 bytes, containing no `\r` or `\n` and no literal `{{` placeholder (matching `normalizeRequest` in [`request.go`](../../tools/tillr-item/item/request.go)).
- **`words`** (`string`, required): self-contained problem statement and evidence (file paths, symbols, or command and observed output), `1..16384` UTF-8 bytes (`16 KiB`), non-whitespace (`IdeaHash` valid).
- **`cause_key`** (`string`, optional): compact stable identifier of the underlying fault (`1..160` ASCII graphic characters after trim, no whitespace or newlines), such as `<path>:<symptom>`. When present, `RecordOutsideWork` prefixes it with the reserved namespace `outside-work:` to form `dedup_key = "outside-work:<cause_key>"`, satisfying `FileRequest`'s `<rule_id>:<cause_key>` check without colliding with `tillr-watch` rule IDs. When omitted, `dedup_key` defaults to `"outside-work:title-" + sha256_12(normTitle(title))`.
- **`paths`** (`[]string`, optional, `0..32` entries): cleaned repository-relative paths (`filepath.ToSlash`, no leading `/`, no `..` segment) stored on `item_followups.paths_json` for inspection and search. `RequestFiling.Paths` stays `nil` because per-item path fences are retired ([`tillr-intake-paths.md` §1](./tillr-intake-paths.md#1-the-shape-every-door-ends-in)).
- **`criteria`** (`[]string`, optional, `0..4` entries, `1..500` UTF-8 bytes each, single-line, no `{{`): appended after the four standard request criteria (`MaxRequestCriteria = 8` in [`request.go`](../../tools/tillr-item/item/request.go)).
- **`seat`** (`string`, optional, `"build"` or `"design"`, default `"build"`): target seat for the filed request (`SeatExplicit = true` when `"design"` is named explicitly, selecting `RequestDefaultWorkflow["design"] = "scouted-design@v1"`). Workers cannot set `express`, `rank`, `workflow`, or `blocked_by`.
- **Array bound:** `0..16` entries per ending call (`MaxOutsideWorkPerCall = 16`), so a single malformed or runaway tool payload is bounded in memory and store size even before the owner's filing limit is checked.

### 2.2 Symmetric transport across suspending ending tools and footer harnesses

1. **Suspending ending tools (`EndingCallSuspends` — `pi`, `claude`, `native`):**
   - `land` ([`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go)) and `no_change` ([`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go)) accept an optional `outside_work?: OutsideWorkEntry[]` parameter (alongside `left_undone` on `land` when Amendment Slice 4 lands).
   - **Pre-park validation:** Before writing `landing-offer.json` in the run's durable directory (`run.DurableDir`), the adapter validates every `OutsideWorkEntry` against [§2.1](#21-one-structured-entry-shape-outsideworkentry) and checks that `normTitle(entry.title)` does not equal the current item's own normalized title. Any schema error returns a synchronous local tool error (`RefusalError` / `isError: true`) in-turn naming the offending index and field so the worker fixes the call immediately without parking or burning a gate run.
   - **Persistence in the offer record:** Validated entries are written into `landing-offer.json` under `"outside_work"` and carried on `landingOffer` (`OutsideWork []OutsideWorkEntry`) in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) (`equalOffer` includes `OutsideWork`, and `call.offered` records the exact offered payload).
2. **Non-suspending footer harnesses (`EndingFooter` — compatibility mode and read-only `scout`, `verify`, or `test-run` runs):**
   - Worker brief templates ([`brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`brief-template-non-landing.md`](../../tools/tillr-run/backends/brief-template-non-landing.md), [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md)) document an optional `OUTSIDE-WORK:` JSON array block placed above the final `RESULT: done` line:

     ```text
     OUTSIDE-WORK:
     [{"title":"...","words":"...","cause_key":"..."}]
     RESULT: done
     ```

   - [`report.go`](../../tools/tillr-run/extract/report.go) extracts `OUTSIDE-WORK:` when the terminal line is `RESULT: done`. Because a footer process has already exited when `tillr-drain` reads its output, a malformed `OUTSIDE-WORK:` block or invalid entry **never** invalidates `RESULT: done` or holds the committed candidate: `tillr-drain` appends `item.outside-work-malformed` with `(source_item_id, source_run_id, error, raw_excerpt)`, skips the malformed entry, and continues judging and landing the candidate.
3. **Excluded on `obstacle` (`RESULT: blocked`):**
   - `obstacle` ([`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)) and `RESULT: blocked` footers ([`read.go`](../../tools/tillr-drain/obstacles/read.go)) do **not** accept `outside_work`. A blocked worker has not finished its item; if a broken tool stopped it, `OBSTACLE: tooling` is the channel that files the repair and holds the item behind it. Any `OUTSIDE-WORK:` text above `RESULT: blocked` is ignored.
4. **Strict non-interference with the reporting item:**
   - Settling `outside_work` never adds a `blocked_by` or `after` edge in `item_edges`, never routes the reporting candidate to `design` before `verify`, never alters `gate.verdict`, and never delays `tools/tillr-land`.

---

## 3. Who Files It, and How Provenance Shares Records with Amendment Follow-Ups

*Designer's decisions ([`D-OW2`](#D-OW2) and [`D-OW3`](#D-OW3), from an operator request); the owner may overturn either.*

### 3.1 Single writer: `tillr-drain` files via `item.RecordOutsideWork` (`D-OW2`)

- **Workers never touch `.tillr/`.** Calling `tillr item request` or `tillr item apply` from inside a lane remains forbidden by the brief and lane shims.
- **Trigger and package boundary:** When `intakeLandingOffer` in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) records a new `call.offered` for `land` or `no_change` carrying `len(offer.OutsideWork) > 0`, or when terminal run settlement settles a `RESULT: done` footer run carrying parsed `OutsideWork` entries, `tillr-drain` invokes `outsidework.SettleRun` in a dedicated internal package `tools/tillr-drain/internal/outsidework/` (`// tillr-arch: layer=0`, bridged through `<= 10`-line wrappers in `tools/tillr-drain/drain/outsidework_bridge.go` with **zero** new fields and **zero** new mutexes on `struct Loop` so `TestArchitecture` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) stays green).
- **Zero filesystem I/O inside `WriteTx`:** Before opening `store.WriteTx`, `outsidework.SettleRun` runs `item.RequestWorkflowCheck(root, workflow)` for every distinct target seat/workflow (`"single-worker@v1"` for `"build"`, `"scouted-design@v1"` for `"design"`), honoring [`request.go`](../../tools/tillr-item/item/request.go) and [`tillr-store-contention.md`](../reference/tillr-store-contention.md).
- **Atomic transaction:** Inside one `store.WriteTx` (`BEGIN IMMEDIATE`), `item.RecordOutsideWork` processes the run's entries in index order. When filing a net-new item, it calls `item.FileRequest` in that same transaction with:
  - `FiledBy = fmt.Sprintf("worker:%s/%s", sourceItemID, sourceRunID)`
  - `By = "tillr-drain"`, `Via = "outside-work"`
  - `intake_source = "request"` (matching [`tillr-intake-paths.md` §4](./tillr-intake-paths.md#4-one-field-records-the-door) `D-IN2`, where requests filed by `triage`, an idea turn, or a follow-up share the `request` door and record their specific origin in `filed_by` and side tables)
  - `Ordinary = true` (never `express`), `BlockedBy = nil`, `AfterItems = nil`
  - Destination and initial state governed by the owner's ruling on [`OQ-OW2`](#OQ-OW2).

### 3.2 Shared `item_followups` provenance table (`D-OW3`)

Both Amendment Slice 5 (`RecordAmendment` deferring cases in [`tillr-request-amendment.md` §6.2](./tillr-request-amendment.md#62-deferring-a-case) / Task `s5` of [`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md)) and `RecordOutsideWork` create follow-up requests from an existing item and run, and both need bidirectional origin-to-follow-up links on `tillr item show`, `tillr drain why`, and Observatory. Registering one shared table `item_followups` via `store.RegisterDDL` in `tools/tillr-item/item/followups.go` avoids parallel link tables while keeping amendment-only lifecycle rules strictly gated on `origin_kind`:

```sql
CREATE TABLE IF NOT EXISTS item_followups (
    followup_link_id TEXT PRIMARY KEY,
    source_item_id   TEXT NOT NULL REFERENCES items(item_id),
    source_run_id    TEXT NOT NULL,
    origin_kind      TEXT NOT NULL, -- 'worker-outside-work' | 'amendment-deferred' | 'amendment-remaining'
    amendment_id     TEXT NOT NULL DEFAULT '',
    entry_seq        INTEGER NOT NULL DEFAULT 0,
    entry_hash       TEXT NOT NULL,
    label            TEXT NOT NULL DEFAULT '',
    title            TEXT NOT NULL,
    words            BLOB NOT NULL,
    criteria_json    TEXT NOT NULL DEFAULT '[]',
    paths_json       TEXT NOT NULL DEFAULT '[]',
    seat             TEXT NOT NULL DEFAULT 'build',
    dedup_key        TEXT NOT NULL DEFAULT '',
    disposition      TEXT NOT NULL, -- 'filed' | 'deduplicated' | 'linked-existing' | 'held-at-limit' | 'dismissed'
    target_item_id   TEXT REFERENCES items(item_id),
    limit_scope      TEXT NOT NULL DEFAULT '',
    limit_value      INTEGER NOT NULL DEFAULT 0,
    decided_by       TEXT NOT NULL DEFAULT '',
    decided_reason   TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    UNIQUE(source_run_id, origin_kind, entry_hash)
);
CREATE INDEX IF NOT EXISTS idx_item_followups_source ON item_followups(source_item_id, created_at, entry_seq);
CREATE INDEX IF NOT EXISTS idx_item_followups_target ON item_followups(target_item_id) WHERE target_item_id IS NOT NULL;
```

How the two writers share `item_followups` without conflating their invariants:

| Property | `origin_kind = 'worker-outside-work'` | `origin_kind IN ('amendment-deferred', 'amendment-remaining')` |
| :--- | :--- | :--- |
| **Writer** | `item.RecordOutsideWork` called by `tillr-drain` on worker run settlement (or `tillr item outside-work file\|dismiss`) | `item.RecordAmendment` called by `tillr-drain` on `design`-seat amendment settlement ([`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md) `s5`) |
| **Origin columns** | `source_item_id` = reporting item, `source_run_id` = reporting worker run, `amendment_id = ''` | `source_item_id` = amended request, `source_run_id` = `design_run_id`, `amendment_id` = `amendment.AmendmentID`, `label` = case label |
| **`words` stored on `request_words`** | Worker's `entry.Words` followed by `\n\n---\nReported outside work: item=<source_item_id> run=<source_run_id>` (raw `entry.Words` kept verbatim in `item_followups.words`) | Original item's `request_words` verbatim followed by the deferred case ([`tillr-request-amendment.md` §6.2](./tillr-request-amendment.md#62-deferring-a-case)) |
| **Inbound & outbound read views ([`show.go`](../../tools/tillr-item/item/show.go), Observatory)** | Shared: `followups` on `source_item_id` and `followup_origins` (many-to-one) on `target_item_id` | Shared: same `followups` and `followup_origins` readers |
| **Parent completion rollup** | **None:** unasked outside work never delays or qualifies the reporting item's `"landed"` status | `"landed; <K> of <N> deferred cases landed"` until every deferred case lands or is owner-released |
| **Closing without landing** | Ordinary item close (no `release-deferred` hold on the reporting item) | Requires `tillr item release-deferred --owner-words` (`P3`) |
| **Verifier gap routing (`item.amendment-gap`)** | Never receives verifier gaps from `source_item_id` | Receives `deferred_gaps` for deferred/unnamed cases of `source_item_id` |
| **Counted against `[outside_work]` limit** | **Yes** (`disposition = 'filed'` rows only) | **No** (`P3`, `P8`: design-seat deferrals never hit the worker flood limit) |

Whichever of Amendment Slice 5 (`s5`) or Outside-Work Slice 1 lands first registers `item_followups` DDL; the second reuses the table and read helpers unchanged.

---

## 4. Duplicate Rule Against Open Items and Behavior Past the Owner's Limit

*Designer's decisions ([`D-OW4`](#D-OW4) and [`D-OW5`](#D-OW5), from an operator request), bounded by owner open questions [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2).*

### 4.1 Duplicate rule against open items (`D-OW4`)

All duplicate checks execute inside `store.WriteTx` (`BEGIN IMMEDIATE`), serializing concurrent lane settlements at the SQLite writer lock so two workers finishing in the same tick cannot race past one another.

An existing item is **open** iff `isOpenState(d, state)` in [`request.go`](../../tools/tillr-item/item/request.go) holds (`!d.IsFinished(state) && state != d.Closed && state != "abandoned" && state != "deleted"`). Closed and landed items **never** match: if a defect was previously landed or closed and a worker observes it again on a newer base, that report represents a regression or incomplete fix and files a fresh open item.

For each `OutsideWorkEntry` on `(source_item_id, source_run_id)`:

1. **Idempotent run replay (`UNIQUE(source_run_id, origin_kind, entry_hash)`):**
   - `entry_hash` is `sha256` over `(normTitle(title), strings.TrimSpace(words), canonicalDedupKey, seat, criteria, paths)`.
   - If `(source_run_id, 'worker-outside-work', entry_hash)` already exists in `item_followups` (for example after a crash replay, or when a resumed `land` call re-sends an identical entry from an earlier offer in the same run), `RecordOutsideWork` returns that existing row (`Replayed: true`) and writes nothing.
   - If `normTitle(entry.Title)` matches `source_item_id`'s own normalized title, the entry is skipped as self-referential (refused pre-park on suspending tools).
2. **Ordered open-item match (`M1` -> `M2` -> `M3`, excluding `item_id == source_item_id`):**
   - **`M1` — Canonical `dedup_key` match:** Query open items matching `dedup_key` in `request_words.dedup_key` (`ORDER BY i.updated_at ASC, rw.item_id ASC`, matching `findOpenByDedupKey` in [`request.go`](../../tools/tillr-item/item/request.go)) or in `item_followups.dedup_key` joined to an open `target_item_id`.
   - **`M2` — Normalized open-item title match:** Normalize titles via `normTitle(s)` (trim, strip `` ` ``, ASCII-lowercase, collapse internal whitespace runs to a single space) and compare against `normTitle(i.title)` across **every** open row in `items` (`ORDER BY i.created_at ASC, i.item_id ASC`). This catches open items that have no `request_words.dedup_key` — including human-filed requests, roadmap-synced design or plan items, `defect-*` tooling items, and earlier worker-filed items (including an earlier entry in the *same* `outside_work` array!).
   - **`M3` — Trimmed report-body digest match:** Compare `sha256(strings.TrimSpace(entry.Words))` against `sha256(strings.TrimSpace(words))` of `item_followups` rows whose `target_item_id` is currently open, catching two workers that pasted the identical failing assertion or stack snippet under slightly different titles.
3. **When `M1`, `M2`, or `M3` matches an open `existingID`:**
   - `FileRequest` is **not** called; zero new rows are added to `items` or `request_words`.
   - `RecordOutsideWork` inserts an `item_followups` row with `disposition = "deduplicated"` and `target_item_id = existingID`, appends event `item.outside-work-deduplicated` (`source_item_id`, `source_run_id`, `target_item_id`, `matched_by` in `"dedup_key"` | `"open_title"` | `"words_digest"`), and consumes **zero** slots of the owner's limit.
   - Open-item deduplication runs *before* the limit check, so a second worker corroborating an already-open item still attaches its `(source_item_id, source_run_id)` provenance link even when the outside-work limit is full.
4. **Why historical closed/landed `words_hash` rows never block re-filing:**
   - `request_words.words_hash` in [`request.go`](../../tools/tillr-item/item/request.go) has a `UNIQUE` index across all items (including `closed` and `landed` ones, where `FileRequest` otherwise returns `request-closed` or the landed item's position). Appending the deterministic provenance trailer `\n\n---\nReported outside work: item=<source_item_id> run=<source_run_id>` to `RequestFiling.Words` (while storing raw `entry.Words` in `item_followups.words`) makes `words_hash` unique per originating `(source_item_id, source_run_id)` so re-filing after a closed/landed regression never collides on `request_words.words_hash`.

### 4.2 Owner-set limit and behavior at or past the limit (`D-OW5`)

1. **Configuration surface:**
   - [`.tillr.toml`](../../.tillr.toml) gains an optional `[outside_work]` table parsed in [`settings.go`](../../tools/tillr/settings/settings.go) (`OutsideWorkSettings{MaxPerRun, MaxPerRunSet, MaxOpen, MaxOpenSet}`), reloaded on trunk landings by `reloadSettingsOnLanding` in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), and overridable on a running loop in `drain_runtime_config` ([`tillr-live-drain-config.md`](./tillr-live-drain-config.md)):

     ```toml
     [outside_work]
     max_per_run = 3   # distinct outside-work items one run may file (0 holds all)
     max_open    = 10  # open worker-filed outside-work items across the store (0 holds all)
     ```

   - Negative values are rejected by `settings.Parse` at startup and settings reload. Compiled-in defaults when `[outside_work]` is unset wait on the owner's ruling in [`OQ-OW1`](#OQ-OW1).
2. **Pure state counting (no wall-clock window):**
   - Inside `store.WriteTx`, `per_run_used` is `SELECT count(*) FROM item_followups WHERE source_run_id = ? AND origin_kind = 'worker-outside-work' AND disposition = 'filed'`.
   - `open_used` is `SELECT count(DISTINCT f.target_item_id) FROM item_followups f JOIN items i ON i.item_id = f.target_item_id WHERE f.origin_kind = 'worker-outside-work' AND f.disposition = 'filed'` filtered by `isOpenState(d, i.state)`.
   - Neither count uses a clock or rolling time window: as worker-filed items land or close, `open_used` drops automatically.
3. **What happens to a report made at or past the limit (`held-at-limit`):**
   - When a non-duplicate report arrives and `per_run_used >= max_per_run` (`limit_scope = "per-run"`, `limit_value = max_per_run`) or `open_used >= max_open` (`limit_scope = "max-open"`, `limit_value = max_open`):
     1. **Kept in the store, never dropped:** `RecordOutsideWork` inserts the `item_followups` row with `disposition = "held-at-limit"`, `target_item_id = NULL`, `limit_scope`, and `limit_value`, preserving `title`, `words`, `criteria_json`, `paths_json`, `seat`, and `dedup_key` verbatim, and appends event `item.outside-work-held-at-limit`.
     2. **Reporting worker unaffected:** The reporting run's `land` / `no_change` / `RESULT: done` outcome proceeds with zero hold, refusal, or warning fault against the worker.
     3. **Shown across all status surfaces ([Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)):**
        - `tillr item show <source-item>` (`followups` field) and Observatory's item page (`ItemDetailPane.tsx`) display each `held-at-limit` entry with its `followup_link_id`, `source_run_id`, `limit_scope` (`per-run` or `max-open`), `title`, `words`, `paths`, and `criteria`.
        - `tillr item outside-work list [--held]` and Observatory (`GET /api/v1/outside-work?disposition=held-at-limit`, surfaced as a count badge on the queue header whenever `held_count > 0`) list all held reports across the store in one place so neither the operator nor the owner has to open every landed item to see what hit the cap.
        - `tillr view run <run-id>` and the drain's settlement log line summarize `"outside_work: <F> filed, <D> deduplicated, <H> held-at-limit"`.
     4. **Explicit promotion or dismissal (with sibling coalescing):**
        - `tillr item outside-work file <followup_link_id> --by <who>` promotes a `held-at-limit` (or previously `dismissed`) row inside one `store.WriteTx` (bypassing the automatic worker cap because an operator or owner explicitly authorized filing). If an open item now matches by `M1`–`M3`, the row transitions to `disposition = "deduplicated"` pointing to that open item; otherwise `FileRequest` creates one new item, sets `disposition = "filed"` and `target_item_id = newID` (`item.outside-work-promoted`), **and** updates any sibling `held-at-limit` rows in `item_followups` sharing the same `dedup_key` or `normTitle(title)` to `disposition = "deduplicated"`, `target_item_id = newID` so promoting one held report never leaves duplicate held copies behind.
        - `tillr item outside-work dismiss <followup_link_id> --by <who> --reason <text>` transitions a noisy or obsolete `held-at-limit` row to `disposition = "dismissed"` (`item.outside-work-dismissed`), keeping the full row in `item_followups` so the decision remains auditable and reversible (`tillr item outside-work file` can still promote it later).

---

## 5. Verification and Named Multi-Worker Deduplication Tests

*Designer's decision ([`D-OW6`](#D-OW6), from an operator request); the owner may overturn this.*

Two named tests pin the core multi-worker deduplication, provenance, and limit-accounting guarantees before any slice using them lands:

1. **`TestTwoWorkersReportingSameDefectProduceOneItem` (`tools/tillr-item/item/followups_test.go`):**
   - **Setup:** Initialize a store with two distinct active items (`item-alpha` on `run-alpha-1`, and `item-bravo` on `run-bravo-1`) and `[outside_work]` limits `max_per_run = 3`, `max_open = 2`.
   - **Subtests:**
     - `same_cause_key`: Worker A and Worker B supply the same `cause_key` (`"tools/tillr-gate/runner.go:timeout-empty-stdout"`) with different titles and prose.
     - `same_normalized_open_title`: Neither worker supplies `cause_key`; Worker A reports `"Fix nil verdict in `tillr-gate`"` and Worker B reports `"  fix nil verdict in tillr-gate  "` with different `words`.
     - `concurrent_write_tx`: Two goroutines invoke `store.WriteTx` -> `RecordOutsideWork` simultaneously against the same SQLite store file.
   - **Assertions in every subtest:**
     - Exactly **one** new request item `targetID` is created in `items` (`Ordinary == true`, `blocked_by` empty on `item-alpha`, `item-bravo`, and `targetID`).
     - `item_followups` contains **two** rows with `target_item_id == targetID`: one with `disposition == "filed"` and one with `disposition == "deduplicated"`.
     - `Show` (`tillr item show <targetID>`) returns `followup_origins` containing **both** `(item-alpha, run-alpha-1)` and `(item-bravo, run-bravo-1)`, and `Show` on `item-alpha` and `item-bravo` each returns `followups` naming `targetID`.
     - Open limit consumption is **`1` of `2`** (verified by having a third run `run-charlie-1` report a distinct defect and asserting `disposition == "filed"` rather than `"held-at-limit"`).
     - After `targetID` moves to `closed` or `landed`, a subsequent worker run reporting the same `cause_key` and `words` files a **new** open item (`targetID2 != targetID`) without raising `request-closed` or `request-differs`.
2. **`TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem` (`tools/tillr-drain/internal/outsidework/outsidework_test.go`):**
   - Exercises one suspending lane run (`landing-offer.json` with `outside_work`) and one footer lane run (`OUTSIDE-WORK:` above `RESULT: done`) reporting the same defect while committing valid changes on their own items; asserts both candidates advance without hold or `design` detour, exactly one open item is filed with both `(source_item_id, source_run_id)` origins attached, and re-running settlement is an idempotent no-op.
3. **Companion behavioral and architecture checks:**
   - `TestOutsideWorkPastOwnerLimitKeepsAndShowsReport` (`tools/tillr-item/item/followups_test.go`): verifies `per-run` and `max-open` (`0` and `> 0`) hold excess distinct reports as `held-at-limit` (`target_item_id = NULL`), still deduplicate reports matching already-open items even while at the limit, surface held rows on `Show` and `ListOutsideWork`, and coalesce sibling held rows on `PromoteOutsideWork`.
   - `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: verifies zero new domain `.go` files in `tools/tillr-drain/drain/`, `<= 10`-line wrappers in `outsidework_bridge.go`, and unchanged `struct Loop` field/mutex ceilings.

---

## 6. Fit with Settled Principles, Build Slices, and Alternatives

### 6.1 Check against landing principles and authority rules

| Rule / Principle | How this design conforms |
| :--- | :--- |
| **[Landing Principle 5 — Only verdicts charge](./landing-principles.md#5-only-verdicts-charge)** | Reporting outside work (including hitting `held-at-limit` or emitting a malformed footer block) never fails, refuses, or delays the reporting worker's candidate. |
| **[Landing Principle 7 — Surface parked work](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)** | `held-at-limit` reports are stored in `item_followups` and surfaced on `tillr item show`, `tillr item outside-work list --held`, `tillr view run`, and Observatory's queue header and item detail pane. |
| **[Landing Principle 16 — Settle inside tillr](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)** | Replaces both manual operator report-reading/refiling ([`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)) and lane-side shell helpers that violate the store deny-list. |
| **[Authority, not approval](../reference/authority-not-approval.md#what-owner-only-is-for)** & **[`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)** | Schema, adapter transport, deduplication, and `held-at-limit` retention are marked as designer decisions; queue flood bounds and unattended spend/placement policy are left to the owner in [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2). |

### 6.2 Build slices (overview)

Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), Slices 1 to 3 depend on no open question when explicit `[outside_work]` test/config values are supplied (`max_open = 0` safe fallback until [`OQ-OW1`](#OQ-OW1) is ruled), while Slice 4 wires the owner's ruled defaults and queue-entry policy from [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2):

1. **Slice 1 (`tools/tillr`, `tools/tillr-item`):** `[outside_work]` settings in [`settings.go`](../../tools/tillr/settings/settings.go), `item_followups` DDL and `RecordOutsideWork` / `ListOutsideWork` / `PromoteOutsideWork` / `DismissOutsideWork` in `tools/tillr-item/item/followups.go`, `tillr item show` bidirectional `followups` + `followup_origins` fields, `tillr item outside-work` CLI subcommands, and `TestTwoWorkersReportingSameDefectProduceOneItem` + `TestOutsideWorkPastOwnerLimitKeepsAndShowsReport`.
2. **Slice 2 (`tools/tillr-run`):** `outside_work` schema validation and serialization on `land` and `no_change` across `pi` ([`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts)), `claude` ([`landing.go`](../../tools/tillr-run/claude/landing.go)), and `native` ([`ending.go`](../../tools/tillr-run/native/ending.go)), `OUTSIDE-WORK:` extraction in [`report.go`](../../tools/tillr-run/extract/report.go), and brief template instructions.
3. **Slice 3 (`tools/tillr-drain`, `tools/tillr-view`):** `tools/tillr-drain/internal/outsidework/` + `drain/outsidework_bridge.go` settlement from [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) and footer finish, live settings reload in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), `TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem`, and Observatory `ItemDetailPane.tsx` + held-report queue badge.
4. **Slice 4 (waits on [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2)):** Apply the owner's ruled default `[outside_work]` limits ([`OQ-OW1`](#OQ-OW1)) and initial queue placement/readiness ([`OQ-OW2`](#OQ-OW2)), and share `item_followups` with Amendment Task `s5` ([`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md)).

### 6.3 Alternatives considered

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Let workers run a shimmed `tillr item request` from inside a lane** | Breaks the invariant that lane workers never write `.tillr/`, lets an un-settled or crashing run mutate queue state mid-turn, and contends on the store writer lock from `N` lanes. | Rejected. |
| **Overload `left_undone` ([`tillr-request-amendment.md` §7.2](./tillr-request-amendment.md#72-the-left-undone-list)) for outside work** | `left_undone` quotes the current item's own `request_words` and holds the candidate for a `design` turn before `verify`; unrelated discoveries should never delay landing the finished item. | Rejected. |
| **Drop or refuse reports once the owner's limit is reached** | Dropping loses genuine defect evidence the worker already paid tokens to find; refusing `land` punishes a good candidate for queue-wide cap state outside its control. | Rejected. |
| **Deduplicate only on explicit `--dedup-key`** | Two independent workers hitting the same bug rarely invent the exact same synthetic `cause_key` string; matching normalized open-item titles (`M2`) and report digests (`M3`) alongside `dedup_key` (`M1`) catches real two-worker collisions. | Rejected. |

---

## Open Questions

1. 💬 **OQ-OW1: What bounds should the owner's outside-work limit enforce when `[outside_work]` is not overridden in `.tillr.toml`?**

   Every net-new item filed from a worker's `outside_work` report can spend future worker, verifier, and gate runs, while reports past the limit are still saved in `item_followups` as `held-at-limit` and shown on Observatory and `tillr item outside-work list --held`. Deduplicated matches onto open items never consume a slot.

   - **A — Both a per-run cap (`max_per_run = 3`) and a store-wide open cap (`max_open = 10` open worker-filed items at once).** One runaway run can queue at most `3` items, and across the whole drain unattended workers can keep at most `10` open outside-work items in flight at a time; slots reopen automatically as those items land or close, with no clock window.
   - **B — Per-run cap only (`max_per_run = 3`, unlimited `max_open` unless configured).** Bounds a single noisy run while letting sustained discoveries across many runs enter the queue without hitting a store-wide ceiling, at the risk that `N` runs queue up to `3N` items overnight.
   - **C — Record-and-hold by default (`max_open = 0` until `.tillr.toml` sets a positive limit).** Every outside-work report is captured and shown as `held-at-limit` with zero automatic queue additions until you set `[outside_work]` in `.tillr.toml` or promote selected reports.

   <!-- vantage: question id=OQ-OW1 leaning="A (max_per_run = 3 and max_open = 10 open worker-filed items) — bounds both a single runaway run and cumulative unattended queue growth while letting ordinary discoveries drain without hand promotion." -->

   _Leaning:_ **A** (`max_per_run = 3` and `max_open = 10` open worker-filed items) — bounds both a single runaway run and cumulative unattended queue growth without any timer, while letting ordinary discoveries drain without hand promotion.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-OW2: Where in the queue should a newly filed outside-work item land, and should it run unattended at once?**

   When `RecordOutsideWork` files a net-new item within the limit, it is always `Ordinary: true` (never `express`), and `tillr-drain` must place it and set its initial state.

   - **A — Back of the ordinary queue (`in-queue`, `--to last`), ready to run after existing queued work.** Discovered defects drain unattended behind everything already ahead of them ([`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)), without jumping ahead of your roadmap order or express items.
   - **B — Routed through the cheap read-only `triage` seat before `build`.** One short `triage` pass checks that the worker's report is genuine and not already covered in meaning by another item before spending a full `build` + `verify` + `gate` cycle, adding one `triage` run per distinct filing.
   - **C — Parked on `owner` (`blocked` with `waiting_on = owner`, at the tail) until placed.** Zero unattended build spend on worker-reported work; every filed item sits visible in the queue until you place or unpark it.

   <!-- vantage: question id=OQ-OW2 leaning="A (in-queue at --to last, Ordinary: true) — placing at the back of the ordinary queue behind all ranked roadmap work avoids spending a triage run on every report while keeping owner-prioritized items strictly ahead." -->

   _Leaning:_ **A** (`in-queue` at `--to last`, `Ordinary: true`) — placing at the back of the ordinary queue behind all ranked work avoids spending an extra `triage` run on every report while keeping owner-ordered items strictly ahead.

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), zero owner rulings are claimed in this document, and every row `D-OW1` through `D-OW6` below is **the designer's decision (from an operator request), not an owner ruling**, which the owner may overturn. [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2) enter this ledger only when closed with the owner's dated words verbatim.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OW1"></a>[`D-OW1`](#D-OW1) | **Designer's decision (from an operator request); the owner may overturn this.** Workers name unrelated defects or follow-ups via an optional `outside_work` array (`OutsideWorkEntry`: `title`, `words`, optional `cause_key`, `paths`, `criteria`, `seat` in `"build"` \| `"design"`, max `16` entries) on suspending `land` and `no_change` calls (validated pre-park, persisted in `landing-offer.json` and `call.offered`) or an `OUTSIDE-WORK:` JSON block before `RESULT: done` on footer runs (where malformed blocks log `item.outside-work-malformed` without failing the candidate), never on `obstacle`, and never blocking or delaying the reporting candidate. **Rejected:** overloading `left_undone` or `OBSTACLE: tooling`. | 2026-11-30, designer, from an operator request | [§2](#2-how-a-running-worker-names-outside-work) | No |
| <a id="D-OW2"></a>[`D-OW2`](#D-OW2) | **Designer's decision (from an operator request); the owner may overturn this.** `tillr-drain` (`tools/tillr-drain/internal/outsidework/`, `// tillr-arch: layer=0`, zero new `Loop` fields/mutexes) is the sole writer for worker reports, running `RequestWorkflowCheck` before `store.WriteTx` and settling entries via `item.RecordOutsideWork` -> `item.FileRequest` (`FiledBy = "worker:<item>/<run>"`, `intake_source = "request"`, `Ordinary = true`, zero `blocked_by` edges); lane workers never call `tillr item` against `.tillr/`. **Rejected:** lane-side shell helpers or shimmed store writes from workers. | 2026-11-30, designer, from an operator request | [§3.1](#31-single-writer-tillr-drain-files-via-itemrecordoutsidework-d-ow2) | No |
| <a id="D-OW3"></a>[`D-OW3`](#D-OW3) | **Designer's decision (from an operator request); the owner may overturn this.** Register one shared `item_followups` provenance table in `tools/tillr-item/item/` (`followups.go`) used by both `RecordOutsideWork` (`origin_kind = 'worker-outside-work'`) and `RecordAmendment` ([`tillr-request-amendment.md` §6.2](./tillr-request-amendment.md#62-deferring-a-case), `origin_kind IN ('amendment-deferred', 'amendment-remaining')`), projecting outbound `followups` and many-to-one inbound `followup_origins` on `tillr item show` and Observatory while keeping `release-deferred`, `"K of N deferred cases landed"`, and `item.amendment-gap` strictly scoped to amendment rows. **Rejected:** separate duplicate link tables or applying owner-release holds to unasked outside work. | 2026-11-30, designer, from an operator request | [§3.2](#32-shared-item_followups-provenance-table-d-ow3) | No |
| <a id="D-OW4"></a>[`D-OW4`](#D-OW4) | **Designer's decision (from an operator request); the owner may overturn this.** Inside `BEGIN IMMEDIATE` `store.WriteTx`, deduplicate idempotently per `(source_run_id, origin_kind, entry_hash)` and against open items (`isOpenState`, excluding closed/landed items and `source_item_id`) by `M1` canonical `dedup_key` (`outside-work:<cause_key>`), `M2` normalized open-item title across all open `items`, and `M3` trimmed `words` digest across open `item_followups`, recording matches as `disposition = "deduplicated"` linked to `existingID` at zero limit cost and appending a provenance trailer on `RequestFiling.Words` so regressions after closed/landed items never collide on `request_words.words_hash`. **Rejected:** `dedup_key`-only matching or matching closed items. | 2026-11-30, designer, from an operator request | [§4.1](#41-duplicate-rule-against-open-items-d-ow4) | No |
| <a id="D-OW5"></a>[`D-OW5`](#D-OW5) | **Designer's decision (from an operator request); the owner may overturn this.** Configure `[outside_work]` (`max_per_run`, `max_open`) in `.tillr.toml` with landing reload and `drain_runtime_config` override, counting only `disposition = 'filed'` rows (`per_run_used` and open worker-filed `open_used` with no clock window); keep non-duplicate reports at or past the limit in `item_followups` as `disposition = "held-at-limit"` (`target_item_id = NULL`), surface them on `tillr item show`, `tillr item outside-work list --held`, `tillr view run`, and Observatory, and provide `tillr item outside-work file` (coalescing sibling held duplicates) and reversible `dismiss`. **Rejected:** dropping excess reports or failing `land` at the limit. | 2026-11-30, designer, from an operator request | [§4.2](#42-owner-set-limit-and-behavior-at-or-past-the-limit-d-ow5) | No |
| <a id="D-OW6"></a>[`D-OW6`](#D-OW6) | **Designer's decision (from an operator request); the owner may overturn this.** Pin two-worker deduplication, dual-origin provenance on `tillr item show`, single-slot cap accounting, and post-close regression re-filing in `TestTwoWorkersReportingSameDefectProduceOneItem` (`tools/tillr-item/item/followups_test.go`) and `TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem` (`tools/tillr-drain/internal/outsidework/outsidework_test.go`), alongside `TestOutsideWorkPastOwnerLimitKeepsAndShowsReport` and `TestArchitecture`. | 2026-11-30, designer, from an operator request | [§5](#5-verification-and-named-multi-worker-deduplication-tests) | No |
