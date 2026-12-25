# Reliability RC1 replay record

Tracked record for task rc1 (`docs/archive/reliability-campaign-plan.md#task-rc1-re-prove-the-combined-reliability-harness-and-fixed-schedules`).

## Method and revision

- Tested source revision: `31a442cb7070cff541cab76745760d88bf40c1a8` (trunk, the commit that restores the delivery replay adapter and schedule categories). The commit that adds this record changes only this Markdown file, so the tested code tree is `31a442cb`. Every check below ran on a worktree at `31a442cb` plus that record, with the verbatim command shown.
- Fixture version: every fixed case and every fuzz seed case has `Schema` 1 and `FixtureVersion` 1 (`dst.ResolveCase` rejects any other value).
- Action sequences: each row's `Resolved actions` is the complete list from `dst.ResolveCase` on the case constructor, printed in `actor:op(arg)@round` form, in order. Nothing is truncated or grouped. Fuzz seed rows are the resolved case produced by `resolveDSTSchedule` for that seed.
- Dates: all runs were made on 2026-12-23.

## Verification checks

Each row was run from `tools/tillr-drain` unless a path is shown; outcomes are the `go test` result lines.

| Check | Command | Outcome |
| --- | --- | --- |
| Shared driver | `go test ./internal/dst -count=1 -run '^TestDST'`, and the full package listed by name with `-v -run '^(…all Test names…)$'` | `ok` (`ok github.com/mschulkind-oss/tillr-drain/internal/dst 0.234s` for the full name list; all listed `--- PASS`) |
| Fixed adapter: receipt restart | `go test ./drain -count=1 -v -run '^TestResumeRestartAfterLandingReceipt$'` | `--- PASS` |
| Fixed adapter: hook restart | `go test ./drain -count=1 -v -run '^TestHookCompletionRestartAfterMove$'` | `--- PASS` |
| Fixed adapter: hook controls | `go test ./drain -count=1 -v -run '^TestHookCompletionReplayControls$'` | `--- PASS` |
| `TestDST*` in the drain package | `go test ./drain -count=1 -v -run 'TestDST\|TestHookCompletion\|TestResumeRestartAfterLandingReceipt\|FuzzDSTSchedule'` | `ok github.com/mschulkind-oss/tillr-drain/drain 319.994s`; every `TestDST*` line `PASS` or `SKIP` (the `SKIP` lines are the env-gated loaders in the next section) |
| `FuzzDSTSchedule` seeds | the same run as the row above; the fuzz target runs its nine seeds as subtests of `FuzzDSTSchedule` | `--- PASS: FuzzDSTSchedule` |
| Seed outcomes | a temporary test (removed before this commit) that resolved each seed with `resolveDSTSchedule` and replayed it with `replayScheduleCase` | nine of nine `outcome=pass` (see the seed rows) |
| Architecture | `go test . -count=1 -v -run '^TestArchitecture$'` (in `tools/tillr-drain`) | `--- PASS: TestArchitecture` |
| Sibling build inputs | `go test ./drain -count=1 -v -run '^TestSiblingBuildInputsCoverEveryChildProgram$'` (in `tools/tillr-drain`) | `--- PASS: TestSiblingBuildInputsCoverEveryChildProgram` |
| Pack mirror | `go run -C tools/tillr ./cmd/pack-sync-check` (from the repository root) | `pack-sync-check exit=0`; the delivered documentation and mirror lines report `ok` |

A temporary dump test was used to print the resolved sequences below; it was deleted before this commit, and `pack-sync-check` was run after its deletion.

## Not counted as product passes

- `TILLR_DST_CASE` loaders: `TestDSTReplayReceipt`, `TestDSTReplayHook`, `TestDSTReplayCollection`, `TestDSTReplayOwner`, `TestDSTReplayDelivery`, `TestDSTReplaySchedule` and `TestDSTReduce` report `SKIP` in every run above because `TILLR_DST_CASE` and `TILLR_DST_REDUCE_CASE` are unset. A skip is not a pass and no row counts one.
- `TestDSTSavedCases` globs `testdata/dst/*.json`. `tools/tillr-drain/drain/testdata` has no `dst` directory at this revision (`ls tools/tillr-drain/drain/testdata` lists `comment-new-task.txt`, `comment-resumed-task.txt`, `fuzz`, `workflow-check`), so the glob matches zero archives. Its `PASS` proves nothing about saved cases.
- Helpers (`replayDelivery`, `replayCollection`, `replayOwner`, `replayHookMove`, `replayScheduleCase`, `resolveDSTSchedule`) are used by the groups above; they are not counted as cases.
- Timeouts: no replay in this record timed out; a timeout would surface as a failure, not a pass.
- Malformed archives: the archive error and corruption tests in `internal/dst` (for example `TestArtifactRejectsCorruption`, `TestReplayWithArtifactArchiveError`) are unit tests of rejection paths and are not counted as product passes of any case.

