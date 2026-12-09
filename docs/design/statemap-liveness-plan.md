---
title: "statemap liveness, bounded-retry, and non-retryable-error checks — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-09
planning-actions: none
depends-on:
  - statemap-liveness.md
  - statemap.md
summary: "Surveyed at commit 713ba5c4cde0 (2026-12-09): zero open questions block build, and six sequential single-commit tasks (sml-1 through sml-6) extend tools/statemap (.sm parser, SM006–SM010 static checks, Go router codegen, SQLite trigger codegen, exporter/CLI/verify wiring) and retrofit all 15 existing .sm specs under tools/ with --liveness enabled in tools/gate/checks/statemap.json."
---

# `statemap` liveness, bounded-retry, and non-retryable-error checks — implementation plan

**Design:** [`statemap-liveness.md`](./statemap-liveness.md)
**Tree surveyed at:** `713ba5c4cde0` (2026-12-09)

All decisions in [`statemap-liveness.md`](./statemap-liveness.md#6-decision-ledger) (`D-SML1`–`D-SML7`) are designer decisions open to owner overturn. Tasks `sml-1` through `sml-6` wait on zero open questions and build sequentially.

## Ground truth on HEAD

- **`tools/statemap` module layout:** `spec/` (`model.go`, `parser.go`), `check/` (`check.go`), `codegen/` (`codegen.go`, `sql.go`), `export/` (`export.go`), `verify/` (`verify.go`), `cmd/statemap/main.go`, and `cmd/statemap-repo-check/main.go`. `tools/statemap/go.mod` has zero external `require` dependencies.
- **No `bounded` codegen exists:** `rg -n 'Bounded' tools/statemap/codegen/codegen.go tools/statemap/codegen/sql.go` returns exit `1` (zero matches) on 2026-12-09.
- **15 tracked `.sm` specs under `tools/`:** `fd -e sm . tools/ | sort` returns 7 router-mode specs and 8 storage-mode specs; `rg -n 'bounded ' tools/ --glob '*.sm'` finds zero `bounded` transition directives on 2026-12-09.
- **Gate check:** [`tools/gate/checks/statemap.json`](../../tools/gate/checks/statemap.json) runs `go run -C tools/statemap ./cmd/statemap-repo-check` with a 500 ms fast budget.

## Map and traps

- **Zero external dependencies ([D-SM2](./statemap.md#D-SM2)):** `tools/statemap/go.mod` must remain strictly Go stdlib only.
- **Working directory with `go -C tools/statemap run`:** `-C tools/statemap` changes the working directory to `tools/statemap` before opening positional file arguments. Always pass `"$PWD/$f"` when invoking `statemap` on repo-root-relative paths from the repo root.
- **Single-package `go test` invocations:** Avoid multi-package `...` wildcards in lane verification commands; run one package per `go test` invocation with `-timeout 60s`.
- **Drain architecture rules (`TestArchitecture` in `tools/tillr-drain/architecture_test.go`):** In `sml-6`, do not add new domain `.go` files to `tools/tillr-drain/drain/` and do not add fields or mutexes to `struct Loop`. Verify `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`.
- **Pack mirror and formatting:** Any commit touching `tools/tillr*` must run `just format` after staging new files and `just pack-sync` so pack mirrors (the derived pack copy of `tools/tillr*`) stay in sync.

## Tasks

### Task sml-1: Extend .sm AST and parser for locks, held states, error classes, and bounded-retry fields

Add `State.Locks`, `State.Held`, `ErrorClass`, `Machine.Errors`, `Event.ErrorField`, `Transition.OnError`, `BoundedSpec.EscalateEffect`, `StorageConfig.RetryColumns`, and `StorageConfig.ErrorColumn` to `tools/statemap/spec/model.go` and parse them in `tools/statemap/spec/parser.go` ([Section 2](./statemap-liveness.md#2-sm-dsl-extensions), [`D-SML1`](./statemap-liveness.md#D-SML1)–[`D-SML3`](./statemap-liveness.md#D-SML3)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test -timeout 60s ./spec -v`
- **Criteria:**
  - **c1:** `tools/statemap/spec/parser.go` parses `locks=<csv>` and `held` on `state` declarations (inline and indented), top-level `error <name> <non_retryable|retryable> [escalate=<state>]` stanzas (with `code` and `rationale:`), `error_field <Field>` on `event`, `on_error <name>` and `bounded <counter> max=<N> escalate=<state> [escalate_effect=<Effect>]` on transitions, and `retry_column`/`error_column` in `storage:` blocks with exact `file:line` error diagnostics.
  - **c2:** Existing `.sm` specs parse identically with zero regressions, and table-driven tests in `tools/statemap/spec/parser_test.go` cover valid forms and malformed syntax errors for every new directive.
  - **c3:** `tools/statemap/go.mod` retains zero external `require` directives.

### Task sml-2: Implement static liveness, lock, bounded-retry, and non-retryable-error checks (SM006–SM010)

Add `CheckWithOptions(m *spec.Machine, opts Options) Result` (keeping `Check(m)` as default `Liveness: false`) and rules `SM006`–`SM010` to `tools/statemap/check/check.go` ([Section 3](./statemap-liveness.md#3-static-verification-rules-sm006sm010), [`D-SML4`](./statemap-liveness.md#D-SML4), [`D-SML5`](./statemap-liveness.md#D-SML5), [`D-SML7`](./statemap-liveness.md#D-SML7)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sml-1
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test -timeout 60s ./check -v`
- **Criteria:**
  - **c1:** `SM006` rejects sink SCCs with no path to a `terminal` or `human_wait` state (router mode) or `terminal`/`reclaimable` state (storage mode with terminal/reclaimable states).
  - **c2:** `SM007` enforces that every `locks=<resource>` state is a timed `wait` state escalating to a lock-free state, has no unbounded cycle holding `<resource>`, and can reach a lock-free state; `SM008` validates `bounded` counter typing against event `input` integer fields or `storage.retry_column` and ensures `escalate` exits the retry SCC.
  - **c3:** `SM009` enforces that every `non_retryable` error escalates to a lock-free `held` or `terminal` state, never self-loops or retries, and is handled on every lock-holding or retryable state receiving an `error_field` event; `SM010` (under `Options{Liveness: true}`) rejects prose-only `witness` bypasses on `wait`/lock-holding cycles. Table-driven tests in `tools/statemap/check/check_test.go` include a minimal `TILLR-34` reproduction (`ReasonTrunkRewritten` spinning while holding `lane_lock`) caught statically by `SM007`/`SM009`.

### Task sml-3: Extend Go router codegen with lock metadata, ErrorClass precedence, and runtime bounded escalation

Update `tools/statemap/codegen/codegen.go` to emit `State.IsHeld()`, `State.HeldLocks()`, `ErrorClass` enum/helpers, `TransitionResult.Escalated` / `TransitionResult.ErrorClass`, non-retryable `on_error` precedence before retry guards in `Step()`, and runtime `in.<Counter> >= <N>` escalation (with optional `escalate_effect` on `Handlers`) ([Section 4.1](./statemap-liveness.md#41-go-router-codegen-toolsstatemapcodegencodegengo), [`D-SML3`](./statemap-liveness.md#D-SML3), [`D-SML4`](./statemap-liveness.md#D-SML4)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sml-2
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test -timeout 60s ./codegen -v`
- **Criteria:**
  - **c1:** Generated router Go code compiles cleanly (`go/format.Source`), emits `IsHeld()`, `HeldLocks()`, and (when `Errors` is non-empty) `ErrorClass` constants plus `IsNonRetryable()` and `EscalateState()`, and adds `Escalated` and `ErrorClass` fields to `TransitionResult`.
  - **c2:** In `Step()`, declared `non_retryable` `on_error` branches are dispatched before retryable/guarded edges on `(state, event)`, and `bounded <Counter> max=<N> escalate=<state>` edges automatically return `To: State<Escalate>` with `Escalated: true` (invoking `escalate_effect` when declared) once `in.<Counter> >= <N>`.
  - **c3:** End-to-end tests in `tools/statemap/codegen/codegen_test.go` compile and execute generated Go code proving `ReasonTrunkRewritten` escalates immediately to `held`, `RetryCount == max` escalates with `Escalated == true`, and existing router specs without new annotations remain backward-compatible.

### Task sml-4: Extend SQLite DDL and trigger codegen for retry_column bounds and non-retryable errors

Update `tools/statemap/codegen/sql.go` to emit `CHECK` column metadata and `BEFORE UPDATE` `RAISE(ABORT)` triggers for declared `retry_column` bounds and `error_column` non-retryable errors ([Section 4.2](./statemap-liveness.md#42-sqlite-codegen-toolsstatemapcodegensqlgo), [`D-SML6`](./statemap-liveness.md#D-SML6)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sml-3
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test -timeout 60s ./codegen -v`
- **Criteria:**
  - **c1:** Storage-mode specs without `retry_column` or `error_column` generate byte-identical Go and SQL output.
  - **c2:** Storage-mode specs declaring `retry_column` + `bounded` emit `CHECK (<col> >= 0 AND <col> <= <N>)` metadata and a `<table>_sm_retry_bound_<col>` `BEFORE UPDATE` trigger aborting retries past `<N>` without escalating; specs declaring `error_column` + `non_retryable` emit a `<table>_sm_non_retryable` `BEFORE UPDATE` trigger enforcing transition to the declared `escalate` state.
  - **c3:** Unit tests in `tools/statemap/codegen/codegen_test.go` verify deterministic SQL output and trigger SQL syntax for both positive and negative cases.

### Task sml-5: Wire liveness annotations into Markdown export, verify, and CLI subcommands

Update `tools/statemap/export/export.go`, `tools/statemap/verify/verify.go`, `tools/statemap/cmd/statemap/main.go`, and `tools/statemap/cmd/statemap-repo-check/main.go` to render lock/held/error/bounded annotations in Markdown/Mermaid and expose `--liveness` on `check`, `verify`, and `statemap-repo-check` ([Section 4.3](./statemap-liveness.md#43-export-verify-and-cli-wiring), [`D-SML7`](./statemap-liveness.md#D-SML7)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sml-4
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test -timeout 60s ./export -v && go -C tools/statemap test -timeout 60s ./verify -v && go -C tools/statemap test -timeout 60s ./cmd/statemap -v && go -C tools/statemap test -timeout 60s ./cmd/statemap-repo-check -v`
- **Criteria:**
  - **c1:** `export.RenderMarkdown` renders `locks=...`, `held`, the `Error Classes` table (when errors are declared), and `on_error`/`escalate_effect` details deterministically while keeping exported Markdown valid under `uvx vantage-check`.
  - **c2:** `statemap check --liveness`, `statemap verify --liveness`, and `statemap-repo-check --liveness` (plus `"liveness": true` in `.statemap.json`) activate `SM010` and return exit `1` on violations.
  - **c3:** Unit tests across `tools/statemap/export`, `tools/statemap/verify`, `tools/statemap/cmd/statemap`, and `tools/statemap/cmd/statemap-repo-check` verify `--liveness` flag handling, `.statemap.json` parsing, and Markdown export golden output.

### Task sml-6: Retrofit all 15 existing .sm specs under tools/ and enable --liveness in the gate

Apply `locks=`, `held`, `error ... non_retryable`, and `bounded` (or structured monotonic witness) annotations across all 15 `.sm` specs under `tools/` per [Section 5](./statemap-liveness.md#5-retrofit-plan-for-tillrs-15-existing-sm-specs) (starting with `tools/tillr-drain/internal/candland/candidate-landing.sm` to model `TILLR-34` / `ReasonTrunkRewritten`), regenerate their `zz_generated_*.go`, `.sql`, and exported Markdown files, update any impacted Go handlers/tests, enable `--liveness` in `tools/gate/checks/statemap.json`, run `just format`, and run `just pack-sync` so pack mirrors match.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sml-5
- **Waits on questions:** none
- **Verify:** `for f in $(fd -e sm . tools/ | sort); do go -C tools/statemap run ./cmd/statemap check --liveness "$PWD/$f" || exit 1; done && go -C tools/statemap run ./cmd/statemap-repo-check --liveness && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/candland && go -C tools/tillr-drain test -timeout 60s ./internal/holdlifecycle && go -C tools/tillr-drain test -timeout 60s ./internal/lanelease && go -C tools/tillr-drain test -timeout 60s ./internal/alertrouting`
- **Criteria:**
  - **c1:** All 15 `.sm` specs under `tools/` pass `statemap check --liveness` and `statemap-repo-check --liveness` with zero findings and zero Go/SQL/Markdown drift.
  - **c2:** `tools/tillr-drain/internal/candland/candidate-landing.sm` declares `locks=lane_lock`, `held`, `error trunk_rewritten non_retryable escalate=candidate_held`, and typed `bounded` retry counters; unit tests in `tools/tillr-drain/internal/candland` prove `ReasonTrunkRewritten` escalates directly to `candidate_held` and retry exhaustion escalates cleanly without spinning.
  - **c3:** `tools/gate/checks/statemap.json` runs `./cmd/statemap-repo-check --liveness`, `TestArchitecture` in `tools/tillr-drain` passes with zero new domain files in `drain/` and zero new fields/mutexes on `struct Loop`, and `just pack-sync` + `just fast-checks` pass.
