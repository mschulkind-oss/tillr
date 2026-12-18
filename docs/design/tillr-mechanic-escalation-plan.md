---
title: "The Mechanic Agent and Automatic Threshold Escalation Chain — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-mechanic-escalation.md
summary: "Companion implementation plan for tillr-mechanic-escalation.md: Tasks s1 (b69225ac), s2 (df35b7da), and s3 (ab4baa3f) are built on HEAD; Tasks s4, s5, s6, s7, and s8 dispatch immediately with zero open questions under OQ-PR8 (OQ-MC1 and OQ-MC2 settled as Option A designer's decisions under the open-question gate) while holding only s9 on OQ-MC3."
vantage:
  status-chip: true
---

# The Mechanic Agent and Automatic Threshold Escalation Chain — implementation plan

**Design:** [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md)
**Design stamped at:** `82b41440039e3069068738a5d3f198f8bb902e4c`
**Tree surveyed at:** `4e08b1eb81f5` (2026-12-03)

## Provenance and integration invariants on `HEAD`

[`R-MC1`](./tillr-mechanic-escalation.md#R-MC1) records the owner's 2026-11-27 authorization for a dedicated mechanic agent with real repair abilities and automatic fixed-threshold escalation that neither bothers the owner nor stops unrelated progress. [`OQ-MC1`](./tillr-mechanic-escalation.md#OQ-MC1) and [`OQ-MC2`](./tillr-mechanic-escalation.md#OQ-MC2) are settled as Option A designer's decisions (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)); [`OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3) remains open for the owner's decision. Every engineering mechanism in [`D-MC1`](./tillr-mechanic-escalation.md#D-MC1)–[`D-MC10`](./tillr-mechanic-escalation.md#D-MC10), [`OQ-MC1`](./tillr-mechanic-escalation.md#OQ-MC1)–[`OQ-MC2`](./tillr-mechanic-escalation.md#OQ-MC2), and every task boundary (`s1`–`s9`), package placement, CLI flag, store event schema, and verification criterion in this plan is a **designer's decision that the owner may overturn**.

Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) and [`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md), Tasks `s1` (`b69225ac`), `s2` (`df35b7da`), and `s3` (`ab4baa3f`) are built on `HEAD`; Tasks `s4`, `s5`, `s6`, `s7`, and `s8` depend on zero open questions and dispatch immediately; only Task `s9` waits on [`OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3).

Key live-tree invariants that every task must preserve:

1. **Keep [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) untouched across `s1`–`s9`.**
   - Editing [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) during a code task changes its Git blob SHA and invalidates `**Design stamped at:**` above while sibling tasks are still syncing. Leave [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) untouched in `s1`–`s9`; the design item (`item-design-design-tillr-mechanic-escalation`) folds owner answers and graduates both documents once all rulings and tasks land.
