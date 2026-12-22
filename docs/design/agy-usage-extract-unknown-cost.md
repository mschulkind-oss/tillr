---
title: "Exempt agy run reports from usage-extract cost-usd alarms"
status: accepted
stage: BUILT
stage-since: 2026-12-15
updated: 2026-12-22
next: "Maintain the shipped agy cost-usd exemption and update the design if its backend-identification or usage-validation contract changes."
tags:
  - tillr
  - run
  - agy
  - alarms
  - design
summary: "Exempts Antigravity (agy and agy-* policy backends, or runners backed by run-agy) from treating cost usd: unknown in a run report as a usage-extract side-duty failure, clearing any latched usage-extract alarm when token usage is present while keeping token checks on agy and USD cost checks on USD-reporting backends."
depends-on:
  - tillr-fallback-inventory.md
  - ../reference/tillr-muse-backend.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Exempt `agy` run reports from `usage-extract` `cost usd` alarms

**Status:** Built in `41fc5c9e9764e18251b5b9db9f242dd7edb2cf2e` on 2026-12-15 and verified against `HEAD` (`3537bed9b836829a43a22f16795490721fc858ee`) on 2026-12-22. [`D-AUE1`](#D-AUE1) and [`D-AUE2`](#D-AUE2) in the [Decision Ledger](#decision-ledger) are designer's decisions from an operator request (Flapboard ticket ``, reported by `project:seatbench/agent`), which the owner may overturn. Implementation task `aue1` in [`agy-usage-extract-unknown-cost-plan.md`](./agy-usage-extract-unknown-cost-plan.md) is complete.

> **In short.** Antigravity (`agy`) emits token counters in its JSON output envelope and emits no USD billing figure, so `cost usd: unknown` is the truthful extracted value on every `agy` run rather than a broken extractor. `inspectReportSideDuties` in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) must accept `cost usd: unknown` for `agy` runs and let clean `agy` runs clear any previously latched `usage-extract` alarm, while still failing `usage-extract` on `tokens: unknown` for `agy` and on `cost usd: unknown` for backends that report USD cost.