## Cases

### receipt-ordinary

- Group: Receipt; source: `tools/tillr-drain/drain/dst_receipt_test.go` at `31a442cb`; adapter `receiptAdapter`, checker `checkReceipt`
- Scenario `receipt`, scope `controlled-no-workflow`, schema 1, fixture version 1
- Inputs: ordinary, item-a, lane-1
- Actors: loop, publisher, replacement; faults: publish-exit
- Checks: receipt.attempt, receipt.candidate, receipt.publication, receipt.lease, receipt.pending, receipt.reuse, receipt.completion, receipt.progress
- Goals: item-a -> landed; max steps 11; recovery rounds 8
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); receipt fixture and manifest helpers in `dst_receipt_test.go`
- Observed result: Replayed by `TestDSTReceiptPublisherError`, `TestDSTReceiptMissingPlan`, `TestDSTReceiptGateLookupError` and `TestDSTReceiptPublisherCancellation` (all `PASS`); validated by `TestDSTReceiptCase` (`PASS`); the same action lists are replayed as fuzz seeds `0000` and `0100` (see the seed rows).
- Observed exclusions: scope `controlled-no-workflow`; faults listed above only; no other fault is injected.
- Resolved actions (11): `loop:dispatch(ordinary)@0 , loop:settle()@0 , loop:gate()@0 , loop:consume-gate()@0 , publisher:publish-exit()@0 , replacement:replace()@1 , replacement:reap()@2 , replacement:reconcile-pending()@3 , replacement:scan-land()@4 , replacement:consume-land()@5 , replacement:reconcile-final()@6`

### receipt-resume

- Group: Receipt; source: `tools/tillr-drain/drain/dst_receipt_test.go` at `31a442cb`; adapter `receiptAdapter`, checker `checkReceipt`
- Scenario `receipt`, scope `controlled-no-workflow`, schema 1, fixture version 1
- Inputs: resume, item-a, lane-1
- Actors: loop, publisher, replacement; faults: publish-exit
- Checks: receipt.attempt, receipt.candidate, receipt.publication, receipt.lease, receipt.pending, receipt.reuse, receipt.completion, receipt.progress
- Goals: item-a -> landed; max steps 14; recovery rounds 8
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); receipt fixture and manifest helpers in `dst_receipt_test.go`
- Observed result: Replayed by `TestDSTReceiptPublisherError`, `TestDSTReceiptMissingPlan`, `TestDSTReceiptGateLookupError` and `TestDSTReceiptPublisherCancellation` (all `PASS`); validated by `TestDSTReceiptCase` (`PASS`); the same action lists are replayed as fuzz seeds `0000` and `0100` (see the seed rows).
- Observed exclusions: scope `controlled-no-workflow`; faults listed above only; no other fault is injected.
- Resolved actions (14): `loop:dispatch(resume)@0 , loop:examine-first()@0 , loop:advance(1s)@0 , loop:resume()@0 , loop:settle()@0 , loop:gate()@0 , loop:consume-gate()@0 , publisher:publish-exit()@0 , replacement:replace()@1 , replacement:reap()@2 , replacement:reconcile-pending()@3 , replacement:scan-land()@4 , replacement:consume-land()@5 , replacement:reconcile-final()@6`

### collection-claim-first

- Group: Collection; source: `tools/tillr-drain/drain/dst_collect_test.go` at `31a442cb`; adapter `collectionAdapter`, checker `checkCollection`
- Scenario `collection`, scope `protected-item-worktree`, schema 1, fixture version 1
- Inputs: claim-first, item-a, item-b
- Actors: loop, collector; faults: claim-first
- Checks: collection.order, collection.protection, collection.pending, collection.progress
- Goals: item-a -> in-queue; max steps 1; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); collection fixture and manifest helpers in `dst_collect_test.go`
- Observed result: Replayed by `TestDSTCollection` (all four subtests `PASS`; original and replay executions).
- Observed exclusions: scope `protected-item-worktree`; faults listed above only; no other fault is injected.
- Resolved actions (1): `collector:collect()@1`

