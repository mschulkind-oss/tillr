---
title: "statemap liveness, bounded-retry, and non-retryable-error checks: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-18
planning-actions: none
depends-on:
  - statemap-liveness.md
  - ../reference/statemap.md
summary: "Reconciled at commit da0075b28e9f (2026-12-16): sml-1 through sml-5, initial candland/heavy liveness updates, and --liveness gate enforcement in tools/gate/checks/statemap.json have landed on main; two remaining sequential single-commit tasks (sml-7 and sml-8) complete runtime lock, held, non-retryable error, and monotonic LeaseEpoch enforcement across tillr's 16 tracked .sm specs with zero open questions."
---

# `statemap` liveness, bounded-retry, and non-retryable-error checks: implementation plan

**Design:** [`statemap-liveness.md`](./statemap-liveness.md)
**Tree surveyed at:** `da0075b28e9f` (2026-12-16)

All decisions in [`statemap-liveness.md`](./statemap-liveness.md#6-decision-ledger) (`D-SML1`–`D-SML8`) are designer's decisions open to owner overturn. Task `sml-6` is closed by [`D-SML8`](./statemap-liveness.md#D-SML8) and is not re-queued. Tasks `sml-7` and `sml-8` wait on zero open questions and build sequentially. Once both land, [`statemap-liveness.md`](./statemap-liveness.md) and this plan are ready to advance to `stage: BUILT`.

## Ground truth on HEAD

- **Core `tools/statemap` liveness support is landed:** `spec/model.go` and `spec/parser.go` (`68e92c94`), `check/check.go` and `check/liveness.go` (`ece59498`), `codegen/codegen.go` (`bf86d475`), `codegen/sql.go` (`ac51bdf2`), and `export/verify/cmd` (`c466e49d`, `dea0b38d`) are all on `main` with zero external dependencies in `tools/statemap/go.mod`.
- **Gate check already runs `--liveness`:** [`tools/gate/checks/statemap.json`](../../tools/gate/checks/statemap.json) invokes `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` (`e683fdfe`), which exits `0` at `da0075b28e9f` (2026-12-16).
- **16 tracked `.sm` specs under `tools/`:** `fd -e sm . tools/ | sort` on 2026-12-16 returns 8 router-mode specs (the 7 original router specs plus `tools/tillr-drain/internal/checkloop/check-round.sm` added in `a2d0bc18`) and 8 storage-mode specs.
- **Remaining runtime-enforcement gap:** `rg -n 'locks=' tools/ --glob '*.sm'` returns exit `1` (zero matches) on 2026-12-16; only two states across all 16 specs declare `held` (`candidate_held` in `candidate-landing.sm` and `round_held` in `check-round.sm`); `hold-lifecycle.sm` has no `error ... non_retryable` / `error_field` declarations; and `lane-lease.sm` still uses 24 prose `witness "lease_epoch_incremented"` edges without a timed lock-holding `leased` state.

## Landed baseline

The original six plan slices (`sml-1`–`sml-6`) are already on `main` or closed, and are not re-queued:

- **`sml-1` (`68e92c94`):** `.sm` AST and parser extensions in `tools/statemap/spec/`.
- **`sml-2` (`ece59498`):** Static rules `SM006`–`SM010` and `CheckWithOptions` in `tools/statemap/check/`.
- **`sml-3` (`bf86d475`):** Go router codegen (`IsHeld()`, `HeldLocks()`, `ErrorClass`, non-retryable `on_error` precedence, runtime `bounded` escalation) in `tools/statemap/codegen/codegen.go`.
- **`sml-4` (`ac51bdf2`):** Opt-in SQLite `retry_column` and `error_column` trigger codegen in `tools/statemap/codegen/sql.go`.
- **`sml-5` (`c466e49d`, `dea0b38d`):** Markdown/Mermaid annotation export, `verify.Options.Liveness`, and `--liveness` CLI flags.
- **`sml-6`, closed by [`D-SML8`](./statemap-liveness.md#D-SML8) (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`):** `TILLR-34` non-retryable trunk-refusal routing (`trunk_rewritten`, `trunk_worktree_uncommitted`), terminal conflict handoff, and structured split witnesses (`PartCount > prev`, `RefusalSeq > prev`) in `candidate-landing.sm`; unsupported cycle cleanup in `heavy-proof.sm`; and `--liveness` activation in `tools/gate/checks/statemap.json`. Its criteria `c1` and `c3` are met by this work. Its criterion `c2` asked for `locks=lane_lock` and typed `bounded` retry counters in `candidate-landing.sm`; both are withdrawn because `SM007` allows `locks=` only on timed `wait` states and the landing router has neither a wait state nor a retry counter. `lane_lock` ownership is built in `sml-8` on `lane-lease.sm`.

## Map and traps

- **Zero external dependencies ([D-SM2](../reference/statemap.md#D-SM2)):** `tools/statemap/go.mod` must remain strictly Go stdlib only.
- **`SM007` lock-holding rule (`tools/statemap/check/liveness.go`):** Every `locks=<resource>` state must be a `wait` state with a positive `timeout` and an `escalate` target holding zero locks. Do not attach `locks=` to ordinary non-wait states or invent fake wait states in `candidate-landing.sm` (per `dba1f548`, each landing attempt ends at conflict handoff).
- **`SM009` error wire values (`tools/statemap/codegen/codegen.go`):** `errorWireValue` converts underscores in `.sm` error names to hyphens in Go `ErrorClass` string constants (for example, `error exec_setup_refused` generates `ErrorExecSetupRefused ErrorClass = "exec-setup-refused"`).
- **`SM010` structured witness matching (`tools/statemap/check/liveness.go`):** `structuredWitness` matches `^([\pL_][\pL\p{Nd}_]*)\s*(?:>|!=)\s*prev$` against fields declared on the transition's `event` `input` block (not `output`). Adding `locks=lane_lock` / `wait` to `leased` in `lane-lease.sm` activates `SM010` on its entire SCC, so all 9 cyclic events must carry `LeaseEpoch int64` on `input`.
- **Single-package and targeted `go test` invocations (`go/whole-suite`):** Avoid multi-package `...` wildcards in lane verification commands, and narrow any package with more than 25 tests (such as `tools/tillr-roll/roll`, which has 40 tests) with `-run` so `tillr-shim (go/whole-suite)` does not refuse the run. Run one package per `go test` invocation with `-timeout 60s`.
- **Drain architecture rules (`TestArchitecture` in `tools/tillr-drain/architecture_test.go`):** Do not add new domain `.go` files to `tools/tillr-drain/drain/` and do not add fields or mutexes to `struct Loop`.
- **Pack mirror and formatting:** Any commit touching `tools/tillr*` must run `just format` after staging new files and `just pack-sync` so pack mirrors (the derived pack copy of `tools/tillr*`) stay in sync.

## Tasks

### Task sml-7: Retrofit locks, held sinks, and non-retryable fault routing across candland, alertrouting, holdlifecycle, heavy, and roll

Complete the remaining `locks=`, `held`, and `on_error` annotations and generated-router tests across five router-mode `.sm` specs per [Section 5](./statemap-liveness.md#5-retrofit-status-and-remaining-plan-for-tillrs-16-tracked-sm-specs) ([`D-SML2`](./statemap-liveness.md#D-SML2), [`D-SML3`](./statemap-liveness.md#D-SML3)), regenerate their `zz_generated_transitions.go` and exported `docs/reference/*-transitions.md` files, and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `work-then-judge@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap run ./cmd/statemap-repo-check --liveness && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/candland && go -C tools/tillr-drain test -timeout 60s ./internal/holdlifecycle && go -C tools/tillr-drain test -timeout 60s ./internal/alertrouting && go -C tools/tillr test -timeout 60s ./heavy && go -C tools/tillr-roll test -timeout 60s ./roll -run '^TestLifecycle'`
- **Criteria:**
  - **c1:** Update the five router specs honestly without inventing fake wait states or artificial retry ceilings: mark `split_held` as `held` in `tools/tillr-drain/internal/candland/candidate-landing.sm`; add `locks=triage_claim` on `claimed` and `held` on `escalated` in `tools/tillr-drain/internal/alertrouting/alert-triage.sm`; add `locks=heavy_lock,heavy_running_lock` on `running` and `held` on `faulted` in `tools/tillr/heavy/heavy-proof.sm`; mark `failed` as `held` in `tools/tillr-roll/roll/roll-lifecycle.sm`; and in `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` mark `transient_fault_held`, `candidate_fault_held`, `triage_fault_held`, and `non_retryable_fault_held` as `held`, declare `error_field FaultReason` on `raise_fault`, and declare `non_retryable` errors `exec_setup_refused`, `preserve_failed`, `decision_collision`, and `host_boundary_violation` escalating to `non_retryable_fault_held` via `on_error` edges while keeping `IsNonRetryableFaultReason` as the catch-all guard.
  - **c2:** Regenerate all affected `zz_generated_transitions.go` and `docs/reference/*-transitions.md` artifacts with zero drift under `go -C tools/statemap run ./cmd/statemap-repo-check --liveness`, and add unit tests asserting `IsHeld()` and `HeldLocks()` on the updated states (using a `TestLifecycle`-prefixed test name in `tools/tillr-roll/roll/lifecycle_test.go` so `-run '^TestLifecycle'` executes it) plus non-retryable `on_error` precedence (`ErrorClass` returned before ordinary guards) in `tools/tillr-drain/internal/holdlifecycle/hold_lifecycle_test.go`.
  - **c3:** `TestArchitecture` in `tools/tillr-drain` passes with zero new domain files in `drain/` and zero new fields or mutexes on `struct Loop`, all five targeted package test commands pass, and `just format` + `just pack-sync` leave pack mirrors clean.

### Task sml-8: Model lane_lock ownership and monotonic LeaseEpoch witness enforcement in lane-lease.sm

Retrofit `tools/tillr-drain/internal/lanelease/lane-lease.sm` so active worker leases (`leased`) declare timed `locks=lane_lock` ownership and every cyclic transition in the lane-lease SCC replaces prose `witness "lease_epoch_incremented"` with structured `witness "LeaseEpoch > prev"` enforced at runtime against `TxHandlers.Epoch` ([Section 5](./statemap-liveness.md#5-retrofit-status-and-remaining-plan-for-tillrs-16-tracked-sm-specs), [`D-SML2`](./statemap-liveness.md#D-SML2), [`D-SML7`](./statemap-liveness.md#D-SML7)). Regenerate Go and Markdown artifacts and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `work-then-judge@v1`
- **After:** sml-7
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap run ./cmd/statemap-repo-check --liveness && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/lanelease -v && go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestPostGateReadOnlyGroupHandoffRestoreParityWithStatePartition$'`
- **Criteria:**
  - **c1:** In `tools/tillr-drain/internal/lanelease/lane-lease.sm`, declare `state leased wait owner=drain timeout=30m escalate=free locks=lane_lock`, add `LeaseEpoch int64` to the `input` block of the 9 cyclic events (`lease`, `retain_candidate`, `claim_examination`, `handoff_read_only_group`, `restore_examination`, `preserve`, `release`, `begin_reclaim`, `abort_reclaim`), and replace all 24 prose `witness "lease_epoch_incremented"` lines with `witness "LeaseEpoch > prev"` so `statemap-repo-check --liveness` passes `SM007` and `SM010` with zero findings and zero drift across `zz_generated_transitions.go` and `docs/reference/lane-lease-transitions.md`.
  - **c2:** In `tools/tillr-drain/internal/lanelease/tx_handlers.go`, enforce `in.LeaseEpoch > h.Epoch` in the cyclic transition guards (returning `false` when a caller supplies a stale or non-increasing epoch), and update the `lanelease.Step` call sites in `tools/tillr-drain/drain/held_lane.go`, `tools/tillr-drain/drain/judge_landing.go`, and `tools/tillr-drain/internal/lanelease/lane_lease_test.go` to pass `h.Epoch + 1` from `lanelease.ReadTxSnapshot`.
  - **c3:** Unit tests in `tools/tillr-drain/internal/lanelease/lane_lease_test.go` prove `StateLeased.HeldLocks()` returns `[]string{"lane_lock"}`, non-leased states return `nil` held locks, and `Step()` refuses cyclic transitions with `LeaseEpoch <= h.Epoch`; `TestPostGateReadOnlyGroupHandoffRestoreParityWithStatePartition` and `TestArchitecture` pass, and `just format` + `just pack-sync` leave pack mirrors clean.
