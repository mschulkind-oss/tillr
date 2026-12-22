---
title: "Obstacle schema rejections, kind=trunk obstacle routing, and the retry circuit breaker"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - run
  - obstacle
  - circuit-breaker
  - trunk
  - design
summary: "Settles how obstacle format rejections and valid kind=trunk obstacles interact with the OQ-QB5 retry circuit breaker: in-turn rejection of pure prose in obstacle.checks, a distinct settlement refusal step (obstacle-invalid) with a bounded one-grace acquittal per generation, base-replay and trunk-fixer routing for filed-request kind=trunk obstacles when replay is configured, and circuit-breaker acquittal for confirmed non-fault trunk-obstacle returns."
depends-on:
  - ./drain-quota-burn-and-scope-controls.md#OQ-QB5
  - ../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner
  - ../reference/heavy-gate-decoupling-and-release-mode.md#2-normal-mode-decoupled-heavy-failures-and-obstacle-routing
  - ./operator-decisions-inside-tillr.md
  - ./trunk-repair-builder-obstacles.md
vantage:
  status-chip: true
---

# Obstacle schema rejections, `kind=trunk` obstacle routing, and the retry circuit breaker

**Status:** 2026-12-22. Accepted (`stage: DECIDED`, zero open questions). Ground truth verified on `3537bed9b836829a43a22f16795490721fc858ee`. Nothing in `D-OBR1` through `D-OBR4` is built yet. Every decision below is a **designer's decision from an operator request** (not an owner ruling; the owner may overturn any of them) that operates strictly within the owner's standing rulings in [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) and [Operating rulings](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner).

