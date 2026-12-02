---
title: "A closed backend is probed and reopened inside tillr — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-closed-backend-probe.md
summary: "Companion implementation plan for docs/design/tillr-closed-backend-probe.md. Task s1 (structured drain.backend-probe event, credential redactor and mode-0600 failure evidence file) landed in 2d20dfac; OQ-BP1, OQ-BP2, and OQ-BP3 were settled on 2026-12-02, unblocking tasks s2 to s6."
---

# A closed backend is probed and reopened inside tillr — implementation plan

**Design:** [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md)
**Design stamped at:** `4599d023bc00fd6f052f132849911ccb2e7f3862`

The task cuts, internal package boundaries, and store and event details below are engineering choices made for [`tillr-closed-backend-probe.md`](./tillr-closed-backend-probe.md) (`D-BP1` to `D-BP9`, with `D-BP3` amended by [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1)). Task `s1` landed in `2d20dfac`; [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1), [`OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2), and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) were settled on 2026-12-02, unblocking tasks `s2` to `s6`.

## Standing architecture and mirror rules

- **Drain architecture (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Every task that writes under `tools/tillr-drain` must run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing. Add no new domain `.go` file to `tools/tillr-drain/drain/` (put new code in `tools/tillr-drain/internal/policy/` or another `internal/<pkg>` package with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports and forwarding wrappers of at most 10 lines, and keep `struct Loop` under its field and mutex ceilings by placing actor channels and locks on `tools/tillr-drain/internal/bgactors.State`.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and commit the derived mirror under `yolo-packs/tillr/files/local/share/tillr/` in the same commit.
- **No subprocess `uvx` under `go test`:** Any new `tillr-item` or `tillr-drain` test exercising sync or question state must inject a stub `QuestionsCmd` or `vantage.ParseIndex` rather than invoking real `uvx`.

## Tasks

### Task s1: Record structured backend-probe provenance, redact credentials, and write failure evidence files

Extend manual and programmatic backend probe recording (`D-BP5` in [`tillr-closed-backend-probe.md` §6](./tillr-closed-backend-probe.md#6-how-the-probe-result-is-recorded-and-shown)) inside [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/), [`tools/tillr-drain/drain/backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go), and [`tools/tillr-drain/backend_probe.go`](../../tools/tillr-drain/backend_probe.go). Follow `TestArchitecture`: add no new non-test `.go` file in `drain/`, keep any `drain/*_bridge.go` or `drain/*_aliases.go` wrapper at most 10 lines, leave `struct Loop` unchanged, and run `just format` and `just pack-sync` before committing.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Probe|Redact' && go -C tools/tillr-drain test ./drain -run 'Probe|Identity'`
- **Criteria:**
  - **c1:** `ProbeBackendWith` in `tools/tillr-drain/internal/policy/backend_availability.go` (and its callers in `tools/tillr-drain/drain/backend_availability.go` and `tools/tillr-drain/backend_probe.go`) preserves top-level `"success": bool` compatibility on `drain.backend-probe` for all existing SQLite readers while recording structured provenance and result fields (`actor`, `trigger`, `closing_outcome_seq`, `closing_run_id`, `inputs_digest`, `route`, `exit_code`, `duration_ms`, `summary`, and `evidence_path` on failure), populating `closing_outcome_seq` and `closing_run_id` when the backend is closed at probe start.
  - **c2:** A credential redactor in `tools/tillr-drain/internal/policy/` strips authorization headers (`Authorization`, `Bearer`, `Basic`), API key prefixes, URL `user:pass@` credentials, `Cookie` and `Set-Cookie` headers, and secret environment or JSON key assignments, normalizing `summary` to one line capped at `512` UTF-8 bytes.
  - **c3:** Combined stdout and stderr from the probe subprocess is captured up to `64 KiB` instead of `io.Discard`; a failed probe writes the bounded output to an owner-only (`0600` file inside a `0700` directory) evidence file under `.tillr/loop/` and records its path and redacted summary on `drain.backend-probe`, whereas a passing probe writes no failure file and reopens any active quota refusal window via `ReopenBackendWindow`.
  - **c4:** Targeted unit tests in `tools/tillr-drain/internal/policy` and `tools/tillr-drain/drain` verify secret redaction, `64 KiB` truncation, `0600` file permissions, backward compatibility with legacy `{"success":true}` events, and manual CLI probe provenance; `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes and `just pack-sync` leaves the pack mirror clean.

### Task s2: Add adapter `--probe` mode and policy-derived smoke checks

Implement bounded, tool-free, sessionless single-turn smoke checks across the five shipped adapters (`D-BP2` in [`tillr-closed-backend-probe.md` §4](./tillr-closed-backend-probe.md#4-what-smoke-check-runs)): [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), and [`run-native`](../../tools/tillr-run/backends/native/run-native), plus non-secret `InputsDigest` and smoke-command derivation in [`tools/tillr-run/run/`](../../tools/tillr-run/run/) and [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/) so `tillr drain probe-backend` derives the backend's smoke check when no trailing command is supplied. Follow `TestArchitecture` on all `tools/tillr-drain` edits (no new domain `.go` file in `drain/`, bridge wrappers at most 10 lines, `struct Loop` ceilings respected), update [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md), and run `just format` and `just pack-sync`.

- **After:** s1
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2) — selects whether smoke checks are derived via adapter `--probe` with an optional policy override, adapter `--probe` only, or an explicit policy probe command
- **Verify:** `go -C tools/tillr-run test ./run -run 'Probe|Adapter' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Probe'`
- **Criteria:**
  - **c1:** Each shipped adapter (`run-pi`, `run-claude`, `run-agy`, `run-muse`, and `run-native`) supports `--probe` on the same binary, agent directory, environment, account, effort and model resolution path as a worker run, running sessionlessly from the repository root with tools disabled, bounded wall time, and exiting `0` only on a non-error single-turn completion.
  - **c2:** Backend smoke-check derivation and non-secret `InputsDigest` calculation (covering policy entry, adapter scripts, `pi` harness/extension keys, and `native` `tillr-run` revision, without hashing secret values) match the owner's ruling on [`OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2).
  - **c3:** `tillr drain probe-backend` derives and runs the backend's smoke check when invoked without a supplied `-- <command>`, recording `inputs_digest` and `route` on `drain.backend-probe`.
  - **c4:** Adapter and Go tests cover `--probe` resolution, non-error turn validation, `InputsDigest` stability and sensitivity, and derived manual probes; `TestArchitecture`, `tillr-docs`, and `pack-sync` pass.

