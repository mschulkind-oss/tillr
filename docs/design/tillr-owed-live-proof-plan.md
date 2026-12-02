---
title: "An item can land owing a live-environment proof, stay visible until proved, and take its own failure back — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-owed-live-proof.md
summary: "Seven-task implementation plan (lp1–lp7) for docs/design/tillr-owed-live-proof.md: tillr-gate tier: live schema and --live runner (lp1), tillr-item live-run claim class, live_check column, landing barrier, and human/agent verdict provenance (lp2), tillr-view owed-proof and dependent-flag surfaces plus TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded (lp3), tillr-drain/internal/liverun per-environment lease, tip coalescing, failure bisection, events, CLI, and live-env-unavailable watch rule (lp4), plus three question-gated tasks for mechanical live-run verdict authority (lp5, OQ-LP1), default dependent holding vs. flagging (lp6, OQ-LP2), and closed-loop failure reopen with clean-tip revert vs. forward-only repair (lp7, OQ-LP3)."
vantage:
  status-chip: true
---

# An item can land owing a live-environment proof, stay visible until proved, and take its own failure back — implementation plan

**Design:** [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md)
**Design stamped at:** `2d055f214c10ceefaf6a1d6bc9d6a865ac707f26`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`lp1` through `lp7`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-LP1`](./tillr-owed-live-proof.md#D-LP1)–[`D-LP7`](./tillr-owed-live-proof.md#D-LP7)) translating [Section 7.4 of the parent design](./tillr-owed-live-proof.md#74-sequencing). Under [per-step question holds](./tillr-per-step-question-holds.md) and [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), tasks `lp1` through `lp4` wait on no open question (`Waits on questions: none`) and are immediately dispatchable; tasks `lp5`, `lp6`, and `lp7` wait on [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1), [`OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2), and [`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) respectively.

Sequential `After:` edges (`lp1` and `lp2` independent, `lp2 -> lp3`, `lp1, lp3 -> lp4`, `lp4 -> lp5`, `lp4 -> lp6`, `lp5, lp6 -> lp7`) keep each landing small ([Landing Principle §15](./landing-principles.md#15-land-the-smallest-functional-change)), satisfy [`D-GR32`](../reference/gate.md#result-classification) by landing `tillr-gate` `tier: "live"` support standalone first, and avoid concurrent-lane collisions across `tools/tillr-gate/`, `tools/tillr-item/`, `tools/tillr-view/`, `tools/tillr-drain/`, and `tools/tillr/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `lp3` through `lp7` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new live-runner domain logic under `tools/tillr-drain/internal/liverun/` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings (hosting the live runner inside `Loop.actors`).
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain`, `tools/tillr-gate`, or `tools/tillr-run`. `RecordVerdict` validates `live-run:<id>` evidence by reading `drain.live-run` events from `.tillr/state.db` through `store.Reader`, with zero cross-module imports.
3. **Event contract, pack mirror, Go formatting, and `tillrdocs`.** Register `drain.live-run`, `drain.live-env-error`, and `drain.live-env-ok` together in both [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) in the same commit (`lp4`). Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **Companion stamp stability.** Tasks `lp1` through `lp7` must **not** edit [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task lp1: `tillr-gate` `tier: "live"` check schema and `--live` runner

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test . -run 'Live|CheckFile|Checks|Watchdog' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) accepts `"tier": "live"`, mandatory `"environment"` matching `^[a-z0-9][a-z0-9_-]*$`, and optional `"unavailable_exit_code"` (default `75`, `EX_TEMPFAIL`), and refuses any `tier: "live"` check whose `scope != "tree"` or whose `environment` is empty or invalid ([Section 4.1](./tillr-owed-live-proof.md#41-why-a-declared-tier-live-check-class-beats-a-lane-seat), [`D-LP4`](./tillr-owed-live-proof.md#D-LP4)).
  - **c2:** [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), and [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) exclude `tier: "live"` from `--offer`, `--fast-tree`, `change-gate`, and `--heavy-tree`, selecting live checks exclusively under `tillr-gate checks --live --only <id> --head <sha> --worktree <dir> --logs <dir>` (standalone first for [`D-GR32`](../reference/gate.md#result-classification)).
  - **c3:** [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) and [`tools/tillr-gate/watchdog.go`](../../tools/tillr-gate/watchdog.go) map exit `unavailable_exit_code` (`75`), runner errors (`4`), and 60-second zero-output/zero-CPU progress stalls (`6`) to `checkresult.Unknown` while preserving `timeout_ms` as a measured target rather than a hard wall-clock kill ([Section 4.3](./tillr-owed-live-proof.md#43-environment-unavailability-versus-a-failed-proof), [`D-GR15`](../reference/gate.md#budgets-and-the-stall-watchdog)).
  - **c4:** Targeted tests in `tools/tillr-gate` verify schema validation, mode exclusion, `--live --only` execution, and `EX_TEMPFAIL` / stall `Unknown` classification; `just format` and `just pack-sync` pass.

### Task lp2: `tillr-item` `live-run` claim class, `live_check` column, landing barrier, and `human` / `agent` verdict provenance

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'LiveRun|Claim|Landed|Verdict|Evaluator' && go -C tools/tillr-loop test ./loop -run 'Verdict' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/claim_class.go`](../../tools/tillr-item/item/claim_class.go) and [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) add `ClaimLiveRun = "live-run"` and the additive `live_check TEXT NOT NULL DEFAULT ''` column on `item_criteria` (backward-compatible with pre-existing stores), and [`tools/tillr-item/item/claim.go`](../../tools/tillr-item/item/claim.go) enforces monotonic hardening `verification-only -> live-run -> owner-only` while refusing weakening or sideways moves as `claim-class-weakened` ([Section 3.1](./tillr-owed-live-proof.md#31-criterion-schema-monotonic-hardening-and-the-landing-barrier), [`D-LP1`](./tillr-owed-live-proof.md#D-LP1)).
  - **c2:** [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) relaxes `checkLandedCriteria` so an item enters `state = "landed"` when `len(criteria) > 0`, every criterion with `claim_class != "live-run"` is `done`, and no `live-run` criterion is `blocked` or `defective`; [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) skips `live-run` criteria in `tillr-loop verdict`; and [`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go) excludes `live-run` from pre-merge `judge_classes`.
  - **c3:** [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) enforces [`D-LP2`](./tillr-owed-live-proof.md#D-LP2) provenance and independence on `live-run` criteria: accepts `human` verdicts with non-empty `evidence`, accepts post-landing read-only `agent` verdicts that pass `checkIndependence` against every authoring worker run/session and cite a matching `live-run:<id>` event covering `L_sha`, and refuses pre-merge `gate.verdict.json`, worker self-judging, and (until [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1) settles in `lp5`) `actor_kind: "mechanical"` verdicts with `live-evidence-missing`, `self-judging`, or `claim-class-actor` ([Section 3.2](./tillr-owed-live-proof.md#32-who-may-record-the-proof)).
  - **c4:** Targeted tests in `tools/tillr-item` and `tools/tillr-loop` cover `ClaimLiveRun` schema migration, monotonic hardening, `checkLandedCriteria` (including zero and all `live-run` criteria), landing watermark projection across re-landings, `tillr-loop verdict` skip, and `RecordVerdict` provenance refusals; `just format` and `just pack-sync` pass.

### Task lp3: Queue-view owed-proof and dependent-flag surfaces (`tillr-view` + `holdrules` + Observatory)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** lp2
- **Creates:** `tools/tillr-view/owed_proof_test.go`, `tools/tillr-view/web/src/components/OwedProofBand.tsx`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run '^TestEveryReasonConstantHasAHoldRule$' && go -C tools/tillr-view test . -run 'TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded|TestProjectItemStateNeverInventsAnEighthState|TestWaitingEveryDrainReasonHasARule|OwedProof' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and `tools/tillr-drain/drain` export `ReasonLiveProofOwed = "live-proof-owed"` (`Class: "waits on work"`, `Where: "live"`) and `ReasonUpstreamLiveFailed = "upstream-live-failed"` (`Class: "waits on work"`, `Where: "land"`), passing `TestEveryReasonConstantHasAHoldRule` and `TestWaitingEveryDrainReasonHasARule`.
  - **c2:** [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go), [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), and [`tools/tillr-view/counts.go`](../../tools/tillr-view/counts.go) keep `ProjectItemState`'s closed seven-state vocabulary (`TestProjectItemStateNeverInventsAnEighthState`), compute sequence-watermark `ItemView.owed_proofs`, `SnapshotData.owed_proofs` (oldest-landed first), and transitive `ItemView.live_proof_flags` (`status: "owed" | "failed"`), render the **Owed live proofs** block and `[flagged: <blocker> owes live proof <criterion_id>]` annotations in `tillr-view waiting` (and `--json`), and handle older stores without `live_check` gracefully ([Section 3.3](./tillr-owed-live-proof.md#33-where-the-queue-view-shows-what-is-owed), [`D-LP3`](./tillr-owed-live-proof.md#D-LP3)).
  - **c3:** `tools/tillr-view/web/src/components/OwedProofBand.tsx`, [`tools/tillr-view/web/src/components/QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx), [`tools/tillr-view/web/src/components/FinishedBand.tsx`](../../tools/tillr-view/web/src/components/FinishedBand.tsx), and [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) render `OwedProofBand` between `NowBand` and `FinishedBand` (omitted when empty), dependent `QueueRow` chips, unsettled `FinishedBand` badges (`"landed · owes live proof (K)"` / `"landed · upstream live failed"`), and `ItemDetailPane` live-run details.
  - **c4:** `tools/tillr-view/owed_proof_test.go` implements `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` covering all four verification steps in [Section 6.2](./tillr-owed-live-proof.md#62-named-verification-test), paired with Vitest coverage for `OwedProofBand` and dependent chips; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task lp4: `tillr-drain/internal/liverun` coordinator, per-environment lease, tip coalescing, failure bisection, and `live-env-unavailable` watch rule

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** lp1, lp3
- **Creates:** `tools/tillr-drain/internal/liverun/`, `tools/tillr-watch/rules/live-env-unavailable.toml`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/liverun ./internal/storelog . -run 'LiveRun|EventContract' && go -C tools/tillr-watch test . -run 'Rules|LiveEnv' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) register `drain.live-run`, `drain.live-env-error`, and `drain.live-env-ok` in parity (`event_contract_test.go` green).
  - **c2:** `tools/tillr-drain/internal/liverun/` (with `// tillr-arch:` header in `doc.go`, hosted inside `Loop.actors` via [`tools/tillr-drain/internal/bgactors/`](../../tools/tillr-drain/internal/bgactors/) with zero new fields or mutexes on `struct Loop`) acquires an exclusive `flock` on `<root>/.tillr/loop/live/<env>/lease.lock`, checks out the target commit in detached `<lane-root>/.live/<env>/worktree`, runs `tillr-gate checks --live --only <id>` outside worker lanes, sleeps with zero spawned processes when `owed_proofs` is empty, and writes secret-scrubbed `<= 2 MiB` logs to `<root>/.tillr/loop/live-logs/<env>/<sha>-<check_id>.log` ([Section 4.2](./tillr-owed-live-proof.md#42-keeping-the-live-step-from-running-in-every-lane-at-once), [`D-LP5`](./tillr-owed-live-proof.md#D-LP5)).
  - **c3:** `internal/liverun` coalesces $k$ owed-proof landings for the same check into one tip run on the happy path, bisects $L_1 \dots L_k$ (and baseline $B_0$) in $\lceil \log_2 k \rceil$ runs under the same lease when a batched run fails (recording `attribution = "pre-existing"` and opening a `live-check-preexisting-red` episode without blaming innocent items if $B_0$ fails), and treats `EX_TEMPFAIL` (`75`), runner `error`, and `stalled` as non-verdict environment faults with `30 s`–`300 s` exponential backoff probes emitting `drain.live-env-error` / `drain.live-env-ok` ([Section 4.3](./tillr-owed-live-proof.md#43-environment-unavailability-versus-a-failed-proof)).
  - **c4:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) exposes `tillr drain live-run [--environment <E>]` to wake or run owed live checks on demand (documented in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) without a flag table), and `tools/tillr-watch/rules/live-env-unavailable.toml` opens one deduplicated episode per `environment` on `drain.live-env-error` cleared by `drain.live-env-ok`.
  - **c5:** Targeted unit tests in `tools/tillr-drain/internal/liverun` cover capacity-1 lease exclusion, coalesced happy-path batching, $\lceil \log_2 k \rceil$ failure bisection, pre-existing baseline failure attribution, `EX_TEMPFAIL` backoff/recovery, and log scrubbing; `TestArchitecture`, `eventcontract`, `just format`, and `just pack-sync` pass.

### Task lp5: Settle mechanical vs. evaluator-only verdict authority for `live-run` criteria

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** lp4
- **Waits on questions:** [`docs/design/tillr-owed-live-proof.md#OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)
- **Verify:** `go -C tools/tillr-item test ./item -run 'LiveRun|Verdict' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/liverun ./drain -run 'LiveRun.*Verdict|LiveRun.*Pass' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Wire [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) and `tools/tillr-drain/internal/liverun/` to the owner's ruling on [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1): under Option A, accept `actor_kind: "mechanical"` (`done` / `not-done` only) backed by a stored `drain.live-run` event matching `check_id`, `result`, and `covered_items` for `(item_id, L_sha)` and have `internal/liverun` record `done` directly on passing runs; under Option B, keep `mechanical` refused (`claim-class-actor`) and dispatch a post-landing read-only evaluator run carrying the `live-run:<id>` receipt and scrubbed log ([Section 3.2](./tillr-owed-live-proof.md#32-who-may-record-the-proof)).
  - **c2:** Targeted tests in `tools/tillr-item` and `tools/tillr-drain` verify the ruled verdict actor path and confirm pre-merge `gate.verdict.json` and self-judging lanes remain unconditionally refused; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task lp6: Wire default dependent holding vs. flagging while a live proof is owed

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** lp4
- **Creates:** `tools/tillr-drain/drain/live_proof_test.go`
- **Waits on questions:** [`docs/design/tillr-owed-live-proof.md#OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/lanepool ./drain -run 'TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded|LiveProofBlocker' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Implement `LiveProofBlockersPure` in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) (modeled on `UnprovedBlockersPure`) and wire it into [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) using the edge policy ruled in [`OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2) (Option A: hold `blocked_by` with `ReasonLiveProofOwed` and flag `after` without holding; Option B: flag both without holding; Option C: hold both `blocked_by` and `after`) while leaving unrelated items unaffected ([Section 3.4](./tillr-owed-live-proof.md#34-holding-versus-flagging-dependent-items-while-the-proof-is-owed)).
  - **c2:** `tools/tillr-drain/drain/live_proof_test.go` implements `TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded` proving the ruled edge policy while `live-run` is owed and immediate dispatch release once `done` is recorded; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task lp7: Closed-loop live-run failure reopen, `<run-scratch>/live.logs/` repair brief, and dependent failure reconciliation

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** lp5, lp6
- **Waits on questions:** [`docs/design/tillr-owed-live-proof.md#OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/liverun ./drain -run 'TestFailedLiveRunReopensLandedItemAndReconcilesDependents|LiveRun.*Fail|UpstreamLiveFailed' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** On an attributed live-run failure in `tools/tillr-drain/internal/liverun/` and [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), implement the ruled commit policy from [`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) (Option A: always leave $L_1$ on `main` and repair forward; Option B: cleanly revert $L_1$ and call `WithdrawVerdicts` when zero landed items depend on it, else repair forward), then in one `store.WriteTx` append `drain.live-run` (`fail`), record `not-done` on the `live-run` criterion, move the **same item** `landed -> in-queue` via `SetStateWithReceipt`, and append `drain.refusal` (`step = "live-run"`) ([Section 5.1](./tillr-owed-live-proof.md#51-effect-on-the-item-that-already-landed), [`D-LP6`](./tillr-owed-live-proof.md#D-LP6)).
  - **c2:** [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) copies the scrubbed failure log into `<run-scratch>/live.logs/<L_1>-<C>.log` and briefs the reopened item's worker (resuming its warm session when available) on current trunk tip, while [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go) escalates repeated identical normalized live failures to `design` via `repeatedEnding`.
  - **c3:** [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) reconcile all three dependent cohorts per [`D-LP7`](./tillr-owed-live-proof.md#D-LP7): queued dependents block immediately via `unmetBlocker`, in-flight dependents retain their lane work and hold before landing under `ReasonUpstreamLiveFailed`, and already-landed dependents surface `live_proof_flags` (`status: "failed"`) without mass revert and clear automatically once the upstream forward fix passes live proof at the combined tip ([Section 5.2](./tillr-owed-live-proof.md#52-effect-on-items-that-depend-on-the-failed-item)).
  - **c4:** `tools/tillr-drain/drain/live_proof_test.go` implements `TestFailedLiveRunReopensLandedItemAndReconcilesDependents` exercising the full loop (`L1` lands $\to$ live check fails $\to$ same item reopens with `<run-scratch>/live.logs/` and all three dependent cohorts reconcile $\to$ forward fix `L2` lands $\to$ live check passes $\to$ all dependents release); `TestArchitecture`, `just format`, and `just pack-sync` pass.