> **In short.** On `3537bed9b836829a43a22f16795490721fc858ee`, the `obstacle` tool schemas accept any non-empty string for `checks`, so pure prose parks and ends the run before settlement classifies it as `TrunkObstacleInvalid` and charges a generic `no-op` failure against the [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) retry circuit breaker. Meanwhile, filed requests reporting a valid `kind=trunk` obstacle skip base replay and `routeTrunkFixer` in `triage.RouteObstacle`, falling through to an unacquitted `obstacle-trunk` hold, and several confirmed non-fault trunk-obstacle returns (`RepairedAt`, decoupled heavy checks under `D-HGD2`, open-test-fix holds) still record `no-op` or consume attempt slots. This document settles four bounded designer decisions (`D-OBR1`–`D-OBR4`) that fix both defects without weakening [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 4-failed-attempt / 15M-token ceiling.

**Reads with:** [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md), [Operating rulings](../reference/operating-rulings.md), [Heavy gate decoupling and release mode](../reference/heavy-gate-decoupling-and-release-mode.md), [Operator decisions inside tillr](./operator-decisions-inside-tillr.md), [Trunk-repair builder obstacles](./trunk-repair-builder-obstacles.md), and [Ending metadata and partial spend](./ending-metadata-and-partial-spend.md).

---

## 1. Ground truth on `3537bed9b836829a43a22f16795490721fc858ee`

Inspection of `tools/tillr-run` and `tools/tillr-drain` on `3537bed9b836829a43a22f16795490721fc858ee` establishes six facts that separate what is already built from what is broken:

1. **Tool JSON schemas do not reject prose in `obstacle.checks`.** `endingToolDefinitions` in [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), `obstacle` in [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), and the shared runtime validator `validateObstacle` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) (plus `validateObstacleArgs` in [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)) declare `checks` as a plain string and require only non-blank `checks` and `base` for `kind == "trunk"`. Local call-time rejections (`*claude.RefusalError` in Go, rejected promise in Pi) return an in-turn tool error without ending the run or burning a circuit-breaker attempt, recording only `run.ending-call-failed` telemetry in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go).
2. **Prose in `obstacle.checks` fails at settlement as `RefusalNoOp`, which burns a breaker attempt.** Because `validateObstacle` and `validateObstacleArgs` accept prose, the obstacle call parks `landing-offer.json` and ends the run. At settlement, `ClassifyTrunkObstacle` in [`tools/tillr-drain/internal/triage/obstacle_hold.go`](../../tools/tillr-drain/internal/triage/obstacle_hold.go) classifies `CHECKS` entries: `splitTrunkCheckEntry` (shipped in `9b912815`) already accepts a known trunk proof check ID followed by trailing prose (`TrunkObstacleProofChecks`), while prose that does not begin with a known proof check ID (or names an unknown check ID or non-proof gate check) classifies as `TrunkObstacleInvalid`. Both `RouteObstacle` in [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) and `Loop.recordObstacleHold` in [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) reject `TrunkObstacleInvalid` with `RefusalNoOp` (`step: "no-op"`). In [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), `ReadCircuitBreakerStatesForItems` marks every non-exempt non-empty refusal step (`case step != ""`) as `Failed: true`, charging both `FailedAttempts` and `TotalAttempts`.
3. **There is no `trunk-repair` seat; confirmed trunk obstacles route to express build-seat fixers (`fixer-*`).** On non-request items, `RouteObstacle` replays proof checks on the run's base via `ReplayTrunkChecks` (`Loop.trunkAlreadyRed`). When confirmed red, `Loop.acquitRedWithPaths` ([`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)) calls `Loop.routeTrunkFixer` to open or attach an express build-seat trunk fixer (`fixer-*`, `TrunkFixerSeat = item.SeatBuild` in [`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go)), records `drain.refusal` with `step: "trunk-already-red"` (`RefusalTrunkAlreadyRed`), and moves the reporting item to `StateBlocked` waiting on `item:<fixerID>`.
4. **Confirmed `trunk-already-red` already bypasses and is acquitted by the circuit breaker on non-request items.** `RouteObstacle` runs during settlement before the planner inspects `circuitBreakerTripped`. `ReadCircuitBreakerStatesForItems` acquits `step == "trunk-already-red"` (`Failed: false, Acquitted: true`), so `EvaluateCircuitBreaker` excludes its failed-attempt count, total-attempt slot, and tokens. In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `planner.decide` checks `p.isBlocked(item, edges)` before `p.circuitBreakerTripped(item.ItemID)`.
5. **Filed requests skip base replay and `routeTrunkFixer` on `kind=trunk`.** In `RouteObstacle` ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)), when `isRequest` is true (`!IsGeneratedItem && HasRequestWords`), any `ObstacleTrunk` whose checks are not all decoupled heavy post-merge checks returns `Handled: false`. `Loop.reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) then routes it to `Loop.recordObstacleHold` ([`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)), which records an `obstacles.HeldKind` (`obstacle-trunk`) hold without replaying on base, without opening or attaching a trunk fixer via `routeTrunkFixer`, and without recording `step: "trunk-already-red"` acquittal.
6. **Three additional non-fault trunk-obstacle outcomes are currently unacquitted.** In `RouteObstacle`, a check red on the run's old base but already repaired at trunk tip (`reading.RepairedAt != ""`) and a decoupled heavy-only post-merge check (`allHeavy`, which [`D-HGD2`](../reference/heavy-gate-decoupling-and-release-mode.md#2-normal-mode-decoupled-heavy-failures-and-obstacle-routing) requires returning uncounted) both call `returnToWorker` with `RefusalNoOp` (`Failed: true`). Likewise, `HoldForOpenTestFix` and a valid proof-check `obstacles.HeldKind` (`obstacle-trunk`) hold record no acquittal marker, so they still consume `TotalAttempts` in `EvaluateCircuitBreaker`.

---

## 2. Why standing rulings decide this with zero open questions

