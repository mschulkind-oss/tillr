---
title: "A closed backend is probed and reopened inside tillr — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-16
planning-actions: none
depends-on:
  - tillr-closed-backend-probe.md
summary: "Companion implementation plan for docs/design/tillr-closed-backend-probe.md. All three open questions (OQ-BP1, OQ-BP2, and OQ-BP3) were settled on 2026-12-02, and all six tasks — s1 (2d20dfac), s2 (682acc06, with 878f0fb2 and 1b393999), s3 (82b3d158), s4 (a875195c), s5 (50aa0c94), and s6 (4ab491a9) — have landed on main and are retired from active dispatch via designer reconciliation."
---

# A closed backend is probed and reopened inside tillr — implementation plan

**Design:** [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md) | **Tree surveyed at:** `33262f442f49` (2026-12-16)

The task cuts, internal package boundaries, store and event details, and cancellation reconciliations below are **designer's decisions** made for [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md) (`D-BP1` to `D-BP9`, with `D-BP3` amended by [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1)), never owner rulings, and the owner may overturn any of them. Owner rulings [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1), [`OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2), and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) were settled on 2026-12-02, so no task waits on an open question. All six tasks — `s1` (`2d20dfac`), `s2` (`682acc06`, with relative adapter path fix `878f0fb2` and Pi environment-dir refactor `1b393999`), `s3` (`82b3d158`), `s4` (`a875195c`), `s5` (`50aa0c94`), and `s6` (`4ab491a9`) — have landed on `main` and are retired from active dispatch via `Cancelled by ruling:` so re-syncing does not queue no-op builds (`stage: DECIDED` is intentionally retained through this reconciliation pass so `tillr-item sync` processes the cancellation closures before both documents graduate to `stage: BUILT`).

## Standing architecture and mirror rules

