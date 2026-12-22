---
title: "Companion implementation plan for the fallback inventory"
status: accepted
stage: DECIDED
planning-actions: none
updated: 2026-12-22
tags:
  - tillr
  - drain
  - run
  - gate
  - fallbacks
  - plan
summary: "Concrete task graph and per-step question holds for docs/design/tillr-fallback-inventory.md. Eleven of the twelve original remove slices have landed on HEAD (ending-protocol-pinning was reverted in 6a805440 and remains owed; gate-watchdog-unavailable-error is retired from active dispatch under D-FB7 and pi-agent-dir-and-roots is retired under D-FB8 after 9a49b279 and 1b393999), OQ-FB1 to OQ-FB8 and OQ-JL5 are settled and their nine tasks released, and only heavy-second-stall-policy still waits on OQ-PR19."
next: "Build ending-protocol-pinning (reverted in 6a805440) and the nine newly unblocked tasks (declared-fresh-sessions, side-duty-failure-policy, broader-verification-policy, cli-documented-defaults, gate-stall-detector-config, pi-settled-idle-policy, pi-harness-series-build, orphan-same-session-continuation, escalation-target-missing-hold); release heavy-second-stall-policy once OQ-PR19 is answered."
depends-on:
  - ./tillr-fallback-inventory.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/gate-test-capacity.md
  - ../reference/tillr-per-step-question-holds.md
---

# Companion implementation plan for the fallback inventory

**Design stamped at:** a1452c42a44793b2a85a88c28a10705c1c0cc415