Under [the open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions is preferred when standing rulings and standard engineering prune every alternative:

- [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) (owner ruling, 2026-12-07; amended 2026-12-18) sets the per-item circuit breaker at 4 failed attempts or 15M cumulative tokens escalating to `whale`, with the explicit forbidden behavior *"never loop past the circuit-breaker ceiling without escalating"* ([Section 6](./drain-quota-burn-and-scope-controls.md#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness)), and [operating ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) confirms tripped breakers route to `whale`.
- That ruling prunes two unsafe readings immediately:
  1. **Unboundedly exempting settlement-time invalid-obstacle refusals** would let a worker emitting varying malformed obstacle calls loop past 4 failed attempts without escalating.
  2. **Allowing an unconfirmed `kind=trunk` claim** (whose checks pass on base replay) to bypass the circuit breaker would let any failing candidate escape [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) by declaring `kind=trunk`.
- Conversely, rejecting malformed `obstacle.checks` prose **in-turn** before parking a run, granting at most **one** bounded settlement-time obstacle-format grace per generation (while still counting tokens toward 15M and keeping `IdenticalRepeat` active), routing filed requests' `kind=trunk` obstacles through base replay and `routeTrunkFixer` when replay is configured, and acquitting confirmed non-fault trunk-obstacle returns uphold [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) without altering any owner ruling.

No owner open question is needed.

---

## 3. Settled contract (`D-OBR1`–`D-OBR4`)

### 3.1 In-turn `obstacle.checks` validation (`D-OBR1`)

*Designer's decision (`D-OBR1`, from an operator request; not an owner ruling, and the owner may overturn it).*

Prevent pure natural-language prose in `obstacle.checks` from parking `landing-offer.json` and terminating a run:

1. **Keep provider-compatible JSON schemas.** Retain top-level `required: ["kind"]`, closed `kind` enum, `additionalProperties: false`, and string `checks` in `endingToolDefinitions` ([`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)) and `obstacle` ([`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)) (avoiding top-level `oneOf`/`anyOf`/`if`/`then`). Clarify the `checks` property description in both schemas to specify comma- or newline-separated trunk check IDs (exact gate check IDs or plain failing commands outside gate checks, not narrative prose).
2. **Reject obvious prose at call time in both Go and Pi validators.** Add a shared language-agnostic syntax guard for `kind == "trunk"` in `validateObstacle` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), invoked by both Claude MCP and Native via `BuildEndingOffer`) and parity-matched in `validateObstacleArgs` ([`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)):
   - Split `checks` on commas and newlines, trimming whitespace and surrounding backticks.
   - For each entry, tokenize on whitespace and skip any leading environment-assignment tokens matching `envAssignRe` (`^[A-Za-z_][A-Za-z0-9_]*=`, matching `LooksLikePlainCommand` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)).
   - Return a retryable in-turn refusal (`*claude.RefusalError` in Go, thrown `Error` in Pi) when no non-empty entry exists, when no token remains after leading environment assignments, or when any entry is obvious natural-language prose:
     - Its first non-env token (after trimming surrounding backticks and trailing `:` or `;`) matches neither `ObstacleCheckID` (`^[A-Za-z0-9][A-Za-z0-9_./:-]*$`) nor `commandWordRe` (`^(?:\.?/[A-Za-z0-9_./-]+|[A-Za-z0-9][A-Za-z0-9_./-]*)$`, which admits `./` and `/` executable paths alongside alphanumeric check/command tokens); **or**
     - It has multiple whitespace-delimited words, contains no shell/path/flag token (no `-`-prefixed flag, no `/`, no `=`, no `&&`/`||`/`|`/`;`), and its case-insensitive first non-env token is in `proseStarters` from [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`a`, `all`, `an`, `because`, `broken`, `check`, `checks`, `failed`, `failing`, `fails`, `it`, `no`, `not`, `red`, `see`, `some`, `suite`, `suites`, `test`, `tests`, `that`, `the`, `these`, `this`, `those`).
   - Accept valid check entries:
     - bare check IDs matching `ObstacleCheckID` (e.g., `wharf-check`, `go-tool/unit`, `go-test:tools/tillr`);
     - entries beginning with a check-ID token followed by trailing prose (preserving `splitTrunkCheckEntry` from `9b912815`); and
     - plain shell commands outside gate checks, including relative/absolute executable paths and leading env assignments (e.g., `go test ./...`, `just check`, `npm test`, `./scripts/check.sh`, `CGO_ENABLED=0 go test ./...`).
3. **Zero breaker cost on in-turn rejection.** Because `validateObstacle` / `validateObstacleArgs` fails before writing `landing-offer.json`, the run stays active inside the same session, `run.ending-call-failed` records telemetry, and zero circuit-breaker attempts are burned.

### 3.2 Distinct `obstacle-invalid` refusal step and bounded circuit-breaker grace (`D-OBR2`)

*Designer's decision (`D-OBR2`, from an operator request; not an owner ruling, and the owner may overturn it).*

Settlement-only obstacle rejections can still happen when `tillr-run` lacks gate-policy check inventories (for example, an unknown check ID, a non-proof gate check ID, an in-repository path in `OBSTACLE: access`, or an incomplete footer obstacle report). Distinguish these from generic `no-op` build failures and bound their breaker impact:

1. **Add `RefusalObstacleInvalid = "obstacle-invalid"`.** Define `RefusalObstacleInvalid` in [`tools/tillr-drain/internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go), register it in `RefusalStepsWords` and `ConcludingRefusals`, and alias it in `tools/tillr-drain/drain/` as needed.
2. **Preserve parked obstacle-answer continuation.** In `answerLandingRefusal` ([`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)), treat `RefusalObstacleInvalid` identically to `RefusalNoOp` when an open `tool == "obstacle"` call exists (`landingCallChoice{Kind: "obstacle-answer"}`) so the worker's session resumes with the actionable format correction.
3. **Emit `RefusalObstacleInvalid` on format/schema rejections only.** Use `RefusalObstacleInvalid` for:
   - `TrunkObstacleInvalid` in `RouteObstacle` ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)) and `Loop.recordObstacleHold` ([`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go));
   - incomplete or invalid `ObstacleAccess` in `Loop.recordObstacleHold`; and
   - incomplete footer obstacle reports (`workerEndingProblem` when `parseObstacle(log).Kind != ""`) in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go).
   Keep `RefusalNoOp` for **refuted** trunk replays (valid proof check IDs that passed on base), ephemeral tooling returns (`D-ETO2`), and forbidden trunk obstacles on trunk-repair items (`D-TRB3`).
4. **Bounded one-grace acquittal per generation in `EvaluateCircuitBreaker`.** In [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go):
   - Add an `ObstacleInvalid bool` field on `CircuitBreakerAttempt`, populated by `ReadCircuitBreakerStatesForItems` when `step == RefusalObstacleInvalid`.
   - In `EvaluateCircuitBreaker`, track whether the current generation has already used its one obstacle-format grace (`obstacleInvalidGraceUsed`, reset on `a.Progress` and across generation resets):
     - For the **first** `ObstacleInvalid` attempt in the generation, **still add `a.Tokens` to `st.CumulativeTokens`** (enforcing [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 15M token ceiling), but **do not** increment `st.FailedAttempts`, **do not** consume a `TotalAttempts` slot, and **do not** advance `DesignChurnBounces` or `PingPongCycles`.
     - For every **subsequent** `ObstacleInvalid` attempt in the same generation, count `FailedAttempts`, `TotalAttempts`, and `CumulativeTokens` normally (`Failed: true`).
   - Identical-repeat detection continues to hash refusal detail on `RefusalObstacleInvalid` so identical repeated malformed obstacles still escalate immediately.

### 3.3 Route filed-request `kind=trunk` obstacles through base replay and `routeTrunkFixer` (`D-OBR3`)

*Designer's decision (`D-OBR3`, from an operator request; not an owner ruling, and the owner may overturn it).*

Unify `kind=trunk` settlement for filed requests and non-request items whenever base replay is available:

1. **Enter standard `ObstacleTrunk` routing when `HasReplayStep` is true.** In `RouteObstacle` ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)), keep the `isRequest` early return for non-trunk obstacles (`definition`, `seat`, `tooling`, `access`, `owner`) and for `ObstacleTrunk` when `!in.HasReplayStep` (after still handling normal-mode decoupled heavy checks). When `o.Kind == ObstacleTrunk && in.HasReplayStep`, let filed requests proceed into `case ObstacleTrunk:` so they:
   - classify `CHECKS` via `ClassifyTrunkObstacle` (accepting bare IDs and `<known-id> <trailing prose>`, holding plain commands via `RecordObstacleHold`, and refusing invalid entries via `RefusalObstacleInvalid`),
   - replay confirmed proof checks on base via `ReplayTrunkChecks`,
   - open or attach an express build-seat trunk fixer (`fixer-*`) via `AcquitRedWithPaths` -> `routeTrunkFixer` when base replay confirms red, recording `step: "trunk-already-red"` and blocking the filed request on `item:<fixerID>`, and
   - return refuted claims (passing on base) to the worker with `RefusalNoOp`.
