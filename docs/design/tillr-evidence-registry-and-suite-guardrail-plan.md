---
title: "Evidence Registry and Whole-Suite Lane Guardrail — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-evidence-registry-and-suite-guardrail.md
summary: "Ordered single-commit build tasks for docs/design/tillr-evidence-registry-and-suite-guardrail.md, cutting Phases 1 to 5 as immediately dispatchable slices while holding only Phase 6 (in-lane verify and granted-suite pass publication) on OQ-ER1."
---

# Evidence Registry and Whole-Suite Lane Guardrail — implementation plan

**Design:** [`tillr-evidence-registry-and-suite-guardrail.md`](./tillr-evidence-registry-and-suite-guardrail.md)
**Design stamped at:** `c288debbbafa7f8ab62e9e5ef4e40b1738301db3`
**Tree surveyed at:** `df35b7da` (2026-12-02)

## Ground truth and standing traps

1. **What already exists on `HEAD` (`df35b7da`):**
   - Tasks `t1` through `t5` (Phases 1–5) are built on `HEAD`; only `t6` remains held on [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1).
   - The `Format: 3` evidence registry (`<git-common-dir>/tillr-gate/evidence/by-key/`, `by-commit/`, `logs/`), `tillr-gate forget` tombstone, contradiction episodes ([`OQ-ER3`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) / [`D-GR21`](../reference/gate.md#D-GR21)), and `TILLR_RUN_ID` write skip live in [`tools/tillr-gate/evidence.go`](../../tools/tillr-gate/evidence.go), [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go), [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go), and [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go).
   - Cross-stage reuse in `HeavyRunner`, `fixer-gate`, and `base-replay` runs through `tillr-gate checks` / `tillr-gate tree-check` ([`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go)), and per-test trunk-proof disabling lives in [`tools/tillr/disabledtests`](../../tools/tillr/disabledtests) and [`tools/tillr-gate/shards/disabled.go`](../../tools/tillr-gate/shards/disabled.go).
   - Per-run `$TILLR_EVIDENCE_FILE` snapshot staging, the `TrustContract` digest in `## Facts carried`, and ungranted whole-suite verification rewriting live in [`tools/tillr-drain/internal/evidencebrief/`](../../tools/tillr-drain/internal/evidencebrief/), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), and [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go).
   - Seam A (`--cache` refusal, `--slot-class proof` refusal, single-use `<store>/suite-grants/<run_id>/<slug>.json` grants, three-remedy output, and `shim.refusal` logging) lives in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), [`tools/tillr-gate/shards/cli.go`](../../tools/tillr-gate/shards/cli.go), and [`tools/tillr-gate/shards/suitegrant.go`](../../tools/tillr-gate/shards/suitegrant.go); Seam B (`go test` and ungranted `go run ... tillr-gate shards` guardrails) lives in [`tools/tillr-run/shims/bin/go`](../../tools/tillr-run/shims/bin/go) and [`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh).
   - Operator refusal and reuse surfaces live in [`tools/tillr-trace/`](../../tools/tillr-trace/) (`refusals` and `run`), [`tools/tillr-view/`](../../tools/tillr-view/) (`ShimRefusalsPanel` and gate `reused`/`executed` counts), [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), and [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go).

2. **Standing traps every task must honor:**
   - **Pack mirror parity:** every task touching `tools/tillr*` must run `just format` (after `git add` on new files) and `just pack-sync` in the same commit (`go run -C tools/tillr ./cmd/pack-sync-check`).
   - **`tools/tillr-drain` `TestArchitecture` rules:** any task touching `tools/tillr-drain` must keep `drain/` free of new domain `.go` files (put new code under `tools/tillr-drain/internal/<pkg>` with a `// tillr-arch` layer header in `doc.go`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, keep `struct Loop` within its field and mutex ceilings, and pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
   - **Documentation contract (`tillr-docs`):** any new `tillr-gate <face>` or `tillr-trace <subcommand>` named in a module `README.md` or [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) must ship with `--help` (exit `0` on `stdout`) in the same commit so [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs) stays green.
   - **Shared lane-shim boundary:** `tools/tillr-run/shims/go` must share `<run-scratch>/shims/bin`, read-only `config.env`, self-stripping `PATH` chaining (preserving `/home/agent/.yolo/bin/block/`), and `$TILLR_TRACE_DIR/shim-refusals.jsonl` (`kind: "shim.refusal"`) with [`tillr-lane-shims.md`](./tillr-lane-shims.md) (`D-LS1`–`D-LS3`, `D-LS9`, `D-LS10`), creating `tools/tillr-run/shims/` cleanly if [`tillr-lane-shims.md`](./tillr-lane-shims.md) has not landed yet or adding `go` into it if it has.
   - **Single-writer module ordering:** `t1 -> t4a` serializes `tools/tillr-gate/`; `t1 -> t2 -> t3` serializes `tools/tillr-drain/`; `t3 -> t4b` serializes `tools/tillr-run/`.

## Tasks

### Task t1: Build the Format 3 evidence registry and forget face in tillr-gate

Converge gate result storage in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go), [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go), [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), and [`tools/gate/`](../../tools/gate/) onto `<git-common-dir>/tillr-gate/evidence/` (`by-key/<fingerprint>.{pass,fail}.json`, `by-commit/<commit_sha>.json`, and `logs/<fingerprint>-<run_id>.log`). Write pass and fail records atomically via temp-file rename with no global lock, embed structured failing cases (`name`, `where`, `assertion`, `reproduce`), `log_sha256`, and bounded log excerpts on failures, add `tillr-gate forget` tombstone support (with `--help` parity if documented in `README.md` or `SKILL.md`), preserve `enable.go` contradiction/disabled episode handling ([`OQ-ER3`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3)), and skip publishing registry entries whenever `TILLR_RUN_ID` is non-empty while [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) remains open (`D-ER1`–`D-ER3`, `D-ER10`). Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `cd tools/tillr-gate && go test . -run 'Memory|Evidence|Forget|Enable|Contradict'`
- **Criteria:**
  - **c1:** `tillr-gate` writes atomic `Format: 3` check entries under `<git-common-dir>/tillr-gate/evidence/by-key/<fingerprint>.{pass,fail}.json`, `by-commit/<commit_sha>.json`, and `logs/` only when inputs are clean before and after execution and the recomputed fingerprint is unchanged, embedding structured failing cases, `log_sha256`, and bounded excerpts on failures (`D-ER1`–`D-ER3`).
  - **c2:** A fingerprint holding both `.pass.json` and `.fail.json` (not a `forget` tombstone) triggers whole-check contradiction disabling ([`OQ-ER3`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) / `enable.go`), while `tillr-gate forget` writes a tombstone that forces re-execution without disabling the check.
  - **c3:** When `TILLR_RUN_ID` is set in the environment, `tillr-gate` publishes no reusable registry entry, and `just pack-sync` (`go run -C tools/tillr ./cmd/pack-sync-check`) and `go run -C tools/tillr ./cmd/tillr-docs-check` pass.

### Task t2: Reuse and publish evidence registry entries in HeavyRunner, fixer-gate, and base-replay

Wire [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), [`tools/tillr-drain/heavyrun/heavy_progress.go`](../../tools/tillr-drain/heavyrun/heavy_progress.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), and [`tools/tillr-loop/`](../../tools/tillr-loop/) to consult and publish `<git-common-dir>/tillr-gate/evidence/` (`by-key` and `by-commit`) on clean checkouts outside worker runs. Honor `tools/tillr-drain` `TestArchitecture` rules: put any new domain `.go` files in a `tools/tillr-drain/internal/<pkg>` package with a `// tillr-arch` header in `doc.go` (never as a new domain `.go` file in `drain/`), keep `*_bridge.go` and `*_aliases.go` wrappers to at most 10 lines, keep `struct Loop` within its field and mutex ceilings, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `cd tools/tillr-drain && go test . -run '^TestArchitecture$' && go test ./heavyrun -run 'Evidence|Reuse|Progress' && go test ./drain -run 'BaseReplay|FixerGate|Heavy'`
- **Criteria:**
  - **c1:** `HeavyRunner`, `fixer-gate`, and clean `base-replay` runs outside worker lanes reuse matching `by-key` tree passes and publish fresh clean-checkout `by-key` and `by-commit` entries without re-running suites already proved on identical input fingerprints.
  - **c2:** Contradicted fingerprints found during base replay or trunk proof disable the check and clear or update holds per [`OQ-ER3`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) while preserving per-test `disabled_tests` handling.
  - **c3:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `go run -C tools/tillr ./cmd/pack-sync-check` pass.

### Task t3: Stage TILLR_EVIDENCE_FILE snapshots, brief trust digest, and verification normalization

Stage `<run-scratch>/evidence.json` (`TILLR_EVIDENCE_FILE`) with size-capped failure logs under `<run-scratch>/evidence-logs/` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), [`tools/tillr-drain/internal/runhistory/refusal_cases.go`](../../tools/tillr-drain/internal/runhistory/refusal_cases.go), and [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go). Render the bounded digest and three-step intermittent-reproduction trust wording in `## Facts carried` (`D-ER4`), and rewrite ungranted whole-suite verification lines (`go test ./...` and whole-module `tillr-gate shards`) in staged briefs to `go test -exec true ./...` plus targeted `-run` commands (`D-ER7`). Honor `tools/tillr-drain` `TestArchitecture` rules: place new `tillr-drain` domain code under `tools/tillr-drain/internal/<pkg>` with `// tillr-arch` in `doc.go`, keep `*_bridge.go` / `*_aliases.go` wrappers <= 10 lines, keep `struct Loop` within its field and mutex ceilings, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Evidence|FactsCarried|VerificationRewrite|LandingCall' && go -C tools/tillr-run test ./run -run 'Evidence'`
- **Criteria:**
  - **c1:** Initial worker dispatches and resumed gate or review turns stage a per-run snapshot at `$TILLR_EVIDENCE_FILE` alongside bounded failure logs in the run's scratch directory and render the trust contract and three-step reproduction instructions in `## Facts carried` (`D-ER4`).
  - **c2:** Unless an item carries a loop-staged suite grant, staging rewrites whole-suite `go test ./...` and whole-module `tillr-gate shards` lines in `{{VERIFICATION}}` to `go test -exec true ./...` plus targeted tests (`D-ER7`).
  - **c3:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `go run -C tools/tillr ./cmd/pack-sync-check` pass.

### Task t4a: Enforce the whole-suite and proof-slot guard with single-use grants in tillr-gate shards

Complete Seam A inside [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards) (`cli.go`, `edges.go`, `runner.go`): whenever `TILLR_RUN_ID` is set and the target module resolves inside the repository or `.forks` (outside `$TMPDIR` and the durable scratch directory exempted by `CheckCachedWorkerRefusal` in [`edges.go`](../../tools/tillr-gate/shards/edges.go)), refuse any reserved `proof` slot class and refuse whole-module shard runs with exit code `1` unless a loop-staged single-use grant file outside the worktree authorizes that `(run_id, module)` on the ordinary slot class and marks itself spent ([`OQ-ER2`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2), `D-ER5`). Format refusals with the three diff-derived remedies (`go test -exec true ./...`, targeted `-run` for edited `*_test.go` files, and any staged `$TILLR_EVIDENCE_FILE` reproduce command, `D-ER6`) and append `kind: "shim.refusal"` (`rule: "whole-suite"`, `tool: "tillr-gate"`) to `$TILLR_TRACE_DIR/shim-refusals.jsonl` fail-open on log I/O (`D-ER8`). Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `cd tools/tillr-gate && TILLR_RUN_ID=test-run go test ./shards -run 'Cached|Refusal|Grant|Shards'`
- **Criteria:**
  - **c1:** With `TILLR_RUN_ID` set, `tillr-gate shards` refuses `proof`-class runs and ungranted whole-module runs on repository and `.forks` modules with exit `1`, prints the three remedies (`D-ER6`), and appends one `shim.refusal` JSONL record to `$TILLR_TRACE_DIR/shim-refusals.jsonl` (`D-ER8`), while synthetic fixture modules under `$TMPDIR` pass unchanged.
  - **c2:** A loop-staged grant file outside the worktree permits exactly one whole-module `tillr-gate shards` run for its named `(run_id, module)` on the ordinary slot class and refuses a second spend ([`OQ-ER2`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2)).
  - **c3:** `go run -C tools/tillr ./cmd/pack-sync-check` passes.

### Task t4b: Stage the lane go shim and whole-suite refusal remedies in tillr-run

Implement Seam B in `tools/tillr-run/shims/go` and stage it from [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) into `<run-scratch>/shims/bin` (`0555`) with a read-only `config.env` (`0444`), sharing the shim directory, self-stripping `PATH` chaining (preserving `/home/agent/.yolo/bin/block/`), and `$TILLR_TRACE_DIR/shim-refusals.jsonl` schema with [`tillr-lane-shims.md`](./tillr-lane-shims.md) (`D-LS1`–`D-LS3`, `D-LS9`, `D-LS10`). Under `TILLR_RUN_ID`, allow non-`test` subcommands, `go test` with `-c`/`-list`/`-exec true`, modules outside the repository (`$TMPDIR`), narrowing `-run` patterns, and single packages with at most 25 top-level tests; refuse `...` wildcards without a narrowing `-run` and unnarrowed single packages exceeding 25 top-level tests with exit `1`, printing the three diff- and `$TILLR_EVIDENCE_FILE`-derived remedies (`D-ER5`, `D-ER6`, `D-ER8`, [`OQ-LS2`](./tillr-lane-shims.md#OQ-LS2)). Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t3
- **Waits on questions:** none
- **Verify:** `cd tools/tillr-run && go test ./run -run 'GoShim|Shim|WholeSuite'`
- **Criteria:**
  - **c1:** Under `TILLR_RUN_ID`, the staged `go` shim allows non-`test` subcommands, `-c`/`-list`/`-exec true`, external `$TMPDIR` modules, narrowing `-run` patterns, and `<= 25`-test single packages, chaining cleanly down `PATH` after stripping `$TILLR_SHIM_BIN`.
  - **c2:** Unnarrowed `go test ./...` (any `...` wildcard) and unnarrowed `> 25`-test single-package runs on repository modules exit `1`, print the compile, diff-derived `-run`, and `$TILLR_EVIDENCE_FILE` reproduce remedies on `stderr` with no bypass env var advertised, and append `kind: "shim.refusal"` (`tool: "go"`, `rule: "whole-suite"`) to `$TILLR_TRACE_DIR/shim-refusals.jsonl` even if worker shell env vars are mutated.
  - **c3:** `go run -C tools/tillr ./cmd/pack-sync-check` passes.

### Task t5: Surface whole-suite shim refusals and registry reuse counts in tillr-trace and tillr-view

Extend [`tools/tillr-trace/`](../../tools/tillr-trace/) (`refusals` subcommand and `run <id>` output, shipping `--help` parity for any newly documented subcommand) and [`tools/tillr-view/`](../../tools/tillr-view/) (Observatory Run Detail shim-refusal block plus gate and trunk-proof `reused` vs `executed` check counts) to read `.tillr/loop/run-*/shim-refusals.jsonl` and registry execution metadata on demand without writing derived trace rows into `.tillr/state.db` (`D-ER8`, [`OQ-LS4`](./tillr-lane-shims.md#OQ-LS4)). Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t2, t4a, t4b
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-trace test . -run 'Refusal|Run' && go -C tools/tillr-view test . -run 'Refusal|Reuse|Run'`
- **Criteria:**
  - **c1:** `tillr-trace refusals`, `tillr-trace run <id>`, and Observatory Run Detail display `whole-suite` shim refusals read on demand from `shim-refusals.jsonl` with zero writes to `.tillr/state.db` and no Home or `tillr view status` counter (`D-ER8`, [`OQ-LS4`](./tillr-lane-shims.md#OQ-LS4)).
  - **c2:** Gate and trunk-proof summaries and Observatory views report `reused` and `executed` check counts from the evidence registry.
  - **c3:** `go run -C tools/tillr ./cmd/pack-sync-check` and `go run -C tools/tillr ./cmd/tillr-docs-check` pass.

### Task t6: Apply the in-lane verify and granted-suite pass publication ruling

Settle registry pass write authority for check runs started inside a worker run once the owner rules [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1). If the owner rules Option A (only loop-owned runners outside a worker run write reusable passes), the reconciliation `plan` pass may cancel this task via `Cancelled by ruling` or narrow it to regression tests and marking `D-ER1` / [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) built, since `t1` already blocks registry writes under `TILLR_RUN_ID`. If the owner rules Option B, update [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go), [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards), and [`tools/tillr-drain/`](../../tools/tillr-drain/) (honoring `TestArchitecture`: new `tillr-drain` domain code in `tools/tillr-drain/internal/<pkg>` with `// tillr-arch` in `doc.go`, `<= 10`-line `*_bridge.go` / `*_aliases.go` wrappers, `struct Loop` within field and mutex ceilings, verified by `go -C tools/tillr-drain test . -run '^TestArchitecture$'`) so loop-invoked read-only `verify` hooks and single-use granted `tillr-gate shards` runs on a verified clean committed tree publish reusable passes. Run `just format` and `just pack-sync` in the same commit.

- **Seat:** build
- **After:** t1, t2, t4a
- **Waits on questions:**
  - [`docs/design/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) — chooses whether loop-invoked read-only verify commands and single-use granted lane suite runs publish reusable passes (Option B) or keep registry write authority strictly outside worker runs (Option A)
- **Verify:** `go -C tools/tillr-gate test . -run 'Memory|Evidence' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Registry pass write authority for read-only `verify` commands and single-use granted lane suite runs matches the owner's [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) ruling while dirty or ungranted worker runs never write to `<git-common-dir>/tillr-gate/evidence/`.
  - **c2:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `go run -C tools/tillr ./cmd/pack-sync-check` pass.
