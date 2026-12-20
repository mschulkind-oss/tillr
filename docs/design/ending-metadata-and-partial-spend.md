---
title: "Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope"
status: draft
stage: DESIGN
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - run
  - drain
  - landing
  - spend
  - working-methods
  - design
summary: "Draft design framing owner rulings needed before splitting or building Flapboard TILLR-221: whether to revise D-WM3 and flake_claims caps from synchronous rejection to normalization/truncation (OQ-EMS1), how to attribute partial transcript usage and real model routes on lease-reclaimed and stream-silence runs while keeping unknown cost distinct from zero (OQ-EMS2), and how to split TILLR-221's four independently landable behaviors under F5 including the live-store context-cache investigation (OQ-EMS3)."
next: "Answer OQ-EMS1 (blocking-mcp-landing-tool.md), OQ-EMS2 (process-slot-bounds-and-run-reaping.md), and OQ-EMS3 (tillr-item-split.md), then split and build per the settled rulings."
depends-on:
  - ./blocking-mcp-landing-tool.md#OQ-EMS1
  - ./process-slot-bounds-and-run-reaping.md#OQ-EMS2
  - ./tillr-item-split.md#OQ-EMS3
  - ../reference/tillr-working-methods.md
  - ../reference/tillr-landing-call.md
  - ../reference/operating-rulings.md
  - ../tillr/roadmap.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "dc5ca1a88e98597d1a6d213fb738edc26f2d874c140eee79e066ed16990cb53b"
  open-oqs:
    - docs/design/blocking-mcp-landing-tool.md#OQ-EMS1
    - docs/design/process-slot-bounds-and-run-reaping.md#OQ-EMS2
    - docs/design/tillr-item-split.md#OQ-EMS3
---

# `land` metadata limits, `obstacle` tool schemas, partial spend on reclaimed runs, and request split scope

**Status:** 2026-12-20. Draft (`stage: DESIGN`), awaiting owner rulings on [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1), [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2), and [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3). Codebase facts verified against `c2cf3983dd8e` and reconciled with trunk `7382f964a433`. Nothing in this document is built, and no recorded decision in [`docs/reference/tillr-working-methods.md`](../reference/tillr-working-methods.md) or [`docs/reference/tillr-landing-call.md`](../reference/tillr-landing-call.md) is altered here.

> **In short.** Flapboard TILLR-221 bundles four independently landable behaviors (`F5` in [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json)) and asks to replace over-limit `working_methods` and `flake_claims` rejection with normalization/truncation without naming [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) for revision. This draft records the verified codebase facts, specifies the candidate technical options for each clause, and points to three contextualized open questions in the owning routed designs — [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1), [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2), and [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3) — so the owner rules on policy and split scope before build work proceeds.