2. **Preserve no-replay fallback.** When `!in.HasReplayStep` (loops without a configured base-replay step, including existing `obstacle_hold_test.go` fixtures), filed-request non-heavy `ObstacleTrunk` continues falling through `reportedBlock` to `recordObstacleHold` (`ReasonObstacleTrunk`, mover `drain`, released by `releaseTrunkObstacleHolds`).

### 3.4 Circuit-breaker acquittal and bypass semantics for confirmed `kind=trunk` obstacles (`D-OBR4`)

*Designer's decision (`D-OBR4`, from an operator request; not an owner ruling, and the owner may overturn it).*

Ensure every confirmed non-fault `kind=trunk` obstacle outcome routes to trunk repair / hold during settlement and never burns the reporting item's retry circuit breaker:

1. **Settlement precedes breaker planning.** Because `RouteObstacle` runs during settlement before `planner.decide` checks `circuitBreakerTripped`, a replay-confirmed `kind=trunk` obstacle on an active run always opens or attaches `fixer-*`, marks the run `trunk-already-red`, and transitions the item to `StateBlocked` waiting on `item:<fixerID>`. In `planner.decide`, `p.isBlocked` already precedes `p.circuitBreakerTripped`, so the item waits on its trunk fixer rather than immediately holding on `retry-circuit-breaker`. After the fixer lands and unblocks the item, [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s ceilings still govern any genuine non-acquitted failures.
2. **Dedicated acquitted refusal steps for non-fault trunk returns.** Define two concluding refusal steps in [`tools/tillr-drain/internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go) (registered in `RefusalStepsWords`, `ConcludingRefusals`, and `answerLandingRefusal`'s `obstacle-answer` check in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)):
   - `RefusalTrunkRepairedAtTip = "trunk-repaired-at-tip"` — emitted by `RouteObstacle` when `reading.RepairedAt != ""` (the check really was red on the run's base and is already fixed at trunk tip, so the lane moves to tip and resumes).
   - `RefusalTrunkHeavyDecoupled = "trunk-heavy-decoupled"` — emitted by `RouteObstacle` when all named checks are decoupled post-merge heavy checks in normal mode (`allHeavy`), fulfilling [`D-HGD2`](../reference/heavy-gate-decoupling-and-release-mode.md#2-normal-mode-decoupled-heavy-failures-and-obstacle-routing)'s *"return uncounted"* contract.
3. **Acquit all confirmed non-fault trunk obstacle outcomes in `ReadCircuitBreakerStatesForItems`.** In [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), acquit (`Failed = false, Acquitted = true`):
   - `step == "trunk-already-red"` (already built);
   - `step == RefusalTrunkRepairedAtTip`;
   - `step == RefusalTrunkHeavyDecoupled`; and
   - runs that recorded a valid proof-check trunk obstacle hold (`obstacles.HeldKind` with `kind == "trunk"` and non-empty `checks`) or were held behind an open test fixer (`HoldForOpenTestFix`) without a non-exempt refusal step.
4. **Refuted `kind=trunk` claims stay charged.** When base replay runs and does not confirm any named check red (nor finds it repaired at tip or held behind an open test fix), `RouteObstacle` keeps `RefusalNoOp`, which remains `Failed: true` under [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5).

---

## 4. Rejected alternatives

| Alternative | Why rejected (designer's judgment) |
| :--- | :--- |
| Unboundedly exempt all `RefusalObstacleInvalid` / `RefusalNoOp` runs from `FailedAttempts` and `TotalAttempts` | Violates [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) (*"never loop past the circuit-breaker ceiling without escalating"*): a worker emitting slightly varying malformed obstacle reports could spin until 15M tokens. |
| Exempt every `kind=trunk` obstacle regardless of base replay confirmation | Allows a failing candidate to bypass [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) indefinitely by asserting `kind=trunk` for its own test failures. |
| Reject every multi-word `obstacle.checks` string in `tillr-run` | Breaks `9b912815`'s deliberate `<known-proof-check-id> <trailing prose>` acceptance in `splitTrunkCheckEntry` and breaks plain commands outside gate checks (`LooksLikePlainCommand`). |
| Add a dedicated `trunk-repair` seat | Unnecessary new seat; `routeTrunkFixer` already dispatches express build-seat `fixer-*` items (`TrunkFixerSeat = item.SeatBuild`). |

---

## 5. Build scope and verification contract

Target files for the `build` seat:

- `tools/tillr-run/claude/landing.go`, `tools/tillr-run/native/ending.go`, `tools/tillr-run/backends/pi/obstacle.ts` (plus Go and TypeScript unit tests covering pure-prose rejection, bare check IDs, `<check-id> <trailing prose>`, and plain shell commands including `./scripts/check.sh` and leading env assignments).
- `tools/tillr-drain/internal/runhistory/refusal.go`, `tools/tillr-drain/internal/runhistory/repeated_ending.go`, `tools/tillr-drain/internal/runhistory/circuit_breaker_test.go` (covering `RefusalObstacleInvalid` 1-grace acquittal + 2nd-refusal failure + token counting, `RefusalTrunkRepairedAtTip`, `RefusalTrunkHeavyDecoupled`, and valid `obstacle-trunk` hold acquittal).
- `tools/tillr-drain/internal/triage/obstacle_route.go`, `tools/tillr-drain/internal/triage/obstacle_route_test.go`, `tools/tillr-drain/drain/obstacle_route.go`, `tools/tillr-drain/drain/obstacle_route_test.go`, `tools/tillr-drain/drain/obstacle_hold.go`, `tools/tillr-drain/drain/landing_call.go`, `tools/tillr-drain/drain/loop.go` (covering filed-request `HasReplayStep == true` trunk replay -> `fixer-*` + `trunk-already-red` acquittal, `HasReplayStep == false` preservation of `obstacle_hold_test.go`, `obstacle-invalid` parked `obstacle-answer` continuation, and end-to-end 3-prior-failures + 1 `obstacle-invalid` + valid confirmed `kind=trunk` obstacle routing to `fixer-*` instead of tripping `retry-circuit-breaker`).

---

## Decision Ledger

| ID | Provenance & Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OBR1"></a>[`D-OBR1`](#D-OBR1) | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** Keep provider-compatible top-level `obstacle` JSON schemas (`required: ["kind"]`, string `checks`), clarify the `checks` description, and reject obvious natural-language prose in `obstacle.checks` in-turn inside `validateObstacle` (`tools/tillr-run/claude/landing.go`, shared with Native) and `validateObstacleArgs` (`tools/tillr-run/backends/pi/obstacle.ts`) using `envAssignRe`, `ObstacleCheckID`, `commandWordRe` (admitting `./` and `/` executable paths), and `proseStarters` aligned with `LooksLikePlainCommand` (`tools/tillr-drain/internal/triage/obstacle.go`), while preserving bare check IDs, `<check-id> <trailing prose>` (`9b912815`), and plain shell commands outside gate checks. In-turn rejections never park a run or burn a circuit-breaker attempt. | 2026-12-22, designer, from an operator request | [Section 3.1](#31-in-turn-obstaclechecks-validation-d-obr1) | Unbuilt |
| <a id="D-OBR2"></a>[`D-OBR2`](#D-OBR2) | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** Add `RefusalObstacleInvalid = "obstacle-invalid"` (`tools/tillr-drain/internal/runhistory/refusal.go`), answer parked `obstacle` calls with `obstacle-answer` in `answerLandingRefusal`, emit it for settlement-time invalid/malformed obstacle rejections (`TrunkObstacleInvalid`, incomplete/invalid `access` obstacles, incomplete footer obstacles), and grant at most one uncharged `ObstacleInvalid` grace per circuit-breaker generation in `EvaluateCircuitBreaker` (still counting tokens toward the 15M [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) ceiling and keeping `IdenticalRepeat` active; 2nd+ `ObstacleInvalid` runs count normally as failed attempts). | 2026-12-22, designer, from an operator request | [Section 3.2](#32-distinct-obstacle-invalid-refusal-step-and-bounded-circuit-breaker-grace-d-obr2) | Unbuilt |
| <a id="D-OBR3"></a>[`D-OBR3`](#D-OBR3) | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** In `triage.RouteObstacle`, route filed requests' `ObstacleTrunk` reports through standard base replay and `AcquitRedWithPaths` -> `routeTrunkFixer` (`fixer-*`, `step: "trunk-already-red"`, `StateBlocked` waiting on `item:<fixerID>`) whenever `HasReplayStep` is true, preserving the `recordObstacleHold` (`ReasonObstacleTrunk`) fallback only when `!HasReplayStep` (and preserving `isRequest` early return for non-trunk kinds). | 2026-12-22, designer, from an operator request | [Section 3.3](#33-route-filed-request-kindtrunk-obstacles-through-base-replay-and-routetrunkfixer-d-obr3) | Unbuilt |
| <a id="D-OBR4"></a>[`D-OBR4`](#D-OBR4) | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** Preserve settlement-first routing to `routeTrunkFixer` before `planner.decide` breaker checks, add `RefusalTrunkRepairedAtTip = "trunk-repaired-at-tip"` and `RefusalTrunkHeavyDecoupled = "trunk-heavy-decoupled"` (with `obstacle-answer` continuation), and acquit confirmed non-fault trunk-obstacle outcomes (`trunk-already-red`, `trunk-repaired-at-tip`, `trunk-heavy-decoupled`, open-test-fix holds, and valid proof-check `obstacle-trunk` holds) in `ReadCircuitBreakerStatesForItems` while keeping refuted `kind=trunk` claims charged as `RefusalNoOp` under [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5). | 2026-12-22, designer, from an operator request | [Section 3.4](#34-circuit-breaker-acquittal-and-bypass-semantics-for-confirmed-kindtrunk-obstacles-d-obr4) | Unbuilt |
