---
title: "Lane workers surface broken work with two choices: surface-and-continue or surface-and-block-self"
status: accepted
stage: DECIDED
updated: 2026-12-02
tags:
  - tillr
  - drain
  - item
  - run
  - request
  - intake
  - design
summary: "Gives lane workers a first-class, repo- and language-agnostic out mid-run and at run end with two choices: surface-and-continue (capture uncapped outside-work reports in `item_followups` and batch them to a `SeatTriage` agent after the originating item finishes to deduplicate and file into the triage queue) and surface-and-block-self (file or attach immediately to a deduplicated open prerequisite item with no numeric cap, preserve partial progress as a saved snapshot, park cleanly as `blocked_by` that item without charging a fault, and auto-resume from a clean checkout of updated main pointing to `saved_ref` once it lands). `tillr-drain` settles every report in one `store.WriteTx` via `item.RecordOutsideWork` and `item_followups` (kept separate from `request_amendment_deferrals`), prevents transitive cycles and unbounded chains, and surfaces every relationship on `tillr drain why`, `tillr item show`, `tillr view run`, and Observatory."
next: "Build Task ow4 of the companion plan (retire numeric filing caps, add post-completion batched SeatTriage routing for mode=continue into the triage queue, and name saved_ref in resumed-run {{FACTS}}); Tasks ow1 through ow3 are built at 962a297eb8d4."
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
  - ./tillr-ended-item-saves.md
  - ./tillr-idea-pipeline.md#OQ-IP5
  - ./operator-decisions-inside-tillr.md
  - ./tillr-live-drain-config.md
  - ./tillr-vocabulary.md#5-the-words
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../tillr/decision-provenance-review.md#6-how-this-stops-happening
vantage:
  status-chip: true
---

# Lane workers surface broken work with two choices: surface-and-continue or surface-and-block-self

