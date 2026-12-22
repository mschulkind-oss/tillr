---
title: "Implementation plan: driving all of tillr with any backend through scripted fakes"
status: accepted
stage: DECIDED
stage-since: 2026-11-30
updated: 2026-12-22
planning-actions: none
tags:
  - tillr
  - testing
  - backends
  - drain
  - fakes
  - scenarios
  - plan
summary: "Stages nine ordered build tasks (sf1 to sf9) implementing tillr-scripted-fakes.md: sf1 to sf4 (DialectContract validators, model.script + loopback fake provider + TILLR_BEDROCK_MOCK_URL, tillr-fake-harness + TILLR_CLAUDE_QUOTA_URL, and hermetic throwaway world + internal tillr-scenario + planned-build-happy) are built, with sf3 retired from active dispatch via designer reconciliation (D-SF8) and sf4 c3 superseded under D-SF9 to replace the nonexistent pack-sync command spelling, and all remaining tasks sf5 to sf9 are unblocked (Waits on questions: none) after OQ-SF1 (Option A) and OQ-SF2 (Option A) were pruned under the open-question gate."
next: "sf1 through sf4 (47835c68, c7df7835, 9f691de9, ec0b6e17, baa90e1e) are built (sf3 retired via Cancelled by ruling under D-SF8; sf4 c3 superseded under D-SF9 to return sf4 to the queue); dispatch remaining unblocked tasks in After: order (all Waits on questions: none after OQ-SF1 and OQ-SF2 were pruned as Option A designer's decisions)."
depends-on:
  - ./tillr-scripted-fakes.md
  - ../reference/tillr-design-to-planning-transition.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ./landing-principles.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Implementation plan: driving all of tillr with any backend through scripted fakes

**Tree verified at:** `316e7ca87421` (2026-12-22; `sf3` verified at `ad67c2bb768d`; originally verified at `fc53aecaf904` on 2026-12-03)