### collection-remove-first

- Group: Collection; source: `tools/tillr-drain/drain/dst_collect_test.go` at `31a442cb`; adapter `collectionAdapter`, checker `checkCollection`
- Scenario `collection`, scope `protected-item-worktree`, schema 1, fixture version 1
- Inputs: remove-first, item-a, item-b
- Actors: loop, collector; faults: remove-first
- Checks: collection.order, collection.protection, collection.pending, collection.progress
- Goals: item-a -> in-queue; max steps 3; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); collection fixture and manifest helpers in `dst_collect_test.go`
- Observed result: Replayed by `TestDSTCollection` (all four subtests `PASS`; original and replay executions).
- Observed exclusions: scope `protected-item-worktree`; faults listed above only; no other fault is injected.
- Resolved actions (3): `collector:collect()@1 , loop:replan()@1 , loop:stage()@1`

### collection-pending-manual

- Group: Collection; source: `tools/tillr-drain/drain/dst_collect_test.go` at `31a442cb`; adapter `collectionAdapter`, checker `checkCollection`
- Scenario `collection`, scope `protected-item-worktree`, schema 1, fixture version 1
- Inputs: pending-manual, item-a, item-b
- Actors: loop, collector; faults: pending-manual
- Checks: collection.order, collection.protection, collection.pending, collection.progress
- Goals: item-a -> landed; max steps 7; recovery rounds 8
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); collection fixture and manifest helpers in `dst_collect_test.go`
- Observed result: Replayed by `TestDSTCollection` (all four subtests `PASS`; original and replay executions).
- Observed exclusions: scope `protected-item-worktree`; faults listed above only; no other fault is injected.
- Resolved actions (7): `loop:settle()@1 , loop:gate()@1 , loop:consume-gate()@1 , collector:collect()@1 , loop:land()@1 , loop:consume-land()@1 , collector:collect-final()@1`

### collection-pending-periodic

- Group: Collection; source: `tools/tillr-drain/drain/dst_collect_test.go` at `31a442cb`; adapter `collectionAdapter`, checker `checkCollection`
- Scenario `collection`, scope `protected-item-worktree`, schema 1, fixture version 1
- Inputs: pending-periodic, item-a, item-b
- Actors: loop, collector; faults: pending-periodic
- Checks: collection.order, collection.protection, collection.pending, collection.progress
- Goals: item-a -> landed; max steps 7; recovery rounds 8
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); collection fixture and manifest helpers in `dst_collect_test.go`
- Observed result: Replayed by `TestDSTCollection` (all four subtests `PASS`; original and replay executions).
- Observed exclusions: scope `protected-item-worktree`; faults listed above only; no other fault is injected.
- Resolved actions (7): `loop:settle()@1 , loop:gate()@1 , loop:consume-gate()@1 , collector:collect()@1 , loop:land()@1 , loop:consume-land()@1 , collector:collect-final()@1`

### owner-left-undone

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: left-undone
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (3): `owner:hold()@1 , owner:take-completion()@2 , owner:probe()@3`

### owner-rewrite

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: rewrite
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (3): `owner:hold()@1 , owner:take-completion()@2 , owner:probe()@3`

### owner-handoff

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: handoff
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (3): `owner:hold()@1 , owner:finish-handoff()@2 , owner:probe()@3`

### owner-no-workflow

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: no-workflow
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (3): `owner:hold()@1 , owner:probe-direct()@2 , owner:probe()@3`

### owner-after-plan

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: after-plan
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (2): `owner:stale-plan()@1 , owner:probe()@2`

### owner-stale-claim

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: stale-claim
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (2): `owner:snapshot-plan()@1 , owner:probe()@2`

### owner-snapshot-handoff

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: snapshot-handoff
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> blocked; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (2): `owner:snapshot-plan()@1 , owner:probe()@2`

### owner-unblocked-left-undone

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: unblocked-left-undone
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> in-queue; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (4): `owner:hold()@1 , owner:answer()@2 , owner:take-completion()@3 , owner:probe()@4`

### owner-unblocked-rewrite

