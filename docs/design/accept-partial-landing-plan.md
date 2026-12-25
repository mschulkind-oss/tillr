---
title: "Judge-accepted incremental landing (ACCEPT-PARTIAL, D-JL42) - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
tags:
  - plan
  - tillr
  - tillr-item
  - tillr-drain
  - judge
planning-actions: none
depends-on:
  - accept-partial-landing.md
summary: "Two build tasks delivering D-JL42 ACCEPT-PARTIAL incremental landing: ap1 adds the request_partial_followups schema, CheckJudge/RecordJudge intake and transactional single-follow-up filing with unit tests in tools/tillr-item; ap2 wires drain gate/landing routing, form rejections, and judge brief updates with end-to-end tests in tools/tillr-drain and pack-sync."
next: "Build ap1 first, then ap2."
vantage:
  status-chip: true
---

# Implementation plan: judge-accepted incremental landing (`ACCEPT-PARTIAL`, `D-JL42`)

**Design:** [`accept-partial-landing.md`](./accept-partial-landing.md)
**Governing reference:** [`tillr-judge-and-lifecycle.md` Section 2.3](../reference/tillr-judge-and-lifecycle.md#23-accepting-part-of-a-candidate-accept-partial-d-jl42) ([`D-JL42`](../reference/tillr-judge-and-lifecycle.md#D-JL42))
**Tree surveyed at:** `d4b9e454` (2026-12-25)

**Precedence:** the design and `D-JL42` win on behavior, the tree wins on fact, and this plan is advice. Every decision is settled with zero open questions. Up-front plan-seat sizing before attempt 1 (`c7` of the original request) was deferred to its own `sizing` follow-up and is out of scope for both tasks below.

## Map

| Path | Change | Task |
| :--- | :--- | :--- |
| [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) | Register DDL `"request-partial-followups"` table and index | `ap1` |
| [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) (plus optional helper file `accept_partial.go` in `tools/tillr-item/item/`) | `OutcomeAcceptPartial`, `PartialRemaining`, `JudgeOutput.Remaining`, `JudgeOptions.CandidateChanged`, `CheckJudge` Conditions 1–5, transactional `RecordJudge` replay and follow-up filing | `ap1` |
| `tools/tillr-item/item/judge_test.go` | New: unit tests for acceptance, all refusal rules (including regression refusal), follow-up filing, collision safety, and replay/mismatch idempotency | `ap1` |
| [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) | `JudgeOptions.CandidateChanged`, `accept-partial` routing to gate, twelve `accept-partial-*` rules in `isJudgeFormRejection`, `stageJudge` brief instructions | `ap2` |
| [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) | Allow `item.OutcomeAcceptPartial` alongside `"pass"` in `checkJudgeForLanding` | `ap2` |
| `tools/tillr-drain/drain/accept_partial_test.go` | New: end-to-end drain tests for `accept-partial` landing + single build-seat follow-up and regression refusal | `ap2` |
| [`yolo-packs/tillr/`](../../yolo-packs/tillr/) | Pack mirror updated by `just pack-sync` only | `ap1`, `ap2` |

## Reuse

- **Request helpers (`tools/tillr-item/item/request.go`, `edit.go`, `checklist.go`, `shared_paths.go`, `amendment.go`):** Reuse `normalizeRequest`, `IdeaHash`, `requestInputHash`, `uniqueRequestID` (`516004f5`), `insertRequest`, `ensureRequestWordsNonUnique`, `RequestWords`, `RequestFiler`, `readChecklistCriterionIDs`, `decodeSharedPaths`, and `AmendActionMove`.
- **Verdict and shim-bypass helpers (`tools/tillr-item/item/verdict.go`, `shim_bypass.go`):** Reuse `normalizeFindingLocator` and `checkShimBypassReview`.
- **Changed-path detection (`tools/tillr-drain/drain/gatespans_bridge.go`):** Reuse `candidateChangedPaths(ctx, c)` for `opts.CandidateChanged` in `judgeCandidate`.

## Traps

- **Reject digest-evaluated candidates in Condition 4:** Require `!hasDigest && (len(o.ChangedPaths) > 0 || o.CandidateChanged)` and return `"accept-partial-no-change"` whenever `hasDigest` is true (`o.EvaluatedDigest != ""`), even if `ChangedPaths` or `CandidateChanged` is populated.
- **Validate every finding on `not-done` entries strictly:** Because `CheckJudge` skips `envelopeOf` / `decodeVerdict` on `not-done` entries when `output.Outcome == OutcomeAcceptPartial`, Condition 2 must still validate every `VerdictFinding` on `not-done` entries (only kind `"gap"`, non-empty single-line `Case`, and non-empty `Paths` normalized through `normalizeFindingLocator`), rejecting `"regression"` or `"unasked-change"` with `"accept-partial-regression"` and rejecting omitted, empty (`findings: []`), or malformed `not-done` findings with `"accept-partial-remaining"`.
- **Classify every replay mismatch as `"accept-partial-replay-mismatch"`:** In `RecordJudge`, check `request_partial_followups` for `(o.ItemID, o.Landed)` **before** calling `CheckJudge`. When a row exists, any decode failure (`judgeJSON` or strict `JudgeOutput` decoding), outcome mismatch, head/tree mismatch, or `sha256(raw) != raw_sha256` must return `Rejectionf("accept-partial-replay-mismatch", o.ItemID, ...)` rather than `"judge-output"` or an internal error.
- **Scan nullable `shared_paths` safely:** `items.shared_paths` can be SQL `NULL`; query `COALESCE(shared_paths, '')` before passing to `decodeSharedPaths`.
- **Preserve lane flags after `426751fe`:** `RequestFiling` now carries `Express bool`, `normalizeRequest` enforces `ValidateRequestLaneFlags(f.Express, f.Ordinary, f.Exclusive)`, and `insertRequest` writes `Express: f.Express` directly. In `buildPartialFollowupFiling`, set `Express: origExpress && !origExclusive`, `Exclusive: origExclusive`, and `Ordinary: !origExpress && !origExclusive`.
- **Allocate follow-up IDs without external `FileRequest` collisions:** Never call `FileRequest` inside `RecordJudge`. Use `uniqueRequestID(tx.Reader(), filing.Title, "accept-partial:"+o.ItemID+":"+o.Landed)` (falling back to `"item-request-" + keyHash[:10..64]` only if every width is taken) and insert directly via `insertRequest` with `BlockedBy: nil`.
- **Do not populate `JudgeOptions.ChangedPaths` in `judgeCandidate`:** Populate only `opts.CandidateChanged` for Git candidates so unrelated `pass` and `fail` intake stays unchanged (`c1`).
- **Both bound and legacy receipts hit `checkJudgeForLanding` (`b6e18770`):** `tools/tillr-drain/drain/judge_landing.go` now runs `item.CheckJudge` and checks `checked.Outcome != "pass"` for every receipt. Allow `item.OutcomeAcceptPartial` at that check; leave `internal/splitclosing/split_closing.go` requiring `"pass"`.
- **Respect `TestArchitecture` in `tools/tillr-drain`:** Edit only existing `judge.go` and `judge_landing.go` for production code (add no new non-test `.go` files under `tools/tillr-drain/drain/` and add no fields or mutexes to `struct Loop`). Put new drain tests in `tools/tillr-drain/drain/accept_partial_test.go`.
- **Pack mirror and formatting:** In each task, run `just format` (after `git add`), `just pack-sync`, and `just pack-sync-test`, committing the updated [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task ap1: Add `accept-partial` schema, intake, and transactional follow-up filing in `tools/tillr-item`

Implement Build steps 1 and 2 of [`accept-partial-landing.md`](./accept-partial-landing.md#build-steps) across [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) and [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) (with optional helper file `accept_partial.go` in `tools/tillr-item/item/`), plus comprehensive unit tests in a new `tools/tillr-item/item/judge_test.go`:

1. Register DDL `"request-partial-followups"` (`PRIMARY KEY (item_id, landed_sha)` and index on `followup_id`) in `schema.go`.
2. Export `OutcomeAcceptPartial = "accept-partial"`, `PartialRemaining`, `JudgeOutput.Remaining`, and `JudgeOptions.CandidateChanged`.
3. In `CheckJudge`, reject any top-level `"remaining"` key (case-insensitive, including `[]` and `null`) on non-`accept-partial` outcomes with `"judge-output"`, guard `output.Findings` per-element validation and `not-done` verdict envelope generation for `accept-partial`, and enforce all five `D-JL42` conditions in exact `1`–`5` order (including digest rejection, strict `not-done` finding validation, `"accept-partial-shim-bypass"` translation while keeping `"shim-bypass-review"` unchanged on `pass`, checklist-aware progress check, and pre-gate `normalizeRequest` dry-run through `buildPartialFollowupFiling`).
4. In `RecordJudge`, check `request_partial_followups` for `(o.ItemID, o.Landed)` before calling `CheckJudge` for idempotent replay (classifying any decode/outcome/head/tree/hash mismatch as `"accept-partial-replay-mismatch"`). On first landing, require non-empty `o.Landed` (`"accept-partial-landed-missing"`), write `done` verdicts only, insert one `build`-seat follow-up via `buildPartialFollowupFiling` + `normalizeRequest` + `ensureRequestWordsNonUnique` + `uniqueRequestID` + `insertRequest` (`BlockedBy: nil`, `COALESCE(shared_paths, '')`, preserved lane flags), record `(item_id, landed_sha, followup_id, raw_sha256, created_at)` in `request_partial_followups`, insert `AmendActionMove` rows in `request_criterion_replacements`, and delete moved `not-done` criteria from `item_criteria` so `SetState(..., "landed", ...)` succeeds.
5. Add unit tests in `tools/tillr-item/item/judge_test.go` covering acceptance, every `accept-partial-*` refusal rule (including `"regression"` findings, digest candidates, malformed `not-done` findings, `"accept-partial-shim-bypass"` vs ordinary `"shim-bypass-review"`, oversized follow-up words, `> MaxRequestFilerCriteria` moved criteria, and top-level `remaining` on `pass`/`fail`), nullable `shared_paths`, collision-free follow-up creation when an unrelated open or closed request shares words or dedup key, and idempotent replay plus `"accept-partial-replay-mismatch"`.
6. Run `just format`, `just pack-sync`, and `just pack-sync-test`.

- **Seat:** `tricky`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -timeout 60s ./item -run 'Test.*AcceptPartial|Test.*Judge' && just pack-sync-test`
- **Criteria:**
  - **c1:** `tools/tillr-item/schema/schema.go` registers `request_partial_followups` with `PRIMARY KEY (item_id, landed_sha)` and index `request_partial_followups_followup`.
  - **c2:** `CheckJudge` accepts valid `accept-partial` judge files on filed build-seat Git requests and enforces `D-JL42` Conditions 1–5 in order, refusing `"regression"` / `"unasked-change"` findings (`"accept-partial-regression"`), digest candidates (`"accept-partial-no-change"`), malformed/missing `not-done` findings (`"accept-partial-remaining"`), unacknowledged shim bypasses (`"accept-partial-shim-bypass"` while leaving `pass` on `"shim-bypass-review"`), unfileable follow-ups (`"accept-partial-remaining"`), and any top-level `remaining` key on `pass`/`fail` (`"judge-output"`).
  - **c3:** `RecordJudge` handles `(item_id, landed_sha)` replay before `CheckJudge` (returning `"accept-partial-replay-mismatch"` on any payload/head/tree/outcome/decode mismatch), and on first landing records `done` verdicts, files exactly one `build`-seat follow-up directly via `insertRequest` (`BlockedBy: nil`, words = original saved words + `\n\nWe landed <sha>; finish these remaining items.\n` + formatted remaining list, handling `NULL` `shared_paths` and preserving lane flags), records `AmendActionMove` rows, and deletes moved `not-done` rows from `item_criteria` so `SetState(..., "landed", ...)` succeeds.
  - **c4:** Unit tests in `tools/tillr-item/item/judge_test.go` prove every rule and transactional path above, and `just format`, `just pack-sync`, and `just pack-sync-test` pass with the mirror committed.

### Task ap2: Wire `accept-partial` routing, form-rejection resume, and judge brief in `tools/tillr-drain`

Implement Build step 3 and drain tests in Build step 4 of [`accept-partial-landing.md`](./accept-partial-landing.md#build-steps) across [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), and a new `tools/tillr-drain/drain/accept_partial_test.go`:

1. In `judgeCandidate` (`judge.go`), set `opts.CandidateChanged = len(candidateChangedPaths(ctx, c)) > 0` for Git candidates (`!l.nonLanding && c.BaseSHA != "" && c.HeadSHA != ""`) without modifying `opts.ChangedPaths`, and route `checked.Outcome == "pass" || checked.Outcome == item.OutcomeAcceptPartial` to the gate instead of `settleJudgeFailure`.
2. In `checkJudgeForLanding` (`judge_landing.go`), allow `checked.Outcome == "pass" || checked.Outcome == item.OutcomeAcceptPartial`.
3. In `isJudgeFormRejection` (`judge.go`), allowlist only the twelve `accept-partial-*` intake refusal rules (including `"accept-partial-shim-bypass"`), leaving `"shim-bypass-review"` excluded and preserving `seenErrors`, missing-`judgeSession`, and `laneTipMismatch` guards.
4. In `stageJudge` (`judge.go`), document `outcome: "accept-partial"`, required `"examined": {"whole": true}`, and top-level `remaining` (`criterion_id`, single-line `case`, `paths`) in the judge brief.
5. Add `tools/tillr-drain/drain/accept_partial_test.go` testing an end-to-end `accept-partial` receipt flowing through `judgeCandidate`, `checkJudgeForLanding`, and `recordLandedJudge` to `StateLanded` with exactly one `build`-seat follow-up filed (carrying `We landed <sha>; finish these remaining items.` and the remaining list, with no design-seat conflict) and refusal of an `accept-partial` judge file carrying a `"regression"` finding.
6. Run targeted drain tests, `TestArchitecture`, `just format`, `just pack-sync`, and `just pack-sync-test`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ap1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'Test.*AcceptPartial|TestJudgeBrief' && just pack-sync-test`
- **Criteria:**
  - **c1:** `judgeCandidate` populates `opts.CandidateChanged` for Git candidates without altering `opts.ChangedPaths`, routes `item.OutcomeAcceptPartial` to the gate, and `checkJudgeForLanding` allows `item.OutcomeAcceptPartial` alongside `"pass"`.
  - **c2:** `isJudgeFormRejection` allowlists only the twelve `accept-partial-*` intake refusal rules without altering `"shim-bypass-review"` on ordinary `pass`, and `stageJudge` documents `accept-partial`, `"examined": {"whole": true}`, and `remaining` in the judge brief.
  - **c3:** `tools/tillr-drain/drain/accept_partial_test.go` proves end-to-end `accept-partial` landing to `StateLanded` with exactly one `build`-seat follow-up (containing the original words, `We landed <sha>; finish these remaining items.`, and the remaining list, with no design-seat bounce) and proves refusal of an `accept-partial` judge file carrying a `"regression"` finding.
  - **c4:** `TestArchitecture`, targeted drain tests, `just format`, `just pack-sync`, and `just pack-sync-test` pass with the mirror committed.
