---
title: "Verifier judgment across a clean loop rebase"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: c2b861baaf042c3c892f2e4f801b39ee3b90a9d8
covers:
  - tools/tillr-drain/internal/joinmerge/rebase_preserves.go
  - tools/tillr-drain/drain/judge.go
  - tools/tillr-drain/drain/judge_landing.go
  - tools/tillr-drain/drain/trunk_repair.go
  - tools/tillr-drain/drain/conflict.go
  - tools/tillr-drain/drain/settle_judge.go
  - tools/tillr-drain/drain/workflow_exit_record.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-item/item/judge.go
tags: [tillr, drain, verify, rebase, landing, reference]
summary: "How a completed passing verifier judgment carries over across any number of conflict-free loop-made rebases onto a newer trunk before the gate so only the gate runs on the rebased candidate, bound by JudgedBase, Git run pins, and worktree-free three-way git merge-tree equivalence checked at verify, pre-landing, and landing-record sites."
vantage:
  status-chip: true
---

# Verifier judgment across a clean loop rebase

**Status:** Verified 2026-12-03 against `c2b861baaf042c3c892f2e4f801b39ee3b90a9d8`. Decisions [`D-VJR1`](#D-VJR1) and [`D-VJR2`](#D-VJR2) are designer's decisions from an operator request of 2026-11-30 that the owner may overturn; see [Why it's this way](#5-why-its-this-way).

On an opted-in workflow (`planned-build@v1`, `code@v1`, `review-build@v1`, `design@v2`, `conflict-answer@v1`), the verifier runs before the landing gate (`executeVerifyCandidate` -> `executeGateCandidate` -> `executeLandCandidate` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)). When `tillr-drain` mechanically rebases an already-verified candidate onto a newer trunk before the gate and the three-way merge resolves with no non-mirror hunk conflict, the completed passing `JudgeReceipt` carries over without launching another verifier run: **only the gate** runs on the rebased `(new_base, prepared_tree)`.

