---
title: "Implementation plan: driving all of tillr with any backend through scripted fakes"
status: accepted
stage: DECIDED
stage-since: 2026-11-30
updated: 2026-12-02
planning-actions: none
tags:
  - tillr
  - testing
  - backends
  - drain
  - fakes
  - scenarios
  - plan
summary: "Stages nine ordered build tasks (sf1 to sf9) implementing tillr-scripted-fakes.md: sf1 to sf4 (DialectContract validators, model.script + loopback fake provider + TILLR_BEDROCK_MOCK_URL, tillr-fake-harness + TILLR_CLAUDE_QUOTA_URL, and hermetic throwaway world + internal tillr-scenario + planned-build-happy) are built at 67e32e5576fa, unblocked tasks sf5 to sf7 remain for the other nine multi-run lifecycle scenario bundles and attended capture-backend-fixture helper, while sf8 waits on OQ-SF1 and sf9 waits on OQ-SF2."
next: "sf1 through sf4 (47835c68, c7df7835, 9f691de9, ec0b6e17, baa90e1e) are built; dispatch remaining unblocked tasks sf5 through sf7 in order; unhold and reconcile sf8 and sf9 when the owner rules on OQ-SF1 and OQ-SF2."
depends-on:
  - ./tillr-scripted-fakes.md
  - ./tillr-design-to-planning-transition.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ./landing-principles.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Implementation plan: driving all of tillr with any backend through scripted fakes

**Design stamped at:** `718cf1837f5e6e5bdf793ab058b9ef23b1435e35`

