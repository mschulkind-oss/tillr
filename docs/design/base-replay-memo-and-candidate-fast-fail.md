---
title: "Memoize base-replay verdicts across lanes and fast-fail empty or out-of-fence candidates before review"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-17
tags:
  - tillr
  - drain
  - base-replay
  - evidence
  - fast-fail
  - fence
  - design
summary: "Settles a drain-local SQLite base-replay verdict memo keyed by (base_sha, check_id, registry_digest, target_scope) with per-check singleflight alongside the single tillr-gate evidence registry, and closes the workflow and examination gaps so empty-diff and out-of-fence candidates fail mechanically before judge, verify, or post-gate review."
depends-on:
  - ../reference/tillr-evidence-registry-and-suite-guardrail.md
  - ./landing-principles.md
  - ./tillr-native-agent-backend.md
  - ./proportionate-ceremony-and-drain-velocity.md
vantage:
  status-chip: true
---

# Memoize base-replay verdicts across lanes and fast-fail empty or out-of-fence candidates before review

**Status:** 2026-12-17. Decided; implementation has not started. Verified against `038552828fe8`. [`D-BRF1`](#D-BRF1) through [`D-BRF5`](#D-BRF5) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from operator request Flapboard `TILLR-220` and the existing `tools/tillr-drain` and `tools/tillr-gate` contracts), not owner rulings; the owner may overturn any of them. Owner rulings [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) and [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) remain binding and unmodified.

> **In short.** Two recurring sources of drain waste remain on `038552828fe8`: (1) clean base replays re-execute failing checks repeatedly on the same `base_sha` across lanes, check-subset combinations, and loop restarts because `treeMemory.run` reuses stored passes only and `(*Loop).runReplay` drops its slice-keyed in-memory flight on completion; and (2) empty-diff candidates (no-commit `work` nodes advancing to `verify`/`judge`, and distinct zero-diff commits) plus unguarded reattach, join-stage, and post-gate paths can still reach LLM review before mechanical refusal. A drain-local SQLite acquittal memo with per-check singleflight and three mechanical pre-review guards eliminate both wastes while preserving the single `tillr-gate` evidence registry and [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) flake disabling.

**Why it matters.** Repeated base replays on an already-red `base_sha` tie up replay slots and wall time across concurrent lanes, while dispatching read-only LLM `verify`, `judge`, or post-gate review sessions on empty or out-of-fence diffs burns review spend on candidates that mechanical Git checks can refuse in milliseconds.

**The shape.** Add a drain-owned `base_replay_verdicts` (and `base_replay_inflight` lease) table in `.tillr/state.db` keyed by `(base_sha, check_id, registry_digest, target_scope)` with per-check singleflight inside `(*Loop).runReplay`, strictly scoped to drain base-replay acquittal, yielding the disabled/non-red outcome without re-running on an [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) contradiction, yielding non-red on a trunk-proof or evidence pass, and re-executing only on a newer `tillr-gate forget` tombstone. Independently, enforce a shared empty-diff (`head == base` or equal commit trees `base^{tree} == head^{tree}`) and fence guard before workflow evaluator advancement (`settleNodeFormat` for ordinary writing stages and `settleJoinStage` for synthesized `kind: "join"` parallel-writer stages), before `judgeCandidate` (`verifyStepOnce`, including `reattaching`), and before `postGateReaders` (`postGateReview`).

**Cost.** One new DDL registration in `tools/tillr-drain/schema/` (two lightweight tables), zero changes to `tillr-gate`'s `Format: 3` evidence layout or worker write-skip guards, zero new fields or mutexes on `struct Loop` (preserving `TestArchitecture`), and zero relaxation of `verify`, `judge`, or post-gate review on valid non-empty in-fence diffs.

**Start at [Section 2](#2-base-replay-verdict-memoization-and-per-check-singleflight-d-brf1-d-brf2-d-brf3)** for the base-replay memo and evidence-registry boundary, then **[Section 3](#3-mechanical-empty-diff-and-fence-fast-fail-before-judge-or-post-gate-review-d-brf4)** for the three pre-review fast-fail seams.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing rulings [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1), [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3), and [Landing Principles](./landing-principles.md) settle every policy constraint; designer's decisions [`D-BRF1`](#D-BRF1)–[`D-BRF5`](#D-BRF5) remain open to owner review and overturn.

**Reads with:** [Evidence Registry and Whole-Suite Lane Guardrail](../reference/tillr-evidence-registry-and-suite-guardrail.md) ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1), [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3), [`D-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#D-ER3)), [Landing principles](./landing-principles.md) (Principles 1, 8, 10, 17), [Native-agent backend](./tillr-native-agent-backend.md) (`D-NAB3` three-layer fence audit), and [Proportionate ceremony and drain velocity](./proportionate-ceremony-and-drain-velocity.md) (post-gate review routing).

---

## 1. Diagnosis and reconciliation with the live tree

Verified on `038552828fe8` on 2026-12-17 across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/), [`tools/tillr-drain/internal/gatespans/`](../../tools/tillr-drain/internal/gatespans/), [`tools/tillr-drain/internal/postgatereview/`](../../tools/tillr-drain/internal/postgatereview/), [`tools/tillr/reviewrules/`](../../tools/tillr/reviewrules/), and [`tools/tillr-gate/`](../../tools/tillr-gate/):

### 1.1 Base replay: what exists and where the gaps actually lie

The request's summary (*"base-replay verdicts are not memoized or singleflighted across lanes"*) overstates the absence of in-process coalescing, while pointing at three real gaps on `038552828fe8`:

1. **In-process singleflight exists, but only per whole check-slice and only while in flight.**
   - `(*Loop).runReplay` in [`tools/tillr-drain/drain/base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go) already coalesces concurrent in-process callers via `l.baseReplayFlights` keyed by `baseReplayFlightKey{baseSHA, checks}` (sorted unique check IDs joined by NUL). However:
     - Two concurrent lanes on the same `base_sha` failing different check subsets (for example `[checkA]` and `[checkA, checkB]`) compute different `baseReplayFlightKey` values and replay `checkA` twice.
     - As soon as a flight finishes, `delete(l.baseReplayFlights, key)` removes it; any subsequent lane hitting the same `base_sha` (or after a loop restart) replays from scratch.
   - `(*ProcessSteps).Replay` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) holds a second in-process `FlightGroup` (`replayFlights`), but `replayFlightKey(worktree, rev, checks)` includes `candidate.Worktree`, which differs across lanes.