### Task s3: Run event- and input-driven closed-backend probes in `tillr-drain loop` with the back-to-back guard

Wire deterministic closed-backend probing into `tillr-drain loop` (`D-BP1`, `D-BP3`, `D-BP4` in [`tillr-closed-backend-probe.md` §3](./tillr-closed-backend-probe.md#3-who-inside-tillr-probes-a-closed-backend) and [§5](./tillr-closed-backend-probe.md#5-when-the-smoke-probe-runs-and-when-it-refuses-to-repeat)). Keep all new probing logic in [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/) and any loop coordination state in [`tools/tillr-drain/internal/bgactors/`](../../tools/tillr-drain/internal/bgactors/) so `TestArchitecture` passes (zero new domain `.go` files in `drain/`, `<= 10`-line bridge wrappers, and `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **After:** s1, s2
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) — decides whether the loop runs one immediate smoke probe on every closing outcome, skips literal startup/auth errors, or probes automatically only when inputs change
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP2`](./tillr-closed-backend-probe.md#OQ-BP2) — determines how the loop derives the backend smoke command and inputs digest
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Probe|Falsif' && go -C tools/tillr-drain test ./drain -run 'ClosedBackendProbe|Falsif'`
- **Criteria:**
  - **c1:** `tillr-drain loop` runs closed-backend probes serialized per backend and outside SQLite write transactions, testing the closing run's model route when a backend rotates among routes, skipping active quota windows, and recording no failed probe if loop shutdown cancels `ctx` mid-probe.
  - **c2:** Automatic probe triggers follow [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) (amending `D-BP3`): one immediate closing-outcome probe per closing `terminal_seq`, bounded exponential backoff probes (e.g. 15 s → 60 s → 5 m) for transient/external failures while closed (with immediate escalation for auth, quota, or unrepairable failures), and one `input-change` probe per distinct `inputs_digest` while closed; falsified closures (`falsified-by-repeat`), quota windows, and unrelated landings never trigger an automatic probe.
  - **c3:** Before a closing-outcome probe, the back-to-back guard (`D-BP4`) checks the backend's previous outcome: if it also closed the backend, was reopened by an automatic probe under the same `inputs_digest`, and had no non-infrastructure ending in between, the loop runs no subprocess and records `drain.backend-probe` with `success = false` and `trigger = "falsified-by-repeat"` naming both runs.
  - **c4:** Targeted tests prove transient single-closure reopen on the same backend, one-shot persistence across restarts until `inputs_digest` changes, policy-reload `input-change` re-probing, concurrent closures on one backend (`probe_seq < newest_terminal_seq` cannot reopen), and `falsified-by-repeat`; `TestArchitecture` and `pack-sync` pass.

### Task s4: Project truthful backend-closed movers and probe status across `why`, alarms, and the Observatory

Replace hardcoded `"operator"` movers on `backend-closed` and `judge-backend-unavailable` (`D-BP5` in [`tillr-closed-backend-probe.md` §6](./tillr-closed-backend-probe.md#6-how-the-probe-result-is-recorded-and-shown)) across [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/), [`tools/tillr-drain/drain/backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go), [`tools/tillr-drain/alarms/alarms.go`](../../tools/tillr-drain/alarms/alarms.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go), and [`tools/tillr-view/web/src/components/BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx). Follow `TestArchitecture` on all `tools/tillr-drain` edits and run `just format` and `just pack-sync`.

- **After:** s1, s3
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) — determines when a newly closed backend has an automatic probe pending versus waiting on an input change or manual probe
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) — determines whether a failed probe enters a triage-pending mover phase or escalates directly to the operating session
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./alarms ./holdrules && go -C tools/tillr-view test . -run 'Alarm|BackendClosed'`
- **Criteria:**
  - **c1:** Hold rules, `tillr drain why`, `tillr view alarms`, `tillr view waiting`, and Observatory `BackendAlarms.tsx` project the actual mover from store events (`drain` while a probe is owed or running, `triage` while triage is pending when applicable, `drain; <item_id>` when tracked by an open repair item, or `operator-session` / `owner` with the required action or question when escalated) and surface the latest probe status and redacted summary.
  - **c2:** Reopening a closed review-seat backend clears both `backend-closed` and the derived `judge-backend-unavailable` alarm with the candidate's lane intact (`D-JL27`).
  - **c3:** Unit tests in `tools/tillr-drain/alarms`, `tools/tillr-drain/holdrules`, `tools/tillr-view`, and Observatory web tests cover each mover phase; `TestArchitecture` and `pack-sync` pass.

### Task s5: Move shipped backend-closure watch alerting to failed probes

Update the shipped backend-closure watch rule in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) (`D-BP7`, `D-BP9` in [`tillr-closed-backend-probe.md` §10](./tillr-closed-backend-probe.md#10-the-build-in-slices-that-each-land-alone)) so transient closures reopened by an immediate passing probe wake nobody, while failed probes open one episode per backend and clear on a passing probe or non-interrupted non-closing outcome (or retain [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) if Option C of [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) is ruled). Run `just format` and `just pack-sync`.

- **After:** s1, s3
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) — chooses whether failed-probe alerting replaces closure-wide alerting (Options A and B) or retains `drain-backend-closed.toml` (Option C)
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) — chooses whether the failed-probe watch rule delivers to `receiver = "triage"` or `receiver = "operator-session"`
- **Verify:** `go -C tools/tillr-watch test . -run 'BackendClosed|BackendProbe' && go -C tools/tillr test ./watch -run 'Lint|Shipped'`
- **Criteria:**
  - **c1:** Shipped watch rule configuration in `tools/tillr-watch/rules/` matches the rulings on [`OQ-BP1`](./tillr-closed-backend-probe.md#OQ-BP1) and [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3), opening an alert on failed `drain.backend-probe` events (`event.success == false`, grouped by backend `object_id`) under Options A/B and clearing on `drain.backend-probe` with `event.success == true` or a non-interrupted non-closing `drain.backend-outcome`.
  - **c2:** `tillr watch lint` and shipped-rule event-kind checks (`tools/tillr/watch/testdata/shipped_watch_kinds.json`) pass.
  - **c3:** Rule evaluation tests in `tools/tillr-watch` verify that a closing outcome followed by a passing probe wakes nobody (under Options A/B), a failed probe opens one episode without clearing on repeat failed probes, and a subsequent passing probe resolves the episode; `pack-sync` is clean.

### Task s6: Enforce self-repair reachability, route failed probes, and emit the escalation packet

Implement self-repair reachability (`D-BP6`), three-way failure-class routing (`D-BP7`), and the failed-probe escalation packet ([`tillr-closed-backend-probe.md` §7](./tillr-closed-backend-probe.md#7-what-is-handed-upward-when-the-probe-fails)) across [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/), [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md), building on the landed [alert triage seat](./tillr-alert-triage-seat.md). Follow `TestArchitecture` on all `tools/tillr-drain` edits (no new domain `.go` file in `drain/`, `<= 10`-line bridge wrappers, `struct Loop` within ceilings) and run `just format` and `just pack-sync`.

- **After:** s3, s4, s5
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-closed-backend-probe.md#OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) — decides whether failed probes route through alert triage when triage and repair seats are open with automatic bypass when blocked, or go straight to the operating session every time
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Reachab|Escal' && go -C tools/tillr-drain test ./drain -run 'AlertTriage|BackendProbeEscal'`
- **Criteria:**
  - **c1:** Self-repair reachability (`D-BP6`) checks whether the closed backend hosts `triage` or any seat required to land a repair item (`plan`, `build`, `review`, `verify`); whenever blocked (or under Option B of [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3)), `tillr-drain` bypasses quiet settlement and escalates immediately to `operator-session` naming the blocked seats while still linking any filed repair item.
  - **c2:** When [`OQ-BP3`](./tillr-closed-backend-probe.md#OQ-BP3) Option A applies and self-repair is reachable, an in-repository adapter or configuration defect settles inside `tillr` via one deduplicated express repair item whose landing changes `inputs_digest` and triggers re-probing; host/process faults and falsified probes escalate to `operator-session`, and credential, billing, subscription or policy-switch failures escalate to `owner` with explicit options and zero automatic model fallback (`R-BP2`).
  - **c3:** Every upward escalation carries the complete failed-probe packet of [`tillr-closed-backend-probe.md` §7.3](./tillr-closed-backend-probe.md#73-the-failed-probe-escalation-packet) (closed backend, route, affected seats and held items, closing run and cause, probe trigger/digest/exit code/duration/redacted summary/evidence path, triage run, linked item, blocked repair seats, and action needed or owner question), and `yolo-packs/tillr/skills/tillr-operating/SKILL.md` documents handling it.
  - **c4:** Integration tests cover secondary-backend self-repair (`pi-tricky` closed while core seats are open), core-backend immediate bypass (`pi` or `pi-build` closed), and credential escalation to `owner`; `TestArchitecture`, `vantage-check`, and `pack-sync` pass.
