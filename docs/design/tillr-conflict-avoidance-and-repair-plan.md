---
title: "Implementation plan: conflict avoidance and low-cost repair"
status: accepted
stage: DECIDED
stage-since: 2026-11-30
updated: 2026-12-02
planning-actions: none
tags:
  - tillr
  - drain
  - gate
  - land
  - conflict
  - repair
  - plan
summary: "Stamped companion build plan for tillr-conflict-avoidance-and-repair.md: all three unblocked tasks are built on main — mechanical pre-gate and conflict rebase with effective-base detection (s1, 5a25a56e), warm-session conflict turns on footer sessions plus conflict-return dispatch priority (s2, 1b85946c), and same-item Go package verdict reuse wired through tillr-loop and change-gate with incremental per-package flushing (s3, d41e0ecc) — while hot-file splitting (s4), path-overlap turn-gap notices (s5), and gate-entry pairwise holds (s6) remain held on OQ-CAR1 through OQ-CAR3."
next: "Unhold or cancel s4, s5, and s6 once the owner rules OQ-CAR1, OQ-CAR3 (with OQ-WR1 and OQ-WR2), and OQ-CAR2 (unblocked tasks s1, s2, and s3 landed in 5a25a56e, 1b85946c, and d41e0ecc)."
depends-on:
  - tillr-conflict-avoidance-and-repair.md
  - landing-principles.md
  - landing-principles.md#2-re-application-preserves-the-change-not-the-patch
  - landing-principles.md#3-gate-what-will-be-the-tip-once
  - landing-principles.md#15-land-the-smallest-functional-change
  - tillr-per-step-question-holds.md
  - tillr-green-trunk-worker-rebase.md
vantage:
  status-chip: true
---

# Implementation plan: conflict avoidance and low-cost repair

**Design stamped at:** `f516588c224d1325ab23e3e025283a00e1cef55b`
**Tree surveyed at:** `b616dbaf5676` (2026-12-02)