| Component | Lives in |
| :--- | :--- |
| Worktree-free three-way rebase tree-equivalence check and pre-upgrade base inference | [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go) (`RebasePreservesTree`, `InferPreUpgradeJudgedBase`, `multiCommitRebasePreservesTree`) |
| `JudgeReceipt.JudgedBase`, run-pin creation, pre-gate carry-over, and landing verdict publication | [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) (`JudgeReceipt`, `checkCarriedJudgePreservesTree`, `bindSavedJudge`, `Loop.judgeCandidate`, `Loop.recordLandedJudge`) |
| Pre-landing judgment guard and crash-recovery verdict publication | [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) (`Loop.checkJudgeForLanding`, `Loop.recoverJudgePublication`) |
| Pre-gate rebase onto repaired or overlapping trunk and pre-rebase run-pin creation | [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) (`Loop.preRebaseRepairedTrunk`, `Loop.rebaseCandidateOntoTip`) |
| Pack-mirror-only conflict repair carry-over flag | [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) (`Loop.repairMirrorOnlyConflict`) |
| Backend-hold gating for unfinished vs. carried-over receipts | [`tools/tillr-drain/drain/settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go) (`candidateReviewBackendHold`), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) |
| Candidate `RebasedFromHead` field | [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`Candidate.RebasedFromHead`) |
| Store-binding check on immutable `evaluated_head` and `evaluated_tree` | [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) (`CheckJudge`, `RecordJudge`) |

**Reads with:** [Landing principles](../design/landing-principles.md) ([Section 18](../design/landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)), [Judge and lifecycle](../design/tillr-judge-and-lifecycle.md) ([Section 2.1](../design/tillr-judge-and-lifecycle.md#21-topology-relative-to-gate-and-land-d-jl1), [Section 6](../design/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow)), [Diff review](../design/tillr-diff-review.md) ([Section 4.4](../design/tillr-diff-review.md#44-the-verify-node-and-the-opted-in-judge)), [Shared-path serialization](./tillr-shared-path-serialization.md) ([Section 5](./tillr-shared-path-serialization.md#5-path-filtered-mechanical-pre-gate-rebase)), [Green-trunk worker rebase](./tillr-green-trunk-worker-rebase.md) ([Section 4](./tillr-green-trunk-worker-rebase.md#4-multi-node-nodebasesha-pre-gate-take-in-and-conflict-handling-d-wr6-d-wr7-d-wr8)), and [Gate](./gate.md) ([`D-GR2`](./gate.md#D-GR2)).

---

## 1. Carry-over scope and re-judgment boundaries (`D-VJR1`)

Before starting the gate on an ungated repository candidate, `Loop.preRebaseRepairedTrunk` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) rebases the candidate cleanly onto `mainSHA` when the trunk tip carries a recorded trunk repair newer than `candidate.BaseSHA` or modified any path in `pathclaims.CandidatePaths` since `candidate.BaseSHA` ([`D-SPS8`](./tillr-shared-path-serialization.md#D-SPS8)). `Loop.repairMirrorOnlyConflict` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) rebases the same way when only derived pack-mirror paths conflicted, and `Loop.rebaseCandidateOntoTip` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) replays an off-base candidate onto its recorded base.

When any of those loop-owned rebases succeeds without a non-mirror hunk conflict, a completed passing `JudgeReceipt` (`len(receipt.Raw) > 0` with `Outcome == "pass"`) carries over directly to `Loop.prepareCandidate` and `tillr-gate`:

- **Clean loop rebases cause zero re-judgments**, regardless of how many trunk repairs land while a candidate waits for or runs the gate.
- **Only the gate** runs on the rebased `(new_base, prepared_tree)`.

A verifier run is still required in three explicit boundaries:

1. **No completed passing judgment yet (`len(receipt.Raw) == 0`):** If an earlier verifier run was interrupted, paused, or ended before writing a checked passing receipt (`JudgeReceipt.Raw` is empty), no verdict exists to carry over; `Loop.judgeCandidate` dispatches an unused `-fresh` run via `nextUnusedJudgeRunID` on the rebased candidate. (A completed `not-done` or `defective` verdict already settled and returned the candidate before `preRebaseRepairedTrunk` ran.)
2. **A non-mirror rebase conflict:** When `preRebaseRepairedTrunk` aborts on a hunk conflict (`*candidateRebaseConflict`), `executeGateCandidate` routes the candidate to `conflictFix` (`-cfix`), where a worker authors a new commit ([`D-DR8`](../design/tillr-diff-review.md#D-DR8)). That worker-authored commit goes through both the verifier and the gate, and repeated identical conflicts remain bounded without a counter by [`D-JL12`](../design/tillr-judge-and-lifecycle.md#decision-ledger) (a second identical `conflictEndingKey` restarts from trunk; a further identical conflict parks for the operator).
3. **Store-binding invalidation (`item.CheckJudge`):** If the item's criterion text (`criterion-hash`), workflow evaluator (`evaluator-binding`), or request amendment (`amendment-stale`) changed in the store after the receipt was produced, `item.CheckJudge` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) refuses the receipt as stale.

---

## 2. Binding, Git pins, tree-equivalence check, and check sites (`D-VJR2`)

Carry-over binds a passing receipt to the judged `(JudgedBase, Options.Head, Options.Tree)` triple and verifies worktree-free three-way `git merge-tree --write-tree` equivalence against the current `(BaseSHA, workerHead)`.

### 2.1 Recorded fields and Git ref pins

- **`JudgeReceipt.JudgedBase`:** [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) records `JudgedBase string` (`json:"judged_base,omitempty"`) from `c.BaseSHA` (`B_0`) when the receipt is created for `H_0 = workerHead` (`c.WorkerHeadSHA` if non-empty, else `c.HeadSHA`) and `T_0 = H_0^{tree}`.
- **Immutable `Options.Head` and `Options.Tree`:** `JudgeReceipt.Options.Head` (`H_0`), `JudgeReceipt.Options.Tree` (`T_0`), and `JudgeReceipt.Raw` are never rewritten on carry-over. `item.CheckJudge` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) continues to enforce `output.EvaluatedHead == H_0` and `output.EvaluatedTree == T_0`.
- **Git run pins:** When `Loop.judgeCandidate` saves a passing `JudgeReceipt` on a landing item, it pins `H_0` at `refs/tillr/runs/<judge_run_id>` via `writeRunPin` in `l.cfg.Root`. Before `git rebase --onto`, `Loop.preRebaseRepairedTrunk` pins pre-rebase `candidate.HeadSHA` at `refs/tillr/runs/<run_id>` so `H_0` and its ancestor `B_0` stay reachable across rebases, worktree cleanup, and `refs.go` sweeps (`!contained[ref.Ref]` retains unmerged run pins).
- **`Candidate.RebasedFromHead` retention:** `preRebaseRepairedTrunk`, `rebaseCandidateOntoTip`, and `repairMirrorOnlyConflict` set `Candidate.RebasedFromHead = oldHead` (`H_0`) only when `RebasedFromHead == ""` and `oldHead != newHead`. When `Loop.judgeCandidate` carries a receipt over, it retains `c.RebasedFromHead = receipt.Options.Head` (`H_0`) across subsequent rebases (`H_0 -> H_1 -> ... -> H_k`), clearing `c.RebasedFromHead` only when a fresh verifier run executes on `workerHead`.

### 2.2 Worktree-free three-way tree equivalence (`joinmerge.RebasePreservesTree`)

`RebasePreservesTree(ctx, repo, judgedBase, judgedHead, targetBase, candidateHead)` in [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go) operates solely on immutable Git objects in `repo` without touching any worktree or index:

1. **Resolution and ancestry preconditions:** Requires non-empty `repo`, `B_0`, `H_0`, `B_k`, `H_k`, resolves each commit and tree, and verifies `git merge-base --is-ancestor B_0 H_0`.
2. **Identity fast path:** Returns `true` immediately when `B_0 == B_k` and `H_0 == H_k`.
3. **Forward-rebase ancestry:** Verifies `git merge-base --is-ancestor B_0 B_k` (true by transitivity across any forward chain `B_0 -> B_1 -> ... -> B_k`) and `git merge-base --is-ancestor B_k H_k`.
4. **Single-shot three-way merge:** Runs `git -C <repo> merge-tree --write-tree --name-only -z --merge-base=<B_0> <B_k> <H_0>` and evaluates `treesMatchModuloPackMirror`:
   - On clean merge (exit `0`), accepts if `T_merged == H_k^{tree}`, or if every path differing between `T_merged` and `H_k^{tree}` satisfies `boundary.PackMirrorModule(path)` and has the same entry in `H_k^{tree}` as in `B_k^{tree}` (covering `Loop.repairMirrorOnlyConflict` before `Loop.prepareCandidate` regenerates `pack-sync`).
   - On conflict (exit `1`), accepts only if every conflicted path satisfies `boundary.PackMirrorModule(path)` (`boundary.FilterMirrorConflicts`), every non-mirror path matches between `T_merged` and `H_k^{tree}`, and every differing mirror path in `H_k^{tree}` matches `B_k^{tree}`.
5. **Multi-commit piece fallback (`multiCommitRebasePreservesTree`):** When `B_0..H_0` has two or more first-parent commits (such as `planned-build@v1` pieces where commit 1 renames a file and commit 2 edits it) and single-shot `merge-tree` did not match, folds `git rev-list --reverse --first-parent B_0..H_0` commit-by-commit with `git merge-tree --write-tree --merge-base=<C_i^1> <tipTree> <C_i>` starting from `tipTree = B_k^{tree}`, accepting iff every step succeeds (or has mirror-only conflicts) and the final `tipTree` matches `H_k^{tree}` modulo `PackMirrorModule` paths matching `B_k^{tree}`.

Any non-mirror path added, modified, or dropped relative to the conflict-free merge, any non-descendant `targetBase`, any missing or unrelated `judgedHead`, or any non-mirror hunk conflict returns `false`.

### 2.3 The three check sites

1. **Pre-gate verify (`Loop.judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)):** When `receipt != nil && c.RebasedFromHead != "" && receipt.Options.ItemID == c.ItemID && receipt.Options.Head == c.RebasedFromHead && receipt.Options.Head != workerHead` and `len(receipt.Raw) > 0`, verifies `joinmerge.RebasePreservesTree(ctx, repo, judgedBase, receipt.Options.Head, c.BaseSHA, workerHead)`, followed by `bindSavedJudge`, `item.CheckJudge`, and `checkJudgeScope`. On pass, retains `receipt` and `c.RebasedFromHead = receipt.Options.Head`, logs `loop: carrying verifier judgment for <item> (<judge_run>) across rebase onto <base> (judged at <head>)`, and advances directly to `prepareCandidate` and the gate without starting a `-fresh` run. If `RebasePreservesTree` returns `false` (and `receipt.JudgedBase != ""` or pre-upgrade base inference succeeded), holds the item as `ReasonJudgeUnreadable` (`"saved judgment does not match rebased candidate tree"`).
2. **Pre-landing guard (`Loop.checkJudgeForLanding` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)):** Before `tillr-land` squashes onto trunk, accepts `receipt` iff either `(receipt.Options.Head == head && receipt.Options.Tree == head^{tree})` or `(c.RebasedFromHead == receipt.Options.Head && checkCarriedJudgePreservesTree(ctx, repo, c.Judge, c.BaseSHA, head) && receipt.Options.Tree == H_0^{tree})`, alongside `EvaluatorBinding` / `LatestAmendmentID` / `item.CheckJudge`. Any mismatch returns `evaluator-candidate` (`"saved judgment belongs to a different candidate"` -> `ReasonJudgeUnreadable`).
3. **Landing verdict publication (`bindSavedJudge` and `Loop.recordLandedJudge` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), including `Loop.recoverJudgePublication` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)):** Enforces `checkCarriedJudgePreservesTree` in `repo = l.cfg.Root` (falling back to `c.Worktree` only when `l.cfg.Root == ""` in unit fixtures) while leaving `options.Head = H_0`, `options.Tree = T_0`, and `options.Landed = trunk_after`, so `item.RecordJudge` writes `item.verdict` with `evaluated_head: H_0`, `evaluated_tree: T_0`, and `landed: [trunk_after]`.