2. **Obey `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) (`s1`–`s9`).**
   - `drainAllowlist` freezes non-test `.go` files directly in `tools/tillr-drain/drain/`, and `TestArchitecture` enforces `maxLoopFields = 159` and `maxLoopMutexes = 26` on `drain.Loop`. Place new domain code (readings, pool slots, log inspection, suite runner, scoped pauses, revert CLI helpers, escalation router) under `tools/tillr-drain/internal/mechanic/` (and boundary checks in [`tools/tillr-drain/internal/boundary/`](../../tools/tillr-drain/internal/boundary/)), and hold any in-memory mechanic slot/wake state inside [`tools/tillr-drain/internal/bgactors/state.go`](../../tools/tillr-drain/internal/bgactors/state.go) (`bgactors.State`) so `drain.Loop` gains zero fields and zero `sync.Mutex` / `sync.RWMutex` fields.
3. **Extend [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) rather than building a duplicate wrapper tree (`s2`).**
   - [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) already stages `<durableDir>/shims/bin` (`0555`), `lane-bash-env.sh`, `lib/*.sh`, and read-only `config.env` (`0444`) ahead of [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go). Pin `TILLR_SEAT` in `config.env` (`0444`) so non-mechanic lanes cannot spoof `TILLR_SEAT=mechanic` in shell environments, add `shims/bin/gh` + `shims/lib/gh.sh` for write-verb refusal, refuse `--no-verify` / `core.hooksPath` in `shims/lib/git.sh`, and selectively allow only the seven mediated `mechanic` CLI faces plus read-only query faces in [`tools/tillr-run/shims/lib/store.sh`](../../tools/tillr-run/shims/lib/store.sh) when `TILLR_SEAT=mechanic` (rejecting `TILLR_SHIM_BYPASS_*` on mechanic prohibitions).
4. **Preserve disabled-test re-enablement in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) (`s2`).**
   - Under [`trunk-proof-per-test-flaky-judgment.md` §3.1](../reference/trunk-proof-per-test-flaky-judgment.md#31-one-repair-job-per-proof-run) and [§3.4](../reference/trunk-proof-per-test-flaky-judgment.md#34-re-enabling-a-test-the-one-run-repair-gate) (`dab3f7ed`, `c9f0203a`), the mechanic removes repaired selectors from `[gate] disabled_tests` ([`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json)), and [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) proves each removed selector once via `--prove-disabled`. `MechanicBoundaryViolation` must refuse *adding* selectors to `[gate] disabled_tests` and refuse editing any other file under `tools/gate/**`, while *permitting* selector removals from `[gate] disabled_tests`.
5. **Keep store event contracts, drain utility contracts, CLI docs, and `yolo-packs/tillr/` in sync (`s1`–`s9`).**
   - Register every new `drain.*` event kind in both `event.Register` and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (`provider: "tillr-drain"`, `owner: "drain"`).
   - Whenever hold reasons or `holdrules.go` change (`s4`, `s6`), regenerate [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/) snapshots (`names/hold-reasons.txt`, `holds/hold-rules.json`) with `TILLR_CONTRACT_UPDATE=1 go -C tools/tillr-drain test . -run TestContract` and update [`tools/tillr-view`](../../tools/tillr-view/) (`TestWaitingEveryDrainReasonHasARule`) in the same commit.
   - Document new CLI subcommands and flags in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) (`tillr-docs-check`), stage new `.go` files before `just format`, and run `just pack-sync` whenever `tools/tillr*` or `config/tillr*` changes.

## Tasks

### Task s1: Add `[mechanic]` settings and record convergence-epoch `mechanic_readings`

Implement [`D-MC5`](./tillr-mechanic-escalation.md#D-MC5) ([Section 3](./tillr-mechanic-escalation.md#3-fixed-thresholds-in-tillrtoml-and-live-readings)) as an observation-first slice with no routing change yet. Add `[mechanic]` (`non_converging_refusals = 5`, `distinct_failing_causes = 4`, `unproved_trunk_landings = 10`, `mechanic_refusal_limit = 3`, `max_concurrent = 1`) to [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) and [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), compute convergence-epoch `mechanic_readings` (`standing: "fixed-by-ruling"`, `ruling_ref: "R-MC1"`) in new package `tools/tillr-drain/internal/mechanic/`, embed `mechanic_readings` on `drain.refusal` payloads in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go), and re-expose the latest current-epoch `mechanic_readings` from store events in `ShowWithQuestions` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) on `tillr item show`'s JSON `item.record` envelope (leaving `showFace` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) JSON-only with no new flags and leaving [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) untouched).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./settings ./packsync && go test -C tools/tillr-drain . ./internal/mechanic ./drain -run 'TestArchitecture|Test.*Mechanic|Test.*Settings' && go test -C tools/tillr-item . ./item -run 'Test.*Show|Test.*Mechanic'`
- **Criteria:**
  - **c1:** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) parses `[mechanic]` from the trusted root/trunk `.tillr.toml` (leaving `settings.ReadChecksDir` restricted to `[gate] checks_dir` on candidate worktrees), supplies `DefaultMechanicSettings()` (`5`, `4`, `10`, `3`, `1`) when `[mechanic]` is absent, refuses `<= 0` values (and `distinct_failing_causes < 2`) so `tillr-drain loop --check` exits `2`, prints `mechanic={refusals:...,causes:...,unproved_landings:...,mechanic_limit:...,max_concurrent:...}` in `StartupLine()`, and updates `l.cfg.PostLanding.Mechanic` on trunk `.tillr.toml` landings in `reloadSettingsOnLanding` ([`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)).
  - **c2:** New package `tools/tillr-drain/internal/mechanic/` computes `mechanic_readings` over the item's current convergence epoch — resetting after the newest `item.add` (`object_id == <id>`), split filing (`item.update` on `object_id == <id>` with `waiting_on.source == "split"`, or `item.split-answer` on `object_id == <id>` with `status == "split"`), `item.conflict` (`object_id == <id>` with `status == "answered"`), `drain.stale-base` (`payload.item_id == <id>`), or `item.wait-released` (`object_id == <id>`) — and excludes `AttemptInfrastructure`, quota pauses, `gate-no-verdict`, `verify-no-verdict`, `gate-stall-rerun`, and non-candidate lander errors per [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge).
  - **c3:** Candidate-verdict `drain.refusal` payloads (`refusalPayload` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go)) embed `mechanic_readings` from the first candidate refusal onward without changing post-refusal routing yet; `ShowWithQuestions` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) reads `.tillr/state.db`'s `events` table via `r *store.Reader` (without importing `tools/tillr-drain` or modifying [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod), `ReadStored`, or `itemPayload`) to attach `fields["mechanic_readings"]` verbatim from the item's newest `drain.refusal` in its current convergence epoch onto `tillr item show --store <path> --item <id>`'s JSON `item.record` envelope (keeping `showFace` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) JSON-only with no `--json` or text mode and omitting `mechanic_readings` when no refusal in the current epoch carries it); `TestArchitecture` passes; and `just pack-sync` keeps `yolo-packs/tillr/` synced.

### Task s2: Add `SeatMechanic`, dedicated pool, brief template, lane shims, and `MechanicBoundaryViolation`

Implement [`D-MC4`](./tillr-mechanic-escalation.md#D-MC4), [`D-MC7`](./tillr-mechanic-escalation.md#D-MC7), and [`D-MC8`](./tillr-mechanic-escalation.md#D-MC8) ([Section 4.3](./tillr-mechanic-escalation.md#43-what-the-mechanic-may-not-do-and-mechanical-enforcement-d-mc7) and [Section 5.1](./tillr-mechanic-escalation.md#51-seatmechanic-in-backend-policy-and-seat-profiles-d-mc8-oq-mc3)). Declare `SeatMechanic = "mechanic"` in [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go), wire the dedicated `max_concurrent` mechanic slot pool via [`tools/tillr-drain/internal/bgactors/state.go`](../../tools/tillr-drain/internal/bgactors/state.go) and `tools/tillr-drain/internal/mechanic/`, add `tools/tillr-run/backends/brief-template-mechanic.md`, extend [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) for `TILLR_SEAT=mechanic`, and enforce `MechanicBoundaryViolation` in [`tools/tillr-drain/internal/boundary/`](../../tools/tillr-drain/internal/boundary/) before `tillr-gate`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-item ./item -run 'Test.*Seat' && go run -C tools/tillr-gate . shards tools/tillr-run -k 4 && go test -C tools/tillr-drain . ./internal/boundary ./internal/mechanic ./internal/policy ./drain -run 'TestArchitecture|Test.*Mechanic|Test.*Policy' && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go) defines `SeatMechanic = "mechanic"`, [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) maps `"mechanic"` (with `escalate["mechanic"]: []` as initial default until `s9` and `"mechanic"` omitted from `read_only_seats`), `tools/tillr-run/backends/brief-template-mechanic.md` passes [`tools/tillr-run/backends/preflight.sh`](../../tools/tillr-run/backends/preflight.sh), and the dedicated `max_concurrent` mechanic pool runs outside `--max-agents` ordinary lanes while adding zero fields and zero mutexes to `drain.Loop`.
  - **c2:** [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) pins `TILLR_SEAT` in read-only `config.env` (`0444`), adds `shims/bin/gh` + `shims/lib/gh.sh` refusing `gh` write verbs (`pr`, `issue`, `release`, `repo`, mutating `api`), refuses `--no-verify` and `core.hooksPath` in `shims/lib/git.sh`, and updates [`tools/tillr-run/shims/lib/store.sh`](../../tools/tillr-run/shims/lib/store.sh) so `TILLR_SEAT=mechanic` opens only the mediated `mechanic` CLI faces and read-only queries while keeping `sqlite3`, `tillr-gate enable`, `tillr item state`, `tillr item apply`, and `tillr item dep --remove` non-bypassably refused.
  - **c3:** `MechanicBoundaryViolation` in [`tools/tillr-drain/internal/boundary/`](../../tools/tillr-drain/internal/boundary/) refuses `seat == "mechanic"` candidates that edit `.tillr.toml` `[gate]`/`[candidate_size]`/`[review]`, edit existing `owner` rows in `Decision Ledger` tables or `Answer:` blocks under `OQ-*`, add test-skip directives or gate budget increases, add selectors to `[gate] disabled_tests`, or touch `tools/gate/**` outside selector removals in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json).
  - **c4:** Targeted tests verify command refusals across `bash -c` and `/bin/sh -c`, verify `MechanicBoundaryViolation` allows removing repaired selectors from `tools/gate/disabled-tests.json` while refusing additions and `tools/gate/checks/**` edits, and confirm `just pack-sync` is clean.

### Task s3: Build `mechanic-logs`, isolated sharded `mechanic-suite`, whole-tree scope, and `drain.mechanic-action`

Implement abilities 1, 2, and 3 of [`D-MC6`](./tillr-mechanic-escalation.md#D-MC6) and `drain.mechanic-action` of [`D-MC9`](./tillr-mechanic-escalation.md#D-MC9) ([Section 4.1](./tillr-mechanic-escalation.md#41-summary-of-the-seven-abilities-their-limits-and-their-store-records-d-mc6), [Section 4.2](./tillr-mechanic-escalation.md#42-behavioral-rules-for-each-ability), and [Section 5.2](./tillr-mechanic-escalation.md#52-escalation-and-ability-store-events-drainescalated-and-drainmechanic-action-d-mc9)). Register `drain.mechanic-action` in `event.Register` and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), add `tillr drain mechanic-logs` and `tillr drain mechanic-suite`, and bypass piece `write_scope` fences on `seat == "mechanic"`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s2
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./event ./eventcontract ./tillrdocs ./packsync && go test -C tools/tillr-drain . ./internal/mechanic ./internal/boundary ./drain -run 'TestArchitecture|Test.*Mechanic'`
- **Criteria:**
  - **c1:** `drain.mechanic-action` is registered in `event.Register` and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (`provider: "tillr-drain"`, `owner: "drain"`), recording both `"outcome": "ok"` and `"outcome": "refused"` invocations with `mechanic_run_id`, `item_id`, `ability`, `usage_in_run`, and `limit_in_run`.
  - **c2:** `tillr drain mechanic-logs` provides read-only paged inspection (`--run`, `--item`, `--proof`, `--check`, `--after-byte`, `--max-bytes <= 262144`) over `<lane-root>/*/scratch/`, `<lane-root>/.rolling/logs/`, `.tillr/loop/run-*/`, and `.tillr/heavy/` (coupled with `MS_RDONLY` mounts where `CLONE_NEWNS` is active and `CompareRunObserved` conviction on any cross-lane write).
  - **c3:** `tillr drain mechanic-suite` stages an isolated node worktree `<lane-root>/<item-id>/nodes/suite-<seq>/worktree`, enforces the `3`-invocations-per-run cap, applies `GOMAXPROCS=1` / `-p 1` per shard and `repair` vs `worker` cgroup/`nice` placement per [`gate-test-capacity.md`](../reference/gate-test-capacity.md), never writes `gate.verdict` or `refs/tillr/green`, and removes `suite-<seq>` on pass, fail, or cancellation.
  - **c4:** `seat == "mechanic"` bypasses planned-piece `write_scope` restrictions while keeping `DenyListViolation` and `MechanicBoundaryViolation` active, [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) documents `mechanic-logs` and `mechanic-suite` (`tillr-docs-check`), and `just pack-sync` passes.

### Task s4: Build `mechanic-pause`, deduplicated defect filing, splitting, and digest-guarded `restart`

Implement abilities 5, 6, and 7 of [`D-MC6`](./tillr-mechanic-escalation.md#D-MC6) ([Section 4.1](./tillr-mechanic-escalation.md#41-summary-of-the-seven-abilities-their-limits-and-their-store-records-d-mc6) and [Section 4.2](./tillr-mechanic-escalation.md#42-behavioral-rules-for-each-ability)): clearing-fact-bound `tillr drain mechanic-pause` (`"mechanic-dependency-paused"`), deduplicated `defect-*` item filing (`--filed-by mechanic --dedup-key`) + `tillr item dep --add`, direct `FileSplit` on generated/verifier-less items ([`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)) plus `split-call --by mechanic` on user items, and digest-deduplicated `tillr drain restart --role drain --by mechanic`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s3
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./eventcontract ./tillrdocs ./packsync && go test -C tools/tillr-item ./item -run 'Test.*Request|Test.*Dep|Test.*Split' && go test -C tools/tillr-drain . ./holdrules ./restart ./internal/mechanic ./drain -run 'TestArchitecture|TestContract|TestEveryReasonConstantHasAHoldRule|Test.*Mechanic|Test.*Split|Test.*Restart' && go test -C tools/tillr-view . -run 'TestWaitingEveryDrainReasonHasARule'`
- **Criteria:**
  - **c1:** `tillr drain mechanic-pause` records `drain.mechanic-pause` (registered with `drain.mechanic-pause-cleared` in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)), rejects wildcards (`"."`, `"*"`, `"**"`, empty), wall-clock timers, and `> 3` pauses/run with exit `2`, holds *only* matching dependent items under `"mechanic-dependency-paused"` (`Class = "waits on work"` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/)) while unrelated items dispatch normally, and auto-clears on the first pass where `--until-item` or `--until-check-green` holds.
  - **c2:** `tillr item request --filed-by mechanic --dedup-key <key>` coalesces against open/in-flight items sharing `dedup_key` (max `8` new items/run) and links waiters via `tillr item dep --add` ([`operator-decisions-inside-tillr.md` §5.6](./operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front)).
  - **c3:** On generated or verifier-less repair items (`fixer-main-*`, proof mechanic jobs, `defect-*`), `tillr drain split` (`FileSplit`, `<= 12` parts) splits directly by cause under [`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first); on worded user items, `tillr drain split-call --by mechanic` pins the mechanic's donor commit and routes the proposed cause-to-part map to `split-call-design` (`P3`).
  - **c4:** `tillr drain restart --role drain --by mechanic --reason <text>` refuses roles other than `drain`, refuses `already-current` binaries or duplicate `(mechanic_run_id, candidate_binary_digest)` requests with exit `2`, and files `drain.restart-request` (`requested_by: "mechanic"`) via [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go), with README docs and `yolo-packs/tillr/` synced.

