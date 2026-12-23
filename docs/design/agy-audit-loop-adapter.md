---
title: "AGY tillr-audit adapter for agy runs started by tillr-run"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - design
  - agy
  - audit
  - meta-loops
  - checkpoints
summary: "Decided, unbuilt specification for the between-turn tillr-audit guard in tools/tillr-run/backends/agy/run-agy: binds TILLR_AUDIT_CYCLE, TILLR_AUDIT_STORE, and TILLR_AUDIT_BIN alongside ending-guard, invokes tillr-audit verify --json after each SUCCESS turn, sends bounded continuation nudges carrying CheckpointFailure diagnostics, and refuses exit 0 (exiting 3) when checkpoints remain unsatisfied."
next: "Build the between-turn TILLR_AUDIT_CYCLE audit guard in tools/tillr-run/backends/agy/run-agy, update tools/tillr-run/backends/agy/README.md, add fake-agy integration tests in tools/tillr-run/backends/agy/testdata/, run just format and just pack-sync, and graduate into docs/reference/composable-audit-loops.md once built."
depends-on:
  - ../reference/composable-audit-loops.md
  - ../reference/tillr-principles.md
  - ./no-open-questions-in-references.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# AGY `tillr-audit` adapter for `agy` runs started by `tillr-run`

**Status:** Decided (`stage: DECIDED`), 2026-12-22, verified against base `145e79b2`. Nothing in this document is built yet. Following owner ruling [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1), this unbuilt specification lives in a standalone design document under `docs/design/` linking [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md), and folds into [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md#cross-harness-adapters) only after the implementation lands on trunk.

> **In short.** AGY has no native stop-hook or MCP surface, so [`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy) enforces a bound `TILLR_AUDIT_CYCLE` between turns in the same continuation loop that runs [`ending-guard`](../../tools/tillr-run/backends/agy/ending-guard). After each `SUCCESS` turn, `run-agy` invokes `tillr-audit verify --store "$TILLR_AUDIT_STORE" --cycle "$TILLR_AUDIT_CYCLE" --json`, nudges with structured `CheckpointFailure` diagnostics up to `max_nudges`, and exits `3` with structured missing-checkpoint diagnostics on stderr if the cycle remains unsatisfied at the cap.

**Needs your ruling:** None: no new question is open in this document. It records 3 designer's decisions ([`D-ACAL1`](#D-ACAL1), [`D-ACAL2`](#D-ACAL2), and [`D-ACAL3`](#D-ACAL3) in [the Decision Ledger](#decision-ledger)), none of which is an owner ruling, and the owner may overturn any of them. Existing [`OQ-CAL1`](../reference/composable-audit-loops.md#OQ-CAL1) in [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md#open-owner-decision-cal3-verification-only-commit-and-hook-enforced-check-in) remains untouched; if the owner later settles [`OQ-CAL1`](../reference/composable-audit-loops.md#OQ-CAL1) as verification-only across `cal3`, all three harness adapters (Pi, Claude Code, and AGY) flip together.

**Reads with:** [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md) (built `tillr-audit` verifier, Pi and Claude Code adapters, [`D-CAL2`](../reference/composable-audit-loops.md#D-CAL2), and [`OQ-CAL1`](../reference/composable-audit-loops.md#OQ-CAL1)), [`docs/reference/tillr-principles.md`](../reference/tillr-principles.md#4-the-prose--mechanical-enforcement-principle) (Prose + Mechanical Enforcement Principle), [`docs/design/no-open-questions-in-references.md`](./no-open-questions-in-references.md) ([`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1)), [`tools/tillr-run/backends/agy/README.md`](../../tools/tillr-run/backends/agy/README.md) (AGY adapter and `ending-guard` contract), and [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

---

## 1. Ground truth on `145e79b2`

Verified on 2026-12-22 against base `145e79b2`:

- **Graduated reference and retired plan:** `test ! -e docs/design/composable-audit-loops.md` and `test ! -e docs/design/composable-audit-loops-plan.md` both exit `0`. The design graduated to [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md) in `de797b69` (2026-12-17) and the finished plan was deleted in `fb9614a7` (2026-12-20).
- **Shipped `cal3` deliverables:** `fb2ea2c3` (2026-12-05) already landed [`config/tillr/loops/periodic-checkin.json`](../../config/tillr/loops/periodic-checkin.json) (later updated in `706cd339`), [`config/tillr/loops/watch-alert-response.json`](../../config/tillr/loops/watch-alert-response.json), the store-backed predicates in `tools/tillr/loops/`, the Pi adapter [`tools/tillr/loops/hooks/pi-tillr-audit.mjs`](../../tools/tillr/loops/hooks/pi-tillr-audit.mjs), and the Claude Code hook [`tools/tillr/loops/hooks/claude-tillr-audit-hook.sh`](../../tools/tillr/loops/hooks/claude-tillr-audit-hook.sh) with [`tools/tillr/loops/hooks/claude-settings.json`](../../tools/tillr/loops/hooks/claude-settings.json). Both shipped adapters read `TILLR_AUDIT_CYCLE`, `TILLR_AUDIT_STORE` (default `.tillr/state.db`), and `TILLR_AUDIT_BIN` (default `tillr-audit`), and block (exit `2` with structured JSON diagnostics) when verification fails.
- **Canonical verifier (`cmdVerify` in [`tools/tillr/cmd/tillr-audit/main.go`](../../tools/tillr/cmd/tillr-audit/main.go)):** requires explicit `--store <path>` and `--cycle <id>` flags alongside `--json`; `rg 'Getenv|LookupEnv' tools/tillr/cmd/tillr-audit/main.go` returns no matches. Exit codes are `0` when `res.OK == true`, `1` when `!res.OK` (structured `VerifyResult` JSON on stdout with `--json`) or on store/verifier errors (diagnostic on stderr, no guaranteed JSON), and `2` on flag/usage errors.
- **Verifier JSON contract (`VerifyResult` and `CheckpointFailure` in [`tools/tillr/loops/verifier.go`](../../tools/tillr/loops/verifier.go)):** `VerifyResult` encodes `ok`, `cycle_id`, `loop_id`, `state`, `passed`, `failures`, `checked_at`, and optional `checkin_snapshot` and `duty_outstanding`. Each `CheckpointFailure` encodes `id`, `kind`, `reason`, and `hint`.
- **Existing AGY turn loop ([`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy) and [`tools/tillr-run/backends/agy/ending-guard`](../../tools/tillr-run/backends/agy/ending-guard)):** when `ending-guard enabled` exits `0` (`TILLR_NODE_ENDING_CONTRACT` set with `kind != "land"`), `run-agy` executes `agy` turn by turn (passing `--resume "$conv_id"` on continuation turns when a prior envelope carries `conversation_id`), appends every turn's envelope to `$all_out` (`cat "$turn_out" >>"$all_out"`), checks `"status": "SUCCESS"` in the turn envelope and `ending-guard satisfied`, stops early if `TILLR_PAUSE_REQUEST` exists, and sends at most `max_nudges` (`DEFAULT_MAX_NUDGES = 2`) continuation turns before emitting all accumulated turn envelopes on stdout (`cat "$all_out"`). [`AgyDialect`](../../tools/tillr-run/extract/dialects.go) parses that multi-envelope stream via `agyRunEnvelopes`, taking response text from the final envelope while counting events and summing `usage` token counters across every envelope. Without an enabled ending contract, `run-agy` directly `exec`s `agy`. `rg -n 'TILLR_AUDIT' tools/tillr-run/backends/agy/run-agy` returns no matches.

---

## 2. Settled AGY between-turn `tillr-audit` guard (`D-ACAL2`, `D-ACAL3`)

*Designer's decisions ([`D-ACAL1`](#D-ACAL1)–[`D-ACAL3`](#D-ACAL3)); the owner may overturn any entry.*

### 2.1 Environment contract (parity with Pi and Claude Code)

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `TILLR_AUDIT_CYCLE` | *(unset / empty)* | Audit cycle ID bound to the `agy` run. When empty or unset, the audit guard is inactive and `run-agy` preserves its exact existing behavior (direct `exec` when `ending-guard enabled` also exits `1`). |
| `TILLR_AUDIT_STORE` | `.tillr/state.db` | Store path passed to `tillr-audit verify --store`, matching `verifyAuditCycle` in [`tools/tillr/loops/hooks/pi-tillr-audit.mjs`](../../tools/tillr/loops/hooks/pi-tillr-audit.mjs) and [`tools/tillr/loops/hooks/claude-tillr-audit-hook.sh`](../../tools/tillr/loops/hooks/claude-tillr-audit-hook.sh). |
| `TILLR_AUDIT_BIN` | `tillr-audit` | Verifier binary invoked by `run-agy`, matching both shipped adapters and supporting deterministic fake-verifier injection in integration tests. |

### 2.2 Between-turn loop, pass predicate, nudges, and refusal exit

When `TILLR_AUDIT_CYCLE` is non-empty, `run-agy` enters its between-turn loop even when `ending-guard enabled` exits `1`:

1. **Nudge budget:** if `ending-guard enabled` exits `0`, `max_nudges` comes from `ending-guard max-nudges`; otherwise `max_nudges` defaults to `2` (matching `DEFAULT_MAX_NUDGES = 2` in [`ending-guard`](../../tools/tillr-run/backends/agy/ending-guard)).
2. **Turn verification trigger:** after each `agy` turn exits `0` with `"status": "SUCCESS"` in the turn envelope, `run-agy` checks `ending-guard satisfied` (when enabled) and runs:
   ```sh
   "$audit_bin" verify --store "$audit_store" --cycle "$audit_cycle" --json
   ```
   capturing stdout into `audit-verify.json` beside the brief (`lane_path "$brief" audit-verify.json`) and appending verifier stderr to `stream.err`.
3. **Fail-closed pass predicate (`D-ACAL2`):** the audit check passes if and only if the verifier exits `0` **and** `audit-verify.json` parses as a JSON object with `"ok": true` (matching `verifyAuditCycle` in [`pi-tillr-audit.mjs`](../../tools/tillr/loops/hooks/pi-tillr-audit.mjs)). A missing or non-executable `TILLR_AUDIT_BIN`, non-zero exit code, malformed JSON, or `"ok": false` fails the audit check.
4. **Continuation nudge (`D-ACAL3`):** if either `ending-guard` (when enabled) or the audit check is unsatisfied, `TILLR_PAUSE_REQUEST` does not exist, and `nudges < max_nudges`, `run-agy` updates `conv_id` from `"conversation_id"` when present, increments `nudges`, writes a continuation prompt (`ending-nudge.md` beside the brief) combining any unsatisfied `ending-guard nudge` output with structured missing-checkpoint diagnostics formatted from `audit-verify.json` (listing `cycle_id`, `loop_id`, and each `CheckpointFailure`'s `id`, `kind`, `reason`, and `hint`, or the verifier error diagnostic when JSON is unavailable), and runs the next turn (passing `--resume "$conv_id"` when `conv_id` is non-empty, and appending each turn's envelope to `$all_out`).
5. **Refusal when unsatisfied at the cap (`D-ACAL3`):** when `nudges >= max_nudges` and the audit cycle is still unsatisfied (and `TILLR_PAUSE_REQUEST` does not exist), `run-agy`:
   - emits all accumulated turn envelopes (`cat "$all_out"`) to stdout (preserving the multi-envelope `AgyDialect` / `agyRunEnvelopes` accounting contract in [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go)),
   - emits structured missing-checkpoint diagnostics (the `audit-verify.json` payload or a structured fallback JSON diagnostic naming `cycle_id` and the failure reason) to stderr, and
   - **exits `3`** — refusing to end the run as done, distinct from `0` (success), `2` (preflight refusal that ran nothing), and `124` (wall timeout).
6. **Pause and harness failure precedence:** if `agy` exits non-zero, returns an envelope without `"status": "SUCCESS"`, or `TILLR_PAUSE_REQUEST` exists on disk, `run-agy` breaks out of the loop immediately without sending more nudges, emits `$all_out`, and preserves the harness exit code (`$rc`).
7. **Satisfied exit:** once both `ending-guard` (if enabled) and the audit check pass, `run-agy` emits all accumulated turn envelopes (`cat "$all_out"`) to stdout and exits `0`.

---

## 3. Build scope, integration tests, and post-land graduation

The `build` seat implements only:

1. **Adapter and docs:** add the between-turn `TILLR_AUDIT_CYCLE` check in [`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy) and document the audit-guard contract in [`tools/tillr-run/backends/agy/README.md`](../../tools/tillr-run/backends/agy/README.md). Do not edit [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md) in the build commit (per [`D-ACAL1`](#D-ACAL1) / [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1)).
2. **Integration test against the fake AGY harness:** extend [`tools/tillr-run/backends/agy/testdata/fake-agy.sh`](../../tools/tillr-run/backends/agy/testdata/fake-agy.sh) and add new test files `tools/tillr-run/backends/agy/testdata/audit-guard.test.sh` and `tools/tillr-run/backends/agy/testdata/fake-tillr-audit.sh` (emitting valid `VerifyResult` JSON with `ok`, `cycle_id`, `loop_id`, `state`, `passed`, `failures: [{id, kind, reason, hint}]`, and `checked_at`) covering:
   - `TILLR_AUDIT_CYCLE` unset: direct `exec`, zero `tillr-audit` invocations, exit `0`.
   - Audit satisfied on turn 1: one turn, one `verify --store ... --cycle ... --json` call, exit `0`.
   - Audit fails turn 1 then satisfies turn 2: continuation nudge includes structured checkpoint `id`/`reason`/`hint` diagnostics, two turns, exit `0`.
   - Audit never satisfied: `1 + max_nudges` turns, all accumulated turn envelopes on stdout (so `AgyDialect` / `agyRunEnvelopes` accounts for every turn), structured missing-checkpoint diagnostics on stderr and `audit-verify.json`, exit `3`.
   - Missing `TILLR_AUDIT_BIN`: fails closed with diagnostics and exit `3`.
   - Combined `ending-guard` + `TILLR_AUDIT_CYCLE`: ending satisfied on turn 1 while audit fails continues nudging for audit only and exits `3` if still unsatisfied.
   - `TILLR_PAUSE_REQUEST` present: stops immediately without extra nudges and preserves exit `0`.
3. **Formatting and pack sync:** run `just format` and `just pack-sync` so mirrored files under `yolo-packs/tillr/` match `tools/tillr-run/backends/agy/`.
4. **Post-land graduation:** after the build commit lands on trunk, fold the AGY row into [`docs/reference/composable-audit-loops.md`](../reference/composable-audit-loops.md#cross-harness-adapters) and retire this design file per [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1).

---

## Decision Ledger

All entries below are **designer's decisions** (from an operator request; not owner rulings — the owner may overturn any entry). Under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero new open questions block build.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-ACAL1"></a>`D-ACAL1` | **Specify the unbuilt AGY `tillr-audit` adapter in standalone `docs/design/agy-audit-loop-adapter.md` rather than editing `docs/reference/composable-audit-loops.md` ahead of implementation.** Keeps the graduated reference truthful to built code and folds the AGY row into Section 3 only after the build lands. | Designer's decision (2026-12-22, open to owner overturn) | [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1), [Section 1](#1-ground-truth-on-145e79b2) |
| <a id="D-ACAL2"></a>`D-ACAL2` | **Bind the AGY audit guard to `TILLR_AUDIT_CYCLE`, `TILLR_AUDIT_STORE` (default `.tillr/state.db`), and `TILLR_AUDIT_BIN` (default `tillr-audit`) inside `run-agy`'s between-turn loop beside `ending-guard`, passing explicit `--store`, `--cycle`, and `--json` flags and requiring both exit `0` and JSON `ok == true` while honoring `TILLR_PAUSE_REQUEST`.** Avoids duplicating predicate logic and matches the shipped Pi and Claude Code adapters. | Designer's decision (2026-12-22, open to owner overturn) | [`D-CAL2`](../reference/composable-audit-loops.md#D-CAL2), [Section 2](#2-settled-agy-between-turn-tillr-audit-guard-d-acal2-d-acal3) |
| <a id="D-ACAL3"></a>`D-ACAL3` | **Enforce blocking on unsatisfied audit cycles in `run-agy` via bounded continuation nudges (`max_nudges`, default `2`) carrying `CheckpointFailure` (`id`, `kind`, `reason`, `hint`) diagnostics and exit `3` with structured stderr diagnostics if still unsatisfied at the cap, leaving [`OQ-CAL1`](../reference/composable-audit-loops.md#OQ-CAL1) untouched for future global review.** Matches the shipped Pi and Claude Code adapters and [the Prose + Mechanical Enforcement Principle](../reference/tillr-principles.md#4-the-prose--mechanical-enforcement-principle), while keeping exit `3` distinct from preflight refusal (`2`) and wall timeout (`124`). | Designer's decision (from filed operator request, 2026-12-22, open to owner overturn) | [`D-CAL2`](../reference/composable-audit-loops.md#D-CAL2), [Section 2.2](#22-between-turn-loop-pass-predicate-nudges-and-refusal-exit) |
