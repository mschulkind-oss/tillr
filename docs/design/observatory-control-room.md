---
title: "Observatory Control Room: Human-First Introspection with On-Demand Drill-Down"
status: accepted
stage: DECIDED
stage-since: 2026-12-04
updated: 2026-12-22
tags: [tillr, observatory, view, drain, ux, design]
summary: "Top-down redesign of the tillr observatory around two tiers - a plain-English human control room answering the operational questions currently asked of the whale, and an on-demand implementation drill-down - plus the upstream tillr contracts (work categories alongside existing roadmap milestones, slot-level idle attribution, native efficiency and queue-trend rollups, and plain-English reason translation) needed to power it truthfully."
next: "Complete the remaining companion-plan tasks in observatory-control-room-plan.md: ocr8 (Item Story rebuild, Tier 2 drill-down verification, and web/Go verification on the build seat) followed by ocr9 (advancing both documents to stage: BUILT on the design seat under D-DP2)."
depends-on:
  - ../reference/observatory-redesign.md
  - ../reference/whale-operating-model-and-alert-escalation.md
  - ./tillr-hosted-ci-watch.md
vantage:
  status-chip: true
---

# Observatory Control Room: Human-First Introspection with On-Demand Drill-Down

**Status:** 2026-12-22, still `DECIDED` and partially built. All three open questions ([`OQ-OCR1`](#decision-ledger) through [`OQ-OCR3`](#decision-ledger)) were ruled by the owner as Option A on 2026-12-04. The four upstream contracts and the Pulse, Alerts, Queue, and Trunk Control Room surfaces are present in the tree; the companion plan's remaining build task, `ocr8` (Item Story cutover, Tier 2 drill-down verification, and web/Go verification on the `build` seat), remains unbuilt, followed by `ocr9` (advancing both documents to `stage: BUILT` on the `design` seat under `D-DP2`), so this document must not advance to `BUILT` yet.

> **In short.** The pre-cutover observatory exposed tillr's internal tables, raw item slugs, and implementation jargon as flat peer pages, forcing the owner to ask the whale routine operational questions instead of reading the screen. This design replaces that layout with a two-tier architecture: a four-view **Human Control Room** in plain English by default, backed by **On-Demand Implementation Drill-Down** for forensics, plus four small upstream tillr contracts so capacity bottlenecks, roadmap milestones, efficiency trends, and anomalies are computed natively once rather than scripted in whale sessions.

**Why it matters.** Across ~280+ human turns in the workspace's whale sessions, the owner repeatedly interrupted the coordinating agent to ask the same seven operational questions - trunk green/red status and push lag, real feature vs. fixer velocity, priority-tier execution, idle-lane root causes, owner-blocked items in plain English, backend/alert health, and stuck-fixer anomalies - because the observatory buried or omitted them behind internal IDs and machinery terms.

**The shape.** Four default Tier 1 surfaces (`Pulse`, `Queue & Priorities`, `Trunk & Releases`, `Item Story`) replace the flat primary navigation, while existing forensic surfaces (`Run Forensics`, `Lane Live View`, `Gate & Efficiency`, `Loop & Store Internals`) remain reachable through contextual links and a secondary internals menu. Upstream, `tillr-drain` records a per-pass slot-capacity summary, `items` carry a clean category and repository `roadmap_milestone`, and `tillr-view` computes queue trends, scaling metrics, and plain-English reason translations in one native Go projection served at `GET /api/v1/control-room`. Extraction for `tillr-view` CLI subcommands and shared use by the independently implemented `tillr operator brief` is deferred to a follow-up; this cutover does not require either command to stop using its existing read model.

**Cost.** One lightweight per-pass capacity record in `tillr-drain`, additive category projection on items alongside the existing roadmap milestone, and a native Go rollup projection in `tillr-view` (`tools/tillr-view/control_room.go`); read-only store discipline, zero polling when idle, and zero external dependencies stay unchanged.

**Start at** [§3](#3-tier-1-the-default-human-control-room), [§5](#5-upstream-tillr-contracts-required), and [Decision Ledger](#decision-ledger).

**Reads with:** [the current observatory reference](../reference/observatory-redesign.md), [observatory truthfulness and shared primitives](../reference/observatory-design.md), [observatory actions](../reference/observatory-actions.md), [the whale operating model](../reference/whale-operating-model-and-alert-escalation.md), and [hosted CI watching](./tillr-hosted-ci-watch.md).

---

## 1. Problem and Evidence

The current observatory ([observatory redesign](../reference/observatory-redesign.md)) succeeded at building a truthful, read-only forensic layer - per-run archives, a single-axis span waterfall, WebSocket cache invalidation, and explicit provenance marks. It failed as a human-facing inspection tool for three structural reasons:

1. **Internal data model as navigation.** Human triage views (`/`, `/items`, `/trunk`, `/questions`) sit as flat peers beside tillr's internal machinery (`/passes`, `/runs`, `/designs`, `/admin`).
2. **IDs and jargon ahead of meaning.** Screens lead with opaque slugs (`item-request-82bea8c668`) and internal terms (`passes`, `dispatches`, `settling`, `unobserved_seam`, `epistemic_state`) instead of human-readable titles and outcomes.
3. **Raw rows instead of synthesis.** The UI lists every lane, every pass, and every held item, leaving the human to mentally join four pages - or ask the whale - to answer whether the system is healthy and organized right.

An audit of the workspace's Pi and Claude Code whale sessions (2026-11-27 to 2026-12-04, ~280+ human turns) showed seven recurring questions the owner asks the whale that the observatory should answer directly:

| # | Human question | What the whale had to look up |
| :--- | :--- | :--- |
| 1 | Is trunk green, why is it red, and what is holding up push/proof? | Failing test name, last green proof, active fixer duration, commits ahead of `origin/main` and `refs/tillr/green`. |
| 2 | What got done since I last looked, and is it real progress? | Recent landings split into **features vs. fixes/docs**, plus 24–48h queue-depth trend. |
| 3 | Are we working on the right priorities? | Head of queue in plain-English titles, and why lower-tier work is landing while Tier 0–1 or consumer requests wait. |
| 4 | Why are lanes idle, and is scaling paying off? | Active vs. cap (`X / Y`), slot-level reason each idle lane isn't running, load-invariant gate CPU median, spend goodput, and wheel-spin rate. |
| 5 | What is blocked on *me* vs. stuck on a bug? | Priority-ranked design questions and owner holds with full plain-English context, separated from mechanical/bug holds. |
| 6 | Why didn't automation fire, or why is it noisy? | Active backend/quota profile, skipped profiles and reset times, active deduplicated watch alerts, and whether fixers/splitters triggered. |
| 7 | When something smells off, why? | Anomalies - fixers running unusually long, repeated landing retries, or slow test shards - with a direct jump into run forensics. |

---

## 2. Design Principles and Non-Goals

### Principles

- **D-OCR1 - Two-tier progressive disclosure.** The default experience is a **Human Control Room** (4 views) scoped to what a human audits: health, priorities, progress, and decisions owed. Every implementation artifact - span waterfalls, model turns, inter-tool exchanges, planning passes, dependency graphs, raw store tables - lives in **Tier 2 Drill-Down**, reached via contextual links from Tier 1 or a secondary *Internals* menu, never competing in the primary navigation.
- **D-OCR2 - Plain English first; IDs are secondary.** Every item, decision, alert, and landing leads with its human-readable title and plain-language status. Internal IDs remain visible in muted secondary styling and linkable for copy-paste or debugging, never as the primary label.
- **D-OCR3 - Zero tillr jargon in Tier 1.** Internal machinery vocabulary (`pass`, `dispatch`, `settling`, `epistemic_state`, `unobserved_seam`, `lane_copy`, `operator_next`) does not appear in Tier 1 prose or labels. Tier 1 uses plain outcomes (`Running`, `Waiting`, `Blocked`, `Needs you`, `Failing`, `Landed`) and plain-language causes.
- **D-OCR4 - Collapse provenance noise in Tier 1, keep full rigor in Tier 2.** Truthfulness remains absolute: missing data is never shown as `0`, and worker self-reports are never shown as verdicts. In Tier 1, however, the seven-state provenance taxonomy collapses into a single clear **partial / estimated** marker (`~` or a muted warning chip with hover explanation); full seven-state provenance badges render in Tier 2 forensics.
- **D-OCR5 - Compute rollups natively once.** Every Control Room metric formerly assembled by hand (queue-depth trend, feature-vs-fixer landing split, slot-level idle attribution, load-invariant gate CPU median, spend goodput, wheel-spin rate) is computed natively in Go inside `tillr-view` (`GET /api/v1/control-room`) rather than in browser JavaScript or ad-hoc scripts. Extracting that projection into an importable Go package for `tillr-view` CLI subcommands and shared use by `tillr operator brief` is deferred to a follow-up; the independently implemented operator brief remains a separate truthful read face until then.
- **D-OCR6 - Preserve core observatory invariants.** `tillr-view` stays strictly read-only on `.tillr/state.db` (delegating `--write` actions to `tillr-item` subprocesses), strips all USD prices, encodes status three ways (color, symbol, word), and freezes the screen honestly on Pause.

### Non-Goals

- **Not a second Vantage:** Design documents are still authored, read, and answered in Vantage; Tier 1 links directly to the relevant document/question without rendering Markdown prose.
- **Not a whale replacement for autonomous repairs:** The observatory surfaces anomalies and owner actions; it does not execute repair workflows or mutate git/store state directly.
- **Not a multi-repo aggregator or auth system:** One `tillr-view serve` instance continues to serve one checkout on loopback.

---

## 3. Tier 1: The Default Human Control Room

The top navigation contains exactly **three primary destinations** (`Pulse`, `Queue`, `Trunk`) plus a subtle **Internals ▾** dropdown for Tier 2 and the existing connection/pause controls. **Item Story** (`/item/<id>`) is the fourth Tier 1 view, opened by clicking any work item.

### 3.1 Pulse (`/`) — *"Is the system healthy, and what needs me?"*

Pulse is a **single-viewport summary** - no full tables or long scrolling lists. Every panel is a tight 2–3 line executive readout that answers one question in five seconds and clicks through to its full detail view:

1. **System Health Row (3 cards):**
   - **Trunk & Push** (→ `/trunk`): Green or Red, duration in current state, failing test name if red, commits ahead of `origin/main` and `refs/tillr/green`, and hosted CI chip when configured.
   - **Capacity & Bottleneck** (→ `/queue`): `Active / Cap` lanes (e.g., `4 / 15 active`) + one-line breakdown of why idle slots are unused (e.g., *"6 trunk repair · 3 overlapping paths · 2 owner wait"*).
   - **Alerts & Backends** (→ `/alerts`): Active seat profile, quota alarms, and live alert-handling count (`N active: X being fixed, Y unhandled`) turning red whenever any alert is unhandled/ignored.
2. **Attention Row (2 summary cards):**
   - **OQ Runway & Owner Blockers** (→ `/queue?tab=owner-blocked` or **Open Vantage ↗**): Compact three-part **OQ runway** showing:
     1. **Before first skip:** ready items at the front of the queue before the first item skipped due to an open ruling (`0` when already skipping).
     2. **Current milestone:** ready items left in the active milestone before spilling to later milestones.
     3. **Total queue:** ready items left across the entire queue before lanes go idle.
     Paired with total items held on open rulings and the single highest-impact blocker; never mirrors Vantage's full backlog.
   - **Active Work & Anomalies** (→ `/queue`; each anomaly row links directly to its `/item/<id>` or `/run/<id>`, with `/queue` fallback): One-line milestone/role mix of running work (*"1 Fixer · 1 Queue & Graph · 1 Fast Tests · 1 Request"*) plus the count and headlines of auto-flagged anomalies (long-running fixers, wheel-spinning items, retry loops, milestone spillover).
3. **Outcomes Row (2 compact cards - multi-window numbers, no sparklines or single-window toggles):**
   - **Throughput & Queue** (→ `/trunk` or `/queue`): A compact tabular-numerals grid across `1h`, `24h`, `48h`, and `7d` showing landings broken down by `Features / Fixes / Docs`, items added, and net queue change (`start → now`).
   - **Speed & Efficiency** (→ Tier 2 `/performance`): Load-invariant gate CPU median, spend goodput, and wheel-spin rate across `24h` and `7d`.

### 3.1a Alerts & Handling (`/alerts`) - *"Are alerts being fixed or ignored?"*

Reached by clicking the **Alerts & Backends** card on Pulse (or the Alerts pill in navigation). Answers three questions per active alert in plain English without raw rule jargon:
1. **Handling status:** `Being fixed` (linked fix item running), `Fix queued` (linked fix item in queue), `Triaging` (triage run active), or `Unhandled · <age>` highlighted in red so ignored alerts stand out immediately.
2. **What is alerting:** Plain-English condition summary and firing duration (raw rule ID muted).
3. **Fix item:** Linked repair item's **plain-English title** and current state (clicking opens its **Item Story**), or an explicit *"No fix item linked"* warning when unhandled.

### 3.2 Queue & Priorities (`/queue`) - *"Are we building the right things in the right order?"*

Replaces `/items` and `/questions` as the primary planning audit surface:

- **Milestone Burn-Down Strip:** Counts of queued, running, blocked, and landed (24h) work grouped by the repository's own **`roadmap_milestone`** values in roadmap order (plus `Fixers` and `Requests` for non-roadmap work), making it immediately obvious whether the current milestone is moving without inventing a second tier vocabulary.
- **Ordered Work List:** Plain-English titles in true priority order, showing category badge, plain-English state, and - whenever a higher-priority item is skipped - a plain-English reason (*"Waiting on open question in [Doc Title]"*, *"Waiting on [Other Item Title]"*, *"Shares files with active lane"*).
- **Filter Tabs:** `Active Queue` (default), `Owner-Blocked` (items near the front of the queue held on an operational decision or Vantage question, with an **Open in Vantage ↗** handoff rather than mirroring all roadmap docs), `Blocked / Stuck`, and `Recently Landed`.
- **Write Controls (when `--write` is enabled):** Reorder priority and file a new idea in plain words, keeping the existing `tillr-item` subprocess contract ([observatory actions](../reference/observatory-actions.md)).

### 3.3 Trunk & Releases (`/trunk`) - *"Is main safe, and what's shipping?"*

- **Trunk & Proof Banner:** Local trunk green/red status, current heavy-proof commit and elapsed time vs. median, failing test names if red, active trunk fixer link, push lag to `origin/main`, and a compact `CI: passing / failing (<workflow>)` chip when `drain.ci-run` events exist in the store ([`OQ-OCR3`](#decision-ledger)).
- **Landing Stream:** Chronological list of landings leading with the item's plain-English title, work category (`Feature`, `Fix`, `Doc`), post-landing check outcome, and link to the commit/landing detail.

### 3.4 Item Story (`/item/<id>`) - *"What's the full story on this piece of work?"*

- **Header:** Plain-English title, repository roadmap milestone (or the operational `Fixer`, `Request`, or `Unmilestoned` grouping), category, plain-language state, and muted item ID.
- **Why It's Here:** One-sentence explanation of its current state or blocker, naming prerequisite items by title (including prerequisites closed without landing).
- **Scope & Criteria:** Human description, linked design document metadata + **Open in Vantage** button, and criteria checklist (explicitly marking worker self-reports as *claimed, not yet verified*).
- **Attempt History:** Compact timeline of attempts (started, duration, plain-English outcome, why it retried) - where clicking any attempt opens Tier 2 **Run Forensics**.

---

## 4. Tier 2: On-Demand Implementation Drill-Down

Cutover replaces `/`, `/queue` (redirecting `/items` and `/questions`), `/trunk`, `/item/<id>`, and the top navigation in place while preserving every existing forensic route under contextual Tier 1 links and the **Internals ▾** menu ([`OQ-OCR2`](#decision-ledger)):

| Surface | Reached from | Purpose |
| :--- | :--- | :--- |
| **Run Forensics** (`/run/<id>`) | Any attempt on Item Story, any run-scoped anomaly on Pulse (such as a long-running fixer with a run ID), or any lane/run row on **Internals ▾ → Runs** | Single-axis span waterfall (stages, model turns, tools, subprocesses, gate checks), wall-time split, token usage, claim audits, raw artifacts, and full 7-state epistemic provenance. |
| **Lane Live View** (`/lane/<id>`) | Any lane row on **Internals ▾ → Runs** (`/runs`) or lane links in Tier 2 views | Worker lease, current step, quiet-age warning, and live output tail. |
| **Gate & Efficiency** (`/performance`, `/check/<id>`) | Clicking the Speed & Efficiency card on Pulse (or **Internals ▾ → Performance**); individual checks link to `/check/<id>` | Load-invariant pre-gate vs. post-gate CPU trends, per-lane CPU breakdown, slow checks (P95), goodput, and wheel-spin breakdown. |
| **Loop & Store Internals** (`/internals/passes`, `/internals/graph`, `/internals/alerts`, `/internals/designs`, `/internals/admin`) | **Internals ▾** menu | Folded planning-pass ledger, dependency DAG, raw watch-alert episodes, designer session cache, and read-only SQLite table browser. |

**Anomaly and active-work drill-down routing ([`D-OCR10`](#decision-ledger); designer's decision, 2026-12-22; owner may overturn):** Consistent with [§3.1](#31-pulse---is-the-system-healthy-and-what-needs-me) and [`D-OCR9`](#decision-ledger), Pulse remains a single-viewport summary of aggregate cards without per-lane tables. Run-scoped anomalies (`long_running_fixer` with a `run_id`) link directly from Pulse to Tier 2 **Run Forensics** (`/run/<id>`). Item-scoped anomalies (`wheel_spinning`, `retry_loop`, `priority_inversion`, `unmapped_hold`, or a fixer without a `run_id`) — several of which have no single `run_id` — link to Tier 1 **Item Story** (`/item/<id>`), where every attempt opens Tier 2 **Run Forensics** (`/run/<id>`), falling back to `/queue` when `deep_link` is empty. Individual lane and worker inspection (`/lane/<id>` and active `/run/<id>` rows) lives in **Internals ▾ → Runs** (`/runs`).

---

## 5. Upstream Tillr Contracts Required

Most of the underlying data is already recorded in `.tillr/state.db` and `.tillr/loop/` and projected by `tillr-view`: item titles and `roadmap_milestone` (`tools/tillr-item/schema/schema.go`), push lag (`readPushSummary` in `tools/tillr-view/push_summary.go`), backend profile state (`readProfileState` in `tools/tillr-view/profile_state.go`), load-invariant CPU events (`performanceCPUPayload` in `tools/tillr-view/cpu.go`), and `watch.alert.*` events (`tools/tillr-view/servews.go`). Four small upstream contracts - plus one optional CI integration - are needed outside the React UI so Tier 1 is truthful and never guesses.

### 5.1 Work Category and Roadmap Milestones

Today `items` already stores `roadmap_milestone` (populated from the repository's roadmap) alongside `rank`, `kind`, and `intake_source`, which is enough to group work by milestone without inventing a duplicate tier taxonomy. What is missing is a clean **work category** to answer *"how many landings were real features vs. fixer or doc churn?"* without brittle string-prefix heuristics.

- **Contract:** Use `items.roadmap_milestone` directly (with operational labels `Fixer`, `Request`, or `Unmilestoned` for non-roadmap items) as the sole priority grouping in Tier 1, and add one closed `category` column (`feature`, `fix`, `doc`, `maintenance`) on `items` populated by `tillr-item` at filing/sync time with deterministic fallback for legacy rows ([`OQ-OCR1`](#decision-ledger)).
- **Writer:** `tillr-item` owns both `items.roadmap_milestone` (from roadmap sync) and `items.category` (at sync/request/defect filing).

### 5.2 Per-Pass Slot Capacity Attribution

Today `tillr-drain` records why each *item* held, but not why each *idle lane slot* went unused. Reconstructing slot attribution in the UI would duplicate planner logic and drift.

- **Contract:** At the end of each planning pass in `tillr-drain`, emit a compact capacity summary on the pass record (or a dedicated lightweight `drain.capacity` event emitted only when counts or reasons change, avoiding row spam): `lane_cap`, `active_ordinary`, `active_express`, and an `idle_reasons` map summing to `lane_cap - active_ordinary` with closed keys (`trunk_repair_lock`, `path_fence`, `dependency_wait`, `owner_wait`, `backend_alarm`, `no_eligible_work`, `other`).
- **Writer:** `tillr-drain` planner (single writer).

### 5.3 Native Efficiency and Queue-Trend Projections

The pre-Control-Room observatory left scaling metrics (load-invariant gate CPU median, spend goodput, wheel-spin rate, rebase/rejudge contention) and 24–48h queue-depth trends to external whale scripts (`lane-metrics.py` and check-in diffs).

- **Contract:** Compute these rollups natively in Go inside `tillr-view` (`tools/tillr-view/control_room.go`, served at `GET /api/v1/control-room`). Extracting that projection out of `package main` for `tillr-view` CLI subcommands or shared use by the separately implemented `tillr operator brief` ([whale operating model](../reference/whale-operating-model-and-alert-escalation.md)) is deferred to a follow-up outside this cutover; `tillr operator brief` already exists and is not blocked by that extraction:
  - **Queue-depth trend:** Hourly bucketed counts of `in_queue`, `blocked`, and `landed` over the requested window (`24h`, `48h`, `7d`), reconstructed from `events` (or from lightweight hourly snapshots recorded by `tillr-drain` if event scans prove slow).
  - **Efficiency metrics:** Load-invariant gate CPU median and over-budget rate, spend goodput (% of run tokens/time belonging to items that landed), wheel-spin rate (% of active/recent items with ≥ 3 attempts), and rebase/rejudge contention counts.
- **Invariant:** Every metric reports its sample size and marks incomplete windows with the `~` partial indicator rather than fabricating `0`.

### 5.4 Plain-English Reason and Anomaly Layer

Today `holdrules` and store events emit internal machine codes (`settling`, `definition-sync-failed`, `unobserved_seam`).

- **Contract:** Extend the shared `holdrules` / projection layer with:
  1. A **human phrase** for every hold reason and stop cause (enforced by the same completeness test that ensures every `Reason` constant has a rule), keeping the raw code attached as metadata for Tier 2.
  2. A deterministic **anomaly detector** returning typed, plain-English anomaly rows for Tier 1 Pulse:
     - *Long-running fixer:* a `fixer-*` run exceeding `30m` wall time (configurable default, unit: minutes).
     - *Wheel-spinning item:* an open item with `>= 3` failed/aborted attempts.
     - *Retry loop:* an item or landing with `>= 5` consecutive retries on the same base/reason.
     - *Priority inversion:* an active lower-band item running while a higher-band item is `ready` (not blocked or fenced) for `>= 2` consecutive passes.
     - *Unmapped hold:* any recorded hold reason missing from `holdrules` (surfaces loudly so nothing hides).

### 5.5 Hosted CI Integration

[Hosted CI watching](./tillr-hosted-ci-watch.md) records `drain.ci-run` events in `.tillr/state.db` for published commits. When `drain.ci-run` events exist in the store, Pulse's Trunk & Push strip and `/trunk` render a compact `CI: passing / failing (<workflow>)` chip beside local trunk health and push lag; the chip is hidden when no CI targets are configured ([`OQ-OCR3`](#decision-ledger)). `tillr-view` performs zero remote polling and holds no credentials.

---

## 6. Completeness: Failure Modes, Concurrency, and Degenerate States

- **Empty or fresh store:** Pulse renders an explicit healthy empty state (*"Queue is empty; 0 active lanes; no landings in the last 24h"*) - never blank panels or `NaN` percentages.
- **Unreadable store / hot rollback journal:** Preserves the existing 503 `store-unreadable` refusal with the exact recovery command (`tillr-store recover --store <path>`).
- **Missing Vantage index (`uvx` unavailable):** `Needs You` displays an explicit warning banner (*"Design question counts unavailable - Vantage index could not be read"*) instead of claiming *"Nothing waiting on you."*
- **Historical rows lacking new fields:** Items or passes created before the upstream contracts ship project via deterministic fallbacks and carry the `~` partial marker on rollups where older data is missing - no backfill migration is required to boot the UI.
- **Concurrency and live updates:** `tillr-view` remains single-snapshot-per-request over SQLite WAL (`store.OpenRead`). Tier 1 tables keep the existing row-stability guarantee (scrolling or focusing freezes row order while updating values in place, queuing arrivals behind a banner), and Pause freezes both WebSocket invalidations and polling.
- **What done looks like:** An operator can open `/` on a live drain and answer all seven questions in [§1](#1-problem-and-evidence) in under 30 seconds without opening a terminal, reading a raw item slug, or asking the whale - and can click any run-scoped anomaly or item attempt (directly or via Item Story for item-scoped anomalies) to inspect the full Tier 2 waterfall and raw artifacts.

---

## Decision Ledger

| ID | Decision | Origin / Status | Rationale |
| :--- | :--- | :--- | :--- |
| D-OCR1 | Two-tier observatory: 4-view Human Control Room by default, implementation forensics on demand via contextual links and **Internals ▾** ([§2](#2-design-principles-and-non-goals), [§4](#4-tier-2-on-demand-implementation-drill-down)) | Designer's decision (2026-12-04, refined 2026-12-22; owner may overturn) | Default mode serves human introspection into system health and organization; implementation forensics stay reachable on demand via direct links (Speed & Efficiency → `/performance`, run-scoped Pulse anomalies and Item Story attempts → `/run/<id>`) and **Internals ▾** (`/runs` → `/lane/<id>`), with item-scoped Pulse anomalies routing through Item Story first per [`D-OCR10`](#decision-ledger). |
| D-OCR2 | Plain-English titles and descriptions lead every row; internal IDs are secondary ([§2](#2-design-principles-and-non-goals)) | Owner direction (2026-12-04) | Bare slugs (`item-request-...`) are unreadable to humans and forced repeated whale lookups. |
| D-OCR3 | Zero internal tillr jargon in Tier 1 labels and copy ([§2](#2-design-principles-and-non-goals)) | Owner direction (2026-12-04) | Terms like `pass`, `dispatch`, `settling`, and `unobserved_seam` obscure meaning during routine triage. |
| D-OCR4 | Collapse 7-state provenance badges into one partial/estimated indicator in Tier 1; preserve all 7 states in Tier 2 ([§2](#2-design-principles-and-non-goals)) | Designer decision (2026-12-04; owner may overturn) | Keeps truthfulness without visual clutter on triage screens. |
| D-OCR5 | Compute queue trends, efficiency metrics (load-invariant gate CPU, goodput, wheel-spin), and slot-idle attribution natively in Go inside `tillr-view` (`GET /api/v1/control-room`), deferring extraction into an importable package for `tillr-view` CLI subcommands and shared use by the independently implemented `tillr operator brief` to a follow-up ([§5](#5-upstream-tillr-contracts-required)) | Designer decision (2026-12-04, refined 2026-12-22; owner may overturn) | Eliminates ad-hoc browser calculations and whale scripts (`lane-metrics.py`) in the Control Room cutover without introducing a cross-module `tillr-cli` → `tillr-view` dependency or blocking the existing operator brief. |
| D-OCR6 | Retain read-only SQLite handle, `--write` subprocess delegation, no-USD-price rule, three-way state encoding, and honest Pause ([§2](#2-design-principles-and-non-goals)) | Designer decision (2026-12-04; owner may overturn), inherited from [observatory redesign](../reference/observatory-redesign.md) | Preserves proven safety and truthfulness guarantees across the redesign. |
| OQ-OCR1 | Option A (refined 2026-12-04): use existing `items.roadmap_milestone` directly (plus `Fixer` / `Request` / `Unmilestoned`) instead of a separate tier taxonomy; add one closed `category` column (`feature`, `fix`, `doc`, `maintenance`) on `items` populated by `tillr-item` with legacy fallback ([§5.1](#51-work-category-and-roadmap-milestones)) | Owner ruling (2026-12-04) | Avoids duplicating roadmap milestones with a second tier vocabulary, stays repo-agnostic, and makes feature-vs-fix-vs-doc a clean, durable fact on each item. |
| OQ-OCR2 | Option A: replace `/`, `/queue` (redirecting `/items` and `/questions`), `/trunk`, `/item/<id>`, and top nav in place; keep existing forensic routes under Tier 2 links and the **Internals ▾** menu ([§4](#4-tier-2-on-demand-implementation-drill-down)) | Owner ruling (2026-12-04) | Avoids maintaining two UIs while preserving every existing forensic deep link and test. |
| OQ-OCR3 | Option A: show a compact `CI: passing / failing (<workflow>)` chip on Pulse and `/trunk` when `drain.ci-run` events exist, hidden when unconfigured ([§5.5](#55-hosted-ci-integration)) | Owner ruling (2026-12-04) | Surfaces hosted CI failures directly in the Control Room while adding zero polling or credentials to `tillr-view`. |
| D-OCR7 | Surface a first-class **Alerts & Handling** readout on Pulse showing what is alerting, whether it is being handled or ignored (`Being fixed`, `Fix queued`, `Triaging`, `Unhandled`), and the linked fix item by plain-English title ([§3.1](#31-pulse---is-the-system-healthy-and-what-needs-me)) | Designer's decision (2026-12-04; owner may overturn) | Lets the owner immediately verify that watch alerts are actively being fixed rather than silently ignored, without digging into raw alert episodes. |
| D-OCR8 | Do not mirror Vantage's open-question list on Pulse; surface only **queue impact and three-part OQ runway** (operational holds, ready items before first skipped item, ready items left in current milestone, total ready items before idle lanes, imminent/high-blast-radius blockers, and a handoff link to Vantage) ([§3.1](#31-pulse---is-the-system-healthy-and-what-needs-me)) | Designer's decision (2026-12-04; owner may overturn) | Vantage already owns the full roadmap question view; the observatory's unique value is showing how close open rulings are to skipping items, forcing milestone spillover, or starving lanes. |
| D-OCR9 | Keep Pulse a **single-viewport summary** of clickable cards with zero full tables; click through from each card to its dedicated detail view (`/alerts`, `/queue`, `/trunk`, `/performance`) ([§3.1](#31-pulse---is-the-system-healthy-and-what-needs-me)) | Designer's decision (2026-12-04; owner may overturn) | Prevents Pulse from becoming a long scroll; gives a 5-second overview with one-click drill-down into every detail list. |
| D-OCR10 | Route run-scoped Pulse anomalies (`long_running_fixer` with a `run_id`) directly to Tier 2 Run Forensics (`/run/<id>`), route item-scoped Pulse anomalies (`wheel_spinning`, `retry_loop`, `priority_inversion`, `unmapped_hold`, or a fixer without a `run_id`) to Tier 1 Item Story (`/item/<id>`, falling back to `/queue`) where every attempt opens `/run/<id>`, and host individual lane/worker drill-downs (`/lane/<id>`, active `/run/<id>`) on **Internals ▾ → Runs** (`/runs`) rather than per-lane tables on Pulse ([§4](#4-tier-2-on-demand-implementation-drill-down)) | Designer's decision (2026-12-22; owner may overturn) | Reconciles [§4](#4-tier-2-on-demand-implementation-drill-down) with [§3.1](#31-pulse---is-the-system-healthy-and-what-needs-me) and `D-OCR9`: several item-scoped anomalies (`priority_inversion`, `unmapped_hold`, and landing `retry_loop` attempts) have no single `run_id`, wheel-spinning spans multiple attempts best inspected on Item Story first, and keeping per-lane rows on `/runs` preserves Pulse as a single-viewport summary. |