### Task s5: Implement gated `mechanic-revert` through `tools/tillr-land`

Implement ability 4 (`revert-landing`) of [`D-MC6`](./tillr-mechanic-escalation.md#D-MC6) ([Section 4.1](./tillr-mechanic-escalation.md#41-summary-of-the-seven-abilities-their-limits-and-their-store-records-d-mc6) and [Section 4.2](./tillr-mechanic-escalation.md#42-behavioral-rules-for-each-ability)) per [`OQ-MC2`](./tillr-mechanic-escalation.md#OQ-MC2) Option A (designer's decision pruned under the open-question gate; owner may overturn): ordered leaf-first gated revert of `1`–`3` unproved post-green landings (including a broken fixer landing and its unproved landed dependents) in one lander transaction.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s3
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./tillrdocs ./packsync && go test -C tools/tillr-drain . ./internal/mechanic ./drain -run 'TestArchitecture|Test.*Revert|Test.*Mechanic'`
- **Criteria:**
  - **c1:** `tillr drain mechanic-revert --landing <sha>... --check <id>... --reason <text>` serializes under `revertMu` and `land.lock` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)), refuses any commit at/before `refs/tillr/green` or absent from `landings`, enforces `1` revert transaction per mechanic run, and allows ordered leaf-first revert of `1`–`3` unproved post-green landings (including a broken fixer landing and its unproved landed dependents) per [`OQ-MC2`](./tillr-mechanic-escalation.md#OQ-MC2) Option A.
  - **c2:** The inverse tree must apply cleanly on the current trunk tip and pass both the fast gate and every named `--check` before squash-landing via [`tools/tillr-land`](../../tools/tillr-land/) with `LandingIdentity`; failed checks leave trunk untouched and record `drain.mechanic-action` (`outcome: "refused"`).
  - **c3:** On land, `drain.revert` (`actor: "mechanic"`, `mechanic_run_id`) and `drain.mechanic-action` (`ability: "revert-landing"`, `outcome: "ok"`) are appended, every reverted item returns to `in-queue` (`landing-reverted`) with the diagnosis and `requiredChecks` attached, [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) is updated, and `just pack-sync` passes.

### Task s6: Wire the unified escalation-chain router and `drain.escalated` store events

Implement [`D-MC2`](./tillr-mechanic-escalation.md#D-MC2), [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3), [`D-MC4`](./tillr-mechanic-escalation.md#D-MC4), [`D-MC5`](./tillr-mechanic-escalation.md#D-MC5), and `drain.escalated` of [`D-MC9`](./tillr-mechanic-escalation.md#D-MC9) ([Section 2](./tillr-mechanic-escalation.md#2-one-unified-escalation-chain-fitted-to-the-escalation-ladder), [Section 3](./tillr-mechanic-escalation.md#3-fixed-thresholds-in-tillrtoml-and-live-readings), and [Section 5.2](./tillr-mechanic-escalation.md#52-escalation-and-ability-store-events-drainescalated-and-drainmechanic-action-d-mc9)). Connect `mechanic_readings` and active split signals in post-refusal settlement and planning so non-converging work advances deterministically along `worker -> split call -> mechanic -> design -> owner` while unrelated items continue uninterrupted.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s1, s4
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./eventcontract ./packsync && go test -C tools/tillr-drain . ./holdrules ./internal/mechanic ./drain -run 'TestArchitecture|TestContract|TestEveryReasonConstantHasAHoldRule|Test.*Escalat|Test.*Mechanic|Test.*Split' && go test -C tools/tillr-view . -run 'TestWaitingEveryDrainReasonHasARule'`
- **Criteria:**
  - **c1:** `drain.escalated` is registered in `event.Register` and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), and `"escalated-mechanic"` and `"escalated-design-from-mechanic"` (`Class = "waits on work"`) are registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/).
  - **c2:** In post-refusal settlement (`returned.go` / `repeated_ending.go`) and planning (`plan.go`), active measured split signals (`S1` at `verify-not-done`, and `S11` at `gate` once active under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) evaluate before `[mechanic]` thresholds on unsplitted user items (`worker -> split-call-design`), while `"no split"` answers, post-split parts, and generated repairs (`fixer-main-*`, `defect-*`) crossing `non_converging_refusals`, `distinct_failing_causes`, or `unproved_trunk_landings` emit `drain.escalated` and dispatch on `SeatMechanic` (`escalated-mechanic`).
  - **c3:** When a `SeatMechanic` item reaches `mechanic_refusal_limit`, hits `repeatedEnding`, or triggers `MechanicBoundaryViolation`, its latest candidate stays pinned on `refs/tillr/runs/<run_id>`, filed independent repairs keep running, `drain.escalated` (`from_stage: "mechanic"`, `to_stage: "design"`) is emitted, and the item routes to `SeatDesign` (`escalated-design-from-mechanic`) — entering `conflict-owner` only on an explicit prohibited/owner-reserved `OBSTACLE: owner` packet for that item alone.
  - **c4:** End-to-end deterministic loop tests replay split-call precedence ahead of mechanic thresholds with `"no split"` handoff to `mechanic`, the 2026-11-27 `38`-cause trunk failure routing `fixer-main-*` to `mechanic` on pass `1` while ordinary lanes keep landing unrelated items, `unproved_trunk_landings = 10` promoting an open trunk fixer to `mechanic`, and `mechanic_refusal_limit = 3` escalating to `design` with zero owner hold.
  - **c5:** Before the planner allocates an attempt on any seat but `mechanic` for an item whose seat is not `mechanic`, it computes `non_converging_refusals` with `mechanic.ComputeWith` from the same store reader it plans from (so a refusal the pass settled just before planning counts), allocates no build-seat attempt while the reading is held, and routes the item as the `c2` router decides; a planner unit test seeds an item whose last refusal reaches the threshold just before `Plan` reads and finds no build-seat attempt allocated, and `just pack-sync` and `just pack-sync-test` pass. Added 2026-12-18 by the designer from an operator-filed request ([`review-recorded-verification-evidence.md` Section 4](./review-recorded-verification-evidence.md#4-the-held-item-check-belongs-to-the-mechanic-router-d-rve4)).

### Task s7: Surface escalation rung, `mechanic_readings`, pauses, and actions in CLI and Observatory

Implement the status and UI surfaces of [`D-MC9`](./tillr-mechanic-escalation.md#D-MC9) ([Section 5.3](./tillr-mechanic-escalation.md#53-hold-rules-and-status-surfaces-d-mc9)) across `tillr drain why`, `tillr view waiting`, `tillr view status`, and Observatory (`tools/tillr-view/web`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s6
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain . ./drain -run 'TestArchitecture|TestContract|Test.*Why|Test.*Mechanic' && go test -C tools/tillr-view ./... -run 'Test.*Waiting|Test.*Status|Test.*Mechanic' && npm --prefix tools/tillr-view/web test -- --run && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** `tillr drain why` and `tillr drain why <item>` render the active 5-rung chain holder (`worker`, `split-call-design`, `mechanic`, `design (post-mechanic)`, or `owner`), the latest `drain.escalated` trigger (`threshold_name`, `reading` vs `threshold`, `"fixed by ruling R-MC1"`), live `mechanic_readings`, any `mechanic-dependency-paused` clearing fact, and `drain.mechanic-action` counts.
  - **c2:** `tillr view waiting` and `tillr view status` display mechanic pool occupancy (`mechanics: M/K running`), items queued or running on `mechanic`, and items held in `mechanic-dependency-paused` with their exact clearing mover, while keeping `tillr view alarms` clear of normal escalation states.
  - **c3:** Observatory (`tools/tillr-view/web`, `ItemRunPages.tsx`) renders the 5-rung escalation indicator, `[mechanic]` threshold gauges labeled `fixed by ruling` beside `candidate_size` (`S1`), `drain.mechanic-action` entries linked to child items/reverts/logs, and scoped dependency-pause badges, verified by Vitest tests and `just pack-sync`.

### Task s8: Enforce derived-only mechanic queue reordering

Implement the queue-reordering clause of ability 5 in [`D-MC6`](./tillr-mechanic-escalation.md#D-MC6) ([Section 4.1](./tillr-mechanic-escalation.md#41-summary-of-the-seven-abilities-their-limits-and-their-store-records-d-mc6) and [Section 4.2](./tillr-mechanic-escalation.md#42-behavioral-rules-for-each-ability)) per [`OQ-MC1`](./tillr-mechanic-escalation.md#OQ-MC1) Option A (designer's decision pruned under the open-question gate; owner may overturn).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s4
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr ./tillrdocs ./packsync && go test -C tools/tillr-drain . ./internal/mechanic ./drain -run 'TestArchitecture|Test.*Prioritize|Test.*Reorder|Test.*Mechanic'`
- **Criteria:**
  - **c1:** Locks in [`OQ-MC1`](./tillr-mechanic-escalation.md#OQ-MC1) Option A: keeps stored queue order strictly owner-owned (`tillr item dep --add` + trunk-red priority only, refusing direct queue-rank mutation commands from `TILLR_SEAT=mechanic`).
  - **c2:** Records `drain.mechanic-action` (`ability: "reorder-item"`, `"ok"` or `"refused"`) for dependency-derived blocker promotion and refused rank-mutation calls, and keeps `TestArchitecture` and `just pack-sync` green.

### Task s9: Apply the ruled `SeatMechanic` profile escalation policy

Implement the backend-profile escalation rule of [`D-MC8`](./tillr-mechanic-escalation.md#D-MC8) ([Section 5.1](./tillr-mechanic-escalation.md#51-seatmechanic-in-backend-policy-and-seat-profiles-d-mc8-oq-mc3)) once the owner rules on [`OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s2
- **Waits on questions:**
  - [`docs/design/tillr-mechanic-escalation.md#OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3) — settles whether `escalate["mechanic"]` in seat profiles is enforced empty (`[]`, single strong model per profile) or allows a multi-model `OBSTACLE: seat` climb
- **Verify:** `go test -C tools/tillr ./packsync && go test -C tools/tillr-drain . ./internal/policy ./drain -run 'TestArchitecture|Test.*Policy|Test.*Mechanic'`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) and `tillr drain policy` enforce the owner's [`OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3) ruling across active and fallback subscription profiles ([`tillr-quota-profile-switching.md`](../reference/tillr-quota-profile-switching.md)): under Option A, non-empty `escalate["mechanic"]` fails policy validation (`tillr-drain loop --check` exits `2`); under Option B, `escalate["mechanic"]` validates backend membership and climbs on `OBSTACLE: seat` before counting toward `mechanic_refusal_limit`.
  - **c2:** [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) and targeted policy tests in [`tools/tillr-drain/internal/policy`](../../tools/tillr-drain/internal/policy/) pin the ruled [`OQ-MC3`](./tillr-mechanic-escalation.md#OQ-MC3) behavior, with `yolo-packs/tillr/` synced via `just pack-sync`.