**Status:** 2026-12-22. Staged companion plan for [`tillr-scripted-fakes.md`](./tillr-scripted-fakes.md) ([`D-SF7`](./tillr-scripted-fakes.md#D-SF7), [`D-SF8`](./tillr-scripted-fakes.md#D-SF8), [`D-SF9`](./tillr-scripted-fakes.md#D-SF9), designer's decisions; the owner may overturn any of them). Tasks `sf1` through `sf4` are built (`47835c68`, `c7df7835`, `9f691de9`, `ec0b6e17`, `baa90e1e`), with `sf3` retired from active dispatch under [`D-SF8`](./tillr-scripted-fakes.md#D-SF8) so it does not re-queue a no-op build and `sf4` `c3` (along with the matching `pack-sync` spellings in `sf1`, `sf8`, and `sf9`) superseded under [`D-SF9`](./tillr-scripted-fakes.md#D-SF9); all remaining tasks `sf5` through `sf9` declare `Waits on questions: none` and dispatch in `After:` order after [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) (Option A) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) (Option A) were pruned on 2026-12-02 as designer's decisions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

> **In short.** Nine tasks (`sf1`–`sf9`) implement [§8 of `tillr-scripted-fakes.md`](./tillr-scripted-fakes.md#8-build-slices) 1-to-1 while keeping each candidate comfortably within repository file and line limits and serializing edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and `yolo-packs/tillr/`. Tasks `sf1`–`sf4` are built; `sf5`–`sf9` are all unblocked under Option A of [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2).

- **Start at:** [Tasks](#tasks) for the nine build slices (`sf1`–`sf9`) and [Reconciliation after the owner rules](#reconciliation-after-the-owner-rules) for how [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) Option A apply to `sf8` and `sf9`.
- **Awaits your review:** pruned open-question decisions [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) and [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) (Option A) in the parent design; the owner may overturn either.
- **Reads with:** [`tillr-scripted-fakes.md`](./tillr-scripted-fakes.md), [design-to-planning transition](../reference/tillr-design-to-planning-transition.md), [landing principles](./landing-principles.md), and [the gate reference](../reference/gate.md).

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
  - **c3:** Register `"github.com/mschulkind-oss/tillr/fakes/contracts"` `reads`/`read_tests` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), add `"tools/tillr-run/"` to [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json) `reads`, and sync the pack mirror with `just pack-sync` (`go run -C tools/tillr ./cmd/pack-mirror --sync .`) so `TestEdgesFileHonestAndEnvRead`, `TestCheckDeclarationsCoverSelectionInputs`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass.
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
  - **c1:** Implement the `model.script` (`record_version: 1`) parser, predicate matcher, cursor persistence, deterministic barrier files (`barriers.go`), canonical workspace tool executor (`workspace.go`), and loopback HTTP fake provider (`provider_server.go` speaking both `LoopbackProvider` SSE and AWS Bedrock binary eventstream with SigV4/bearer validation) in `tools/tillr/fakes/` per [`tillr-scripted-fakes.md` §2.2](./tillr-scripted-fakes.md#22-the-modelscript-schema) and [§2.3](./tillr-scripted-fakes.md#23-where-the-fake-sits-for-each-adapter), failing closed on unmatched turns.
  - **c2:** Wire loopback-validated `TILLR_BEDROCK_MOCK_URL` into `RunCLI` in [`tools/tillr-run/native/loop.go`](../../tools/tillr-run/native/loop.go) (`BedrockConfig.BaseURL`) sharing `isLoopbackHost` in [`tools/tillr-run/native/provider.go`](../../tools/tillr-run/native/provider.go) so any non-loopback scheme, host, or URL userinfo exits `ExitRefused` before network I/O while keeping [`TestNativeBackendEndToEndWithFakeProvider`](../../tools/tillr-drain/drain/native_e2e_test.go) untouched and green.
  - **c3:** Add `TestFakeProvider` in `tools/tillr/fakes/provider_server_test.go` and loopback refusal tests in `tools/tillr-run/native/loop_test.go` driving real `tillr-run exec` + `backends/native/run-native` over both `TILLR_NATIVE_MOCK_URL` and `TILLR_BEDROCK_MOCK_URL` across workspace tools, `call-suspends` (`land`, `obstacle`, `no_change`), `footer` mode, `repeat_call`, `quota_window`, `pause_barrier`, `stall`, and `crash`, checking every captured stream with Direction B `DialectContract`, cleaning up any shared test binary directory via `os.Exit(runTests(m))` in `TestMain` ([`tests/tillr-testmain_test.go`](../../tests/tillr-testmain_test.go)), updating [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and syncing `yolo-packs/tillr/`.
- **Verify:**
  - `go test -C tools/tillr ./fakes -run '^TestFakeProvider'`
  - `go test -C tools/tillr-run ./native -run 'Loopback|BedrockMock'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf3: Build shared tillr-fake-harness CLI, TILLR_CLAUDE_QUOTA_URL, and Direction B parity tests

Already implemented and verified on trunk at `ad67c2bb768d` (landed in `9f691de9`, `feat(tillr/fakes): add shared fake CLI harness, TILLR_CLAUDE_QUOTA_URL, and parity tests`, and evolved across `1b393999`, `340f0b6f`, `e2cec3cc`, and `4408bf52`): [`tools/tillr/cmd/tillr-fake-harness/main.go`](../../tools/tillr/cmd/tillr-fake-harness/main.go) delegates to `fakes.RunCLI` in [`tools/tillr/fakes/cli_common.go`](../../tools/tillr/fakes/cli_common.go) dispatching on `filepath.Base(prog)` to `runPiCLI` ([`cli_pi.go`](../../tools/tillr/fakes/cli_pi.go)), `runClaudeCLI` ([`cli_claude.go`](../../tools/tillr/fakes/cli_claude.go)), `runAgyCLI` ([`cli_agy.go`](../../tools/tillr/fakes/cli_agy.go)), and `runMuseCLI` ([`cli_muse.go`](../../tools/tillr/fakes/cli_muse.go)); `ValidateQuotaMockURL`, `ReadQuota`, and `RunQuota` in [`tools/tillr-run/claude/quota.go`](../../tools/tillr-run/claude/quota.go) enforce loopback-only `TILLR_CLAUDE_QUOTA_URL` with unit tests in [`tools/tillr-run/claude/quota_test.go`](../../tools/tillr-run/claude/quota_test.go); `TestFakeCLI` and `TestFakeAndRecordedExtractorEquivalence` in [`tools/tillr/fakes/parity_test.go`](../../tools/tillr/fakes/parity_test.go) prove Direction B `DialectContract` and extractor/monitor parity; and [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and the pack mirror under `yolo-packs/tillr/files/local/share/tillr/` are in sync. Note that `1b393999` later replaced `TILLR_PI_BUILDS_DIR` in [`tools/tillr-run/backends/pi/pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) with `PI_HARNESS_BIN` / `PATH`, `340f0b6f` added `--input-format text` on `agy`, `e2cec3cc` added yolo broker preference in `ReadQuota` when `TILLR_CLAUDE_QUOTA_URL` is unset, and `4408bf52` updated fake Pi session transcript layout. Retired from active dispatch via designer reconciliation ([`D-SF8`](./tillr-scripted-fakes.md#D-SF8)) in response to `conflict-run-item-tillr-scripted-fakes-sf3-a1-n1` so no no-op build is dispatched.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf2
- **Cancelled by ruling:** `docs/design/tillr-scripted-fakes.md#D-SF8` - designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) already landed on trunk in `9f691de9` (and remain satisfied on `ad67c2bb768d`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Satisfied on trunk (`9f691de9`, updated across `1b393999`, `340f0b6f`, and `4408bf52`): `fakes.RunCLI` ([`tools/tillr/fakes/cli_common.go`](../../tools/tillr/fakes/cli_common.go)) and [`tools/tillr/cmd/tillr-fake-harness/main.go`](../../tools/tillr/cmd/tillr-fake-harness/main.go) dispatch on `filepath.Base(os.Args[0])` to `runPiCLI` ([`tools/tillr/fakes/cli_pi.go`](../../tools/tillr/fakes/cli_pi.go), parsing `--features`, `--subagents-model-settings`, `--agents`, handling `SIGUSR1` `pi-stop-at-gap` and child-session spend files, with `1b393999` replacing `TILLR_PI_BUILDS_DIR` by `PI_HARNESS_BIN`/`PATH` in [`tools/tillr-run/backends/pi/pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh)), `runClaudeCLI` ([`tools/tillr/fakes/cli_claude.go`](../../tools/tillr/fakes/cli_claude.go), handling `--continue`, real `claude-landing` stdio MCP + `PreToolUse` hooks, and deferred session JSONL), `runAgyCLI` ([`tools/tillr/fakes/cli_agy.go`](../../tools/tillr/fakes/cli_agy.go), refusing `--effort`), and `runMuseCLI` ([`tools/tillr/fakes/cli_muse.go`](../../tools/tillr/fakes/cli_muse.go), handling `model-profile show` preflight).
  - **c2:** Satisfied on trunk (`9f691de9`, updated in `e2cec3cc`): `ValidateQuotaMockURL`, `ReadQuota`, and `RunQuota` in [`tools/tillr-run/claude/quota.go`](../../tools/tillr-run/claude/quota.go) enforce loopback-only `http` `TILLR_CLAUDE_QUOTA_URL` (refusing non-loopback hosts, HTTPS, redirects, and URL userinfo with exit `2` while keeping `AccessToken()` bearer header formatting active), verified by `TestRunQuotaUsesLoopbackMockURLWithAccessTokenHeader` and `TestRunQuotaRefusesNonLoopbackHTTPSCredentialsAndRedirectsWithExit2` in [`tools/tillr-run/claude/quota_test.go`](../../tools/tillr-run/claude/quota_test.go).
  - **c3:** Satisfied on trunk (`9f691de9`): `TestFakeCLI` and `TestFakeAndRecordedExtractorEquivalence` in [`tools/tillr/fakes/parity_test.go`](../../tools/tillr/fakes/parity_test.go) run real `run-pi`, `run-claude`, `run-agy`, and `run-muse` through `tillr-run exec` across outcome classes, asserting Direction B `DialectContract` compliance on non-truncated captures (with `agy/crash` asserting `AgyDialectContract.Validate` rejects truncated JSON and `agy/truncated` setting `skipContract: true`), 19-key `report.md` header and result parity, `settledMonitor` (`settled-idle` / `provider-error`), `classifyParity` outcome-class equivalence, `pi-landing-call-held`, and `claude-landing held`; `"github.com/mschulkind-oss/tillr/fakes"` is registered in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and mirrored under `yolo-packs/tillr/files/local/share/tillr/`.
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
  - **c3:** Register `"github.com/mschulkind-oss/tillr/scenario"` in `DeferredProofPackages` ([`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go)) so multi-binary scenario runs execute in heavy `go-test-tillr` without exceeding pre-merge `gate-budget`, declare all `builds`/`build_tests` and `reads`/`read_tests` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and matching filesystem `reads` paths (such as `tools/tillr/`) in [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json), clean up shared binary scratch directories via `os.Exit(runTests(m))` in `TestMain`, and sync the pack mirror with `just pack-sync` (`go run -C tools/tillr ./cmd/pack-mirror --sync .`) verified by `go run -C tools/tillr ./cmd/pack-sync-check` (superseding the nonexistent `"go run -C tools/tillr ./cmd/pack-sync"` command spelling per [`D-SF9`](./tillr-scripted-fakes.md#D-SF9)).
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
- **Creates:** `tools/tillr/scenario/testdata/planned-build-pieces/`, `tools/tillr/scenario/testdata/gate-refusal-and-repair/`, `tools/tillr/scenario/testdata/item-split/`, `tools/tillr/scenario/workflows_test.go`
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
- **Creates:** `tools/tillr/scenario/testdata/trunk-proof-revert-and-reland/`, `tools/tillr/scenario/testdata/trunk-fixer-and-inherited-pass/`, `tools/tillr/scenario/testdata/conflict-repair/`, `tools/tillr/scenario/landing_lifecycle_test.go`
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
- **Creates:** `tools/tillr/scenario/testdata/restart-mid-run/`, `tools/tillr/scenario/testdata/restart-during-trunk-proof/`, `tools/tillr/scenario/testdata/quota-pause-and-resume/`, `tools/tillr/scenario/daemon_lifecycle_test.go`, `tools/tillr/cmd/capture-backend-fixture/`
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
- **Waits on questions:** none
- **Creates:** `tools/tillr/scenario/README.md`
- **Criteria:**
  - **c1:** Under [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) Option A (designer's decision; owner may overturn), add a `tillr-scenario *args` recipe to `.justfile` invoking `go run -C tools/tillr ./cmd/tillr-scenario` and document `run`, `stage`, `check`, and `list` workflows in `tools/tillr/scenario/README.md` while keeping `tillr`'s public noun list in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) unchanged.
  - **c2:** Verify the one-command entry point end to end (`just tillr-scenario list` plus staging and checking `planned-build-happy`), sync the pack mirror with `just pack-sync` (`go run -C tools/tillr ./cmd/pack-mirror --sync .`) if any `tools/tillr*` file changed, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.
- **Verify:**
  - `go test -C tools/tillr ./cmd/tillr-scenario ./tillrdocs`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

### Task sf9: Finalize heavy-gate lifecycle matrix scope for agy and parked muse

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sf7
- **Waits on questions:** none
- **Creates:** `tools/tillr/scenario/matrix_policy.go`, `tools/tillr/scenario/matrix_policy_test.go`
- **Criteria:**
  - **c1:** Implement `tools/tillr/scenario/matrix_policy.go` (plus unit tests in `tools/tillr/scenario/matrix_policy_test.go`) per [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) Option A (designer's decision; owner may overturn): keep `DialectContract` plus the 3 core smoke scenarios (`planned-build-happy`, `gate-refusal-and-repair`, `restart-mid-run`) unconditional across all 5 adapters and expand the remaining 7 scenarios onto `agy` or `muse` automatically when `tools/tillr-run/backends/agy/` or `tools/tillr-run/backends/muse/` has changed (or when `TILLR_SCENARIO_FULL_MATRIX=1` is set).
  - **c2:** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) if test names or read edges changed, sync the pack mirror with `just pack-sync` (`go run -C tools/tillr ./cmd/pack-mirror --sync .`), and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.
- **Verify:**
  - `go test -C tools/tillr ./scenario -run '^TestMatrixPolicy'`
  - `go test -C tools/tillr-gate ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs)$'`
  - `go run -C tools/tillr ./cmd/pack-sync-check`

---

## Reconciliation after the owner rules

| Open question | Ruling | Effect on staged tasks |
| :--- | :--- | :--- |
| [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) | **Option A** *(active designer's decision, pruned 2026-12-02; owner may overturn)* | `sf8` unblocked on the `.justfile` + `tools/tillr/scenario/README.md` branch; `sf1`–`sf7` unchanged |
| [`OQ-SF1`](./tillr-scripted-fakes.md#OQ-SF1) | **Option B** *(if owner overturns)* | Re-scope `sf8` onto the `tools/tillr-cli` + `yolo-packs/tillr` + `tillrdocs` branch; `sf1`–`sf7` unchanged |
| [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) | **Option A** *(active designer's decision, pruned 2026-12-02; owner may overturn)* | `sf9` unblocked on path-triggered `backends/{agy,muse}/` expansion over the 7 non-smoke scenarios; `sf1`–`sf7` unchanged |
| [`OQ-SF2`](./tillr-scripted-fakes.md#OQ-SF2) | **Option B** *(if owner overturns)* | Re-scope `sf9` to add `agy` and `muse` unconditionally across the remaining 7 lifecycle scenarios; `sf1`–`sf7` unchanged |
