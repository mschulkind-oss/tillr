---
title: "Green-trunk worker notifications and bounded rebase"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: f4459250caf921c8e2955786fcc020d98ee36533
covers:
  - tools/tillr-drain/internal/trunkgreen/doc.go
  - tools/tillr-drain/internal/trunkgreen/trunkgreen.go
  - tools/tillr-drain/internal/trunkgreen/rebased_base.go
  - tools/tillr-drain/drain/trunk_repair.go
  - tools/tillr-drain/drain/landing_call.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/pass.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/events.go
  - tools/tillr-drain/contract/names/event-kinds.txt
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-run/main.go
  - tools/tillr-run/run/lane_rebase.go
  - tools/tillr-run/run/rebased_base.go
  - tools/tillr-run/run/trunk_green_notice.go
  - tools/tillr-run/shims/lib/git.sh
  - tools/tillr-run/shims/lib/store.sh
  - tools/tillr-run/backends/brief-template.md
  - tools/tillr-run/backends/pi/run-pi
  - tools/tillr-run/backends/pi/rebase_trunk.ts
  - tools/tillr-run/backends/pi/land.ts
  - tools/tillr-run/backends/pi/keep-going.ts
  - tools/tillr-run/backends/pi/no_change.ts
  - tools/tillr-run/backends/pi/obstacle.ts
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/native/ending.go
  - tools/tillr-run/native/keep_going.go
  - tools/tillr-run/native/loop.go
tags: [tillr, drain, run, landing, rebase, reference]
summary: "How a worker started on an unproved or red trunk tip learns when refs/tillr/green advances past a broken base or when a named red check is repaired on the tip, how the notice reaches pi, Claude Code, native, muse and agy without scaling churn with trunk throughput, how tillr-run lane-rebase updates base_sha and NodeBaseSHA before the landing gate runs, and how conflicts route cleanly."
vantage:
  status-chip: true
---

# Green-trunk worker notifications and bounded rebase