**Needs your ruling:** Three open questions hosted in their already-routed owning designs:
- [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1) (in [Blocking MCP landing tool](./blocking-mcp-landing-tool.md#9-open-questions)): whether worker ending-call ingestion revises [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) and the 3-entry `flake_claims` cap from rejection to normalization/truncation.
- [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2) (in [Process slot bounds and run reaping](./process-slot-bounds-and-run-reaping.md#7-open-questions)): whether `EndLeaseReclaimed` reapers extract bounded partial transcript usage from disk alongside `Route` preservation, or remain store-only while preserving `Route`.
- [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3) (in [An oversized item lands in parts](./tillr-item-split.md#open-questions)): how to split TILLR-221's four independently landable behaviors (`F5`) and release/route clause 3's live-store context-cache investigation (`F1`/`F2`).

**Reads with:** [Working methods reference](../reference/tillr-working-methods.md), [The landing call reference](../reference/tillr-landing-call.md), [Blocking MCP landing tool](./blocking-mcp-landing-tool.md), [Process slot bounds and run reaping](./process-slot-bounds-and-run-reaping.md), [An oversized item lands in parts](./tillr-item-split.md), [Operating rulings](../reference/operating-rulings.md), [Roadmap](../tillr/roadmap.md), and [Adaptive model routing and prompt-cache preservation](./adaptive-model-routing-and-cache-preservation.md).

---

## 1. Clause 1a — `land` and `no_change` metadata limits (`working_methods`, `flake_claims`)

### 1.1 Ground truth on `c2cf3983dd8e`

- [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) (a designer decision from an operator request, open to owner overturn) enforces strict per-note bounds on worker ending-call `working_methods`:
  - Go runtime constants in [`tools/tillr-run/run/working_methods.go`](../../tools/tillr-run/run/working_methods.go): `MaxWorkingMethodsPerRun = 3`, `MaxMethodKeyBytes = 64`, `MaxMethodSummaryBytes = 120`, `MaxMethodCommands = 8`, `MaxMethodCommandBytes = 80`, `MaxMethodPaths = 16`, `MaxMethodSymptomBytes = 160`, `MaxMethodRecipeBytes = 600`, `MaxMethodRecipeLines = 8`, and `MaxMethodRetireWhenBytes = 200`, enforced by `NormalizeWorkingMethodEntry`, `ValidateWorkingMethodEntry`, and `ValidateWorkingMethodsAny`.
  - Claude MCP and Native validation: `validateWorkingMethods` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) calls `run.ValidateWorkingMethodsAny` from `BuildEndingOffer`, which [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go) delegates to for suspending `land` and `no_change` calls.
  - Pi TypeScript validation: `MAX_WORKING_METHODS_PER_RUN = 3` and matching `MAX_METHOD_*` constants with `workingMethodEntrySchema`, `validateWorkingMethodEntry`, and `validateWorkingMethodsList` in [`tools/tillr-run/backends/pi/working_methods.ts`](../../tools/tillr-run/backends/pi/working_methods.ts), invoked by `finishLand` in [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts) and `finishNoChange` in [`tools/tillr-run/backends/pi/no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts).
- Tracked `config/tillr/working-methods.md` entries are validated by `NormalizeEntry`, `ValidateEntry`, and `ValidateEntries` in [`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go).
- [Section 2.1 of the landing call reference](../reference/tillr-landing-call.md#21-the-land-call) caps `flake_claims` at 3 entries per run on `land`, enforced by synchronous rejection in `validateFlakeClaims` ([`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts)) and `validateFlakeClaimsList` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), shared with [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go) through `BuildEndingOffer`).
- The saved request does not name `D-WM3`, and the live validators match `D-WM3`'s documented bounds, so [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) and [`docs/reference/tillr-landing-call.md`](../reference/tillr-landing-call.md) stay untouched until the owner answers [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1).

### 1.2 Candidate normalization contract (if [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1) selects Option A)

If the owner authorizes revising worker ending-call ingestion for `working_methods` and `flake_claims` across Pi, Claude MCP, and Native:

| Field / input | Proposed normalization / truncation | Remains synchronously rejected |
| :--- | :--- | :--- |
| `working_methods` list | Keep the first `MaxWorkingMethodsPerRun` (`3`) entries when an array has more than 3 entries. | Non-array input; non-object entry; unknown keys; duplicate normalized `method_key`. |
| `method_key` | Trim whitespace. | Missing/empty; invalid UTF-8; length outside `1..64` bytes; failing `^[a-z0-9][a-z0-9._/-]*$`; forbidden tokens. |
| `summary` | Replace CR/LF with spaces, collapse whitespace and trim, truncate on a valid UTF-8 rune boundary to `<= 120` bytes. | Missing/empty; invalid UTF-8; forbidden tokens (checked **before** truncation). |
| `commands` | Drop blank entries; collapse whitespace and UTF-8-truncate each entry to `<= 80` bytes; keep the first `8` non-empty entries. | Non-array/non-string; zero non-empty entries; invalid UTF-8; forbidden tokens (checked **before** truncation). |
| `paths` | Clean repo-relative paths; keep the first `16` entries. | Invalid path (empty, `.`, leading `/`, `..`, backslash); invalid UTF-8; forbidden tokens. |
| `symptom` | Optional; single-line whitespace collapse and UTF-8 truncation to `<= 160` bytes. | Non-string; invalid UTF-8; forbidden tokens (checked **before** truncation). |
| `recipe` | Normalize CRLF line endings, right-trim lines, drop blank edge lines, cap at `8` lines and `<= 600` UTF-8 bytes on a rune boundary. | Missing/empty; invalid UTF-8; forbidden tokens (checked **before** truncation). |
| `retire_when` | Single-line whitespace collapse and UTF-8 truncation to `<= 200` bytes. | Missing/empty; invalid UTF-8; forbidden tokens (checked **before** truncation). |
| `flake_claims` list | Keep the first `3` entries when an array has more than 3 entries. | Non-array input; non-object entry; missing/blank required `selector` or `evidence`. |

Under Option A, forbidden-token scanning (`item-*`, `run-*`, and durable scratch path markers) runs **before** truncation, and `ValidateEntry` in [`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go) stays strict for tracked files while every normalized worker offer satisfies it.

---

## 2. Clause 1b — Explicit `obstacle` required fields in tool JSON schemas

On `c2cf3983dd8e`, all three suspending backends register `obstacle` with top-level `required: ["kind"]`, closed `kind` enum `["access", "definition", "owner", "seat", "tooling", "trunk"]`, and `additionalProperties: false`, listing every kind-specific field as an optional string and enforcing per-kind requirements at runtime via `OBSTACLE_REQUIRED` / `OBSTACLE_OPTIONAL` ([`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts)), `validateObstacleArgs` / `executeObstacle` ([`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)), `ObstacleRequired` / `ObstacleOptional` / `validateObstacle` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)), and `endingToolDefinitions` / `executeEndingTool` / `executeFooterEndingTool` ([`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)):

- `access`: `missing`, `evidence`
- `definition`: `criteria`, `evidence` (optional: `decisions`)
- `trunk`: `checks`, `base` (plus green-trunk base guard)
- `tooling`: `command`, `evidence`, `paths` (at least one repo-relative path)
- `seat`: `tried`, `missing` (plus real attempt guard)
- `owner`: `question`

This clause requires no owner policy change on its own: keep provider-compatible top-level `required: ["kind"]` and `additionalProperties: false` (avoiding top-level `oneOf`/`anyOf`/`if`/`then` rejected by strict provider validators), state the complete closed per-kind matrix in the tool `description` and `kind` description, document the requiring `kind`(s) on every field property `description`, and assert parity against `OBSTACLE_REQUIRED` and `ObstacleRequired` in unit tests. It can ship as its own independent split part or paired with Clause 1a per [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3).

---

## 3. Clause 2 — Partial usage and real model route on reclaimed and stream-silence runs

### 3.1 Ground truth on `c2cf3983dd8e`

1. **Lost `route` on `EndLeaseReclaimed`:** `Request.Route()` ([`tools/tillr-run/run/request.go`](../../tools/tillr-run/run/request.go)) extracts `--model` from argv (returning `""` for `Backend == "command"`) and `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) writes `Record.Route`. However, `type claim struct` in [`tools/tillr-run/run/lease.go`](../../tools/tillr-run/run/lease.go) does not store `Route`, so `closeRun` ([`tools/tillr-run/run/lease.go`](../../tools/tillr-run/run/lease.go)) constructs `Record{State: StateTimedOut, EndCause: EndLeaseReclaimed}` (constants in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go)) with empty `Route` (SQL `NULL`). Several drain orphan/reclaim paths (`tools/tillr-drain/drain/stop.go`, `tools/tillr-drain/drain/retries.go`, `tools/tillr-drain/internal/selfheal/orphan_reap.go`) similarly write `EndLeaseReclaimed` records without preserving `Route`, whereas some paths in [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) already populate available route/usage fields.
2. **Missing partial usage on `EndLeaseReclaimed`:** `closeRun` and store-only reclaim paths set `Usage: nil` without reading the run's saved log/transcript, so `DescribeSpend` ([`tools/tillr-run/run/spend.go`](../../tools/tillr-run/run/spend.go)) sets `SpendStatus = "unreported"` with `SpendNote = "the run face left no terminal record; its lease was reclaimed"` and SQL `NULL` usage columns. `TimeOutLeaseReclaimedRun` ([`tools/tillr-run/run/run_table_writes.go`](../../tools/tillr-run/run/run_table_writes.go)) updates only `state`, `end_cause`, and `finished_at`.
3. **`EndStreamSilence` extraction:** `settledMonitor.silenceTimedOut` ([`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go), tripped in [`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go)) causes `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) to set `StateTimedOut` + `EndStreamSilence` and run `readSpend` and `parseSpend` under `context.WithoutCancel(ctx)`, invoking dialect extractors (`PiDialect`, `ClaudeDialect`, `NativeDialect` in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go) and `Details` in [`tools/tillr-run/extract/usage.go`](../../tools/tillr-run/extract/usage.go)) that populate nullable counters in `UsageDetails` (`Models`, `Turns`, etc. in [`tools/tillr-run/run/usage_details.go`](../../tools/tillr-run/run/usage_details.go)). Gaps occur when `--model` was omitted from argv (leaving `Request.Route()` empty despite `UsageDetails.Models`) or when a mid-turn kill omits a terminal summary event.
4. **Standing unknown-versus-zero invariant:** Per [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (*Partial usage on reclaimed or timed-out runs*) and `DescribeSpend` ([`tools/tillr-run/run/spend.go`](../../tools/tillr-run/run/spend.go)), unknown cost or token fields MUST stay `nil` (`"unknown"` / SQL `NULL`), never synthesized as `0`.

### 3.2 Candidate mechanisms (decided by [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2))

- **Route preservation (both options):** Add a `Route string` field (`json:"route,omitempty"`) to `claim` in [`tools/tillr-run/run/lease.go`](../../tools/tillr-run/run/lease.go) populated from `req.Route()` in `claimLeaseWithExec`, carry it through `closeRun` and drain's `EndLeaseReclaimed` writers, and backfill empty `Route` from a unique observed `UsageDetails.Models` entry without substituting backend names such as `pi-build`.
- **Partial usage extraction (Option A vs Option B in [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2)):** Option A runs bounded dialect extraction over the saved run log from drain's filesystem-aware reclaim/reap paths on `EndLeaseReclaimed` and verifies truncated-stream extraction on `EndStreamSilence` (keeping `SpendStatus = "reported"` with an explicit partial-extraction note when any measurement exists, `SpendStatus = "unreported"` when none exists, and `nil`/`NULL` for every unmeasured field). Option B preserves `Route` everywhere and verifies `EndStreamSilence` extraction, while leaving `EndLeaseReclaimed` store-only (`Usage: nil`, `SpendStatus = "unreported"`).

---

## 4. Clause 3 and `F5` — Context-cache telemetry and splitting independent behaviors

On `c2cf3983dd8e`, `ContextCacheHits` (`context_cache_hits`), `ContextCacheMisses` (`context_cache_misses`), and `ContextCacheSkips` (`context_cache_skips`) on `Record` ([`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go)) originate from `Bundle.CacheHits` / `Bundle.CacheMisses` / `Bundle.SkippedNodes` ([`tools/tillr-drain/internal/contextdag/seat_bundle.go`](../../tools/tillr-drain/internal/contextdag/seat_bundle.go), [`router.go`](../../tools/tillr-drain/internal/contextdag/router.go)) and `RunContextMetrics` / `MetricsMarker` / `RunMetricsFromBrief` ([`tools/tillr-drain/internal/contextdag/observability.go`](../../tools/tillr-drain/internal/contextdag/observability.go)), whereas [`D-AMR1`](./adaptive-model-routing-and-cache-preservation.md#D-AMR1) remains unbuilt.

Evaluating the whole saved request against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) (`P6`):

- **`F5` (several independently landable behaviors — split only, not amendable):** The request joins four independent behaviors: (1a) `land` / `no_change` metadata limit normalization, (1b) explicit `obstacle` tool JSON schema required fields, (2) partial usage and real route attribution on `EndLeaseReclaimed` and `EndStreamSilence` runs, and (3) investigating the live-store context-cache miss ratio (`213 misses vs 158 hits`). Once [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1)–[`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3) are answered, the parent request will be split via a `SplitStatement` matching [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3) rather than amended in place.
- **`F1` / `F2` on clause 3:** Investigating live-store counts from `.tillr/state.db` has no code deliverable and targets a path denied to build workers; it belongs to an operator/read-only telemetry pass rather than a Git-landing build commit.
- Note on clause 1's `"37 land offer-check failures (including retries re-offering an identical SHA)"`: the saved request's `Fix:` clause does not ask to relax offer checks, so that count is telemetry context unless the owner explicitly scopes follow-up work for it.

---

## 5. Decision Ledger

All three open questions live in their already-routed owning designs and remain open pending owner rulings; zero owner rulings are claimed in this document.

| ID | Ruling / Decision | Date | Hosted in | Built |
| :--- | :--- | :--- | :--- | :--- |
| [`OQ-EMS1`](./blocking-mcp-landing-tool.md#OQ-EMS1) | **Open (awaiting owner ruling).** Whether worker ending-call ingestion revises [`D-WM3`](../reference/tillr-working-methods.md#D-WM3) and the 3-entry `flake_claims` cap from rejection to normalization/truncation (Option A) or keeps strict rejection with schema documentation (Option B). | 2026-12-20 | [Blocking MCP landing tool](./blocking-mcp-landing-tool.md#OQ-EMS1) | No |
| [`OQ-EMS2`](./process-slot-bounds-and-run-reaping.md#OQ-EMS2) | **Open (awaiting owner ruling).** Whether `EndLeaseReclaimed` reapers extract bounded partial transcript usage from disk alongside `Route` preservation (Option A) or stay store-only while preserving `Route` (Option B), keeping unknown cost/tokens `nil` (never `0`). | 2026-12-20 | [Process slot bounds and run reaping](./process-slot-bounds-and-run-reaping.md#OQ-EMS2) | No |
| [`OQ-EMS3`](./tillr-item-split.md#OQ-EMS3) | **Open (awaiting owner ruling).** How to split TILLR-221's four independently landable behaviors (`F5`) and release/route clause 3's live-store context-cache investigation (`F1`/`F2`). | 2026-12-20 | [An oversized item lands in parts](./tillr-item-split.md#OQ-EMS3) | No |
