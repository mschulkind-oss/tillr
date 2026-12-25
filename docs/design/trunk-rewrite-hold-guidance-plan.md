---
title: "Add safe recovery guidance to trunk rewrite holds - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - trunk-rewrite-hold-guidance.md
summary: "Two build tasks. trhg1 adds holdrules.RecoveryFor, the target-aware mover and phrase, and the guidance in tillr drain why. trhg2 shows the same guidance in tillr-view waiting, GET /api/v1/waiting and GET /api/v1/why. No hold, ancestry or acceptance check changes."
---

# Implementation plan: add safe recovery guidance to trunk rewrite holds

**Design:** [`trunk-rewrite-hold-guidance.md`](./trunk-rewrite-hold-guidance.md)
**Tree surveyed at:** `0842e864` (2026-12-25)

## Ground truth

- **Rule table:** [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) holds the `trunk-rewritten` row. `For` and `BaseReason` share the lookup `resolve`. `For` already replaces the mover for `staging-failed: <lane>`.
- **Contract files:** `TestContractHoldRulesRecord` in [`contract_test.go`](../../tools/tillr-drain/contract_test.go) builds [`hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) by calling `For` on each bare reason, so the file will carry the neutral mover. [`readers/holdrules.txt`](../../tools/tillr-drain/contract/readers/holdrules.txt) lists the symbols other programs may use.
- **Recorded form:** `TrunkHistory.Reason` in [`trunk_history.go`](../../tools/tillr-drain/fixer/trunk_history.go) writes `trunk-rewritten: <lost> -> <observed>`. An unmatched rewrite adds ` (no match on the trunk for …)`.
- **Bare form:** `landCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) records these two item-fault details:
  - fork: `step land refused trunk-rewritten on <branch> (observed <sha>)`
  - trunk with no lost tip: `step land refused trunk-rewritten while trunk history reports no lost tip (observed <sha>)`