---

## 3. Degenerate cases, concurrency, crash recovery, and pre-upgrade state

- **Chained rebases (`B_0 -> B_1 -> B_2 -> ... -> B_k`):** Because `JudgedBase` stays `B_0` and `Candidate.RebasedFromHead` stays `H_0` across every clean rebase, `RebasePreservesTree` compares `(B_0, H_0)` directly against `(B_k, H_k)` without walking intermediate commits `H_1 .. H_{k-1}`.
- **Loop-authored maintenance commits (`WorkerHeadSHA`):** `Loop.prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) runs after `Loop.judgeCandidate` and stores the pre-maintenance head in `c.WorkerHeadSHA` while advancing `c.HeadSHA` to the pack-sync or retirement commit. All three check sites resolve `workerHead` (`c.WorkerHeadSHA` if non-empty, else `c.HeadSHA`), so `RebasePreservesTree` always compares the pre-maintenance worker tree against `(B_0, H_0)`.
- **No-op rebase (`oldHead == head`):** When `c.BaseSHA == mainSHA` or `oldHead == head`, `RebasedFromHead` remains empty and `RebasePreservesTree` takes the identity fast path (`B_0 == B_k && H_0 == H_k`).
- **Trunk history rewrite (`B_0` not an ancestor of `B_k`):** `trunkAncestor` in [`tools/tillr-drain/drain/trunk_history.go`](../../tools/tillr-drain/drain/trunk_history.go) skips `preRebaseRepairedTrunk` when `B_0` is not an ancestor of `mainSHA`, and `RebasePreservesTree` requires `git merge-base --is-ancestor B_0 B_k`, returning `false` on any non-descendant base.
- **Concurrency and crash recovery:** `git merge-tree --write-tree` reads only immutable Git objects in `l.cfg.Root`, so concurrent lanes cannot race it and `Loop.recoverJudgePublication` succeeds after the lane worktree is removed. `candidateReviewBackendHold` in [`tools/tillr-drain/drain/settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go) does not hold a carried-over passing receipt (`len(c.Judge.Raw) > 0 && c.Judge.JudgedBase != ""`) behind a closed verifier backend.
- **Pre-upgrade in-flight receipts (`JudgedBase == ""`):** `InferPreUpgradeJudgedBase` in [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go) resolves `B_0` via `git merge-base <H_0> <B_k>` when `H_0` is reachable and `mergeBase != H_0` is an ancestor of `B_k`. If `H_0` was garbage-collected before upgrade (`ok == false`), `Loop.judgeCandidate` falls back once to an unused `-fresh` judge run rather than stranding the item in `ReasonJudgeUnreadable`; once `receipt.JudgedBase != ""` is recorded, a missing `H_0` or failed `RebasePreservesTree` holds as `ReasonJudgeUnreadable`.