- Group: Owner; source: `tools/tillr-drain/drain/dst_owner_test.go` at `31a442cb`; adapter `ownerAdapter`, checker `checkOwner`
- Scenario `owner-review-claim`, scope `drain-owner`, schema 1, fixture version 1
- Inputs: unblocked-rewrite
- Actors: owner; faults: none
- Checks: owner.hold, owner.review, owner.judge, owner.claim, owner.answer
- Goals: item-a -> in-queue; max steps 4; recovery rounds 4
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); owner fixture and manifest helpers in `dst_owner_test.go`
- Observed result: Replayed by `TestDSTOwner` (all nine subtests `PASS`; original and replay executions).
- Observed exclusions: scope `drain-owner`; faults listed above only; no other fault is injected.
- Resolved actions (4): `owner:hold()@1 , owner:answer()@2 , owner:take-completion()@3 , owner:probe()@4`

### delivery-scan-before-wake

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: scan-before-wake, item-a, lane-1
- Actors: loop, examiner, successor; faults: scan-before-wake
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 3; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (3): `loop:commit()@1 , loop:scan()@1 , loop:wake()@1`

### delivery-wake-before-scan

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: wake-before-scan, item-a, lane-1
- Actors: loop, examiner, successor; faults: wake-before-scan
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 3; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (3): `loop:commit()@1 , loop:wake()@1 , loop:scan()@1`

### delivery-fallback

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: fallback, item-a, lane-1
- Actors: loop, examiner, successor; faults: fallback
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 3; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (3): `loop:register()@1 , loop:advance()@1 , loop:tick()@1`

### delivery-duplicate-resume

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: duplicate-resume, item-a, lane-1
- Actors: loop, examiner, successor; faults: duplicate-resume
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 5; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (5): `loop:dispatch(resume)@1 , loop:examine-first()@1 , loop:advance()@1 , loop:resume()@1 , loop:redeliver-immediate()@1`

### delivery-stale-resume

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: stale-resume, item-a, lane-1
- Actors: loop, examiner, successor; faults: stale-resume
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 6; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (6): `loop:dispatch(resume)@1 , loop:examine-first()@1 , loop:advance()@1 , loop:resume()@1 , loop:settle()@1 , loop:redeliver-late()@1`

### delivery-same-run-successor

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: same-run-successor, item-a, lane-1
- Actors: loop, examiner, successor; faults: same-run-successor
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 5; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (5): `examiner:claim()@1 , examiner:release()@1 , successor:reclaim()@1 , examiner:stale-release()@1 , successor:successor-release()@1`

### delivery-other-run-successor

- Group: Delivery; source: `tools/tillr-drain/drain/dst_delivery_test.go` at `31a442cb`; adapter `deliveryAdapter`, checker `checkDelivery`
- Scenario `delivery`, scope `controlled-commit-and-release`, schema 1, fixture version 1
- Inputs: other-run-successor, item-a, lane-1
- Actors: loop, examiner, successor; faults: other-run-successor
- Checks: delivery.commit, delivery.hint, delivery.fallback, delivery.resume, delivery.ownership, delivery.progress
- Goals: item-a -> in-queue; max steps 5; recovery rounds 1
- Dependencies: shared driver `internal/dst` (`ResolveCase`, `Replay`); delivery fixture and manifest helpers in `dst_delivery_test.go`
- Observed result: Replayed by `TestDSTDelivery` (all seven subtests `PASS`).
- Observed exclusions: scope `controlled-commit-and-release`; faults listed above only; no other fault is injected.
- Resolved actions (5): `examiner:claim()@1 , examiner:release()@1 , examiner:install-successor()@1 , examiner:stale-release()@1 , examiner:competing-claim()@1`

### hook-move-restart

- Group: Hook; source: `tools/tillr-drain/drain/dst_hook_test.go` at `31a442cb`; executed by `replayHookMove` through `executeHookMove`
- Scenario `hook`, scope `controlled-non-git`, schema 1, fixture version 1
- Inputs: confirmed-answer, finding, lane-1; actors: loop; faults: none
- Dependencies: shared driver `internal/dst`; controlled non-git hook fixture with answer `hookMoveAnswer`
- Observed result: `TestHookCompletionRestartAfterMove` `PASS`; `TestHookCompletionReplayControls` `PASS`.
- Observed exclusions: non-git scope; no fault injected; `TestDSTReplayHook` skipped (env-gated).
- Resolved actions (2): `loop:run-to-move()@0 , loop:restart()@1`