- **`tillr drain why`:** `whyPresentation` falls through to `holdrules.For(d.Reason)`, so it picks up the target-aware mover. For an item fault, `Reason` stays bare and the detail is added to `Why`. `WhyRow` is declared in [`internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go). The output code is `whyFace` in [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), with separate branches for one item and for the whole queue.
- **`tillr-view waiting`:** the live mode decodes planner rows into `waitingRow` in `plannerWhyAt` ([`why.go`](../../tools/tillr-view/why.go)). `--history` and `GET /api/v1/waiting` build rows in `assembleWaitingRows` ([`waiting.go`](../../tools/tillr-view/waiting.go)), where an item fault's `Why` is `<reason>: <detail>`.
- **`GET /api/v1/why`:** a recorded pass builds rows in `whyPassRecordedRow` ([`why_pass.go`](../../tools/tillr-view/why_pass.go)). The planner fallback re-encodes the planner's own rows and keeps fields it does not know. `whyPassRow` embeds `waitingRow`.

## Map and traps

- **One parser for both decisions.** `For` and `RecoveryFor` must call the same unexported function to decide whether the reason records a trunk rewrite. Two copies could show a trunk mover above a neutral block.
- **Neutral is the default.** Put the neutral mover and phrase in the `Rules` row and the trunk wording in `For`. In `tillr-view`, `lanes.go` looks up a fault's bare reason and `lane_conditions.go` reads `Rules` directly.
- **Require single-word tips.** The fault detail is free text. Accept the pair only when both sides of ` -> ` are one word, after the no-match ending is removed.
- **Non-hexadecimal tips exist in tests.** `TestWhyNamesAnUnmatchedTrunkRewrite` uses `lost-tip -> new-tip`. That is still a recorded trunk rewrite, shown with `<recorded-lost-tip>`.
- **No command in the mover.** `whyUnblockCommand` publishes one that has no `<` or `>`.
- **Set `recovery` last.** In `drain/why.go`, set it beside `row.UnblockCommand`, before `markWhyRowBehindCutoff`. In `assembleWaitingRows`, set it when the row is appended, after every override, and only while the row still shows the rewrite hold.
- **Decode JSON in tests.** Go escapes `<` and `>` in some of these encoders, so a plain string match on `<repo>` can fail.
- **`holdrules` stays a leaf package.** It must not import the store, the settings or `drain`.
- **The mover change reaches both programs.** Search both modules for the old mover and phrase, and update the assertion in [`waiting_rewrite_test.go`](../../tools/tillr-view/waiting_rewrite_test.go) in `trhg1`, so the tree is green between tasks.
- **Regenerate the contract file** with `TILLR_CONTRACT_UPDATE=1 go -C tools/tillr-drain test . -run TestContractHoldRulesRecord`. Do not edit it by hand.
- **Pack mirror:** run `just format` and `just pack-sync` before committing, and commit the mirror in the same commit.

## Tasks

### Task trhg1: Explain recovery routes and blocked workflow steps in `tillr drain why`

Implement [`D-TRHG1`](./trunk-rewrite-hold-guidance.md#D-TRHG1) to [`D-TRHG7`](./trunk-rewrite-hold-guidance.md#D-TRHG7) in `tools/tillr-drain`:

1. Add `Recovery`, `RecoveryRoute`, `RecoveryFor` and `Lines()` to `holdrules`, with the text in [Section 2](./trunk-rewrite-hold-guidance.md#2-what-the-guidance-says).
2. Change the `trunk-rewritten` row and `For` as [Section 2.4](./trunk-rewrite-hold-guidance.md#24-the-short-texts-agree-with-the-block) says.
3. Add `recovery` to `WhyRow`, and print each distinct block once in both branches of `whyFace`.
4. Update `hold-rules.json`, `readers/holdrules.txt`, the mover assertions in both modules, the rewrite section of the [`tillr-drain` README](../../tools/tillr-drain/README.md) and the [trunk history rewrite reference](../reference/tillr-trunk-history-rewrite.md).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./holdrules ./drain . -run 'Test.*(Rewrite|Recovery|HoldRule|Contract|Architecture)' && go -C tools/tillr-view test . -run 'TestWaitingRewrite' && just pack-sync-test`
- **Criteria:**
  - **c1:** Tests in `tools/tillr-drain/holdrules` show that `RecoveryFor` returns target `trunk`, the full effect text and three routes with the lost tip in both commands for `trunk-rewritten: <lost> -> <observed>`, with and without the no-match ending; uses `<recorded-lost-tip>` when the lost tip is not hexadecimal; and returns nil for other reasons.
  - **c2:** A test in `tools/tillr-drain/holdrules` checks the bare reason and both recorded fault details. In each case the mover and phrase from `For`, and the JSON and `Lines()` from `RecoveryFor`, are the neutral texts, with no routes, no advice to restore or replace the trunk's history, and neither `accept-rewrite` nor `rewrite-history`.
  - **c3:** A test in `tools/tillr-drain` checks that every flag in the guidance exists on `accept-rewrite`, `rewrite-history` or `clear-fault`, whichever the command names.
  - **c4:** `TestWhyNamesAnActiveTrunkRewrite` and `TestWhyNamesAnUnmatchedTrunkRewrite` assert that human output prints the block once for several held items, that each held JSON row has `recovery` and no `unblock_command`, and that other rows have no `recovery`.
  - **c5:** A test in `tools/tillr-drain/drain/why_rewrite_test.go` records a fork landing refusal as an item fault and asserts that the row's mover and `recovery`, in human and JSON output, are neutral and name no trunk recovery command.
  - **c6:** A test in `tools/tillr-drain/drain/why_rewrite_test.go` holds an item whose first workflow step completed and whose next step is ready, and asserts that human and JSON output both say the hold stops the next step of started items.
  - **c7:** No code that records, overlays, clears, absorbs or accepts a rewrite changes, and the contract files, both documents and the pack mirror match the new text.

### Task trhg2: Show trunk rewrite recovery guidance in `tillr-view`

Implement the `tillr-view` rows of [Section 3.2](./trunk-rewrite-hold-guidance.md#32-human-and-json-output):

1. Add `recovery` to `waitingRow`. Fill it in `assembleWaitingRows` and `whyPassRecordedRow`, and keep the planner's value in the live mode and the planner fallback.
2. In `printWaitingWithQuiet`, print each distinct block once after the main table.
3. Add the `holdrules` symbols used to [`contract/expects`](../../tools/tillr-view/contract/expects).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `trhg1`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Test.*(Waiting|WhyPass|Contract)' && just pack-sync-test`
- **Criteria:**
  - **c1:** `TestWaitingRewriteShowsBothTipsAndRestorationMover` asserts that a recorded trunk rewrite in `GET /api/v1/waiting` carries `recovery` with target `trunk` and the lost tip in both commands, and that other rows, including one replaced by an active run, carry none.
  - **c2:** A test records a fork landing refusal as an item fault and asserts that its `GET /api/v1/waiting` row has the neutral phrase and `recovery`, with no trunk recovery command.
  - **c3:** Tests cover `tillr-view waiting` human output in live and `--history` modes, with the block printed once after the table for several held items.
  - **c4:** Tests cover `GET /api/v1/why` from a recorded pass and from the planner fallback, with `recovery` on rewrite rows only.
  - **c5:** Existing table limits, row fields and summary counts are unchanged, and the contract and pack mirror checks pass.
