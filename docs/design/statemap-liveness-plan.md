---
title: "statemap liveness, bounded-retry, and non-retryable-error checks: implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-19
planning-actions: none
depends-on:
  - statemap-liveness.md
  - ../reference/statemap.md
summary: "Built on main (verified at 14f465328c52, 2026-12-19): sml-1 through sml-5, initial candland/heavy liveness updates and --liveness gate enforcement in tools/gate/checks/statemap.json (closing sml-6 under D-SML8), sml-7 (ff16bf2b), and sml-8 (cc533acc) have all landed on main. Zero build tasks remain."
---

# `statemap` liveness, bounded-retry, and non-retryable-error checks: implementation plan

**Design:** [`statemap-liveness.md`](./statemap-liveness.md)
**Tree verified at:** `14f465328c52` (2026-12-19)

All decisions in [`statemap-liveness.md`](./statemap-liveness.md#6-decision-ledger) (`D-SML1`–`D-SML8`) are designer's decisions open to owner overturn. Every planned slice (`sml-1`–`sml-5`, `sml-6` closed by [`D-SML8`](./statemap-liveness.md#D-SML8), `sml-7` in `ff16bf2b`, and `sml-8` in `cc533acc`) has landed on `main`. Both [`statemap-liveness.md`](./statemap-liveness.md) and this companion plan are at `stage: BUILT` with zero remaining build work; this plan retires during graduation to `docs/reference/`.

## Ground truth on HEAD

- **Core `tools/statemap` liveness support is landed:** `spec/model.go` and `spec/parser.go` (`68e92c94`), `check/check.go` and `check/liveness.go` (`ece59498`), `codegen/codegen.go` (`bf86d475`), `codegen/sql.go` (`ac51bdf2`), and `export/verify/cmd` (`c466e49d`, `dea0b38d`) are all on `main` with zero external dependencies in `tools/statemap/go.mod`.
- **Gate check runs `--liveness`:** [`tools/gate/checks/statemap.json`](../../tools/gate/checks/statemap.json) invokes `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` (`e683fdfe`), which exits `0` across all 16 tracked `.sm` specs at `14f465328c52` (2026-12-19).
- **16 tracked `.sm` specs under `tools/`:** 8 router-mode specs (the 7 original router specs plus `tools/tillr-drain/internal/checkloop/check-round.sm` added in `a2d0bc18`) and 8 storage-mode specs.
- **Runtime-enforcement retrofit completed on `main`:** `sml-7` (`ff16bf2b`) retrofitted `held`, `locks=`, and non-retryable `on_error` routing across `candidate-landing.sm`, `alert-triage.sm`, `heavy-proof.sm`, `roll-lifecycle.sm`, and `hold-lifecycle.sm`, and `sml-8` (`cc533acc`) modeled timed `locks=lane_lock` ownership on `leased` and structured `witness "LeaseEpoch > prev"` enforcement in `lane-lease.sm`, `TxHandlers`, and drain callers. Zero build work remains.

## Landed baseline

All eight plan slices (`sml-1`–`sml-8`, with `sml-6` closed by [`D-SML8`](./statemap-liveness.md#D-SML8)) are on `main` and are not re-queued:

- **`sml-1` (`68e92c94`):** `.sm` AST and parser extensions in `tools/statemap/spec/`.
- **`sml-2` (`ece59498`):** Static rules `SM006`–`SM010` and `CheckWithOptions` in `tools/statemap/check/`.
- **`sml-3` (`bf86d475`):** Go router codegen (`IsHeld()`, `HeldLocks()`, `ErrorClass`, non-retryable `on_error` precedence, runtime `bounded` escalation) in `tools/statemap/codegen/codegen.go`.
- **`sml-4` (`ac51bdf2`):** Opt-in SQLite `retry_column` and `error_column` trigger codegen in `tools/statemap/codegen/sql.go`.
- **`sml-5` (`c466e49d`, `dea0b38d`):** Markdown/Mermaid annotation export, `verify.Options.Liveness`, and `--liveness` CLI flags.
- **`sml-6`, closed by [`D-SML8`](./statemap-liveness.md#D-SML8) (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`):** `TILLR-34` non-retryable trunk-refusal routing (`trunk_rewritten`, `trunk_worktree_uncommitted`), terminal conflict handoff, and structured split witnesses (`PartCount > prev`, `RefusalSeq > prev`) in `candidate-landing.sm`; unsupported cycle cleanup in `heavy-proof.sm`; and `--liveness` activation in `tools/gate/checks/statemap.json`. Its criteria `c1` and `c3` are met by this work. Its criterion `c2` asked for `locks=lane_lock` and typed `bounded` retry counters in `candidate-landing.sm`; both are withdrawn because `SM007` allows `locks=` only on timed `wait` states and the landing router has neither a wait state nor a retry counter. `lane_lock` ownership landed in `sml-8` on `lane-lease.sm`.
- **`sml-7` (`ff16bf2b`):** Retrofitted `locks=`, `held`, and `on_error` metadata, generated routers/reference docs, and unit tests across `candidate-landing.sm` (`split_held`), `alert-triage.sm` (`claimed` `locks=triage_claim`, `escalated` `held`), `heavy-proof.sm` (`running` `locks=heavy_lock,heavy_running_lock`, `faulted` `held`), `roll-lifecycle.sm` (`failed` `held`), and `hold-lifecycle.sm` (fault-held states, `error_field FaultReason` on `raise_fault`, and `non_retryable` errors `exec_setup_refused`, `preserve_failed`, `decision_collision`, `host_boundary_violation`).
- **`sml-8` (`cc533acc`):** Modeled `lane_lock` ownership (`state leased wait owner=drain timeout=30m escalate=free locks=lane_lock`) and structured monotonic `witness "LeaseEpoch > prev"` enforcement across all 9 cyclic events and 24 cyclic transitions in `lane-lease.sm`, `TxHandlers` (`in.LeaseEpoch > h.Epoch`), drain callers, generated artifacts, and tests.

## Map and traps

- **Zero external dependencies ([D-SM2](../reference/statemap.md#D-SM2)):** `tools/statemap/go.mod` must remain strictly Go stdlib only.
- **`SM007` lock-holding rule (`tools/statemap/check/liveness.go`):** Every `locks=<resource>` state must be a `wait` state with a positive `timeout` and an `escalate` target holding zero locks. Do not attach `locks=` to ordinary non-wait states or invent fake wait states in `candidate-landing.sm` (per `dba1f548`, each landing attempt ends at conflict handoff).
- **`SM009` error wire values (`tools/statemap/codegen/codegen.go`):** `errorWireValue` converts underscores in `.sm` error names to hyphens in Go `ErrorClass` string constants (for example, `error exec_setup_refused` generates `ErrorExecSetupRefused ErrorClass = "exec-setup-refused"`).
- **`SM010` structured witness matching (`tools/statemap/check/liveness.go`):** `structuredWitness` matches `^([\pL_][\pL\p{Nd}_]*)\s*(?:>|!=)\s*prev$` against fields declared on the transition's `event` `input` block (not `output`). Adding `locks=lane_lock` / `wait` to `leased` in `lane-lease.sm` activates `SM010` on its entire SCC, so all 9 cyclic events must carry `LeaseEpoch int64` on `input`.
- **Single-package and targeted `go test` invocations (`go/whole-suite`):** Avoid multi-package `...` wildcards in lane verification commands, and narrow any package with more than 25 tests (such as `tools/tillr-roll/roll`, which has 40 tests) with `-run` so `tillr-shim (go/whole-suite)` does not refuse the run. Run one package per `go test` invocation with `-timeout 60s`.
- **Drain architecture rules (`TestArchitecture` in `tools/tillr-drain/architecture_test.go`):** Do not add new domain `.go` files to `tools/tillr-drain/drain/` and do not add fields or mutexes to `struct Loop`.
- **Pack mirror and formatting:** Any commit touching `tools/tillr*` must run `just format` after staging new files and `just pack-sync` so pack mirrors (the derived pack copy of `tools/tillr*`) stay in sync.

## Tasks

None — all planned tasks have landed on `main` (`sml-1`–`sml-5` in `68e92c94`–`dea0b38d`, `sml-6` closed by [`D-SML8`](./statemap-liveness.md#D-SML8), `sml-7` in `ff16bf2b`, and `sml-8` in `cc533acc`). Zero remaining tasks are queued.
