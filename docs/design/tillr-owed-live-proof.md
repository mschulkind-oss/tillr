---
title: "An item can land owing a live-environment proof, stay visible until proved, and take its own failure back"
status: in-review
stage: DESIGN
stage-since: 2026-11-30
updated: 2026-12-02
tags:
  - tillr
  - item
  - drain
  - gate
  - view
  - live-proof
  - design
summary: "Adds a fifth criterion claim class (live-run) that lets an item land on the trunk once its pre-merge criteria are met while keeping the item on a visible owed-proof list across tillr-view waiting and the Web Observatory, holding or flagging downstream dependents until the proof is recorded, and executing declared tier: live checks post-landing under a single per-environment lease outside worker lanes so a failed live run reopens the same item with its failure log instead of filing a second item."
next: "Build Tasks lp1 through lp4 in tillr-owed-live-proof-plan.md (no open-question wait under OQ-PR8); rule OQ-LP1 (mechanical verdict authority, Task lp5), OQ-LP2 (default dependent holding vs. flagging, Task lp6), and OQ-LP3 (clean-tip revert vs. forward-only repair, Task lp7)."
depends-on:
  - landing-principles.md
  - tillr-judge-and-lifecycle.md
  - tillr-per-step-question-holds.md
  - tillr-hosted-ci-watch.md
  - ../reference/authority-not-approval.md
  - ../reference/gate.md
  - ../reference/tillr-item-states.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# An item can land owing a live-environment proof, stay visible until proved, and take its own failure back