**Status:** 2026-12-02. Staged companion plan for [`tillr-scripted-fakes.md`](./tillr-scripted-fakes.md) ([`D-SF7`](./tillr-scripted-fakes.md#D-SF7), designer's sequencing decision; the owner may overturn this). Tasks `sf1` through `sf4` are built at `67e32e5576fa` (`47835c68`, `c7df7835`, `9f691de9`, `ec0b6e17`, `baa90e1e`); remaining unblocked tasks `sf5` through `sf7` depend on no open question ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)) and dispatch in order; `sf8` waits on [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and `sf9` waits on [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2), allowing `item-design-design-tillr-scripted-fakes` to rest cleanly on `question-open` until the owner rules.

> **In short.** Nine tasks (`sf1`–`sf9`) implement [§8 of `tillr-scripted-fakes.md`](./tillr-scripted-fakes.md#8-build-slices) 1-to-1 while keeping each candidate comfortably within repository file and line limits and serializing edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and `yolo-packs/tillr/`. Tasks `sf1`–`sf7` build every fake, contract validator, throwaway sandbox, internal runner, and ten-scenario suite over the common adapter set required under both options of [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2), so neither owner ruling requires rolling back completed work.

- **Start at:** [Tasks](#tasks) for the nine build slices (`sf1`–`sf9`) and [Reconciliation after the owner rules](#reconciliation-after-the-owner-rules) for how [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) map onto `sf8` and `sf9`.
- **Needs your ruling:** [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) in the parent design.
- **Reads with:** [`tillr-scripted-fakes.md`](./tillr-scripted-fakes.md), [design-to-planning transition](./tillr-design-to-planning-transition.md), [landing principles](./landing-principles.md), and [the gate reference](../reference/gate.md).

---

## Tasks

### Task sf1: Build DialectContract validators and Direction A golden-corpus and mutation tests

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement `DialectContract` validators in `tools/tillr/fakes/contracts/` (`contract.go`, `native.go`, `pi.go`, `claude.go`, `agy.go`, `muse.go`) covering `LoopbackContract` and `BedrockEventStreamContract` for `native`, `PiDialectContract` for `pi`, `ClaudeDialectContract` for `claude`, `AgyDialectContract` for `agy`, and `MuseDialectContract` for `muse` per [`tillr-scripted-fakes.md` §6.2](./tillr-scripted-fakes.md#62-two-way-dialectcontract-verification).
  - **c2:** Add `TestDialectContractsAcceptRecordedCorpus` and `TestDialectContractsRejectMutatedFixtures` in `tools/tillr/fakes/contracts/contract_test.go`, verifying every recorded stream in `tools/tillr-run/backends/{claude,pi,agy,muse}/testdata/`, shared contract fixtures in [`tools/tillr-run/contract/`](../../tools/tillr-run/contract/), and `native` loopback / `eventstream` vectors pass while structural, event-order, ID-pairing, non-JSON-line, and CRC32 mutations fail.
  - **c3:** Register `"github.com/mschulkind-oss/tillr/fakes/contracts"` `reads`/`read_tests` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), add `"tools/tillr-run/"` to [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json) `reads`, and run `go run -C tools/tillr ./cmd/pack-sync` so `TestEdgesFileHonestAndEnvRead`, `TestCheckDeclarationsCoverSelectionInputs`, and `pack-sync` pass.
- **Verify:**
  - `go test -C tools/tillr ./fakes/contracts -run '^TestDialectContracts'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf2: Build model.script engine, workspace executor, loopback fake provider, and TILLR_BEDROCK_MOCK_URL

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf1
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement the `model.script` (`record_version: 1`) parser, predicate matcher, cursor persistence, deterministic barrier files (`barriers.go`), canonical workspace tool executor (`workspace.go`), and loopback HTTP fake provider (`provider_server.go` speaking both `LoopbackProvider` SSE and AWS Bedrock binary `application/vnd.amazon.eventstream` with SigV4/bearer validation) in `tools/tillr/fakes/` per [`tillr-scripted-fakes.md` §2.2](./tillr-scripted-fakes.md#22-the-modelscript-schema) and [§2.3](./tillr-scripted-fakes.md#23-where-the-fake-sits-for-each-adapter), failing closed on unmatched turns.
  - **c2:** Wire loopback-validated `TILLR_BEDROCK_MOCK_URL` into `RunCLI` in [`tools/tillr-run/native/loop.go`](../../tools/tillr-run/native/loop.go) (`BedrockConfig.BaseURL`) sharing `isLoopbackHost` in [`tools/tillr-run/native/provider.go`](../../tools/tillr-run/native/provider.go) so any non-loopback scheme, host, or URL userinfo exits `ExitRefused` before network I/O while keeping [`TestNativeBackendEndToEndWithFakeProvider`](../../tools/tillr-drain/drain/native_e2e_test.go) untouched and green.
  - **c3:** Add `TestFakeProvider` in `tools/tillr/fakes/provider_server_test.go` and loopback refusal tests in `tools/tillr-run/native/loop_test.go` driving real `tillr-run exec` + `backends/native/run-native` over both `TILLR_NATIVE_MOCK_URL` and `TILLR_BEDROCK_MOCK_URL` across workspace tools, `call-suspends` (`land`, `obstacle`, `no_change`), `footer` mode, `repeat_call`, `quota_window`, `pause_barrier`, `stall`, and `crash`, checking every captured stream with Direction B `DialectContract`, cleaning up any shared test binary directory via `os.Exit(runTests(m))` in `TestMain` ([`tests/tillr-testmain_test.go`](../../tests/tillr-testmain_test.go)), updating [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and syncing `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./fakes -run '^TestFakeProvider'`
  - `go test -C tools/tillr-run ./native -run 'Loopback|BedrockMock'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf3: Build shared tillr-fake-harness CLI, TILLR_CLAUDE_QUOTA_URL, and Direction B parity tests

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf2
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement the `pi`, `claude`, `agy`, and `muse` dialect drivers in `tools/tillr/fakes/` (`cli_pi.go`, `cli_claude.go`, `cli_agy.go`, `cli_muse.go`) and the `tools/tillr/cmd/tillr-fake-harness` binary dispatching on `filepath.Base(os.Args[0])`, handling empty-directory `TILLR_PI_BUILDS_DIR` fallback, `pi --features`, `SIGUSR1` `pi-stop-at-gap`, subagent flags (`--subagents-model-settings`, `--agents`), and optional child-session spend files on `pi`; `--continue` deferred-marker startup probe, real `tillr-run claude-landing` stdio MCP + `PreToolUse` hook execution, and deferred session JSONL on `claude`; `--effort`-less execution on `agy`; and `muse model-profile show` preflight on `muse`.
  - **c2:** Wire loopback-validated `TILLR_CLAUDE_QUOTA_URL` into `RunQuota` / `ReadQuota` in [`tools/tillr-run/claude/quota.go`](../../tools/tillr-run/claude/quota.go) (refusing non-loopback hosts, HTTPS, redirects, and URL credentials with exit `2` while keeping `AccessToken()` header formatting active against synthetic test credentials) with unit tests in `tools/tillr-run/claude/quota_test.go`.
  - **c3:** Add `TestFakeCLI` and `TestFakeAndRecordedExtractorEquivalence` in `tools/tillr/fakes/parity_test.go` running real `run-pi`, `run-claude`, `run-agy`, and `run-muse` through `tillr-run exec` across every outcome class and asserting 100% Direction B `DialectContract` compliance plus 19-key `report.md`, `settledMonitor`, `ClassifyAttempt`, `pi-landing-call-held`, and `claude-landing held` parity against recorded fixtures, updating [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and syncing `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./fakes -run '^(TestFakeCLI|TestFakeAndRecordedExtractorEquivalence)'`
  - `go test -C tools/tillr-run ./claude -run 'Quota'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf4: Build throwaway world, hermetic isolation, seed planned-build-happy scenario, and internal tillr-scenario command

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf3
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Implement `tools/tillr/scenario/` (`world.go`, `profile.go`, `isolation.go`, `runner.go`, `assert.go`) and `tools/tillr/cmd/tillr-scenario` (`run`, `stage`, `check`, `list`) creating the throwaway world of [`tillr-scripted-fakes.md` §3.1](./tillr-scripted-fakes.md#31-layout-of-a-throwaway-world) and [§7.1](./tillr-scripted-fakes.md#71-four-mechanical-guards-ensuring-zero-live-credentials-network-or-quota) with real `tillr store init`, `tillr-loop` hooks, `config/tillr/gate-policy.json`, valid `.tillr.toml`, global-only test Git identity, `env.sh`, secret scrubbing, empty `pi-builds/`, synthetic loopback credentials, fail-closed `HTTP_PROXY`/`HTTPS_PROXY` (plus optional `CLONE_NEWNET` `lo`-only containment on Linux), `apply`/`request`/`roadmap` item intake, and `expect.events_in_order` validation against [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
  - **c2:** Author `tools/tillr/scenario/testdata/planned-build-happy/` (plus `plan-do-it-now` variant) and `tools/tillr/scenario/scenario_test.go` (`TestPlannedBuildHappy`, `TestHermeticIsolation`, `TestReadFacesOnThrowawayWorld`), running unchanged across `native`, `native-bedrock`, `pi`, `claude`, `agy`, `muse`, and `mixed` and proving that ordinary `tillr` read faces (`item`, `store`, `drain`, `run`, `view`, `watch`, `trace`) inspect `<dir>/repo` via `env.sh` while the outer repository checkout stays byte-identical.
  - **c3:** Register `"github.com/mschulkind-oss/tillr/scenario"` in `DeferredProofPackages` ([`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go)) so multi-binary scenario runs execute in heavy `go-test-tillr` without exceeding pre-merge `gate-budget`, declare all `builds`/`build_tests` and `reads`/`read_tests` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and matching `reads` in [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json), clean up shared binary scratch directories via `os.Exit(runTests(m))` in `TestMain`, and run `go run -C tools/tillr ./cmd/pack-sync`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^(TestPlannedBuildHappy|TestHermeticIsolation|TestReadFacesOnThrowawayWorld)'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go test -count=1 ./tests -run '^TestTillrScratchCleanup$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf5: Add planned-build-pieces, gate-refusal-and-repair, and item-split scenario bundles

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf4
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Author `tools/tillr/scenario/testdata/planned-build-pieces/` (including a negative out-of-scope write sub-case refused by `CheckWriteTarget` / `fenceViolationAt`), `tools/tillr/scenario/testdata/gate-refusal-and-repair/`, and `tools/tillr/scenario/testdata/item-split/` per [`tillr-scripted-fakes.md` §5](./tillr-scripted-fakes.md#5-what-scenarios-cover-beyond-a-single-run) (scenarios 2, 3, and 10) with zero `time.Sleep` or elapsed-time assertions.
  - **c2:** Add `TestScenarioPieces`, `TestScenarioGateRefusal`, and `TestScenarioItemSplit` in `tools/tillr/scenario/workflows_test.go`, running core smoke scenario `gate-refusal-and-repair` across all five adapters plus `mixed` (verifying `call.offered` -> `call.answered` -> `call.landed` on the same `session_id` for `call-suspends` and `drain.refusal` -> `land.landing` for `footer`) and running `planned-build-pieces` and `item-split` across active adapters (`native`, `pi`, `claude`, `mixed`).
  - **c3:** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) `build_tests`/`read_tests` for the new `TestScenario*` functions and sync `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^TestScenario(Pieces|GateRefusal|ItemSplit)$'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf6: Add trunk-proof-revert-and-reland, trunk-fixer-and-inherited-pass, and conflict-repair scenario bundles

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf5
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Author `tools/tillr/scenario/testdata/trunk-proof-revert-and-reland/`, `tools/tillr/scenario/testdata/trunk-fixer-and-inherited-pass/`, and `tools/tillr/scenario/testdata/conflict-repair/` per [`tillr-scripted-fakes.md` §5](./tillr-scripted-fakes.md#5-what-scenarios-cover-beyond-a-single-run) (scenarios 4, 5, and 9) using barrier files under `<dir>/fake-state/barriers/` and zero `time.Sleep` or elapsed-time assertions.
  - **c2:** Add `TestScenarioTrunkProofRevert`, `TestScenarioTrunkFixer`, and `TestScenarioConflictRepair` in `tools/tillr/scenario/landing_lifecycle_test.go`, proving `SuperviseHeavyProof` culprit bisection + `revert-main-<sha12>` + repair re-land, `pass-inherited` + `fixer-gate --only` + `trunk-already-red` unblock, and two-lane `squash-conflict` rebase/merge repair across active adapters (`native`, `pi`, `claude`, `mixed`).
  - **c3:** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) `build_tests`/`read_tests` for the new `TestScenario*` functions and sync `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^TestScenario(TrunkProofRevert|TrunkFixer|ConflictRepair)$'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf7: Add restart and quota scenario bundles and attended capture-backend-fixture utility

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf6
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Author `tools/tillr/scenario/testdata/restart-mid-run/`, `tools/tillr/scenario/testdata/restart-during-trunk-proof/`, and `tools/tillr/scenario/testdata/quota-pause-and-resume/` (including the `quota-profile-switch` multi-profile variant) per [`tillr-scripted-fakes.md` §5](./tillr-scripted-fakes.md#5-what-scenarios-cover-beyond-a-single-run) (scenarios 6, 7, and 8) using barrier files and explicit `--now` / fake quota updates with zero `time.Sleep` or elapsed-time assertions.
  - **c2:** Add `TestScenarioRestartMidRun` (running across all five adapters + `mixed` to prove `stops-at-a-gap`, `stops-where-it-stands`, and `cannot-resume`), `TestScenarioRestartDuringTrunkProof`, and `TestScenarioQuotaPauseAndResume` (asserting `backend_windows`, `backend_quota`, `quota_pauses`, and `drain.profile-switched` across active adapters) in `tools/tillr/scenario/daemon_lifecycle_test.go`.
  - **c3:** Implement the manual-only `tools/tillr/cmd/capture-backend-fixture` helper (`main.go`, `main_test.go`) per [`tillr-scripted-fakes.md` §6.3](./tillr-scripted-fakes.md#63-attended-fixture-refresh-tool-when-a-real-cli-or-api-version-moves) refusing execution unless `--attended-live-capture` is passed explicitly and scrubbing paths, usernames, hostnames, and tokens, update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and sync `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^TestScenario(Restart|Quota)'`
  - `go test -C tools/tillr ./cmd/capture-backend-fixture`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf8: Wire operator entry point for the throwaway scenario runner

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf4
- **Waits on questions:**
  - [`docs/design/tillr-scripted-fakes.md#OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) — chooses between a repository-internal `.justfile` recipe (`just tillr-scenario ...`, Option A) and a public face on the installed `tillr` CLI (`tillr scenario ...`, Option B)
- **Criteria:**
  - **c1:** Under Option A of [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1), add a `tillr-scenario *args` recipe to `.justfile` invoking `go run -C tools/tillr ./cmd/tillr-scenario` and document `run`, `stage`, `check`, and `list` workflows in `tools/tillr/scenario/README.md` while keeping `tillr`'s public noun list in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) unchanged; under Option B, wire `tillr scenario` (`run`, `stage`, `check`, `list`) into `tools/tillr-cli`, `yolo-packs/tillr`, and [`tools/tillr/tillrdocs/`](../../tools/tillr/tillrdocs/tillrdocs.go) `--help` / documentation checks.
  - **c2:** Verify the ruled one-command entry point end to end (`list` plus staging and checking `planned-build-happy`) and run `go run -C tools/tillr ./cmd/pack-sync` if any `tools/tillr*` file changed.
- **Verify:**
  - `go test -C tools/tillr ./cmd/tillr-scenario ./tillrdocs`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf9: Finalize heavy-gate lifecycle matrix scope for agy and parked muse

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf7
- **Waits on questions:**
  - [`docs/design/tillr-scripted-fakes.md#OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) — chooses between path-triggered `agy`/`muse` expansion beyond the 3 core smoke scenarios (Option A) and running all 10 lifecycle scenarios across all 5 adapters unconditionally on every heavy proof (Option B)
- **Criteria:**
  - **c1:** Implement `tools/tillr/scenario/matrix_policy.go` (plus unit tests) implementing the owner's [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) ruling: under Option A, keep `DialectContract` plus the 3 core smoke scenarios (`planned-build-happy`, `gate-refusal-and-repair`, `restart-mid-run`) unconditional across all 5 adapters and expand the remaining 7 scenarios onto `agy` or `muse` automatically when `tools/tillr-run/backends/agy/` or `tools/tillr-run/backends/muse/` has changed (or when `TILLR_SCENARIO_FULL_MATRIX=1` is set); under Option B, include `agy` and `muse` unconditionally across all compatible scenarios in `workflows_test.go`, `landing_lifecycle_test.go`, and `daemon_lifecycle_test.go`.
  - **c2:** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) if test names or read edges changed and run `go run -C tools/tillr ./cmd/pack-sync`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^TestMatrixPolicy'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

---

## Reconciliation after the owner rules

| Open question | Ruling | Effect on staged tasks |
| :--- | :--- | :--- |
| [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) | **Option A** *(designer's lean)* | Unhold `sf8` on the `.justfile` + `tools/tillr/scenario/README.md` branch; `sf1`–`sf7` unchanged |
| [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) | **Option B** | Unhold `sf8` on the `tools/tillr-cli` + `yolo-packs/tillr` + `tillrdocs` branch; `sf1`–`sf7` unchanged |
| [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) | **Option A** *(designer's lean)* | Unhold `sf9` on path-triggered `backends/{agy,muse}/` expansion over the 7 non-smoke scenarios; `sf1`–`sf7` unchanged |
| [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) | **Option B** | Unhold `sf9` to add `agy` and `muse` unconditionally across the remaining 7 lifecycle scenarios; `sf1`–`sf7` unchanged |
