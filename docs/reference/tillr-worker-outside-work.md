---
title: "Lane workers surface broken work: surface-and-continue and surface-and-block-self"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: f4459250caf921c8e2955786fcc020d98ee36533
covers:
  - tools/tillr/settings/settings.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-item/item/followups.go
  - tools/tillr-item/item/show.go
  - tools/tillr-item/main.go
  - tools/tillr-run/backends/pi/outside_work.ts
  - tools/tillr-run/backends/pi/surface_work.ts
  - tools/tillr-run/backends/pi/land.ts
  - tools/tillr-run/backends/pi/no_change.ts
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/native/ending.go
  - tools/tillr-run/extract/report.go
  - tools/tillr-run/backends/brief-template.md
  - tools/tillr-run/backends/brief-template-non-landing.md
  - config/tillr/brief-template.md
  - tools/tillr-drain/internal/outsidework/settle.go
  - tools/tillr-drain/internal/outsidework/triage.go
  - tools/tillr-drain/drain/outsidework_bridge.go
  - tools/tillr-drain/drain/landing_call.go
  - tools/tillr-drain/internal/planner/plan.go
  - tools/tillr-drain/drain/trunk_release.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/drain/settings_reload.go
  - tools/tillr-view/serve.go
  - tools/tillr-view/run_face.go
  - tools/tillr-view/web/src/models/types.ts
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
  - tools/tillr-view/web/src/components/QueueRail.tsx
tags:
  - tillr
  - drain
  - item
  - run
  - request
  - intake
  - reference
summary: "How lane workers surface broken prerequisites or out-of-scope defects mid-run or at run end via surface-and-continue (uncapped capture in item_followups batched to SeatTriage after item completion) or surface-and-block-self (immediate deduplicated prerequisite filing, transitive cycle and chain-depth guards, saved_ref partial-progress snapshot, and clean-checkout auto-resume)."
vantage:
  status-chip: true
---

# Lane workers surface broken work: surface-and-continue and surface-and-block-self

**Status:** Verified 2026-12-03 against `f4459250caf921c8e2955786fcc020d98ee36533`. Owner rulings [`OQ-OW1`](#OQ-OW1)–[`OQ-OW4`](#OQ-OW4) (2026-12-01) and designer's decisions [`D-OW1`](#D-OW1)–[`D-OW8`](#D-OW8) (overturnable by the owner) are recorded in [Why it's this way](#6-why-its-this-way).

A lane worker that encounters broken work outside its assigned item has a repository- and language-agnostic channel - mid-run via `surface_work` or at run end - with two explicit choices and zero worker fault penalty:

1. **Surface-and-continue (`mode = "continue"`):** Captures uncapped outside-work reports into `item_followups` (`disposition = "pending-triage"` for non-duplicates) while the worker keeps working. Once the originating item reaches a finished state, `tillr-drain` atomically claims its unclaimed `pending-triage` rows and dispatches one read-only `SeatTriage` batch run outside build lanes to deduplicate, file into the triage queue, attach to open items, or dismiss.
2. **Surface-and-block-self (`mode = "block"`):** Files or attaches immediately to a deduplicated open prerequisite item with no numeric filing cap, runs transitive cycle detection and `max_block_chain_depth` checks, records `blocked_by` + `waiting_on = "item:<target_id>"`, snapshots partial lane progress to `refs/tillr/ended/<run-id>`, parks cleanly with zero fault charged, and auto-resumes from a clean checkout of updated main with `saved_ref` named in `{{FACTS}}` once the prerequisite lands.

| Component | Lives in |
| :--- | :--- |
| `[outside_work]` settings (`max_block_chain_depth`) and event contract | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) |
| `item_followups` provenance table, deduplication, promotion, dismissal, and `show` / CLI faces | [`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go) (`RecordOutsideWork`, `ListOutsideWork`, `PromoteOutsideWork`, `DismissOutsideWork`), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) |
| Worker `surface_work` tool, run-end `outside_work`, footer extraction, and brief templates | [`tools/tillr-run/backends/pi/outside_work.ts`](../../tools/tillr-run/backends/pi/outside_work.ts), [`tools/tillr-run/backends/pi/surface_work.ts`](../../tools/tillr-run/backends/pi/surface_work.ts), [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`tools/tillr-run/backends/pi/no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go), [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`tools/tillr-run/backends/brief-template-non-landing.md`](../../tools/tillr-run/backends/brief-template-non-landing.md), [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) |
| Single-writer settlement, cycle/depth guards, `saved_ref` facts, and post-completion `SeatTriage` batching | [`tools/tillr-drain/internal/outsidework/settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go) (`SettleContinue`, `SettleSurfaceBlock`, `RecordSavedRef`, `RecordMalformed`, `SavedRefFacts`, `SurfacedBlockerHeldWait`), [`tools/tillr-drain/internal/outsidework/triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go) (`ListEligibleTriageSources`, `ClaimOutsideWorkTriage`, `StageOutsideWorkTriageBrief`, `ParseTriageBatchOutput`, `SettleOutsideWorkTriage`, `FailOutsideWorkTriage`, `RecoverStaleOutsideWorkTriageClaims`), [`tools/tillr-drain/drain/outsidework_bridge.go`](../../tools/tillr-drain/drain/outsidework_bridge.go) |
| Drain call intake, blocker priority, auto-resume, `{{FACTS}}` staging, `why`, and live reload | [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) (`outsideWorkSavedRefFacts`), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) |
| View API, `tillr view run`, and Observatory projections | [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), [`tools/tillr-view/run_face.go`](../../tools/tillr-view/run_face.go), [`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts), [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), [`tools/tillr-view/web/src/components/QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx) |

