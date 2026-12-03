---
title: "Owed live-environment proof"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: d9f866ff8f55e11dcfb318c4bfb623fe17c6529f
covers:
  - tools/tillr-gate/checkfiles.go
  - tools/tillr-gate/checks.go
  - tools/tillr-gate/classify.go
  - tools/tillr-gate/plan.go
  - tools/tillr-gate/registry.go
  - tools/tillr-gate/run.go
  - tools/tillr-item/item/claim_class.go
  - tools/tillr-item/item/claim.go
  - tools/tillr-item/item/schema.go
  - tools/tillr-item/item/terminal_evidence.go
  - tools/tillr-item/item/evaluator.go
  - tools/tillr-item/item/live_run.go
  - tools/tillr-item/item/verdict.go
  - tools/tillr-loop/loop/loop.go
  - tools/tillr-view/payloads.go
  - tools/tillr-view/serveread.go
  - tools/tillr-view/counts.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/web/src/components/OwedProofBand.tsx
  - tools/tillr-view/web/src/components/QueueRail.tsx
  - tools/tillr-view/web/src/components/FinishedBand.tsx
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/internal/lanepool/lane_base.go
  - tools/tillr-drain/internal/liverun/
  - tools/tillr-drain/drain/post_landing.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/pass.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/returned.go
  - tools/tillr-drain/main.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-watch/rules/live-env-unavailable.toml
  - tools/tillr-watch/rules/live-check-preexisting-red.toml
tags:
  - tillr
  - item
  - drain
  - gate
  - view
  - watch
  - live-proof
  - reference
summary: "How an item carrying a live-run criterion lands once its pre-merge criteria are met, stays visible on owed-proof surfaces across tillr-view waiting and the Web Observatory until proved, holds blocked_by and flags after dependents, runs declared tier: live checks post-landing under a capacity-1 per-environment lease outside worker lanes with tip coalescing and bisection, and reopens the same item with its scrubbed failure log on a real live failure."
related:
  - ./gate.md
  - ./authority-not-approval.md
  - ./tillr-item-states.md
  - ./tillr-judge-and-lifecycle.md
  - ./tillr-per-step-question-holds.md
  - ../design/landing-principles.md
  - ../design/tillr-hosted-ci-watch.md
  - ../design/tillr-vocabulary.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Owed live-environment proof

**Status:** Verified 2026-12-03 against `d9f866ff8f55e11dcfb318c4bfb623fe17c6529f` (built across `95833c6a`, `90a3e2c8`, `f0adb34e`, `8a66f473`, `1ff0f1d9`, `89f7fd9a`, and `8720199b`). UNMEASURED: no run against a real external live environment is recorded; every automated test drives a stand-in live check. [`OQ-LP1`](#OQ-LP1)–[`OQ-LP3`](#OQ-LP3) and [`D-LP1`](#D-LP1)–[`D-LP7`](#D-LP7) in [Why it's this way](#8-why-its-this-way) are designer's decisions answering a filed operator request — not owner rulings, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

An item whose criterion carries `claim_class: "live-run"` separates pre-merge landing readiness from post-merge live-environment verification: it lands once its pre-merge criteria are met, stays visible on per-item owed-proof surfaces until a serialized post-landing `tier: "live"` check proves a trunk commit containing that landing, and returns to `in-queue` under its own item identifier carrying its scrubbed failure log if the live run fails.

| Component | Lives in |
| :--- | :--- |
| `tier: "live"` check schema, `environment` / `unavailable_exit_code` validation, mode exclusion, and `--live` runner | [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), [`tools/tillr-gate/classify.go`](../../tools/tillr-gate/classify.go), [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go), [`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go), [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) |
| `ClaimLiveRun = "live-run"`, `live_check` column, monotonic hardening, landing barrier, and verdict provenance | [`tools/tillr-item/item/claim_class.go`](../../tools/tillr-item/item/claim_class.go), [`tools/tillr-item/item/claim.go`](../../tools/tillr-item/item/claim.go), [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go), [`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go), [`tools/tillr-item/item/live_run.go`](../../tools/tillr-item/item/live_run.go), [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) |
| Pre-merge `tillr-loop verdict` skip for `live-run` criteria | [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) |
| Queue view owed-proof projection, dependent flags, `tillr-view waiting`, and Observatory UI | [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go), [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go), [`tools/tillr-view/counts.go`](../../tools/tillr-view/counts.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), [`OwedProofBand.tsx`](../../tools/tillr-view/web/src/components/OwedProofBand.tsx), [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx), [`FinishedBand.tsx`](../../tools/tillr-view/web/src/components/FinishedBand.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) |
| Hold reasons (`live-proof-owed`, `upstream-live-failed`) and dependent scheduler | [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) |
| Post-landing live coordinator, per-environment lease, coalescing, bisection, mechanical verdicts, failure reopen, and CLI | [`tools/tillr-drain/internal/liverun/`](../../tools/tillr-drain/internal/liverun/), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) |
| Event contract and watch alert rules | [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), [`tools/tillr-watch/rules/live-env-unavailable.toml`](../../tools/tillr-watch/rules/live-env-unavailable.toml), [`tools/tillr-watch/rules/live-check-preexisting-red.toml`](../../tools/tillr-watch/rules/live-check-preexisting-red.toml) |

