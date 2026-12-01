---
title: "A landing is a suspended tool call — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
depends-on:
  - tillr-landing-call.md
summary: "Companion implementation plan for tillr-landing-call.md against HEAD 3d2b1dbcba41: all four code tasks landed (6079c019, c9455679, 10302089, 2bd05bd3), and post-landing-worktree-retention is cancelled by the owner's 2026-11-30 Option A ruling on OQ-LC1."
---

# A landing is a suspended tool call — implementation plan

**Design:** [`tillr-landing-call.md`](./tillr-landing-call.md)
**Design stamped at:** `7f09a28518e0b73887e7766ff5f189a2ac5f4405`
**Tree stamped at:** `3d2b1dbcba41d33d48f566814a148b3fd76ce929`

## Ground truth on the tree

Surveyed against `3d2b1dbcba41d33d48f566814a148b3fd76ce929` (originally cut at `0bb381f00981cedd2f7b970dddd87df7f53bb287`):

- **Already built on `HEAD`:**
  - `D-LC1`, `D-LC2`, `D-LC4`, `D-LC7`, `D-LC8`, `D-LC9`, `D-LC12`, `D-LC13` ([`tillr-landing-call.md`](./tillr-landing-call.md#decision-ledger)): `land`, `obstacle` and `no_change` tools, immediate pre-park validation, promptless replay, and `call.delivered` transcript reconciliation across `pi` (`tools/tillr-run/backends/pi/{land.ts,obstacle.ts,no_change.ts}`), Claude Code (`tools/tillr-run/claude/landing.go`), and `native` (`tools/tillr-run/native/{ending.go,keep_going.go}`).
  - `D-LC5`, `D-LC6` ([Section 4](./tillr-landing-call.md#4-landed-and-proven-one-call-two-events), [Section 5](./tillr-landing-call.md#5-the-record)): `recordLandingCallLanded` (`tools/tillr-drain/drain/loop.go`) records `call.landed` and keeps the call open across merge; `reconcileLandingCalls` (`tools/tillr-drain/drain/landing_call_lifecycle.go`, called from `heavy_loop.go`) closes open landed calls silently with `reason: "proven"` once `refs/tillr/green` contains the landing (and `superseded` / `withdrawn` on terminal items); `appendRevert` (`tools/tillr-drain/drain/heavy_revert.go`) records `call.answered` (`Kind: "reverted"`) and `stageLandingAnswer` (`tools/tillr-drain/drain/landing_call.go`) delivers `ANSWER: reverted` as the call's `tool_result`.
  - Item-owned worktrees and bounded idle collection ([`tillr-vocabulary.md`](./tillr-vocabulary.md#3-what-a-lane-was-and-the-worktree-as-a-resource), [`OQ-LC1`](./tillr-landing-call.md#OQ-LC1)): `collectEndedItemDir` (`tools/tillr-drain/drain/ended_item_lane.go`) and `collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`) stage `<lane-root>/<item-id>/worktree` per item and retain landed item directories and scratch idle until `landingProven`, deleting earlier only at the count or disk cap.
  - `conflict-tool-result` (landed in `6079c019`): delivers `ANSWER: conflict` via `stageLandingAnswer` as the `land` call's `tool_result` with the item's worktree left on the worker's own candidate branch (`D-LC3`, [Section 10.1](./tillr-landing-call.md#101-what-remains-to-build)).
  - `revert-worker-branch` (landed in `c9455679`): keeps the worker's candidate branch checked out (or restores it from `refs/tillr/items/<item-id>` if budget-evicted) when `RefusalReverted` resumes a worker session (`D-LC5`, `D-LC11`, [Section 10.1](./tillr-landing-call.md#101-what-remains-to-build)).
  - `compaction-call-guard` (landed in `10302089`): skips drain-driven session compaction whenever a session holds an open or answered (undelivered) `call.*` record (`D-LC10`, [Section 6.3](./tillr-landing-call.md#63-failure-cases)).
  - `view-landing-calls` (landed in `2bd05bd3`): surfaces per-item landing-call state (`"landed, proof pending"`, parked-session status) and queue-wide open-call counts in `tools/tillr-view/` ([Section 4](./tillr-landing-call.md#4-landed-and-proven-one-call-two-events), [Section 10.1](./tillr-landing-call.md#101-what-remains-to-build)).
- **Cancelled by [`OQ-LC1`](./tillr-landing-call.md#OQ-LC1) (`2026-11-30`):**
  - `post-landing-worktree-retention`: on `2026-11-30`, the owner ruled Option **A** on [`OQ-LC1`](./tillr-landing-call.md#OQ-LC1) (keep an item's directory and scratch idle until the full suite passes, deleting earlier only at the count or disk cap), keeping the existing `ended_item_lane.go` and `worktree_collect.go` behavior and cancelling this task so `tillr item sync` closes `item-tillr-landing-call-post-landing-worktree-retention`.

## Map and traps

- **Every edit under `tools/tillr*` requires `just format` and `just pack-sync` in the same commit.** `tools/tillr/cmd/pack-sync-check` fails at the gate whenever `yolo-packs/tillr/files/local/share/tillr/` drifts from `tools/tillr*`.
- **`TestArchitecture` in `tools/tillr-drain/drain/` enforces package boundaries and `struct Loop` ceilings.** Do not add new domain `.go` files directly in `tools/tillr-drain/drain/` or add fields/mutexes to `struct Loop`; place new pure helpers in an existing `tools/tillr-drain/internal/` package and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing.
- **Order of `recordConflict` and `stageLandingAnswer` in `tools/tillr-drain/drain/conflict.go`.** Today `conflict.go` attempts `moveLaneOntoTip(ctx, candidate.LaneID, reapplyHead, mainSHA)`, downgrades `reason` from `"resumed-worker"` to `"trunk-conflict"` when `moved == ""`, resets the lane to `mainSHA`, stages `ConflictBrief`, and calls `recordConflict` (`call.answered` with `Kind: "conflict"`) only at the end of dispatch. To deliver `ANSWER: conflict` as `tool-result` on `call-suspends`, `call.answered` must be recorded before `stageLandingAnswer` reads the store, the worktree must stay checked out on the worker's candidate commit (`reapplyHead`) rather than resetting to `mainSHA`, and `base_sha` / `item_base_sha` must advance to `mainSHA` so the gate and lander check the worker's merged or rebased follow-up commit against `mainSHA` (with `land` rejecting a follow-up commit that does not contain `mainSHA` as an ancestor).
- **Keeping the worker's branch on `RefusalReverted` (`tools/tillr-drain/drain/worker_session.go`).** `stageWorkerSession` currently skips `spec.Continue = true` whenever `d.Returned.Cause == RefusalReverted`, resetting the worktree to the post-revert `main` tip while `stageLandingAnswer` delivers `ANSWER: reverted`. Leaving `spec.Continue = true` (and re-creating `<lane-root>/<item-id>/worktree` at `s.HeadSHA` from `refs/tillr/items/<item-id>` / `refs/tillr/runs/<run>` when budget eviction deleted the worktree) preserves the reverted commit at `HEAD`, while `base_sha` advances to the post-revert `main` tip so the repaired commit diffs cleanly against post-revert `main`.

## Tasks

### Task conflict-tool-result: Deliver landing conflicts as the call result on the worker branch

When `Trunk.Squash` refuses a candidate with a merge conflict and `replayOntoTrunk` cannot fast-forward it cleanly, `tools/tillr-drain/drain/conflict.go` currently downgrades `"resumed-worker"` to `"trunk-conflict"`, resets the item's worktree onto `main`, and dispatches `ConflictBrief` as a user prompt instead of answering the open `land` call. Under `D-LC3` and [Section 3.3](./tillr-landing-call.md#33-what-can-come-back), a `call-suspends` worker session must stay on its own branch and receive `ANSWER: conflict` (naming the conflicting paths and target trunk commit) as the `land` call's `tool_result` so the worker reconciles by merge or rebase in the same session.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain . -run '^TestArchitecture$' && go test -C tools/tillr-drain ./drain -run 'TestLandingCall|TestConflict'`
- **Criteria:**
  - **c1:** When a candidate from a `call-suspends` run conflicts with `mainSHA` and `moveLaneOntoTip` cannot replay it cleanly, `tools/tillr-drain/drain/conflict.go` keeps `reason == "resumed-worker"` (`SessionTurn = true`) when the worker session remains in the item directory, leaves the worktree checked out at the worker's candidate commit instead of resetting to `mainSHA`, records `call.answered` (`Kind: "conflict"`, `conflict_paths`, `trunk_before: mainSHA`), and stages `landing-answer.json` via `stageLandingAnswer` with `ResumePrompt` cleared.
  - **c2:** Staging advances the conflict-repair run's `base_sha` to `mainSHA` (and pre-park `land` validation rejects an offer that is not a descendant of `base_sha` when `base_sha` moved ahead of the branch's merge-base), so a worker that merges or rebases onto `mainSHA` and calls `land` gates and squashes cleanly against `mainSHA`, while `footer` sessions and missing-session (`fresh-session`) fallbacks keep their existing conflict brief path.
  - **c3:** Integration tests cover a `call-suspends` squash conflict end to end across `pi`, Claude Code or `native` stand-ins (asserting the worktree stays at the worker's candidate commit on wakeup, `ANSWER: conflict` arrives as `tool_result`, `call.delivered` is recorded, and the reconciled commit lands), `TestArchitecture` passes, and `just format` plus `just pack-sync` leave zero drift.

### Task revert-worker-branch: Keep the worker branch checked out when a revert answers the call

When the after-merge trunk proof attributes a failure to a landed commit and reverts it (`RefusalReverted`), `appendRevert` and `stageLandingAnswer` already deliver `ANSWER: reverted` as the open `land` call's `tool_result`, yet `stageWorkerSession` (`tools/tillr-drain/drain/worker_session.go`) omits `spec.Continue = true` on `RefusalReverted` and resets the worktree to the post-revert `main` tip. Leaving the item's worktree on the worker's candidate commit (and restoring it from the pinned ref if budget collection evicted the directory) lets the resumed worker inspect and amend its own change directly against the post-revert trunk (`D-LC5`, `D-LC11`).

- **Seat:** `build`
- **After:** `conflict-tool-result`
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain . -run '^TestArchitecture$' && go test -C tools/tillr-drain ./drain -run 'TestLandingCall|TestRevert|TestLandingSessionReturns'`
- **Criteria:**
  - **c1:** On `RefusalReverted` with `WorkerSessionReason == "resumed-worker"`, `stageWorkerSession` and `LaneStager.Stage` keep the item's worktree at the reverted candidate's `WorkerSession.HeadSHA` (restoring the checkout from `refs/tillr/items/<item-id>` or `refs/tillr/runs/<run>` when idle worktree collection removed the directory while `<lane-root>/<item-id>/session-id` survived) and set the run's `base_sha` to the post-revert `main` tip.
  - **c2:** `ANSWER: reverted` states the offered commit, the current branch head (`WorkerSession.HeadSHA`), the landed commit, the revert commit (`main` tip), and the failing check's output, and the worker's repaired commit atop `main` passes required-check gating and lands cleanly.
  - **c3:** Regression tests cover both an intact idle item worktree and a budget-evicted item worktree resumed on `RefusalReverted` (plus fallback to `fresh-session` when the session transcript is missing), `TestArchitecture` passes, and `just format` plus `just pack-sync` leave zero drift.

### Task compaction-call-guard: Skip drain session compaction while a landing call is open or answered

Compacting a session transcript while it holds an unanswered or undelivered ending call removes the trailing `tool_use` / `hook_deferred_tool` entry that promptless resume replays, forcing a fallback from `tool-result` to `message` ([Section 6.3](./tillr-landing-call.md#63-failure-cases), `D-LC10`). Today `ensureDesignerCompaction` (`tools/tillr-drain/drain/designer_compaction.go`) compacts long sessions between turns without checking `call.*`. Guarding drain-driven compaction against open and answered calls enforces `D-LC10` across any session compaction path.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain . -run '^TestArchitecture$' && go test -C tools/tillr-drain ./drain -run 'TestDesignerCompaction|TestLandingCall'`
- **Criteria:**
  - **c1:** Drain-driven session compaction (`ensureDesignerCompaction` in `tools/tillr-drain/drain/designer_compaction.go` and a shared store helper reusable by any future worker-session compaction pass) queries `call.*` events for the target `session_id` / item and skips compaction whenever a call is `open` (`call.offered` without `call.closed` or `call.delivered`) or `answered` (`call.answered` without `call.delivered` or `call.closed`), allowing compaction only once all calls on that session are `delivered` or `closed`.
  - **c2:** Unit tests verify that compaction is skipped while a session holds an `open`, `landed`-awaiting-proof, or `answered`-undelivered call and proceeds normally once `call.delivered` or `call.closed` is recorded, `TestArchitecture` passes, and `just format` plus `just pack-sync` leave zero drift.

### Task view-landing-calls: Surface open landing call states and queue counts in tillr-view

`call.offered`, `call.landed`, `call.answered`, `call.delivered`, and `call.closed` are recorded in the store, yet `tools/tillr-view/` currently renders none of them: an operator looking at an item cannot see `"landed, proof pending"` or tell that a session is parked with an unanswered tool call before opening it by hand ([Section 4](./tillr-landing-call.md#4-landed-and-proven-one-call-two-events), [Section 11](./tillr-landing-call.md#11-risks)), and queue status shows no count of open calls ([Section 10.1](./tillr-landing-call.md#101-what-remains-to-build)). Exposing per-item call state and queue-wide open-call counts in `tillr-view` completes the read surfaces.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-view . -run 'TestLandingCall|TestItemHistory|TestStatus'`
- **Criteria:**
  - **c1:** `tools/tillr-view/` reads `call.*` events to expose an item's current and historical landing calls on item detail/history surfaces (`tillr view item` and the item JSON/web read endpoints), distinguishing `"open"` (parked, awaiting gate/judge/land), `"landed, proof pending"` (`call.landed` recorded, awaiting `refs/tillr/green`), `"answered"` (awaiting resume delivery), `"delivered"`, and `"closed"` (`proven`, `superseded`, `withdrawn`, `closed-no-change`), and marking when the item's session is parked on an unanswered call.
  - **c2:** Queue-wide status surfaces (`tillr view status` / `counts.go` and the observatory status JSON) include the count of currently open landing calls across the queue (including calls in `"landed, proof pending"`).
  - **c3:** `tools/tillr-view/README.md` documents any updated CLI/JSON output fields without adding prohibited flag tables (`go run -C tools/tillr ./cmd/tillr-docs-check` passes), targeted `tillr-view` tests cover each call state transition and the queue open-call count, and `just format` plus `just pack-sync` leave zero drift.

### Task post-landing-worktree-retention: Apply the ruled post-landing worktree retention policy

`collectEndedItemDir` (`tools/tillr-drain/drain/ended_item_lane.go`) and `collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`) already keep a landed item's `<lane-root>/<item-id>/worktree` and scratch idle until `landingProven` (`refs/tillr/green` contains the merge), evicting oldest-idle directories earlier only when the count or disk cap is exceeded. On `2026-11-30`, the owner ruled Option **A** on [`OQ-LC1`](./tillr-landing-call.md#OQ-LC1), keeping that idle-until-proven policy with no retention code change.

- **Seat:** `build`
- **After:** `revert-worker-branch`
- **Cancelled by ruling:** [`docs/design/tillr-landing-call.md#OQ-LC1`](./tillr-landing-call.md#OQ-LC1) — owner ruled Option A on 2026-11-30 (keep an item's directory and scratch idle until the full suite passes, deleting earlier only at the count or disk cap)
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain . -run '^TestArchitecture$' && go test -C tools/tillr-drain ./drain -run 'TestEndedItem|TestWorktreeCollect|TestRevert'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/drain/ended_item_lane.go` and `worktree_collect.go` keep a landed item's directory and scratch idle until `refs/tillr/green` proves the merge, deleting earlier only at the count or disk cap per Option A of [`OQ-LC1`](./tillr-landing-call.md#OQ-LC1).