2. **The shared `tillr-gate` evidence registry reuses `PASS` only, never `FAIL`.**
   - Under [`D-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#D-ER3), `DefaultReplayProgram` (`tillr-loop replay --only {only}` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)) invokes `tillr-gate tree-check` / `tillr-gate checks --heavy-tree`, whose `treeMemory.run` ([`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go)) consults `<git-common-dir>/tillr-gate/evidence/`.
   - `treeMemory.run` immediately reuses a stored `pass != nil` record, but when `pass == nil` (including when `fail != nil` is already stored for the same fingerprint), it executes `runCheckWithOptions` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)) again. That is intentional for candidate gating and trunk proof so contradictions (`pass` + `fail`) surface flaky checks under [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3), but it means every repeated base replay of a genuinely red `base_sha` re-runs the full failing check.
   - Likewise, `(*Loop).judgeTrunkChecks` ([`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)) short-circuits only on `green-<rev>.json` (`readGreenProofFile`) and `heavy-progress.json` (`readProgressCheckProof`) pass records, never on prior red base replays.
3. **Targeted Go base replays judge a candidate-specific test subset.**
   - `(*ProcessSteps).replayOnce` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) routes Go checks through `(*ProcessSteps).replayGoCheck` -> `gatespans.ReplayGoCheck` ([`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go)) when `!candidate.WholeCheckReplay`.
   - `ReplayGoCheck` runs either only the candidate's named failing tests (`ReadReplayGoFailingTests` -> `RunNamedGoTestsInReplay`) or `tillr-gate go-affected --changed <candidate-paths>`. A verdict from such a subset replay applies only to that exact test/path subset and must never be memoized as a whole-check verdict for `(base_sha, check_id, registry_digest)`.

### 1.2 Empty-diff and fence fast-fail: what exists and where the gaps actually lie

The request's summary (*"no-op and fence candidates are not fast-failed before judge or post-gate review"*) similarly overstates the absence of pre-gate checks, while pointing at three real gaps on `038552828fe8`:

1. **What already runs before review today:**
   - `(*Loop).settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) catches `headSHA == baseSHA` (`noNewCommit`) and records `RefusalNoOp` before candidate examination on single-stage runs.
   - `(*Loop).verifyStepOnce` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) runs `l.fenceViolation(ctx, worker)` and refuses with `RefusalFence` before `l.judgeCandidate`, before gate dispatch, and before `l.postGateReview` on the fresh (`!reattaching`) path.
   - `(*Loop).settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) runs `l.changeFenceEscapeAt` per ordinary writing node before advancing.
   - `TakeBoundary` ([`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go), [`tools/tillr-drain/internal/boundary/boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go)) is the run-bracket before/after repository-movement audit (Layer 3 in [`D-NAB3`](./tillr-native-agent-backend.md#42-enforcing-the-lane-fence-and-read-only-seats-in-three-layers)), separate from candidate fence refusal; adding earlier mechanical empty-diff and fence guards before judge/verify/post-gate reinforces Layer 3 rather than overturning it.
   - `postgatereview.Classify` ([`tools/tillr-drain/internal/postgatereview/classify.go`](../../tools/tillr-drain/internal/postgatereview/classify.go)) delegates to `reviewrules.ClassifyCandidate` ([`tools/tillr/reviewrules/classify.go`](../../tools/tillr/reviewrules/classify.go)), which sets `Skipped = SkipEmptyDiff` (`"empty diff"`) when `len(c.Files) == 0` so post-gate readers skip empty diffs — **advancing** them rather than refusing them as `RefusalNoOp`.
2. **Where empty-diff and out-of-fence candidates still slip through:**
   - **Workflow `work` -> `verify`/`judge` gap:** In `(*Loop).settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), `noNewCommit` is checked only for `isConflictAnswerNode(d, "answer")`. An ordinary writing node (`effectiveAccess == "write"`) in `planned-build@v1` (`work` -> `verify`) or `work-then-judge@v1` (`work` -> `judge`) that exits `done` with no commit (`head == base` / `head == nodeBase`) or with a zero-diff commit (`base^{tree} == head^{tree}`) is not refused in `settleNodeFormat` and advances straight into the LLM `verify` or `judge` stage.
   - **Distinct zero-diff commit gap:** Neither `settle` nor `verifyStepOnce` checks whether a distinct commit (`headSHA != baseSHA`) produces an empty `base..head` diff (such as `git commit --allow-empty` or a commit followed by its revert). Such a candidate reaches `judgeCandidate` and the gate, and in `postGateReview` hits `SkipEmptyDiff` and advances until `tillr-land` refuses an empty squash (`already-on-trunk`).
   - **Reattach, join-stage, and post-gate fence gaps:** In `(*Loop).verifyStepOnce`, the `reattaching` branch invokes `l.judgeCandidate` without re-checking `fenceViolation` or empty diff. In parallel-writer workflows with a synthesized `kind: "join"` stage (`workflow.SynthesizeJoinStages` in [`tools/tillr-drain/workflow/workflow_check.go`](../../tools/tillr-drain/workflow/workflow_check.go), e.g., parallel planned write stages joining before `verify`), each writer checks `nodeBase..head` individually, and `(*Loop).settleNodeFormat` dispatches `joinStage(d)` immediately to `(*Loop).settleJoinStage` before ordinary writing-node checks; `settleJoinStage` marks `"passed"` and advances via `l.advanceNode` without a cumulative `base..head` empty-diff and fence check before `verify`, and `postGateReview` runs no pre-reader guard before `postGateReaders`.

### 1.3 Operational telemetry in the request words

The numbers and external item ID cited in the request (*"58 drain.base-replay-ended events, 392 min wall, 23 red"*, *"27 no-op and 12 fence refusals in 8.5h of review spend"*, and `item-request-4cb109a40a`) come from operator store/telemetry inspection outside the tracked tree. They motivate the change and are recorded as context; verification tests the deterministic invariants in [Section 4](#4-state-ownership-failure-modes-invariants-and-verification-d-brf5) rather than historical store counts.

---

## 2. Base-replay verdict memoization and per-check singleflight (`D-BRF1`, `D-BRF2`, `D-BRF3`)

### 2.1 Boundary with the shared `tillr-gate` evidence registry (`D-BRF1`)

The shared `Format: 3` evidence registry under `<git-common-dir>/tillr-gate/evidence/` ([`D-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#D-ER3)) remains the **sole** check-evidence registry for `tillr-gate` (candidate gate, fixer gate, and trunk proof). Nothing in this design changes `tillr-gate`'s `by-key/`, `by-commit/`, or `logs/` layout, relaxes [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) (`workerRun()` write-skipping when `TILLR_RUN_ID` is set), or makes `treeMemory.run` reuse `FAIL` records during candidate gating or trunk proof.

Instead, `tillr-drain` maintains a **drain-local base-replay acquittal memo** in `.tillr/state.db` (`base_replay_verdicts` and `base_replay_inflight`), registered through `store.RegisterDDL` in [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go) and [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go):

- **Read/write boundary:** Only loop-owned clean base-replay orchestration in `tools/tillr-drain` (`(*Loop).runReplay` and `reconcileOrphanedBaseReplays`) reads or writes these tables. Workers cannot access `.tillr/` (denied by `config/tillr/deny-list.json`), satisfying [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1).
- **No gate reuse of memoized reds:** `tillr-gate` and `HeavyRunner` (trunk proof) never read `base_replay_verdicts`. When `runReplay` misses the memo and executes `tillr-loop replay --only <check>`, `tillr-gate` still consults and populates `<git-common-dir>/tillr-gate/evidence/` as before, so passes proved by the gate or trunk proof remain immediately reused.

### 2.2 Memo schema, keying, `registry_digest`, and invalidation (`D-BRF2`)

#### Schema

```sql
CREATE TABLE IF NOT EXISTS base_replay_verdicts (
    base_sha        TEXT NOT NULL,
    check_id        TEXT NOT NULL,
    registry_digest TEXT NOT NULL,
    target_scope    TEXT NOT NULL DEFAULT '',
    verdict         TEXT NOT NULL CHECK (verdict IN ('green', 'red')),
    log_path        TEXT NOT NULL DEFAULT '',
    run_id          TEXT NOT NULL DEFAULT '',
    recorded_at     TEXT NOT NULL,
    PRIMARY KEY (base_sha, check_id, registry_digest, target_scope)
);

CREATE TABLE IF NOT EXISTS base_replay_inflight (
    base_sha        TEXT NOT NULL,
    check_id        TEXT NOT NULL,
    registry_digest TEXT NOT NULL,
    target_scope    TEXT NOT NULL DEFAULT '',
    owner_pid       INTEGER NOT NULL,
    session_id      TEXT NOT NULL DEFAULT '',
    run_id          TEXT NOT NULL DEFAULT '',
    started_at      TEXT NOT NULL,
    PRIMARY KEY (base_sha, check_id, registry_digest, target_scope)
);
```

#### Key construction

1. **`base_sha`:** full commit SHA of the replayed revision (`rev`).
2. **`check_id`:** single declared check ID (never a multi-check slice).
3. **`registry_digest`:** the check-registry digest governing `check_id` at `base_sha`:
   - Prefer `RegistryDigest` from the candidate's decoded `gate.VerdictPayload` or `gate.PlanPayload` (`tools/tillr-gate/gate/gate.go`) when available and bound to the same check registry.
   - When a caller has no candidate gate artifact (such as culprit attribution in `tools/tillr-drain/drain/trunk.go` or `tools/tillr-drain/drain/heavy_revert.go`), compute the deterministic SHA-256 digest of the sorted check declarations at `base_sha` (under `settings.ReadChecksDir` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) for `base_sha`).
   - **Fail closed on missing digest:** if `registry_digest` cannot be resolved (empty string or Git read error), bypass memo read/write and execute the replay directly. Never key a memo row under an empty `registry_digest`.
4. **`target_scope`:**
   - `""` (empty string) **only** for whole-check base replays (`candidate.WholeCheckReplay == true`, or any check that does not run a candidate-narrowed subset).
   - For targeted Go replays (`gatespans.ReplayGoCheck` in [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go)), a canonical SHA-256 digest of the exact sorted `pkg:test` set (from `ReadReplayGoFailingTests`) or sorted `--changed` paths (for `go-affected` fallback). A targeted replay must never read or write a `target_scope = ""` row, and a whole-check `target_scope = ""` `green` verdict may satisfy targeted lookups for the same `(base_sha, check_id, registry_digest)` only when whole-check green strictly implies every subset passes (never the reverse, and never whole-check `red` implying a specific subset is red unless the whole-check replay itself was requested).

#### What is memoized and how invalidation preserves [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3)

- **Only definite verdicts (`Known == true`) are persisted:** `green` (not in `out.Red`) and `red` (in `out.Red`). Any `cancelled`, `fault`, or `unknown` outcome (`FormatBaseReplayOutcome` in [`tools/tillr-drain/internal/storelog/base_replay_events.go`](../../tools/tillr-drain/internal/storelog/base_replay_events.go)) writes nothing to `base_replay_verdicts` ([Landing Principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)).
- **No wall-clock TTL; event-driven invalidation only:**
  1. Moving to a new `base_sha` or changing any check declaration (`registry_digest`) naturally misses the key.
  2. **Trunk-proof and evidence-registry supersession (preserving [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3)):** Before returning a memoized `red` row from `base_replay_verdicts`, `runReplay` checks existing pass proof records already consulted by `judgeTrunkChecks` (`green-<base_sha>.json` via `readGreenProofFile` and `heavy-progress.json` via `readProgressCheckProof`) and the `tillr-gate` evidence registry (`<git-common-dir>/tillr-gate/evidence/by-commit/<base_sha>.json` and, when a fingerprint is listed for `check_id`, its `by-key/<fp>.pass.json`, `by-key/<fp>.forget.json` tombstone, and `disabled`/contradicted status). The three outcomes are handled distinctly:
     - **Contradicted / `disabled` under [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3):** When both a `pass` and a `fail` record exist on the same fingerprint without a newer `forget` tombstone (or `classifyCheck` returns `checkresult.Disabled`), **never re-run the check** and never report it as `red` or as passed; delete the stale `red` memo row and return the disabled/non-red outcome (omitted from `ReplayOutcome.Red`), matching [Evidence Registry Section 3.2](../reference/tillr-evidence-registry-and-suite-guardrail.md#32-contradicted-checks-oq-er3).
     - **Clean `pass` supersession:** When `green-<base_sha>.json`, `heavy-progress.json`, or a non-contradicted `by-key/<fp>.pass.json` proves `check_id` passed on `base_sha`, replace/clear the stale `red` memo row and return the non-red (`green`) outcome directly without re-running.
     - **`tillr-gate forget` tombstone:** When `by-key/<fp>.forget.json` is newer than `base_replay_verdicts.recorded_at`, bypass the stale memo row, execute a fresh replay, and persist the new definite outcome.
  3. **Trunk proof remains independent:** `HeavyRunner` does not consult `base_replay_verdicts`, so post-merge trunk proofs continue detecting flaky tests and disabling them per test under [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3).
- **Log retention on `red` memo hits:** When returning a memoized `red` verdict, populate `ReplayOutcome.CheckLogs[check_id]` from `log_path` when the file still exists on disk (gracefully omitting `CheckLogs[check_id]` if the log file was cleaned up, while still returning `Known: true` and `check_id` in `Red`).

### 2.3 Per-check in-flight dedupe across lanes and processes (`D-BRF3`)

1. **Per-check in-process singleflight in `(*Loop).runReplay`:**
   - Replace `baseReplayFlightKey{baseSHA, checks}` (whole slice) in [`tools/tillr-drain/drain/base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go) with a single-check key `baseReplayFlightKey{baseSHA, checkID, registryDigest, targetScope}`.
   - Reuse the existing `baseReplayMu` and `baseReplayFlights` fields on `struct Loop` so `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) sees zero new fields or mutexes on `struct Loop`.
   - When `runReplay` receives multiple checks `[checkA, checkB]`:
     - First consult `base_replay_verdicts` (with invalidation check) for each check. Any memo hit is resolved immediately without acquiring a replay slot or creating a replay worktree.
     - For each remaining unmemoized check, join an existing in-flight `baseReplayFlight` for `(base_sha, check_id, registry_digest, target_scope)` or start one flight per check (waiting on all flights and merging `Red` and `CheckLogs` into one `ReplayOutcome`).
     - If one caller's `ctx` cancels while another waiter still references the flight (`flight.refs > 0`), the flight continues (preserving `context.WithoutCancel` reference-counted cancellation; wall-clock `baseReplayTimeout()` expiry is removed by [`D-BRD1`](./base-replay-deadline-alignment.md#D-BRD1)).
     - Waiters that join an in-flight replay do not increment `activeBaseReplays` or emit duplicate `drain.base-replay-started` events, preventing false `drain-base-replay-overlap` alerts ([`tools/tillr-watch/rules/drain-base-replay.toml`](../../tools/tillr-watch/rules/drain-base-replay.toml)).
2. **Cross-process in-flight dedupe via `base_replay_inflight`:**
   - When starting a fresh flight (no memo hit, no in-process flight), attempt `INSERT OR IGNORE INTO base_replay_inflight(...)` with `os.Getpid()`, `session_id`, `run_id`, and `started_at`.
   - If another live process already holds the `base_replay_inflight` row (verified via `PIDAlive(ownerPID)`, with `(*Loop).runCheckReplay` passing `stale = 0` per [`D-BRD3`](./base-replay-deadline-alignment.md#D-BRD3), which supersedes the original 30-minute wall-clock takeover; direct callers passing a positive `stale > 0` retain age expiry), wait briefly (polling the store on a bounded interval, respecting `ctx.Done()`) until `base_replay_verdicts` appears or the `base_replay_inflight` row clears; if the holding PID is dead (or past a direct caller's explicit `stale > 0`), take over the stale row atomically and execute the replay.
   - Always delete the `base_replay_inflight` row in the same transaction that persists a definite `base_replay_verdicts` row (or in `defer` on non-definite/cancelled outcomes), and clean stale rows for dead PIDs in `reconcileOrphanedBaseReplays`.

---

## 3. Mechanical empty-diff and fence fast-fail before judge or post-gate review (`D-BRF4`)

### 3.1 Shared empty-diff predicate and exemptions

Define one pure-Git helper in `tools/tillr-drain/drain/` (for example `emptyCandidateDiff(ctx, worktree, baseSHA, headSHA) (bool, error)`):

- Returns `true` when `headSHA == baseSHA`.
- Otherwise resolves `baseSHA^{tree}` and `headSHA^{tree}` (or `git diff --no-renames --name-only baseSHA..headSHA`) and returns `true` when both commits have identical root trees (zero changed paths, zero diff).
- **Fail closed on Git errors:** if Git cannot resolve `baseSHA` or `headSHA`, return the error so the caller records a fault rather than silently advancing or falsely calling it a no-op.

**Explicit exemptions (never refused as `RefusalNoOp` by empty-diff fast-fail):**

- Explicit `no_change` workflow exits (`RESULT: no_change` / `c.NoChange != nil`, routed through `verifyNoChange`).
- Item kinds with `AllowsResolvedElsewhere` (`tools/tillr/definition/definition.go`) when exiting cleanly with no commit.
- Comment items (`item.IsCommentItem`) and read-only `scout` items.
- `conflict-answer@v1` no-commit answers handled by `settleFiledRequestConflictNoCommit` (amendment JSON without `docs/` edit, `NO-AMENDMENT`, or `NEXT-ACTOR: build`).
- Automatic revert items (`IsRevertItem`) in `postGateReview` (already skipped by `SkipRevert`).
- Post-rebase empty diffs (`candidate.RebasedFromHead != ""` after `preRebaseRepairedTrunk` or `replayOffBaseCandidate`), which continue resolving via `settleAlreadyOnTrunk` per [Landing Principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall).

### 3.2 Three mechanical fast-fail seams

1. **Seam 1 — Workflow writing-node and join-stage settlement (`(*Loop).settleNodeFormat` and `(*Loop).settleJoinStage` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)):**
   - **Ordinary writing stages (`(*Loop).settleNodeFormat`, called by `(*Loop).settleNode`):** When a non-exempt writing stage (`effectiveAccess == "write"`, `!l.nonLanding`, `stage.Kind == "agent"`) ends `done` and the workflow has a downstream read-only evaluator/review stage (`verify` in `planned-build@v1`, `judge` in `work-then-judge@v1`, or `check` in `conflict-answer@v1` — i.e., `lastWriterBeforeEvaluator(d)` or a successor stage with `access == "read_only"` and `ending == "verdict"`):
     - Resolve the effective diff base (`fenceDiffBase` against the lane `base` for the cumulative candidate diff, and `nodeBase` for a single piece).
     - **Empty-diff fast-fail:** If `head == base` or `emptyCandidateDiff(ctx, target, diffBase, head)` is true (for the final write boundary before review, or for a single-writer `work` node), mark `nodeOutcome(ctx, d, "refused")`, record `l.refuse(ctx, c, result, RefusalNoOp)` with clear detail (`"node <id>: empty diff against base <short-sha>"`), abandon from base, and return **without** advancing to `verify`, `judge`, or `check`.
     - **Cumulative fence fast-fail:** At the final write boundary before a read-only evaluator stage, verify `l.fenceViolation(ctx, cumulativeCandidate)` on `diffBase..head` in addition to the per-node `changeFenceEscapeAt` on `nodeBase..head`. Any dirty worktree, deny-list hit, tools binary violation, mechanic boundary violation, or `scope_owns` escape marks `nodeOutcome(..., "refused")` and records `RefusalFence` before the evaluator stage dispatches.
   - **Joined parallel-writer stages (`(*Loop).settleJoinStage`):** Because `(*Loop).settleNodeFormat` returns `l.settleJoinStage(ctx, d, rec, base, result)` immediately when `joinStage(d)` is true (before reaching ordinary writing-node logic), enforce the cumulative `base..head` guard on `primaryWT := l.laneTarget(d.LaneID)` inside `settleJoinStage` **before** marking `l.nodeOutcome(ctx, d, "passed")` and calling `l.advanceNode` when `!l.nonLanding` and `next >= 0` targets a downstream read-only evaluator/verdict stage (such as `verify` after a synthesized `kind: "join"` stage from `workflow.SynthesizeJoinStages`):
     - Check `emptyCandidateDiff(ctx, primaryWT, diffBase, head)` -> `l.nodeOutcome(ctx, d, "refused")` + `l.refuse(..., RefusalNoOp)` and `l.fenceViolation(ctx, cumulativeCandidate)` -> `l.nodeOutcome(ctx, d, "refused")` + `l.refuse(..., RefusalFence)`, abandoning from base without advancing to `verify`.
2. **Seam 2 — Candidate pre-judge examination (`(*Loop).verifyStepOnce` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):**
   - Immediately after `l.fenceViolation(ctx, worker)` on the `!reattaching` path — and **before** `l.judgeCandidate` on both `!reattaching` and `reattaching` paths — run `emptyCandidateDiff(ctx, candidate.Worktree, diffBase, candidate.HeadSHA)` (for non-exempt candidates with `candidate.NoChange == nil`).
   - On an empty diff: if `candidate.RebasedFromHead != ""`, call `l.settleAlreadyOnTrunk(ctx, candidate)`; otherwise record `l.refuse(ctx, candidate, result, RefusalNoOp)` and return without dispatching `judgeCandidate`, gate, or `postGateReview`.
   - On the `reattaching` path, also run `l.fenceViolation(ctx, worker)` before `l.judgeCandidate` and refuse with `RefusalFence` on any escape.
3. **Seam 3 — Pre-post-gate-review guard (`(*Loop).postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)):**
   - After checking `postGateReviewEnabled`, `LaneReleasedForReplay()`, and `postGateHistory`, and **before** `postgatereview.Classify` / `postGateReaders` (for non-revert, non-`NoChange` candidates):
     - Check `emptyCandidateDiff(ctx, c.Worktree, diffBase, c.HeadSHA)`: if empty, record `RefusalNoOp` (or `settleAlreadyOnTrunk` when `c.RebasedFromHead != ""`) and return `advance = false` instead of letting `SkipEmptyDiff` silently advance an empty commit to landing.
     - Check `l.fenceViolation(ctx, worker)` (using `worker.HeadSHA = c.WorkerHeadSHA` when `c.WorkerHeadSHA != ""` so loop-generated mirror commits from `prepareCandidate` are evaluated consistently with `verifyStepOnce`): if non-empty, record `RefusalFence` and return `advance = false` without dispatching any post-gate reader.
   - `reviewrules.ClassifyCandidate` ([`tools/tillr/reviewrules/classify.go`](../../tools/tillr/reviewrules/classify.go)) and `postgatereview.Classify` ([`tools/tillr-drain/internal/postgatereview/classify.go`](../../tools/tillr-drain/internal/postgatereview/classify.go)) keep `SkipEmptyDiff` intact for direct pure-classification callers and existing unit tests.

---

## 4. State ownership, failure modes, invariants, and verification (`D-BRF5`)

### 4.1 Single-writer state ownership

| State | Single writer | Read by |
| :--- | :--- | :--- |
| `<git-common-dir>/tillr-gate/evidence/` (`Format: 3`) | Loop-owned `tillr-gate` runners (`TILLR_RUN_ID` unset) | `tillr-gate`, `HeavyRunner`, `tillr-drain` invalidation check, worker snapshot stager |
| `base_replay_verdicts` & `base_replay_inflight` in `.tillr/state.db` | `tillr-drain` clean base-replay orchestration (`runReplay`, `reconcileOrphanedBaseReplays`) | `(*Loop).runReplay` only |
| `RefusalNoOp` / `RefusalFence` refusal records | `tillr-drain` settlement (`settle`, `settleNodeFormat`, `settleJoinStage`, `verifyStepOnce`, `postGateReview`) | Drain planner, `why`, Observatory |

### 4.2 Failure modes and invariants

1. **No memoization of uncertain outcomes:** Timeout, context cancellation, restart pending (`errRestartPending`), or `Known == false` never writes `base_replay_verdicts` and always releases `base_replay_inflight`.
2. **No cross-subset poisoning:** Targeted Go subset replays (`ReplayGoCheck`) carry a non-empty `target_scope` digest and never write `target_scope = ""`.
3. **No stale red after pass, contradiction, or `forget`:** An [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) contradiction/`disabled` state drops the stale `red` row and yields the disabled/non-red outcome without re-running; a `green-<rev>.json`, `heavy-progress.json`, or clean evidence `pass` supersedes `red` to non-red without re-running; a newer `tillr-gate forget` tombstone forces a fresh replay.
4. **No false no-op on legitimate no-commit exits:** `RESULT: no_change`, `AllowsResolvedElsewhere`, comment items, read-only scout runs, `conflict-answer` no-commit amendments, and automatic reverts remain unaffected.
5. **Architecture and mirror guards:** Keep `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green (no new fields/mutexes added to `struct Loop`, internal layer DAG preserved) and run `just pack-sync` so `yolo-packs/tillr/` stays synchronized.

### 4.3 Required verification tests (build slice)

Targeted unit and regression tests in `tools/tillr-drain/drain/` (plus schema/DDL tests if applicable) must prove:

1. **Base-replay memoization (`green` and `red`):** Replaying `(base_sha, check_id, registry_digest)` once persists the verdict in `base_replay_verdicts`; a second lane (and a fresh `Loop` instance simulating restart on the same SQLite store) reuses both `green` and `red` verdicts without invoking `ReplayStep.Replay` again.
2. **Invalidation and [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) contradiction handling:**
   - Changing `base_sha` or `registry_digest`, or recording a `tillr-gate forget` tombstone newer than `recorded_at`, bypasses a memoized `red` verdict and re-executes replay.
   - Recording a clean `green-<base_sha>.json` / `heavy-progress.json` / evidence `pass` supersedes a memoized `red` row to non-red (`green`) without re-executing replay.
   - Recording an [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) contradiction (`pass` + `fail` on the same fingerprint with no newer `forget` tombstone) drops the stale `red` row and returns the disabled/non-red outcome with zero replay executions.
3. **Non-memoized uncertainty and targeted scope isolation:** A `Known == false` or cancelled replay writes no memo row; a targeted Go subset replay (`target_scope != ""`) never satisfies or poisons a whole-check (`target_scope == ""`) or different-subset replay.
4. **Per-check concurrent singleflight:** Concurrent `runReplay` calls for `[checkA]` and `[checkA, checkB]` on the same `base_sha` execute `checkA` once, execute `checkB` once, share `checkA`'s outcome across both callers, and do not leave `active_replays > 1` overlap for `checkA`; a stale dead-PID `base_replay_inflight` row is taken over cleanly.
5. **Empty-diff fast-fail before `verify`/`judge` and `postGateReview`:**
   - A `work` node in `planned-build@v1` or `work-then-judge@v1` ending `done` with `head == base` or an empty `git commit --allow-empty` diff is refused mechanically with `RefusalNoOp` with zero `verify`/`judge` dispatches.
   - A distinct zero-diff commit (`head != base`, `base^{tree} == head^{tree}`) reaching `verifyStepOnce` or `postGateReview` is refused mechanically with `RefusalNoOp` with zero `judgeCandidate` or post-gate reader sessions.
   - Post-rebase empty diffs (`RebasedFromHead != ""`) still settle as `already-on-trunk`, and explicit `no_change` exits still reach `verifyNoChange`.
6. **Fence fast-fail before `verify`/`judge` and `postGateReview`:**
   - An out-of-fence or deny-list candidate on the `reattaching` path in `verifyStepOnce`, on a synthesized `kind: "join"` boundary in `settleJoinStage`, on an ordinary writing boundary in `settleNodeFormat`, or reaching `postGateReview` is refused mechanically with `RefusalFence` with zero LLM judge/verify/post-gate reader sessions launched.

---

## 5. Decision Ledger

All five decisions below are **designer's decisions** (synthesized from operator request Flapboard `TILLR-220` and settled repository invariants); none is an owner ruling, and the owner may overturn any of them. Owner rulings [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) and [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) remain binding.

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-BRF1"></a>`D-BRF1` | **Designer's decision (synthesized from operator request Flapboard `TILLR-220`; the owner may overturn this).** Keep `<git-common-dir>/tillr-gate/evidence/` (`D-ER3`) as the sole `tillr-gate` check-evidence registry for candidate gating and trunk proof, and store base-replay acquittal memos in a drain-local SQLite table (`base_replay_verdicts`) in `.tillr/state.db` written only by `tillr-drain` outside worker runs ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)). **Rejected:** reusing `FAIL` records inside `tillr-gate`'s `treeMemory.run` (which would hide flake contradictions during gating and trunk proof and undermine [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3)), or replacing `<git-common-dir>/tillr-gate/evidence/` with SQLite (which breaks `tillr-gate` standalone evidence sharing). | 2026-12-17, designer | [Section 2.1](#21-boundary-with-the-shared-tillr-gate-evidence-registry-d-brf1) | Unbuilt |
| <a id="D-BRF2"></a>`D-BRF2` | **Designer's decision (synthesized from operator request Flapboard `TILLR-220`; the owner may overturn this).** Key `base_replay_verdicts` by `(base_sha, check_id, registry_digest, target_scope)`, persist only definite `Known == true` (`green` or `red`) verdicts, isolate targeted Go subset replays (`ReplayGoCheck`) via non-empty `target_scope`, fail closed when `registry_digest` is unavailable, and reconcile memoized `red` rows against live evidence without violating [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3): an [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) contradiction/`disabled` check drops the stale `red` row and yields the disabled/non-red outcome without re-running; a clean trunk-proof or evidence `pass` supersedes `red` to non-red without re-running; and changing `base_sha`/`registry_digest` or a newer `tillr-gate forget` tombstone triggers a fresh replay. **Rejected:** wall-clock TTL expiry (violates `D-ER2`), re-running a contradicted check on [`OQ-ER3`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3) (violates the standing ruling that no runner runs a contradicted check for a verdict), memoizing `Known == false` timeouts/errors (violates Landing Principle 8), or keying targeted Go subset replays under whole-check `(base_sha, check_id, registry_digest)` (cross-test poisoning). | 2026-12-17, designer | [Section 2.2](#22-memo-schema-keying-registry_digest-and-invalidation-d-brf2) | Unbuilt |
| <a id="D-BRF3"></a>`D-BRF3` | **Designer's decision (synthesized from operator request Flapboard `TILLR-220`; the owner may overturn this).** Decompose `(*Loop).runReplay` in-process singleflight from whole check-slice keys to per-check `(base_sha, check_id, registry_digest, target_scope)` keys (reusing `baseReplayMu`/`baseReplayFlights` on `struct Loop` to keep `TestArchitecture` green), backed by a SQLite `base_replay_inflight` lease row with PID-liveness takeover for cross-process dedupe. **Amended 2026-12-20 (designer):** the original `baseReplayTimeout()` wall-clock lease-takeover and flight-timeout clauses are superseded by [`D-BRD1`](./base-replay-deadline-alignment.md#D-BRD1) and [`D-BRD3`](./base-replay-deadline-alignment.md#D-BRD3) (`(*Loop).runReplayFlight` imposes no wall-clock timeout and `(*Loop).runCheckReplay` passes `stale = 0` so `base_replay_inflight` uses `PIDAlive`-only retention, preserving age expiry only when a direct caller passes `stale > 0`). **Rejected:** keeping whole-slice flight keys (fails to dedupe overlapping check subsets like `[A]` vs `[A, B]`), or relying solely on `ProcessSteps.replayFlights` (which keys by lane `worktree` and cannot dedupe across lanes). | 2026-12-17 (amended 2026-12-20), designer | [Section 2.3](#23-per-check-in-flight-dedupe-across-lanes-and-processes-d-brf3) | Unbuilt |
| <a id="D-BRF4"></a>`D-BRF4` | **Designer's decision (synthesized from operator request Flapboard `TILLR-220`; the owner may overturn this).** Enforce a shared pure-Git empty-diff (`head == base` or `base^{tree} == head^{tree}`) and `fenceViolation` fast-fail mechanically at all three pre-review seams — workflow writing-node and join-stage settlement before evaluator stages (`settleNodeFormat` for ordinary writing stages and `settleJoinStage` for synthesized `kind: "join"` parallel-writer stages), candidate pre-judge examination including `reattaching` (`verifyStepOnce`), and pre-reader entry in `postGateReview` — while preserving `TakeBoundary` (`D-NAB3`), `SkipEmptyDiff` in `reviewrules.ClassifyCandidate`, `settleAlreadyOnTrunk` for post-rebase empty diffs, and legitimate no-commit exemptions (`no_change`, `AllowsResolvedElsewhere`, comments, read-only scouts, `conflict-answer` no-commit answers, automatic reverts). **Rejected:** changing `reviewrules.ClassifyCandidate` to treat empty diffs as a refusal (breaks pure classification separation), wiring cumulative join guards only in `settleNodeFormat` (bypassed by `joinStage(d)` returning `settleJoinStage` early), or removing `TakeBoundary` (weakens `D-NAB3` Layer 3 audit). | 2026-12-17, designer | [Section 3](#3-mechanical-empty-diff-and-fence-fast-fail-before-judge-or-post-gate-review-d-brf4) | Unbuilt |
| <a id="D-BRF5"></a>`D-BRF5` | **Designer's decision (synthesized from operator request Flapboard `TILLR-220`; the owner may overturn this).** Keep all changes within `tools/tillr-drain` (plus `yolo-packs/tillr/` via `just pack-sync`), respect `TestArchitecture` (`struct Loop` ceiling and internal layer DAG), and verify both behaviors with deterministic unit/regression tests rather than historical telemetry counts. **Rejected:** coupling verification to live store telemetry counts not present in the tracked tree. | 2026-12-17, designer | [Section 4](#4-state-ownership-failure-modes-invariants-and-verification-d-brf5) | Unbuilt |