**Reads with:** [`gate.md`](./gate.md) (check declarations, tiers, and stall watchdog), [`authority-not-approval.md`](./authority-not-approval.md) (mechanical, delegated, and owner verdicts), [`tillr-item-states.md`](./tillr-item-states.md) (`landed` terminal evidence), [`landing-principles.md`](../design/landing-principles.md) (throughput, verdicts, and named movers), and [`tillr-hosted-ci-watch.md`](../design/tillr-hosted-ci-watch.md) (post-publication remote observation).

**Terms:**

- **`live-run` criterion class:** the fifth stored `item_criteria.claim_class` value (`"live-run"`) declaring that a criterion is proved only by running against a real live environment after the item's commit lands on the trunk (distinct from a pre-merge `verification-only` check or a worker-lane workflow stage).
- **Owed live proof:** the projected state of a `live-run` criterion on a `landed` item that has no `done` verdict recorded after the item's latest unreverted `landings` row (not an extra stored item state or an eighth `ProjectItemState`).
- **Live check:** a check declaration in `[gate] checks_dir` with `"tier": "live"`, `"scope": "tree"`, and a mandatory `"environment"` slug, executed post-landing by `tillr-drain` (excluded from `--offer`, `--fast-tree`, `change-gate`, and `--heavy-tree`).
- **Live-environment lease:** an exclusive per-environment `flock` (`max_concurrency = 1` per named `environment`) held by `tillr-drain` over `<lane-root>/.live/<environment>/worktree` while a live check executes, outside the worker `lanes` table.
- **Live-proof dependency flag:** a structured read-only marker (`LiveProofDependencyFlag`) on a downstream item (`blocked_by` or `after`) showing that an upstream `landed` blocker still owes (`"owed"`) or failed (`"failed"`) a `live-run` proof; clears automatically once the upstream proof is recorded `done`.
- Existing terms (**item**, **criterion**, **candidate**, **lane**, **verdict**, **trunk**) keep their definitions in [the vocabulary](../design/tillr-vocabulary.md#5-the-words) and [authority, not approval](./authority-not-approval.md#terms).

---

## 1. Overview and state ownership

```mermaid
sequenceDiagram
    participant W as Worker Lane
    participant L as tillr-land and store
    participant R as internal/liverun (env lease)
    participant V as Queue View and Dependents

    W->>L: pass pre-merge gate and squash L1
    L->>L: c1 done, item enters landed (c2 live-run owed on L1)
    L->>V: list item in OwedProofBand, hold blocked_by / flag after dependents
    L->>R: wake environment lease E
    R->>R: run tier live check on L1 -> exit 1 (failure)
    R->>L: WriteTx drain.live-run(fail) + c2 not-done + SetState(landed to in-queue)
    L->>V: queued dependents blocked, in-flight held at land, landed dependents flagged failed
    L->>W: stage same item on current tip with live.logs failure log
    W->>L: commit forward fix, pass gate, squash L2 -> item landed (c2 owed on L2)
    L->>R: wake environment lease E on tip containing L2
    R->>R: run tier live check -> exit 0 (pass)
    R->>L: WriteTx drain.live-run(pass) + c2 done
    L->>V: clear OwedProofBand and release all dependent flags and holds
```

### One writer per state surface

| State surface | Single writer | Readers |
| :--- | :--- | :--- |
| `item_criteria` (`claim_class = "live-run"`, `live_check`, `state`) and `item.verdict` | `tillr-item` (`apply` / `sync` for definition; `RecordVerdict` and `WithdrawVerdicts` for state) | `tillr-drain`, `tillr-loop`, `tillr-view` |
| `items.state` (`in-queue` $\leftrightarrow$ `landed` transitions) | `tillr-item` (`SetStateWithReceipt`, invoked by `tillr-drain`) | `tillr-drain`, `tillr-view`, `tillr-watch` |
| `<checks_dir>/*.json` (`"tier": "live"`) | Repository commits | `tillr-gate` (`checks --live`), `tillr-drain` (`internal/liverun`) |
| `<root>/.tillr/loop/live/<env>/lease.lock` and `<lane-root>/.live/<env>/worktree` | `tillr-drain` (`internal/liverun`) | None (private to the active live runner for `<env>`) |
| `<root>/.tillr/loop/live-logs/<env>/<sha>-<check_id>.log` | `tillr-drain` (`internal/liverun`, secret-scrubbed and bounded) | `LaneStager` (copying to `<run-scratch>/live.logs/`), `tillr-view` |
| `drain.live-run`, `drain.live-env-error`, `drain.live-env-ok` events in `.tillr/state.db` | `tillr-drain` (`internal/liverun`, `owner = "tillr-drain"`) | `RecordVerdict` evidence validation, `tillr-view`, `tillr-watch` |
| `owed_proofs` and `live_proof_flags` projections | Computed read-only on demand by `tillr-view` and `tillr-drain` | CLI (`tillr-view waiting`, `tillr drain why`) and Web Observatory (`/api/v1/snapshot`) |

`tools/tillr-land` is unchanged: it verifies `gate.verdict.json` for pre-merge checks and squashes onto the trunk without knowing about `live-run`.

---

## 2. The `live-run` criterion class, landing barrier, and verdict authority

### 2.1 Criterion schema, monotonic hardening, and the landing barrier

`ClaimLiveRun = "live-run"` in [`tools/tillr-item/item/claim_class.go`](../../tools/tillr-item/item/claim_class.go) adds a fifth claim class alongside an additive `live_check TEXT NOT NULL DEFAULT ''` column on `item_criteria` in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) ([`D-LP1`](#D-LP1)):

```json
{
  "criterion_id": "c2",
  "text": "The live staging product accepts the step's request end to end",
  "claim_class": "live-run",
  "live_check": "product-live-smoke"
}
```

1. **Monotonic authority lattice (`checkClaimMove` in [`claim.go`](../../tools/tillr-item/item/claim.go)):** `verification-only` may harden to `live-run`, and `live-run` may harden to `owner-only`. Weakening `live-run` back to `verification-only`, moving sideways between `live-run` and `direction` or `red-gate-triage`, or omitting an unjudged `live-run` criterion during `sync` is refused as `claim-class-weakened`.
2. **Pre-merge exclusion:** `tillr-loop verdict` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) records `done` only on `verification-only` criteria and leaves `live-run` criteria unretired. Pre-merge agent evaluators ([`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go)) exclude `live-run` from pre-merge `judge_classes`.
3. **Landing barrier (`checkLandedCriteria` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go)):** Entering `state = "landed"` requires `len(criteria) > 0`, every criterion with `claim_class != "live-run"` in `state == "done"`, and no `live-run` criterion in `{"blocked", "defective"}`.
4. **Sequence-watermark projection across repair cycles:** Let `L_seq` and `L_sha` be the `event_seq` and `trunk_after` of the item's latest unreverted `landings` row (`result = 'landed'`). On a `landed` item, a `live-run` criterion is **proved** iff an `item.verdict` event for `(item_id, criterion_id, criterion_hash)` with `verdict == "done"` exists at `seq > L_seq` (and after any `item.verdicts-withdrawn` event); otherwise it is **owed on `L_sha`**. Re-landing a forward fix `L2` advances `L_seq` past `L1`'s `not-done` verdict and projects the criterion as owed on `L2` without erasing `L1`'s history.
5. **Degenerate inputs:**
   - Zero `live-run` criteria: every criterion must be `done` at landing.
   - All criteria `live-run`: permitted (`len(criteria) >= 1`); the candidate still passes the pre-merge gate before `tillr-land` merges it, then enters `landed` owing those proofs.
   - Empty `live_check` (`""`): legal for one-off items without a declared live check; the item stays on the owed-proof list with `live_state = "manual"` and `mover = "the owner"`.

### 2.2 Verdict provenance and independence

`RecordVerdict` in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) delegates `live-run` validation to [`tools/tillr-item/item/live_run.go`](../../tools/tillr-item/item/live_run.go) (reading `drain.live-run` events from `.tillr/state.db` through `store.Reader` with zero cross-module imports from `tools/tillr-drain`), enforcing [`D-LP2`](#D-LP2) and [`OQ-LP1`](#OQ-LP1):

| Actor kind | Allowed on `live-run`? | Required evidence and store checks | Refusal code on violation |
| :--- | :--- | :--- | :--- |
| **`mechanical` (`drain/live-run`)** | Yes (`done` or `not-done` only, [`OQ-LP1`](#OQ-LP1)) | `evidence` cites `live-run:<id>` matching a stored `drain.live-run` event whose `check_id` matches `live_check` (when set), whose `result` matches (`"pass"` $\leftrightarrow$ `"done"`, `"fail"` $\leftrightarrow$ `"not-done"`), and whose `covered_items` includes `(item_id, L_sha)` | `claim-class-actor` (`blocked`/`defective`); `live-evidence-missing` (missing/mismatched `drain.live-run` or `gate.verdict.json` only) |
| **`agent` (post-landing read-only evaluator)** | Yes, when bound as a post-landing evaluator | Passes `checkIndependence` against every worker run and session that authored any landing of `item_id`, matches the persisted evaluator binding, and cites `live-run:<id>` in `evidence` | `self-judging`, `evaluator-selection`, `live-evidence-missing` |
| **`human` (the owner)** | Always (`done`, `not-done`, `blocked`, `defective`) | Non-empty `evidence` pointers | `verdict-evidence` |
| **Worker lane agent or `tillr-loop verdict`** | Never | Pre-merge `gate.verdict.json` verdicts and lane worker self-judging are refused unconditionally | `live-evidence-missing`, `claim-class-actor`, or `self-judging` |

---

## 3. Queue view, owed-proof surfaces, and dependent holding/flagging

### 3.1 Read model, Web Observatory, and CLI queue views

`ProjectItemState` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) keeps its closed seven-state vocabulary (`"finished"` on `landed` items, pinned by `TestProjectItemStateNeverInventsAnEighthState`) while surfacing owed live proofs on both the Web Observatory and `tillr-view waiting` ([`D-LP3`](#D-LP3)):

1. **Shared read model ([`payloads.go`](../../tools/tillr-view/payloads.go), [`serveread.go`](../../tools/tillr-view/serveread.go), [`counts.go`](../../tools/tillr-view/counts.go)):**
   - `ItemView.owed_proofs` (`OwedProof[]`, omitted when empty): one entry per unproved `live-run` criterion on a `landed` item with `criterion_id`, `text`, `live_check`, `environment`, `landed_sha`, `live_state` (`"queued"`, `"running"`, `"probe-error"`, or `"manual"`), optional `live_run_id`, `mover`, and `since`.
   - `SnapshotData.owed_proofs` (`QueueOwedProofSummary[]`, oldest-landed first): every `landed` item with non-empty `owed_proofs`, plus `dependent_count`.
   - `ItemView.live_proof_flags` (`LiveProofDependencyFlag[]`, omitted when empty): attached to direct and transitive dependents (`blocked_by` or `after`) whose upstream blocker owes (`status: "owed"`) or failed (`status: "failed"`) a live proof.
   - Older stores without the `live_check` column are read cleanly without error.
2. **Web Observatory (`tools/tillr-view/web/src/components/`):**
   - [`OwedProofBand.tsx`](../../tools/tillr-view/web/src/components/OwedProofBand.tsx) renders in [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx) between `NowBand` and `FinishedBand` when `snapshot.owed_proofs.length > 0` and renders nothing when empty.
   - `QueueRow` in [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx) renders dependent chips for non-empty `live_proof_flags` (held vs. flagged).
   - [`FinishedBand.tsx`](../../tools/tillr-view/web/src/components/FinishedBand.tsx) badges unsettled landed items (`"landed · owes live proof (K)"` / `"landed · upstream live failed"`).
   - [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) displays bound `landed_sha`, live runner state, latest log link, and upstream `live_proof_flags`.
3. **CLI (`tillr-view waiting` in [`waiting.go`](../../tools/tillr-view/waiting.go) and `tillr drain why`):**
   - `tillr-view waiting` prints an **Owed live proofs** block (and top-level `owed_proofs` in `--json`) and appends `[flagged: <blocker> owes live proof <criterion_id>]` to unheld flagged dependents' `WHY` column.
   - [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) maps `live-proof-owed` (`waits on work`, `live`) and `upstream-live-failed` (`waits on work`, `land`).

### 3.2 Dependent holding versus flagging while a proof is owed

`LiveProofBlockersPure` in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) (bridged through [`lanepool_bridge.go`](../../tools/tillr-drain/drain/lanepool_bridge.go) and wired into [`plan.go`](../../tools/tillr-drain/drain/plan.go) and [`pass.go`](../../tools/tillr-drain/drain/pass.go)) implements [`OQ-LP2`](#OQ-LP2):

- **`blocked_by` dependents:** held in `in-queue` under `ReasonLiveProofOwed = "live-proof-owed"` without consuming a worker lane until the upstream `live-run` criterion is recorded `done`.
- **`after` dependents:** flagged with `live_proof_flags` (`status: "owed"`) across `QueueRail` and `tillr-view waiting` while remaining eligible to stage, gate, and land.
- **Unrelated items:** unaffected and continue draining at full lane capacity.

Dependent flagging, holding, and immediate release on proof recording are pinned by `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` in [`tools/tillr-view/owed_proof_test.go`](../../tools/tillr-view/owed_proof_test.go) and `TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded` in [`tools/tillr-drain/drain/live_proof_test.go`](../../tools/tillr-drain/drain/live_proof_test.go).

---

## 4. Declared `tier: "live"` checks, per-environment lease, coalescing, and bisection

### 4.1 Declared `tier: "live"` check schema and `--live` runner

A repository declares a live check in `[gate] checks_dir` (`tools/gate/checks/` by default) as a JSON file ([`D-LP4`](#D-LP4)):

```json
{
  "id": "product-live-smoke",
  "label": "Build and verify request flow against the live staging product",
  "command": ["tools/live/run-product-smoke"],
  "scope": "tree",
  "tier": "live",
  "environment": "staging-product",
  "unavailable_exit_code": 75,
  "timeout_ms": 1200000,
  "reads": ["cmd/", "internal/protocol/"],
  "tools": ["go", "git"]
}
```

Validation and selection in `tools/tillr-gate`:

- [`checkfiles.go`](../../tools/tillr-gate/checkfiles.go) requires `scope == "tree"` and a non-empty `environment` matching `^[a-z0-9][a-z0-9_-]*$` on every `"tier": "live"` check, defaulting `unavailable_exit_code` to `75` (`EX_TEMPFAIL`).
- [`checks.go`](../../tools/tillr-gate/checks.go), [`plan.go`](../../tools/tillr-gate/plan.go), and [`registry.go`](../../tools/tillr-gate/registry.go) exclude `tier: "live"` from `--offer`, `--fast-tree`, `change-gate`, and `--heavy-tree`, selecting live checks exclusively under `tillr-gate checks --live --only <id> --head <sha> --worktree <dir> --logs <dir>`.
- `timeout_ms` remains a measured target rather than a hard wall-clock kill ([`D-GR15`](./gate.md#budgets-and-the-stall-watchdog)); only `watchdog.go`'s 60-second zero-output, zero-CPU stall detector terminates a hung command as `stalled`.

### 4.2 Per-environment lease outside worker lanes, coalescing, and bisection

[`tools/tillr-drain/internal/liverun/`](../../tools/tillr-drain/internal/liverun/) runs inside `Loop.actors` ([`tools/tillr-drain/internal/bgactors/state.go`](../../tools/tillr-drain/internal/bgactors/state.go), wired in [`post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) and [`loop.go`](../../tools/tillr-drain/drain/loop.go)) with zero fields or mutexes added to `struct Loop` ([`D-LP5`](#D-LP5)):

1. **Zero in-lane execution:** `tillr-gate` never selects `tier: "live"` in lane or pre-merge runs, and `internal/liverun` runs outside worker lanes and outside `.tillr/state.db`'s `lanes` table.
2. **Capacity-1 per-environment lease ([`lease.go`](../../tools/tillr-drain/internal/liverun/lease.go)):** Before executing a check for environment `E`, `TryAcquireLease` acquires an exclusive `flock` on `<root>/.tillr/loop/live/<E>/lease.lock`, and `EnsureWorktree` checks out the target commit into detached worktree `<lane-root>/.live/<E>/worktree`. At most one live command runs on `E` at a time, zero worker lanes wait on `E`, and distinct environments run independently in parallel.
3. **Triggers and on-demand CLI:** Woken on `landed` transitions owing a `live_check`, on `tillr-drain loop` startup when owed proofs exist, and on demand via `tillr drain live-run [--environment <E>]` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)). When no live proof is owed, `Coordinator` sleeps and spawns zero child processes.
4. **Coalesced happy path and $\lceil \log_2 k \rceil$ failure bisection ([`coordinator.go`](../../tools/tillr-drain/internal/liverun/coordinator.go), [`verdict.go`](../../tools/tillr-drain/internal/liverun/verdict.go)):**
   - When items $I_1, \dots, I_k$ (landed at $L_1 \prec \dots \prec L_k$) owe check $C$ on environment `E`, `Coordinator` evaluates $C$ once at the newest trunk commit $T$ containing $L_k$. On exit `0` (`pass`), `appendLivePass` records one `drain.live-run` (`result = "pass"`, `covered_items = [I_1..I_k]`) and mechanical `done` verdicts (`MechanicalActor = "drain/live-run"`) for all $k$ items in one transaction.
   - On exit `1` (`fail`), `Coordinator` retains `E`'s lease, checks baseline $B_0 = \text{parent}(L_1)$ (unless already recorded `pass`), and bisects $L_1 \dots L_k$ in $\lceil \log_2 k \rceil$ runs to isolate the earliest breaking landing $L_j$. Items $I_1 \dots I_{j-1}$ receive `done` from the passing runs below $L_j$; only $I_j$ is convicted and reopened.
   - If $B_0$ itself already fails $C$, `Coordinator` records `drain.live-run` with `attribution = "pre-existing"`, leaves $I_1 \dots I_k$ in `landed` without blaming them, and [`tools/tillr-watch/rules/live-check-preexisting-red.toml`](../../tools/tillr-watch/rules/live-check-preexisting-red.toml) opens one deduplicated `live-check-preexisting-red` episode per `check_id` (clearing on the next passing `drain.live-run` for that check).

---

## 5. Environment unavailability versus failed proofs

[`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), [`tools/tillr-gate/classify.go`](../../tools/tillr-gate/classify.go), and [`tools/tillr-drain/internal/liverun/runner.go`](../../tools/tillr-drain/internal/liverun/runner.go) separate environment faults from code failures ([Landing Principle §8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)):

- Exit code `unavailable_exit_code` (default `75`, `EX_TEMPFAIL`), runner errors (`4`), and 60-second progress stalls (`6`) classify as `checkresult.Unknown` (`OutcomeUnavailable` / `OutcomeStalled`), never as a failing verdict.
- On any `Unknown` outcome, `Coordinator` writes scrubbed output under `<root>/.tillr/loop/live-logs/`, appends `drain.live-run` (`result = "error"` or `"stalled"`) and transition-deduplicated `drain.live-env-error` (`environment = E`), writes **zero** `item.verdict` records, and leaves owed items in `landed` (`live_state = "probe-error"`).
- [`tools/tillr-watch/rules/live-env-unavailable.toml`](../../tools/tillr-watch/rules/live-env-unavailable.toml) opens one deduplicated `live-env-unavailable` episode per `environment` on `drain.live-env-error` and clears it on `drain.live-env-ok`.
- `Coordinator` probes environment recovery with exponential backoff starting at `minEnvBackoff = 30s` and capping at `maxEnvBackoff = 300s` (bypassed immediately by `tillr drain live-run --environment <E>`), emitting `drain.live-env-ok` once the environment answers again.

---

## 6. Failed live run reopen and dependent reconciliation

### 6.1 Reopening the convicted landed item

On an attributed live-run failure ([`D-LP6`](#D-LP6), [`OQ-LP3`](#OQ-LP3)), `tillr-drain` leaves $L_1$ on the trunk (forward repair rather than revert) and returns the failure directly to the same item $I$ ([`tools/tillr-drain/internal/liverun/reopen.go`](../../tools/tillr-drain/internal/liverun/reopen.go)):

1. **Scrubbed bounded log ([`scrub.go`](../../tools/tillr-drain/internal/liverun/scrub.go)):** `ScrubSecrets` redacts bearer/OAuth/GitHub tokens, authorization headers, and URL userinfo; `BoundLog` caps the log at `MaxLiveLogBytes = 2 MiB`; `WriteScrubbedLog` writes `<root>/.tillr/loop/live-logs/<env>/<sha>-<check_id>.log`.
2. **Atomic reopen transaction (`appendLiveFail` in [`reopen.go`](../../tools/tillr-drain/internal/liverun/reopen.go)):** In one `store.WriteTx`, `Coordinator` appends `drain.live-run` (`result = "fail"`), records a mechanical `not-done` verdict on $I$'s `live-run` criterion citing `live-run:<id>`, `commit:<L_1>`, and `log:<logPath>`, moves the **same item** `landed -> in-queue` via `SetStateWithReceipt` (`By: "tillr-drain"`), and appends `drain.refusal` (`step = "live-run"`).
3. **Fresh landing required:** `currentTerminalEvidence` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) requires a new `landings` row with `event_seq` after the `landed -> in-queue` return before $I$ can re-enter `landed`.
4. **Repair brief staging and repeat escalation:** `StageFailureLogs` copies the scrubbed log into `<run-scratch>/live.logs/` during [`stage.go`](../../tools/tillr-drain/drain/stage.go) so the reopened worker (resuming its warm session when available) repairs forward on the current trunk tip. If $L_2$ fails the live check with the same normalized failure digest as $L_1$, `repeatedEnding` in [`returned.go`](../../tools/tillr-drain/drain/returned.go) routes $I$ to the `design` seat instead of repeating worker turns (pinned by `TestRepeatedIdenticalLiveFailureRoutesToDesignNotTheWorker` in [`tools/tillr-drain/drain/live_proof_test.go`](../../tools/tillr-drain/drain/live_proof_test.go)).

### 6.2 Reconciling dependents across three cohorts

When $I$ reopens from `landed` to `in-queue` on a failed live run, [`FailedItemSet`](../../tools/tillr-drain/internal/liverun/failed.go), [`plan.go`](../../tools/tillr-drain/drain/plan.go), [`pass.go`](../../tools/tillr-drain/drain/pass.go), and [`counts.go`](../../tools/tillr-view/counts.go) reconcile all three dependent cohorts ([`D-LP7`](#D-LP7)):

| Dependent cohort | Behavior while $I$ is reopened in `in-queue` | Release once $I$ lands $L_2$ and passes live proof |
| :--- | :--- | :--- |
| **1. Queued / unstarted (`not-started`, `in-queue`, `blocked`)** | `unmetBlocker` blocks both `blocked_by` and `after` edges immediately (`live_proof_flags` `status: "failed"`). | Unblocks when $I$ re-lands $L_2$ (subject to [`OQ-LP2`](#OQ-LP2) while $L_2$'s live run executes, then fully clear on `done`). |
| **2. In-flight (`working` / `enqueued`)** | Lane work is retained and held before landing under `ReasonUpstreamLiveFailed = "upstream-live-failed"` (`waits on work`, `land`). | Hold clears once $L_2$ passes live proof; `Trunk.Squash` three-way merges the retained candidate onto the repaired tip. |
| **3. Already landed (`landed`)** | Never mass-reverted or mass-reopened; surfaces `live_proof_flags` (`status: "failed"`) on `OwedProofBand`, `FinishedBand`, `ItemDetailPane`, and `tillr-view waiting`. | Clears automatically with zero rebuilds of the dependent once $I$'s forward fix $L_2$ passes live proof at the combined tip. |

End-to-end failure reopen and cohort reconciliation are pinned by `TestFailedLiveRunReopensLandedItemAndReconcilesDependents` and `TestInFlightDependentHoldsBeforeLandingUnderUpstreamLiveFailed` in [`tools/tillr-drain/drain/live_proof_test.go`](../../tools/tillr-drain/drain/live_proof_test.go).

---

## 7. Current values

Verified at `d9f866ff8f55e11dcfb318c4bfb623fe17c6529f`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Claim class constant | `ClaimLiveRun = "live-run"` | `tools/tillr-item/item/claim_class.go` |
| Criterion check binding column | `item_criteria.live_check TEXT NOT NULL DEFAULT ''` | `tools/tillr-item/item/schema.go` |
| Mechanical live verdict actor | `MechanicalActor = "drain/live-run"` | `tools/tillr-drain/internal/liverun/verdict.go` |
| Default environment-unavailable exit code | `defaultUnavailableExitCode = 75` (`EX_TEMPFAIL`) | `tools/tillr-gate/checkfiles.go`, `tools/tillr-drain/internal/liverun/checks.go` |
| Per-environment lease lock path | `<root>/.tillr/loop/live/<env>/lease.lock` (`LeasePath`) | `tools/tillr-drain/internal/liverun/lease.go` |
| Per-environment detached worktree path | `<lane-root>/.live/<env>/worktree` (`WorktreePath`) | `tools/tillr-drain/internal/liverun/lease.go` |
| Scrubbed live failure log path and cap | `<root>/.tillr/loop/live-logs/<env>/<sha>-<check_id>.log`, `MaxLiveLogBytes = 2 MiB` | `tools/tillr-drain/internal/liverun/scrub.go` |
| Staged worker failure log directory | `<run-scratch>/live.logs/` (`LogsDir = "live.logs"`) | `tools/tillr-drain/internal/liverun/reopen.go` |
| Environment recovery probe backoff | `minEnvBackoff = 30s`, `maxEnvBackoff = 300s` | `tools/tillr-drain/internal/liverun/coordinator.go` |
| Hold reasons | `ReasonLiveProofOwed = "live-proof-owed"`, `ReasonUpstreamLiveFailed = "upstream-live-failed"` | `tools/tillr-drain/internal/drainmodel/constants.go`, `tools/tillr-drain/holdrules/holdrules.go` |
| Store event kinds | `drain.live-run`, `drain.live-env-error`, `drain.live-env-ok` | `tools/tillr/eventcontract/contract.json`, `tools/tillr-drain/internal/storelog/events.go` |
| Watch alert rules | `live-env-unavailable`, `live-check-preexisting-red` | `tools/tillr-watch/rules/live-env-unavailable.toml`, `tools/tillr-watch/rules/live-check-preexisting-red.toml` |
| On-demand live runner CLI | `tillr drain live-run [--environment <E>]` | `tools/tillr-drain/main.go` |

---

## 8. Why it's this way

[`OQ-LP1`](#OQ-LP1)–[`OQ-LP3`](#OQ-LP3) (pruned on 2026-12-02 under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents)) and [`D-LP1`](#D-LP1)–[`D-LP7`](#D-LP7) are designer's decisions answering a filed operator request; none is an owner ruling, and the owner may overturn any of them.

| ID | Decision and rationale | Date |
| :--- | :--- | :--- |
| <a id="OQ-LP1"></a>[`OQ-LP1`](#OQ-LP1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Allow the mechanical live runner (`drain/live-run` backed by a stored `drain.live-run` receipt), an independent post-landing agent evaluator, or the owner to record `done` on a `live-run` criterion (Option A; built in `1ff0f1d9`). | 2026-12-02, designer |
| <a id="OQ-LP2"></a>[`OQ-LP2`](#OQ-LP2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** While a landed item owes its live proof, hold `blocked_by` dependents under `live-proof-owed` and flag `after` dependents while letting them dispatch (Option A; built in `89f7fd9a`). | 2026-12-02, designer |
| <a id="OQ-LP3"></a>[`OQ-LP3`](#OQ-LP3) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** When a live run fails after local proof is already green, leave the landed commit on `main` and repair forward on the same item rather than reverting (Option A; built in `8720199b`). | 2026-12-02, designer |
| <a id="D-LP1"></a>`D-LP1` | **Designer's decision (owner may overturn):** Add `ClaimLiveRun = "live-run"` and `live_check` on `item_criteria`, harden `verification-only` $\to$ `live-run` $\to$ `owner-only`, allow `checkLandedCriteria` to enter `landed` with unproved `live-run` criteria, and project owed status by sequence watermark against the latest unreverted landing (built in `90a3e2c8`). | 2026-11-30, designer |
| <a id="D-LP2"></a>`D-LP2` | **Designer's decision (owner may overturn):** Enforce live-evidence provenance and independence in `RecordVerdict`, unconditionally refusing pre-merge `gate.verdict.json` verdicts and authoring-lane self-judging while requiring a matching stored `drain.live-run` event for `mechanical` and post-landing `agent` verdicts (built in `90a3e2c8`, `1ff0f1d9`). | 2026-11-30, designer |
| <a id="D-LP3"></a>`D-LP3` | **Designer's decision (owner may overturn):** Preserve `ProjectItemState`'s closed seven-state vocabulary while surfacing owed proofs and dependent flags across `OwedProofBand`, `QueueRow` chips, `FinishedBand` badges, `ItemDetailPane`, `/api/v1/snapshot`, and `tillr-view waiting` (built in `f0adb34e`). | 2026-11-30, designer |
| <a id="D-LP4"></a>`D-LP4` | **Designer's decision (owner may overturn):** Model the live step as a declared `tier: "live"` check (`scope: "tree"`, mandatory `environment`) in `[gate] checks_dir` selected only by `tillr-gate checks --live` post-landing, rather than a pre-landing worker seat, a `tillr-watch` side effect, or a separate child verification item (built in `95833c6a`). | 2026-11-30, designer |
| <a id="D-LP5"></a>`D-LP5` | **Designer's decision (owner may overturn):** Keep live runs out of worker lanes via mode exclusion, serialize per named environment under `<root>/.tillr/loop/live/<env>/lease.lock` and `<lane-root>/.live/<env>/worktree` inside `Loop.actors`, coalesce batches onto one tip run with $\lceil \log_2 k \rceil$ bisection on failure, and treat `EX_TEMPFAIL` (`75`), `error`, and `stalled` as non-verdict environment faults (built in `8a66f473`). | 2026-11-30, designer |
| <a id="D-LP6"></a>`D-LP6` | **Designer's decision (owner may overturn):** On an attributed live-run failure, write the scrubbed `<= 2 MiB` log under `<root>/.tillr/loop/live-logs/`, record `not-done`, reopen the same item `landed -> in-queue`, stage `<run-scratch>/live.logs/` into the repair brief, and escalate repeated identical live failures to `design` via `repeatedEnding` (built in `8720199b`). | 2026-11-30, designer |
| <a id="D-LP7"></a>`D-LP7` | **Designer's decision (owner may overturn):** Reconcile queued, in-flight (`upstream-live-failed`), and already-landed (`live_proof_flags` `status: "failed"`, no mass revert) dependents on upstream live failure, and pin dependent flagging and release in `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` (built in `89f7fd9a`, `8720199b`). | 2026-11-30, designer |