**Reads with:** [Authority, not approval](./authority-not-approval.md), [Store contention](./tillr-store-contention.md), [Operating rulings](./operating-rulings.md), [Landing principles](../design/landing-principles.md), [Request amendment](./tillr-request-amendment.md) (`request_amendment_deferrals` and `request_left_undone` remain separate from `item_followups`), [Ended-item saves](../design/tillr-ended-item-saves.md), [Alert triage seat](./tillr-alert-triage-seat.md), [Intake paths](../design/tillr-intake-paths.md), [The landing call](./tillr-landing-call.md), and [Live drain capacity](../design/tillr-live-drain-config.md).

**Terms:** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, and **whale** (**operator**) keep their definitions in [the vocabulary](../design/tillr-vocabulary.md#5-the-words) and [Authority, not approval](./authority-not-approval.md#terms). **Outside-work report** names a structured worker report of a broken prerequisite, defect, or follow-up outside the reporting item's scope (distinct from `left_undone` on the item's own request and from `OBSTACLE: tooling` on a broken harness/tool binary). **Self-block** names `mode = "block"` (`surface-and-block-self`), where a worker asks `tillr-drain` to file or attach to an open prerequisite, snapshot partial progress, and park cleanly until it lands. **Pending-triage report** names a non-duplicate `mode = "continue"` row in `item_followups` (`disposition = "pending-triage"`, `target_item_id = NULL`) awaiting post-completion `SeatTriage` batching or direct operator settlement.

---

## 1. Worker surfacing contract (`D-OW1`)

### 1.1 Structured entry shape (`OutsideWorkEntry`)

Every mid-run `surface_work` call, run-end `outside_work` element, and footer block decodes to `item.OutsideWorkEntry` in [`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go) (mirrored in [`tools/tillr-run/backends/pi/outside_work.ts`](../../tools/tillr-run/backends/pi/outside_work.ts) and [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go)):

- **`title`** (`string`, required): trimmed single-line summary, `1..200` UTF-8 bytes, no `\r`, `\n`, or literal `{{` placeholder.
- **`words`** (`string`, required): self-contained problem statement and concrete evidence, `1..16384` UTF-8 bytes (`16 KiB`), non-whitespace.
- **`cause_key`** (`string`, optional): `1..160` ASCII graphic characters with no whitespace. Prefixed with `outside-work:` to form `dedup_key = "outside-work:<cause_key>"`; when omitted, defaults to `"outside-work:title-" + sha256_12(normTitle(title))`.
- **`paths`** (`[]string`, optional, `0..32` entries): cleaned repository-relative paths (`filepath.ToSlash`, no leading `/`, no `..` segment) stored in `item_followups.paths_json` for inspection. `RequestFiling.Paths` remains `nil`.
- **`criteria`** (`[]string`, optional, `0..4` entries, `1..500` UTF-8 bytes each, single-line, no `{{`): appended after the standard request criteria (`MaxRequestCriteria` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)).
- **`seat`** (`string`, optional, `"build"` or `"design"`, default `"build"`): target seat for the filed request (`SeatExplicit = true` when `"design"` is named). Workers cannot set `express`, `rank`, `workflow`, or arbitrary `blocked_by` targets.
- **`mode`** (`"continue" | "block"`, required on `surface_work`) and **`block_reason`** (`string`, optional, `1..200` UTF-8 bytes, single-line, `mode = "block"` only; defaults to `title`).
- **Wire bound:** `0..16` entries per `land`, `no_change`, or `OUTSIDE-WORK:` payload (`MaxOutsideWorkPerCall = 16`). Mid-run `surface_work` submits one entry per call. There is no per-run or queue-wide numeric filing cap ([`OQ-OW1`](#OQ-OW1)).

### 1.2 Transport across suspending tools and footer harnesses

1. **Mid-run suspending tool (`surface_work` on `pi`, `claude`, `native`):**
   - Registered beside `land`, `no_change`, and `obstacle` via [`surface_work.ts`](../../tools/tillr-run/backends/pi/surface_work.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), and [`ending.go`](../../tools/tillr-run/native/ending.go), reusing `landing-offer.json` / `landing-answer.json` (`call.offered` / `call.answered` / `call.delivered` in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) with `tool: "surface_work"`.
   - **Pre-park validation:** Adapters validate `mode`, every `OutsideWorkEntry` field, and that `normTitle(title)` differs from the current item's normalized title before writing `landing-offer.json`. Invalid calls return a local tool error in-turn without parking.
   - **`mode = "continue"`:** `tillr-drain` settles the entry via `outsidework.SettleContinue` and writes `landing-answer.json` (`kind: "surfaced"`, `mode: "continue"`, `disposition`, `target_item_id`, `followup_link_id`, `matched_by`), resuming the same session in-turn with zero candidate intake, zero gate run, and zero fault charge.
   - **`mode = "block"`:** `tillr-drain` settles via `outsidework.SettleSurfaceBlock`. If refused for a cycle or chain-depth ceiling, `tillr-drain` emits `item.outside-work-block-refused` and returns `kind: "refused"` in `landing-answer.json` so the worker resumes in-turn. If accepted, `tillr-drain` wires `blocked_by` + `waiting_on`, snapshots partial lane progress, closes the call cleanly (`parked-on-blocker`, zero fault charged), and releases the lane.
2. **Run-end `outside_work` on `land` and `no_change`:**
   - [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), and [`ending.go`](../../tools/tillr-run/native/ending.go) accept optional `outside_work?: OutsideWorkEntry[]`, persisted in `landing-offer.json` and settled with `mode = "continue"` without blocking or delaying candidate intake or landing.
3. **Footer harnesses (`EndingFooter`):**
   - [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go) extracts optional `OUTSIDE-WORK:` (JSON array above `RESULT: done`, `mode = "continue"`) and `SURFACE-BLOCK:` (single JSON object above `RESULT: blocked` with no `OBSTACLE:` header, `mode = "block"`).
   - Malformed `OUTSIDE-WORK:` blocks never invalidate `RESULT: done`: `outsidework.RecordMalformed` appends `item.outside-work-malformed` and judging/landing proceed normally. Malformed `SURFACE-BLOCK:` blocks or cycle/depth refusals on exited footer runs append `item.outside-work-malformed` or `item.outside-work-block-refused` and fall back to normal missing-obstacle handling.
4. **Excluded on `obstacle`:** `obstacle` tools and `OBSTACLE:` footers do not accept `outside_work` (verified with `rg 'outside_work|OutsideWork' tools/tillr-run/backends/pi/obstacle.ts tools/tillr-drain/obstacles/read.go` returning no matches).

---

## 2. Single-writer settlement, `item_followups`, and self-block lifecycle (`D-OW2`, `D-OW3`, `D-OW7`)

### 2.1 Single-writer boundary (`D-OW2`)

Lane workers never write `.tillr/` or call `tillr item`. `tillr-drain` is the sole writer, invoking [`tools/tillr-drain/internal/outsidework/`](../../tools/tillr-drain/internal/outsidework/) (`// tillr-arch: layer=0`) through `<= 10`-line wrappers in [`tools/tillr-drain/drain/outsidework_bridge.go`](../../tools/tillr-drain/drain/outsidework_bridge.go) (preserving `TestArchitecture` ceilings in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).

Before opening `store.WriteTx`, `outsidework.RequestWorkflowCheckForEntries` validates target workflows (`"single-worker@v1"` for `"build"`, `"scouted-design@v1"` for `"design"`) outside the transaction so zero filesystem I/O runs inside `WriteTx` ([Store contention](./tillr-store-contention.md)). When filing a net-new item (immediately for `mode = "block"`, or during `SeatTriage` / `PromoteOutsideWork` settlement for `mode = "continue"`), `item.FileRequest` records `FiledBy = "worker:<source_item_id>/<source_run_id>"`, `Via = "outside-work"`, `intake_source = "request"`, and `Ordinary = true`.

### 2.2 `item_followups` provenance table (`D-OW3`)

[`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go) registers `item_followups` via `store.RegisterDDL` with columns `followup_link_id`, `source_item_id`, `source_run_id`, `origin_kind` (`'worker-outside-work'`), `mode` (`'continue' | 'block'`), `block_reason`, `saved_ref`, `entry_seq`, `entry_hash`, `title`, `words`, `criteria_json`, `paths_json`, `seat`, `dedup_key`, `disposition` (`'pending-triage' | 'filed' | 'deduplicated' | 'dismissed'`, plus legacy `'held-at-limit'`), `target_item_id`, `triage_run_id`, `limit_scope`, `limit_value`, `decided_by`, `decided_reason`, `created_at`, `updated_at`, unique key `UNIQUE(source_run_id, origin_kind, entry_hash)`, and indexes `idx_item_followups_source`, `idx_item_followups_target`, and `idx_item_followups_pending_triage`.

`item_followups` stays completely separate from `request_amendment_deferrals` ([`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)): `mode = "continue"` adds no `item_edges` row, never holds parent completion at `"landed; K of N deferred cases landed"`, never requires `tillr item release-deferred`, and never receives `item.amendment-gap` verifier gaps.

### 2.3 Self-blocking, snapshot preservation, and clean-checkout auto-resume (`D-OW7`)

`outsidework.SettleSurfaceBlock` ([`tools/tillr-drain/internal/outsidework/settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go)) executes the `mode = "block"` lifecycle:

1. **Deduplicate or file immediately:** Runs `M1`–`M3` open-item deduplication ([§3.1](#31-deduplication-against-open-items-d-ow4)) inside `BEGIN IMMEDIATE` `store.WriteTx`. Matching an open item attaches to `existingID` (`disposition = "deduplicated"`); otherwise `item.FileRequest` creates `target_item_id` immediately in `in-queue` with no numeric filing cap ([`OQ-OW3`](#OQ-OW3)).
2. **Transitive cycle and chain-depth guards:** Before committing, `SettleSurfaceBlock` rejects self-blocking (`target_item_id == source_item_id`), runs full transitive BFS cycle detection from `target_item_id` across both `item_edges` (`blocked_by`, `after`) and `items.waiting_on` (`item:<id>`), and walks active incoming `mode = 'block'` `item_followups` ancestors to enforce `[outside_work] max_block_chain_depth` (default `3`, minimum `1`). Any violation rolls back the transaction, appends `item.outside-work-block-refused` (`edge-cycle` or `chain-depth-exceeded`), and returns `kind: "refused"` without parking `source_item_id`.
3. **Atomic wiring:** Inserts `item_edges (item_id = source_item_id, blocked_by = target_item_id, kind = 'blocked_by')`, transitions `source_item_id` to `blocked` with `waiting_on = { waiter: "item:" + target_item_id, reason: "surfaced-blocker: " + clip(block_reason, 200) }` (`SurfacedBlockerWaitPrefix`), writes `item_followups`, and appends `item.outside-work-blocked-self`.
4. **Partial-progress snapshot:** Outside `WriteTx`, if the lane has uncommitted changes or commits ahead of `base_sha`, `tillr-drain` snapshots them via `saveEndedItemWork` (`refs/tillr/ended/<run-id>`, [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go)) and records `saved_ref` via `outsidework.RecordSavedRef`.
5. **Priority promotion and clean-checkout auto-resume ([`OQ-OW4`](#OQ-OW4)):**
   - `promoteBlockers` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) orders `target_item_id` ahead of parked waiters and propagates temporary `express` standing while an express waiter is blocked on it.
   - `namedWaitHold` ([`plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) and `releasableItemWait` ([`trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go)) recognize `surfacedBlockerHeldWait` (`outsidework.SurfacedBlockerHeldWait`). When `target_item_id` reaches `landed`, the release pass clears `waiting_on`, removes the satisfied `blocked_by` edge, and returns `source_item_id` to `in-queue`.
   - On resume, `LaneStager` ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) stages a **clean checkout of updated main** and calls `outsideWorkSavedRefFacts` (`outsidework.SavedRefFacts` in [`settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go)). When the latest satisfied `mode = "block"` row recorded a `saved_ref` that still exists in Git, `{{FACTS}}` includes that ref, the landed prerequisite ID, and read-only inspection commands (`git show --stat <saved_ref>`, `git diff <base>..<saved_ref>`); when absent or disposed, the note is omitted.
   - If `target_item_id` closes without landing, [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) surfaces the waiting item as `class = "needs you"`.

---

## 3. Deduplication, post-completion triage batching, and visibility (`D-OW4`, `D-OW5`, `D-OW8`)

### 3.1 Deduplication against open items (`D-OW4`)

Inside `BEGIN IMMEDIATE` `store.WriteTx`, `item.RecordOutsideWork` ([`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go)) checks:

1. **Idempotent replay (`UNIQUE(source_run_id, origin_kind, entry_hash)`):** Identical replayed entries from the same run return the existing row (`Replayed: true`). Entries whose normalized title matches `source_item_id`'s own normalized title are skipped.
2. **Ordered open-item match (`M1` -> `M2` -> `M3`, excluding `source_item_id` and non-open items):** An item is open iff `isOpenState` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) holds; closed and landed items never match so regressions re-enter cleanly.
   - **`M1`:** Canonical `dedup_key` match in `request_words.dedup_key` or open `item_followups.dedup_key`.
   - **`M2`:** Normalized title match (`normTitle`: trim, strip backticks, ASCII-lowercase, collapse whitespace) across all open rows in `items`.
   - **`M3`:** Trimmed report-body SHA-256 digest match across `item_followups` rows whose `target_item_id` is open.
3. **Match handling and provenance trailer:** Matches record `disposition = "deduplicated"`, `target_item_id = existingID`, and event `item.outside-work-deduplicated` (`matched_by` in `"dedup_key" | "open_title" | "words_digest"`). When multiple lanes self-block on the same prerequisite, they converge onto one open blocker. Whenever `FileRequest` creates a new item, `RecordOutsideWork` appends `\n\n---\nReported outside work: item=<source_item_id> run=<source_run_id>` to `RequestFiling.Words` (while storing raw `entry.Words` in `item_followups.words`) so post-close regressions never collide on `request_words.words_hash`.

### 3.2 Post-completion `SeatTriage` batching and configuration (`D-OW5`)

- **Configuration (`[outside_work]`):** Parsed in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), reloaded on landings in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), and overridable via `drain_runtime_config` (`outsidework.SettingsForStore`). `max_block_chain_depth` defaults to `3` and rejects values `< 1`. The retired `max_per_run` and `max_open` keys are refused as unknown keys and are no longer enforced as automatic filing caps ([`OQ-OW1`](#OQ-OW1), [`OQ-OW3`](#OQ-OW3)).
- **Uncapped capture and batch dispatch:** Non-duplicate `mode = "continue"` reports store `disposition = "pending-triage"` (`target_item_id = NULL`) and emit `item.outside-work-queued-for-triage`. Once `source_item_id` reaches a finished state (`d.IsFinished(state)`), `outsidework.ListEligibleTriageSources` and `ClaimOutsideWorkTriage` ([`tools/tillr-drain/internal/outsidework/triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go)) atomically claim all unclaimed `pending-triage` rows for `source_item_id` under one `triage_run_id` and dispatch one read-only `SeatTriage` run outside build lanes (sharing `max_concurrent_triage`).
- **Batch settlement into the triage queue ([`OQ-OW2`](#OQ-OW2)):** `StageOutsideWorkTriageBrief` hands the batch and open items to `SeatTriage`; `ParseTriageBatchOutput` and `SettleOutsideWorkTriage` settle decisions atomically inside `store.WriteTx` - filing deduplicated requests into the triage queue (prioritized into `in-queue` or parked in `not-started` for whale prioritization), attaching duplicates to existing open items, or dismissing redundant reports.
- **Failure recovery and direct CLI settlement:** If `seats["triage"]` is unconfigured or a triage run fails/exits with unsettled rows, `FailOutsideWorkTriage`, `RecordMissingTriageBackendOnce`, and `RecoverStaleOutsideWorkTriageClaims` clear `triage_run_id` and append `item.outside-work-triage-failed` without dropping rows or charging the worker. Operators can settle any `pending-triage` (or legacy `held-at-limit`, or `dismissed`) row directly with `tillr item outside-work file <followup_link_id> --by <who>` (`PromoteOutsideWork`, coalescing sibling duplicates) or `tillr item outside-work dismiss <followup_link_id> --by <who> --reason <text>` (`DismissOutsideWork`).

### 3.3 Visibility across CLI and Observatory (`D-OW8`)

- **`tillr drain why`** ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)): Shows self-blocked items as `blocked` / `waiting` (or `needs you` if the blocker closed without landing) with `WaitingOn = ["item:<target_id>"]`, `Why = "surfaced-blocker: <block_reason> (waiting on <target_id>)"`, and `Mover = "<target_id>"`.
- **`tillr item show <id>`** ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)): Projects outbound `followups` (including `mode`, `disposition`, `triage_run_id`, `block_reason`, `saved_ref`), inbound `followup_origins`, and `unblocks`.
- **`tillr item outside-work list [--pending] [--mode continue|block]`** ([`tools/tillr-item/main.go`](../../tools/tillr-item/main.go)): Lists worker-surfaced rows across the store (`--pending` includes both `pending-triage` and legacy `held-at-limit` rows; `--held` is kept as a compatibility alias).
- **`tillr view run <run-id>`** ([`tools/tillr-view/run_face.go`](../../tools/tillr-view/run_face.go)): Summarizes `outsidework.FormatSummary` counts (`filed`, `deduplicated`, `pending-triage`, `blocked-self`) plus `parked_on` and `saved_ref`.
- **Observatory** ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx)): Exposes `GET /api/v1/outside-work`, renders the `pending-triage` queue badge, clickable `waiting on <target_id>` links, `unblocks N` badges on surfaced prerequisites, and `followups` / `followup_origins` / `saved_ref` details in `ItemDetailPane.tsx`.

---

## 4. Verification tests (`D-OW6`)

- **Store-level deduplication, concurrency, and post-close re-entry:** [`tools/tillr-item/item/followups_test.go`](../../tools/tillr-item/item/followups_test.go) (`TestTwoWorkersReportingSameDefectProduceOneItem`).
- **Internal settlement and `saved_ref`:** [`tools/tillr-drain/internal/outsidework/outsidework_test.go`](../../tools/tillr-drain/internal/outsidework/outsidework_test.go) (`TestOutsideWorkConcurrentSettleContinueAndSavedRef`).
- **Drain end-to-end two-choice surfacing, cycle/depth refusal, clean-checkout `saved_ref` auto-resume, and post-completion `SeatTriage` batching:** [`tools/tillr-drain/drain/outsidework_test.go`](../../tools/tillr-drain/drain/outsidework_test.go) (`TestMidRunSurfaceContinueAnswersInTurnWithoutEndingSession`, `TestTwoWorkersSelfBlockingOnSamePrerequisiteShareOneBlockerAndAutoResume`, `TestSurfaceBlockRejectsTransitiveCycleAndChainDepthWithoutParking`, `TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem`, `TestPostCompletionOutsideWorkBatchesToTriageAgent`).
- **Drain architecture boundary:** [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) (`TestArchitecture`).

---

## 5. Fit with standing principles

- **[Landing Principle 5 - Only verdicts charge](../design/landing-principles.md#5-only-verdicts-charge):** Neither `surface-and-continue` (including `pending-triage`, triage failures, or malformed footers) nor `surface-and-block-self` charges a worker fault, failure, or refusal.
- **[Landing Principle 7 - Surface parked work](../design/landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report):** Self-blocked items, surfaced prerequisites, `saved_ref` snapshots, and `pending-triage` reports are projected on `tillr drain why`, `tillr item show`, `tillr item outside-work list`, `tillr view run`, and Observatory.
- **[Landing Principle 16 - Settle inside tillr](../design/landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr):** Replaces silent lane hammering, manual report-reading/refiling, and lane-side shell helpers that violate the store deny-list.

---

## 6. Why it's this way

On 2026-12-01, the owner established the two-choice requirement:

> "did we file somethign to let lanes surface things tha tneed work? they should have twp choices, curface and continue, or surface and block themselves on the item. we have too many situations where lanes have no 'out' when they see things that are broken and they are just then forced to hammer their head against a wall, with their hammering hidden from sight"
> - Owner direction, 2026-12-01

Owner rulings [`OQ-OW1`](#OQ-OW1)–[`OQ-OW4`](#OQ-OW4) settled the policy questions below; every mechanism row [`D-OW1`](#D-OW1)–[`D-OW8`](#D-OW8) is a **designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

| ID | Ruling / Decision |
| :--- | :--- |
| <a id="OQ-OW1"></a>[`OQ-OW1`](#OQ-OW1) | **Owner ruling (2026-12-01, owner):** No per-run or queue-wide numeric filing cap: *"let them file as many as they need to, but batch them up somehow and send them to a triage agent to dedupe and file the appropriate number. probably should wait until after the item is done to triage ones that were filed without blocking on their completion."* |
| <a id="OQ-OW2"></a>[`OQ-OW2`](#OQ-OW2) | **Owner ruling (2026-12-01, owner):** Route worker-surfaced reports *"to the triage queue, and let the triage prioritize or the whale or both"* rather than directly to the back of the regular build queue. |
| <a id="OQ-OW3"></a>[`OQ-OW3`](#OQ-OW3) | **Owner ruling (2026-12-01, owner; moot under [`OQ-OW1`](#OQ-OW1)):** *"no cap, so no answer."* Removing numeric filing caps leaves self-blocking prerequisites uncapped (cycle detection and `max_block_chain_depth` still apply, and self-blocking prerequisites file immediately without waiting for the blocked item to finish). |
| <a id="OQ-OW4"></a>[`OQ-OW4`](#OQ-OW4) | **Owner ruling (2026-12-01, owner - Option A):** Resume from a clean checkout of updated main and point the worker to the saved snapshot (`refs/tillr/ended/<run-id>`) in `{{FACTS}}` so the worker avoids stale merge conflicts while keeping partial work easy to inspect and reuse. |
| <a id="D-OW1"></a>`D-OW1` | **Designer's decision (2026-12-01, implementing the owner direction; overturnable by owner):** Expose one repo- and language-agnostic `OutsideWorkEntry` contract mid-run (`surface_work` with `mode: "continue" \| "block"` over `landing-offer.json` / `landing-answer.json`) and at run end (`outside_work` on `land` and `no_change`, plus `OUTSIDE-WORK:` and `SURFACE-BLOCK:` footers), excluded on `obstacle`, with zero fault charge. |
| <a id="D-OW2"></a>`D-OW2` | **Designer's decision (2026-11-30, from an operator request; overturnable by owner):** `tillr-drain` (`tools/tillr-drain/internal/outsidework/`, `// tillr-arch: layer=0`) is the sole writer, running `RequestWorkflowCheck` before `store.WriteTx` and settling via `item.RecordOutsideWork` -> `item.FileRequest`; lane workers never touch `.tillr/`. |
| <a id="D-OW3"></a>`D-OW3` | **Designer's decision (2026-12-02; overturnable by owner):** Keep worker outside-work provenance in a dedicated `item_followups` table in `tools/tillr-item/item/followups.go`, leaving `request_amendment_deferrals` and its closing/release/gap rules untouched. |
| <a id="D-OW4"></a>`D-OW4` | **Designer's decision (2026-12-01; overturnable by owner):** Deduplicate inside `BEGIN IMMEDIATE` `store.WriteTx` by idempotent `(source_run_id, origin_kind, entry_hash)` and open-item `M1` (`dedup_key`) -> `M2` (normalized title) -> `M3` (trimmed `words` digest), excluding closed/landed items and `source_item_id`, and append a provenance trailer to `RequestFiling.Words` so post-close regressions never collide on `words_hash`. |
| <a id="D-OW5"></a>`D-OW5` | **Designer's decision (2026-12-02, implementing [`OQ-OW1`](#OQ-OW1) and [`OQ-OW2`](#OQ-OW2); overturnable by owner):** Retire numeric `max_per_run` and `max_open` filing caps, capture non-duplicate `mode = "continue"` reports as `pending-triage`, and dispatch one post-completion `SeatTriage` batch run per finished item outside build lanes, with stale-claim recovery and direct `tillr item outside-work file\|dismiss` operator actions. |
| <a id="D-OW6"></a>`D-OW6` | **Designer's decision (2026-12-02; overturnable by owner):** Pin multi-worker deduplication, shared-prerequisite self-blocking + clean-checkout `saved_ref` auto-resume, transitive cycle/depth refusal, uncapped mid-run `surface-and-continue`, post-completion `SeatTriage` batching, and `TestArchitecture` via the named tests in [§4](#4-verification-tests-d-ow6). |
| <a id="D-OW7"></a>`D-OW7` | **Designer's decision (2026-12-02, implementing the owner direction and [`OQ-OW3`](#OQ-OW3)/[`OQ-OW4`](#OQ-OW4); overturnable by owner):** File `mode = "block"` immediately with no numeric cap subject to non-self-block, transitive BFS cycle detection across `item_edges` + `items.waiting_on`, and `max_block_chain_depth`, wire `blocked_by` + `waiting_on`, snapshot partial work to `refs/tillr/ended/<run-id>`, promote via `promoteBlockers`, and auto-resume onto a clean checkout with `saved_ref` in `{{FACTS}}`. |
| <a id="D-OW8"></a>`D-OW8` | **Designer's decision (2026-12-02; overturnable by owner):** Project surfaced items, pending triage batches, self-blocked links, and `saved_ref` across `tillr drain why`, `tillr item show`, `tillr item outside-work list [--pending]`, `tillr view run`, and Observatory (`QueueRail.tsx`, `ItemDetailPane.tsx`). |