- **Drain architecture (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Every task that writes under `tools/tillr-drain` must run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing. Add no new domain `.go` file to `tools/tillr-drain/drain/` (put new code in `tools/tillr-drain/internal/policy/` or another `internal/<pkg>` package with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports and forwarding wrappers of at most 10 lines, and keep `struct Loop` under its field and mutex ceilings by placing actor channels and locks on `tools/tillr-drain/internal/bgactors.State`.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and commit the derived mirror under `yolo-packs/tillr/files/local/share/tillr/` in the same commit.
- **No subprocess `uvx` under `go test`:** Any new `tillr-item` or `tillr-drain` test exercising sync or question state must inject a stub `QuestionsCmd` or `vantage.ParseIndex` rather than invoking real `uvx`.

## Tasks

### Task s1: Record structured backend-probe provenance, redact credentials, and write failure evidence files

Already implemented on trunk at `33262f442f49` (landed in `2d20dfac`): `D-BP5` structured probe provenance, `RedactCredentials`, and `WriteProbeEvidence` live in [`tools/tillr-drain/internal/policy/backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go), [`tools/tillr-drain/internal/policy/backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go), [`tools/tillr-drain/drain/backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go), and [`tools/tillr-drain/backend_probe.go`](../../tools/tillr-drain/backend_probe.go). Retired from active dispatch via designer reconciliation so no no-op build is dispatched.

- **After:** none
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP5` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-BP5`](./tillr-closed-backend-probe.md#D-BP5) already landed on trunk in `2d20dfac`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Probe|Redact' && go -C tools/tillr-drain test ./drain -run 'Probe|Identity'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`2d20dfac`): `ProbeBackendWith` / `ProbeBackendProvenance` in [`tools/tillr-drain/internal/policy/backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go) preserves top-level `"success": bool` while recording structured provenance (`actor`, `trigger`, `closing_outcome_seq`, `closing_run_id`, `inputs_digest`, `route`, `exit_code`, `duration_ms`, `summary`, and `evidence_path` on failure).
  - **c2:** Satisfied on trunk (`2d20dfac`): `RedactCredentials` in [`tools/tillr-drain/internal/policy/backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go) strips credentials and caps `summary` to one line of at most `512` UTF-8 bytes (`ProbeSummaryLimit`).
  - **c3:** Satisfied on trunk (`2d20dfac`): combined output is captured up to `64 KiB` (`ProbeOutputLimit`), written to a mode-`0600` file inside a mode-`0700` `.tillr/loop/backend-probe/` directory on failure (`WriteProbeEvidence`), and passing probes reopen any active quota window via `ReopenBackendWindow`.
  - **c4:** Satisfied on trunk (`2d20dfac`): targeted unit tests, `TestArchitecture`, and pack mirror sync landed with the change.

### Task s2: Add adapter `--probe` mode and policy-derived smoke checks

Already implemented and verified on trunk at `33262f442f49` (landed in `682acc06`, with relative adapter path resolution fix `878f0fb2` and Pi environment-dir refactor `1b393999`): all five adapters ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`run-native`](../../tools/tillr-run/backends/native/run-native)) implement `--probe` with shared validation in [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh) (`run_probe_harness`) and [`probe_check.go`](../../tools/tillr-run/extract/probe_check.go); `Backend.Probe` optional override, `Backend.ProbeCommand`, and `run.InputsDigest` live in [`tools/tillr-run/run/request.go`](../../tools/tillr-run/run/request.go) and [`tools/tillr-run/run/probe.go`](../../tools/tillr-run/run/probe.go); `DeriveProbePlan` and `ProbeBackendDerivedWith` live in [`tools/tillr-drain/internal/policy/backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go); and `tillr-drain probe-backend` derives the smoke check without `-- <command>` in [`tools/tillr-drain/backend_probe.go`](../../tools/tillr-drain/backend_probe.go), documented in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md). Retired from active dispatch via designer reconciliation in response to `conflict-run-item-tillr-closed-backend-probe-s2-a1-n1`.

- **After:** s1
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP2` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-BP2`](./tillr-closed-backend-probe.md#D-BP2) and [`OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2) already landed on trunk in `682acc06` (followed by `878f0fb2` and `1b393999`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./run -run 'Probe|Adapter' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Probe'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`682acc06`, `1b393999`): all five adapters (`run-pi`, `run-claude`, `run-agy`, `run-muse`, and `run-native`) support `--probe` on the worker resolution path, running sessionlessly with tools disabled and bounded wall time and exiting `0` only on a non-error single-turn completion validated by `probe-check` ([`tools/tillr-run/extract/probe_check.go`](../../tools/tillr-run/extract/probe_check.go)).
  - **c2:** Satisfied on trunk (`682acc06`, `878f0fb2`, `1b393999`): `Backend.Probe` (optional override per [`OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2)), `Backend.ProbeCommand`, `DeriveProbePlan`, and non-secret `run.InputsDigest` are implemented (`hashPiInputs` originally hashed the in-repo extension-set key in `682acc06` and was simplified in `1b393999` to `PI_HARNESS_BIN` and `TILLR_DEPLOYED_PI_AGENT_DIR` / `PI_CODING_AGENT_DIR` when tillr moved Pi agent-directory management to the environment).
  - **c3:** Satisfied on trunk (`682acc06`): `tillr-drain probe-backend` ([`tools/tillr-drain/backend_probe.go`](../../tools/tillr-drain/backend_probe.go)) derives and runs the smoke check via `ProbeBackendDerived` / `ProbeBackendDerivedWith` when invoked without `-- <command>`, recording `inputs_digest` and `route` on `drain.backend-probe`.
  - **c4:** Satisfied on trunk (`682acc06`, `878f0fb2`): `TestAdaptersProbeMode`, `TestValidateProbeOutput`, `TestBackendProbeCommand`, `TestInputsDigestStabilityAndSensitivity`, `TestDeriveProbePlanResolvesRelativeAdapterInConsumerRepo`, `TestProbeBackendDerivedWithoutTrailingCommand`, documentation updates, and pack mirror sync are all landed.

### Task s3: Run event- and input-driven closed-backend probes in `tillr-drain loop` with the back-to-back guard

Already implemented on trunk at `33262f442f49` (landed in `82b3d158`): automatic closed-backend probing with `ClosedProbeBackoff` (15 s → 60 s → 5 m), `ProbeTriggerClosingOutcome`, `ProbeTriggerBackoff`, `ProbeTriggerInputChange`, and `ProbeTriggerFalsified` (`D-BP1`, `D-BP3` as amended by [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1), and `D-BP4`) lives in [`tools/tillr-drain/internal/policy/closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go) with tests in [`tools/tillr-drain/drain/closed_backend_probe_test.go`](../../tools/tillr-drain/drain/closed_backend_probe_test.go). Retired from active dispatch via designer reconciliation.

- **After:** s1, s2
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP1` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-BP1`](./tillr-closed-backend-probe.md#D-BP1), [`D-BP3`](./tillr-closed-backend-probe.md#D-BP3), [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1), and [`D-BP4`](./tillr-closed-backend-probe.md#D-BP4) already landed on trunk in `82b3d158`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Probe|Falsif' && go -C tools/tillr-drain test ./drain -run 'ClosedBackendProbe|Falsif'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`82b3d158`): `tillr-drain loop` serializes closed-backend probes per backend outside SQLite write transactions, tests the closing run's route, skips active quota windows, and records no failed probe on shutdown cancellation.
  - **c2:** Satisfied on trunk (`82b3d158`): automatic probe triggers implement [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) (immediate closing-outcome probe, `ClosedProbeBackoff` 15 s → 60 s → 5 m for transient failures, immediate escalation on auth/non-transient faults, and `input-change` re-probing per distinct `inputs_digest`).
  - **c3:** Satisfied on trunk (`82b3d158`): the `D-BP4` back-to-back guard records `drain.backend-probe` with `success = false` and `trigger = "falsified-by-repeat"` without launching a subprocess.
  - **c4:** Satisfied on trunk (`82b3d158`): targeted loop tests (`TestClosedBackendProbe*`, `TestClosedBackendProbeFalsifiedByRepeatRunsNoSubprocess`), `TestArchitecture`, and pack mirror sync are landed.

### Task s4: Project truthful backend-closed movers and probe status across `why`, alarms, and the Observatory

Already implemented on trunk at `33262f442f49` (landed in `a875195c`): truthful backend-closed mover and latest probe projection (`D-BP5`) lives in [`tools/tillr-drain/alarms/closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go), and [`tools/tillr-view/web/src/components/BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx). Retired from active dispatch via designer reconciliation.

- **After:** s1, s3
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP5` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all three criteria (`c1`–`c3`) for [`D-BP5`](./tillr-closed-backend-probe.md#D-BP5) mover projection already landed on trunk in `a875195c`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./alarms ./holdrules && go -C tools/tillr-view test . -run 'Alarm|BackendClosed'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`a875195c`): hold rules, `tillr-drain why`, `tillr-view alarms`, `tillr-view waiting`, and Observatory `BackendAlarms.tsx` project the actual mover (`drain`, `triage`, `drain; <item_id>`, `operator-session`, or `owner`) and surface the latest probe status and redacted summary.
  - **c2:** Satisfied on trunk (`a875195c`): reopening a closed review-seat backend clears both `backend-closed` and `judge-backend-unavailable` with the candidate's lane intact (`D-JL27`).
  - **c3:** Satisfied on trunk (`a875195c`): unit tests across `alarms`, `holdrules`, `tillr-view`, and Observatory web, plus `TestArchitecture` and pack mirror sync, are landed.

### Task s5: Move shipped backend-closure watch alerting to failed probes

Already implemented on trunk at `33262f442f49` (landed in `50aa0c94`): [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) alerts only on failed `drain.backend-probe` (`event.success == false`, `receiver = "triage"`, `remediation = "auto-item"`) and clears on a passing `drain.backend-probe` or non-interrupted non-closing `drain.backend-outcome`. Retired from active dispatch via designer reconciliation.

- **After:** s1, s3
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP9` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all three criteria (`c1`–`c3`) for [`D-BP9`](./tillr-closed-backend-probe.md#D-BP9), [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1), and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) already landed on trunk in `50aa0c94`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test . -run 'BackendClosed|BackendProbe' && go -C tools/tillr test ./watch -run 'Lint|Shipped'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`50aa0c94`): [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) matches `event.kind == "drain.backend-probe" and event.success == false`, groups by `object_id`, delivers to `receiver = "triage"`, and clears on passing probes or non-interrupted non-closing outcomes.
  - **c2:** Satisfied on trunk (`50aa0c94`): `tillr watch lint` and shipped-rule event-kind checks pass.
  - **c3:** Satisfied on trunk (`50aa0c94`): rule evaluation tests in `tools/tillr-watch` and pack mirror sync are landed.

### Task s6: Enforce self-repair reachability, route failed probes, and emit the escalation packet

Already implemented on trunk at `33262f442f49` (landed in `4ab491a9`): `SelfRepairBlockedSeats`, three-way failure-class routing, and `FailedProbePacket` (`D-BP6`, `D-BP7`, and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) Option A) live in [`tools/tillr-drain/internal/policy/closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go), [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md). Retired from active dispatch via designer reconciliation.

- **After:** s3, s4, s5
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-closed-backend-probe.md#D-BP6` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-BP6`](./tillr-closed-backend-probe.md#D-BP6), [`D-BP7`](./tillr-closed-backend-probe.md#D-BP7), and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) already landed on trunk in `4ab491a9`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Reachab|Escal' && go -C tools/tillr-drain test ./drain -run 'AlertTriage|BackendProbeEscal'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`4ab491a9`): `SelfRepairBlockedSeats` checks whether the closed backend hosts `triage` or any required repair seat (`plan`, `build`, `review`, `verify`), escalating immediately to `operator-session` naming blocked seats while still linking any filed repair item.
  - **c2:** Satisfied on trunk (`4ab491a9`): reachable in-repo adapter/config defects settle via a deduplicated express repair item; host/process faults and falsified probes escalate to `operator-session`; credential, billing, subscription, or policy-switch failures escalate to `owner` with options and zero automatic model fallback (`R-BP2`).
  - **c3:** Satisfied on trunk (`4ab491a9`): `FailedProbePacket` renders all required packet fields from [`tillr-closed-backend-probe.md` §7.3](./tillr-closed-backend-probe.md#73-the-failed-probe-escalation-packet), documented in [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md).
  - **c4:** Satisfied on trunk (`4ab491a9`): integration tests, `TestArchitecture`, `vantage-check`, and pack mirror sync are landed.