This companion plan stages the work in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) ([`D-FB1`](./tillr-fallback-inventory.md#D-FB1) to [`D-FB8`](./tillr-fallback-inventory.md#D-FB8)) into concrete build tasks under [per-step question holds](../reference/tillr-per-step-question-holds.md). Following the open-question-gate rulings in `c52263be` ([`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1)–[`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8)) and `6b4b896e` ([`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5)), twenty-one tasks carry `Waits on questions: none` - eleven of the original twelve remove slices have already landed on `HEAD` (`gate-watchdog-unavailable-error` is retired from active dispatch via `Cancelled by ruling` under [`D-FB7`](./tillr-fallback-inventory.md#D-FB7), and `pi-agent-dir-and-roots` is retired under [`D-FB8`](./tillr-fallback-inventory.md#D-FB8) after `9a49b279` and `1b393999`), `ending-protocol-pinning` was reverted in `6a805440` and remains owed, and the nine newly settled tasks are released with concrete criteria - while `heavy-second-stall-policy` continues to wait on [`OQ-PR19`](../tillr/decision-provenance-review.md#OQ-PR19).

## Already built or owned elsewhere on `HEAD`

- **Model failover rows (`S2`, `B2`, `B3`, `B4`):** Removed under [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) and `D-JL26`.
- **Backends directory resolution (`R1`):** Built in `ee5d0f5ab3` (`run.ResolveBackendsDir` in `tools/tillr-run/run/adapter.go` refuses via `run.Externalf` when the backends directory cannot be resolved).
- **Worker process priority and cross-run test-slot locks (`R8`, `G23`, `G24`):** Settled and removed in `7e896facad` and `606b43306d` under [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1), [`OQ-GTC3`](../reference/gate-test-capacity.md#OQ-GTC3), and [`D-GTC8`](../reference/gate-test-capacity.md#D-GTC8).
- **Landed remove slices from this plan (11 of 12):** `orphan-run-lost` (`eed5150f`), `pi-agent-dir-and-roots` (`9a49b279`; Pi agent-directory/extension-set builder subsequently removed in `1b393999`, retired via `Cancelled by ruling` under [`D-FB8`](./tillr-fallback-inventory.md#D-FB8)), `gate-watchdog-unavailable-error` (`55855951`, retired from active dispatch under [`D-FB7`](./tillr-fallback-inventory.md#D-FB7)), `session-continuity-holds` (`757d5f54`), `trunk-proof-alarms` (`19df85dc`), `gate-and-heavy-unavailable-red` (`42244e96`), `run-and-adapter-refusals` (`89d20941`), `landing-and-candidate-guards` (`4ca0c824`), `store-and-git-read-errors` (`f7f84f30`), `preserved-work-and-lane-base-guards` (`9f9e8751`), and `remove-legacy-record-readers` (`c247c7bd`). Each landed slice is compatible with the settled [`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1)–[`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) and [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) rulings; `ending-protocol-pinning` (`0a84d6bb`) was reverted in `6a805440` and still needs to land.
- **Worker `seat` obstacle escalation (`B5`):** Built in `3ec96100` and graduated to [`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) under Option A (remove automatic `escalate` and route `seat` obstacles to the `design` seat); row `B6` is released below to delete the remaining escalation target lookup in `planner.firstBackend`.
- **Over-long run ID digest pin (`D25`):** Stays in `tools/tillr-drain/internal/drainmodel/run_pin.go` (`PinRef`) until `D-JL17` bounds every run ID across emitters, as stated in row `D25` of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#3-the-inventory).

## Standing rules for every task

- **Loud failure, never a quieter fallback ([`D-FB3`](./tillr-fallback-inventory.md#D-FB3)):** Every removed fallback lands on one of the four existing loud failures (refuse, hold, alarm, red), records the missing path or command error in words where it happened, and carries a regression test proving the old silent path no longer runs.
- **`tools/tillr-drain` architecture rules:** Any task that writes under `tools/tillr-drain` must pass `TestArchitecture`: add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain logic in `tools/tillr-drain/internal/<pkg>` with a `// tillr-arch:` header in `doc.go`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Formatting and pack sync:** Run `just format` and `just pack-sync` whenever tracked Go or pack-mirrored files under `tools/` change.

## Tasks

### Task orphan-run-lost: Hold unconfirmed orphaned runs instead of restarting from scratch

Implements class 1 (`S12`, `S13`, `S14`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Leaves confirmed same-session continuations (`S15`, `S16`) untouched until [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) is ruled. Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (put new logic in `internal/procguard` or another `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** none
- **Scope:** `tools/tillr-drain/internal/procguard/orphan.go`, `tools/tillr-drain/drain/pass.go`, `tools/tillr-drain/drain/parallel_restart.go`, `tools/tillr-drain/holdrules/`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** In `ReapDeadLoopRuns` (`S12`), a reclaimed resumed run that lacks a terminal record never invents `start_time`, `seat`, or `node` from `now` or the request; unrecorded fields are written and rendered as `not recorded`.
  - **c2:** When an orphaned run's process vanished across a loop restart and a resumable session is not confirmed (`S13`), the item holds as `run-lost` (mover: operator) stating in words which confirmation failed (`session_id`, `log`, `brief`, or `worktree`) instead of re-dispatching from the start.
  - **c3:** Read-only parallel nodes whose process vanished (`S14`, `reapParallel` and `restartParallel`) likewise hold as `run-lost` naming the failed confirmation rather than restarting from scratch, and focused unit tests cover `S12`, `S13`, and `S14` alongside `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./internal/procguard ./holdrules . -run 'TestArchitecture|Test.*Orphan|Test.*Reap|Test.*Parallel'`

### Task pi-agent-dir-and-roots: Refuse missing roots, unverified extension sets, and missing credentials in pi

Already landed on trunk in `9a49b279` (`feat(run): refuse missing pi roots, unverified extension sets, and missing session credentials`) for class 2 (`P2`, `P3`, `P4`, `P7`, `P8`, `P9`, `P10`, `P11`, `P13`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order), and subsequently superseded where `1b393999` (`fix: take Pi agent directory and binary from the environment`) removed the Pi agent-directory builder (deleted `tools/tillr-run/pihelper/build_agent_dir.go`) and series-ref/extension-set build chain altogether while retaining the environment-only `TILLR_DEPLOYED_PI_AGENT_DIR` / `PI_CODING_AGENT_DIR` and `YOLO_SESSION_HOMES` refusals. Retired from active dispatch via designer reconciliation ([`D-FB8`](./tillr-fallback-inventory.md#D-FB8)) in response to `conflict-run-item-tillr-fallback-inventory-pi-agent-dir-and-roots-a1-n1` so sync does not re-queue an already-landed, superseded build.

- **Seat:** build
- **After:** none
- **Cancelled by ruling:** `docs/design/tillr-fallback-inventory.md#D-FB8` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): class 2 (`P2`, `P3`, `P4`, `P7`, `P8`, `P9`, `P10`, `P11`, `P13`) already landed on trunk in `9a49b279`, and `1b393999` subsequently deleted the Pi agent-directory and extension-set builder (`tools/tillr-run/pihelper/build_agent_dir.go`) while retaining the environment-only `P8` and `P4` refusals across `tools/tillr-run/run/exec.go` (`callerDeployedPiAgentDir`), `tools/tillr-run/README.md`, `tools/tillr-run/backends/pi/pi-agent-dir.sh`, `tools/tillr-run/backends/pi/pi-harness.sh` (`pi_apply_yolo_session_home`), and `tools/tillr-run/backends/pi/run-pi`, leaving no remaining repository diff for this task.
- **Scope:** `tools/tillr-run/run/exec.go`, `tools/tillr-run/README.md`, `tools/tillr-run/backends/pi/run-pi`, `tools/tillr-run/backends/pi/pi-harness.sh`, `tools/tillr-run/backends/pi/pi-agent-dir.sh`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Satisfied on trunk (`9a49b279`, streamlined in `1b393999`): `callerDeployedPiAgentDir` in `tools/tillr-run/run/exec.go` passes `TILLR_DEPLOYED_PI_AGENT_DIR` from `TILLR_DEPLOYED_PI_AGENT_DIR` or `PI_CODING_AGENT_DIR` (documented in `tools/tillr-run/README.md`, never defaulting to `$HOME/.pi/agent`), `tools/tillr-run/backends/pi/pi-agent-dir.sh` and `tools/tillr-run/backends/pi/run-pi` refuse when unset or unreadable (`P8`), and the separate builds-root / agent-directories-root builder (`P2`, formerly in deleted `tools/tillr-run/pihelper/build_agent_dir.go`) was removed in `1b393999`.
  - **c2:** Satisfied on trunk (`9a49b279`, streamlined in `1b393999`): the series-ref lookup chain (`P3`, deleted `_pi_current_series_key` and `resolvePatchedPackages`) and shared-directory credential copy formerly in `pi_prepare_harness_env` were removed in `1b393999`, and `pi_apply_yolo_session_home` in `tools/tillr-run/backends/pi/pi-harness.sh` refuses before `pi` starts when `PI_CODING_AGENT_DIR` is unset or empty and `YOLO_SESSION_HOMES` supplies a nonempty matching `pi`/`PI_CODING_AGENT_DIR` entry whose directory does not exist (returning immediately when `PI_CODING_AGENT_DIR` is already set) (`P4`).
  - **c3:** Satisfied on trunk (`9a49b279`, superseded in `1b393999`): the extension-set `--key` and build chain (`P7`, `P9`, and their deleted `pi-extensions-key-failed` / `pi-extensions-build-failed` branches) were removed from `tools/tillr-run/backends/pi/pi-agent-dir.sh` in `1b393999`.
  - **c4:** Satisfied on trunk (`9a49b279`, superseded in `1b393999`): deleted `tools/tillr-run/pihelper/build_agent_dir.go` (`P10`, `P11`, `P13`) and its extension-builder tests were removed in `1b393999`.
- **Verify:** `go -C tools/tillr-run test ./...`

### Task gate-watchdog-unavailable-error: Fail gate checks whose stall watchdog is unavailable

Implemented class 3 (`G8`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order) in `55855951`; `08aa557f` later moved the stall rule and platform samplers into `tools/tillr/stallwatch` (aliased from `tools/tillr-gate/watchdog.go`), and row `G7` (`/proc` process accounting as explicit default) is also built under settled [`OQ-FB5`](./tillr-fallback-inventory.md#OQ-FB5) Option A.

- **Seat:** build
- **After:** none
- **Cancelled by ruling:** `docs/design/tillr-fallback-inventory.md#D-FB7` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): both criteria (`c1`–`c2`) for row `G8` already landed on trunk in `55855951` (with the stall rule and platform samplers extracted to `tools/tillr/stallwatch` in `08aa557f`), leaving no remaining repository diff for this task.
- **Scope:** `tools/tillr-gate/watchdog.go`, `tools/tillr-gate/run.go`, `tools/tillr-gate/watchdog_test.go`, `tools/tillr/stallwatch/watchdog.go`, `tools/tillr/stallwatch/cpu_other.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Satisfied on trunk (`55855951`; samplers extracted to `tools/tillr/stallwatch` in `08aa557f`): in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), `runCheckWithOptions` checks `state.Unavailable != "" && classified.Outcome == checkresult.Pass`, logs `check %q finished as error: it exited 0 but could not be watched: %s`, and sets `outcome.Result = ResultError` (while `startAccountedCommand` start failures return the initial `notRunCheck` `ProcessError` -> `ResultError` outcome). On unsupported platforms (`!linux && !darwin`), `startAccountedCommand` in [`tools/tillr/stallwatch/cpu_other.go`](../../tools/tillr/stallwatch/cpu_other.go) (aliased from [`tools/tillr-gate/watchdog.go`](../../tools/tillr-gate/watchdog.go)) returns `clockSampler(nil, fmt.Errorf("stall detector %q requires Linux", resolved))`, which populates `watchdogState.Unavailable` in `(*watchdogState).observe` ([`tools/tillr/stallwatch/watchdog.go`](../../tools/tillr/stallwatch/watchdog.go)) so the same exit-0 -> `ResultError` branch applies (`G8`).
  - **c2:** Satisfied on trunk (`55855951`; refactored in `08aa557f`): checks watched via Linux `/proc` process accounting (`StallDetectorProcessAccounting`, the explicit default under settled [`OQ-FB5`](./tillr-fallback-inventory.md#OQ-FB5) Option A in `startWithStallDetector` in [`tools/tillr/stallwatch/cpu_linux.go`](../../tools/tillr/stallwatch/cpu_linux.go)), kernel task-clock (`StallDetectorTaskClock`), or cgroup v2 (`StallDetectorCgroupV2`) continue to pass normally, and `TestProgressingCheckOutlivesEveryTarget` in [`tools/tillr-gate/watchdog_test.go`](../../tools/tillr-gate/watchdog_test.go) verifies that the `unavailable` tier turns an exit-0 check command into `ResultError` with `"could not be watched: watchdog unavailable: CPU accounting absent"` in its log, with pack mirrors synced under `yolo-packs/tillr/files/local/share/tillr/tillr-gate/`.
- **Verify:** `go -C tools/tillr-gate test ./... -run 'TestWatchdog|TestRun|TestProgressingCheckOutlivesEveryTarget'`

### Task session-continuity-holds: Hold on failed resume, missing transcript, or incomplete worker session

Implements class 4 (`S1`, `S3`, `S5`, `S6`, `S7`, `S10`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Leaves declared non-failure fresh sessions (`S4`, `S8`) intact pending [`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** orphan-run-lost
- **Scope:** `tools/tillr-drain/drain/designer.go`, `tools/tillr-drain/drain/worker_session.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/holdrules/`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** A failed designer resume holds as `resume-failed` (mover: operator) carrying the harness's error words and session ID while preserving the session rather than replacing it with a fresh session (`S1`), and a missing or unreadable recorded designer transcript holds as `session-lost` naming the path (`S3`).
  - **c2:** Unreadable adapter `pause-kind` declarations refuse the dispatch naming the file (`S5`), and loop startup refuses an adapter that declares compaction without an executable `compact` program (`S6`).
  - **c3:** `workerSessionReason` (`S7`) separates items where no worker session was ever owed from items whose recorded worker session is missing, unreadable, or mismatched, holding the latter as `session-lost` (mover: operator).
  - **c4:** `captureWorkerSession` and `captureLandedWorkerSession` (`S10`) read the worker session ID, worker head, and whole-item base from a single authoritative source each and hold `candidate-record-incomplete` (mover: operator) when any required fact is missing, with regression tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./holdrules . -run 'TestArchitecture|Test.*Designer|Test.*WorkerSession'`

### Task trunk-proof-alarms: Raise alarms and startup refusals when trunk proof or build identity fails

Implements class 6 (`D9` machinery half, `D11`, `D12`, `D13`, `D14`, `D17`, `D18`, `D28`, `D33`, `D34` digest half) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Leaves conflicting reverts (`D9` conflict half) as fixers pending [`OQ-FB3`](./tillr-fallback-inventory.md#OQ-FB3) and non-digest build stamp fields (`D34`) pending [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` or `alarms/` with a `// tillr-arch:` `doc.go` header where applicable), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** session-continuity-holds
- **Scope:** `tools/tillr-drain/alarms/`, `tools/tillr-drain/heavyrun/heavy.go`, `tools/tillr-drain/drain/heavy_revert.go`, `tools/tillr-drain/drain/heavy_loop.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/drain/build.go`, `tools/tillr-drain/internal/storelog/pipeline_observation.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Revert machinery errors (`D9`, distinct from merge conflicts), unjudged `unknown` rolling runs (`D11`), `red-unfiled` fixer filing failures (`D12`), after-merge heavy runner/supervisor faults (`D13`), `bumpLandings` write errors (`D14`), and base replays that cannot judge (`D17`, also recording `"trunk replay could not judge"` with cause on the refusal) each raise a standing alarm in `tools/tillr-drain/alarms/` (mover: operator).
  - **c2:** Missing or malformed verdict, plan, or span files in `gateFailureContext` / `readRecordPayload` (`D18`) produce verdict `error` naming the file rather than dropping the evidence, and pre-run cleanup errors in `detachedWorktree`, `Rolling` (stale spans file), `removeRevertTree`, and `PipelineCloseGraph` (`D33`) return their error and fail the step.
  - **c3:** Loop startup refuses when `FixerGateProgram` (`--fixer-gate`) is unset (`D28`) or when the executable's `fileDigest` in `drain/build.go` is unavailable (`D34`), covered by unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./alarms ./heavyrun ./internal/storelog . -run 'TestArchitecture|Test.*Rolling|Test.*Heavy|Test.*Revert|Test.*Build'`

### Task gate-and-heavy-unavailable-red: Turn missing tools, missing refs, and unreadable gate inputs into red verdicts

Implements class 5 and the remaining gate **Remove** rows (`D6`, `G1`, `G10`, `G14`, `G15`, `G25`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** gate-watchdog-unavailable-error, trunk-proof-alarms
- **Scope:** `tools/tillr-drain/heavyrun/heavy.go`, `tools/tillr-drain/internal/gatespans/heavy_steps.go`, `tools/tillr-gate/memory.go`, `tools/tillr-gate/needs.go`, `tools/tillr-gate/run.go`, `tools/tillr-gate/registry.go`, `tools/gate/tree_common.go`, `tools/gate/elapsed_time.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Heavy proof (`D6`) distinguishes landing-tier checks not owed by the heavy tier - recording them as `not-owed` - from checks that are quarantined or missing a required tool, which fail red without advancing `refs/tillr/green`.
  - **c2:** A gate check needing a git ref absent from the clone (`G1`) fails red printing the exact `git fetch` command; `Pattern.Matches` (`G10`) treats only `os.ErrNotExist` as absent and fails the plan on any other `stat` error; and unused `ApplyInheritedFailures` (`G25`) is deleted.
  - **c3:** `designCitationFindings` in `tools/gate/tree_common.go` (`G14`) reports unreadable tracked Markdown files as findings, and `elapsedTimeFindings` in `tools/gate/elapsed_time.go` (`G15`) reports malformed base timing declarations as findings, with tests in `tools/tillr-drain`, `tools/tillr-gate`, and `tools/gate` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-gate test ./... && go -C tools/gate test ./... && go -C tools/tillr-drain test ./heavyrun ./internal/gatespans . -run 'TestArchitecture|Test.*Heavy'`

### Task ending-protocol-pinning: Pin one ending protocol per run and fail incomplete ending streams

Implements class 7 (`D1`, `D2`, `D3`, `D4`, `D5`, `P14`, `P20`, `P26`, `R13`, `R16`, `R19`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** pi-agent-dir-and-roots, session-continuity-holds
- **Scope:** `tools/tillr-drain/drain/brief_ending.go`, `tools/tillr-drain/drain/landing_call.go`, `tools/tillr-drain/internal/policy/failover.go`, `tools/tillr-drain/holdrules/`, `tools/tillr-run/backends/preflight.sh`, `tools/tillr-run/backends/pi/run-pi`, `tools/tillr-run/backends/pi/land.ts`, `tools/tillr-run/backends/pi/obstacle.ts`, `tools/tillr-run/backends/claude/run-claude`, `tools/tillr-run/backends/muse/run-muse`, `tools/tillr-run/backends/agy/run-agy`, `tools/tillr-run/pihelper/landing_call_held.go`, `tools/tillr-run/claude/landing.go`, `tools/tillr-run/extract/dialects.go`, `tools/tillr-run/extract/report.go`, `tools/tillr-run/run/exec.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Runs staged before ending-capability pinning receive a recorded one-time migration writing `footer`, `stagedEndingCapability` holds `ending-capability-missing` when the file is absent (`D1`), loop startup refuses adapters missing an ending declaration (`D2`) or failing a capability probe while keeping truthful `"no such feature"` answers as `footer` (`D3`), and `preflight_brief` / `run-pi` refuse missing or unrecognized staged capabilities (`D4`).
  - **c2:** `ReportFooterWord` (`D5`) uses the extractor's strict last-line rule alone so non-exact footers return to the worker as missing output; adapters in `resume` mode refuse when `TILLR_RESUME_PROMPT_FILE` is empty (`P14`); unheld landing answers hold `call-not-held` with harness words instead of sending a plain message (`P20`); and `land.ts` / `obstacle.ts` refuse the tool call in-session when `pi` has no session file (`P26`).
  - **c3:** `claude/landing.go` fails with the transcript path when the transcript is missing or contains non-JSON lines while still ignoring ID-less JSON-RPC notifications (`R13`), `claudeDialect` marks streams without a final `result` event incomplete (`R16`), and `extract/report.go` / `run/exec.go` mark reports incomplete naming an unreadable or malformed landing offer file (`R19`), with tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-run test ./... && go -C tools/tillr-drain test ./internal/policy ./holdrules . -run 'TestArchitecture|Test.*Ending|Test.*LandingCall|Test.*Footer'`

### Task run-and-adapter-refusals: Enforce loud refusals across tillr-run, adapters, quota, and extractors

Implements the remaining `tillr-run` and adapter **Remove** rows (`P15` invalid-value half, `P17`, `P18`, `P21`, `P24`, `R2`, `R3`, `R7`, `R9`, `R12`, `R15`, `R17`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order), keeping omitted CLI option defaults (`P15` omitted half) intact pending [`OQ-FB4`](./tillr-fallback-inventory.md#OQ-FB4).

- **Seat:** build
- **After:** ending-protocol-pinning
- **Scope:** `tools/tillr-run/main.go`, `tools/tillr-run/run/exec.go`, `tools/tillr-run/backends/preflight.sh`, `tools/tillr-run/backends/pi/run-pi`, `tools/tillr-run/backends/pi/keep-going.ts`, `tools/tillr-run/claude/landing.go`, `tools/tillr-run/claude/quota.go`, `tools/tillr-run/extract/dialects.go`, `tools/tillr-run/extract/usage.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Invalid option values such as non-numeric grace or idle durations refuse loudly (`P15` invalid-value half); writer runs missing `base_sha` or a readable brief refuse (`P17`); `keep-going.ts` `readTree` and `claude/landing.go` `stopHook` surface git errors without settling (`P18`); and trimmed/read-only `run-pi` invocations refuse naming any missing package directory, settings file, or `node` binary (`P21`).
  - **c2:** `runExit` returns a distinct non-zero exit code on timed-out runs while keeping paused runs `0` (`R2`), `resolveExecAdapter` refuses `failed-to-start` naming an unresolved adapter path (`R3`), resumed runs fail to start if `Stat` fails on the existing stream log (`R7`), `Exec` records the ending monitor's final failed observation (`R9`), and `preflight_brief` refuses when staged `brace-literals` is absent (`R12`).
  - **c3:** `extract/` labels partial token sums with `partial` (`P24`), `claude/quota.go` `NormalizeQuota` fails when a provider window is `null` while allowing zero-use windows without a reset timestamp (`R15`), and `agyEnvelope` / `agyDialect` mark reports incomplete when output is not the single JSON envelope or writes were auto-denied (`R17`), with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-run test ./...`

### Task landing-and-candidate-guards: Guard candidate pins, landing records, policy paths, and roll web assets

Implements the drain, restart, policy, and roll **Remove** rows (`S29`, `S32`, `B8`, `D21`, `D22`, `D24`, `D26`, `D30` block-declared half, `D32`, `O5`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** trunk-proof-alarms
- **Scope:** `tools/tillr-drain/internal/policy/quota_window.go`, `tools/tillr-drain/internal/policy/policy.go`, `tools/tillr-drain/restart/restart.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/landing_measurements.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/drain/retry_candidate.go`, `tools/tillr-drain/drain/retire.go`, `tools/tillr-drain/drain/held_lane.go`, `tools/tillr-drain/alarms/`, `tools/tillr-drain/holdrules/`, `tools/tillr-roll/roll/roll.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Unreadable or headerless refused-run reports raise an unknown-backend-state alarm (`S29`), building a `Restarter` without a check callback is refused at construction (`S32`), and `ResolveAdapterPath` fails policy loading when the working directory cannot be resolved (`B8`).
  - **c2:** Empty lander stdout or a missing lock observation holds `land-record-missing` (`D21`, `D22`), unreadable candidate `headOf` or failed `pinLane` holds the item so work is never left unpinned (`D24`), unreadable retried candidate commits hold `candidate-lost` naming the commits (`D26`), missing document blocks on block-declared items hold for the design seat while filed requests remain blockless (`D30`), and `stagePinnedCandidate` returns `git rev-parse HEAD` errors instead of checking out over them (`D32`).
  - **c3:** `RollCommit` in `tools/tillr-roll/roll/roll.go` fails when `web/dist/index.html` is absent from the checkout (`O5`), covered by unit tests in `tools/tillr-drain` and `tools/tillr-roll` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-roll test ./... && go -C tools/tillr-drain test ./restart ./internal/policy ./alarms ./holdrules . -run 'TestArchitecture|Test.*Land|Test.*Pin|Test.*RetryCandidate|Test.*Retire'`

### Task store-and-git-read-errors: Propagate store query, JSON decode, why-face, and git path-listing errors

Implements class 9 (`D37`, `S28`, `B9`, `D16`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** landing-and-candidate-guards
- **Scope:** `tools/tillr-drain/internal/policy/seat_escalation.go`, `tools/tillr-drain/drain/retry_brief.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-drain/drain/blocked.go`, `tools/tillr-drain/drain/trunk_rewrite.go`, `tools/tillr-drain/drain/why.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/holdrules/`, `tools/tillr-run/run/read.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every store query and JSON decode site named in `D37` (`ReadEscalations`, `itemGuidanceBrief`, `acceptedBuildRetryCommand`, `holdLocal`, `heldFor`, `rollingUnknownStreak`, `LaneStager.Stage`, `isObstacleCallRun`, and `run/read.go` `StatusRecord`) returns its error, holding item-scoped failures as `store-read-failed` (mover: operator) and stopping the pass on loop-scoped failures.
  - **c2:** `rewriteTranslate` returns store open/read errors instead of leaving un-aliased commit IDs (`S28`, while keeping the recorded alias lookup of `X11`), and `rangePaths` / `ProcessSteps.changedPaths` return `git log`, `ls-tree`, and `diff` errors (`D16`).
  - **c3:** `tillr drain why` and its helpers (`B9`) print lookup errors beside affected rows and report `"unknown"` when loop presence cannot be checked, covered by unit tests in `tools/tillr-drain` and `tools/tillr-run` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-run test ./run/... && go -C tools/tillr-drain test ./internal/policy ./holdrules . -run 'TestArchitecture|Test.*Why|Test.*Rewrite|Test.*Store'`

### Task preserved-work-and-lane-base-guards: Hold on broken preserved-work snapshots and missing lane bases

Implements the preserved-work and base **Remove** rows (`S17` to `S27`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** store-and-git-read-errors
- **Scope:** `tools/tillr-drain/drain/preserved.go`, `tools/tillr-drain/internal/lanepool/lane_base.go`, `tools/tillr-drain/holdrules/`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `baseInCheckout`, `preserveWorkFromBase`, and `snapshotWork` hold `preserve-failed` (mover: operator) on git errors reading the recorded base (`S17`) or missing lane fence files (`S18`), and an absent, unreadable, or unmerged staged index holds `preserve-incomplete` without resetting the lane (`S19`).
  - **c2:** `applyPreservedWork` holds `preserved-work-missing` naming a missing ref (`S20`) and uses three-way application alone, holding on conflict (`S21`); `snapshotSummary` fails naming non-numeric `git diff --numstat` lines (`S22`); `preservationItem` reads the dispatch record alone (`S23`); `workflowPredecessorRun` holds `predecessor-unstaged` when the latest predecessor lacks staged files (`S24`); and `preservedWorkForDecision` looks up only the decision's named run ID (`S25`).
  - **c3:** `blockBodyAt` holds as an item-definition fault for the design seat when an item's body source is missing (`S26`), and `blockBase` / `designAnswerLanded` hold `stale-base` (mover: design seat) stating what was searched instead of falling back to trunk tip (`S27`), with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./holdrules . -run 'TestArchitecture|Test.*Preserved|Test.*Base|Test.*DesignAnswer'`

### Task remove-legacy-record-readers: Refuse older store schemas and delete legacy record readers

Implements class 8 (`D38`, `S9`, `S11` absent-table half, `S31`, `D23`, `D27`, `D31`, `P19`, `R4`, `G11`) of [`tillr-fallback-inventory.md`](./tillr-fallback-inventory.md#4-what-the-remove-rulings-ask-for-in-order). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/` (place new logic in `internal/<pkg>` with a `// tillr-arch:` `doc.go` header), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** preserved-work-and-lane-base-guards, run-and-adapter-refusals, gate-and-heavy-unavailable-red
- **Scope:** `tools/tillr-drain/internal/docintake/start_version.go`, `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/internal/policy/quota_window.go`, `tools/tillr-drain/drain/retry_brief.go`, `tools/tillr-drain/drain/why.go`, `tools/tillr-drain/internal/lanepool/lane_base.go`, `tools/tillr-drain/drain/worker_session.go`, `tools/tillr-drain/restart/restart.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/drain/retry_candidate.go`, `tools/tillr-drain/drain/trunk_lock.go`, `tools/tillr-run/run/read.go`, `tools/tillr-run/run/exec.go`, `tools/tillr-run/backends/pi/keep-going.ts`, `tools/tillr-gate/shadow.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every read-write and read-only face across `tillr-drain` and `tillr-run` refuses a store whose schema version is older than the binary, printing both versions (`D38`), and `nodeSourceAttempt` drops its absent-table fallback while still treating an absent row in the present table as `"this attempt"` (`S11`).
  - **c2:** Legacy drain readers are removed - pre-worker-session candidate handling (`S9`, holding items that still depend on such a record), display-line restart matching (`S31`), lane-fence fallback when `item-fence` is missing (`D23`), pre-commit hold lookups (`D27`), and bare-PID non-JSON lock holders (`D31`) - paired with recorded one-time migrations where live store records require them.
  - **c3:** `keep-going.ts` drops the pre-`OBSTACLE:` `trunk-broken` footer reader (`P19`), `Request.effectiveNode` drops its `node_id` fallback (`R4`), and `tillr-gate` `tierOf` rejects registry entries with no declared tier (`G11`), with tests across `tillr-drain`, `tillr-run`, and `tillr-gate` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./... && go -C tools/tillr-run test ./... && go -C tools/tillr-gate test ./...`

### Task declared-fresh-sessions: Enforce declared non-failure fresh sessions with explicit reason recording

Implements settled [`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1) (Option A) across `S4`, `S8`, `B7`, and `R11`. Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** session-continuity-holds
- **Scope:** `tools/tillr-drain/drain/designer.go`, `tools/tillr-drain/drain/worker_session.go`, `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/internal/runhistory/repeating_call.go`, `tools/tillr-drain/holdrules/`, `tools/tillr-run/run/pause.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Keep declared fresh-session dispatches under [`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1) Option A across `chooseDesigner` (`S4`, `cannot-resume` / `seat-changed`), `workerSessionReason` and `planner` (`S8`, `seat-changed` / `lane-unavailable`), `RepeatingRoute` (`B7`, repeating-call exit), and `prepareContinuationSession` (`R11`, `cannot-resume`), passing the old transcript, worktree, and brief with explicit reason recording on every fresh dispatch.
  - **c2:** Update [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) rows `S4`, `S8`, `B7`, `R11`, and the [`OQ-FB1`](./tillr-fallback-inventory.md#OQ-FB1) Built column to reflect the verified Option A behavior, with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./internal/runhistory ./holdrules . -run 'TestArchitecture|Test.*Designer|Test.*WorkerSession|Test.*RepeatingCall' && go -C tools/tillr-run test ./run/...`

### Task side-duty-failure-policy: Raise visible alarms when side duties, logs, traces, or usage reports fail

**Amended 2026-12-20:** for `spend-extract` and `usage-extract` only, an owner-filed request (2026-12-19) replaces the one-failure alarm with a per-run defect and a streak alarm (a spend extractor that cannot be run at all still raises on the first failure), specified and not yet built in [`side-duty-extraction-streak-alarm.md`](./side-duty-extraction-streak-alarm.md).

Implements settled [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) (Option A) across `D10`, `D19`, `D34` (non-digest fields), `D35`, `P5`, `P6`, `P16`, `P25`, `R5`, `R6`, `R18`, `G9`, and `O3` (`R8` and `G24` having closed under [`OQ-GTC3`](../reference/gate-test-capacity.md#OQ-GTC3) and [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1)). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** trunk-proof-alarms, run-and-adapter-refusals, gate-watchdog-unavailable-error
- **Scope:** `tools/tillr-drain/internal/gatespans/heavy_steps.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/heavy_loop.go`, `tools/tillr-drain/drain/events.go`, `tools/tillr-drain/drain/build.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/alarms/`, `tools/tillr-run/backends/pi/pi-harness.sh`, `tools/tillr-run/backends/pi/run-pi`, `tools/tillr-run/backends/claude/run-claude`, `tools/tillr-run/backends/native/run-native`, `tools/tillr-run/extract/`, `tools/tillr-run/run/exec.go`, `tools/tillr-gate/watchdog.go`, `tools/tillr-roll/roll/failure.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) Option A consistently across all thirteen active side-duty sites (`D10`, `D19`, `D34` non-digest metadata, `D35`, `P5`, `P6`, `P16`, `P25`, `R5`, `R6`, `R18`, `G9`, `O3`): keep the finished work when a side duty (spend extraction, telemetry, trace, or auxiliary log) fails and raise a visible standing alarm naming the broken duty.
  - **c2:** Update the corresponding rows and [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) Built column in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover the alarm path with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./alarms ./internal/gatespans . -run 'TestArchitecture|Test.*Heavy|Test.*Gate' && go -C tools/tillr-run test ./... && go -C tools/tillr-gate test ./... && go -C tools/tillr-roll test ./...`

### Task broader-verification-policy: Emit one diagnostic line on broader verification and copy substitutes

Implements settled [`OQ-FB3`](./tillr-fallback-inventory.md#OQ-FB3) (Option A) across `D8`, `D9` (conflicting revert half), `D15`, `D20`, `D29`, `P12`, `G13`, and `O4`. Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** trunk-proof-alarms, pi-agent-dir-and-roots, gate-and-heavy-unavailable-red
- **Scope:** `tools/tillr-drain/heavyrun/heavy.go`, `tools/tillr-drain/heavyrun/heavy_progress.go`, `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/drain/heavy_revert.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-run/pihelper/build_agent_dir.go`, `tools/tillr-gate/goenvmemory.go`, `tools/gate/change_common.go`, `tools/tillr-roll/roll/roll.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB3`](./tillr-fallback-inventory.md#OQ-FB3) Option A across `D8`, `D9` (conflict branch), `D15`, `D20`, `D29`, `P12`, `G13`, and `O4`: when a narrow optimization (cache read, narrow diff scope, culprit attribution, clean revert, or hardlink) cannot be used, run the broader/safer check or copy and emit a single explicit diagnostic line naming the unreadable input or conflict and the broader substitute.
  - **c2:** Update the corresponding rows and [`OQ-FB3`](./tillr-fallback-inventory.md#OQ-FB3) Built column in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover each site with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./heavyrun . -run 'TestArchitecture|Test.*Heavy|Test.*Revert|Test.*Culprit' && go -C tools/tillr-run test ./pihelper/... && go -C tools/tillr-gate test ./... && go -C tools/gate test ./... && go -C tools/tillr-roll test ./...`

### Task cli-documented-defaults: Keep documented CLI defaults for hand invocations while requiring explicit inter-process paths

Implements settled [`OQ-FB4`](./tillr-fallback-inventory.md#OQ-FB4) (Option C) across `S30`, `B1`, `D36`, `P15` (omitted-option half), and `R14` (`G23` having been deleted under [`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1)). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** pi-agent-dir-and-roots, run-and-adapter-refusals
- **Scope:** `tools/tillr-drain/main.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/internal/gatespans/heavy_steps.go`, `tools/tillr-drain/internal/policy/policy.go`, `tools/tillr-drain/restart/restart.go`, `tools/tillr-run/main.go`, `tools/tillr-run/run/exec.go`, `tools/tillr-run/backends/`, `tools/tillr-run/pihelper/`, `tools/tillr-run/claude/quota.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB4`](./tillr-fallback-inventory.md#OQ-FB4) Option C across `S30`, `B1`, `D36`, `P15` (omitted options), and `R14`: keep documented `--help` defaults for human-invoked CLI flags while requiring explicit passing of paths and settings shared across coordinating processes (keeping drain-started run refusals `P2`, `P8`, `P14` enforced).
  - **c2:** Verify `--help` texts and [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) (including the [`OQ-FB4`](./tillr-fallback-inventory.md#OQ-FB4) Built column) match the implemented option behavior, with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./restart ./internal/policy ./internal/gatespans . -run 'TestArchitecture|Test.*Loop|Test.*Policy|Test.*Restart' && go -C tools/tillr-run test ./...`

### Task gate-stall-detector-config: Declare /proc process accounting explicitly as the gate's CPU stall detector

Implements settled [`OQ-FB5`](./tillr-fallback-inventory.md#OQ-FB5) (Option A) for row `G7`.

- **Seat:** build
- **After:** gate-watchdog-unavailable-error
- **Scope:** `tools/tillr-gate/cpu_linux.go`, `tools/tillr-gate/watchdog.go`, `tools/tillr-gate/main.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB5`](./tillr-fallback-inventory.md#OQ-FB5) Option A in `tools/tillr-gate`: configure the machine's CPU stall detector explicitly (`process-accounting` vs `task-clock`) so `startWithTaskClock` no longer probes and falls back at runtime, declaring `/proc` process accounting where the jail refuses kernel CPU counters and failing loudly if the declared detector fails.
  - **c2:** Update [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) row `G7` (and [`OQ-FB5`](./tillr-fallback-inventory.md#OQ-FB5) Built column) and [`docs/reference/gate.md`](../reference/gate.md#budgets-and-the-stall-watchdog), covered by unit tests in `tools/tillr-gate` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-gate test ./... -run 'TestWatchdog|TestProcessGroup|TestAccounted'`

### Task pi-settled-idle-policy: Terminate settled pi processes that fail to exit and raise a standing alarm

Implements settled [`OQ-FB6`](./tillr-fallback-inventory.md#OQ-FB6) (Option A) for row `P22`. Respect `TestArchitecture` in `tools/tillr-drain` if drain settlement or alarms are touched: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** run-and-adapter-refusals
- **Scope:** `tools/tillr-run/pihelper/stop_at_gap.go`, `tools/tillr-drain/alarms/`, `tools/tillr-drain/drain/pass.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB6`](./tillr-fallback-inventory.md#OQ-FB6) Option A for `EndSettled` and `EndParked` (`P22`) and their drain settlement path: terminate `pi` after proving completion, count the finished work, and raise a standing alarm naming the `pi` exit defect (cleared when a run exits cleanly).
  - **c2:** Update row `P22` and the [`OQ-FB6`](./tillr-fallback-inventory.md#OQ-FB6) Built column in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover the behavior with tests in `tools/tillr-run` and `tools/tillr-drain` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-run test ./pihelper/... && go -C tools/tillr-drain test ./alarms . -run 'TestArchitecture|Test.*Settled'`

### Task pi-harness-series-build: Record exact PATH pi binary path and version identity until verified series builds cover runs

Implements settled [`OQ-FB7`](./tillr-fallback-inventory.md#OQ-FB7) (Option A) for row `P1`.

- **Seat:** build
- **After:** pi-agent-dir-and-roots
- **Scope:** `tools/tillr-run/backends/pi/pi-harness.sh`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB7`](./tillr-fallback-inventory.md#OQ-FB7) Option A in `pi_resolve_harness` (`P1`): keep `pi` on `PATH` until a verified per-series build exists for every run, recording the exact binary path and build/version identity instead of bare `"installed"`.
  - **c2:** Update row `P1` and the [`OQ-FB7`](./tillr-fallback-inventory.md#OQ-FB7) Built column in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover `pi_resolve_harness` with adapter tests in `tools/tillr-run` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-run test ./...`

### Task orphan-same-session-continuation: Continue interrupted runs in their recorded session with explicit provenance

Implements settled [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) (Option A) across `S15`, `S16`, `R10`, and in-progress examination recovery in `X3`. Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** orphan-run-lost
- **Scope:** `tools/tillr-drain/internal/procguard/orphan.go`, `tools/tillr-drain/drain/pass.go`, `tools/tillr-drain/drain/parallel_restart.go`, `tools/tillr-drain/holdrules/`, `tools/tillr-run/run/pause.go`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) Option A across `ReclaimOrphanedResume` (`S15`), `HasInterruptedWorkflowSession` (`S16`), `prepareContinuationSession` (`R10`), and in-progress examination recovery in `ReclaimStuckLease` (`X3`): continue an orphaned run in its own recorded session when session ID, brief, and worktree all match, recording explicit interrupted-and-continued provenance.
  - **c2:** Update rows `S15`, `S16`, `R10`, `X3`, and the [`OQ-FB8`](./tillr-fallback-inventory.md#OQ-FB8) Built column in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover the behavior with tests in `tools/tillr-drain` and `tools/tillr-run` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./internal/procguard ./holdrules . -run 'TestArchitecture|Test.*Orphan|Test.*Reclaim' && go -C tools/tillr-run test ./run/...`

### Task escalation-target-missing-hold: Remove remaining escalation target lookup in planner.firstBackend

Implements row `B6` under settled [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) (Option A - stop automatic escalation to a stronger model on a `seat` obstacle and route to the `design` seat instead; primary `seat` obstacle routing landed in `3ec96100`). Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** store-and-git-read-errors
- **Scope:** `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/holdrules/`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Because [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) settled on Option A (removing automatic `escalate`), delete the remaining escalation target lookup (`p.escalated`, `readEscalationsForItems`, `escalatedBackend`) in `planner.firstBackend` (`B6`, `tools/tillr-drain/drain/plan.go`) so missing escalation targets can no longer be silently ignored or routed around.
  - **c2:** Update row `B6` in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover `planner.firstBackend` with unit tests plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./holdrules . -run 'TestArchitecture|Test.*Escalation|Test.*FirstBackend'`

### Task heavy-second-stall-policy: Apply owner ruling on stalled heavy-check retries

Implements row `D7` once [`OQ-PR19`](../tillr/decision-provenance-review.md#OQ-PR19) is answered. Respect `TestArchitecture` in `tools/tillr-drain`: add no new domain `.go` file in `drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.

- **Seat:** build
- **After:** gate-and-heavy-unavailable-red
- **Scope:** `tools/tillr-drain/heavyrun/heavy.go`, `tools/tillr-drain/alarms/`
- **Waits on questions:**
  - [`docs/tillr/decision-provenance-review.md#OQ-PR19`](../tillr/decision-provenance-review.md#OQ-PR19) - whether a stalled check routes to agent diagnosis/repair without counting a blind retry pass or hands a second hang to the owner
- **Criteria:**
  - **c1:** Implement the owner's ruling on [`OQ-PR19`](../tillr/decision-provenance-review.md#OQ-PR19) in `HeavyRunner.judgeTip` (`D7`) so an undiagnosed stall is never hidden behind a silent retry pass, routing either to agent diagnosis/repair (Option A) or to an owner/operator stop on a second hang (Option B).
  - **c2:** Update row `D7` in [`docs/design/tillr-fallback-inventory.md`](./tillr-fallback-inventory.md) and cover `HeavyRunner.judgeTip` stall handling with unit tests in `tools/tillr-drain/heavyrun` plus `just format` and `just pack-sync`.
- **Verify:** `go -C tools/tillr-drain test ./heavyrun . -run 'TestArchitecture|Test.*Stall|Test.*JudgeTip'`
