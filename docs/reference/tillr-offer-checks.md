---
title: "Declared cheap offer checks"
status: accepted
stage: CURRENT
verified: 2026-12-13
verified_commit: 6af375198b0b5ee9f7c75a850f97f8e5abc805c7
covers:
  - tools/tillr-gate/checkfiles.go
  - tools/tillr-gate/checks.go
  - tools/tillr-gate/registry.go
  - tools/tillr-gate/run.go
  - tools/tillr-gate/memory.go
  - tools/tillr-run/main.go
  - tools/tillr-run/discovery.go
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/native/ending.go
  - tools/tillr-run/native/keep_going.go
  - tools/tillr-run/backends/pi/land.ts
  - tools/tillr-run/backends/pi/keep-going.ts
  - tools/tillr-run/run/schema.go
  - tools/tillr-run/run/progress.go
  - tools/tillr-run/run/exec.go
  - tools/tillr-drain/drain/offer_check_test.go
  - tools/tillr-drain/brief_architecture_test.go
  - tools/tillr-view/item_progress.go
  - tools/gate/checks/drain-architecture.json
tags:
  - tillr
  - gate
  - run
  - landing
  - checks
  - sessions
  - reference
summary: "How declared seconds-long checks in [gate] checks_dir run through tillr-gate checks --offer inside a worker's land call before landing-offer.json is written, returning failures immediately in the live session with bounded output, keeping evidence-registry writes outside worker lanes under OQ-ER1, and recording run.offer-check telemetry without starting a gate or incrementing gate_refusals."
related:
  - ./tillr-landing-call.md
  - ./gate.md
  - ./tillr-evidence-registry-and-suite-guardrail.md
  - ./authority-not-approval.md
  - ../design/landing-principles.md
  - ../design/tillr-change-scoped-checks.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Declared cheap offer checks

**Status:** Verified 2026-12-13 against `6af375198b0b5ee9f7c75a850f97f8e5abc805c7` (built across `5151a154` on `85cff693`/`7cf18b14`, `b9207e3f`, `a1e9fd49`, and `7b3fa49d`). Designer's decisions [`D-OCH1`](#D-OCH1)–[`D-OCH4`](#D-OCH4) and [`OQ-OCH1`](#OQ-OCH1) (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents)) are preserved in [Section 7, "Why it's this way"](#7-why-its-this-way); none is an owner ruling, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

Seconds-long repository rules run inside a worker's `land` call before `landing-offer.json` is written or the session parks. Repositories declare those checks in their existing `[gate] checks_dir` JSON manifests; `tillr-run` invokes `tillr-gate checks --offer --scope-to-change` on the clean committed tree, returns any `fail` verdict immediately as a tool error inside the running session, skips evidence-registry writes inside worker lanes under owner ruling [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1), and ingests pre-candidate failures as `run.offer-check` store events with zero `call.offered`, `gate.started`, `gate.verdict`, or `drain.refusal` events.

| Component | Lives in |
| :--- | :--- |
| Offer-check selection (`isOfferCheck`), `"offer"` schema validation, `OfferCheckItemCapMS` (`10000`) | `tools/tillr-gate/checkfiles.go`, `tools/tillr-gate/registry.go`, `tools/tillr-gate/run.go` |
| `tillr-gate checks --offer` CLI mode and mutual exclusion (`--fast-tree`, `--heavy-tree`, `--live`) | `tools/tillr-gate/checks.go` |
| Worker-lane evidence-registry write suppression (`workerRun`) | `tools/tillr-gate/memory.go` |
| Shared Go offer-check runner (`claude.RunOfferChecks`, `offerCheckEnv`, `offer_refused`, `offer-checks.jsonl`) and CLI face (`tillr-run offer-check`) | `tools/tillr-run/claude/landing.go`, `tools/tillr-run/main.go`, `tools/tillr-run/discovery.go` |
| Harness ending and stop hooks (`pi`, Claude Code, `native`) | `tools/tillr-run/backends/pi/land.ts`, `tools/tillr-run/backends/pi/keep-going.ts`, `tools/tillr-run/claude/landing.go`, `tools/tillr-run/native/ending.go`, `tools/tillr-run/native/keep_going.go` |
| `run.offer-check` schema registration and incremental JSONL ingestion (`OfferCheckKind`, `workerRecords.observeOfferChecks`) | `tools/tillr-run/run/schema.go`, `tools/tillr-run/run/progress.go`, `tools/tillr-run/run/exec.go` |
| Repository `TestArchitecture` offer-check manifest and brief guard | `tools/gate/checks/drain-architecture.json`, `tools/tillr-drain/brief_architecture_test.go` |
| `OfferCheckFailures` and `OfferCheckWallMS` progress telemetry | `tools/tillr-view/item_progress.go` |
| End-to-end invariant test (`TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate`) | `tools/tillr-drain/drain/offer_check_test.go` |

