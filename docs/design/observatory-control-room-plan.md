---
title: "Observatory Control Room - Companion Build Plan"
status: accepted
stage: DECIDED
created: 2026-12-05
updated: 2026-12-22
tags: [design, tillr, observatory, view, drain, ux, plan]
depends-on:
  - observatory-control-room.md
  - ../reference/observatory-redesign.md
  - ../reference/whale-operating-model-and-alert-escalation.md
  - ./tillr-hosted-ci-watch.md
planning-actions: none
summary: "Companion build plan for observatory-control-room.md declaring eight build tasks (ocr1 through ocr8) covering the four upstream tillr contracts and the in-place Human Control Room UI cutover plus a final design-seat graduation task (ocr9) with zero open questions."
vantage:
  status-chip: true
---

# Observatory Control Room - Companion Build Plan

**Design:** [`observatory-control-room.md`](./observatory-control-room.md)
**Tree surveyed at:** `9eecaeca` (2026-12-05)

All three open questions in [`observatory-control-room.md`](./observatory-control-room.md#decision-ledger) ([`OQ-OCR1`](./observatory-control-room.md#decision-ledger) through [`OQ-OCR3`](./observatory-control-room.md#decision-ledger)) were ruled by the owner as Option A on 2026-12-04. Tasks `ocr1` through `ocr9` wait on zero open questions (`Waits on questions: none`).

## Ground truth on HEAD

- **`items.roadmap_milestone` already exists, `category` does not:** [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), and [`tools/tillr-item/item/stored.go`](../../tools/tillr-item/item/stored.go) already store and project `roadmap_milestone`; `items` has no `category` column yet.
- **No per-pass slot capacity event exists yet:** `tillr-drain` records per-item hold decisions via `recordPassDecision` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) and pass timing via `recordPassTiming`, but emits no `drain.capacity` slot-idle summary.
- **`holdrules` is a leaf package imported by `tillr-view`:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) maps every exported `Reason` constant to `Rule{Class, Where, Mover, HandlerKind, HandlerID}` (enforced by `TestEveryReasonConstantHasAHoldRule`), with no `HumanPhrase` field yet.
- **Hosted CI events are already projected in `tillr-view`:** [`tools/tillr-view/hosted_ci_status_test.go`](../../tools/tillr-view/hosted_ci_status_test.go) and [`tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx`](../../tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx) (`HostedCiPill`) already read `drain.ci-run` events into `SnapshotData.hosted_ci`; the Control Room reuses that projection directly.
- **Current web shell is a flat 12-item nav:** [`tools/tillr-view/web/src/components/ObservatoryShell.tsx`](../../tools/tillr-view/web/src/components/ObservatoryShell.tsx) renders 12 flat top-level routes (`Home`, `Items`, `Alerts`, `Graph`, `Passes`, `Runs`, `Performance`, `Trunk`, `Questions`, `Designs`, `Roadmap`, `Admin`), and [`tools/tillr-view/web/src/App.tsx`](../../tools/tillr-view/web/src/App.tsx) dispatches them via History API routing in [`tools/tillr-view/web/src/models/route.ts`](../../tools/tillr-view/web/src/models/route.ts).

## Map and traps

- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new non-test `.go` files under `tools/tillr-drain/drain/` (`drainAllowlist`), add zero fields or mutexes to `struct Loop`, and place new drain domain logic in a leaf `tools/tillr-drain/internal/<pkg>/` package with a `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`.
- **View architecture and HTTP contract rules ([`tools/tillr-view/architecture_test.go`](../../tools/tillr-view/architecture_test.go) and [`tools/tillr-view/contract_test.go`](../../tools/tillr-view/contract_test.go)):** Leaf packages under `tools/tillr-view/internal/*` must not import `github.com/mschulkind-oss/tillr-view` or sibling `internal/*` packages. Any new HTTP route registered in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) must also be declared in [`tools/tillr-view/contract/provides`](../../tools/tillr-view/contract/provides).
- **Observatory safety invariants ([`D-OCR6`](./observatory-control-room.md#decision-ledger)):** `tillr-view` opens `.tillr/state.db` strictly read-only (`store.OpenRead`, single snapshot per request), delegates `--write` mutations only to `tillr-item` subprocesses, strips all USD prices (`priceless.go`), encodes status three ways (color, symbol, word), and freezes all updates honestly on Pause.
- **Zero tillr jargon in Tier 1 ([`D-OCR2`](./observatory-control-room.md#decision-ledger), [`D-OCR3`](./observatory-control-room.md#decision-ledger)):** Tier 1 copy and labels never show `pass`, `dispatch`, `settling`, `epistemic_state`, `unobserved_seam`, `lane_copy`, or `operator_next`, and never lead a row with a raw item slug.
- **Candidate size ceiling and formatting:** Keep every task well within the 27-file `DefaultCandidateSizeLimits` ceiling (`tools/tillr/settings/settings.go`), and run `just format` and `just pack-sync` on every Go-touching slice.

## Tasks

### Task ocr1: Add closed `category` column on `items` in `tillr-item` and project it in `tillr-view`

Implement [`OQ-OCR1`](./observatory-control-room.md#decision-ledger) ([§5.1](./observatory-control-room.md#51-work-category-and-roadmap-milestones)) across [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), [`tools/tillr-item/item/stored.go`](../../tools/tillr-item/item/stored.go), and [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go) / [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go). Register the additive `category` column (`feature`, `fix`, `doc`, `maintenance`) on `items`, populate it deterministically at filing and sync time in `tillr-item` (with a deterministic fallback for legacy rows whose `category` is empty), and expose both `category` and `roadmap_milestone` on `tillr-view` item payloads without requiring any backfill migration.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr-store test ./... && go -C tools/tillr-view test . -run 'TestStatus|TestContract' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-item/schema/schema.go` registers `category TEXT NOT NULL DEFAULT ''` on `items` (matching `roadmap_milestone`), and `tools/tillr-item/item/apply.go` validates and persists the closed vocabulary (`feature`, `fix`, `doc`, `maintenance`) while rejecting unknown non-empty category values.
  - **c2:** `tillr-item` filing and sync paths classify items deterministically (`fix` for trunk fixers and defect items, `doc` for documentation/design-only tasks, `maintenance` for chore/refactor/gate-perf/infra tasks, `feature` for feature work) and provide a deterministic read-time fallback for historical rows with empty `category`.
  - **c3:** `tillr-view` projects `category` and `roadmap_milestone` (with operational labels `Fixer`, `Request`, or `Unmilestoned` for non-roadmap items) on item and landing payloads, verified by unit tests on both new and legacy rows; `just format` and `just pack-sync` pass.

### Task ocr2: Emit change-only per-pass slot capacity attribution (`drain.capacity`) in `tillr-drain`

Implement the slot-capacity contract in [`D-OCR5`](./observatory-control-room.md#decision-ledger) ([§5.2](./observatory-control-room.md#52-per-pass-slot-capacity-attribution)) by adding a new leaf package `tools/tillr-drain/internal/capacity/` (with `// tillr-arch:` header in `doc.go`) and wiring it thinly into [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go). At the end of each planning pass, compute `lane_cap`, `active_ordinary`, `active_express`, and `idle_reasons` summing to `lane_cap - active_ordinary` over the closed key set (`trunk_repair_lock`, `path_fence`, `dependency_wait`, `owner_wait`, `backend_alarm`, `no_eligible_work`, `other`), emitting a lightweight `drain.capacity` event only when counts or reason attributions change from the previously recorded summary.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-drain/internal/capacity/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/capacity/... && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/capacity/` computes `lane_cap`, `active_ordinary`, `active_express`, and `idle_reasons` over the exact closed key set (`trunk_repair_lock`, `path_fence`, `dependency_wait`, `owner_wait`, `backend_alarm`, `no_eligible_work`, `other`), guaranteeing `sum(idle_reasons) == max(0, lane_cap - active_ordinary)` in every pass state.
  - **c2:** `tillr-drain` emits `drain.capacity` only when the computed summary differs from the last recorded `drain.capacity` event (preventing idle-loop event spam), while adding zero new non-test `.go` files under `tools/tillr-drain/drain/` and zero fields or mutexes to `struct Loop`.
  - **c3:** Unit tests in `tools/tillr-drain/internal/capacity/` cover all seven idle reason keys, change-only suppression, and full-utilization (`0` idle) passes; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ocr3: Add plain-English hold phrases to `holdrules` and build deterministic anomaly detector

Implement [`D-OCR3`](./observatory-control-room.md#decision-ledger) ([§5.4](./observatory-control-room.md#54-plain-english-reason-and-anomaly-layer)) across [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/holdrules/holdrules_test.go`](../../tools/tillr-drain/holdrules/holdrules_test.go), [`tools/tillr-drain/drain/why_retry_lane_test.go`](../../tools/tillr-drain/drain/why_retry_lane_test.go), and a new leaf package `tools/tillr-view/internal/anomalies/`. Add a required plain-English `HumanPhrase` to every `holdrules.Rule` (zero internal jargon, keeping raw reason codes attached for Tier 2), update `TestOperatorRetryReasonAndHistoricalHoldRule` in `tools/tillr-drain/drain/why_retry_lane_test.go` so it checks `holdrules.For("harness-refused")` fields rather than whole-struct equality against a partial `holdrules.Rule` literal lacking `HandlerKind`, `HandlerID`, and `HumanPhrase` (which otherwise fails `go-affected`), and implement a deterministic anomaly detector returning typed plain-English anomaly rows for Pulse.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-view/internal/anomalies/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./holdrules/... && go -C tools/tillr-drain test ./drain -run '^TestOperatorRetryReasonAndHistoricalHoldRule$' && go -C tools/tillr-view test . -run '^TestArchitecture$' && go -C tools/tillr-view test ./internal/anomalies/... && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Every entry in `holdrules.Rules` (and `holdrules.Unknown`) carries a non-empty plain-English `HumanPhrase` free of banned Tier 1 jargon (`pass`, `dispatch`, `settling`, `epistemic_state`, `unobserved_seam`, `lane_copy`, `operator_next`), enforced by automated tests in `tools/tillr-drain/holdrules/holdrules_test.go`, and `TestOperatorRetryReasonAndHistoricalHoldRule` in `tools/tillr-drain/drain/why_retry_lane_test.go` is updated to assert `Class`, `Where`, `Mover`, `HandlerKind`, `HandlerID`, and non-empty `HumanPhrase` on `holdrules.For("harness-refused")` instead of whole-struct equality against a partial `holdrules.Rule` literal.
  - **c2:** `tools/tillr-view/internal/anomalies/` (obeying `tools/tillr-view/architecture_test.go` leaf isolation) detects all five anomaly classes deterministically: long-running fixer (`> 30m` configurable default), wheel-spinning item (`>= 3` failed/aborted attempts), retry loop (`>= 5` consecutive retries on the same base/reason), priority inversion (lower-priority item active while a higher-priority item is `ready` for `>= 2` consecutive passes), and unmapped hold (any recorded reason missing from `holdrules`).
  - **c3:** Unit tests verify each anomaly class, boundary thresholds, plain-English headline formatting, and direct deep-link target (`item_id` or `run_id`); `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ocr4: Build shared Control Room Go projection and `GET /api/v1/control-room` endpoint in `tillr-view`

Implement [`D-OCR5`](./observatory-control-room.md#decision-ledger), [`D-OCR6`](./observatory-control-room.md#decision-ledger), [`D-OCR7`](./observatory-control-room.md#decision-ledger), [`D-OCR8`](./observatory-control-room.md#decision-ledger), and [`OQ-OCR3`](./observatory-control-room.md#decision-ledger) ([§3.1](./observatory-control-room.md#31-pulse---is-the-system-healthy-and-what-needs-me), [Section 3.1a](./observatory-control-room.md#31a-alerts--handling-alerts---are-alerts-being-fixed-or-ignored), [§5.3](./observatory-control-room.md#53-native-efficiency-and-queue-trend-projections), [§5.5](./observatory-control-room.md#55-hosted-ci-integration)) in [`tools/tillr-view/`](../../tools/tillr-view/) (`serve.go`, `contract/provides`, and `control_room.go`). Compute multi-window throughput, queue-depth trends, scaling/efficiency metrics, three-part OQ runway, plain-English alert handling, latest slot-capacity breakdown, hosted CI summary, and anomalies once in Go inside `tillr-view` for `GET /api/v1/control-room` (extracting an importable Go package for `tillr-view` CLI subcommands and `tillr operator brief` is deferred to a follow-up).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ocr1, ocr2, ocr3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'TestControlRoom|TestContract|TestArchitecture|TestPriceless' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `GET /api/v1/control-room` is registered in `tools/tillr-view/serve.go` and `tools/tillr-view/contract/provides`, runs strictly read-only (`store.OpenRead`, single snapshot per request), and emits zero USD price fields (`priceless.go` tests pass).
  - **c2:** The projection computes `1h`, `24h`, `48h`, and `7d` throughput rows (landings split by `feature`/`fix`/`doc`/`maintenance`, items added, net queue change `start → now`), hourly queue-depth trend buckets (`24h`, `48h`, `7d`), and `24h`/`7d` efficiency metrics (load-invariant gate CPU median and over-budget rate, spend goodput, wheel-spin rate, rebase/rejudge contention) - each carrying its sample size and marking incomplete windows `partial: true` rather than fabricating `0`.
  - **c3:** The projection computes the three-part OQ runway (`before_first_skip`, `current_milestone_ready`, `total_queue_ready`, total held on open rulings, highest-impact blocker + Vantage link, explicit `vantage_unavailable` flag when the Vantage index cannot be read), plain-English alert handling rows (`Being fixed`, `Fix queued`, `Triaging`, `Unhandled` with age and linked fix item title/state), latest `drain.capacity` slot attribution, `drain.ci-run` hosted CI summary, and `anomalies` from `ocr3`.
  - **c4:** Tests verify populated stores, empty/fresh stores (explicit zeroed state, no `NaN`), historical stores missing `category` or `drain.capacity` (`partial: true` fallback), and unreadable-store `503` refusal; `TestContract`, `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ocr5: Replace top navigation with three-destination Control Room shell, Internals menu, and route cutover

Implement [`D-OCR1`](./observatory-control-room.md#decision-ledger), [`D-OCR4`](./observatory-control-room.md#decision-ledger), [`D-OCR6`](./observatory-control-room.md#decision-ledger), and [`OQ-OCR2`](./observatory-control-room.md#decision-ledger) ([§3](./observatory-control-room.md#3-tier-1-the-default-human-control-room), [§4](./observatory-control-room.md#4-tier-2-on-demand-implementation-drill-down)) across [`tools/tillr-view/web/src/components/ObservatoryShell.tsx`](../../tools/tillr-view/web/src/components/ObservatoryShell.tsx), [`tools/tillr-view/web/src/App.tsx`](../../tools/tillr-view/web/src/App.tsx), [`tools/tillr-view/web/src/models/route.ts`](../../tools/tillr-view/web/src/models/route.ts), and [`tools/tillr-view/web/src/models/queries.ts`](../../tools/tillr-view/web/src/models/queries.ts). Replace the flat 12-item header navigation in place with the three primary Control Room destinations plus the subtle `Internals ▾` dropdown while preserving every Tier 2 forensic route and deep link.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ocr4
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web run typecheck && npm --prefix tools/tillr-view/web run test -- route home-shell observatory pause`
- **Criteria:**
  - **c1:** `ObservatoryShell` renders exactly three primary navigation links (`Pulse` → `/`, `Queue` → `/queue`, `Trunk` → `/trunk`, hiding `Trunk` on non-landing stores) plus a subtle `Internals ▾` menu linking to Tier 2 surfaces (`/performance`, `/runs`, `/internals/passes`, `/internals/graph`, `/internals/alerts`, `/internals/designs`, `/internals/admin`) and the existing live/paused/refresh controls.
  - **c2:** `App.tsx` routes `/queue` to the Queue screen, redirects `/items` → `/queue` and `/questions` → `/queue?tab=owner-blocked` in place, serves `/internals/{passes,graph,alerts,designs,admin}` alongside legacy `/passes`, `/graph`, `/designs`, and `/admin` deep links, and preserves `/run/<id>`, `/lane/<id>`, `/performance`, and `/check/<id>` unchanged.
  - **c3:** A shared Tier 1 partial/estimated indicator component (`~` or muted chip with hover explanation) collapses provenance noise for Tier 1 while full seven-state `EpistemicBadge` badges continue rendering in Tier 2; `useControlRoomQuery` integrates with WebSocket invalidation and honest Pause freezing; typecheck and Vitest suites pass.

### Task ocr6: Build single-viewport Pulse (`/`) and plain-English Alerts & Handling (`/alerts`) screens

Implement [`D-OCR1`](./observatory-control-room.md#decision-ledger), [`D-OCR2`](./observatory-control-room.md#decision-ledger), [`D-OCR3`](./observatory-control-room.md#decision-ledger), [`D-OCR7`](./observatory-control-room.md#decision-ledger), [`D-OCR8`](./observatory-control-room.md#decision-ledger), [`D-OCR9`](./observatory-control-room.md#decision-ledger), and [`OQ-OCR3`](./observatory-control-room.md#decision-ledger) ([§3.1](./observatory-control-room.md#31-pulse---is-the-system-healthy-and-what-needs-me), [Section 3.1a](./observatory-control-room.md#31a-alerts--handling-alerts---are-alerts-being-fixed-or-ignored), [§6](./observatory-control-room.md#6-completeness-failure-modes-concurrency-and-degenerate-states)) across [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx), [`tools/tillr-view/web/src/components/AlertsPage.tsx`](../../tools/tillr-view/web/src/components/AlertsPage.tsx), and [`tools/tillr-view/web/src/styles.css`](../../tools/tillr-view/web/src/styles.css).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ocr5
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web run typecheck && npm --prefix tools/tillr-view/web run test -- home alerts hosted-ci unreadable-store-header`
- **Criteria:**
  - **c1:** Pulse (`/`) renders a single-viewport summary with zero full tables across three rows of clickable executive cards: System Health Row (`Trunk & Push` with optional `CI: passing / failing (<workflow>)` chip hidden when unconfigured, `Capacity & Bottleneck` with `Active / Cap` and one-line idle breakdown, `Alerts & Backends` turning red when any alert is unhandled), Attention Row (`OQ Runway & Owner Blockers` showing the three-part runway + highest-impact blocker + **Open Vantage ↗** without mirroring Vantage's full backlog, and `Active Work & Anomalies`), and Outcomes Row (`Throughput & Queue` tabular-numerals grid across `1h`/`24h`/`48h`/`7d` with zero sparklines, and `Speed & Efficiency` across `24h`/`7d`).
  - **c2:** Alerts & Handling (`/alerts`) leads each active alert with its plain-English handling state (`Being fixed`, `Fix queued`, `Triaging`, or red `Unhandled · <age>`), plain-English condition summary with muted raw rule ID, and linked fix item's plain-English title clicking through to `/item/<id>` (or an explicit *"No fix item linked"* warning).
  - **c3:** Empty/fresh stores render explicit healthy empty copy (zero blank panels or `NaN`), missing Vantage index renders an explicit warning banner instead of claiming *"Nothing waiting on you"*, status encodes three ways (color, symbol, word), Tier 1 copy contains zero banned tillr jargon, and Vitest tests cover every card, click-through, and degenerate state.

### Task ocr7: Build plain-English Queue & Priorities (`/queue`) and Trunk & Releases (`/trunk`) screens

Implement [`D-OCR2`](./observatory-control-room.md#decision-ledger), [`D-OCR3`](./observatory-control-room.md#decision-ledger), [`D-OCR6`](./observatory-control-room.md#decision-ledger), [`OQ-OCR1`](./observatory-control-room.md#decision-ledger), [`OQ-OCR2`](./observatory-control-room.md#decision-ledger), and [`OQ-OCR3`](./observatory-control-room.md#decision-ledger) ([§3.2](./observatory-control-room.md#32-queue--priorities-queue---are-we-building-the-right-things-in-the-right-order), [§3.3](./observatory-control-room.md#33-trunk--releases-trunk---is-main-safe-and-whats-shipping)) across [`tools/tillr-view/web/src/components/ItemsPasses.tsx`](../../tools/tillr-view/web/src/components/ItemsPasses.tsx) and [`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ocr5
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web run typecheck && npm --prefix tools/tillr-view/web run test -- items-passes trunk place idea`
- **Criteria:**
  - **c1:** Queue & Priorities (`/queue`) renders a Milestone Burn-Down Strip grouped by `roadmap_milestone` in roadmap order (plus `Fixers`, `Requests`, and `Unmilestoned`) showing queued, running, blocked, and 24h landed counts, followed by an ordered work list leading with plain-English titles (muted secondary IDs), category badges (`Feature`, `Fix`, `Doc`, `Maintenance`), plain-English states (`Running`, `Waiting`, `Blocked`, `Needs you`, `Failing`, `Landed`), and plain-English skip reasons from `holdrules.HumanPhrase`.
  - **c2:** Queue & Priorities provides the four filter tabs (`Active Queue`, `Owner-Blocked` with **Open in Vantage ↗** handoff, `Blocked / Stuck`, `Recently Landed`), preserves row-stability while scrolling or focusing, and keeps `--write` priority reorder and new-idea controls backed by `tillr-item` subprocesses.
  - **c3:** Trunk & Releases (`/trunk`) renders the Trunk & Proof Banner (local green/red, current heavy-proof commit + elapsed time vs. median, failing test names, active trunk fixer link, push lag to `origin/main`, and compact `CI: passing / failing (<workflow>)` chip when `drain.ci-run` events exist) above a chronological Landing Stream leading with each item's plain-English title, category badge, post-landing check outcome, and commit/landing link; typecheck and Vitest suites pass.

### Task ocr8: Rebuild Item Story (`/item/<id>`), verify Tier 2 forensic drill-downs, and run full web and Go verification

Implement [`D-OCR1`](./observatory-control-room.md#decision-ledger), [`D-OCR2`](./observatory-control-room.md#decision-ledger), [`D-OCR3`](./observatory-control-room.md#decision-ledger), [`D-OCR4`](./observatory-control-room.md#decision-ledger), [`D-OCR6`](./observatory-control-room.md#decision-ledger), and [`D-OCR10`](./observatory-control-room.md#decision-ledger) ([§3.4](./observatory-control-room.md#34-item-story-itemid---whats-the-full-story-on-this-piece-of-work), [§4](./observatory-control-room.md#4-tier-2-on-demand-implementation-drill-down), [§6](./observatory-control-room.md#6-completeness-failure-modes-concurrency-and-degenerate-states)) across [`tools/tillr-view/web/src/components/ItemRunPages.tsx`](../../tools/tillr-view/web/src/components/ItemRunPages.tsx) and [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), verify all Tier 1 → Tier 2 forensic transitions, and run the frontend production build, Vitest suite, and targeted `tools/tillr-view` Go checks (with the full `tools/tillr-view` Go suite running in the landing gate). Advancing the design and plan documents to `stage: BUILT` is owned by [`ocr9`](#task-ocr9-graduate-observatory-control-room-design-and-companion-plan-to-stage-built) on the `design` seat after `ocr8` lands, so this `build`-seat task makes no edits under `docs/design/` (`D-DP2`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ocr6, ocr7
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web run build && npm --prefix tools/tillr-view/web run test && go -C tools/tillr-view test -timeout 60s . -run 'TestControlRoom|TestContract|TestArchitecture|TestAfterEdgeSnapshotAndItemDetailProjection' && go -C tools/tillr-view test -timeout 60s ./internal/anomalies -run '^TestDetect' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Item Story (`/item/<id>`) renders a plain-English header (title, milestone/operational band, category badge, plain-language state, muted copyable item ID), a one-sentence *Why It's Here* summary naming prerequisite items by title (including prerequisites closed without landing), a Scope & Criteria section with design document metadata + **Open in Vantage ↗** button and criteria checklist explicitly marking worker self-reports as *claimed, not yet verified*, and a compact Attempt History timeline clicking directly into Tier 2 Run Forensics (`/run/<id>`).
  - **c2:** All Tier 1 → Tier 2 forensic drill-downs work with full seven-state epistemic provenance intact: run-scoped Pulse anomalies (`long_running_fixer` with a `run_id`) open Tier 2 Run Forensics (`/run/<id>`) directly while item-scoped Pulse anomalies (`wheel_spinning`, `retry_loop`, `priority_inversion`, `unmapped_hold`, or a fixer without a `run_id`) open Item Story (`/item/<id>`, with `/queue` fallback when `deep_link` is empty); the Pulse Speed & Efficiency card (already linked to `/performance` via `<a href="/performance">` in `Home.tsx`) opens `/performance` (and checks link to `/check/<id>`); any attempt on Item Story opens `/run/<id>`; lane and run rows on **Internals ▾ → Runs** (`/runs`) open `/lane/<id>` and `/run/<id>`; all `/internals/*` routes remain reachable from **Internals ▾**; and Pause freezes both WebSocket invalidations and polling across all screens.
  - **c3:** `npm --prefix tools/tillr-view/web run build`, `npm --prefix tools/tillr-view/web run test`, targeted Go checks (`go -C tools/tillr-view test -timeout 60s . -run 'TestControlRoom|TestContract|TestArchitecture|TestAfterEdgeSnapshotAndItemDetailProjection'` and `go -C tools/tillr-view test -timeout 60s ./internal/anomalies -run '^TestDetect'`, with the full `tools/tillr-view` Go suite reserved to the landing gate because the lane `go` shim refuses unscoped `go test ./...`), `just format`, and `just pack-sync` all pass; leave `docs/design/observatory-control-room.md` and this companion plan untouched in `ocr8` (their `stage: BUILT` graduation runs on the `design` seat in `ocr9` after `ocr8` lands, per `D-DP2`).

### Task ocr9: Graduate Observatory Control Room design and companion plan to stage: BUILT

After `ocr8` lands on trunk, verify that the rebuilt Item Story (`/item/<id>`) and Tier 2 drill-downs are present on `HEAD`, then advance [`docs/design/observatory-control-room.md`](./observatory-control-room.md) and [`docs/design/observatory-control-room-plan.md`](./observatory-control-room-plan.md) to `stage: BUILT`. This task runs on the `design` seat because `CarriesDesignDocumentRule` (`tools/tillr-drain/internal/stager/stage.go`, enforcing `D-DP2`) forbids `build`, `edit`, `docs`, `test-write`, and `tricky` seats from editing design documents under `docs/design/`.

- **Seat:** design
- **Workflow:** scouted-design@v1
- **After:** ocr8
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate scratch && sh tools/gate/provenance.sh HEAD~1 HEAD && tools/gate/repo-gate citations HEAD~1 HEAD && tools/gate/repo-gate documents HEAD~1 HEAD`
- **Criteria:**
  - **c1:** Confirm `ocr8`'s Item Story rebuild and Tier 2 drill-downs are present on `HEAD`, then update `docs/design/observatory-control-room.md` (`stage: BUILT`, `stage-since`, `updated`, `next`, and the `**Status:**` line) and `docs/design/observatory-control-room-plan.md` (`stage: BUILT`, `updated`) so no pre-build status or next-step prose remains and no branch-only SHAs or scratch paths are cited.
  - **c2:** `tools/gate/repo-gate scratch`, `sh tools/gate/provenance.sh`, `tools/gate/repo-gate citations`, and `tools/gate/repo-gate documents` all exit `0`.