**Status:** 2026-12-02. Proposed; nothing specified here is built at `2127d3a570d1` (`rg -n 'ClaimLiveRun|owed_proofs|live-proof-owed|drain\.live-run' tools/` returns nothing on 2026-12-02). [`D-LP1`](#D-LP1) through [`D-LP7`](#D-LP7) in the [Decision Ledger](#decision-ledger) are designer's decisions answering a filed operator request — not owner rulings, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Companion build plan: [`tillr-owed-live-proof-plan.md`](./tillr-owed-live-proof-plan.md) (Tasks `lp1`–`lp4` wait on no open question under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); Tasks `lp5`–`lp7` wait on [`OQ-LP1`](#OQ-LP1)–[`OQ-LP3`](#OQ-LP3)).

> **In short.** Separate pre-merge landing readiness from post-merge live-environment proof: an item whose criterion carries `claim_class: "live-run"` lands at stand-in speed, stays on a per-item owed-proof surface until a serialized post-landing live check proves a commit containing that landing, and returns to `in-queue` under its own item identifier if the live run fails.

**Why it matters.** On 2026-11-25 in a consumer repository, a step landed against a stand-in server and ~60 dependent landings piled on top over 17 hours before the first live build showed the real product refused the step's request; on 2026-11-26 at 10:37 ET, four live builds in two hours each paid a 10-minute build, a new filed item, a worker run, and a 13-to-15-minute gate because workers were barred from starting the live environment and nothing between the gate and the operator could run it.

**The shape.** `tillr-item` adds `claim_class: "live-run"` ([`D-LP1`](#D-LP1), [`OQ-LP1`](#OQ-LP1)); `tillr-view` surfaces owed proofs per item and flags or holds dependents ([`D-LP3`](#D-LP3), [`OQ-LP2`](#OQ-LP2)); and `tillr-drain` runs declared `tier: "live"` checks post-landing under a capacity-1 per-environment lease outside worker lanes ([`D-LP4`](#D-LP4), [`D-LP5`](#D-LP5)), reopening the convicted item on failure ([`D-LP6`](#D-LP6), [`D-LP7`](#D-LP7), [`OQ-LP3`](#OQ-LP3)).

**Cost.** One additive column (`live_check`) on `item_criteria`, one detached worktree per named live environment under `<lane-root>/.live/<env>/worktree`, and $\lceil \log_2 k \rceil$ live runs under that same lease only when a coalesced batch of $k > 1$ owed-proof landings fails.

**Start at [Section 3](#3-part-1-the-live-run-criterion-class-verdict-authority-and-the-queue-view)** — the `live-run` claim class, who records its verdict, and where the queue view shows what is owed.

**Needs your ruling:** [`OQ-LP1`](#OQ-LP1), [`OQ-LP2`](#OQ-LP2), [`OQ-LP3`](#OQ-LP3) (plus designer's decisions [`D-LP1`](#D-LP1) through [`D-LP7`](#D-LP7) in the [Decision Ledger](#decision-ledger), which the owner may overturn).

**Reads with:** [`tillr-owed-live-proof-plan.md`](./tillr-owed-live-proof-plan.md) (companion implementation plan: Tasks `lp1`–`lp4` ready under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); `lp5`–`lp7` held on [`OQ-LP1`](#OQ-LP1)–[`OQ-LP3`](#OQ-LP3)), [landing principles](./landing-principles.md) (throughput, verdicts, and named movers), [authority, not approval](../reference/authority-not-approval.md) (mechanical vs. delegated vs. owner verdicts), [item states](../reference/tillr-item-states.md) (`landed` terminal evidence), and [hosted CI watch](./tillr-hosted-ci-watch.md) (post-publication remote observation).

---

## 1. Diagnosis and governing principles

### 1.1 Why stand-in disagreements escape the gate and fragment into extra items today

Verified against `2127d3a570d1` on 2026-12-02:

1. **Every criterion class must settle at or before landing.** `claimClasses` in [`claim_class.go`](../../tools/tillr-item/item/claim_class.go) defines a closed four-class set (`verification-only`, `red-gate-triage`, `direction`, `owner-only`), and `checkLandedCriteria` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) refuses `SetState` into `landed` (`landed-criteria-unmet`) unless every criterion on the item has `state == "done"`. Because `tillr-loop verdict` in [`loop.go`](../../tools/tillr-loop/loop/loop.go) retires `verification-only` criteria from pre-merge `gate.verdict.json`, any test that cannot run inside a worker lane or pre-merge gate has no representation on the item.
2. **Landed items disappear from the active queue view as if nothing is owed.** `ProjectItemState` in [`serveread.go`](../../tools/tillr-view/serveread.go) maps `state == "landed"` to `"finished"`, moving the item out of `QueueRail.tsx`'s active spine into [`FinishedBand.tsx`](../../tools/tillr-view/web/src/components/FinishedBand.tsx) and omitting it from [`waiting.go`](../../tools/tillr-view/waiting.go). Meanwhile `unmetBlocker` in [`counts.go`](../../tools/tillr-view/counts.go) treats every `landed` target on a `blocked_by` or `after` edge as satisfied; only `UnprovedBlockersPure` in [`lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) (wrapped by `unprovedBlockersPure` in [`lanepool_bridge.go`](../../tools/tillr-drain/drain/lanepool_bridge.go)) holds dependents on `refs/tillr/green`, which covers local heavy checks and knows nothing about an external live environment.
3. **Late post-landing failures cannot return to the item that caused them.** `revertLanding` in [`heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) refuses automatic revert once any landed item declares a dependency on the offending landing (`landedDependents`) or when later commits conflict with the inverse. Once downstream work has landed, only a human or foreground operator running the live build outside `tillr` discovers the stand-in mismatch, and every failure has to be filed as a brand-new item — paying a fresh item record, cold worker context, and full gate cycle on each round trip.

### 1.2 Governing principles

- **P1. Land at stand-in speed; run the live environment after landing.** By [Landing Principle §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once) (owner ruling [`D-GR2`](../reference/gate.md#D-GR2), 2026-11-15), pre-merge gates must scale across 10 and 20 independent lanes without sharing any single-capacity bottleneck beyond the squash itself. Workers never start the live environment in lanes, and pre-merge gates never wait on it.
- **P2. Landed work that still owes a proof stays visible until proved.** By [Landing Principle §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) and [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), a landed item with an unproved `live-run` criterion — and every item depending on it — must show what is owed and who moves it next on both `tillr-view waiting` and the Web Observatory queue view.
- **P3. Pre-merge stand-ins cannot retire a live proof, and no worker judges its own work.** By [authority, not approval](../reference/authority-not-approval.md#a-judge-never-judges-its-own-work), `RecordVerdict` refuses any verdict on `live-run` backed only by a candidate `gate.verdict.json` or issued by the authoring lane's run or session.
- **P4. Serialize per live environment outside worker lanes, and coalesce concurrent landings.** `tillr-drain` holds at most one active run per named live environment in a dedicated non-lane worktree, evaluates the newest landed tip once for batches of owed-proof landings so cost does not rise with trunk velocity, and bisects across owed-proof landings only when a batched run fails ([Landing Principle §1](./landing-principles.md#1-a-refusal-must-be-a-verdict) and [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)).
- **P5. "Could not reach the live environment" is never recorded as "the proof failed."** By [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), an unreachable, misconfigured, or stalled live environment records no `not-done` verdict and reopens no item; the criterion stays owed while an environment-availability alert names the fault.
- **P6. A failed live run reopens the same item with the live evidence.** By [Landing Principle §5](./landing-principles.md#5-only-verdicts-charge), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), and [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr), a real live failure records `not-done` on the `live-run` criterion and moves that same item from `landed` back to `in-queue` carrying the scrubbed live log, keeping initial landing, repair, re-gate, re-landing, and live rerun inside one item and escalating to `design` if the normalized failure repeats.

---

## 2. Vocabulary, data shapes, and state ownership

Existing terms keep their definitions from [the vocabulary design](./tillr-vocabulary.md), [authority, not approval](../reference/authority-not-approval.md#terms), and [the gate reference](../reference/gate.md). Five terms are introduced here:

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **`live-run` criterion class** *(coined here)* | A fifth stored `item_criteria.claim_class` value (`"live-run"`) declaring that a criterion can only be proved by running against a real live environment after the item's commit lands on the trunk | Not a pre-merge `verification-only` check against a stand-in, and not a workflow stage inside a worker lane |
| **Owed live proof** *(coined here)* | The state of a `live-run` criterion on a `landed` item that has no `done` verdict recorded after the item's latest unreverted `landings` row | Not a fourth terminal item state in `items.state`, and not an eighth human state in `ProjectItemState` |
| **Live check** *(coined here)* | A check declaration in `[gate] checks_dir` with `"tier": "live"`, `"scope": "tree"`, and a mandatory `"environment"` name, executed post-landing by `tillr-drain` | Not selected by `--offer`, `--fast-tree`, `change-gate`, or `--heavy-tree` (`refs/tillr/green`) |
| **Live-environment lease** *(coined here)* | An exclusive per-environment lock (`max_concurrency = 1` per named `environment`) held by `tillr-drain` over `<lane-root>/.live/<environment>/worktree` while a live check executes | Not an ordinary or express worker lane lease in `.tillr/state.db`'s `lanes` table |
| **Live-proof dependency flag** *(coined here)* | A structured marker on a downstream item (`blocked_by` or `after`) showing that an upstream `landed` dependency still owes — or failed — a `live-run` proof | Not a permanent `blocked` write to `items.state`; it clears automatically the instant the upstream proof is recorded `done` |

### One writer per state surface

| State surface | Single writer | Readers |
| :--- | :--- | :--- |
| `item_criteria` (`claim_class = "live-run"`, `live_check`, `state`) and `item.verdict` | `tillr-item` (`apply` / `sync` for definition; `RecordVerdict` and `WithdrawVerdicts` for state) | `tillr-drain`, `tillr-loop`, `tillr-view` |
| `items.state` (`in-queue` $\leftrightarrow$ `landed` transitions) | `tillr-item` (`SetStateWithReceipt`, invoked by `tillr-drain`) | `tillr-drain`, `tillr-view`, `tillr-watch` |
| `<checks_dir>/*.json` (`"tier": "live"`) | Repository commits | `tillr-gate` (`checks --live`), `tillr-drain` (`internal/liverun`) |
| `<root>/.tillr/loop/live/<env>/lease.lock` and `<lane-root>/.live/<env>/worktree` | `tillr-drain` (`internal/liverun` actor) | None (private to the active live runner for `<env>`) |
| `<root>/.tillr/loop/live-logs/<env>/<sha>-<check_id>.log` | `tillr-drain` (`internal/liverun`, secret-scrubbed and size-capped) | `LaneStager` (copying to `<run-scratch>/live.logs/`), `SeatTriage` (read-only mount), `tillr-view` |
| `drain.live-run`, `drain.live-env-error`, `drain.live-env-ok` events in `.tillr/state.db` | `tillr-drain` (`internal/liverun`, `owner = "tillr-drain"`) | `RecordVerdict` evidence validation, `tillr-view`, `tillr-watch` |
| `owed_proofs` and `live_proof_flags` projections | Computed read-only on demand by `tillr-view` and `tillr-drain` | CLI (`tillr-view waiting`, `tillr drain why`) and Web Observatory (`/api/v1/snapshot`) |

---

## 3. Part 1: The `live-run` criterion class, verdict authority, and the queue view

### 3.1 Criterion schema, monotonic hardening, and the landing barrier

As the designer's decision ([`D-LP1`](#D-LP1); owner may overturn), `tools/tillr-item/item` adds `ClaimLiveRun = "live-run"` to `claimClasses` in [`claim_class.go`](../../tools/tillr-item/item/claim_class.go) alongside an optional `live_check` text column on `item_criteria` (`""` by default for existing rows and older stores):

```json
{
  "criterion_id": "c2",
  "text": "The live staging product accepts the step's request end to end",
  "claim_class": "live-run",
  "live_check": "product-live-smoke"
}
```

1. **Monotonic authority lattice (`checkClaimMove` in [`claim.go`](../../tools/tillr-item/item/claim.go)).** Because requiring execution against a real environment is strictly stronger than a pre-merge stand-in check, `verification-only` may harden to `live-run`, and `live-run` may harden to `owner-only`. Weakening `live-run` back to `verification-only`, moving sideways between `live-run` and `direction` / `red-gate-triage`, or omitting an unjudged `live-run` criterion during `sync` is refused as `claim-class-weakened`.
2. **Pre-merge verdict step (`tillr-loop verdict` in [`loop.go`](../../tools/tillr-loop/loop/loop.go)).** After `tillr-land` squashes a candidate onto the trunk, `tillr-loop verdict --verdict pass` continues to record `done` (`actor_kind: "mechanical"`) **only** on `verification-only` criteria and leaves `live-run` criteria unretired (`left criterion <id>: stored claim class live-run is proved after landing`). Pre-merge agent evaluators ([`evaluator.go`](../../tools/tillr-item/item/evaluator.go)) likewise exclude `live-run` from pre-merge `judge_classes`: a diff reviewer reading a candidate before merge has not run the live environment.
3. **Landing barrier (`checkLandedCriteria` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go)).** Entering `state = "landed"` requires:
   - `len(criteria) > 0`;
   - every criterion with `claim_class != "live-run"` has `state == "done"`; and
   - no `live-run` criterion has `state` in `{"blocked", "defective"}`.
4. **Sequence-watermark projection across repair cycles.** An item that fails a live run on landing $L_1$, returns to `in-queue`, and lands a forward fix $L_2$ carries `not-done` from $L_1$ in its history until $L_2$'s live run completes. Let `L_seq` and `L_sha` be the `event_seq` and `trunk_after` of the item's latest unreverted `landings` row (`result = 'landed'`). On a `landed` item, a `live-run` criterion is **proved** if and only if an `item.verdict` event for `(item_id, criterion_id, criterion_hash)` with `verdict == "done"` exists at `seq > L_seq` (and after any `item.verdicts-withdrawn` event); otherwise it is **owed on `L_sha`**. Re-landing at $L_2$ (`L_seq` advancing past $L_1$'s `not-done` verdict) therefore automatically resets `c2`'s projected proof status to **owed on $L_2$** without erasing $L_1$'s audit trail.
5. **Degenerate inputs:**
   - **Zero `live-run` criteria:** identical to today's behavior; every criterion must be `done` at landing.
   - **All criteria are `live-run`:** permitted (`len(criteria) >= 1`); the candidate still passes the pre-merge gate (`change-gate`) before `tillr-land` merges it, then enters `landed` owing those `live-run` proofs.
   - **`live_check` omitted (`""`):** legal for one-off requests whose live verification has no declared check script yet; the item lands and stays on the owed-proof list with `live_state = "manual"` and `mover = "the owner"` ([Landing Principle §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)).
   - **`live_check` names an unknown or non-`live` check file:** `tillr-drain` records no false failure on the item and surfaces `live-check-missing` (`class = "needs you"`, naming the missing check identifier and `<checks_dir>`).

### 3.2 Who may record the proof

Recognizing a new mechanical verdict class is a one-time policy decision reserved to the owner ([authority, not approval](../reference/authority-not-approval.md#placing-an-operation): *"Recognizing a new mechanical class is a policy decision, made once, and is a legitimate question for the owner"*). [`OQ-LP1`](#OQ-LP1) asks the owner whether `RecordVerdict` accepts `actor_kind: "mechanical"` from `tillr-drain`'s post-landing live runner alongside independent `agent` evaluators and `human` verdicts, or restricts `live-run` to `agent` and `human` actors.

Under both options of [`OQ-LP1`](#OQ-LP1), `RecordVerdict` in [`verdict.go`](../../tools/tillr-item/item/verdict.go) enforces strict provenance and independence ([`D-LP2`](#D-LP2); owner may overturn):

| Actor kind | Allowed on `live-run`? | Required evidence and store checks in `RecordVerdict` | Refusal code on violation |
| :--- | :--- | :--- | :--- |
| **`mechanical` (`tillr-drain` live runner)** | Yes under [`OQ-LP1`](#OQ-LP1) Option A (`done` or `not-done` only); refused under Option B | `evidence` must cite `live-run:<id>` matching a stored `drain.live-run` event whose `check_id` matches `live_check` (when set), whose `result` matches (`"pass"` $\leftrightarrow$ `"done"`, `"fail"` $\leftrightarrow$ `"not-done"`), and whose `covered_items` includes `(item_id, L_sha)` for a commit containing `L_sha` | `claim-class-actor` (Option B or `blocked`/`defective` verdict); `live-evidence-missing` (only `gate.verdict.json` or missing/mismatched `drain.live-run`) |
| **`agent` (post-landing read-only evaluator)** | Yes, when the live check or workflow declares a read-only post-landing evaluator | Must pass `checkIndependence` against **every** worker run and session that authored any landing of `item_id`, match the persisted live-evaluator binding, and cite `live-run:<id>` in `evidence` | `self-judging` (same run or session as any item worker); `evaluator-selection`; `live-evidence-missing` |
| **`human` (the owner)** | Always (`done`, `not-done`, `blocked`, `defective`) | Non-empty `evidence` pointers (for example `commit:<L_sha>` plus external build log or receipt identifier) | `verdict-evidence` when `evidence` is empty |
| **Worker lane agent or `tillr-loop verdict`** | **Never** | Any pre-merge `gate.verdict.json` verdict or lane worker attempt to sign off its own `live-run` criterion is rejected unconditionally | `live-evidence-missing`, `claim-class-actor`, or `self-judging` |

### 3.3 Where the queue view shows what is owed

As the designer's decision ([`D-LP3`](#D-LP3); owner may overturn), `ProjectItemState` in [`serveread.go`](../../tools/tillr-view/serveread.go) keeps its closed seven-state vocabulary (`"finished"` on `landed` items, preserving `TestProjectItemStateNeverInventsAnEighthState`), while surfacing owed live proofs explicitly on **both** the Web Observatory queue view and the CLI queue view so unproved landed work is never hidden as settled ([Landing Principle §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)):

1. **Shared read model (`/api/v1/snapshot`, `/api/v1/items/<id>`, and `tillr-view waiting --json`):**
   - `ItemView.owed_proofs` (`OwedProof[]`, omitted when empty): one entry per unproved `live-run` criterion on a `landed` item carrying `{ criterion_id, text, live_check, environment, landed_sha, live_state: "queued" | "running" | "probe-error" | "manual", live_run_id?, mover, since }`.
   - `SnapshotData.owed_proofs` (`QueueOwedProofSummary[]`, ordered oldest-landed first): every `landed` item with non-empty `owed_proofs`, carrying `item_id`, `title`, `landed_sha`, owed `criterion_id`s, `live_check`, `environment`, `live_state`, `mover`, `since`, and `dependent_count`.
   - `ItemView.live_proof_flags` (`LiveProofDependencyFlag[]`, omitted when empty): attached to every direct or transitive dependent (`blocked_by` or `after`) whose upstream blocker either owes a live proof (`status: "owed"`) or failed its live proof (`status: "failed"`), naming `{ blocker_id, criterion_id, live_check, landed_sha, status }`.
2. **Web Observatory queue view (`tools/tillr-view/web/src/components/`):**
   - **`OwedProofBand` in [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx) (on the primary Queue view, rendered between `NowBand` and `FinishedBand`):** Appears whenever `snapshot.owed_proofs.length > 0` and renders nothing when `0` (matching `FinishedBand`'s rule against empty placeholder boxes). Shows heading `"Owed live proof · N"` with one clickable row per item: title, short `landed_sha`, criterion and check badge (`c2 · product-live-smoke @ staging-product`), runner state (`running`, `queued`, `probe-error`, or `manual`), `mover`, and `"M dependents"`.
   - **Dependent chips on `QueueRow` in [`QueueRail.tsx`](../../tools/tillr-view/web/src/components/QueueRail.tsx):** Every queued or active item with non-empty `live_proof_flags` renders a visible chip right on its queue row — `"held: live proof owed (<blocker>)"` when held, or `"flagged: <blocker> owes live proof"` when allowed to dispatch.
   - **Unsettled badge in [`FinishedBand.tsx`](../../tools/tillr-view/web/src/components/FinishedBand.tsx) and Archive rows:** A `landed` item whose `owed_proofs` is non-empty renders `"landed · owes live proof (K)"` (and `"landed · upstream live failed"` if `live_proof_flags` contains `"failed"`) instead of bare `"finished"`.
   - **Criterion detail in `ItemDetailPane.tsx`:** Displays each `live-run` criterion's bound `landed_sha`, live runner state, latest `drain.live-run` log link, and any upstream `live_proof_flags`.
3. **CLI queue view ([`waiting.go`](../../tools/tillr-view/waiting.go), [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), and `tillr drain why`):**
   - `tillr-view waiting` prints an **Owed live proofs** block (and top-level `owed_proofs` in `--json`) listing each `landed` item with `ITEM`, `LANDED`, `CRITERION`, `CHECK`, `WHERE` (`live`), `CLASS` (`moving`, `waits on the loop`, `needs a cause`, or `needs you`), `MOVER`, and `WAITED`.
   - Held dependents carry `ReasonLiveProofOwed = "live-proof-owed"` in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`Rule{Class: "waits on work", Where: "live", Mover: "the live runner or owner to record the owed live-run proof on the blocker"}`).
   - Unheld dependents carry `live_proof_flags` in `--json` and append `[flagged: <blocker> owes live proof <criterion_id>]` to their `WHY` column until the upstream proof is recorded.

### 3.4 Holding versus flagging dependent items while the proof is owed

When upstream item $A$ is `landed` at $L_A$ with an owed `live-run` proof and downstream item $B$ declares `blocked_by: [A]` or `after: [A]`, `tillr-drain` supports two deterministic mechanisms in `liveProofBlockersPure` (modeled directly on `UnprovedBlockersPure` in [`lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go)):

- **Hold (`ReasonLiveProofOwed`):** $B$ stays in `in-queue` without consuming a worker lane until $A$'s `live-run` criterion is recorded `done`. Unrelated items in the queue are unaffected and keep draining at full lane capacity.
- **Flag (`live_proof_flags` without dispatch hold):** $B$ is visibly badged in `QueueRail` and `tillr-view waiting` (`status: "owed"`) while remaining eligible to stage, gate, and land ahead of $A$'s 10-minute live build.

Choosing the default policy across `blocked_by` and `after` edges trades pileup risk (60 items landing onto an unproved protocol step) against serial latency along dependency chains, and is put to the owner in [`OQ-LP2`](#OQ-LP2).

---

## 4. Part 2: Declared live checks and single-environment serialization

### 4.1 Why a declared `tier: "live"` check class beats a lane seat

The request asks whether the live step should be a **seat** or a **check class**. Four shapes were evaluated; as the designer's decision ([`D-LP4`](#D-LP4); owner may overturn), **the primary mechanism is a declared `tier: "live"` check class in `[gate] checks_dir`, executed post-landing by `tillr-drain`**, with an optional read-only post-landing evaluator step when a check's output requires judgment:

| Candidate | Disposition and reason |
| :--- | :--- |
| **Declared `tier: "live"` check in `[gate] checks_dir`, run post-landing by `tillr-drain` (selected, [`D-LP4`](#D-LP4))** | **Selected.** Repositories declare one deterministic command argv, `environment` lock name, `reads`, `tools`, and `timeout_ms` in the same JSON directory as every other gate check. Running post-landing keeps 10–20 worker lanes decoupled from the single live environment, coalesces concurrent landings into one live build, and binds failures directly back to the landed item. |
| **A pre-landing worker seat (`seat = "live"` inside a lane)** | **Rejected.** A worker seat runs *before* landing in an isolated lane branch (`base..head`) and invokes an open-ended model session rather than a deterministic declared command. Serializing a shared 10-minute live environment across pre-landing lanes stalls 19 of 20 lanes before merge, violating [Landing Principle §3](./landing-principles.md#3-gate-what-will-be-the-tip-once) (`D-GR2`) and contradicting the requirement that the item lands first with an owed proof. |
| **Running the live build inside `tillr-watch`** | **Rejected.** Watch rules are side-effect-free predicates over `.tillr/state.db` ([`tillr-watch.md`](./tillr-watch.md)); `tillr-watch` manages no Git worktrees, holds no environment leases, and writes no `item.verdict` or `SetState` transitions. |
| **Filing a child verification item after landing** | **Rejected.** Splitting verification into a second item is the exact round-trip waste reported on 2026-11-26: when the live run fails, repair happens in a second item instead of reopening the item that owes the proof. |

A repository declares a live check in `<checks_dir>/<id>.json` (`tools/gate/checks/` by default):

```json
{
  "id": "product-live-smoke",
  "label": "Build and verify request flow against the live staging product",
  "command": ["tools/live/run-product-smoke"],
  "scope": "tree",
  "tier": "live",
  "environment": "staging-product",
  "timeout_ms": 1200000,
  "reads": ["cmd/", "internal/protocol/"],
  "tools": ["go", "git"]
}
```

Validation invariants in `tillr-gate`:

- `tier: "live"` requires `scope == "tree"` and a non-empty `environment` slug (`^[a-z0-9][a-z0-9_-]*$`).
- `tillr-gate` excludes `tier: "live"` from `--offer`, `--fast-tree`, `change-gate`, and `--heavy-tree`, selecting it **only** under `tillr-gate checks --live --only <id> --head <sha> --worktree <dir> --logs <dir>`.
- Under [`D-GR15`](../reference/gate.md#budgets-and-the-stall-watchdog) (2026-11-17), `timeout_ms` is a measured target rather than a hard wall-clock kill; only `watchdog.go`'s 60-second zero-output, zero-CPU stall detector terminates a hung command as `stalled`.

### 4.2 Keeping the live step from running in every lane at once

As the designer's decision ([`D-LP5`](#D-LP5); owner may overturn), three structural barriers prevent concurrent or in-lane execution against a live environment:

1. **Zero execution inside worker lanes.** Worker briefs and command shims continue to forbid starting a live environment in `<lane-root>/<item-id>/worktree`; `tillr-gate` never selects `tier: "live"` in lane or pre-merge invocations; and live-environment endpoints or credentials configured for `tillr-drain` are passed only to `internal/liverun` child processes, never to `tillr-run exec` worker environments.
2. **Capacity-1 per-environment lease outside worker lanes.** `tools/tillr-drain/internal/liverun` runs as an asynchronous background coordinator in `Loop.actors` ([`tools/tillr-drain/internal/bgactors/`](../../tools/tillr-drain/internal/bgactors/), adding zero fields or mutexes to `struct Loop` and zero domain `.go` files in `drain/`, preserving `TestArchitecture`). Before invoking `tillr-gate checks --live` for a check declaring `"environment": E`, `liverun` acquires an exclusive `flock` on `<root>/.tillr/loop/live/<E>/lease.lock` and checks out the target commit in detached worktree `<lane-root>/.live/<E>/worktree`. At most **one** live command runs on environment `E` at any instant, **zero** worker lanes sit idle while `E` builds, and distinct environments (`staging-product` vs. `hardware-rig`) execute independently in parallel.
3. **Event-driven trigger, tip coalescing, and failure bisection:**
   - **Trigger:** Woken immediately when an item enters `landed` with an unproved `live-run` criterion carrying a non-empty `live_check`, on `tillr-drain loop` startup when `owed_proofs` is non-empty, and on explicit `tillr drain live-run [--environment <E>]`. When `owed_proofs` is empty, `liverun` sleeps and spawns **zero** commands.
   - **Coalesced happy path ($O(1)$ per live build window):** Suppose items $I_1, \dots, I_k$ (landed at $L_1 \prec \dots \prec L_k$) all owe check $C$ on environment `E` when `E`'s lease becomes free. Instead of running $k$ serial 10-minute builds, `liverun` evaluates $C$ **once** at the newest trunk commit $T$ containing $L_k$ (`T = tip` when no unlanded conflict intervenes, else $L_k$). If $C$ exits `0` (`pass`), `liverun` appends one `drain.live-run` event (`result = "pass"`, `evaluated_commit = T`, `covered_items = [I_1..I_k]`) and records `done` on every matching `live-run` criterion of $I_1, \dots, I_k$ in one transaction.
   - **Multi-item failure attribution ($\lceil \log_2 k \rceil$ bisection):** If $C$ exits `1` (`fail`) at $T$:
     - When $k = 1$ (and no non-owed commit after $L_1$ touched $C$'s declared `reads`), $I_1$ is convicted immediately with zero extra runs (`evaluated_commit = L_1` if $T = L_1$, else verified once at $L_1$).
     - When $k > 1$ (or commits after $L_k$ touched $C$'s `reads`), `liverun` keeps `E`'s lease, verifies $C$ at $L_k$ (if $T \neq L_k$) and at the pre-batch parent $B_0 = \text{parent}(L_1)$ (skipped when $B_0$ already has a recorded `pass` for $C$), and bisects $L_1, \dots, L_k$ in $\lceil \log_2 k \rceil$ runs to isolate the earliest landing $L_j$ where $C$ flips from `pass` to `fail`. Items $I_1, \dots, I_{j-1}$ receive `VerdictDone` from the passing runs below $L_j$; **only $I_j$ is convicted and reopened** ([Landing Principle §1](./landing-principles.md#1-a-refusal-must-be-a-verdict) and [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)).
     - If $B_0$ itself already fails $C$, none of $I_1, \dots, I_k$ introduced the break: `liverun` records `attribution = "pre-existing"` on `drain.live-run`, leaves $I_1, \dots, I_k$ in `landed` (`live_state = "probe-error"` / waiting on upstream repair), and opens one deduplicated `live-check-preexisting-red` episode for `SeatTriage` rather than falsely reopening innocent items.

### 4.3 Environment unavailability versus a failed proof

Live environments go down for reasons unrelated to repository code (unreachable host, expired staging credential, deployment lock, container registry outage). Following [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which):

- Check scripts signal environment/setup unavailability with exit code `75` (`EX_TEMPFAIL`, configurable via optional `"unavailable_exit_code"`), and `tillr-gate` maps runner errors (`4`) and progress stalls (`6`) to `checkresult.Unknown`.
- On any `Unknown` outcome, `liverun` appends `drain.live-run` (`result = "error"` or `"stalled"`) and transition-deduplicated `drain.live-env-error` (`object_id = environment`), **writes zero `item.verdict` records, and leaves the item in `landed` on the owed-proof list** (`live_state = "probe-error"`).
- `tillr-watch` opens one `live-env-unavailable` episode per `environment`. Rather than blind clock retries on code failures ([Landing Principle §11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)), `liverun` probes environment readiness with exponential backoff (`30 s` doubling to `300 s`) only for `error` / `EX_TEMPFAIL` transport states, emitting `drain.live-env-ok` and resuming the owed check once the environment answers again (or immediately on `tillr drain live-run --environment <E>`).

---

## 5. What a failed live run does to a landed item and its dependents

```mermaid
sequenceDiagram
    participant W as Worker Lane
    participant L as tillr-land and store
    participant R as internal/liverun (env lease)
    participant V as Queue View and Dependents

    W->>L: pass pre-merge gate and squash L1
    L->>L: c1 done, item enters landed (c2 live-run owed on L1)
    L->>V: list item in OwedProofBand, hold or flag dependents
    L->>R: wake environment lease E
    R->>R: run tier live check on L1 -> exit 1 (product refuses request)
    R->>L: WriteTx drain.live-run(fail) + c2 not-done + SetState(landed to in-queue)
    L->>V: queued dependents blocked, in-flight held at land, landed dependents flagged failed
    L->>W: stage same item on current tip with live.logs failure log
    W->>L: commit forward fix, pass gate, squash L2 -> item landed (c2 owed on L2)
    L->>R: wake environment lease E on tip containing L2
    R->>R: run tier live check -> exit 0 (pass)
    R->>L: WriteTx drain.live-run(pass) + c2 done
    L->>V: clear OwedProofBand and release all dependent flags and holds
```

### 5.1 Effect on the item that already landed

When `liverun` convicts landed item $I$ (whose latest unreverted landing is $L_1$) of failing live check $C$, **no second repair item is filed**. Instead, as the designer's decision ([`D-LP6`](#D-LP6); owner may overturn), `tillr-drain` returns the failure directly into item $I$:

1. **Retain scrubbed failure log.** `liverun` scrubs bearer/OAuth/GitHub tokens, authorization headers, and URL userinfo, caps the log at `2 MiB` around failure markers, and writes `<root>/.tillr/loop/live-logs/<env>/<L_1>-<C>.log`.
2. **Optional clean-tip revert check ([`OQ-LP3`](#OQ-LP3)).** Under [`OQ-LP3`](#OQ-LP3) Option A (recommended leaning, and **mandatory** whenever `landedDependents(I)` is non-empty or the inverse of $L_1$ conflicts on current tip — as in the 60-landing consumer incident), $L_1$ stays on the trunk and $I$ repairs forward. Under [`OQ-LP3`](#OQ-LP3) Option B, if zero landed items depend on $I$ and `revertLanding` cleanly reverts $L_1$ on tip, `tillr-drain` lands the revert and calls `WithdrawVerdicts` before step 3; otherwise it falls straight through to forward repair.
3. **Atomic verdict and `landed` $\to$ `in-queue` reopen.** In one `store.WriteTx` (`landing.json` already permits `{"from": "landed", "to": "in-queue"}`), `tillr-drain`:
   - appends `drain.live-run` (`result = "fail"`, `item_id = I`, `check_id = C`, `environment = E`, `evaluated_commit = L_1`, `log_path`);
   - calls `item.RecordVerdict` on $I$'s `live-run` criterion with `verdict = "not-done"`, `claim_class = "live-run"`, `evaluated_head = L_1`, and `evidence = ["live-run:" + liveRunID, "commit:" + L_1, "log:" + logPath]`;
   - calls `item.SetStateWithReceipt` moving $I$ from `landed` to `in-queue` (`By: "tillr-drain"`, `Reason: "live check <C> failed on landed commit <short(L_1)>"`); and
   - appends `drain.refusal` (`step = "live-run"`, `RedSHA = L_1`, `FailingChecks = [C]`, `LogRef = logPath`, `Evidence = endingKey(...)`).
4. **Fresh landing required before `I` can finish again.** Because `currentTerminalEvidence` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) computes `returned = MAX(seq)` over `landed` $\to$ `in-queue` moves and requires a `landings` row with `event_seq > returned`, $I$ cannot re-enter `landed` on $L_1$'s old receipt.
5. **Warm-session or graph return with staged live log.** On the next pass, `LaneStager` stages $I$ on a worktree cut from the current trunk tip (so $L_1$ and any intervening commits are present in the worktree), copies `logPath` into `<run-scratch>/live.logs/<L_1>-<C>.log`, and briefs $I$'s worker (resuming $I$'s warm worker session when available) with the failing live command, exit code, log excerpt, and instruction to land a forward fix without starting the live environment locally. When $I$'s worker lands $L_2$, $I$ re-enters `landed` with `c2` owed on $L_2$ ([Section 3.1](#31-criterion-schema-monotonic-hardening-and-the-landing-barrier)), waking `liverun` automatically.
6. **Repeat escalation without looping.** If $L_2$ fails check $C$ with the same normalized failure digest as $L_1$ (`repeatedEnding` in [`returned.go`](../../tools/tillr-drain/drain/returned.go)), `tillr-drain` routes $I$ to the `design` seat with both live failure logs rather than repeating worker turns ([Landing Principle §6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)).

### 5.2 Effect on items that depend on the failed item

When item $I$'s live run fails and $I$ moves from `landed` back to `in-queue`, downstream items with direct or transitive `blocked_by` or `after` edges to $I$ fall into three cohorts. As the designer's decision ([`D-LP7`](#D-LP7); owner may overturn), each cohort transitions deterministically:

| Dependent cohort when $I$'s live run fails | Exact state and scheduling behavior | How it clears once $I$ lands fix $L_2$ and passes live proof |
| :--- | :--- | :--- |
| **1. Queued or unstarted dependents (`not-started`, `in-queue`, `blocked`)** | Because $I$ is now `in-queue` (no longer a finished state), `unmetBlocker` in [`counts.go`](../../tools/tillr-view/counts.go) and the drain scheduler immediately treat **both `blocked_by` and `after` edges to $I$ as unmet** (regardless of [`OQ-LP2`](#OQ-LP2)). None can dispatch; `waiting` and `QueueRail` show them waiting on $I$ (`mover = I`, plus `live_proof_flags` `status: "failed"`). | Once $I$ lands $L_2$, `unmetBlocker` clears and $I$ returns to `landed` (with [`OQ-LP2`](#OQ-LP2) governing the window while $L_2$'s live rerun executes, then releasing completely on `c2 = done`). |
| **2. In-flight dependents in a worker lane or candidate gate (`working` / `enqueued`)** | Retained without discarding lane work ([Landing Principle §5](./landing-principles.md#5-only-verdicts-charge)) and **held before landing** under `ReasonUpstreamLiveFailed = "upstream-live-failed"` (`Class: "waits on work"`, `Where: "land"`, `Mover: "reopened blocker <I> to land its fix and pass live proof"`). `tillr-drain` refuses to squash a candidate onto the trunk while its declared dependency $I$ is back in `in-queue`. | Once $L_2$ lands and passes $I$'s live proof, `tillr-drain` releases `upstream-live-failed` and runs `Trunk.Squash` to three-way merge the retained candidate onto the repaired tip (returning to the dependent's worker only on a real merge conflict or gate failure). |
| **3. Already-landed dependents (`state == "landed"`, e.g. the ~60 landings in the 2026-11-25 incident)** | **Never mass-reverted and never mass-reopened.** Cascade-reopening 60 items whose own code may be valid once $I$ fixes its request wastes dozens of runs. Instead, every already-landed transitive dependent $D$ carries `live_proof_flags: [{ blocker_id: I, status: "failed", landed_sha: L_1, criterion_id }]`, surfaced on `OwedProofBand`, `FinishedBand` (`"landed · upstream live failed"`), `ItemDetailPane`, and `tillr-view waiting`. | When $I$'s forward fix $L_2$ lands on top of $D$, `liverun` runs $I$'s check (and any `live-run` check $D$ itself declared) at the tip containing **both** $D$ and $L_2$. When that live run passes, $D$'s `"failed"` flag clears automatically with zero rebuilds of $D$; if $D$'s own `live-run` check still fails after $I$'s passes, $D$ is then convicted and reopened on its own failure log. |

---

## 6. Verification and the named dependent-flag-and-release test

### 6.1 Observable outcomes when built ("what done looks like")

1. Filing or syncing an item with `c1` (`verification-only`) and `c2` (`live-run`, `live_check: "product-live-smoke"`) lets the item pass its pre-merge stand-in gate, squash onto `main`, and enter `state = "landed"` while `c2` remains unproved.
2. Immediately after landing, `tillr-view waiting` and the Web Observatory's `OwedProofBand` list the landed item, its `landed_sha`, `c2`, `product-live-smoke @ staging-product`, and its current mover; downstream items show `live_proof_flags` (and `live-proof-owed` holds per [`OQ-LP2`](#OQ-LP2)).
3. At most one `product-live-smoke` process runs on `staging-product` across the whole loop, occupying zero worker lanes; a passing run records `done` on `c2` and clears `OwedProofBand` and all dependent flags/holds; a failing run records `not-done` on `c2`, moves that same item back to `in-queue` with `<run-scratch>/live.logs/`, and reconciles it through a forward fix commit and automatic live rerun.

### 6.2 Named verification test

To verify criterion 7 — showing a dependent item flagged while the upstream proof is owed and released when the proof is recorded — the build ships:

- **Primary view and readiness test:** `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` in `tools/tillr-view` (`tools/tillr-view/owed_proof_test.go`, `package main`), paired with the scheduler integration test `TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded` in `tools/tillr-drain/drain` (`tools/tillr-drain/drain/live_proof_test.go`, `package drain`).

Exact four-step execution of `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded`:

1. **Fixture setup (upstream item lands owing `live-run`).** Initialize a scratch `.tillr/state.db` and Git repository. Apply upstream item `item-protocol-step` with `c1` (`claim_class: "verification-only"`, recorded `done`) and `c2` (`claim_class: "live-run"`, `live_check: "product-live-smoke"`, unjudged), insert its `landings` receipt (`result = "landed"`, `trunk_after = L1`), and transition `item-protocol-step` to `state = "landed"`. Apply downstream item `item-consumer-call` in `state = "in-queue"` declaring a dependency edge (`after` and `blocked_by` subcases) on `item-protocol-step`.
2. **Assert flagged (and held) state while proof is owed.** Query both `tillr-view waiting --json` (plus formatted table output) and `GET /api/v1/snapshot`:
   - `snapshot.owed_proofs` and `waiting`'s owed-proof list contain `item-protocol-step` with `criterion_id == "c2"`, `live_check == "product-live-smoke"`, and `landed_sha == L1`, and `FinishedBand` data marks `item-protocol-step` with non-empty `owed_proofs`;
   - `item-consumer-call` carries `live_proof_flags == [{ BlockerID: "item-protocol-step", CriterionID: "c2", LiveCheck: "product-live-smoke", LandedSHA: L1, Status: "owed" }]` on both its `ItemView` and its `waiting` row (and carries hold reason `ReasonLiveProofOwed = "live-proof-owed"` on the held edge subcase per [`OQ-LP2`](#OQ-LP2)).
3. **Record the live proof.** Append a passing `drain.live-run` event (`id = "live-run-1"`, `check_id = "product-live-smoke"`, `environment = "staging-product"`, `result = "pass"`, `evaluated_commit = L1`, `covered_items = ["item-protocol-step"]`) and invoke `item.RecordVerdict` on `item-protocol-step` `c2` (`verdict = "done"`, `claim_class = "live-run"`, `evidence = ["live-run:live-run-1", "commit:" + L1]`).
4. **Assert release once proof is recorded.** Re-query `tillr-view waiting --json`, `GET /api/v1/snapshot`, and the drain readiness check:
   - `snapshot.owed_proofs` and `waiting`'s owed-proof list are empty (`len == 0`), and `item-protocol-step.owed_proofs` is empty;
   - `item-consumer-call.live_proof_flags` is empty (`len == 0`), no `live-proof-owed` hold remains, and `item-consumer-call` projects as `"ready"` (`dispatchable == true`).

Alongside it, `TestFailedLiveRunReopensLandedItemAndReconcilesDependents` in `tools/tillr-drain/drain/live_proof_test.go` verifies the closed failure loop end to end: `L1` lands $\to$ `tier: "live"` check exits `1` $\to$ `c2` records `not-done`, the same item moves `landed` $\to$ `in-queue` with `<run-scratch>/live.logs/`, queued/in-flight/already-landed dependents transition per [Section 5.2](#52-effect-on-items-that-depend-on-the-failed-item) $\to$ worker lands forward fix `L2` $\to$ `tier: "live"` check exits `0` $\to$ `c2` records `done` and all dependents release.

---

## 7. Costs, risks, non-goals, and sequencing

### 7.1 Costs

- **Schema and storage:** One nullable/default-empty `live_check TEXT NOT NULL DEFAULT ''` column on `item_criteria` (backward-compatible with older stores in `tillr-view`), three registered event kinds (`drain.live-run`, `drain.live-env-error`, `drain.live-env-ok`) in [`contract.json`](../../tools/tillr/eventcontract/contract.json), and bounded `<root>/.tillr/loop/live-logs/` files (`<= 2 MiB` each).
- **Disk and runtime:** One detached worktree `<lane-root>/.live/<environment>/worktree` per configured live environment, zero child processes when `owed_proofs` is empty, one live execution per coalesced batch on the happy path, and $\lceil \log_2 k \rceil$ executions under the same lease when a $k$-item batch fails.

### 7.2 Risks and mitigations

| Risk | Consequence if unhandled | Mitigation |
| :--- | :--- | :--- |
| Installed `tillr-gate` on `refs/tillr/green` predates `"tier": "live"` ([`D-GR32`](../reference/gate.md#result-classification)) | Green gate rejects `"tier": "live"` in `<checks_dir>/*.json` | Land `tillr-gate` schema and `--live` flag support first with unit tests; add repository `tier: "live"` check files only after `refs/tillr/green` advances past that commit |
| A worker or pre-merge hook tries to retire `live-run` using stand-in `gate.verdict.json` | Item marked settled without ever touching the real product | `RecordVerdict` refuses any verdict on `live-run` that lacks a `live-run:<id>` event covering `L_sha` (unless `actor_kind == "human"`), and `tillr-loop verdict` skips `live-run` |
| Multiple owed-proof items land while one 10-minute live build runs, and the next live build fails | Naively blaming all $k$ items reopens $k - 1$ innocent items | `liverun` bisects $L_1 \dots L_k$ (and verifies baseline $B_0$) under the environment lease, convicting only the earliest breaking item $I_j$ and retiring $I_1 \dots I_{j-1}$ as `done` ([Section 4.2](#42-keeping-the-live-step-from-running-in-every-lane-at-once)) |
| Live staging environment is unreachable or out of credentials | Item falsely reopened as a code failure and loops in worker repair | Exit `75` (`EX_TEMPFAIL`), runner `error`, and `stalled` write no `item.verdict`, keep the item `landed` on the owed-proof list (`probe-error`), and alert `live-env-unavailable` ([Section 4.3](#43-environment-unavailability-versus-a-failed-proof)) |
| Reopened item's fix fails the live check again in the exact same way | Infinite land $\to$ live-fail $\to$ reopen loop | Normalized live failure digest feeds `repeatedEnding` ([`returned.go`](../../tools/tillr-drain/drain/returned.go)), escalating a repeated live failure to `design` ([Section 5.1](#51-effect-on-the-item-that-already-landed)) |

### 7.3 Non-goals

- **Running live environments inside worker lanes.** Workers stay strictly forbidden from starting or mutating live environments inside `<lane-root>/<item-id>/worktree`.
- **Replacing hosted CI observation on remote branches.** Watching GitHub Actions or remote workflows triggered by `git push` stays in [hosted CI watch](./tillr-hosted-ci-watch.md); `live-run` governs item-level criteria proved by `tillr-drain` against a declared live environment.
- **Modifying `tools/tillr-land`'s squash transaction.** `tillr-land` remains unchanged: it verifies `gate.verdict.json` for pre-merge checks and squashes onto the trunk without knowing about `live-run`.

### 7.4 Sequencing

Placed on [`roadmap.md`](../tillr/roadmap.md), build proceeds in four slices expanded into seven tasks (`lp1`–`lp7`) in [`tillr-owed-live-proof-plan.md`](./tillr-owed-live-proof-plan.md). Under [per-step question holds](./tillr-per-step-question-holds.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)), Tasks `lp1` through `lp4` (`tillr-gate --live`, `tillr-item` `live-run` class with `human`/`agent` provenance, `tillr-view` owed-proof and dependent-flag surfaces, and `tillr-drain/internal/liverun` single-environment lease/bisection) wait on no open question, while Task `lp5` (mechanical verdict authority) waits on [`OQ-LP1`](#OQ-LP1), Task `lp6` (default dependent holding vs. flagging) waits on [`OQ-LP2`](#OQ-LP2), and Task `lp7` (failure reopen and clean-tip revert vs. forward-only repair) waits on [`OQ-LP3`](#OQ-LP3):

1. **Slice 1 (`tillr-gate` `--live` tier + `tillr-item` `live-run` class and verdict rules):** Add `tier: "live"` (`environment`, `--live --only <id>`) in `tillr-gate` (standalone first for [`D-GR32`](../reference/gate.md#result-classification)), add `ClaimLiveRun = "live-run"` and `live_check` in `tillr-item`, relax `checkLandedCriteria` for unproved `live-run` criteria, and enforce [`OQ-LP1`](#OQ-LP1) in `RecordVerdict`.
2. **Slice 2 (`tillr-view` owed-proof and dependent-flag surfaces):** Compute `owed_proofs` and `live_proof_flags` from the landing watermark, add `ReasonLiveProofOwed` and `ReasonUpstreamLiveFailed` to [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), render `OwedProofBand`, `QueueRow` chips, `FinishedBand` badges, `ItemDetailPane` status, and `tillr-view waiting` owed-proof output, and land `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded`.
3. **Slice 3 (`tillr-drain/internal/liverun` coordinator, lease serialization, and tip bisection):** Build the `Loop.actors` live runner, `<root>/.tillr/loop/live/<env>/lease.lock` serialization, `<lane-root>/.live/<env>/worktree` execution, coalesced tip runs, $\lceil \log_2 k \rceil$ failure bisection, `drain.live-run` / `drain.live-env-*` events, `tillr drain live-run` one-shot CLI, and [`OQ-LP2`](#OQ-LP2) dependent holding/flagging.
4. **Slice 4 (Closed-loop failure reopen, `<run-scratch>/live.logs/` staging, and watch rule):** Wire [`OQ-LP3`](#OQ-LP3) failure return (`RecordVerdict(not-done)` + `SetStateWithReceipt(landed -> in-queue)` + `LaneStager` `live.logs/` injection + `repeatedEnding` escalation), `live-env-unavailable.toml` in `tillr-watch`, and `TestFailedLiveRunReopensLandedItemAndReconcilesDependents`.

---

## Open Questions

1. 💬 **OQ-LP1: Who may record `done` when a declared live check passes?**

   An item lands owing a `live-run` proof, and `tillr-drain` runs the declared live check against the real product; it exits `0` on a commit containing the landing ([Section 3.2](#32-who-may-record-the-proof)). Adding a mechanical verdict class is a one-time policy choice ([authority, not approval](../reference/authority-not-approval.md#placing-an-operation)).

   - **A — Mechanical live runner, independent agent, or you.** `tillr-drain` records `done` mechanically from that live-run receipt; an independent agent or you may also record it. Routine runs add zero agent turns.
   - **B — Independent agent or you only.** Every passing live check dispatches a read-only evaluator (or waits on you), catching false-zero scripts at one extra agent run per build.

   <!-- vantage: question id=OQ-LP1 leaning="A (Mechanical live runner, independent agent, or you) — a repository-declared command whose exit code judges the live interaction satisfies deterministic mechanical authority while still refusing pre-merge stand-in verdicts and self-judging lanes." -->

   _Leaning:_ A (Mechanical live runner, independent agent, or you) — a repository-declared command whose exit code judges the live interaction satisfies deterministic mechanical authority while still refusing pre-merge stand-in verdicts and self-judging lanes.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-LP2: While a landed item owes its live proof, should dependent items wait or dispatch with a flag?**

   Item A lands owing a 10-minute live build, and item B depends on it ([Section 3.4](#34-holding-versus-flagging-dependent-items-while-the-proof-is-owed)). Letting B land keeps chains fast; on 2026-11-25 ~60 dependent commits piled onto an unproved step. Unrelated items never wait.

   - **A — Hold `blocked_by`; flag `after` and let it dispatch.** Hard dependencies wait until item A passes, stopping broken pileups while `after` items keep moving with a flag.
   - **B — Flag all dependents and let them dispatch.** Neither edge waits; dependents carry an owed-proof flag until item A passes.
   - **C — Hold both `blocked_by` and `after`.** Zero unproved downstream work, at slower chain speed.

   <!-- vantage: question id=OQ-LP2 leaning="A (Hold blocked_by; flag after and let it dispatch) — blocked_by already means B cannot stand without A, stopping 60-item pileups on unproved protocol steps while keeping ordering-only after chains and unrelated items moving." -->

   _Leaning:_ A (Hold `blocked_by`; flag `after` and let it dispatch) — `blocked_by` already means B cannot stand without A, stopping 60-item pileups on unproved protocol steps while keeping ordering-only `after` chains and unrelated items moving.

   **Answer:**

   > _(empty — fill in when decided)_

3. 💬 **OQ-LP3: When a live run fails with zero landed dependents, should `tillr-drain` revert the commit or repair forward?**

   Item A lands `L1` (local checks green), and ten minutes later the live product rejects `L1` ([Section 5.1](#51-effect-on-the-item-that-already-landed)). Local trunk failures revert when zero landed items depend on them ([`D-GR6`](../reference/gate.md#D-GR6)). Once dependents land, item A must repair forward either way.

   - **A — Always leave `L1` on `main` and repair forward.** Item A reopens to `in-queue` with the live log and lands a forward fix `L2`, avoiding a revert deploy on the live environment.
   - **B — Revert `L1` when zero landed dependents exist and the revert is clean; otherwise repair forward.** Restores `main` immediately when caught early, falling back to Option A once dependents land.

   <!-- vantage: question id=OQ-LP3 leaning="A (Always leave L1 on main and repair forward) — local proof on main is already green, forward repair uses one path whether zero or sixty commits followed, and the live environment avoids an extra revert deployment cycle." -->

   _Leaning:_ A (Always leave `L1` on `main` and repair forward) — local proof on `main` is already green, forward repair uses one path whether zero or sixty commits followed, and the live environment avoids an extra revert deployment cycle.

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

`D-LP1` through `D-LP7` are designer's decisions answering a filed operator request; none is an owner ruling, and the owner may overturn any of them. The `Built` column is verified against the tree at `2127d3a570d1`.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LP1"></a>`D-LP1` | Designer's decision; the owner may overturn this. Add `ClaimLiveRun = "live-run"` (with optional `live_check` on `item_criteria`, hardening `verification-only` $\to$ `live-run` $\to$ `owner-only` in `checkClaimMove`) and allow `checkLandedCriteria` to transition an item to `landed` when all non-`live-run` criteria are `done` and no `live-run` criterion is `blocked` or `defective`, projecting a `live-run` criterion on a `landed` item as owed whenever no `done` verdict exists after the latest unreverted `landings.event_seq`. | 2026-11-30 | [Section 3.1](#31-criterion-schema-monotonic-hardening-and-the-landing-barrier) | No |
| <a id="D-LP2"></a>`D-LP2` | Designer's decision; the owner may overturn this. Enforce live-evidence provenance and independence in `RecordVerdict`: refuse any verdict on `live-run` backed only by pre-merge `gate.verdict.json` or issued by an authoring worker run/session (`live-evidence-missing` / `self-judging`), requiring a stored `drain.live-run` record covering the item's latest unreverted `trunk_after` commit for `mechanical` (per [`OQ-LP1`](#OQ-LP1)) and post-landing `agent` verdicts while allowing `human` verdicts with explicit evidence pointers. | 2026-11-30 | [Section 3.2](#32-who-may-record-the-proof) | No |
| <a id="D-LP3"></a>`D-LP3` | Designer's decision; the owner may overturn this. Keep `ProjectItemState`'s closed seven-state vocabulary while surfacing owed live proofs per item across both queue views: `OwedProofBand` (between `NowBand` and `FinishedBand`), dependent `QueueRow` chips, `FinishedBand` badges, and `ItemDetailPane` status in the Web Observatory, paired with an **Owed live proofs** block, `ReasonLiveProofOwed` (`"live-proof-owed"`), and `live_proof_flags` in `tillr-view waiting` and `/api/v1/snapshot`. | 2026-11-30 | [Section 3.3](#33-where-the-queue-view-shows-what-is-owed) | No |
| <a id="D-LP4"></a>`D-LP4` | Designer's decision; the owner may overturn this. Represent the live step as a declared check class (`"tier": "live"`, `"scope": "tree"`, mandatory `"environment"`) in `[gate] checks_dir`, selected exclusively by `tillr-gate checks --live` after landing rather than running an agent seat inside a pre-landing worker lane, running inside `tillr-watch`, or filing a separate verification item. | 2026-11-30 | [Section 4.1](#41-why-a-declared-tier-live-check-class-beats-a-lane-seat) | No |
| <a id="D-LP5"></a>`D-LP5` | Designer's decision; the owner may overturn this. Prevent concurrent and in-lane live runs through three structural barriers: exclude `tier: "live"` from all lane/pre-merge gate modes and worker environments; serialize execution per named `environment` via an exclusive `<root>/.tillr/loop/live/<env>/lease.lock` over detached `<lane-root>/.live/<env>/worktree` inside `tools/tillr-drain/internal/liverun` (`Loop.actors`, holding zero worker lanes); and coalesce $k$ owed-proof landings into one tip run that bisects in $\lceil \log_2 k \rceil$ runs under the same lease only on failure, while keeping `EX_TEMPFAIL` (`75`), `error`, and `stalled` outcomes as non-verdict environment faults ([Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). | 2026-11-30 | [Section 4.2](#42-keeping-the-live-step-from-running-in-every-lane-at-once), [Section 4.3](#43-environment-unavailability-versus-a-failed-proof) | No |
| <a id="D-LP6"></a>`D-LP6` | Designer's decision; the owner may overturn this. On an attributed live-run failure, write the scrubbed log under `<root>/.tillr/loop/live-logs/`, record `verdict: "not-done"` on the `live-run` criterion, reopen the **same item** from `landed` to `in-queue` (`SetStateWithReceipt`, enforced by `currentTerminalEvidence` to require a new landing), stage `<run-scratch>/live.logs/` into the worker's repair brief on current trunk tip (subject to [`OQ-LP3`](#OQ-LP3)), and escalate to `design` via `repeatedEnding` if the normalized live failure repeats. | 2026-11-30 | [Section 5.1](#51-effect-on-the-item-that-already-landed) | No |
| <a id="D-LP7"></a>`D-LP7` | Designer's decision; the owner may overturn this. Reconcile all three dependent cohorts when an upstream item's live run fails (queued dependents block immediately via `unmetBlocker`; in-flight dependents hold before merge under `ReasonUpstreamLiveFailed = "upstream-live-failed"`; already-landed dependents carry `live_proof_flags` `status: "failed"` without mass revert and clear automatically when the upstream forward fix passes live proof at the combined tip), and pin dependent flagging and release in `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` (`tools/tillr-view/owed_proof_test.go`). | 2026-11-30 | [Section 5.2](#52-effect-on-items-that-depend-on-the-failed-item), [Section 6.2](#62-named-verification-test) | No |