**Reads with:** [the landing call](./tillr-landing-call.md) (suspended `land` tool and immediate pre-park checks), [the gate reference](./gate.md) (check declarations, budgets, fingerprinting, and `checkresult`), [evidence registry and whole-suite guardrail](./tillr-evidence-registry-and-suite-guardrail.md) (registry write authority under [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), [change-scoped checks](../design/tillr-change-scoped-checks.md) (`readsChanged` scoping and base replay), [landing principles](../design/landing-principles.md) (verdicts vs. machinery faults), and [authority, not approval](./authority-not-approval.md).

---

## 1. Vocabulary and state ownership

Terms defined elsewhere keep their meanings from [the landing call](./tillr-landing-call.md#1-the-words) (**Offer**, **Landing call**, **Park**, **Answer**, **Ending capability**) and [the gate reference](./gate.md) (**Check**, **Candidate**, **Fast tier**, **Fingerprint**). Three terms are specific to offer checks:

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Offer check** | A check declaration in `[gate] checks_dir` selected by `tillr-gate checks --offer` to run inside a worker's ending call before `landing-offer.json` is written | Not a separate config file outside `[gate] checks_dir`, and not a candidate gate stage after the session parks |
| **Offer-check refusal** | An immediate error result returned to the live worker session when one or more offer checks classify as `fail` | Not a `call.answered` landing-call answer, and not a `drain.refusal` (`step: "gate"`) |
| **Offer-check record** | One JSONL line in `<run-scratch>/offer-checks.jsonl`, ingested by `tillr-run exec` as a `run.offer-check` store event | Not a `gate.verdict` event, and not read by `tillr-land` |

### One writer per state surface

| Surface | Single writer | Readers |
| :--- | :--- | :--- |
| `<checks_dir>/*.json` | Repository commits | `tillr-gate` (`loadCheckDirectory`) |
| `<git-common-dir>/tillr-gate/evidence/` | Loop-owned `tillr-gate` runners with `TILLR_RUN_ID` unset (`resultStore` under atomic rename; skipped inside worker runs per [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)) | Later `tillr-gate` runs across all worktrees of the repository (including `--offer` reads) |
| `<run-scratch>/offer-checks/<seq>/<id>.log` and `offer-checks.jsonl` | `tillr-run` offer-check helper (`claude.RunOfferChecks`, `O_APPEND` + file lock) | The worker (reading check logs), and `workerRecords.observeOfferChecks` in `tillr-run exec` |
| `landing-state.json` (`offer_refused` entries) and `landing-offer.json` | `tillr-run` ending hook (atomic temp-file + `rename`) | Subsequent `land` calls in the same run; `tillr-drain` after the process exits |
| `run.offer-check` event in `.tillr/state.db` | `tillr-run exec` (`workerRecords`, `owner = "run"`) | `tillr-view` (`readItemProgress`) and audit queries |
| `call.*`, `gate.*`, `drain.refusal` events in `.tillr/state.db` | `tillr-drain` / `tillr-gate` (untouched on offer-check failure) | `tillr-drain`, `tillr-view`, `tillr-watch` |

---

## 2. Declaration and selection

Every offer check is declared in a standard `*.json` manifest directly under the repository's configured `[gate] checks_dir` in `.tillr.toml` (`tools/gate/checks/` by default, resolved by `settings.ReadChecksDir` in `tools/tillr/settings/settings.go`).

Selection follows [`OQ-OCH1`](#OQ-OCH1) Option C in `isOfferCheck` (`tools/tillr-gate/checkfiles.go`):

- **Default:** Every declaration with `tier == "fast"` belongs to the `--offer` set when its `offer` field is omitted.
- **Explicit override:** `checkFile` and `Declaration` carry an optional `Offer *bool` (`"offer": true | false`). When explicitly set, `isOfferCheck` returns `*check.Offer`, allowing a repository to opt a path-scoped `tier: "heavy"` check into offer time or opt a slower `tier: "fast"` check out.
- **Per-check budget cap:** `checkFile.validate()` enforces `OfferCheckItemCapMS = 10000` (`tools/tillr-gate/run.go`) whenever `"offer": true` is set: `budget_ms` must be present, positive, and at most `10,000`. As in the rest of `tillr-gate` ([`D-GR15`](./gate.md#budgets-and-the-stall-watchdog)), `budget_ms` is an admission target rather than a kill timer; the 60-second progress watchdog ends stalled processes.
- **Repository example:** `tools/gate/checks/drain-architecture.json` declares `TestArchitecture` (`go -C tools/tillr-drain test . -run '^TestArchitecture$'`) with `"scope": "tree"`, `"tier": "heavy"`, `"offer": true`, `"budget_ms": 3000`, `"timeout_ms": 30000`, and `"reads"` scoped to `tools/gate/go-test-edges.json` and the `tools/tillr*` modules without disturbing `LimitMS = 9000` in `tools/gate/gate_budget.go`. `tools/tillr-drain/brief_architecture_test.go` pins that manifest in place of the retired `build`-seat brief prose reminder.

---

## 3. Execution boundary and trigger order

### 3.1 Division between `tillr-gate` and `tillr-run` (`D-OCH1`)

- **`tillr-gate` plans, executes, remembers, and classifies.** `tillr-gate checks --offer --scope-to-change --base <base> --head <head> --worktree <cwd> --logs <dir>` (`checksFace` in `tools/tillr-gate/checks.go`) is mutually exclusive with `--fast-tree`, `--heavy-tree`, and `--live`. It loads `[gate] checks_dir`, selects declarations where `isOfferCheck(check)` holds and `readsChanged` overlaps `base..head` (running checks with undeclared or `"."` reads on every offer), executes them with `RunWith` and `watchCommand`, reuses existing passes from `<git-common-dir>/tillr-gate/evidence/`, classifies outcomes through `tools/tillr/checkresult`, and emits the standard `gate.verdict` JSON envelope to standard output without touching `.tillr/state.db`.
- **`tillr-run` owns the session hook, scratch records, and immediate error return.** `claude.RunOfferChecks` (`tools/tillr-run/claude/landing.go`), also exposed on the CLI as `tillr-run offer-check --cwd <worktree> --durable <scratch> --base <base> --head <head> [--call-id <id>]` (`tools/tillr-run/main.go`), invokes `tillr-gate checks --offer`, records `offer-checks.jsonl` and `landing-state.json` `offer_refused` updates, and formats any `fail` outcome for the active session. `claude/landing.go`, `native/ending.go` (through `claude.BuildEndingOffer`), and `native/keep_going.go` call `claude.RunOfferChecks` directly; `pi`'s `land.ts` and `keep-going.ts` invoke `$TILLR_RUN_BIN offer-check`. Hardcoded `format.json` readers in `tools/tillr-run` are retired (`rg -n 'unformattedPaths|UnformattedPaths' tools/tillr-run/` returns nothing on `6af375198b0b`).

```mermaid
sequenceDiagram
    participant M as Worker Model
    participant H as Harness / tillr-run hook
    participant G as tillr-gate checks --offer
    participant D as tillr-drain

    M->>H: call land() on commit C1
    H->>H: local checks (HEAD != base, clean worktree, ancestor, wakes)
    H->>G: --offer --scope-to-change --base B --head C1
    G-->>H: verdict result = fail (invariant-lint)
    H->>H: append offer-checks.jsonl + offer_refused[C1] (no landing-offer.json)
    H-->>M: immediate error tool_result (check id, command, output)
    Note over M,D: Same process and session_id continue with zero gate started
    M->>M: fix issue, commit C2
    M->>H: call land() on commit C2
    H->>G: --offer --scope-to-change --base B --head C2
    G-->>H: verdict result = pass (no registry write in worker run, OQ-ER1)
    H->>H: write landing-offer.json, park (exit 0)
    H->>D: process exited with offer C2
    D->>D: call.offered(C2) -> candidate gate (runs check outside lane & publishes pass) -> land
```

### 3.2 Exact trigger order and degenerate inputs

Inside `land`, preconditions execute in strict order:

1. **Replay and open-call guards:** Matching `landing-answer.json` returns the staged answer; an already-open `call_id` re-parks; another open `call_id` refuses immediately. Replaying a resumed call never re-runs offer checks.
2. **Local Git and wake preconditions:** Verify `HEAD != base`, `git merge-base --is-ancestor <base> HEAD`, zero uncommitted or untracked non-ignored paths, `HEAD` absent from `landing-state.json`'s `refused` list, and zero owed background-task wakes on `pi`.
3. **Same-SHA offer-check suppression:** If `landing-state.json`'s `offer_refused` list already contains `HEAD`, `RunOfferChecks` returns the saved refusal immediately without spawning `tillr-gate`.
4. **`tillr-gate checks --offer` on the clean worktree:** Because step 2 verified a clean tree, the working tree matches `HEAD^{tree}` and `--offer` can reuse existing passes from `<git-common-dir>/tillr-gate/evidence/`. `offerCheckEnv()` (`tools/tillr-run/claude/landing.go`) strips the lane shims while preserving `TILLR_RUN_ID`, so `workerRun()` in `tools/tillr-gate/memory.go` skips writing new registry evidence from inside the worker lane (`outcome.Memory = "not remembered"`, `outcome.UnboundPath = "worker run"`), honoring owner ruling [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1). The loop-owned candidate gate later runs the check once outside the worker lane and publishes the authoritative pass.
5. **Write `landing-offer.json` and park:** Reached only when step 4 does not refuse.

Degenerate cases:

- **Absent default `tools/gate/checks/` with no explicit `[gate] checks_dir` in `.tillr.toml`:** `RunOfferChecks` skips cleanly (`0` checks run) and `land` parks normally. An explicitly configured missing or malformed `checks_dir` classifies as `unknown` ([Section 3.4](#34-unknown-outcomes-never-convict-the-commit)).
- **Zero matching offer checks or all skipped by `--scope-to-change`:** `tillr-gate checks --offer` exits `0` with `result: "pass"` and `0` executed checks; `land` parks with no `offer-checks.jsonl` entry.
- **`disabled` and `unavailable` checks:** `checkresult.Aggregate` excludes both from `fail` and `unknown`, so neither blocks `land`.
- **`obstacle`, `no_change`, read-only, and non-landing runs (`TILLR_NON_LANDING=1`):** Never invoke `RunOfferChecks`.

### 3.3 Failure delivery across harnesses (`D-OCH2`)

When `tillr-gate checks --offer` returns classified outcome `fail`, `landing-offer.json` is not written and the refusal is returned inside the live session:

| Harness & ending capability | Hook site | How the refusal reaches the session |
| :--- | :--- | :--- |
| **`pi` (`call-suspends`)** | `executeLand` in `tools/tillr-run/backends/pi/land.ts` via `tillr-run offer-check` | Throws an `Error` carrying the refusal, which `pi` returns as an `isError: true` `toolResult` without parking |
| **Claude Code (`call-suspends`)** | `PreToolUse` handler in `tools/tillr-run/claude/landing.go` | Returns `permissionDecision: "deny"` with `permissionDecisionReason` set to the formatted refusal, delivering an error `tool_result` without exiting |
| **`native` (`call-suspends`)** | `executeEndingTool` in `tools/tillr-run/native/ending.go` via `claude.BuildEndingOffer` | Returns `(text, isErr = true, parked = false)` directly into the in-process agent loop's next turn |
| **`pi`, Claude Code, `native` (`footer`)** | `tools/tillr-run/backends/pi/keep-going.ts`, Claude `Stop` hook in `tools/tillr-run/claude/landing.go`, `tools/tillr-run/native/keep_going.go` | On `RESULT: done` with a clean committed tree (`HEAD != base`), the stop hook runs `RunOfferChecks` and blocks settle with a continuation message; repeating the identical `(HEAD, status, message)` fingerprint trips the existing repeat guard and lets the candidate gate judge it |
| **`muse`, `agy` (one-shot `footer`)** | None in-session | Exits once; `tillr-run exec` preserves the committed candidate for `repo-gate change-gate` |

The formatted refusal lists each failing check's `id`, `label`, and `command`, followed by inline output capped at `maxOfferCheckInlineBytes = 30000` bytes (`headBytes = 5000` and `tailBytes = 25000` when truncated, plus `<run-scratch>/offer-checks/<seq>/<id>.log`), and states the worker's two moves: fix and commit a new `HEAD`, or report `obstacle` with `kind: "trunk"`, `checks: "<check-id>"`, and `base: "<base_sha>"` when a `scope: "tree"` check is already failing on untouched `base_sha`.

### 3.4 `unknown` outcomes never convict the commit

When `tillr-gate checks --offer` classifies as `unknown` (`ExitExternal`, `ExitInternal`, or `ExitStalled`), `RunOfferChecks` distinguishes worker-authored manifest errors from machinery faults ([Landing Principle §8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)):

- **Broken `.tillr.toml` or `<checks_dir>/*.json` in `base..head`:** If `git diff --name-only <base> <head>` touched `.tillr.toml` or `<checks_dir>/`, `RunOfferChecks` returns the loader error in-call as an offer-check refusal so the worker repairs its declaration before parking.
- **Any other `unknown` outcome (stalled check, missing external binary, crashed runner), except the Claude Code hook deadline in [Section 3.5](#35-the-claude-code-pretooluse-deadline-d-och5):** `RunOfferChecks` appends `offer-checks.jsonl` with `result: "unknown"`, logs a warning to standard error (`tillr-run offer-check: ...; passing offer through`), does not refuse `land`, and lets `landing-offer.json` park for the drain's candidate gate and stall-rerun/machinery holds ([Landing Principle §13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)).

### 3.5 The Claude Code `PreToolUse` deadline (`D-OCH5`)

On the Claude Code `call-suspends` path, offer checks run inside the `PreToolUse` hook, which Claude Code kills after 600 seconds. A killed hook gives no verdict, and Claude Code then runs the `land` call without parking it. Two rules keep that from being recorded as a backend fault:

- **The hook answers first.** `preToolUse` (`tools/tillr-run/claude/landing.go`) sets one deadline when the hook starts, `preToolUseOfferCheckTimeout` (nine minutes). When it passes, `RunOfferChecks` kills the gate's process group and the hook returns `deny` with a message saying the checks timed out, the commit did not fail, and the worker may call `land` again or report an obstacle. This is the one exception to [Section 3.4](#34-unknown-outcomes-never-convict-the-commit)'s pass-through: the offer is not published. The timeout writes no `offer_refused` entry, so the same `HEAD` may be offered again, and no `offer-checks.jsonl` line; its only record is `<run-scratch>/offer-checks/<seq>/tillr-gate.log`.
- **A hook killed anyway is not a fault.** The hook saves its deadline as `offer_check_deadline` in `landing-seen.json` before running any check. If the same `call_id` reaches the MCP server unparked after that deadline, `callTool` returns the same timeout message and does not write `adapter-fault.json`. A lone unparked call with no expired deadline is still a `not-parked` adapter fault.

Other callers of `RunOfferChecks` keep the 30-minute `offerCheckGateTimeout`. The deadline covers only the checks run before parking. It does not shorten a declared check's budget in the candidate gate, and it is separate from the `call-blocks` MCP call timeout in [`D-BMLT7`](../design/blocking-mcp-landing-tool.md#D-BMLT7).

---

## 4. Telemetry without counting a gate refusal (`D-OCH3`)

A gate refusal across `tillr-drain`, `tillr-view`, and `tillr-watch` is defined by `call.offered`, `gate.started`/`gate.verdict`, `drain.refusal` (`payload.step = "gate"`), `call.answered` (`kind = "refused", stage = "gate"`), and the gate watch rules under `tools/tillr-watch/rules/`. An offer-check refusal writes **none** of those records: `itemProgress.GateRefusals` stays `0`, `tillr drain retry` does not require `--acknowledge gate-failed`, `repeatedEnding` is not triggered, and no gate watch rule fires.

Instead, pre-candidate failures follow the two-step scratch-to-store pattern in `tools/tillr-run/run/progress.go`:

1. **Hook append in run scratch:** On any `fail` or `unknown` aggregate outcome, `RunOfferChecks` writes per-check logs to `<run-scratch>/offer-checks/<seq>/<id>.log` and appends one complete JSON line to `<run-scratch>/offer-checks.jsonl` containing `seq`, `at`, `call_id`, `base_sha`, `head_sha`, `tree_sha`, `result`, `wall_ms`, `failed_checks`, and per-check `checks` entries (`id`, `result`, `duration_ms`, optional `over_budget_ms`, `log_path`).
2. **Store ingestion by `tillr-run exec`:** `tools/tillr-run/run/schema.go` registers `OfferCheckKind = "run.offer-check"` (`owner = "run"`). `workerRecords.observeOfferChecks` (`tools/tillr-run/run/progress.go`) reads complete lines from `w.offerCheckOffset` during periodic `sample(ctx, false)` ticks and the final `sample(ctx, true)` flush (`tools/tillr-run/run/exec.go`), enriches each record with `run_id`, `item_id`, `lane_id`, `backend`, and `node`, and appends one `run.offer-check` event (`object_type = "run"`, `object_id = req.RunID`). On resume of an existing `durableDir`, `resumeOfferCheckOffset` initializes `w.offerCheckOffset` from previously ingested `run.offer-check` `seq` events so no line is ingested twice.
3. **Read-only progress surfacing:** `readItemProgress` (`tools/tillr-view/item_progress.go`) keeps `GateRefusals` scoped strictly to `drain.refusal` (`step = "gate"`) and exposes `OfferCheckFailures` (`COUNT(*)` over `run.offer-check` where `result = 'fail'`) and `OfferCheckWallMS` (`SUM` of `wall_ms` over `run.offer-check`) with zero schema migration and `0` defaults on existing stores.

---

## 5. Verification coverage (`D-OCH4`)

- **End-to-end invariant (`tools/tillr-drain/drain/offer_check_test.go`):** `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate` runs a two-turn `drainScriptedProvider` on the `native` `call-suspends` backend against a fixture declaring `invariant-lint.json`. Turn 1 commits `C1` with `bad.txt` and calls `land` (`call-1`): the test asserts Turn 2 runs in the same process and `session_id` (`RunsStarted == 1`) with an `is_error: true` `tool_result` naming `invariant-lint` and `landing-offer.json` absent. Turn 2 removes `bad.txt`, commits `C2`, parks, and lands: the test asserts `0` gate invocations and `0` `call.offered`/`gate.started`/`gate.verdict`/`drain.refusal` events for `C1`, `1` loop-owned gate invocation for `C2` (`result == "pass"`, `memory == "passed"`, honoring [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), `GateRefusals == 0`, and `1` `run.offer-check` event recording `C1`.
- **Gate unit tests (`tools/tillr-gate/checkscope_test.go`):** `TestChecksOfferSelectionAndCachedTreeHits`, `TestChecksOfferMutualExclusion`, `TestChecksOfferEmptySelection`, and `TestChecksOfferSelectsAndCachesPassingTreeChecks`.
- **Run unit tests:** `TestOfferCheckRefusalReturnsInSessionWithoutParking` in `tools/tillr-run/claude/landing_test.go` and `tools/tillr-run/native/ending_test.go`, `offer-check refusal returns in-session, short-circuits same SHA, and passes through unknown` in `tools/tillr-run/backends/pi/testdata/land-extra3.test.mjs`, and `run.offer-check` ingestion/resume tests in `tools/tillr-run/run/progress_test.go`.
- **Claude Code hook deadline (`tools/tillr-run/claude/landing_test.go`):** `TestPreToolUseOfferCheckGateTimeoutDeniesWithoutParking` and `TestPreToolUseOfferCheckTimeoutDoesNotFaultUnparkedLand`.
- **View unit tests (`tools/tillr-view/item_progress_test.go`):** `TestItemProgressOfferCheckDefaultsZeroOnExistingStores` and `itemProgress` counting assertions.

---

## 6. Current values

Verified at `6af375198b0b5ee9f7c75a850f97f8e5abc805c7`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| `OfferCheckItemCapMS` | `10000` (`10 s` `budget_ms` ceiling when `"offer": true`) | `tools/tillr-gate/run.go` |
| `maxOfferCheckInlineBytes` | `30000` bytes inline per failing check (`headBytes = 5000`, `tailBytes = 25000`) | `tools/tillr-run/claude/landing.go` |
| `OfferCheckKind` | `"run.offer-check"` (`owner = "run"`) | `tools/tillr-run/run/schema.go` |
| Scratch JSONL / log layout | `<run-scratch>/offer-checks.jsonl` and `<run-scratch>/offer-checks/<seq>/<id>.log` | `tools/tillr-run/claude/landing.go` |
| Same-SHA suppression key | `offer_refused` in `landing-state.json` | `tools/tillr-run/claude/landing.go` |
| `drain-architecture` offer manifest | `scope: "tree"`, `tier: "heavy"`, `offer: true`, `budget_ms: 3000`, `timeout_ms: 30000` | `tools/gate/checks/drain-architecture.json` |

---

## 7. Why it's this way

`D-OCH1` through `D-OCH5` and [`OQ-OCH1`](#OQ-OCH1) are designer's decisions from an operator request; none is an owner ruling, and the owner may overturn any of them.

| ID | Decision |
| :--- | :--- |
| <a id="D-OCH1"></a>**[D-OCH1](#D-OCH1)** | *(Designer's decision, 2026-11-30; owner may overturn.)* Split execution between `tillr-run` and `tillr-gate`: `tillr-run` (`claude.RunOfferChecks` / `tillr-run offer-check`) intercepts the worker's ending after clean-worktree validation and invokes `tillr-gate checks --offer --scope-to-change`, keeping `tillr-gate` as the single declaration loader, `readsChanged` scoper, progress watchdog, `resultStore` fingerprinter, and `checkresult` classifier. Rejected executing check commands directly inside `tillr-run` (duplicating `tillr-gate` across Go and TypeScript) and parking on `land` to run a fast pre-pass in `tillr-drain` (which admits the commit as a candidate and charges a gate refusal). |
| <a id="D-OCH2"></a>**[D-OCH2](#D-OCH2)** | *(Designer's decision, 2026-11-30; owner may overturn.)* On `fail`, leave `landing-offer.json` unwritten and return check IDs, commands, and bounded output (`30,000` bytes inline + scratch log path) immediately in the active session (`isError: true` on `pi`/`native`, `PreToolUse` `deny` on Claude Code, stop-hook continuation on `footer`), short-circuiting repeated `land` calls on the same `HEAD` SHA via `offer_refused`; on `unknown` outside `.tillr.toml` / `<checks_dir>/` edits in `base..head`, pass the offer through so the drain's machinery and stall holds handle it ([Landing Principle §8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). |
| <a id="D-OCH3"></a>**[D-OCH3](#D-OCH3)** | *(Designer's decision, 2026-11-30; owner may overturn.)* Record pre-candidate failures via `<run-scratch>/offer-checks.jsonl` ingested by `tillr-run exec` (`workerRecords.observeOfferChecks`) as `run.offer-check` (`owner = "run"`), emitting zero `call.offered`, `gate.started`, `gate.verdict`, or `drain.refusal` (`step = "gate"`) events so `GateRefusals` remains `0` and `tillr drain retry` never requires `--acknowledge gate-failed`. |
| <a id="D-OCH4"></a>**[D-OCH4](#D-OCH4)** | *(Designer's decision, amended 2026-12-07 for [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1); owner may overturn.)* Pin the end-to-end invariant in `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate` (`tools/tillr-drain/drain/offer_check_test.go`), proving single-session retry (`RunsStarted == 1`), `landing-offer.json` absence on `C1`, zero gate invocations for `C1`, loop-owned candidate-gate publication for `C2` (`memory == "passed"`, not `remembered`), `GateRefusals == 0`, and `run.offer-check` recording `C1`. |
| <a id="D-OCH5"></a>**[D-OCH5](#D-OCH5)** | *(Designer's decision, 2026-12-25, from an operator request; built in `43e8cc1d`; owner may overturn.)* Bound offer checks inside Claude Code's `PreToolUse` hook at nine minutes, below its 600-second hook timeout, and answer a timeout with a retryable `deny` that never becomes an `adapter-fault` ([Section 3.5](#35-the-claude-code-pretooluse-deadline-d-och5)). Rejected raising the hook timeout above the 30-minute `offerCheckGateTimeout`: a hook killed at any longer limit would still leave the call unparked, so the classification rule would be needed either way. |
| <a id="OQ-OCH1"></a>**[OQ-OCH1](#OQ-OCH1)** | *(Designer's decision, 2026-12-02, pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn.)* Option C: run `tier: "fast"` checks inside `land` by default, with optional `"offer": true` / `false` overrides (`budget_ms <= 10000`) for opt-in path-scoped lint checks (such as `drain-architecture.json`) or opt-outs. |