**Why it matters.** A **side duty** ([defined in the fallback inventory](./tillr-fallback-inventory.md#OQ-FB2)) is auxiliary post-run bookkeeping, such as recording token and cost totals in the store without discarding finished work. Today `inspectReportSideDuties` flags `cost usd: unknown` for every backend except `"command"`. On any **drain** (the loop in [`tools/tillr-drain`](../../tools/tillr-drain/) that runs, gates, and lands queued items) using `--profile agy`, every completed run latches a standing `side-duty-failed (usage-extract): report missing cost usd` alarm even when token extraction succeeded.

**The shape.** One pure predicate in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go), fed by the backend name (`req.Backend` and the report's `backend:` header line) and the optional runner executable path (`req.Command[0]` from `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)), omits `"cost usd"` from `unknownFields` when the run used `agy` (`"agy"`, any `"agy-<role>"` policy backend such as `"agy-designer"` or `"agy-build"`, or an adapter executable whose base name is `"run-agy"`). Token validation (`tokens`) and stream-line validation (`unparseable lines`) remain enforced.

**Cost.** Zero store schema changes, zero new CLI flags, and zero edits to report rendering or `parseSpend`. Per-backend subscription cost estimation remains out of scope in the [roadmap Icebox](../roadmap.md#icebox) under [Section 2.1 of the operating rulings](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only).

**Start at [Section 2](#2-agy-identification-and-cost-usd-exemption):** how `agy` runs are recognized across policy names and runner commands, and which fields still latch `usage-extract`.

**Needs your ruling:** None. Standing decisions ([`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) on side-duty alarms, [Section 2.1 of the operating rulings](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only) keeping per-backend subscription pricing in the [roadmap Icebox](../roadmap.md#icebox), and [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) on the open-question gate) fix the scope; the two designer's decisions ([`D-AUE1`](#D-AUE1) and [`D-AUE2`](#D-AUE2)) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./agy-usage-extract-unknown-cost-plan.md) (completed `aue1` task), [Backend adapters, brief staging, and the Muse backend](../reference/tillr-muse-backend.md#report-extraction-and-attempt-classification) (run report keys and adapter layout), [Fallback inventory](./tillr-fallback-inventory.md#OQ-FB2) (`side-duty-failed` contract), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Diagnosis

Verified on `62dfa95bf495` on 2026-12-09:

1. **`agy` reports tokens without USD cost by protocol.** A **run report** ([defined in the backend adapter reference](../reference/tillr-muse-backend.md#unified-reportmd-shape)) is the nineteen-key `report.md` summary that `tillr-run` extracts from a harness output stream after each run. In [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go), `AgyDialect` parses the single JSON envelope emitted by `agy --input-format text --output-format json` (invoked by [`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy)). That envelope carries token counters (`input_tokens`, `output_tokens`, `thinking_tokens`, `cache_read_tokens`), which `AgyDialect` sums into `DialectResult.Tokens`, and carries no USD billing field (`DialectResult.Cost` is `nil`). `Render` in [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go) therefore writes `tokens: <N>` and `cost usd: unknown`.
2. **`spend-extract` already accepts tokens-only reports.** In [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), `parseSpend` returns a non-nil `*Usage` with `Tokens` populated and `CostUSD == nil` (with an empty `spendNote`) whenever `tokens` parses as an integer and `cost usd` is `unknown`. As a result, `recordRunSideDuties` clears `spend-extract` cleanly on `agy` runs.
3. **`usage-extract` flags `cost usd: unknown` for every non-`command` backend.** In [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go), `inspectReportSideDuties(report, backend)` appends both `"tokens"` and `"cost usd"` to `unknownFields` whenever `backend != "command" && val == "unknown"`. Because `backend` on an `agy` **seat** (a workflow role such as `design` or `build` mapped to an adapter entry by the **backend policy**, the JSON file passed via `--policy`) is `"agy"` or a role-suffixed key such as `"agy-designer"` or `"agy-build"`, `inspectReportSideDuties` returns `unknownFields = ["cost usd"]`. `recordRunSideDuties` then appends `run.side-duty-failed` for `object_id = "usage-extract"` with detail `"report missing cost usd"` on every `agy` run and never appends `run.side-duty-cleared`.
4. **Precedent for dialect-absent fields already exists in `side_duty.go`.** `inspectReportSideDuties` already omits `model: unknown` from `unknownFields` (verified by `TestRecordRunSideDutiesMissingModelDoesNotLatch` in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go)) because non-turn or single-envelope runs can omit a model identifier while still reporting valid token usage.

---

## 2. `agy` identification and `cost usd` exemption

### 2.1 Identifying an `agy` run across policy names and runner commands (`D-AUE1`)

A run uses the `agy` adapter when any of three inputs identifies it:

1. **Policy backend name (`backend` argument):** `req.Backend` in `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) is `"agy"`, carries the `"agy-"` prefix (case-insensitive, trimmed) such as `"agy-designer"` or `"agy-build"` (matching `require_backend` in [`tools/tillr-run/backends/preflight.sh`](../../tools/tillr-run/backends/preflight.sh) and `IsBufferedEnvelopeBackend` in [`tools/tillr-run/run/silence.go`](../../tools/tillr-run/run/silence.go)), or names `"run-agy"` (or a path whose base name is `"run-agy"`).
2. **Runner executable (`req.Command[0]`):** `Exec` holds `req.Command`, whose first element is the adapter executable path (for example, `tools/tillr-run/backends/agy/run-agy`). Passing `req.Command[0]` (when `len(req.Command) > 0`) from `Exec` into `recordRunSideDuties` and `inspectReportSideDuties` guarantees that any custom policy backend key backed by a `run-agy` executable (`strings.EqualFold(filepath.Base(strings.TrimSpace(cmd)), "run-agy")`) is recognized even when its policy key does not start with `agy-`.
3. **Report `backend:` header line:** When `inspectReportSideDuties` scans `report`, reading the `backend:` header value and applying the same `"agy"` / `"agy-*"` / `"run-agy"` check keeps `inspectReportSideDuties` self-contained when a test passes an empty or custom outer `backend` argument with a rendered `agy` report.

Making the runner command parameter variadic (`command ...string`) on `recordRunSideDuties` and `inspectReportSideDuties` preserves existing call sites in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) while letting `Exec` and runner-command unit tests pass `req.Command[0]` directly.

### 2.2 Field validation rules in `inspectReportSideDuties` (`D-AUE2`)

Scan all header lines of `report` up to the `\n---` body separator before evaluating whether `"cost usd"` is required, so header line ordering never changes the result:

| Backend class | `tokens: unknown` | `cost usd: unknown` | `unparseable lines: N` (`N > 0`) | Effect in `recordRunSideDuties` when clean |
| :--- | :--- | :--- | :--- | :--- |
| `"command"` | Exempt | Exempt | Returns `unparseable = N` (latches `stream-parse`) | Unchanged: clears `stream-parse` when `unparseable == 0`; emits no `usage-extract` events |
| `agy` (`"agy"`, `"agy-*"`, or `run-agy` runner) | Appends `"tokens"` to `unknownFields` (latches `usage-extract`) | **Exempt** (omitted from `unknownFields`) | Returns `unparseable = N` (latches `stream-parse`) | Sets `failed["usage-extract"] = ""`, recording no failure when clean and appending `run.side-duty-cleared` when `usage-extract` was previously latched |
| All other backends (`"pi"`, `"claude"`, `"claude-*"`, `"native"`, etc.) | Appends `"tokens"` to `unknownFields` (latches `usage-extract`) | Appends `"cost usd"` to `unknownFields` (latches `usage-extract`) | Returns `unparseable = N` (latches `stream-parse`) | Unchanged: sets `failed["usage-extract"] = ""` only when both `tokens` and `cost usd` are present (`!= "unknown"`) |

**Degenerate inputs:**

- If a future `agy` release emits a numeric `cost usd` value, `parseSpend` already parses it into `Usage.CostUSD` and `inspectReportSideDuties` sees `val != "unknown"`, passing without code changes.
- If an `agy` run fails to parse or omits token counters (`tokens: unknown` and `cost usd: unknown`), `inspectReportSideDuties` returns `unknownFields = ["tokens"]` and `recordRunSideDuties` latches `run.side-duty-failed` (`object_id = "usage-extract"`, `detail = "report missing tokens"`).
- If `reportBody` is empty (`len(reportBody) == 0`), `recordRunSideDuties` takes its existing branch (`spend-extract` checks `usage == nil` and `spendNote`, without calling `inspectReportSideDuties`).

---

## 3. State ownership, concurrency, and invariants

- **One writer:** `recordRunSideDuties` in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) remains the sole writer of `run.side-duty-failed` and `run.side-duty-cleared` events for `tillr-run`, executing inside one `s.WriteTx` transaction after `writeTerminal` in `Exec`. `inspectReportSideDuties` and `isAgyBackend` are pure functions with no shared state or I/O.
- **Pre-existing store state:** Any `run.side-duty-failed` (`object_id = "usage-extract"`) event already latched in an active store before this change clears automatically on the first subsequent clean non-`command` run (including an `agy` run with valid `tokens` and `cost usd: unknown`) via `appendRunSideDuty`. Once [`side-duty-extraction-streak-alarm.md`](./side-duty-extraction-streak-alarm.md) is built (not yet), a single `usage-extract` failure is recorded as a per-run defect on its run and the standing alarm waits for two failing runs in a row; any already-latched alarm still clears on the next clean run while leaving per-run defect records intact.
- **Forbidden behaviors:**
  - Never fabricate or substitute a synthetic numeric USD cost (such as `0.000000`) for `agy` runs; `Usage.CostUSD` remains `nil` and `report.md` keeps `cost usd: unknown`.
  - Never weaken `tokens: unknown` or `unparseable lines > 0` checks for `agy` backends.
  - Never weaken `cost usd: unknown` checks for non-`agy`, non-`"command"` backends (such as `pi` or `claude`), or alter `muse` behavior parked in the [roadmap Icebox](../roadmap.md#icebox).
  - Never leave `yolo-packs/tillr/files/local/share/tillr/tillr-run/` out of sync with `tools/tillr-run/` (`just pack-sync` runs in the same commit).
- **Observable done state:**
  - Calling `inspectReportSideDuties` or `recordRunSideDuties` for `"agy"`, `"agy-designer"`, `"agy-build"`, or a custom policy backend whose runner executable is `.../backends/agy/run-agy` on a report with `tokens: 149250` and `cost usd: unknown` returns zero `unknownFields`, records zero `run.side-duty-failed` events for `usage-extract`, and appends `run.side-duty-cleared` (`object_id = "usage-extract"`) if `usage-extract` was previously latched in the store.
  - Calling the same functions for `agy` backends on a report with `tokens: unknown` and `cost usd: unknown` returns `unknownFields = ["tokens"]` and latches `run.side-duty-failed` (`detail = "report missing tokens"`).
  - Calling the same functions for `"pi"` or `"claude"` on a report with `tokens: 149250` and `cost usd: unknown` continues to return `unknownFields = ["cost usd"]` and latches `run.side-duty-failed` (`detail = "report missing cost usd"`).

---

## Decision Ledger

All entries below are **designer's decisions** (synthesized from operator request Flapboard `` and standing rulings on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-AUE1"></a>`D-AUE1` | **Designer's decision (from operator request Flapboard ``; the owner may overturn).** Recognize a run as `agy` when `backend` (or the report's `backend:` header line) is `"agy"`, starts with `"agy-"`, or has base name `"run-agy"`, or when the runner executable `req.Command[0]` passed from `Exec` has base name `"run-agy"`. Pass `req.Command[0]` as an optional variadic argument (`command ...string`) through `recordRunSideDuties` and `inspectReportSideDuties`. **Rejected:** matching only literal `backend == "agy"` (misses `"agy-designer"`, `"agy-build"`, and custom policy keys backed by `run-agy`). | 2026-12-09 | [Section 2.1](#21-identifying-an-agy-run-across-policy-names-and-runner-commands-d-aue1) | Built in `41fc5c9e9764e18251b5b9db9f242dd7edb2cf2e` |
| <a id="D-AUE2"></a>`D-AUE2` | **Designer's decision (from operator request Flapboard ``; the owner may overturn).** Exempt only `cost usd: unknown` from `unknownFields` in `inspectReportSideDuties` when `isAgyBackend` holds, allowing clean `agy` runs to clear latched `usage-extract` alarms while still latching `usage-extract` on `tokens: unknown` (and `stream-parse` on `unparseable lines > 0`), and leaving `pi`/`claude` cost validation untouched. **Rejected:** synthesizing `$0.00` for `agy` runs (falsifies spend records while subscription pricing stays in the [Icebox](../roadmap.md#icebox) under [Operating Rulings Section 2.1](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only)). | 2026-12-09 | [Section 2.2](#22-field-validation-rules-in-inspectreportsideduties-d-aue2) | Built in `41fc5c9e9764e18251b5b9db9f242dd7edb2cf2e` |