Companion build plan for [`tillr-conflict-avoidance-and-repair.md`](./tillr-conflict-avoidance-and-repair.md) (`status: in-review`, `stage: DESIGN`). Former sketch item `CAR-B3` (pre-lane `livePaths` shared-path queue serialization, [`D-CAR5`](./tillr-conflict-avoidance-and-repair.md#D-CAR5)) was built in `36b0afd6`..`55da75f7` (with pre-dispatch `shared-path-held` holds later removed in `f2217ef5`) and is omitted here. **All three unblocked tasks (`s1`, `s2`, and `s3`) are now built on `main`** (`s1` in `5a25a56e`, `s2` in `1b85946c`, and `s3` in `d41e0ecc`, with digest v2 hardening in `ae8a995e`). Tasks `s4`, `s5`, and `s6` remain held on `question-open` until the owner rules their cited questions; when a ruling cancels a conditional option (for example, Option `B` on [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1), Option `C` on [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3), or Option `A` on [`OQ-CAR2`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR2)), a follow-up plan revision marks that task `- **Cancelled by ruling:**` with the restamped design blob SHA.

> **In short.** Six single-responsibility tasks (`s1`–`s6`) finish low-cost conflict repair and early avoidance on top of `lane_base = tip` (`43455fc4dd`), pre-gate and mid-gate `merge-tree` cancellation (`2c1adc45`), pack-mirror mechanical repair (`b0fc3f57`), and `call-suspends` landing answers (`8b3db8fb`): `s1`–`s3` have now landed on `main` (`5a25a56e`, `1b85946c`, `d41e0ecc`), while `s4`–`s6` wait on [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)–[`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3).

## Architecture and verification invariants

1. **`tools/tillr-drain` structure rules (`s1`, `s2`, `s5`, `s6`).** Every task writing under `tools/tillr-drain` obeys `TestArchitecture`: add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain logic in a focused `tools/tillr-drain/internal/<pkg>` package), keep `*_bridge.go` and `*_aliases.go` forwarding wrappers at or below `10` lines, and keep `struct Loop` within its field and mutex ceilings without raising or weakening any rule in `TestArchitecture`. Both `build` and `verify` run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
2. **Configured trunk branch and pack mirror (`s1`, `s2`, `s5`, `s6`).** Read the repository's configured landing branch via `l.trunkBranch()` (`refs/heads/main` by default after `5ff3da94`) rather than hardcoding `refs/heads/main`. Edit only canonical `tools/` paths; `prepareCandidate` and `packmirror.Sync` regenerate `yolo-packs/tillr/files/local/share/tillr/<module>/` automatically.
3. **Targeted test execution (`s1`–`s6`).** Run focused `-run` selectors on edited Go packages rather than unsharded whole-module `go test ./...` or `just done`.

## Tasks

### Task s1: Mechanical pre-gate and conflict rebase with effective-base detection

*(Landed in `5a25a56e`.)*

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Allowed paths:** `tools/tillr-drain/drain/conflict.go`, `tools/tillr-drain/drain/gate_conflict.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/`
- **Criteria:**
  - **c1:** Compute `effectiveBase(baseSHA, reapplyHead, trunkSHA)` in a focused `tools/tillr-drain/internal/` helper (for example, extending an existing internal package or adding a small single-purpose internal package with no new domain `.go` file in `drain/`): when `reapplyHead^` differs from `baseSHA`, `baseSHA` is an ancestor of `reapplyHead^`, and `reapplyHead^` is an ancestor of `trunkSHA`, return `reapplyHead^` so worker-rebased commits do not replay intermediate trunk commits against themselves; otherwise return `baseSHA`, keeping any single-parent check safe on root and merge commits.
  - **c2:** Use `effectiveBase` in `prepareActiveGate` / `checkTrunkSquashConflict` (`tools/tillr-drain/drain/gate_conflict.go`) and `conflictFix` (`tools/tillr-drain/drain/conflict.go`) so a candidate whose `reapplyHead^` merges cleanly onto the configured trunk tip (`l.trunkBranch()`) is recognized as clean rather than routed as a false squash conflict against stale `candidate.BaseSHA`.
  - **c3:** When a non-fork trunk candidate (`candidate.BaseRef == ""` and `l.laneBasedOnTrunk(candidate.LaneID)`) has `baseSHA != trunkSHA` and merges or rebases cleanly onto `trunkSHA` (`mergeTree` reports zero `CONFLICT` lines or `moveLaneOntoTip` returns `moved != ""`), mechanically advance the candidate onto `trunkSHA` (preserving commit author and message, updating `<lane>/base_sha` and `<lane>/item_base_sha`, setting `RebasedFromHead` when first rebased so `judgeCandidate` re-evaluates stale receipts, appending `candidate.prepared`, and bounding mechanical rebases per pass like `mirrorRepairCount`) and re-enter `verify` with zero `-cfix` `run.allocate` dispatches.
  - **c4:** Preserve existing generated pack-mirror mechanical repair (`repairMirrorOnlyConflict`) and fork/workflow-branch isolation (`!l.laneBasedOnTrunk`), and ensure `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes without raising or weakening any ceiling.
  - **c5:** Focused tests in `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/` cover clean mechanical rebase onto an advanced trunk with zero worker runs, worker-rebased `head_sha^` ancestor detection avoiding a false conflict, pass-bound exhaustion falling through to `conflictFix` instead of looping forever, and non-zero `CONFLICT` markers still entering `conflictFix`.

### Task s2: Warm-session conflict repair on footer sessions and conflict-return dispatch priority

*(Landed in `1b85946c`.)*

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:** none
- **Allowed paths:** `tools/tillr-drain/drain/conflict.go`, `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/dispatchorder/`
- **Criteria:**
  - **c1:** In `conflictFix` (`tools/tillr-drain/drain/conflict.go`), when a candidate hits a real non-mirror conflict (`moved == ""`) and `conflictWorkerReason` validates an intact same-lane warm worker session (`resumed-worker`) on a non-`call-suspends` (`footer`) backend, preserve `<lane>/worker-session.json` and dispatch the `-cfix` run with `fix.SessionTurn = true` (`WorkerSessionReason = "resumed-worker"`) instead of forcing `reason = "trunk-conflict"` and `fix.SessionTurn = false`.
  - **c2:** Stage the warm `footer` `-cfix` worktree cleanly onto `trunkSHA` with conflict evidence — either materializing unmerged conflict markers from `effectiveBase..reapplyHead` or staging `trunkSHA` with `candidate.diff` and inline conflict markers in `ResumePrompt` / `spec.Conflict` — while keeping `call-suspends` `answerAsToolResult` (`8b3db8fb`) unchanged and falling back to a fresh session (`fix.SessionTurn = false` reset to `trunkSHA` with `candidate.diff` and conflict markers) when no warm session is available (`session-missing`, `lane-unavailable`, `cannot-resume`) or when a warm `-cfix` turn fails to resolve the conflict.
  - **c3:** Update [`tools/tillr-drain/internal/dispatchorder/`](../../tools/tillr-drain/internal/dispatchorder/) and `promoteBlockers` / `planItems` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) so an ordinary item returning with conflict-repair evidence (`ReasonReturned` with `Cause == RefusalConflict` or an interrupted `-cfix` continuation) ranks ahead of unstarted ordinary items while staying behind express items and active blockers.
  - **c4:** Obey all `TestArchitecture` rules in `tools/tillr-drain` (no new domain `.go` file in `drain/`, bridge/alias wrappers `<= 10` lines, `struct Loop` ceilings unchanged) and verify `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
  - **c5:** Focused tests in `tools/tillr-drain/internal/dispatchorder/` and `tools/tillr-drain/drain/` verify warm `SessionTurn = true` resume on a `footer` conflict, fresh-session fallback when the session file is missing or in another lane, unchanged `call-suspends` landing-answer delivery, and dispatch ordering placing conflict-returning items ahead of unstarted ordinary items without overtaking express work.

### Task s3: Wire same-item Go package verdict reuse and incremental flushing across gates and repairs

*(Landed in `d41e0ecc`.)*

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Allowed paths:** `tools/tillr-loop/loop/`, `tools/tillr-gate/change_gate.go`, `tools/tillr-gate/change_gate_test.go`, `tools/tillr-gate/goaffected/`
- **Criteria:**
  - **c1:** Update `RunSelectedTests` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) so when `opts.VerdictsOut != ""` and `fallbackGraph != nil`, passing `(pkg, digest)` entries (both reused and newly passed whole-package or narrowed verdicts) are flushed atomically via `SavePackageVerdictsAtomic` as each selected package completes rather than only once after all packages finish, preserving already-passed package verdicts if `SIGTERM` cancels an in-flight gate.
  - **c2:** Extend `LoadPriorCfixVerdicts` (or add a companion helper in [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)) so a re-gated run loads prior passing verdicts both from `<run-dir>/gate.go-packages.json` on the same `run_id` (covering mechanical rebases and mid-gate aborts) and from same-item predecessor runs via `ResolveCfixPriorRunDirs(runDir)` when `IsCfixRunID(runID)` is true, while still refusing any cross-item or unrelated ordinary-run verdict reuse.
  - **c3:** Wire [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) (`compose` / `execute` on the `gate` step) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) so live `tillr-loop gate` invocations pass `TILLR_GO_VERDICTS_OUT=<run-dir>/gate.go-packages.json` and, when prior same-item verdicts exist, materialize `<run-dir>/gate.go-packages.in.json` passed via `TILLR_GO_VERDICTS_IN` through `tillr-gate run` and `tillr-gate change-gate` into `go-affected`.
  - **c4:** Focused tests in `tools/tillr-gate/goaffected/verdicts_test.go`, `tools/tillr-gate/change_gate_test.go`, and `tools/tillr-loop/loop/loop_test.go` verify zero `go test` re-executions on unchanged packages after a docs-only `-cfix` or same-run mechanical rebase, digest invalidation when a package or declared `go-test-edges.json` input changes, non-reuse across distinct `item_id`s, and incremental preservation of completed package verdicts when a slow sibling package is interrupted mid-gate.

### Task s4: Split per-utility contract ledger and slice tables into sub-documents

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:**
  - [`docs/design/tillr-conflict-avoidance-and-repair.md#OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) — chooses whether to move per-utility ledger and slice tables into `docs/design/tillr-utility-contracts/<utility>.md` (Option `A`), rely on `livePaths` serialization with no file split (Option `B`, which cancels this task), or split both [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) and `tools/gate/go-test-edges.json` (Option `C`)
- **Allowed paths:** `docs/design/tillr-utility-contracts.md`, `docs/design/tillr-utility-contracts/`, `tools/gate/go-test-edges.json`, `tools/gate/edges/`, `tools/tillr-gate/goaffected/`, `tools/gate/`
- **Criteria:**
  - **c1:** Implement the layout selected by the owner's ruling on [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1): move per-utility `D-UC*` decision rows (preserving explicit designer-decision provenance and anchor redirects or updated inbound links), reach-in inventories, and build-slice tables into `docs/design/tillr-utility-contracts/<utility>.md` while keeping cross-utility rules in [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (and, if [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) rules Option `C`, split `tools/gate/go-test-edges.json` into per-module `tools/gate/edges/<module>.json` fragments loaded deterministically by `tools/tillr-gate/goaffected/` and `tools/gate/`).
  - **c2:** Verify zero broken links or anchor regressions across the repository (`rg` over all `#D-UC` citations), passing `uvx vantage-check check --strict` on every touched Markdown file, `tools/gate/repo-gate` (`documents`, `citations`, `design-citations`, `provenance`, `scratch`), and `go test -C tools/tillr ./tillrdocs` (plus `go -C tools/tillr-gate test ./goaffected -run 'Edges'` if [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) rules Option `C`).

### Task s5: Path-filtered trunk-overlap.json turn-gap delivery on worker rebase hooks

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:**
  - [`docs/design/tillr-conflict-avoidance-and-repair.md#OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3) — rules whether `<lane>/trunk-overlap.json` offers opt-in `rebase_trunk` (Option `A`), requires worker rebase before `land` (Option `B`), or leaves rebasing strictly to the loop (Option `C`, which cancels this task)
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) — settles the turn-gap notice contract that `<lane>/trunk-overlap.json` shares with `<lane>/trunk-green.json`
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) — settles `tillr-run lane-rebase`, `rebased-base.json`, and Pi/Claude turn-gap hook plumbing that this task extends
- **Allowed paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/`, `tools/tillr-land/land/`, `tools/tillr-run/`
- **Criteria:**
  - **c1:** When a landing succeeds on the configured trunk (`land.landing` with `result == "landed"`), compute canonicalized changed paths (recording optional additive `changed_paths` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) or `git diff-tree` in a `tools/tillr-drain/internal/` helper) and atomically write `<lane>/trunk-overlap.json` (`seq`, `target_sha`, `overlapping_paths`, `updated_at`) outside `<lane>/worktree` only for active writing lanes whose modified or untracked worktree paths intersect `changed_paths` (`0` files written on disjoint lanes).
  - **c2:** Extend `tillr-run lane-rebase` (`rebase_trunk` on `pi` and `claude`, including `--reconcile`) to accept `<lane>/trunk-overlap.json`'s `target_sha` alongside `<lane>/trunk-green.json` when validating and writing `rebased-base.json`.
  - **c3:** Surface unread `<lane>/trunk-overlap.json` notices at most once per `target_sha` (`trunk-overlap-ack.json` in `run.DurableDir`, `0` mid-tool process kills) in the Pi turn-gap extension and Claude `PostToolUse` hook, enforcing opt-in (Option `A`) or pre-`land` mandatory (Option `B`) rebase per the owner's ruling on [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3).
  - **c4:** Obey all `TestArchitecture` rules in `tools/tillr-drain` (`go -C tools/tillr-drain test . -run '^TestArchitecture$'`) and add focused tests in `tools/tillr-drain/`, `tools/tillr-land/land/`, and `tools/tillr-run/` covering overlapping vs. disjoint sibling landings, single-delivery ack deduplication, and `lane-rebase` authorization.

### Task s6: Gate-entry pairwise merge-tree hold against active verifying candidates

- **Seat:** build
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:**
  - [`docs/design/tillr-conflict-avoidance-and-repair.md#OQ-CAR2`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR2) — rules whether gate-entry pairwise `merge-tree` is omitted (Option `A`, which cancels this task), enabled for all active verifying candidates (Option `B`), or enabled only when the ahead heavy gate exceeds an elapsed threshold (Option `C`)
- **Allowed paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/`, `tools/tillr-drain/holdrules/`, `tools/tillr-drain/contract/`
- **Criteria:**
  - **c1:** Implement the gate-entry check selected by [`OQ-CAR2`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR2) (Option `B` or `C`) in a focused `tools/tillr-drain/internal/` helper wired before `gate.started`: test `git merge-tree --write-tree` between a newly prepared candidate and active candidates currently in `Loop.verify` (applying the elapsed-time filter if [`OQ-CAR2`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR2) rules Option `C`), never polling uncommitted building worktrees.
  - **c2:** When `merge-tree` reports a conflict against an active verifying candidate, hold the newcomer in `ReasonInFlightConflict` (`DeferredBy` naming the ahead gating item, surfaced in `tillr-drain why` and registered in `holdrules` / `contract/holds` if persistent) and wake it immediately when the ahead gate either lands (rebasing mechanically via `s1` before gating) or fails/stops its gate (starting the newcomer's gate without further wait).
  - **c3:** Obey all `TestArchitecture` rules (`go -C tools/tillr-drain test . -run '^TestArchitecture$'`) and add focused tests covering colliding vs. disjoint in-flight gates, immediate unhold when the ahead gate fails, mechanical rebase when the ahead gate lands, and `tillrdocs` / contract hold-reason parity.
