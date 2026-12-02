---
title: "Cutting trunk-conflict cost: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-trunk-conflict-cost.md
  - landing-principles.md
tags:
  - tillr
  - drain
  - gate
  - conflict
  - rebase
  - plan
summary: "Three-task companion build plan (tcc1–tcc3) for docs/design/tillr-trunk-conflict-cost.md surveyed at 2127d3a570d1: in-place conflict repair for workflow candidates plus non-cfix Go package verdict inheritance (tcc1, unblocked), pre-verify worktree-free merge-tree conflict check plus live detached-gate reattach regression test (tcc2, unblocked), and structural layout of docs/tillr/roadmap.md and docs/reference/gate.md (tcc3, waiting on OQ-TCC1). Earlier sketch TCC-B3 is retired after f2217ef5 removed pre-dispatch ReasonPathHeld serialization."
vantage:
  status-chip: true
---

# Cutting trunk-conflict cost: implementation plan

**Design:** [`tillr-trunk-conflict-cost.md`](./tillr-trunk-conflict-cost.md)
**Design stamped at:** `7972f7a8cd1b40d0d9b89590dec1bd96b7ce683a`
**Tree surveyed at:** `2127d3a570d1` (2026-12-02)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`tcc1` through `tcc3`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-TCC1`](./tillr-trunk-conflict-cost.md#D-TCC1)–[`D-TCC4`](./tillr-trunk-conflict-cost.md#D-TCC4)) translating [Section 7.1 of the parent design](./tillr-trunk-conflict-cost.md#71-net-new-build-items-in-tillr-trunk-conflict-cost-planmd). Under [per-step question holds](./tillr-per-step-question-holds.md) and [`OQ-PR8`](../tillr/decision-provenance-review.md#decision-ledger), tasks `tcc1` and `tcc2` wait on no open question (`Waits on questions: none`) and are immediately dispatchable; task `tcc3` waits on [`OQ-TCC1`](./tillr-trunk-conflict-cost.md#OQ-TCC1).

Sibling tasks already planned in [`tillr-verifier-judgment-across-rebase-plan.md`](./tillr-verifier-judgment-across-rebase-plan.md) (`s2` unblocked; `s1` landed in `d90a0b77`), [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) (`s1`–`s3` landed in `5a25a56e`, `1b85946c`, `d41e0ecc`; `s4`–`s6` waiting on owner questions), and [`tillr-green-trunk-worker-rebase-plan.md`](./tillr-green-trunk-worker-rebase-plan.md) (`wr1` landed in `b616dbaf`; `wr2`–`wr5` waiting on owner questions) are not duplicated here. Earlier sketch `TCC-B3` (`StaticDocPaths` / `ReasonPathHeld` roadmap serialization) is retired after `f2217ef5` removed pre-dispatch `ReasonPathHeld` holds.

## Shared repository and architecture constraints

1. **`tools/tillr-drain` structure rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `tcc1` and `tcc2` modify `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new domain helpers under `tools/tillr-drain/internal/<pkg>`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings without raising or weakening any rule in `TestArchitecture`.
2. **Configured trunk branch, Go formatting, and pack mirror.** Read the repository's configured trunk branch via `l.trunkRef()` / `l.trunkBranch()` rather than hardcoding `refs/heads/main`. Edit only canonical `tools/` and `config/` paths, stage new Go files first, run `just format`, and run `just pack-sync` in the same commit so `yolo-packs/tillr/files/local/share/tillr/` matches `tools/` and `config/tillr/workflows/`.
3. **Targeted test execution.** Run focused `-timeout 60s -run` selectors on edited packages rather than whole-module `go test ./...` or `just done`.
4. **Companion stamp stability.** Tasks `tcc1` through `tcc3` must **not** edit [`tillr-trunk-conflict-cost.md`](./tillr-trunk-conflict-cost.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task tcc1: In-place conflict repair for workflow candidates and non-`-cfix` Go package verdict inheritance

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'ConflictBuildReturn|ConflictReturn|PlanConflict' && go -C tools/tillr-gate test -timeout 60s ./goaffected . -run 'PriorRunVerdicts|MaterializePriorVerdicts|ConflictVerdicts' && go -C tools/tillr-loop test -timeout 60s ./loop -run 'Verdicts|Gate' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Add `conflictBuildReturn(e)` and `buildStageForConflictReturn` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go), wired through [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`freshCandidateReturn`) so a first `RefusalConflict` (`!e.Restart`) whose worker session cannot be resumed retains the workflow graph at its build stage (falling back to the item's freshly loaded workflow's unscoped `work` stage when `WorkerSession` or `Workflow` is absent, never stage `0` `plan`), stages on the current trunk tip with conflict paths, markers, and the pinned candidate ref `refs/tillr/runs/<run_id>`, and preserves `D-JL12` restart at `plan` only when `e.Restart == true` (second identical conflict) and operator park when `cycle.restarted == true` ([Section 3.1](./tillr-trunk-conflict-cost.md#31-why-19-planned-build-conflicts-at-verify-restarted-at-plan), [Section 3.2](./tillr-trunk-conflict-cost.md#32-pure-decision-and-effectful-shell-for-post-verify-conflict-handling), [`D-TCC2`](./tillr-trunk-conflict-cost.md#D-TCC2)).
  - **c2:** Extend [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) (`LoadPriorRunVerdicts` / `MaterializePriorVerdictsIn`), [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) so a `ReasonReturned` conflict-repair run (`Cause == RefusalConflict` and `!Restart`, even when its run ID has no `-cfix` suffix) receives the conflicted predecessor run's `gate.go-packages.json` (same `item_id` only; never cross-item or unrelated ordinary runs), skipping re-execution of unaffected Go packages whose input digests match on the repaired tree ([Section 4.1](./tillr-trunk-conflict-cost.md#41-why-38-conflicts-still-happened-after-the-gate-passed-and-the-remaining-gaps-to-close), [Section 4.2](./tillr-trunk-conflict-cost.md#42-closing-the-gaps-at-o0-trunk-activity-cost), [`D-TCC3`](./tillr-trunk-conflict-cost.md#D-TCC3)).
  - **c3:** Focused tests in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/), [`tools/tillr-gate/goaffected/verdicts_test.go`](../../tools/tillr-gate/goaffected/verdicts_test.go), and [`tools/tillr-loop/loop/`](../../tools/tillr-loop/loop/) verify that a `planned-build@v1` candidate passing `verify` and conflicting under `l.isLandCoordinatorActive()` dispatches directly to an in-place build stage (never `plan`), that a second identical conflict still restarts at `plan` (`e.Restart == true`), that non-`-cfix` conflict-repair runs inherit same-item passing Go package verdicts while rejecting cross-item reuse, and that `TestArchitecture`, `just format --check`, and `pack-sync` pass.

### Task tcc2: Pre-verify worktree-free `merge-tree` conflict check and live detached-gate reattach regression test

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** tcc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'PreVerify|DetachedGate|ActiveGate' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Before launching `verify` in [`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go) and before `judgeCandidate` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (for non-fork, non-remote-sync trunk-squashing candidates where `candidateUsesTrunkSquash` holds and `!reattaching`), run one worktree-free `checkTrunkSquashConflict` ([`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)) against `l.trunkRef()`: when trunk moved on disjoint files or merges cleanly, proceed to `verify` with zero rebases and zero extra LLM turns; when mergeability is already broken, route immediately to `conflictFix` (in-place conflict repair from `tcc1`) without launching a `verify` run ([Section 2.2](./tillr-trunk-conflict-cost.md#22-how-stale-base-conflicts-are-cut-without-rising-with-trunk-activity), [Section 4.2](./tillr-trunk-conflict-cost.md#42-closing-the-gaps-at-o0-trunk-activity-cost), [`D-TCC1`](./tillr-trunk-conflict-cost.md#D-TCC1), [`D-TCC3`](./tillr-trunk-conflict-cost.md#D-TCC3)).
  - **c2:** Add a focused regression test in [`tools/tillr-drain/drain/gate_conflict_test.go`](../../tools/tillr-drain/drain/gate_conflict_test.go) pinning that a reattached live detached gate (`liveGate && !doneGate` in `verifyStepOnce`) registers in `l.activeGates` via `prepareActiveGate` and cancels immediately when `checkActiveGatesOnTrunkMove` observes a conflicting trunk move ([Section 4.2](./tillr-trunk-conflict-cost.md#42-closing-the-gaps-at-o0-trunk-activity-cost), [`D-TCC3`](./tillr-trunk-conflict-cost.md#D-TCC3)).
  - **c3:** Focused tests in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) verify that a candidate whose base already conflicts before `verify` never launches a `verify` run and enters conflict repair, that a disjoint trunk move still runs `verify` with zero rebases, and that `TestArchitecture`, `just format --check`, and `pack-sync` pass.

### Task tcc3: Structural split of `docs/tillr/roadmap.md` and `docs/reference/gate.md` append tails

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** none
- **Creates:** `docs/reference/gate/`
- **Waits on questions:**
  - [`docs/design/tillr-trunk-conflict-cost.md#OQ-TCC1`](./tillr-trunk-conflict-cost.md#OQ-TCC1) — chooses whether to decouple design-run roadmap links and split `docs/reference/gate.md` volatile tables into `docs/reference/gate/` (Option `A`), keep both as single files relying on low-cost conflict recovery (Option `B`, which cancels this task), or decouple `docs/tillr/roadmap.md` only (Option `C`)
- **Verify:** `uvx vantage-check check --strict docs/tillr/roadmap.md docs/reference/gate.md && tools/gate/repo-gate documents && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Execute the owner's ruling on [`OQ-TCC1`](./tillr-trunk-conflict-cost.md#OQ-TCC1) (cancelled under Option `B`): under Option `A` or `C`, update [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json) and [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) (plus any matching workflow prompt check and pack mirror via `just pack-sync`) so design runs no longer append links to [`docs/tillr/roadmap.md`](../tillr/roadmap.md) directly; under Option `A`, also split [`docs/reference/gate.md`](../reference/gate.md)'s volatile gap and decision tables into topic-scoped files under `docs/reference/gate/` while preserving or updating every inbound anchor link ([Section 5.2](./tillr-trunk-conflict-cost.md#52-two-layer-defense-low-cost-recovery-d-tcc4-and-owner-layout-choice), [`D-TCC4`](./tillr-trunk-conflict-cost.md#D-TCC4)).
  - **c2:** Verify zero broken links or anchor regressions across the repository, passing `uvx vantage-check check --strict` on every touched Markdown file, `tools/gate/repo-gate documents`, `tools/gate/repo-gate citations`, `tools/gate/repo-gate pack-sync`, and `go -C tools/tillr test ./tillrdocs`.