**Status:** Verified 2026-12-03 against `f4459250caf921c8e2955786fcc020d98ee36533`. Decisions [`D-WR1`](#D-WR1)–[`D-WR8`](#D-WR8) and [`OQ-WR1`](#OQ-WR1)–[`OQ-WR3`](#OQ-WR3) (Option A each, pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents)) are designer's decisions that the owner may overturn; see [Why it's this way](#6-why-its-this-way).

When lanes start from the trunk tip (`lane_base: "tip"` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) under [`D-GR55`](./gate.md#D-GR55)), a worker can begin on an unproved or red commit that an automatic revert or `fixer-main-*` landing clears while the worker is still running. Four coordinated pieces notify the running worker and let it rebase safely before `land` without making worker churn rise with ordinary trunk throughput:

1. **Monotonic `<lane>/trunk-green.json` outside `<lane>/worktree` (`D-WR1`, `D-WR2`).** `tillr-drain` writes `<lane>/trunk-green.json` atomically only when an active lane's base was unproved or red and the trunk clears that fault (`green-advanced` or `check-repaired-on-tip`; `base-proved` is recorded silently). Lanes on an already-proved healthy base receive zero writes and zero notices.
2. **In-process adapter delivery (`D-WR3`).** `pi`, `claude`, and `native` surface each monotonic `target_sha` at most once at a tool/turn gap (backed by `trunk-green-ack.json` in `run.DurableDir`) and intercept `obstacle(kind: "trunk")` immediately when `<lane>/trunk-green.json` already clears the reported checks. `muse` and `agy` (`cannot-resume`) are never signaled mid-run and are served via `../trunk-green.json`, between-node briefs, and pre-gate rebase.
3. **Preventative lane `git rebase` shim + `tillr-run lane-rebase` (`D-WR4`, `D-WR5`).** [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh) refuses raw worker `git rebase` onto `main` or outside `<effective_base>..HEAD`, while `tillr-run lane-rebase` (exposed as `rebase_trunk` on `pi`/`native` and `mcp__tillr__rebase_trunk` on `claude`) rebases linearly onto the authorized `target_sha` with `--autostash` and writes `rebased-base.json` in `run.DurableDir`, advancing `BaseSHAFile`, `ItemBaseSHAFile`, `NodeBaseSHA`, and `Candidate.BaseSHA` (`drain.base-advanced`).
4. **Multi-node `NodeBaseSHA`, pre-gate take-in, and clean conflict handling (`D-WR6`, `D-WR7`, `D-WR8`).** Sequential multi-node rebases advance `NodeBaseSHA` between nodes or map `Ck -> Ck'` mid-node via a scratch `post-rewrite` hook without touching `.git/refs/`; parallel `D-GP16` node checkouts disable mid-fan-out rebase; pre-gate rebases run strictly before `tillr-gate` starts; and conflicts abort byte-for-byte cleanly in-run or route uncounted via `preserveWork` + `conflictFix` in the loop.

| Component | Lives in |
| :--- | :--- |
| `<lane>/trunk-green.json` schema, evaluator, and monotonic atomic writer | [`tools/tillr-drain/internal/trunkgreen/trunkgreen.go`](../../tools/tillr-drain/internal/trunkgreen/trunkgreen.go) (`Read`, `Reset`, `MarkStagedUnproved`, `WriteMonotonic`, `EvaluateLane`) |
| `rebased-base.json` verification and base settlement | [`tools/tillr-drain/internal/trunkgreen/rebased_base.go`](../../tools/tillr-drain/internal/trunkgreen/rebased_base.go) (`ReadRebasedBase`, `VerifyAndSettleRebasedBase`), [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) |
| `drain.base-advanced` store event registration | [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) |
| Preventative lane `git rebase` shim and `lane-rebase` CLI exemption | [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh) (`shim__git_judge_rebase`), [`tools/tillr-run/shims/lib/store.sh`](../../tools/tillr-run/shims/lib/store.sh), [`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) |
| `tillr-run lane-rebase`, `rebased-base.json`, and turn-gap / obstacle helpers | [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go), [`tools/tillr-run/run/lane_rebase.go`](../../tools/tillr-run/run/lane_rebase.go) (`LaneRebase`), [`tools/tillr-run/run/rebased_base.go`](../../tools/tillr-run/run/rebased_base.go) (`ResolveEffectiveBase`, `ResolveEffectiveNodeBase`), [`tools/tillr-run/run/trunk_green_notice.go`](../../tools/tillr-run/run/trunk_green_notice.go) (`CheckTurnGapTrunkGreen`, `CheckObstacleTrunkGuard`) |
| Adapter turn-gap hooks, `rebase_trunk` tool, and effective-base ending resolution | [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`rebase_trunk.ts`](../../tools/tillr-run/backends/pi/rebase_trunk.ts), [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/loop.go`](../../tools/tillr-run/native/loop.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go), [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) |

**Reads with:** [Landing principles](../design/landing-principles.md), [Gate](./gate.md) (`refs/tillr/green`, [`D-GR24`](./gate.md#D-GR24), [`D-GR55`](./gate.md#D-GR55), [`D-FG1`](./gate.md#D-FG1)), [Suspended landing calls](./tillr-landing-call.md), [Lane shims](tillr-lane-shims.md), [Item graphs](./tillr-item-graphs.md), and [Conflict avoidance and repair](../design/tillr-conflict-avoidance-and-repair.md).

---

## 1. Monotonic `<lane>/trunk-green.json` transitions and exclusions (`D-WR1`, `D-WR2`)

Ordinary trunk movement never notifies a healthy worker: if a lane's current `base_sha` was already proved green (`containsCommit(root, base_sha, refs/tillr/green)`) and carries no red check, `EvaluateLane` in [`tools/tillr-drain/internal/trunkgreen/trunkgreen.go`](../../tools/tillr-drain/internal/trunkgreen/trunkgreen.go) does nothing.

When a lane starts on an unproved base (`MarkStagedUnproved`) or carries a failing check, `tillr-drain` evaluates three transitions:

| State | Trigger | Actionable rebase offer? |
| :--- | :--- | :--- |
| **`base-proved`** | `refs/tillr/green` catches up to cover `base_sha` with no intervening revert, `fixer-main-*` repair, or check removal. | **No.** Recorded silently in `<lane>/trunk-green.json` for observability; no turn-gap prompt is injected. |
| **`green-advanced`** | `refs/tillr/green` advances to `G` past `base_sha` (or across a recorded rewrite/revert of `base_sha`) after a repair, revert, or check removal cleared `base_sha`. | **Yes.** Writes `target_sha: G`, `green_sha: G`, and cleared check IDs; surfaces one turn-gap notice. |
| **`check-repaired-on-tip`** | While `base_sha` has failing check(s), `RecordedTrunkRepair`, `ReadCheckProofs`, or a removed check on `main` clears them at commit `R` before heavy proof finishes. | **Yes.** Writes `target_sha: R` and `repaired_checks`; surfaces one turn-gap notice noting heavy proof is still pending. |

`<lane>/trunk-green.json` lives inside `<lane-root>/<item-id>/` outside `<lane>/worktree` (keeping `git status` clean and preventing workers from forging `target_sha`), is written atomically via temp file + rename, advances `target_sha` monotonically along `refs/heads/main` ancestry (`WriteMonotonic`), is reset on fresh item staging (`Reset`), and excludes fork-series lanes, trunk fixers (`IsTrunkFixer`), and remote-sync items (`IsRemoteSyncItem`).

---

## 2. Adapter delivery and `obstacle(kind: "trunk")` guard (`D-WR3`)

All three interactive adapters read `<lane>/trunk-green.json` in-process at tool/turn gaps via `CheckTurnGapTrunkGreen` ([`tools/tillr-run/run/trunk_green_notice.go`](../../tools/tillr-run/run/trunk_green_notice.go)) or [`tools/tillr-run/backends/pi/rebase_trunk.ts`](../../tools/tillr-run/backends/pi/rebase_trunk.ts), recording `trunk-green-ack.json` in `run.DurableDir` so each monotonic `target_sha` surfaces at most once without restarting the harness or interrupting background tasks:

- **`pi` ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`rebase_trunk.ts`](../../tools/tillr-run/backends/pi/rebase_trunk.ts), [`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts)):** Loads `rebase_trunk.ts` on landing write runs, injects one steering notice at tool/turn gaps, registers the `rebase_trunk` tool, and intercepts `obstacle(kind: "trunk")` in-process when `<lane>/trunk-green.json` already clears the reported check(s).
- **`claude` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)):** Emits `hookSpecificOutput.additionalContext` from a `PostToolUse` hook once per `target_sha`, exposes `mcp__tillr__rebase_trunk`, and answers `PreToolUse` on `mcp__tillr__obstacle` (`kind == "trunk"`) immediately with `"deny"` + repair guidance when the check(s) are already cleared.
- **`native` ([`tools/tillr-run/native/loop.go`](../../tools/tillr-run/native/loop.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)):** Checks `<lane>/trunk-green.json` at turn gaps alongside `PauseRequestPath`, registers `rebase_trunk`, and shares `CheckObstacleTrunkGuard` on `obstacle(kind: "trunk")`.
- **`muse` and `agy` (`cannot-resume`):** Never signaled mid-run. [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) points workers on an unproved or red base to `../trunk-green.json` and `tillr-run lane-rebase`; between-node rebases and `preRebaseRepairedTrunk` handle catch-up automatically.

---

## 3. Lane `git rebase` shim, `tillr-run lane-rebase`, and `rebased-base.json` (`D-WR4`, `D-WR5`)

### 3.1 Why raw `git rebase` by a worker is refused

Running raw `git rebase main` inside `<lane>/worktree` without advancing `.tillr/lanes/<lane>/base_sha` leaves `Candidate.BaseSHA` at `old_base` while `HEAD` descends from `new_base`. That causes [`tools/gate/change_gate.go`](../../tools/gate/change_gate.go) and `tillr-gate go-affected` to judge every sibling commit in `old_base..new_base`, causes false landing conflicts in `Trunk.Squash` ([`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go), production episode `#12` in [`tillr-conflict-avoidance-and-repair.md`](../design/tillr-conflict-avoidance-and-repair.md#12-when-mergeability-broke-git-merge-tree---write-tree)), and risks re-applying a reverted trunk commit.

`shim__git_judge_rebase` in [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh) refuses `git rebase` in the live repository (`TILLR_GIT_LANDING=1`) whenever `--root`, a protected branch operand, or any `<upstream>` / `--onto` target falls outside `<effective_base>..HEAD` (where `<effective_base>` resolves from `rebased-base.json` in `$TILLR_SCRATCH_DIR`, falling back to `TILLR_GOAL_BASE`). Control actions (`--abort`, `--continue`, `--skip`, `--quit`, `--edit-todo`, `--show-current-patch`), intra-branch rebases on `<effective_base>..HEAD`, and `$TMPDIR` `git init` fixtures remain unrestricted.

### 3.2 Bounded `tillr-run lane-rebase` and `rebased-base.json` settlement

`tillr-run lane-rebase` ([`tools/tillr-run/run/lane_rebase.go`](../../tools/tillr-run/run/lane_rebase.go), permitted through [`tools/tillr-run/shims/lib/store.sh`](../../tools/tillr-run/shims/lib/store.sh) because it opens no SQLite store) performs safe in-run linear rebasing:

1. Validates `<lane>/trunk-green.json` (`target_sha` non-empty, newer than `effective_base`, valid lineage on `refs/heads/main`, no active `.git/rebase-*`, and not inside a parallel per-node checkout).
2. Resolves the real `git` binary past the lane shim and runs `git rebase --autostash --onto <target_sha> <effective_base>`.
3. On clean completion, atomically writes `rebased-base.json` (`staged_base_sha`, `previous_base_sha`, `effective_base_sha`, optional `effective_node_base_sha`, `rebased_from_head`, `rebased_to_head`, `trunk_green_seq`) inside `run.DurableDir` ([`tools/tillr-run/run/rebased_base.go`](../../tools/tillr-run/run/rebased_base.go)).
4. Ending tools across `pi` (`land.ts`, `keep-going.ts`, `no_change.ts`), `claude` (`claude/landing.go`), and `native` (`native/ending.go`, `native/keep_going.go`) resolve `effective_base_sha` via `ResolveEffectiveBase`, rejecting `land` when `HEAD == effective_base_sha` and writing `base: effective_base_sha` in `landing-offer.json`.
5. At settlement, `validateLandingOffer` ([`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) and `settleRebasedBase` ([`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) calling `VerifyAndSettleRebasedBase` in [`tools/tillr-drain/internal/trunkgreen/rebased_base.go`](../../tools/tillr-drain/internal/trunkgreen/rebased_base.go)) verify `rebased-base.json` against `<lane>/trunk-green.json`, `refs/heads/main`, and `HEAD`, update `BaseSHAFile`, `ItemBaseSHAFile`, `NodeBaseSHA`, and `Candidate.BaseSHA`, and emit `drain.base-advanced` (registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)).

An `item_base_sha` that is an ancestor of both `HEAD` and trunk settles by ancestry against the receipt, not by the staged base (designer's decision [`D-OD19`](../design/operator-decisions-inside-tillr.md#D-OD19), which the owner may overturn). Behind the effective base, the lane settles forward whether or not the item base is behind the staged base. Ahead of it, the obsolete receipt is removed and both base files stay unchanged. Diverged across a trunk merge, the lane takes the clean recovery of `D-OD15` or its single `ReasonStaleBase` hold with the work preserved. An item base off trunk is still refused with the lineage message, and a recorded lineage hold clears once for each run.

---

## 4. Multi-node `NodeBaseSHA`, pre-gate take-in, and conflict handling (`D-WR6`, `D-WR7`, `D-WR8`)

- **Between sequential nodes (`D-WR6`).** Before staging sequential node $k+1$ on the primary item worktree, `stageDispatches` ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) and `trunk_repair.go` linearly rebase unapplied actionable `<lane>/trunk-green.json` targets across `ItemBaseSHA..HEAD`, advancing `ItemBaseSHAFile` and `BaseSHAFile` to `target_sha`, staging node $k+1$'s `NodeBaseSHA` as the rewritten `HEAD` (`Ck'`), and updating the next node's brief header.
- **Rebase exclusion base (`D-RCPB5`).** `rebaseWorkflowLaneOntoTarget` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) does not replay from the recorded item base unchanged. After restoring the lane to the commit it replays, it passes the recorded item base, that commit and the target to `effectivebase.EffectiveBase`, and runs `git rebase --onto <target> <exclusion base>` with the result. When the lane's commit was cut from a trunk commit newer than the item base, trunk commits the target already contains are excluded, so they cannot conflict with later trunk edits. Real conflicts still route to the conflict refusal and the repeated-pair hold.
- **Mid-node `NodeBaseSHA` rewrite mapping (`D-WR6`).** When a sequential writer runs `tillr-run lane-rebase` with `ItemBaseSHA < NodeBaseSHA <= HEAD`, `createScratchPostRewriteHook` in [`tools/tillr-run/run/lane_rebase.go`](../../tools/tillr-run/run/lane_rebase.go) passes `git -c core.hooksPath=<scratch-hooks>` under `durableDir` (writing zero refs into `.git/refs/`), maps `Ck -> Ck'`, and records `effective_node_base_sha` in `rebased-base.json` so `fenceViolation` checks only node $k+1$'s commits (`Ck'..HEAD`).
- **Parallel writers (`D-GP16`).** `LaneRebase` refuses execution inside per-node fan-out checkouts (`<lane-root>/<item-id>/nodes/<node-key>/worktree`); between-node take-in waits until `join` finishes on the primary item worktree.
- **Pre-gate only (`D-WR7`).** `preRebaseRepairedTrunk` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) rebases unapplied actionable `<lane>/trunk-green.json` targets strictly before `tillr-gate` starts (`!reattaching`), so `tillr-gate` runs once on `(target_sha, new_head)` and writes one `gate.verdict` binding `(target_sha, new_head^{tree})` for `tillr-land`. Already-gated or in-flight candidates are never rebased.
- **Conflict handling (`D-WR8`).**
  - *In-run without `--reconcile`:* `LaneRebase` captures conflicting paths and commits, runs `git rebase --abort`, restores `orig_head` and autostash byte-for-byte without touching `rebased-base.json`, and returns structured conflict details so the worker can keep working on `effective_base` or opt into `--reconcile`.
  - *In-run with `--reconcile`:* advances `rebased-base.json` to `target_sha`, saves `orig_head` in run scratch notes, and leaves conflict markers in the worktree for the worker to resolve.
  - *Loop between-node or pre-gate:* aborts cleanly, pins the pre-rebase head at `refs/tillr/runs/<run_id>`, and returns `ANSWER: conflict` uncounted to the authoring worker session on `target_sha` (`preserveWork` + `conflictFix`), restarting cleanly on identical `conflictEndingKey` repeat or settling empty post-rebase diffs via `settleAlreadyOnTrunk`. The loop also records the exact `(rebase_node_base_sha, rebase_trunk_sha)` on the refusal. A second conflict on that identical pair in the same retry cycle retires an unlaunched continuation and holds with `stage-failed`, or holds pre-gate examination with `settle-failed`, instead of replaying the deterministic rebase.

---

## 5. Verification tests

- **Lane `git rebase` shim and `lane-rebase` CLI exemption (`D-WR4`):** [`tools/tillr-run/run/lane_shims_rules_test.go`](../../tools/tillr-run/run/lane_shims_rules_test.go) (`rebase` rule, `rebased-base.json` floor, `lane-rebase` store-shim bypass).
- **Monotonic `<lane>/trunk-green.json` and pre-gate / between-node take-in (`D-WR1`, `D-WR2`, `D-WR6`, `D-WR7`, `D-WR8`):** [`tools/tillr-drain/internal/trunkgreen/trunkgreen_test.go`](../../tools/tillr-drain/internal/trunkgreen/trunkgreen_test.go), [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go).
- **`tillr-run lane-rebase`, `rebased-base.json`, `NodeBaseSHA` mapping, and `drain.base-advanced` (`D-WR4`, `D-WR5`, `D-WR6`, `D-WR8`):** [`tools/tillr-run/run/lane_rebase_test.go`](../../tools/tillr-run/run/lane_rebase_test.go), [`tools/tillr-run/run/rebased_base_test.go`](../../tools/tillr-run/run/rebased_base_test.go), [`tools/tillr-drain/internal/trunkgreen/rebased_base_test.go`](../../tools/tillr-drain/internal/trunkgreen/rebased_base_test.go), [`tools/tillr-drain/drain/base_advanced_test.go`](../../tools/tillr-drain/drain/base_advanced_test.go).
- **Adapter turn-gap notices, `rebase_trunk`, and `obstacle(kind: "trunk")` guard (`D-WR3`):** [`tools/tillr-run/run/trunk_green_notice_test.go`](../../tools/tillr-run/run/trunk_green_notice_test.go), [`tools/tillr-run/backends/pi/testdata/land.test.mjs`](../../tools/tillr-run/backends/pi/testdata/land.test.mjs), [`tools/tillr-run/claude/landing_test.go`](../../tools/tillr-run/claude/landing_test.go), [`tools/tillr-run/native/ending_test.go`](../../tools/tillr-run/native/ending_test.go).

---

## 6. Why it's this way

On 2026-11-25, when ruling that lanes start from the trunk tip, the owner asked:

> "maybe we can also notify when/if things go green and give the worker a chance to rebase while working before landing?"

That question prompted the design; every concrete mechanism below (`D-WR1`–`D-WR8` and [`OQ-WR1`](#OQ-WR1)–[`OQ-WR3`](#OQ-WR3), pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) on 2026-12-02) is a **designer's decision that the owner may overturn**, operating within [Landing principles](../design/landing-principles.md) ([§1](../design/landing-principles.md#1-a-refusal-must-be-a-verdict), [§2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once), [§14](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)) and [Gate](./gate.md) ([`D-GR55`](./gate.md#D-GR55), [`D-FG1`](./gate.md#D-FG1)).

| ID | Ruling / Decision |
| :--- | :--- |
| <a id="D-WR1"></a>`D-WR1` | **Designer's decision (overturnable by owner):** Never notify or offer a rebase to a worker whose current `base_sha` was already proved green with no red check, nor on silent `base-proved` catch-up; notify only when an unproved or red base is cleared (`green-advanced` or `check-repaired-on-tip`). Rejected: notifying on every sibling landing or green advance, whose cost scales with trunk velocity against [Landing principle 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once). |
| <a id="D-WR2"></a>`D-WR2` | **Designer's decision (overturnable by owner):** `tillr-drain` writes `<lane>/trunk-green.json` atomically outside `<lane>/worktree`, advancing `target_sha` monotonically along `main` ancestry and excluding fork lanes, `fixer-main-*`, and remote-sync items. Rejected: writing inside `worktree` (dirties `git status` and allows forgery). |
| <a id="D-WR3"></a>`D-WR3` | **Designer's decision (overturnable by owner):** Deliver mid-run notices in-process at tool/turn gaps on `pi`, `claude`, and `native` (backed by `trunk-green-ack.json` so each `target_sha` surfaces at most once), intercept `obstacle(kind: "trunk")` immediately when cleared, and never signal `muse` or `agy` (`cannot-resume`). Rejected: pausing `pi` or killing `claude` for an optional rebase hint. |
| <a id="D-WR4"></a>`D-WR4` | **Designer's decision (overturnable by owner):** Preventatively refuse raw worker `git rebase` onto `main` in [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh) (`edea0bec`), and provide `tillr-run lane-rebase` (`rebase_trunk` tool on `pi`, `claude`, `native`) paired with automatic loop rebase between sequential nodes and before the gate. |
| <a id="D-WR5"></a>`D-WR5` | **Designer's decision (overturnable by owner):** Record in-run rebases in `rebased-base.json` in `run.DurableDir`, read `effective_base_sha` in ending tools, and validate it against `<lane>/trunk-green.json` and `main` ancestry on settlement before updating `BaseSHAFile`, `ItemBaseSHAFile`, and `Candidate.BaseSHA` (`drain.base-advanced`). Rejected: inferring `Candidate.BaseSHA` from `git merge-base` without a receipt. |
| <a id="D-WR6"></a>`D-WR6` | **Designer's decision (overturnable by owner):** Advance `NodeBaseSHA` alongside `ItemBaseSHA` on sequential multi-node rebases (staging `Ck'` between nodes, mapping `Ck -> Ck'` via a scratch `post-rewrite` hook mid-node without writing `.git/refs/`), and disable `lane-rebase` on parallel `D-GP16` node checkouts. |
| <a id="D-WR7"></a>`D-WR7` | **Designer's decision (overturnable by owner):** Apply green-advance and check-repair rebases strictly before a candidate's pre-merge gate runs so `tillr-gate` runs once on `(target_sha, new_head)` and `gate.verdict` binds `(target_sha, new_head^{tree})` for `tillr-land`; never rebase an in-flight or already-gated candidate. |
| <a id="D-WR8"></a>`D-WR8` | **Designer's decision (overturnable by owner):** Abort in-run rebase conflicts byte-for-byte cleanly by default (with opt-in `--reconcile`), and route between-node / pre-gate loop conflicts uncounted via `preserveWork` + `conflictFix` on `target_sha` (settling empty diffs via `settleAlreadyOnTrunk`). |
| <a id="OQ-WR1"></a>[`OQ-WR1`](#OQ-WR1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Notify workers on an unproved or red base on both proved repairs (`green-advanced`) and fast check fixes (`check-repaired-on-tip`) while leaving healthy workers undisturbed (Option A). |
| <a id="OQ-WR2"></a>[`OQ-WR2`](#OQ-WR2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Offer an opt-in guarded `lane-rebase` tool mid-task plus automatic loop rebase between steps and before the gate (Option A). |
| <a id="OQ-WR3"></a>[`OQ-WR3`](#OQ-WR3) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn):** Rebase linearly onto the repaired trunk commit and advance the recorded base rather than creating a merge commit (Option A). |