**Status:** 2026-12-02. Verified at `962a297eb8d4`. Slices 1 to 3 of the [companion build plan](./tillr-worker-outside-work-plan.md) are built (`ow1` in `d8140c14`: `[outside_work]` settings, `item_followups` provenance table, `RecordOutsideWork` / `ListOutsideWork` / `PromoteOutsideWork` / `DismissOutsideWork`, and `tillr item outside-work` CLI; `ow2` in `b97001ff`: mid-run `surface_work`, run-end `outside_work`, `OUTSIDE-WORK:` / `SURFACE-BLOCK:` extraction, and brief templates; `ow3` in `c01b6a26`: `tools/tillr-drain/internal/outsidework/` settlement, cycle/depth guards, `saveEndedItemWork` snapshot recording, `surfacedBlockerHeldWait` auto-resume, `why`/`show` projections, and Observatory surfacing). Slice 4 (`ow4` — retiring the provisional numeric caps in favor of uncapped reporting with post-completion batched `SeatTriage` routing into the triage queue per [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2), removing cap blocking on `mode = "block"` per [`OQ-OW3`](#OQ-OW3), and naming `saved_ref` in resumed-run `{{FACTS}}` per [`OQ-OW4`](#OQ-OW4)) is settled and ready to build. On 2026-12-01 the owner directed the two-choice requirement quoted verbatim in [§1](#1-why-workers-need-a-two-choice-out-and-what-exists-today) and ruled [`OQ-OW1`](#OQ-OW1) through [`OQ-OW4`](#OQ-OW4) in the [Decision Ledger](#decision-ledger) below; every mechanism row [`D-OW1`](#D-OW1) through [`D-OW8`](#D-OW8) is recorded as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

> **In short.** A lane worker that discovers broken work outside its item has an immediate, repo- and language-agnostic out — mid-run via `surface_work` or at run end — with two explicit choices: **surface-and-continue** (capture uncapped outside-work reports and batch them to a triage agent after the originating item finishes to deduplicate and file into the triage queue) or **surface-and-block-self** (file or attach immediately to a deduplicated open prerequisite item, preserve partial progress, park cleanly as `blocked_by` that item without charging a fault, and auto-resume from a clean checkout pointing to the saved snapshot once it lands). `tillr-drain` settles every call atomically in one `store.WriteTx` through an `item_followups` provenance table, enforces transitive cycle and chain-depth bounds, and projects every surfaced item, pending triage batch, and self-blocked relationship directly onto `tillr drain why`, `tillr item show`, `tillr view run`, and Observatory.

**Why it matters.** Without a clean worker-side out, a lane that hits a broken prerequisite or out-of-scope defect is forced either to edit unasked files (violating scope), pierce `.tillr/` from a lane, or hammer against a failing wall out of sight until its run burns out.

**The shape.** One suspending `surface_work` tool (mid-run) plus `outside_work` on `land`/`no_change` and `OUTSIDE-WORK:`/`SURFACE-BLOCK:` footers ([§2](#2-how-a-running-worker-surfaces-outside-work)), one single-writer settlement path in `tillr-drain` over an `item_followups` provenance table kept separate from `request_amendment_deferrals` with cycle-safe `blocked_by` + `refs/tillr/ended/<run>` preservation and clean-checkout `saved_ref` resume ([§3](#3-who-files-it-provenance-and-self-block-lifecycle)), and deterministic open-item deduplication, post-completion batched `SeatTriage` routing into the triage queue, and full status-surface visibility ([§4](#4-deduplication-against-open-items-batched-triage-and-visibility-across-surfaces)).

**Cost.** One suspending tool (`surface_work`) and optional `outside_work` fields across `pi`, `claude`, `native`, and footer extraction, one `item_followups` table in `tools/tillr-item/item/` (leaving existing `request_amendment_deferrals` untouched), one internal package `tools/tillr-drain/internal/outsidework/` respecting [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go), `[outside_work]` settings in [`.tillr.toml`](../../.tillr.toml), release recognition in [`trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go), one cheap `SeatTriage` batch run per finished item that left un-deduplicated `mode = "continue"` reports, and CLI/Observatory read and promotion faces. Zero extra model runs on items that report no un-deduplicated outside work.

**Start at** [§2](#2-how-a-running-worker-surfaces-outside-work) for the two-choice worker contract, then [§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7) for cycle-safe self-blocking and auto-resume, and [§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5) for uncapped post-completion triage batching.

**Needs your ruling:** None (every open question [`OQ-OW1`](#OQ-OW1) through [`OQ-OW4`](#OQ-OW4) is settled in the [Decision Ledger](#decision-ledger); [`D-OW1`](#D-OW1) through [`D-OW8`](#D-OW8) are designer's decisions, which the owner may overturn).

**Reads with:** [companion build plan](./tillr-worker-outside-work-plan.md) (build tasks `ow1`–`ow3` built at `962a297eb8d4`; `ow4` ready to build), [request amendment](./tillr-request-amendment.md) and [its companion plan](./tillr-request-amendment-plan.md) (whose built `request_amendment_deferrals` and `request_left_undone` tables stay separate from `item_followups`), [ended-item saves](./tillr-ended-item-saves.md) (`refs/tillr/ended/<run>` partial-progress snapshots), [alert triage seat](./tillr-alert-triage-seat.md) (`SeatTriage` read-only triage dispatch outside build lanes), [intake paths](./tillr-intake-paths.md) (the `request` door and `intake_source`), [the landing call](./tillr-landing-call.md) (`land`, `no_change`, and suspending `call.offered` / `call.answered` transport), [idea pipeline](./tillr-idea-pipeline.md) ([`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) on closed blockers), [operator decisions inside tillr](./operator-decisions-inside-tillr.md), [live drain capacity](./tillr-live-drain-config.md), [landing principles](./landing-principles.md), and [authority, not approval](../reference/authority-not-approval.md).

**Words.** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, and **whale** (**operator**) keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words) and [authority, not approval](../reference/authority-not-approval.md#terms). **Filed request**, **amendment**, **left-undone list**, **deferred case**, and **follow-up** keep their definitions in [request amendment](./tillr-request-amendment.md). Four terms are coined here:

- **Outside-work report** *(coined here)*: a structured entry emitted by a lane worker (mid-run or at run end) naming a broken prerequisite, defect, or follow-up outside the reporting item's own scope. It is not a `left_undone` entry (which names an unbuilt part of the reporting item's own request) and not an `OBSTACLE: tooling` report (which is restricted to a broken harness or tool binary).
- **Self-block** *(coined here)*: a worker choosing `mode = "block"` (`surface-and-block-self`), asking `tillr-drain` to file or attach to a deduplicated open prerequisite item, record `blocked_by` + `waiting_on = "item:<target_id>"`, snapshot any partial work, and park the current item cleanly until that prerequisite lands. It is not a run failure or fault.
- **Follow-up provenance link** *(coined here)*: an append-only row in `item_followups` recording which source item and worker run originated or corroborated an outside-work report, its mode (`continue` or `block`), its deduplication key, and its disposition. By itself it is provenance, not a scheduling edge; only `mode = "block"` also writes a `blocked_by` row in `item_edges`.
- **Pending-triage report** *(coined here)*: a distinct `mode = "continue"` outside-work report recorded in `item_followups` with `disposition = "pending-triage"` and `target_item_id = NULL`, awaiting batched `SeatTriage` deduplication and filing after its originating item finishes (or direct operator promotion/dismissal via `tillr item outside-work file|dismiss`). Any legacy `disposition = "held-at-limit"` rows from pre-`ow4` stores are treated alongside `pending-triage` on inspection and promotion surfaces.

---

## 1. Why Workers Need a Two-Choice Out, and What Exists Today

Two field observations motivate this unified design:

1. **2026-11-26 (surface-and-continue gap):** A worker finishing its assigned item discovered an unrelated defect elsewhere in the tree. Standard request criterion `c1` (`requestCriteria` in [`request.go`](../../tools/tillr-item/item/request.go)) rightly forbids editing unasked files inside the item's commit (*"nothing the words do not ask for is changed"*), and the lane deny-list forbids touching `.tillr/`. Without a structured channel, the worker could only mention the finding in prose, forcing the operating agent to read every run report and run `tillr item request` by hand — or tempting consumers to wrap `tillr item` in a lane-side shell helper that pierces the store boundary.
2. **2026-12-01 (owner direction — two choices and an immediate out):**

   > "did we file somethign to let lanes surface things tha tneed work? they should have twp choices, curface and continue, or surface and block themselves on the item. we have too many situations where lanes have no 'out' when they see things that are broken and they are just then forced to hammer their head against a wall, with their hammering hidden from sight"
   > — Owner direction, 2026-12-01

   When a lane discovers a broken prerequisite or out-of-scope defect *while working*, waiting until run end (`land` / `no_change`) is useless: the worker cannot finish its item while the prerequisite is broken, and `OBSTACLE: tooling` covers only a defective harness or tool binary. With no explicit `surface-and-block-self` out, the worker keeps retrying in a loop invisible to the operator and the board.

Several neighboring mechanisms exist in the tree (`875ca24d0313`), and none provides a general, language-agnostic two-choice worker out:

| Mechanism | Where it lives | What it handles | Why it does not cover worker surfacing |
| :--- | :--- | :--- | :--- |
| **`FileRequest` provenance and `--dedup-key`** | [`request.go`](../../tools/tillr-item/item/request.go), [`show.go`](../../tools/tillr-item/item/show.go) | Writes `request_words(item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit)` in one `store.Tx`; `findOpenByDedupKey` deduplicates `<rule_id>:<cause_key>` against open items (`isOpenState`) | Callable by CLI and internal Go callers, never directly by a lane worker; does not match open titles without a shared `dedup_key`, does not record multi-run origins, and enforces no worker flood limit |
| **`OBSTACLE: tooling` defect filing** | `fileDefectItem` and `holdBehindDefect` in [`defect.go`](../../tools/tillr-drain/drain/defect.go) | Computes `DefectItemIDFor(command, paths)`, files or attaches one `defect-<hash>` item, and holds the reporting item via `writeBlockedByEdge` | Scoped only to a broken command/tool binary (`COMMAND` + `PATHS`), requires `RESULT: blocked`, cannot be used for `surface-and-continue`, and `writeBlockedByEdge` checks only a direct 2-node reverse edge rather than full transitive cycles |
| **Worker `left_undone` list** | [Request amendment §7.2](./tillr-request-amendment.md#72-the-left-undone-list); [`amendment_left_undone.go`](../../tools/tillr-item/item/amendment_left_undone.go), [`left_undone.go`](../../tools/tillr-drain/internal/amendment/left_undone.go) | Carries sentences or criteria *of the worker's own request* that hit a flaw (`F1`, `F2`, `F3`, `F7`), routing the candidate to `design` before `verify` | Scoped to the current item's own words (`readings[].quote` must match `request_words` byte-for-byte), and holds the candidate for a `design` turn |
| **Amendment `deferred_cases` follow-ups** | [Request amendment §6.2](./tillr-request-amendment.md#62-deferring-a-case); [`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) (`request_amendment_deferrals`) | The `design` seat carves named cases out of an oversized request and files follow-up requests in the amendment's `store.Tx` | Carves scope *out of* the current item; holds parent rollup at `"landed; K of N deferred cases landed"` until every deferred case lands |
| **Worker surfacing (this design)** | `surface_work` tool + ending adapters + `tools/tillr-item/item/` + `tools/tillr-drain/internal/outsidework/` | Works **mid-run** and **at run end** with two explicit choices: `surface-and-continue` (`mode = "continue"`) and `surface-and-block-self` (`mode = "block"`) | Repo- and language-agnostic; deduplicates across concurrent lanes, prevents cycles/infinite chains, preserves partial progress, and never charges a worker fault |

---

## 2. How a Running Worker Surfaces Outside Work

*Designer's decision ([`D-OW1`](#D-OW1), implementing the owner's 2026-12-01 direction); the owner may overturn this.*

### 2.1 One structured entry shape (`OutsideWorkEntry`)

The contract is completely repository- and language-agnostic: it names no language, test runner, or repository layout. Whether invoked mid-run via `surface_work`, attached to `land` / `no_change`, or emitted in a footer block, every surfaced report decodes to the same `OutsideWorkEntry` JSON object:

```json
{
  "title": "Configuration parser drops trailing comments on multi-line blocks",
  "words": "Observed while integrating the settings loader: parsing a multi-line block with a trailing inline comment in src/config/parser.ext fails with an unexpected-EOF error instead of returning the parsed value. Reproduce with the parser unit test on a multi-line block ending in a comment, fix the lexer state transition, and add a regression test.",
  "cause_key": "src/config/parser.ext:multiline-trailing-comment-eof",
  "paths": ["src/config/parser.ext", "tests/config/parser_test.ext"],
  "criteria": [
    "Multi-line blocks ending with an inline comment parse without unexpected-EOF errors and are covered by a regression test."
  ],
  "seat": "build"
}
```

Field rules and bounds:

- **`title`** (`string`, required): trimmed single-line summary, `1..200` UTF-8 bytes, containing no `\r` or `\n` and no literal `{{` placeholder (matching `normalizeRequest` in [`request.go`](../../tools/tillr-item/item/request.go)).
- **`words`** (`string`, required): self-contained problem statement and concrete evidence (file paths, symbols, or command and observed output), `1..16384` UTF-8 bytes (`16 KiB`), non-whitespace (`IdeaHash` valid).
- **`cause_key`** (`string`, optional): compact stable identifier of the underlying fault (`1..160` ASCII graphic characters after trim, no whitespace or newlines), such as `<path>:<symptom>`. When present, `RecordOutsideWork` prefixes it with the reserved namespace `outside-work:` to form `dedup_key = "outside-work:<cause_key>"`, satisfying `FileRequest`'s `<rule_id>:<cause_key>` check without colliding with `tillr-watch` rule IDs. When omitted, `dedup_key` defaults to `"outside-work:title-" + sha256_12(normTitle(title))`.
- **`paths`** (`[]string`, optional, `0..32` entries): cleaned repository-relative paths (`filepath.ToSlash`, no leading `/`, no `..` segment) stored on `item_followups.paths_json` for inspection and search. `RequestFiling.Paths` stays `nil` because per-item path fences are retired ([`tillr-intake-paths.md` §1](./tillr-intake-paths.md#1-the-shape-every-door-ends-in)).
- **`criteria`** (`[]string`, optional, `0..4` entries, `1..500` UTF-8 bytes each, single-line, no `{{`): appended after the four standard request criteria (`MaxRequestCriteria = 8` in [`request.go`](../../tools/tillr-item/item/request.go)).
- **`seat`** (`string`, optional, `"build"` or `"design"`, default `"build"`): target seat for the filed request (`SeatExplicit = true` when `"design"` is named explicitly, selecting `RequestDefaultWorkflow["design"] = "scouted-design@v1"`). Workers cannot set `express`, `rank`, `workflow`, or arbitrary `blocked_by` targets.
- **Additional fields on `surface_work` and `SURFACE-BLOCK:`:**
  - **`mode`** (`string`, required on `surface_work`): `"continue"` (`surface-and-continue`) or `"block"` (`surface-and-block-self`).
  - **`block_reason`** (`string`, optional, `1..200` UTF-8 bytes, single-line; used only when `mode == "block"`): explains why the current item cannot proceed until the surfaced prerequisite lands. Defaults to `title` when omitted.
- **Per-call wire bound:** `0..16` entries per `land` / `no_change` / `OUTSIDE-WORK:` payload (`MaxOutsideWorkPerCall = 16`). Mid-run `surface_work` submits one entry per call (so each call yields one unambiguous `disposition` and `followup_link_id` / `target_item_id`). Per [`OQ-OW1`](#OQ-OW1), there is **no per-run or queue-wide numeric filing cap**: workers may call `surface_work` as many times as needed during a run, and non-blocking reports are batched for post-completion triage ([§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5)).

### 2.2 Symmetric transport across suspending ending tools and footer harnesses

Workers have both choices **mid-run** (so a lane never has to keep hammering after hitting a broken prerequisite) and **at run end**:

1. **Mid-run suspending tool (`surface_work` on `EndingCallSuspends` — `pi`, `claude`, `native`):**
   - Registered beside `land`, `no_change`, and `obstacle` in the `pi`, `claude`, and `native` run adapters, reusing the exact suspending-call transport (`landing-offer.json` / `landing-answer.json`, `call.offered` / `call.answered` / `call.delivered` in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) with `tool: "surface_work"`.
   - **Pre-park validation:** Before writing `landing-offer.json` in `run.DurableDir`, the adapter validates `mode`, every `OutsideWorkEntry` field ([§2.1](#21-one-structured-entry-shape-outsideworkentry)), and that `normTitle(title)` does not equal the current item's own normalized title. Any schema error returns an immediate local tool error (`RefusalError` / `isError: true`) in-turn without parking or touching the drain.
   - **When `mode == "continue"` (mid-run `surface-and-continue`):**
     - `tillr-drain` detects `call.offered` with `tool: "surface_work"` and `mode: "continue"`, settles the entry via `outsidework.SettleContinue` (`item.RecordOutsideWork` inside one `store.WriteTx`), and immediately writes `landing-answer.json` (`call.answered`) with:

       ```json
       {
         "call_id": "...",
         "kind": "surfaced",
         "mode": "continue",
         "disposition": "pending-triage",
         "target_item_id": "",
         "followup_link_id": "fup-...",
         "matched_by": ""
       }
       ```

       (When `M1`–`M3` matches an already-open item, `disposition` is `"deduplicated"`, `target_item_id` names that open item, and `matched_by` names the matching rule.)
     - The drain resumes the same worker session in-turn with that tool result. Zero candidate intake, zero gate run, and zero fault/attempt charge occur; the worker sees the exact `followup_link_id` (or deduplicated `target_item_id`) and keeps working on its own item. Un-deduplicated `mode = "continue"` reports wait in `item_followups` (`disposition = "pending-triage"`) until `source_item_id` finishes, then route in one batch to `SeatTriage` ([§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5)).
   - **When `mode == "block"` (mid-run `surface-and-block-self`):**
     - `tillr-drain` settles the entry and runs the cycle + chain-depth checks ([§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7)) inside one `store.WriteTx`.
     - If the block is **refused** (would create a cycle or exceed `max_block_chain_depth`), `tillr-drain` appends `item.outside-work-block-refused` and returns `landing-answer.json` with `kind: "refused"` naming the cycle path or chain-depth ceiling so the worker resumes in-turn and can either call `surface_work(mode="continue")`, report an `obstacle`, or keep working.
     - If the block is **accepted**, `tillr-drain` wires `blocked_by` + `waiting_on`, preserves any partial lane progress ([§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7)), records `call.closed` with terminal outcome `parked-on-blocker` (zero failure or fault charged), and releases the lane cleanly so the drain can dispatch the prerequisite immediately.
2. **Run-end `surface-and-continue` on `land` and `no_change` (`EndingCallSuspends`):**
   - `land` ([`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go)) and `no_change` ([`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go)) accept an optional `outside_work?: OutsideWorkEntry[]` parameter (alongside the existing `left_undone` parameter on `land`).
   - Validated pre-park against [§2.1](#21-one-structured-entry-shape-outsideworkentry), persisted in `landing-offer.json` (`landingOffer.OutsideWork`, included in `equalOffer` and `call.offered`), and settled with `mode = "continue"` without blocking or delaying the candidate.
3. **Non-suspending footer harnesses (`EndingFooter` — compatibility mode and read-only `scout`, `verify`, or `test-run` runs):**
   - Worker brief templates ([`brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`brief-template-non-landing.md`](../../tools/tillr-run/backends/brief-template-non-landing.md), [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md)) document two optional footer blocks:
     - **`OUTSIDE-WORK:`** (JSON array, `mode = "continue"`) placed above `RESULT: done`:

       ```text
       OUTSIDE-WORK:
       [{"title":"...","words":"...","cause_key":"..."}]
       RESULT: done
       ```

       A malformed `OUTSIDE-WORK:` block never invalidates `RESULT: done` or holds the candidate: `tillr-drain` appends `item.outside-work-malformed` with `(source_item_id, source_run_id, error, raw_excerpt)`, skips the malformed entry, and continues judging and landing the candidate.
     - **`SURFACE-BLOCK:`** (single JSON object with `OutsideWorkEntry` + optional `block_reason`, `mode = "block"`) placed above `RESULT: blocked` (with no `OBSTACLE:` header):

       ```text
       SURFACE-BLOCK:
       {"title":"...","words":"...","cause_key":"...","block_reason":"..."}
       RESULT: blocked
       ```

       [`report.go`](../../tools/tillr-run/extract/report.go) extracts `SURFACE-BLOCK:` when the terminal line is `RESULT: blocked` and routes it to the same `outsidework.SettleSurfaceBlock` path as `surface_work(mode="block")`. Because the process has already exited, a malformed `SURFACE-BLOCK:` block (or a cycle/depth refusal on a footer run) records `item.outside-work-malformed` or `item.outside-work-block-refused` and falls back to normal missing-obstacle handling rather than silently dropping the report.
4. **Excluded on `obstacle`:**
   - `obstacle` ([`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)) and `OBSTACLE:` footers ([`read.go`](../../tools/tillr-drain/obstacles/read.go)) do **not** accept `outside_work`. If a broken tool stopped the worker, `OBSTACLE: tooling` files the tool repair; if a broken prerequisite in the codebase stopped the worker, `surface_work(mode="block")` / `SURFACE-BLOCK:` is the channel. Any `OUTSIDE-WORK:` text above `OBSTACLE:` + `RESULT: blocked` is ignored.
5. **Strict non-interference and zero fault penalty:**
   - `surface-and-continue` never adds a `blocked_by` or `after` edge, never routes the candidate to `design`, never alters `gate.verdict`, and never delays `tools/tillr-land`.
   - `surface-and-block-self` never increments failure/fault counters or records a refusal against the reporting worker ([Landing Principle 5](./landing-principles.md#5-only-verdicts-charge)).

---

## 3. Who Files It, Provenance, and Self-Block Lifecycle

*Designer's decisions ([`D-OW2`](#D-OW2), [`D-OW3`](#D-OW3), and [`D-OW7`](#D-OW7)); the owner may overturn any of them.*

### 3.1 Single writer: `tillr-drain` files via `item.RecordOutsideWork` (`D-OW2`)

- **Workers never touch `.tillr/`.** Calling `tillr item request`, `tillr item dep`, or `tillr item apply` from inside a lane remains forbidden by the brief and lane shims.
- **Trigger and package boundary:** `tillr-drain` invokes `tools/tillr-drain/internal/outsidework/` (`// tillr-arch: layer=0`, bridged through `<= 10`-line wrappers in `tools/tillr-drain/drain/outsidework_bridge.go` with **zero** new fields and **zero** new mutexes on `struct Loop` so `TestArchitecture` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) stays green) on three triggers:
  1. `intakeLandingOffer` in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) observes `call.offered` with `tool == "surface_work"` (mid-run `continue` or `block`).
  2. `intakeLandingOffer` observes `call.offered` for `land` or `no_change` carrying `len(offer.OutsideWork) > 0`.
  3. Terminal footer run settlement observes `OUTSIDE-WORK:` (on `RESULT: done`) or `SURFACE-BLOCK:` (on `RESULT: blocked`).
- **Zero filesystem I/O inside `WriteTx`:** Before opening `store.WriteTx`, `outsidework` runs `item.RequestWorkflowCheck(root, workflow)` for every distinct target seat/workflow (`"single-worker@v1"` for `"build"`, `"scouted-design@v1"` for `"design"`), honoring [`request.go`](../../tools/tillr-item/item/request.go) and [`tillr-store-contention.md`](../reference/tillr-store-contention.md).
- **Atomic transaction:** Inside one `store.WriteTx` (`BEGIN IMMEDIATE`), `item.RecordOutsideWork` processes entries in index order:
  - For **`mode = "continue"`** ([`OQ-OW1`](#OQ-OW1), [`OQ-OW2`](#OQ-OW2)): runs idempotent replay, self-title skip, and `M1`–`M3` open-item deduplication. Matches record `disposition = "deduplicated"` pointing to the existing open item; non-duplicates record `disposition = "pending-triage"` (`target_item_id = NULL`) and emit `item.outside-work-queued-for-triage` without calling `item.FileRequest` yet. Once `source_item_id` finishes, `tillr-drain` dispatches one `SeatTriage` batch run to deduplicate and file the appropriate items into the triage queue ([§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5)).
  - For **`mode = "block"`** ([`OQ-OW3`](#OQ-OW3)) and when `SeatTriage` or `tillr item outside-work file` files a net-new item: calls `item.FileRequest` in that same transaction with:
    - `FiledBy = fmt.Sprintf("worker:%s/%s", sourceItemID, sourceRunID)`
    - `By = "tillr-drain"` (or the triage/operator actor on explicit promotion), `Via = "outside-work"`
    - `intake_source = "request"` (matching [`tillr-intake-paths.md` §4](./tillr-intake-paths.md#4-one-field-records-the-door) `D-IN2`)
    - `Ordinary = true` (never `express` on the stored item; `promoteBlockers` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) grants temporary express standing while an express item waits on it), `BlockedBy = nil`, `AfterItems = nil`
    - Initial state: `in-queue` for immediate `mode = "block"` prerequisites (so `promoteBlockers` dispatches them ahead of the parked waiter immediately), or triage-prioritized placement (`in-queue` at the triage/whale-chosen rank, or `not-started` when parked for whale prioritization) for `mode = "continue"` items settled by `SeatTriage` ([§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5)).

### 3.2 `item_followups` provenance table and separation from amendment deferrals (`D-OW3`)

Request amendment Slice 5 ([`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), landed in `5a40e136`) already owns amendment-deferred follow-ups in `request_amendment_deferrals`, `request_amendment_gaps`, and `request_deferred_releases`, with its own closing rollup (`"landed; K of N deferred cases landed"`) and owner-only release rules (`P3`). Worker outside-work surfacing registers one dedicated provenance table `item_followups` via `store.RegisterDDL` in `tools/tillr-item/item/followups.go` without migrating or disturbing `request_amendment_deferrals`:

```sql
CREATE TABLE IF NOT EXISTS item_followups (
    followup_link_id TEXT PRIMARY KEY,
    source_item_id   TEXT NOT NULL REFERENCES items(item_id),
    source_run_id    TEXT NOT NULL,
    origin_kind      TEXT NOT NULL DEFAULT 'worker-outside-work',
    mode             TEXT NOT NULL DEFAULT 'continue', -- 'continue' | 'block'
    block_reason     TEXT NOT NULL DEFAULT '',
    saved_ref        TEXT NOT NULL DEFAULT '',
    entry_seq        INTEGER NOT NULL DEFAULT 0,
    entry_hash       TEXT NOT NULL,
    title            TEXT NOT NULL,
    words            BLOB NOT NULL,
    criteria_json    TEXT NOT NULL DEFAULT '[]',
    paths_json       TEXT NOT NULL DEFAULT '[]',
    seat             TEXT NOT NULL DEFAULT 'build',
    dedup_key        TEXT NOT NULL DEFAULT '',
    disposition      TEXT NOT NULL, -- 'pending-triage' | 'filed' | 'deduplicated' | 'dismissed' (legacy: 'held-at-limit')
    target_item_id   TEXT REFERENCES items(item_id),
    triage_run_id    TEXT NOT NULL DEFAULT '',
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
CREATE INDEX IF NOT EXISTS idx_item_followups_pending_triage ON item_followups(disposition, source_item_id) WHERE disposition = 'pending-triage';
```

How worker outside-work provenance in `item_followups` stays cleanly separated from built amendment deferrals in `request_amendment_deferrals`:

| Property | Worker outside work (`item_followups`) | Amendment deferrals (`request_amendment_deferrals`, built in `5a40e136`) |
| :--- | :--- | :--- |
| **Writer** | `item.RecordOutsideWork` called by `tillr-drain` on worker surfacing, `SeatTriage` batch settlement, or `tillr item outside-work file\|dismiss` | `item.RecordAmendment` called by `tillr-drain` on `design`-seat amendment settlement ([`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)) |
| **Origin columns** | `source_item_id` = reporting item, `source_run_id` = reporting worker run, `mode` = `'continue'` \| `'block'`, `origin_kind = 'worker-outside-work'` | `item_id` = amended request, `amendment_id` = `amendment.AmendmentID`, `label` = case label |
| **`words` stored on `request_words`** | Worker's `entry.Words` followed by `\n\n---\nReported outside work: item=<source_item_id> run=<source_run_id>` (raw `entry.Words` kept verbatim in `item_followups.words`) | Original item's `request_words` verbatim followed by the deferred case ([`tillr-request-amendment.md` §6.2](./tillr-request-amendment.md#62-deferring-a-case)) |
| **Read views ([`show.go`](../../tools/tillr-item/item/show.go), Observatory)** | Outbound `followups` on `source_item_id` and many-to-one inbound `followup_origins` on `target_item_id` | Existing `deferred_cases` / `deferred_gaps` projections in [`serve.go`](../../tools/tillr-view/serve.go) and `ItemDetailPane.tsx` stay unchanged |
| **Scheduling edge (`item_edges`)** | None when `mode = 'continue'`; `blocked_by` edge + `waiting_on = "item:<target_id>"` when `mode = 'block'` | None |
| **Parent completion rollup** | **None:** `mode = 'continue'` never delays `"landed"` (its `pending-triage` batch dispatches *after* `source_item_id` finishes); `mode = 'block'` parks the item before landing and clears when the prerequisite lands | `"landed; <K> of <N> deferred cases landed"` until every deferred case lands or is owner-released |
| **Closing without landing** | Ordinary item close (if a `mode = 'block'` prerequisite closes without landing, [§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7) applies) | Requires `tillr item release-deferred --owner-words` (`P3`) |
| **Verifier gap routing (`item.amendment-gap`)** | Never receives verifier gaps from `source_item_id` | Receives `deferred_gaps` for deferred/unnamed cases of `source_item_id` |
| **Filing cap / triage gate** | **No numeric cap** ([`OQ-OW1`](#OQ-OW1), [`OQ-OW3`](#OQ-OW3)); `mode = 'continue'` batches to `SeatTriage` after `source_item_id` finishes ([§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5)); `mode = 'block'` files immediately subject to cycle and `max_block_chain_depth` guards | **No** (`P3`, `P8`: design-seat deferrals never route through worker outside-work triage) |

### 3.3 Self-blocking, partial-progress preservation, and automatic resume (`D-OW7`)

When a worker invokes `surface_work(mode="block")` (or `SURFACE-BLOCK:` on a footer run), `outsidework.SettleSurfaceBlock` executes the following sequence:

1. **Deduplicate or file inside `BEGIN IMMEDIATE` `store.WriteTx`:**
   - Runs `M1` → `M2` → `M3` open-item deduplication ([§4.1](#41-duplicate-rule-against-open-items-d-ow4)) first.
   - If an open item `existingID` matches, `target_item_id = existingID` (`disposition = "deduplicated"`, zero new items created).
   - Otherwise, with **no numeric filing cap** and without waiting for `source_item_id` to finish ([`OQ-OW1`](#OQ-OW1), [`OQ-OW3`](#OQ-OW3)), calls `item.FileRequest` immediately to create `target_item_id` (`disposition = "filed"`, `state = "in-queue"` so `promoteBlockers` can dispatch it ahead of the parked waiter).
2. **Transitive cycle guard and chain-depth ceiling (before committing any edge or state change):**
   - **No self-block:** If `target_item_id == source_item_id`, abort the transaction and return refusal `self-block`.
   - **Full transitive cycle detection:** Run a breadth-first search from `target_item_id` across both `item_edges` (`blocked_by` and `after`) and `items.waiting_on` (`item:<id>`), matching `wouldCreateWaitCycle` in [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go) and `edge-cycle` in [`apply.go`](../../tools/tillr-item/item/apply.go) (unlike `writeBlockedByEdge` in [`defect.go`](../../tools/tillr-drain/drain/defect.go), which checks only a direct 2-node reverse edge). If `source_item_id` is reachable from `target_item_id`, roll back the transaction, append `item.outside-work-block-refused` (`reason = "edge-cycle"`, naming the cycle path), and return a synchronous `refused` answer to the worker without parking the item.
   - **Bounded prerequisite chain depth:** Walk incoming `item_followups` rows where `mode = 'block'` and `target_item_id == source_item_id` (i.e., how many self-blocked ancestors are already waiting on `source_item_id` in an active chain). If adding `source_item_id -> target_item_id` would push the active self-block chain depth past `max_block_chain_depth` (default `3`, configurable under `[outside_work]` in [`.tillr.toml`](../../.tillr.toml)), roll back, append `item.outside-work-block-refused` (`reason = "chain-depth-exceeded"`, naming the chain), and return a synchronous `refused` answer. This stops runaway `A -> B -> C -> D -> ...` prerequisite chains.
3. **Atomic self-block wiring:**
   - Insert `item_edges (item_id = source_item_id, blocked_by = target_item_id, kind = 'blocked_by')` (`INSERT OR IGNORE`).
   - Transition `source_item_id` to `state = 'blocked'` with `waiting_on = { waiter: "item:" + target_item_id, reason: "surfaced-blocker: " + clip(block_reason, 200) }` (`SurfacedBlockerWaitPrefix = "surfaced-blocker: "`).
   - Insert the `item_followups` row with `mode = 'block'`, `block_reason`, `disposition = 'filed' | 'deduplicated'`, and `target_item_id`.
   - Append event `item.outside-work-blocked-self` (`source_item_id`, `source_run_id`, `target_item_id`, `followup_link_id`, `disposition`, `block_reason`).
4. **Partial-progress preservation and clean lane release (outside `WriteTx`):**
   - Before releasing the lane worktree, `tillr-drain` checks whether the lane has uncommitted changes or commits ahead of `base_sha`. If any exist, it snapshots them via the existing `saveEndedItemWork` / `snapshotWork` mechanism (`refs/tillr/ended/<run-id>`, [`ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go), [`tillr-ended-item-saves.md`](./tillr-ended-item-saves.md)) with reason `"surfaced blocker " + target_item_id`, records `saved_ref` on the `item_followups` row, and appends `saved_ref` to the run's settlement record.
   - Closes the suspending call cleanly (`call.closed`, outcome `parked-on-blocker`) with zero fault or failure charged, and releases the lane so queued work (including `target_item_id`) can run immediately.
5. **Dispatch promotion, clean-checkout auto-resume, and `saved_ref` handoff ([`OQ-OW4`](#OQ-OW4)):**
   - **Priority promotion:** `promoteBlockers` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) reads both `item_edges` (`blocked_by`) and `items.waiting_on` (`item:<id>`), so `target_item_id` automatically sits ahead of `source_item_id` in dispatch order and inherits `source_item_id`'s `express` standing while the wait lasts (without mutating stored `rank` or `express`). Triage and the whale may still inspect or reprioritize `target_item_id` via `followup_origins` and `unblocks`.
   - **Auto-resume from a clean checkout with `saved_ref` in `{{FACTS}}` ([`OQ-OW4`](#OQ-OW4)):** `namedWaitHold` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) and `releasableItemWait` in [`trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go) recognize `surfacedBlockerHeldWait(*wait)` (matching `SurfacedBlockerWaitPrefix`, parallel to `testFixHeldWait` and `defectHeldWait`). When `target_item_id` reaches `landed`, the release pass clears `waiting_on`, removes the satisfied `blocked_by` edge, and returns `source_item_id` to `in-queue`. When `tillr-drain` stages the resumed run, it checks out a **clean worktree at the updated main branch** (never auto-cherry-picking or auto-applying the stale snapshot, so the worker avoids stale merge conflicts). If the most recent satisfied `mode = "block"` `item_followups` row for `source_item_id` recorded a non-empty `saved_ref` (`refs/tillr/ended/<prior-run-id>`) and that Git ref still exists in the repository, `LaneStager` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) appends a short note to `{{FACTS}}` naming `saved_ref`, the landed prerequisite `target_item_id`, and read-only inspection commands (`git show --stat <saved_ref>`, `git diff <base>..<saved_ref>`) so the worker can inspect and selectively reuse its earlier work. When no `saved_ref` was recorded or the ref has already been disposed, staging omits the note cleanly.
   - **If `target_item_id` is closed without landing:** [`why.go`](../../tools/tillr-drain/drain/why.go) flags any `waiting_on = "item:<depID>"` whose target is `closed` as `class = "needs you"` (`"<depID> closed without landing"`); whether a closed blocker releases or holds its waiters follows [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5).

---

## 4. Deduplication Against Open Items, Batched Triage, and Visibility Across Surfaces

*Designer's decisions ([`D-OW4`](#D-OW4), [`D-OW5`](#D-OW5), and [`D-OW8`](#D-OW8)), implementing owner rulings [`OQ-OW1`](#OQ-OW1) through [`OQ-OW3`](#OQ-OW3).*

### 4.1 Duplicate rule against open items (`D-OW4`)

All duplicate checks execute inside `store.WriteTx` (`BEGIN IMMEDIATE`), serializing concurrent lane settlements at the SQLite writer lock so two workers finishing or self-blocking in the same tick cannot race past one another.

An existing item is **open** iff `isOpenState(d, state)` in [`request.go`](../../tools/tillr-item/item/request.go) holds (`!d.IsFinished(state) && state != d.Closed && state != "abandoned" && state != "deleted"`). Closed and landed items **never** match: if a defect was previously landed or closed and a worker observes it again on a newer base, that report represents a regression or incomplete fix and enters triage (or files immediately for `mode = "block"`) as a fresh report.

For each `OutsideWorkEntry` on `(source_item_id, source_run_id)`:

1. **Idempotent run replay (`UNIQUE(source_run_id, origin_kind, entry_hash)`):**
   - `entry_hash` is `sha256` over `(mode, normTitle(title), strings.TrimSpace(words), canonicalDedupKey, seat, criteria, paths)`.
   - If `(source_run_id, 'worker-outside-work', entry_hash)` already exists in `item_followups` (for example after a crash replay, or when a resumed `land` call re-sends an identical entry from an earlier offer in the same run), `RecordOutsideWork` returns that existing row (`Replayed: true`) and writes nothing.
   - If `normTitle(entry.Title)` matches `source_item_id`'s own normalized title, the entry is skipped as self-referential (refused pre-park on suspending tools).
2. **Ordered open-item match (`M1` -> `M2` -> `M3`, excluding `item_id == source_item_id`):**
   - **`M1` — Canonical `dedup_key` match:** Query open items matching `dedup_key` in `request_words.dedup_key` (`ORDER BY i.updated_at ASC, rw.item_id ASC`, matching `findOpenByDedupKey` in [`request.go`](../../tools/tillr-item/item/request.go)) or in `item_followups.dedup_key` joined to an open `target_item_id`.
   - **`M2` — Normalized open-item title match:** Normalize titles via `normTitle(s)` (trim, strip `` ` ``, ASCII-lowercase, collapse internal whitespace runs to a single space) and compare against `normTitle(i.title)` across **every** open row in `items` (`ORDER BY i.created_at ASC, i.item_id ASC`). This catches open items that have no `request_words.dedup_key` — including human-filed requests, roadmap-synced design or plan items, `defect-*` tooling items, and earlier worker-filed items (including an earlier entry in the *same* `outside_work` array!).
   - **`M3` — Trimmed report-body digest match:** Compare `sha256(strings.TrimSpace(entry.Words))` against `sha256(strings.TrimSpace(words))` of `item_followups` rows whose `target_item_id` is currently open, catching two workers that pasted the identical failing assertion or stack snippet under slightly different titles.
3. **When `M1`, `M2`, or `M3` matches an open `existingID`:**
   - `FileRequest` is **not** called; zero new rows are added to `items` or `request_words`.
   - `RecordOutsideWork` inserts an `item_followups` row with `disposition = "deduplicated"`, `mode = entry.Mode`, and `target_item_id = existingID`, and appends event `item.outside-work-deduplicated` (`source_item_id`, `source_run_id`, `mode`, `target_item_id`, `matched_by` in `"dedup_key"` | `"open_title"` | `"words_digest"`).
   - **Multi-lane convergence on `surface-and-block-self`:** When Lane A and Lane B both hit the same broken prerequisite and call `surface_work(mode="block")`, Lane A files `targetID` (`disposition = "filed"`) and attaches `blocked_by -> targetID`; Lane B matches `targetID` via `M1`/`M2`/`M3` (`disposition = "deduplicated"`) and attaches `blocked_by -> targetID` to that **same** single open item. Both lanes auto-resume together when `targetID` lands.
   - **Zero unnecessary triage runs:** When every `mode = "continue"` report from `source_item_id` already matches an open item via `M1`–`M3`, zero `pending-triage` rows are created and no triage batch is dispatched.
4. **Why historical closed/landed `words_hash` rows never block re-filing:**
   - `request_words.words_hash` in [`request.go`](../../tools/tillr-item/item/request.go) has a `UNIQUE` index across all items (including `closed` and `landed` ones, where `FileRequest` otherwise returns `request-closed` or the landed item's position). Appending the deterministic provenance trailer `\n\n---\nReported outside work: item=<source_item_id> run=<source_run_id>` to `RequestFiling.Words` (while storing raw `entry.Words` in `item_followups.words`) makes `words_hash` unique per originating `(source_item_id, source_run_id)` so re-filing after a closed/landed regression never collides on `request_words.words_hash`.

### 4.2 Batched post-completion triage and triage-queue routing (`D-OW5`)

Per owner rulings [`OQ-OW1`](#OQ-OW1), [`OQ-OW2`](#OQ-OW2), and [`OQ-OW3`](#OQ-OW3), numeric filing caps (`max_per_run`, `max_open`) are retired in favor of uncapped worker capture plus post-completion batched triage:

1. **Configuration surface (`[outside_work]`):**
   - [`.tillr.toml`](../../.tillr.toml) keeps the optional `[outside_work]` table parsed in [`settings.go`](../../tools/tillr/settings/settings.go), reloaded on trunk landings by `reloadSettingsOnLanding` in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), and overridable on a running loop in `drain_runtime_config` ([`tillr-live-drain-config.md`](./tillr-live-drain-config.md)):

     ```toml
     [outside_work]
     max_block_chain_depth = 3   # maximum active surface-and-block-self ancestor chain depth (minimum 1)
     ```

   - `max_block_chain_depth < 1` is rejected by `settings.Parse` at startup and settings reload. Provisional `ow1` numeric cap keys (`max_per_run`, `max_open`) are no longer enforced as automatic filing limits (if present in legacy config, they are ignored with no filing cap applied).
2. **Uncapped capture and post-completion batch trigger (`mode = "continue"`):**
   - When a worker emits a non-duplicate `mode = "continue"` report (mid-run via `surface_work`, at run end via `land`/`no_change`, or via `OUTSIDE-WORK:`), `RecordOutsideWork` stores it in `item_followups` with `disposition = "pending-triage"`, `target_item_id = NULL`, and emits `item.outside-work-queued-for-triage`. Zero build items are filed while `source_item_id` is still active.
   - **Trigger:** On each drain pass, `tillr-drain` checks for any `source_item_id` in a finished state (`d.IsFinished(state)`: `landed`, `resolved-elsewhere`, or `closed`) that has one or more `item_followups` rows with `mode = 'continue'`, `disposition = 'pending-triage'`, and `triage_run_id = ''`.
   - **Atomic batch claim and `SeatTriage` dispatch:** Inside one `store.WriteTx`, `tillr-drain` claims all unclaimed `pending-triage` rows for `source_item_id` under one `triage_run_id` and dispatches one read-only `SeatTriage` run (sharing the existing `max_concurrent_triage` pool outside ordinary build lanes, [`tillr-alert-triage-seat.md`](./tillr-alert-triage-seat.md)). At most one triage batch run is active per `source_item_id` at a time.
3. **Triage agent settlement into the triage queue (deduplicate, file, prioritize):**
   - The `SeatTriage` batch brief supplies every `pending-triage` row for `source_item_id` (title, words, `cause_key`, `paths`, `criteria`, `seat`) alongside open items in the store so the triage agent can deduplicate overlapping reports within the batch and against existing open work.
   - `tillr-drain` settles the triage run's structured decisions atomically inside `store.WriteTx` (`SettleOutsideWorkTriage`):
     - **File** one deduplicated request item per distinct actionable issue (`disposition = "filed"`, `target_item_id = <newID>`), coalescing duplicate batch entries onto that same `target_item_id` (`disposition = "deduplicated"`). The triage agent (or the whale afterward) prioritizes each filed item — either placing it into `in-queue` at the chosen rank or parking it as `not-started` for whale prioritization — rather than blindly appending every raw worker note to the back of the regular build queue ([`OQ-OW2`](#OQ-OW2)).
     - **Attach** a report to an existing open item (`disposition = "deduplicated"`, `target_item_id = <existingID>`).
     - **Dismiss** noisy, redundant, or already-resolved reports (`disposition = "dismissed"`, recording `decided_by` and `decided_reason`; reversible via `tillr item outside-work file`).
4. **Failure paths, missing triage backend, and existing state:**
   - **No `SeatTriage` configured or triage run fails/partially settles:** If `seats["triage"]` is absent from backend policy, or a triage run fails, times out, or exits leaving unsettled rows, `tillr-drain` clears `triage_run_id` on any remaining `pending-triage` rows and appends `item.outside-work-triage-failed` without charging the originating worker or dropping any report. Those rows stay visible on `tillr item outside-work list --pending`, `tillr drain why`, and Observatory until triaged, promoted, or dismissed.
   - **Manual operator/whale settlement:** `tillr item outside-work file <followup_link_id> --by <who>` promotes a `pending-triage` (or legacy `held-at-limit`, or previously `dismissed`) row inside one `store.WriteTx` (coalescing sibling duplicates sharing the same `dedup_key` or `normTitle(title)`), and `tillr item outside-work dismiss <followup_link_id> --by <who> --reason <text>` reversibly dismisses it.
   - **Pre-`ow4` `held-at-limit` rows:** Any existing `disposition = "held-at-limit"` rows written before `ow4` remain readable, included in `--pending` / Observatory pending counts, and promotable or dismissible through the same CLI and triage paths.

### 4.3 Visibility across `tillr drain why`, `tillr item show`, `tillr view run`, and Observatory (`D-OW8`)

Per [Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) and the owner's 2026-12-01 requirement that broken work and self-blocked lanes are never hidden from sight, every status surface projects surfaced items, pending triage batches, and self-blocked relationships directly:

| Surface | What it shows for `surface-and-continue` | What it shows for `surface-and-block-self` |
| :--- | :--- | :--- |
| **`tillr drain why`** ([`why.go`](../../tools/tillr-drain/drain/why.go)) | Reporting item is unaffected; once triaged and filed, the resulting item appears with `FiledBy = "worker:<item>/<run>"`. | Self-blocked item appears with `State = blocked`, `Class = waiting` (or `needs you` if the blocker closed without landing), `WaitingOn = ["item:<target_id>"]`, `Why = "surfaced-blocker: <block_reason> (waiting on <target_id>)"`, and `Mover = "<target_id>"`. |
| **`tillr item show <id>`** ([`show.go`](../../tools/tillr-item/item/show.go)) | Source item's `followups` lists `{followup_link_id, source_run_id, mode: "continue", disposition, target_item_id, triage_run_id?, title, words, paths, criteria}`. Target item's `followup_origins` lists every `(source_item_id, source_run_id, mode, disposition)`. | Source item's `blocked_by` lists `<target_id>`, `waiting_on` names `item:<target_id>` and reason, and `followups` includes `mode: "block"`, `block_reason`, and `saved_ref` (when partial work was snapshotted). Target item's `unblocks` lists all waiting items and `followup_origins` lists all corroborating runs. |
| **`tillr item outside-work list [--pending]`** | Lists all worker-surfaced rows across the store with `mode`, `disposition`, `source_item_id`, `target_item_id`, and `triage_run_id` (`--pending` shows `pending-triage` and any legacy `held-at-limit` rows; `--held` kept as a compatibility alias). | Same view, filterable by `--pending` or `--mode block`, so every surfaced prerequisite and pending triage report is inspectable in one command. |
| **`tillr view run <run-id>` and drain logs** | Summarizes `"outside_work: <F> filed, <D> deduplicated, <P> pending-triage, <B> blocked-self"`. | Same summary plus `parked_on = <target_id>` and `saved_ref` when partial work was snapshotted. |
| **Observatory board (`tools/tillr-view`, `ItemDetailPane.tsx`)** | Queue header displays a `pending-triage` badge (`GET /api/v1/outside-work?disposition=pending-triage`) whenever pending reports exist; `ItemDetailPane.tsx` renders `followups` and `followup_origins`. | Queue board renders self-blocked items in the `blocked` / `waiting` group with a clickable `waiting on <target_id>` link, renders the surfaced prerequisite with an `unblocks N` badge when lanes are parked behind it, and shows `mode: block` + `saved_ref` in `ItemDetailPane.tsx`. |

---

## 5. Verification and Named Multi-Worker Tests

*Designer's decision ([`D-OW6`](#D-OW6)); the owner may overturn this.*

Five named tests pin the core two-choice surfacing, multi-worker deduplication, cycle/depth safety, clean-checkout `saved_ref` auto-resume, and post-completion batched triage guarantees:

1. **`TestTwoWorkersReportingSameDefectProduceOneItem` (`tools/tillr-item/item/followups_test.go`):**
   - **Setup:** Initialize a store with two distinct active items (`item-alpha` on `run-alpha-1`, and `item-bravo` on `run-bravo-1`).
   - **Subtests:** `same_cause_key`, `same_normalized_open_title`, and `concurrent_write_tx` (two goroutines invoking `store.WriteTx` -> `RecordOutsideWork` simultaneously).
   - **Assertions:** When an open item matches (or after triage/promotion files `targetID`), `item_followups` holds both provenance rows pointing to `targetID` (`filed` + `deduplicated`), `Ordinary == true`, `blocked_by` stays empty on `item-alpha`, `item-bravo`, and `targetID`, `Show` on `targetID` returns `followup_origins` containing both runs, and after `targetID` moves to `closed` or `landed`, a subsequent report re-enters cleanly without raising `request-closed` or `request-differs`.
2. **`TestTwoWorkersSelfBlockingOnSamePrerequisiteShareOneBlockerAndAutoResume` (`tools/tillr-drain/drain/outsidework_test.go`):**
   - **Setup:** Two concurrent lanes (`item-alpha`, `item-bravo`) both invoke `surface_work(mode="block")` for the same broken prerequisite (one with uncommitted partial work in its lane), with no `[outside_work]` numeric cap configured.
   - **Assertions:** Exactly **one** prerequisite item `prereqID` is filed immediately without waiting for `item-alpha` to finish; both `item-alpha` and `item-bravo` record `blocked_by -> prereqID` and `waiting_on = "item:" + prereqID` with zero fault/failure charged; `item-alpha`'s uncommitted work is snapshotted to `refs/tillr/ended/<run-id>` and recorded in `saved_ref`; `tillr drain why` and `tillr item show` project both waiting items and `prereqID`'s `unblocks` + `followup_origins`; `promoteBlockers` orders `prereqID` ahead of both waiters; and once `prereqID` reaches `landed`, the release pass returns both `item-alpha` and `item-bravo` to `in-queue` and stages `item-alpha`'s resumed run on a clean checkout of updated main with `saved_ref` named in `{{FACTS}}`.
3. **`TestSurfaceBlockRejectsTransitiveCycleAndChainDepthWithoutParking` (`tools/tillr-drain/drain/outsidework_test.go`):**
   - **Assertions:** Attempting `surface_work(mode="block")` targeting an item that transitively depends on `source_item_id` (via `item_edges` or `waiting_on`), or pushing an active self-block chain past `max_block_chain_depth`, rolls back cleanly, emits `item.outside-work-block-refused`, returns a synchronous `refused` answer in `landing-answer.json`, and leaves `source_item_id` unparked and active.
4. **`TestMidRunSurfaceContinueAnswersInTurnWithoutEndingSession` (`tools/tillr-drain/drain/outsidework_test.go`):**
   - **Assertions:** A suspending worker calling `surface_work(mode="continue")` mid-run (including more than 3 times in one run, confirming no numeric cap) receives `landing-answer.json` (`kind: "surfaced"`, `disposition: "pending-triage"`, `followup_link_id`) without ending the run, triggering a gate, or charging a fault, and then finishes with `land` cleanly.
5. **`TestPostCompletionOutsideWorkBatchesToTriageAgent` & `TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem` (`tools/tillr-drain/internal/outsidework/outsidework_test.go`, `tools/tillr-drain/drain/outsidework_test.go`):**
   - Exercises uncapped `mode = "continue"` capture (`pending-triage` while `source_item_id` is open; zero premature build-queue filing), atomic post-completion `SeatTriage` batch claim and settlement (deduplicating overlapping batch reports into one triage-queue item, attaching to an open item, or dismissing), stale-claim recovery on triage failure without dropping rows or charging the worker, `OUTSIDE-WORK:` and `SURFACE-BLOCK:` footer extraction, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (zero new domain `.go` files in `tools/tillr-drain/drain/`, `<= 10`-line wrappers in `outsidework_bridge.go`, unchanged `struct Loop` ceilings).

---

## 6. Fit with Settled Principles, Build Slices, and Alternatives

### 6.1 Check against landing principles and authority rules

| Rule / Principle | How this design conforms |
| :--- | :--- |
| **[Landing Principle 5 — Only verdicts charge](./landing-principles.md#5-only-verdicts-charge)** | Neither `surface-and-continue` (including `pending-triage`, triage failures, or malformed footers) nor `surface-and-block-self` charges a worker fault, failure, or refusal. |
| **[Landing Principle 7 — Surface parked work](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)** | Self-blocked items, surfaced prerequisites, `saved_ref` snapshots, and `pending-triage` reports are projected on `tillr drain why`, `tillr item show`, `tillr item outside-work list`, `tillr view run`, and Observatory. |
| **[Landing Principle 16 — Settle inside tillr](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)** | Replaces silent lane hammering, manual operator report-reading/refiling ([`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)), and lane-side shell helpers that violate the store deny-list. |
| **[Authority, not approval](../reference/authority-not-approval.md#what-owner-only-is-for)** & **[`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)** | Tool schema, provenance table, deduplication, cycle/depth guards, and status projections are marked as designer decisions implementing the owner's 2026-12-01 direction; uncapped post-completion batched triage, triage-queue routing, uncapped self-blocking, and clean-checkout `saved_ref` resume carry the owner's verbatim 2026-12-01 rulings ([`OQ-OW1`](#OQ-OW1) through [`OQ-OW4`](#OQ-OW4)). |

### 6.2 Build slices (overview)

Slices 1 to 3 (`ow1`–`ow3`) are built at `962a297eb8d4`; Slice 4 (`ow4`) is ready to build with zero open questions ([companion build plan](./tillr-worker-outside-work-plan.md)):

1. **Slice 1 (`ow1` — built in `d8140c14`):** `[outside_work]` settings in [`settings.go`](../../tools/tillr/settings/settings.go), `item_followups` DDL (with `mode`, `block_reason`, `saved_ref`) and `RecordOutsideWork` / `ListOutsideWork` / `PromoteOutsideWork` / `DismissOutsideWork` in [`followups.go`](../../tools/tillr-item/item/followups.go), `tillr item show` bidirectional `followups` + `followup_origins` fields, and `tillr item outside-work` CLI subcommands.
2. **Slice 2 (`ow2` — built in `b97001ff`):** Mid-run `surface_work` tool (`mode: "continue" | "block"`) and run-end `outside_work` parameter on `land` and `no_change` across `pi`, `claude`, and `native`, `OUTSIDE-WORK:` and `SURFACE-BLOCK:` extraction in [`report.go`](../../tools/tillr-run/extract/report.go), and brief template instructions explaining both choices.
3. **Slice 3 (`ow3` — built in `c01b6a26`):** `tools/tillr-drain/internal/outsidework/` + `drain/outsidework_bridge.go` settlement from [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) and footer finish, transitive cycle + chain-depth guards, `saveEndedItemWork` snapshot integration, `surfacedBlockerHeldWait` recognition in [`plan.go`](../../tools/tillr-drain/drain/plan.go), [`trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go), and [`why.go`](../../tools/tillr-drain/drain/why.go), live settings reload, and Observatory projections.
4. **Slice 4 (`ow4` — ready to build):** Retire provisional numeric filing caps (`max_per_run`, `max_open`) per [`OQ-OW1`](#OQ-OW1) and [`OQ-OW3`](#OQ-OW3), record non-duplicate `mode = "continue"` reports as `disposition = "pending-triage"`, dispatch post-completion batched `SeatTriage` runs to deduplicate and file into the triage queue per [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2), update CLI/Observatory pending-triage badges, and append `saved_ref` to resumed-run `{{FACTS}}` on a clean checkout of updated main per [`OQ-OW4`](#OQ-OW4).

### 6.3 Alternatives considered

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Let workers run a shimmed `tillr item request` / `tillr item dep` from inside a lane** | Breaks the invariant that lane workers never write `.tillr/`, lets an un-settled or crashing run mutate queue state mid-turn, and contends on the store writer lock from `N` lanes. | Rejected. |
| **Overload `OBSTACLE: tooling` for general broken prerequisites** | `OBSTACLE: tooling` is keyed to a broken `COMMAND` + `PATHS`, always ends the run as blocked (no `surface-and-continue`), uses `defect-*` items with a direct 2-node-only cycle check, and misclassifies ordinary codebase prerequisites as broken harness tooling. | Rejected. |
| **Overload `left_undone` ([`tillr-request-amendment.md` §7.2](./tillr-request-amendment.md#72-the-left-undone-list)) for outside work** | `left_undone` quotes the current item's own `request_words` and holds the candidate for a `design` turn before `verify`; unrelated discoveries should never delay landing a finished item. | Rejected. |
| **Allow `surface-and-block-self` only at run end** | Forces a worker that discovers a broken prerequisite ten seconds into its run to either abandon partial work or keep hammering against a wall until it gives up. | Rejected. |
| **Enforce per-run or queue-wide numeric filing caps (`max_per_run` / `max_open`)** | Either forces workers to drop real defects or piles un-deduplicated raw reports straight into the build queue. Superseded by owner ruling [`OQ-OW1`](#OQ-OW1): capture uncapped reports and batch non-blocking ones to `SeatTriage` after the item finishes. | Rejected ([`OQ-OW1`](#OQ-OW1)). |

---

## Open Questions

None — all open questions are settled in the [Decision Ledger](#decision-ledger) below.

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), the owner's 2026-12-01 direction (quoted verbatim in [§1](#1-why-workers-need-a-two-choice-out-and-what-exists-today)) established the two-choice requirement (`surface-and-continue` and `surface-and-block-self`), and owner rulings [`OQ-OW1`](#OQ-OW1) through [`OQ-OW4`](#OQ-OW4) are recorded below. Every mechanism row `D-OW1` through `D-OW8` below is **the designer's decision, not an owner ruling**, which the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-OW1"></a>[`OQ-OW1`](#OQ-OW1) | **Owner ruling.** No per-run or queue-wide numeric filing cap: *"let them file as many as they need to, but batch them up somehow and send them to a triage agent to dedupe and file the appropriate number. probably should wait until after the item is done to triage ones that were filed without blocking on their completion."* | 2026-12-01, owner | [§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5) | No (`ow4`) |
| <a id="OQ-OW2"></a>[`OQ-OW2`](#OQ-OW2) | **Owner ruling.** Route worker-surfaced reports *"to the triage queue, and let the triage prioritize or the whale or both"* rather than directly to the back of the regular build queue. | 2026-12-01, owner | [§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5) | No (`ow4`) |
| <a id="OQ-OW3"></a>[`OQ-OW3`](#OQ-OW3) | **Owner ruling (moot under [`OQ-OW1`](#OQ-OW1)).** *"no cap, so no answer."* Because [`OQ-OW1`](#OQ-OW1) removes numeric filing caps, no cap-bypass rule is needed for self-blocking prerequisites (cycle detection and chain-depth bounds still apply, and self-blocking prerequisites proceed without waiting for the blocked item to finish). | 2026-12-01, owner | [§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7) | No (`ow4`) |
| <a id="OQ-OW4"></a>[`OQ-OW4`](#OQ-OW4) | **Owner ruling (Option A).** Resume from a clean checkout of the updated main branch and point the worker to the saved snapshot (`refs/tillr/ended/<run-id>`) so the worker avoids stale merge conflicts while keeping all partial work easy to inspect and reuse. | 2026-12-01, owner | [§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7) | No (`ow4`) |
| <a id="D-OW1"></a>[`D-OW1`](#D-OW1) | **Designer's decision (implementing the 2026-12-01 owner direction); the owner may overturn this.** Expose a repo- and language-agnostic `OutsideWorkEntry` contract both mid-run (`surface_work` suspending tool with `mode: "continue" \| "block"` over `landing-offer.json` / `landing-answer.json`) and at run end (`outside_work` on `land` and `no_change`, plus `OUTSIDE-WORK:` above `RESULT: done` and `SURFACE-BLOCK:` above `RESULT: blocked` on footer harnesses), never on `obstacle`, with zero fault/failure penalty. **Rejected:** run-end-only surfacing, overloading `left_undone`, or overloading `OBSTACLE: tooling`. | 2026-12-01, designer | [§2](#2-how-a-running-worker-surfaces-outside-work) | Yes (`b97001ff`) |
| <a id="D-OW2"></a>[`D-OW2`](#D-OW2) | **Designer's decision (from an operator request); the owner may overturn this.** `tillr-drain` (`tools/tillr-drain/internal/outsidework/`, `// tillr-arch: layer=0`, zero new `Loop` fields/mutexes) is the sole writer for worker reports, running `RequestWorkflowCheck` before `store.WriteTx` and settling entries via `item.RecordOutsideWork` -> `item.FileRequest` (`FiledBy = "worker:<item>/<run>"`, `intake_source = "request"`, `Ordinary = true`); lane workers never call `tillr item` against `.tillr/`. **Rejected:** lane-side shell helpers or shimmed store writes from workers. | 2026-11-30, designer, from an operator request | [§3.1](#31-single-writer-tillr-drain-files-via-itemrecordoutsidework-d-ow2) | Partial (`d8140c14`, `c01b6a26`; post-completion triage writer in `ow4`) |
| <a id="D-OW3"></a>[`D-OW3`](#D-OW3) | **Designer's decision (updated 2026-12-02); the owner may overturn this.** Register one dedicated `item_followups` provenance table in `tools/tillr-item/item/` (`followups.go`, including `mode`, `block_reason`, `saved_ref`, and `triage_run_id`) for `origin_kind = 'worker-outside-work'`, projecting outbound `followups` and many-to-one inbound `followup_origins` on `tillr item show` and Observatory while leaving built amendment deferrals (`request_amendment_deferrals` in `5a40e136`) and their `release-deferred`, `"K of N deferred cases landed"`, and `item.amendment-gap` rules untouched. **Rejected:** migrating `request_amendment_deferrals` or applying owner-release holds to unasked outside work. | 2026-12-02, designer | [§3.2](#32-item_followups-provenance-table-and-separation-from-amendment-deferrals-d-ow3) | Partial (`d8140c14`; `triage_run_id` and `pending-triage` in `ow4`) |
| <a id="D-OW4"></a>[`D-OW4`](#D-OW4) | **Designer's decision (updated 2026-12-01); the owner may overturn this.** Inside `BEGIN IMMEDIATE` `store.WriteTx`, deduplicate idempotently per `(source_run_id, origin_kind, entry_hash)` and against open items (`isOpenState`, excluding closed/landed items and `source_item_id`) by `M1` canonical `dedup_key` (`outside-work:<cause_key>`), `M2` normalized open-item title across all open `items`, and `M3` trimmed `words` digest across open `item_followups`, recording matches as `disposition = "deduplicated"` so multiple lanes hitting the same broken prerequisite all attach `blocked_by` to the same single open item, and appending a provenance trailer on `RequestFiling.Words` so post-close regressions never collide on `words_hash`. **Rejected:** `dedup_key`-only matching or matching closed items. | 2026-12-01, designer | [§4.1](#41-duplicate-rule-against-open-items-d-ow4) | Yes (`d8140c14`) |
| <a id="D-OW5"></a>[`D-OW5`](#D-OW5) | **Designer's decision (updated 2026-12-02 to implement [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2)); the owner may overturn this.** Retire numeric `max_per_run` and `max_open` filing caps in favor of uncapped `mode = "continue"` capture into `item_followups` (`disposition = "pending-triage"`), keeping `[outside_work] max_block_chain_depth` (default `3`, minimum `1`). After `source_item_id` finishes, atomically claim all unclaimed `pending-triage` rows under one `triage_run_id` and dispatch one read-only `SeatTriage` batch run (outside build lanes) to deduplicate, file into the triage queue (prioritized by triage or the whale), attach, or dismiss, while keeping `tillr item outside-work file\|dismiss` for direct operator action and stale-claim recovery on failure. **Rejected:** numeric filing caps or blindly appending raw worker reports to the regular build queue. | 2026-12-02, designer | [§4.2](#42-batched-post-completion-triage-and-triage-queue-routing-d-ow5) | No (`ow4`) |
| <a id="D-OW6"></a>[`D-OW6`](#D-OW6) | **Designer's decision (updated 2026-12-02); the owner may overturn this.** Pin two-worker deduplication, shared-prerequisite self-blocking + clean-checkout `saved_ref` auto-resume, transitive cycle + chain-depth refusal, uncapped mid-run `surface-and-continue` in-turn answer, post-completion `SeatTriage` batching, and `TestArchitecture` via the five named tests in [§5](#5-verification-and-named-multi-worker-tests). | 2026-12-02, designer | [§5](#5-verification-and-named-multi-worker-tests) | Partial (`d8140c14`, `c01b6a26`; `ow4` tests pending) |
| <a id="D-OW7"></a>[`D-OW7`](#D-OW7) | **Designer's decision (implementing the 2026-12-01 owner direction and [`OQ-OW3`](#OQ-OW3)/[`OQ-OW4`](#OQ-OW4)); the owner may overturn this.** For `mode = "block"`, file immediately with no numeric cap subject to non-self-block, full transitive BFS cycle detection over `item_edges` + `items.waiting_on`, and `max_block_chain_depth` (default `3`), write `item_edges(kind='blocked_by')` + `waiting_on = "item:<target_id>"` (`SurfacedBlockerWaitPrefix`), snapshot partial lane progress via `saveEndedItemWork` (`refs/tillr/ended/<run-id>`), rely on `promoteBlockers` for dispatch priority, and auto-resume via `surfacedBlockerHeldWait` in `trunk_release.go` onto a clean checkout of updated main with `saved_ref` named in `{{FACTS}}`. **Rejected:** 2-node-only cycle checks, discarding partial lane work, or auto-applying stale snapshots on resume. | 2026-12-02, designer | [§3.3](#33-self-blocking-partial-progress-preservation-and-automatic-resume-d-ow7) | Partial (`c01b6a26`; uncapped `mode=block` and `saved_ref` in `{{FACTS}}` in `ow4`) |
| <a id="D-OW8"></a>[`D-OW8`](#D-OW8) | **Designer's decision (updated 2026-12-02); the owner may overturn this.** Project surfaced items, pending triage batches, self-blocked relationships, and `saved_ref` snapshots directly on `tillr drain why`, `tillr item show`, `tillr item outside-work list [--pending]`, `tillr view run`, and the Observatory board (`ItemDetailPane.tsx` + `unblocks N` / `waiting on` / `pending-triage` badges). | 2026-12-02, designer | [§4.3](#43-visibility-across-tillr-drain-why-tillr-item-show-tillr-view-run-and-observatory-d-ow8) | Partial (`c01b6a26`; `pending-triage` badge update in `ow4`) |