## Fuzz seed cases

Each seed resolves to a case through the schedule generator. The rows list the complete resolved sequence and the replay outcome from the seed run above.

### seed 0000

- Scenario `receipt`, case ID `619280829eb6bb6228925bf16f962c2b708f99c32487e7aa129e10abb476862b`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `0000`)
- Replay outcome: `pass` over 11 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `receipt`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (11): `loop:dispatch(ordinary)@0 , loop:settle()@0 , loop:gate()@0 , loop:consume-gate()@0 , publisher:publish-exit()@0 , replacement:replace()@1 , replacement:reap()@2 , replacement:reconcile-pending()@3 , replacement:scan-land()@4 , replacement:consume-land()@5 , replacement:reconcile-final()@6`

### seed 0100

- Scenario `receipt`, case ID `cb9b35043981a3e8daf9ceb0c3750ac1cd6fa083dcde0d17174448dd85a4d9e1`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `0100`)
- Replay outcome: `pass` over 14 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `receipt`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (14): `loop:dispatch(resume)@0 , loop:examine-first()@0 , loop:advance(1s)@0 , loop:resume()@0 , loop:settle()@0 , loop:gate()@0 , loop:consume-gate()@0 , publisher:publish-exit()@0 , replacement:replace()@1 , replacement:reap()@2 , replacement:reconcile-pending()@3 , replacement:scan-land()@4 , replacement:consume-land()@5 , replacement:reconcile-final()@6`

### seed 020001

- Scenario `collection`, case ID `9412224d73b2eb639e9f6032039efff8d10abb4bfed0e2323a1afa795426962c`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `020001`)
- Replay outcome: `pass` over 1 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `collection`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (1): `collector:collect()@1`

### seed 020100

- Scenario `collection`, case ID `751d4accbb3c5bc9d3092c87e9c2067cdae544e1a92ec48ac5ef17b318a72a5d`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `020100`)
- Replay outcome: `pass` over 3 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `collection`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (3): `collector:collect()@1 , loop:replan()@1 , loop:stage()@1`

### seed 030001

- Scenario `owner-review-claim`, case ID `beb9e972d9ac6493af8d8f2d4bb7819adfc2ba3629aba8e16cfe34e3a83497fc`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `030001`)
- Replay outcome: `pass` over 3 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `owner-review-claim`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (3): `owner:hold()@1 , owner:take-completion()@2 , owner:probe()@3`

### seed 030100

- Scenario `owner-review-claim`, case ID `ebabd9edda1a95ce2a6e8da780ebb6b6faf1e2b000cd9b74c7c9050f9e27ff29`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `030100`)
- Replay outcome: `pass` over 3 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `owner-review-claim`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (3): `owner:hold()@1 , owner:take-completion()@2 , owner:probe()@3`

### seed 040001

- Scenario `delivery`, case ID `eb6f62d7b906d603a727f32cc5c1815881e879b267b43e3b49c80594f23b68d0`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `040001`)
- Replay outcome: `pass` over 3 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `delivery`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (3): `loop:commit()@1 , loop:scan()@1 , loop:wake()@1`

### seed 04010001

- Scenario `delivery`, case ID `6b890b93f0e06ae9798fa2bf94ae0b4f5c668a3434643d79e924f883136b0304`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `04010001`)
- Replay outcome: `pass` over 3 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `delivery`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (3): `loop:commit()@1 , loop:wake()@1 , loop:scan()@1`

### seed 050100

- Scenario `delivery`, case ID `fc7e0f94daba431d7aa596e9122893da5606c076d3de2c6901ef155514552418`, schema 1, fixture version 1 (generated by `dst.ScheduleGeneratorVersion`, input hex `050100`)
- Replay outcome: `pass` over 5 turns; the sequence is the same as the fixed case named in its replay group where one matches exactly
- Dependencies: shared driver `internal/dst` (`ReplayAgainst`); scenario adapter for `delivery`
- Observed exclusions: faults only those the fixture allows; no workflow.
- Resolved actions (5): `examiner:claim()@1 , examiner:release()@1 , examiner:install-successor()@1 , examiner:stale-release()@1 , examiner:competing-claim()@1`