---

## 4. Verification tests

- **Worktree-free rebase tree-equivalence and pre-upgrade base inference (`D-VJR2`):** [`tools/tillr-drain/internal/joinmerge/rebase_preserves_test.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves_test.go) (`TestRebasePreservesTreeCases` covering identity, clean disjoint-file rebase, same-file disjoint-hunk changed-patch-id rebase, chained `B_0 -> B_1 -> B_2` rebase, multi-commit rename+edit rebase, pack-mirror-only differences, and added/modified/dropped/non-descendant/missing/orphan/conflicting rejections; `TestInferPreUpgradeJudgedBase`).
- **Pre-gate carry-over, chained rebases, mirror-only repair, and landing-site enforcement (`D-VJR1`, `D-VJR2`):** [`tools/tillr-drain/drain/trunk_repair_test.go`](../../tools/tillr-drain/drain/trunk_repair_test.go) (`TestPreRebaseRepairedTrunkRejudgesWorkflowCandidateBeforeGate`, `TestPreRebaseRepairedTrunkStillHoldsUnrelatedSavedJudgment`, `TestPreRebaseRejudgmentFailReturnsToBuilder`, `TestPreRebaseRejudgmentAdvancesPastEndedFreshRunID`, `TestPreRebaseChainedMultiRepairCarriesJudgeAcrossRebases`, `TestPreRebaseSameFileDisjointHunkCarriesJudge`, `TestMirrorOnlyConflictRepairCarriesJudge`, `TestCheckJudgeForLandingAndRecordLandedJudgeEnforceTreeEquivalence`).
- **Restart survival during unfinished pre-gate re-judgment:** [`tools/tillr-drain/drain/restart_rejudgment_test.go`](../../tools/tillr-drain/drain/restart_rejudgment_test.go) (`TestRestartDuringPreGateRebaseRejudgmentReachesGate`, `TestLiveRejudgmentRunSurvivesLoopRestartAndAdoptsVerdict`).

---

## 5. Why it's this way

In the keeper session log on 2026-11-30, `pre-rebased <item> onto <tip> before gate` appeared **266** times and `re-judging <item> after pre-gate rebase` appeared **100** times. One candidate (the authority-refs slice of the namespace-confinement fix) passed its verifier, was rebased and re-judged, passed again, and was rebased and re-judged a second time within roughly 45 minutes because two trunk repairs landed in that window, holding [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) throughout while three higher-placed items waited on that path. In the 24 hours before 6:40 AM US Eastern on 2026-11-30, the store recorded **46** `-fresh` verifier runs costing **$43.53** and averaging **30.5 minutes** (including `-fresh` runs started for other reasons).

Weighing the alternatives against [Landing principles](../design/landing-principles.md) ([Section 2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [Section 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)):

- **Gate only (chosen, `D-VJR1`):** `Trunk.Squash` in [`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go) already three-way merges `base_sha..head_sha` onto a moved trunk after the gate (`landed_tree != gated_tree`) with neither a second gate nor a second verifier ([`D-JL28`](../design/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow)). Performing that same conflict-free three-way merge before the gate and running the gate on `(new_base, prepared_tree)` is strictly stronger than post-gate `Trunk.Squash`, keeps gate runs at one on what will be the tip ([`D-GR2`](./gate.md#D-GR2)), and keeps verifier cost at one run per authored candidate instead of scaling with trunk repairs.
- **Re-verify on file overlap (rejected):** Contradicts [Section 2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch) on contested files where disjoint hunks merge cleanly, holds shared paths for 30-minute LLM runs proportional to trunk traffic, and misses cross-file semantic breaks that the gate catches.
- **Always re-verify / numeric cap / hold trunk repairs (rejected):** Always re-verifying multiplies verifier spend and hold time with trunk repair velocity; a numeric cap breaks [Sections 1](../design/landing-principles.md#1-a-refusal-must-be-a-verdict), [5](../design/landing-principles.md#5-only-verdicts-charge), and [6](../design/landing-principles.md#6-a-budget-escalates-it-does-not-loop) (`D-JL9`, `D-JL10`) whether it waives verification or parks valid work; skipping `preRebaseRepairedTrunk` gates against a known-red base; holding trunk repairs behind an ordinary verifier breaks [Sections 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once) and [9](../design/landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work).
- **Comparing `git patch-id` or trusting an unchecked flag (rejected, `D-VJR2`):** `git patch-id` breaks on adjacent context edits ([Section 2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch)), while trusting `RebasedFromHead` without checking Git trees would accept tampered heads.

| ID | Ruling / Decision |
| :--- | :--- |
| <a id="D-VJR1"></a>[`D-VJR1`](#D-VJR1) | **Designer's decision from an operator request (2026-11-30; the owner may overturn it):** After a clean loop-made rebase onto a newer trunk (`Loop.preRebaseRepairedTrunk`, `Loop.rebaseCandidateOntoTip`, or `Loop.repairMirrorOnlyConflict`), carry a completed passing `JudgeReceipt` (`len(receipt.Raw) > 0`, `Outcome == "pass"`) over without running another verifier, and run only the gate on `(new_base, prepared_tree)`. Re-run the verifier only when `len(receipt.Raw) == 0`, when a non-mirror rebase conflict routes to `conflictFix` (`-cfix`, [`D-DR8`](../design/tillr-diff-review.md#D-DR8), bounded by [`D-JL12`](../design/tillr-judge-and-lifecycle.md#decision-ledger)), or when `item.CheckJudge` refuses a changed `CriterionHash`, `EvaluatorBinding`, or `AmendmentID`. Built in `d24bb8f0`. |
| <a id="D-VJR2"></a>[`D-VJR2`](#D-VJR2) | **Designer's decision from an operator request (2026-11-30; the owner may overturn it):** Record `JudgedBase` (`B_0`) on `JudgeReceipt` while keeping `Options.Head` (`H_0`) and `Options.Tree` (`T_0`) immutable, pin `H_0` at `refs/tillr/runs/<judge_run_id>` (and pre-rebase `HeadSHA` at `refs/tillr/runs/<run_id>`), retain `Candidate.RebasedFromHead = H_0` across chained clean rebases, and check worktree-free three-way `git merge-tree --write-tree` equivalence (`joinmerge.RebasePreservesTree`, with `InferPreUpgradeJudgedBase` fallback for pre-upgrade `JudgedBase == ""` receipts) at `Loop.judgeCandidate`, `Loop.checkJudgeForLanding`, and `bindSavedJudge` / `Loop.recordLandedJudge` (recording `item.verdict` with `evaluated_head: H_0`, `evaluated_tree: T_0`, and `landed: [trunk_after]`). Built in `d90a0b77` and `d24bb8f0`. |
