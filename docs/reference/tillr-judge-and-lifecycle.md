---
title: "The Item Judge and Lifecycle in Tillr"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 5ba4dd1f1b385c8d7959fbd3e4c49ad29d9e0b9d
covers:
  - tools/tillr-item/item/judge.go
  - tools/tillr-item/item/claim.go
  - tools/tillr-item/item/state.go
  - tools/tillr-item/schema/migrations.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/workflow_order.go
  - tools/tillr-drain/drain/obstacle_route.go
  - tools/tillr-drain/drain/returned.go
  - tools/tillr-drain/drain/retries.go
  - tools/tillr-drain/drain/retry_candidate.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/start_coordinator.go
  - tools/tillr-drain/drain/start_stage.go
  - tools/tillr-drain/drain/conflict_restart.go
  - tools/tillr-drain/drain/verify_return.go
  - tools/tillr-drain/drain/item_fault.go
  - tools/tillr-drain/drain/infrastructure_hold.go
  - tools/tillr-drain/drain/parallel.go
  - tools/tillr-drain/internal/lanepool/lane_base.go
  - tools/tillr-drain/internal/triage/obstacle.go
  - tools/tillr-drain/internal/triage/obstacle_route.go
  - tools/tillr-drain/internal/triage/answered_obstacle.go
  - tools/tillr-drain/internal/boundary/delivery.go
  - tools/tillr-drain/internal/policy/failover.go
  - tools/tillr-drain/internal/policy/seat_escalation.go
  - tools/tillr-drain/internal/joinmerge/replay.go
  - tools/tillr-run/run/exec.go
  - tools/tillr-run/run/settled.go
  - tools/tillr-run/extract/dialects.go
  - tools/tillr-run/backends/pi/obstacle.ts
  - tools/tillr-run/backends/pi/keep-going.ts
  - tools/tillr-run/claude/landing.go
  - tools/tillr-loop/loop/loop.go
  - tools/tillr-view/serveread.go
tags:
  - tillr
  - judge
  - verdict
  - lifecycle
  - state-machine
  - drain
  - reference
summary: "How tillr enforces verdict authority, what an item's six stored states and derived holds mean, and what each worker, design, evaluator, and infrastructure run ending does to its item. A judge is a step of the workflow with no grant, and a failed run is never moved to another model automatically."
vantage:
  status-chip: true
---

# The Item Judge and Lifecycle in Tillr

**Status:** Verified 2026-12-03 against `5ba4dd1f1b385c8d7959fbd3e4c49ad29d9e0b9d`. A row in the [Decision Ledger](#decision-ledger) dated "owner" is an owner ruling; every other row is the designer's decision (or an open-question gate settlement), which the owner may overturn.

> **In short.** A criterion is retired only by an actor with authority over its class, and an item's stored state says what its owner wants done with it, never what a run is doing. Everything a run does short of landing is evidence returned to whoever can act on it: it neither retires a criterion nor spends a retry budget.

**Why it matters.** Without these rules a gate pass retires a decision only the owner can make, and a failed attempt freezes criteria nobody has judged.

**The shape.** One verdict intake shared by every judge; a claim class stored on each criterion and checked against the actor; six stored item states with `working` derived from live runs; and, for every way a run can end, one named mover.

**What is absent by design.** There is no `autoqa` actor kind, no stored `in-progress` state, no clone of a held item under a new id, no `tillr drain rework` command, no retry count, and no automatic move to another backend.

**Start at [Section 4](#4-a-failed-attempt-is-never-a-verdict-and-never-a-count)**, which specifies what each ending of a run does.

**Reads with:** [tillr-item-graphs.md](./tillr-item-graphs.md) (the graph and evaluator contract this judges inside), [the item-states reference](./tillr-item-states.md) (the seven displayed states), [the graph design](../design/tillr-graph-is-the-path.md#33-endings) (the closed set of next actors an objection may name), [criterion-repair.md](./criterion-repair.md) (repairing a criterion a verdict has frozen), [tillr-failure-diagnosis.md](../design/tillr-failure-diagnosis.md) (unbuilt failure fingerprinting and diagnosis tickets sequenced after landing velocity), and [tillr-autoqa.md](../design/tillr-autoqa.md) (the external client of [Section 5](#5-core-boundary-for-external-autoqa-d-jl7)).

**Terms.** [The vocabulary](../design/tillr-vocabulary.md) defines item, criterion, fence, gate, candidate, judge, seat, backend, objection, and mover. This document also uses:

- **Lane**: a pool slot holding one worktree and one run.
- **Hold**: a wait together with the mover that ends it. A hold is derived from the store's records on every planner pass and is never a stored state.
- **Worker**: the run that builds an item's change.
- **Design seat**: the role that answers a question about an item's definition by editing the item's block or its design document. A **design run** is one agent run in that seat. It never builds the item.
- **Objection**: the ending by which a run says it should not continue and names who acts next.
- **Operator**: whoever runs tillr's commands at a shell. It is not a seat, and not an actor a run's report can name.
- **Trunk fixer**: an item the drain files to repair a check that is red on the trunk.

---

## 1. Core Guarantees

| Guarantee | Mechanism | Where |
| :--- | :--- | :--- |
| **A gate pass never retires an owner's decision.** | Each criterion stores its claim class and the store checks the actor against that class. | [Section 2.2](#22-when-generic-judging-survives---and-closing-the-mechanical-stamp-hole-d-jl2) |
| **A failed attempt never makes an item unrepairable.** | An unlanded attempt writes no verdict, and a held item is never cloned under a new id. | [Section 4.1](#41-attempt-outcomes-are-not-criterion-verdicts-d-jl5), [Section 4.2](#42-sending-a-failed-item-again-under-its-own-id-d-jl6-d-jl8) |
| **External clients pass the same authority checks as built-in actors.** | No client-specific actor kind exists; clients are identified in the verdict's `actor` field. | [Section 5](#5-core-boundary-for-external-autoqa-d-jl7) |

---

## 2. The Judge Runs Before the Gate, and Its Verdicts Are Recorded After the Landing

### 2.1 Topology Relative to Gate and Land (`D-JL1`)

Landing inside a graph is forbidden, and the gate and the lander run at most once, at the root graph's exit ([graph exit and evaluator routing](./tillr-item-graphs.md#graph-exit-and-evaluator-routing)). In a workflow with an `evaluator_slot`, the judge leaf sits after every writing leaf and any in-graph check leaf, and before the exit:

```
[write leaves] ──► [optional check leaf] ──► [evaluator_slot leaf, read-only]
                                                   │ writes eval.output
                    ┌──────────────────────────────┴───────────────┐
              outcome "fail"                                 outcome "pass"
        (no gate, no landing)                                       │
   • not-done  → item stays in-queue; findings return               ▼
   • blocked   → item moves to blocked on the named waiter    gate → lander
   • defective → verdict recorded, item closed                      │
                                                    done verdicts recorded,
                                                    item moves to landed
```

- **Before the gate**, so that a judge catches an unaddressed criterion or a false premise before the gate spends suite time and before the trunk moves.
- **Recorded after the landing**, so that an item never reads as complete before it lands. If the gate or the lander refuses after the judge passed, no verdict is written, the item stays `in-queue`, and the refusal returns to the worker ([Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10)). Each `done` verdict carries the judged candidate head and the landed trunk commit.

**The judge's file and its intake.** A lane never opens the store. The judge writes `eval.output` in its run's artifacts, and the drain checks it via `item.RecordJudge` ([`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go)) before recording anything:

| Field | Requirement |
| :--- | :--- |
| `evaluated_head`, `evaluated_tree` | Match the candidate's head and tree, or the item's base when the workflow ends without a commit. |
| `verdicts[]` | Exactly one entry per stored criterion, each with the criterion id, the hash of its stored text, a verdict in `done`, `not-done`, `blocked`, `defective`, the claim class, a reason, and evidence that is a locator (artifact, diff, commit), never prose alone. |
| `actor`, `judged_actor` | Never read from the file. The drain stamps the judge's and the writers' run identities from its own records and refuses a judge that shares a run or a session with a writer (`checkIndependence`). |
| Judging step | The selected workflow's judging step and its declared classes bound an agent's verdicts ([Section 6](#6-the-judge-is-a-step-in-the-flow)). A verdict citing a `grant_id` is refused (`grant-retired`). |
| Aggregation | `pass` only if every criterion is `done`. On `fail`: any `defective` records that verdict and closes the item; else any `blocked` moves the item to `blocked`; else the item stays `in-queue`. A third outcome, `accept-partial`, is designed but not built ([Section 2.3](#23-accepting-part-of-a-candidate-accept-partial-d-jl42)). |

### 2.2 When Generic Judging Survives - and Closing the Mechanical-Stamp Hole (`D-JL2`)

Exactly one of three routes judges an item:

1. **A workflow with an evaluator** (`planned-build@v1`, `build-judged@v1`, `design-draft@v1`): the evaluator leaf judges before the exit. No second judge runs after the landing.
2. **A workflow with no evaluator and only `verification-only` criteria** (`single-worker@v1`): a passing gate and landing retire the criteria mechanically (`actor_kind: "mechanical"`), at no judge spend.
3. **A standalone judge over the same intake**: an item that asks for one with `judge="agent"`, a commit made on the trunk outside the drain (`tillr item judge`), a premise check before any worker runs, or an audit of mechanically retired items.

**A mechanical actor cannot retire an `owner-only` or `direction` criterion.** Three rules hold that:

1. **The class is stored on the criterion.** It defaults to `verification-only` and is declared in the item's block with the attribute `claims`. It may harden toward `owner-only` and is never weakened by `tillr item apply` (`checkClaimMove` in [`tools/tillr-item/item/claim.go`](../../tools/tillr-item/item/claim.go); see also [criterion-repair.md](./criterion-repair.md)).
2. **The store checks the actor against the class.** A verdict claiming a different class than the stored one is refused (`claim-class-mismatch`); an actor without authority is refused (`claim-class-actor`):

   | Stored class | `mechanical` | `agent` | `human` |
   | :--- | :--- | :--- | :--- |
   | `verification-only` | Allowed, with a gate verdict and a commit receipt | Allowed, with independence and the judging step's class | Allowed |
   | `red-gate-triage` | Refused | Allowed only if the judging step names it | Allowed |
   | `direction` | Refused | Allowed only if the judging step names it | Allowed |
   | `owner-only` | Refused | Refused | Allowed (sole writer) |

3. **Untyped owner prose is refused, and an item that owes an owner's ruling is held.** `Apply` refuses a `verification-only` criterion whose text begins "Owner decision recorded" (`owner-criterion-untyped`). The planner holds an `in-queue` item with an unretired `owner-only` criterion as `owner-only-owed` ([Section 7](#hold-an-item-that-still-owes-an-owners-ruling)).

### 2.3 Accepting Part of a Candidate (`ACCEPT-PARTIAL`, `D-JL42`)

> **Designed, not built.** Nothing in this section is on the trunk yet. Today `item.RecordJudge` accepts only `pass` and `fail` as the judge file's `outcome`. The implementation design is [`accept-partial-landing.md`](../design/accept-partial-landing.md).

**The ruling.** The owner ruled on 2026-12-18, answering a design conflict on a filed request: *"Approved - amend D-JL1 in docs/reference/tillr-judge-and-lifecycle.md to define ACCEPT-PARTIAL incremental landing with verified partial progress and remaining-work follow-up filing."* The conditions, field names, refusal rule names, storage table, and drain routes below are the designer's decision (`D-JL42`), which the owner may overturn.

**What it amends in `D-JL1`.** The judge file gets a third `outcome`, `accept-partial` (`OutcomeAcceptPartial`), alongside `pass` and `fail`, and a top-level `remaining` list (`[]PartialRemaining` on `JudgeOutput`, JSON tag `remaining,omitempty`, each entry carrying `criterion_id`, `case`, and `paths`). Supplying any top-level `remaining` key (matched case-insensitively like Go's JSON decoder - whether non-empty, `[]`, or `null`) with any `outcome` other than `accept-partial` is refused immediately after decoding with `judge-output`, preserving live `CheckJudge`'s `DisallowUnknownFields` refusal rule and precedence for `pass` and `fail` unchanged. Up to the landing `accept-partial` routes like `pass`: the gate runs once on the candidate, the lander lands it once as the item's one squashed commit ([`OQ-IG1`](./tillr-item-graphs.md#why-its-this-way)), and no verdict is written before the landing. After the landing the item is finished like a pass. The work that remains is filed as a new item and is never built again under this item's id. So one item still makes one landing ([split design §10.3](../design/tillr-item-split.md#103-one-squash-per-item)). The "multiple judged landings out of one item" that the split design rejects still does not happen: the follow-up is a separate item with its own landing.

**When the intake accepts `accept-partial`.** Structural JSON and typed decode errors (such as unknown fields, duplicate keys, invalid finding kinds or locators in `VerdictFindings.UnmarshalJSON`, or non-null structurally invalid `examined` objects rejected by `VerdictExamined.UnmarshalJSON`) fail strict `JudgeOutput` decoding with `judge-output` as they do for `pass` and `fail`. Once decoded into `JudgeOutput`, `CheckJudge` and `RecordJudge` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) accept `outcome: "accept-partial"` (setting `JudgeResult.Outcome` to `"accept-partial"`) only when all five conditions below hold. Otherwise intake refuses the file with the named `accept-partial-*` rule and records nothing, the same as any other malformed judge file ([Section 4.12](#412-verify-exits-without-a-verdict-gate-refusals-without-detail-d-jl20)). It never silently turns the outcome into `pass` or `fail`. The twelve `accept-partial-*` intake refusal rules (including `accept-partial-shim-bypass`) are included in `isJudgeFormRejection` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) alongside `judge-output`, making a malformed `accept-partial` file eligible to resume the judge session under `judgeCandidate`'s existing form-rejection guards (still holding with `ReasonJudgeUnreadable` on a repeated identical error in `seenErrors`, a missing `judgeSession`, or a `laneTipMismatch`), while leaving ordinary `pass` handling of `"shim-bypass-review"` in both `CheckJudge` and `isJudgeFormRejection` unchanged.

1. **The item is a filed request on the build seat.** It has a row in `request_words`, no `item_splits` parent row, and no document block (`body_ref` empty). Any other item is refused with `accept-partial-not-request`, because its follow-up could not be filed without editing a tracked block. A filed request whose stored `items.seat` is not `""` or `"build"` (for example `design` or `verify`) is refused with `accept-partial-not-build-seat`, because the remaining work goes back to a builder and the follow-up keeps the original's seat.
2. **Nothing is defective, blocked or regressed.** Checked across all entries in this exact order:
   - No verdict entry is `defective` or `blocked` (otherwise refused with `accept-partial-verdict`).
   - No verdict entry - whether `done` or `not-done` - carries a `"regression"` or `"unasked-change"` finding (the [split design §8.1](../design/tillr-item-split.md#81-what-the-verifier-states) kinds in `tools/tillr-item/item/verdict.go`), because `CheckJudge` accepts findings on a `done` entry and `VerdictFindings.UnmarshalJSON` accepts each of its three kinds (`"gap"`, `"regression"`, `"unasked-change"`) without regard to the enclosing verdict (any other kind, such as `"bug"`, already fails strict `JudgeOutput` decoding with `judge-output` before this condition runs); any `"regression"` or `"unasked-change"` finding on any entry is refused with `accept-partial-regression`.
   - No `done` entry carries any remaining finding (such as `"gap"`); one that does is refused with `accept-partial-done-findings`.
   - Every `not-done` entry carries at least one finding (every one of which is already `"gap"` after the second check above); a `not-done` entry with no findings - whether `findings` is omitted or supplied as an empty array `[]` - is refused with `accept-partial-remaining` (for `accept-partial`, `CheckJudge` bypasses the `pass`/`fail` empty-array `judge-output` guard and skips building or `decodeVerdict`-checking verdict envelopes for `not-done` entries, since no verdict is written for moved criteria).
3. **The whole-diff checks of `pass` hold.** `CheckJudge` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) applies to `accept-partial` exactly the three checks below, which it applies to `pass` on the diff as a whole. It does not apply the `pass` check that every verdict entry is `done` (the `outcome-pass` refusal `"pass requires every criterion to be done"`), because `accept-partial` requires `not-done` criteria, as conditions 2 and 5 say:
   - The top-level `findings` list (`JudgeOutput.Findings`, the landing review's `DiffFinding` entries of any category, such as `bug`, `removed-check` or `unrelated`) is empty. Otherwise the file is refused with `accept-partial-diff-finding` (skipping the per-finding `finding-category`/`finding-field`/`finding-path` loop that `CheckJudge` runs for `pass` and `fail`, so Conditions 1–2 precede Condition 3 and any non-empty `findings` list yields `accept-partial-diff-finding`).
   - Once `JudgeOutput` decodes (non-null structurally malformed `examined` values - such as non-objects, unknown fields, invalid locators, `whole: true` with non-empty `unexamined_paths`, or `whole: false` with empty `unexamined_paths` - are already refused during strict JSON decoding by `VerdictExamined.UnmarshalJSON` in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) with `judge-output`, as for `pass` and `fail`; because `JudgeOutput.Examined` is a `*VerdictExamined` pointer, Go's JSON decoder leaves explicit `examined: null` as `nil` without calling `VerdictExamined.UnmarshalJSON`), `examined` is present with `examined.whole == true` (and defensively no `unexamined_paths`) unconditionally on every `accept-partial` verdict regardless of `JudgeOptions.LandingReview`; omitted `examined`, explicit `examined: null`, or `examined.whole == false` (partial examination with `unexamined_paths`) is refused with `accept-partial-examined`.
   - Every recorded shim bypass is acknowledged in `shim_bypass_review` (`checkShimBypassReview` in [`tools/tillr-item/item/shim_bypass.go`](../../tools/tillr-item/item/shim_bypass.go)); on `accept-partial`, `CheckJudge` translates any non-empty refusal from `checkShimBypassReview` to rule `"accept-partial-shim-bypass"` (preserving its reason string), leaving ordinary `pass` returning `"shim-bypass-review"` unchanged.

   So the per-criterion gap check of condition 2 never stands in for the whole-diff review. A candidate with any regression, accidental or unrelated change, removed check or missing test anywhere in its diff is not accepted in part.
4. **The progress is verified.** The candidate is a Git candidate (`EvaluatedDigest == ""`) that changes the tree (`len(JudgeOptions.ChangedPaths) > 0 || JudgeOptions.CandidateChanged`, where `judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) sets `JudgeOptions.CandidateChanged = len(candidateChangedPaths(ctx, c)) > 0` via `candidateChangedPaths` in [`tools/tillr-drain/drain/gatespans_bridge.go`](../../tools/tillr-drain/drain/gatespans_bridge.go) without populating `JudgeOptions.ChangedPaths`, so `pass` and `fail` drain behavior stays unchanged); otherwise intake refuses with `accept-partial-no-change`. All four standard request criteria (`c1`–`c4`) and every checklist-locked criterion (`readChecklistCriterionIDs` from `item_checklist_criteria` in [`tools/tillr-item/item/checklist.go`](../../tools/tillr-item/item/checklist.go)) are `done`, judged against the accepted part with the remaining list as its stated scope (otherwise refused with `accept-partial-locked-not-done`). At least one of the request's own non-standard, non-checklist criteria is `done` (otherwise refused with `accept-partial-no-progress`; note that `expandRequestCriteria` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) places checklist criteria ahead of filer criteria, so checking `readChecklistCriterionIDs` rather than comparing against `c5` distinguishes locked checklist steps from filer criteria).
5. **The remaining list is complete and its follow-up can be filed.** `remaining` is a non-empty list. Each entry names a `criterion_id` whose verdict is `not-done`, a non-empty single-line `case` (`strings.TrimSpace(entry.Case) != ""` and no `\r` or `\n`, matching `VerdictFinding`'s non-blank `Case` rule without natural-language sentence parsing; the judge brief asks the judge to phrase `case` concisely in one sentence), and at least one `paths` locator validated with `normalizeFindingLocator` (`file:<repo-relative-path>[:line]`, the same rule `VerdictFindings` uses in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go)). Every `not-done` criterion appears in at least one entry, and at least one criterion is `not-done`. Intake then builds the exact follow-up `RequestFiling` that `RecordJudge` files after the landing, through the same helper and the same inputs, with `o.Landed` when non-empty or a 64-character SHA placeholder during pre-gate `CheckJudge` (so 40-hex SHA-1 and 64-hex SHA-256 Git commits both fit), and runs `normalizeRequest` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) on a copy. `normalizeRequest` reads nothing but its argument, so every refusal it would return after the landing is returned here first: `words-too-large` when the formatted words (`originalWords` + `\n\nWe landed <sha>; finish these remaining items.\n` + the `remaining` lines) exceed `MaxIdeaWords` (256 KiB, the `IdeaHash` limit in [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go)), `too-many-criteria` when more than `MaxRequestFilerCriteria` (4) criteria are `not-done`, and its other refusals. A request edited after filing can hold more than four filer criteria, so such a request with five or more `not-done` criteria cannot be accepted in part; the refusal is a judge form rejection, so under `judgeCandidate`'s existing guards the judge session can be resumed with the reason and return `fail`. Any violation is refused with `accept-partial-remaining`.

**What the drain and store do.**

| Moment | Effect |
| :--- | :--- |
| Judge checked before gate | `judgeCandidate` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) sets `JudgeOptions.CandidateChanged = len(candidateChangedPaths(ctx, c)) > 0` via `candidateChangedPaths` ([`tools/tillr-drain/drain/gatespans_bridge.go`](../../tools/tillr-drain/drain/gatespans_bridge.go)) for Git candidates (leaving `JudgeOptions.ChangedPaths` untouched so `pass` and `fail` drain behavior does not change), and both `judgeCandidate` and the empty-`EvaluatorBinding` legacy-receipt recheck branch of `checkJudgeForLanding` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)) - while normal bound receipts validate persisted evaluator binding, amendment, and edit revision without re-calling `CheckJudge` - treat both `"pass"` and `"accept-partial"` as passing into the gate and landing path. The judge brief (`stageJudge` in `tools/tillr-drain/drain/judge.go`) documents the `accept-partial` outcome and `remaining` object shape for filed requests on the build seat. |
| Gate or lander refuses | Same as after a `pass`: no verdict is written, nothing is filed, the refusal returns to the worker ([Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10)), and the `accept-partial` outcome is dropped with the candidate. |
| Landing recorded | `recordLandedJudge` calls `item.RecordJudge` with non-empty `JudgeOptions.Landed` (`accept-partial-landed-missing` if `Landed` is empty when writing an `accept-partial` verdict) and then `item.SetState(..., StateLanded, ...)` in the same store transaction. To keep replay idempotent after the first landing deletes moved rows from `item_criteria`, `RecordJudge` first checks `request_partial_followups` ([`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go)) for `(item_id, landed_sha)` **before** calling `CheckJudge`: if a row already exists, it validates `judgeJSON` + strict `JudgeOutput` decoding, `Outcome == OutcomeAcceptPartial`, `EvaluatedHead == o.Head`, `EvaluatedTree == o.Tree`, and `sha256(raw) == raw_sha256` (refusing any mismatch with `accept-partial-replay-mismatch`) and returns `JudgeResult{Outcome: OutcomeAcceptPartial, Output: output}` without re-running `CheckJudge` or writing again. On a first landing (no row in `request_partial_followups`), `RecordJudge` runs `CheckJudge`, writes `done` verdicts via `RecordVerdict` only for `done` criteria (each carrying the judged head and landed trunk commit; no verdict is written for `not-done` criteria), inserts the one new follow-up request and records `(item_id, landed_sha, followup_id, raw_sha256, created_at)` in `request_partial_followups`, records each moved `not-done` criterion in `request_criterion_replacements` with `amendment_id = "accept-partial:" + item_id + ":" + landed_sha`, `action = AmendActionMove`, `followup_id`, and its remaining-case summary as `reason` (matching `recordDeferrals` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)), and deletes the moved rows from `item_criteria` so `checkLandedCriteria` ([`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go)) sees every remaining criterion `done` when `SetState` moves the item to `landed`. |
| Follow-up filed | `RecordJudge` builds the `RequestFiling` with the helper Condition 5 already ran through `normalizeRequest`, validates it with `normalizeRequest` again, calls `ensureRequestWordsNonUnique`, allocates a fresh unused `item_id` not present in `items`, and inserts the new follow-up directly via `insertRequest` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) rather than calling `FileRequest` - bypassing external-filing `findOpenByDedupKey` and `words_hash` lookups so a pre-existing open or closed request can never cause `request-differs`, `request-closed`, or silent binding to an unrelated item, while `request_partial_followups` (`PRIMARY KEY (item_id, landed_sha)`) owns replay idempotency. The filing sets `DedupKey: "accept-partial:" + item_id + ":" + landed_sha` and `BlockedBy: nil` (the original lands in the same transaction, so the follow-up is immediately dispatchable). Its words are the original saved words followed by `We landed <sha>; finish these remaining items.` and the formatted `remaining` entries (`criterion_id`, `case`, `paths`). Its filer criteria are the moved criteria, verbatim (so `expandRequestCriteria` prepends the four standard criteria `c1`–`c4`). It copies the original's seat (`build`), workflow, shared paths (`decodeSharedPaths` in [`tools/tillr-item/item/shared_paths.go`](../../tools/tillr-item/item/shared_paths.go), passed as `RequestFiling.SharedPaths`; retired `RequestFiling.Paths` is cleared to `nil` by `normalizeRequest` because `allowed_paths` no longer fences), filer (`RequestFiler`, falling back to `"judge"` when empty or `MechanicFiler`), and express/exclusive flags, and records `(item_id, landed_sha, followup_id, raw_sha256, created_at)` in `request_partial_followups` so a replayed landing record hits the pre-`CheckJudge` lookup and files nothing twice even after moved criteria are deleted and the follow-up itself later finishes. |
| Next dispatch | The follow-up is an ordinary `in-queue` item on the build seat. It is not a conflict and does not go to the design seat. Its first worker is staged on a trunk that contains the landed commit. |

**Why a follow-up and not the same item kept open.** The owner's words name follow-up filing. Keeping one item open across two landings would break [`OQ-IG1`](./tillr-item-graphs.md#why-its-this-way) (one squash per item) and would need a second key on every verdict, gate result and landing record ([split design §10.3](../design/tillr-item-split.md#103-one-squash-per-item)). The split route of [split design §8.2](../design/tillr-item-split.md#82-what-the-design-seat-does-with-it) still handles a not-done verdict that fails these conditions, for example a regression confined to paths the rest of the candidate does not need.

---

## 3. The Owner-Disposition State Machine and Derived Execution State

### 3.1 Stored Owner Disposition vs Derived Execution Projection (`D-JL3`)

- **Six stored states.** `not-started` (a draft), `in-queue` (admitted to dispatch), `blocked` (waiting on a named waiter, with the prior state remembered), `landed` (this item's work is on the trunk), `resolved-elsewhere` (its intent was satisfied by another path), and `closed` (taken out of work with a reason, reopenable).
- **`in-progress` cannot be written** (`state-frozen`). Whether a run is working on an item is derived, never stored.
- **One projector.** `ProjectItemState` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) emits the seven displayed states of [the item-states reference](./tillr-item-states.md); `working` means unfinished, unblocked, and with a running run. The dispatchable count uses the planner's own rule, so the page and `tillr drain plan` cannot disagree.

### 3.2 Transition Preconditions and Attempt Holds (`D-JL4`)

Every move between stored states has a precondition checked in [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go), and a refusal names its rule.

| Move | Allowed from | Precondition (rule on refusal) |
| :--- | :--- | :--- |
| to `in-progress` | none | Always refused (`state-frozen`). |
| to `blocked` | `not-started`, `in-queue`, `blocked` | A waiter and a reason (`blocked-waiter-missing`). The waiter is `owner`, `design`, `plan` or `item:<id>` (`blocked-waiter-invalid`). |
| to `landed` | `not-started`, `in-queue`, `blocked` | Every criterion `done` (`landed-criteria-unmet`) and a current receipt (`landed-receipt-missing`). |
| to `resolved-elsewhere` | `not-started`, `in-queue`, `blocked` | A pointer: `item:<id>`, `commit:<sha>` or `doc:<path>` (`resolved-pointer-missing`). Refused when the item has a current receipt (`already-landed`). |
| out of `landed` or `resolved-elsewhere` | `landed` | Refused (`state-terminal`), except the return of a reverted landing to `in-queue` with a reason and an actor. |
| to `closed` | `not-started`, `in-queue`, `blocked` | A reason (`close-reason-missing`). Refused while the item has a current receipt (`already-landed`). The lander refuses a candidate for a `closed` or `resolved-elsewhere` item (`item-not-landable`). |
| out of `closed` | `closed` | Only by `tillr item reopen`, which restores the prior state (`closed-use-reopen`). |

A receipt is current only if it follows the item's latest return from `landed` to `in-queue`.

**Rework after a revert (`D-JL23`).** An item returned to `in-queue` after a revert keeps its landed row as a record of the original run. That row neither bars a close nor marks the item finished for the ref sweep, which keeps the pins of a retryable item.

**A failed run never changes the stored state.** `in-queue` says the item is wanted. What the last run did is a hold, with a reason and a mover from one table ([`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)) that a test keeps complete. No reason is a count and none expires.

---

<a id="4-a-failed-attempt-is-never-a-verdict-and-never-a-count"></a>

## 4. A Failed Attempt Is Neither a Verdict nor a Charge Against a Retry Budget

### 4.1 Attempt Outcomes Are Not Criterion Verdicts (`D-JL5`)

A criterion's text freezes once a verdict is recorded against it, so that nobody lowers a bar a judge has graded. An attempt that did not land is not a grading: it writes no verdict and leaves the text editable.

Two endings do write a verdict: `done`, recorded only after the landing, and `defective`, a judge's finding that the criterion's premise is false, which closes the item with the judge's reason. [Criterion repair](./criterion-repair.md) covers its frozen text.

### 4.2 Sending a Failed Item Again Under Its Own Id (`D-JL6`, `D-JL8`)

A failed item is worked again under the id it has, keeping its run history and its place in other items' dependencies.

- **Returned by the loop:** a refused or empty run goes back to its worker with the evidence ([Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10)).
- **Returned by a person:** `tillr drain retry` is the one command. A second command for the same act would be a second place to be wrong.
- **Never cloned:** `tillr item sync` refuses a copy of a held item under a new id.

### 4.3 How a Design Run's Ending Moves Its Conflict (`D-JL9`)

When a worker reports `RESULT: blocked`, the drain records a **design conflict** (the worker's report and who answers it) and dispatches one design run (for `conflict-design`, running [`conflict-answer@v1`](./tillr-conflict-answer-check.md): `answer` on `design` followed by a read-only `check` stage on `review`, whose passing `check` artifact on `head_sha` satisfies [OQ-RJ4](../design/tillr-review-rules.md#decision-ledger)'s fact-and-ledger audit without running `review` twice). **Owner ruling, 2026-11-17: no count applies to design runs, nothing is re-dispatched because an input changed, and an item reaches the owner only through an objection that names the owner.**

| Ending | What moves the conflict |
| :--- | :--- |
| 1. The gate refuses the design run's commit | The failing checks and output return to the same designer session, even when the refusal is identical. |
| 2. The run committed an answer to the item's block | The settlement reads the block. No guard or count is kept. |
| 3. The run was killed or interrupted | The recorded session is continued when available; otherwise a fresh one starts and the conflict says why. |
| 4. The run committed, but not to the item's block | A design commit that passes the gate and lands is the answer, and the item returns to its worker. A commit that removes the block returns to the design seat. |
| 5. The run committed nothing | An objection. Its report names the next actor with `NEXT-ACTOR: build` (build as written) or `NEXT-ACTOR: owner` (held for the owner, published as a numbered question in the item's design document). Naming no actor is a missing output and returns to the design seat. |
| 6. The run "ran out of time" | There are no timeouts. A run labeled `timed-out` with end cause `lease-reclaimed` is a killed run (ending 3). |
| 7. An identical repeat of an earlier design ending other than a gate refusal | The loop raises an objection naming the owner, with a question written from the two records. Two different endings are never a repeat. |
| 8. `conflict-answer@v1` `check` reports `answer-contradiction` | Landing is withheld, `main` does not move, and `item.conflict` stays `raised` on `design` with `DesignRunID` naming the `answer` run (`<attempt-run>-n1`); a first or changed `(category, checked, symbol_or_key)` tuple set resumes `answer`'s warm session at its pinned `head_sha`, while an identical repeat on the same conflict chain routes to the owner under ending 7 (`ReasonConflictOwner`). |

- **Identical** means the same cause and the same evidence: for a run naming no actor, the conflict and a digest of the block the next design run would be given; for a refusal, its normalized words; for `answer-contradiction`, the canonical sorted unique `(category, checked, symbol_or_key)` tuple set (`conflictcheck.ContradictionKey`), independent of `claim` or `actual` prose. A killed run has no key.
- **No guessed change re-dispatches.** The drain compares neither the block, the document nor the trunk to raise a conflict. `tillr drain retry --item <id> --run <design run>` and the owner's recorded answer are the events that move it.
- **Every design-seat brief states the provenance rule (`D-JL19`)**: a designer's or operator's decision is never presented as the owner's ruling; a decision is attributed to the owner only by quoting a dated ruling ([the provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

The built rule and its tests are in [A design run that ends without answering](../../tools/tillr-drain/README.md#a-design-run-that-ends-without-answering).

### 4.4 How a Worker Run's Ending Moves Its Item (`D-JL10`)

**Owner ruling, 2026-11-17: a worker's ending never spends a retry budget, and nothing re-runs because a hash changed. Each ending does the one thing it means, and an identical repeat goes to the design seat.**

| Ending | What moves the item | Built |
| :--- | :--- | :--- |
| 1. The gate refuses the candidate, the run commits nothing, the candidate touches protected state, or the landing is refused | The ending returns to the item's worker with its evidence, without a retry limit: the same session on the retained lane where the adapter can resume it, under a distinct run record. An unavailable session or lane starts a fresh run with the evidence and a recorded reason. | Built. |
| 1a. The landing conflicts (`squash-conflict`) | The conflict returns to the producer with the conflicting paths on the latest trunk. On the second identical conflict in a retry cycle the drain discards the candidate and starts the workflow fresh from the current trunk; if that attempt conflicts again the item parks for the operator (`D-JL12`). | Built. |
| 1b. A workflow evaluator finds a criterion `not-done` | Every unanswered finding returns to the worker with its full reason. The item is held for the operator only when a finding repeats on a candidate whose cited files did not change. | Built. |
| 2. An identical repeat: the same producer, cause and evidence as an earlier ending | The item goes to the design seat with both runs' records. Evidence is the failing check ids with a digest of each normalized output, the uncommitted paths with a digest, or the refusal's normalized words. | Built. |
| 3. The run exits with uncommitted work | Its session is continued while each continuation changes that work; one that changes nothing is refused as `candidate-no-op` (ending 1). | Built. |
| 4. The run reports `RESULT: blocked` | It must name a complete obstacle ([Section 4.5](#45-what-a-worker-may-end-with-d-jl11)); otherwise it is ending 1. | Built. |
| 5. The run was killed or interrupted | It runs again, uncounted. | Built. |
| 6. An input changed (block, fence, policy, tillr build) | Nothing. | Built. |
| 7. An authorization names a run that is not the item's latest | It is ignored. | Built. |
| 8. The machinery failed | The item holds on its own backend with the measured cause ([Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)). An adapter's refusal of a brief holds the item, not the backend (`D-JL17`). | Built. |

A count is a guard built around bugs; the bugs are fixed instead. The built rule and its tests are in [A refused run goes back to its worker](../../tools/tillr-drain/README.md#a-refused-run-goes-back-to-its-worker).

**A repeated landing conflict restarts from the current trunk (`D-JL12`, owner ruling).** A fresh attempt's brief carries the item's source reference, no conflict-fix instructions, and the paths that conflicted (`conflict_restart.go`). `tillr drain retry` starts a new retry cycle.

**Narrowing for `split-closing-extend` (owner ruling, 2026-12-18, [`OQ-SP3`](../design/tillr-item-split.md#OQ-SP3)).** On 2026-12-18 the owner amended `D-JL10` and `R-SP2` specifically for `split-closing-extend`: *"Approved - amend D-JL10 / R-SP2 to allow a bounded retry circuit breaker (3 refusals) and cumulative refusal history on split-closing-extend so split extension cannot loop indefinitely."* The mechanism is specified in [`D-SP20`](../design/tillr-item-split.md#D-SP20) ([`tillr-item-split.md` §7.5](../design/tillr-item-split.md#75-when-the-parent-is-finished)): retry briefs carry the last 5 distinct schema/validation refusal reasons plus a schema contract reminder, and a 3rd consecutive schema/validation refusal holds the split parent on `operator`.

### 4.5 What a Worker May End With (`D-JL11`)

**Owner ruling, 2026-11-18: a worker is handed no sanctioned way to end without delivering.** Measured over 61 drain runs of one backend whose brief offered `RESULT: failed`: 19 ended that way, most after a few read-only commands. So a worker run has two endings: the commit, or a named obstacle of one closed set of kinds, each with required fields and its own route. None sends the same worker the same brief again.

The report names the obstacle with `OBSTACLE: <kind>`, the kind's fields each on its own line, and `RESULT: blocked`.

| Kind | When | Required fields | What the loop does |
| :--- | :--- | :--- | :--- |
| `definition` | The item's words are wrong or contradict the tree | `CRITERIA`, `EVIDENCE`, optional `DECISIONS` | Raises a design conflict ([Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)), or holds directly on a person on the first report when a settled decision is cited ([settled-decision conflicts](./tillr-settled-decision-conflicts.md#11-first-conflict-routing-matrix-d-sdc1-d-sdc2)). |
| `trunk` | The base is red, and this change did not cause it | `CHECKS`, `BASE` | Replays the named checks on the base. All red: a trunk fixer is filed or joined and the item waits on it. Otherwise the run returns to its worker with the replay's result. |
| `tooling` | A tool or the harness is defective | `COMMAND`, `EVIDENCE`, `PATHS` | Files a defect item named by a digest of the command, and the item waits on it. |
| `seat` | A tested attempt shows the task exceeds this model | `TRIED`, `MISSING`, and a changed worktree | Raises a design conflict asking for a plan or a split (or an owner hold for generated repair items); automatic escalation on a policy's `escalate` list is removed under [`OQ-JL5`](#OQ-JL5) (`3ec96100`). |
| `owner` | A decision only the owner can make | `QUESTION` | Raises a design conflict carrying the question. A worker never raises a direct owner hold. |
| `delivery` | The change belongs to a fork the run was not staged for | `FORK` | Restages the item as a fork piece ([Section 4.8](#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)). |

- **`fence` is not a kind.** A report naming it is a missing output. The common deny-list is a pre-gate check on the candidate's committed change, not an obstacle.
- **Not an ending:** `RESULT: failed`, an incomplete obstacle, a kind outside the set, or stopping with neither commit nor obstacle. Each is a missing output returned to the same session; in the pi adapter the check runs inside the session. A patch that does not apply, a merge conflict, a failing test in the changed work, and a long suite are work to continue.
- **A generated repair item** (a trunk fixer or a defect item) has no design block, so its `definition`, `owner`, or `tooling` obstacle goes to the owner. A trunk fixer may not name `trunk`.
- **A request that says when nothing is to change.** When the request's words name that condition and the worker's report shows it with commands and results, the item is closed with that evidence and no commit. On `planned-build@v1` the condition need not be pre-stated ([Section 4.21](#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34)).
- **In a multi-node workflow**, a writing node's `delivery` obstacle restages the item onto the named fork ([Section 4.8](#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)); every other blocked report on a workflow node takes the design route, while the `trunk`, `tooling`, and `seat` routes apply to single-worker runs.

The code lives in `obstacle.go` and `obstacle_route.go` in [`tools/tillr-drain/internal/triage/`](../../tools/tillr-drain/internal/triage/obstacle.go), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), the **Report shape** of [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md), and [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts); the parsers are tested against [`tools/tillr-run/backends/pi/testdata/obstacle-cases.json`](../../tools/tillr-run/backends/pi/testdata/obstacle-cases.json).

### 4.6 A Held Item Never Occupies a Lane (`D-JL13`)

**Owner ruling, 2026-11-19: every lane is full while anything is schedulable.** So a held item does not reserve a lane. When an item goes on hold with unlanded work in its lane, the drain saves the work under a ref it owns and records the ref on the item, returns the lane to rotation in the same pass, and restages the work on whichever lane the item next starts on. Every view shows where the held work is kept.

- **Released with their work saved:** a pinned candidate whose gate reached no verdict, held multi-node workflows with their artifacts, fork checkouts with their base refs, and quota-paused runs.
- **Kept, with the reason reported** (`KeepReason` in `tools/tillr-drain/lanestate`): a boundary violation, a lane head no record names, and a hold with no recorded candidate to restore.
- **Kept under an alarm:** a finished change waiting for its judge ([`D-JL27`](#the-lane-release-for-judge-waits-is-dropped-d-jl27)).
- **Never** reset or release a lane under a live run. A failure to save, reset, or reap is a lane fault, not a reservation.

### 4.7 Offered Commits, Own-Candidate Lanes, Unlaunched Claims, and Named Hold Movers (`D-JL14`)

An item is not stranded when its next step is offered the lane holding its own unlanded change.

1. **Every offered commit is pinned when offered**, at `refs/tillr/runs/<run_id>`, so none is reachable from a lane branch alone.
2. **An item's next node may start on, or restage from, its own candidate.** `lane-holds-unlanded-change` is never raised against the item's own commit.
3. **A claim that could not launch is retracted**, with every store effect it wrote; the item is offered again in the same pass and the lane returns to rotation.
4. **Every hold names what was found and a concrete mover.** "Cause not recorded" is neither. A change to a mover changes what the waiting views display, so those change in the same commit.

### 4.8 Planning-Time Fork Delivery, the `delivery` Obstacle, and Patch-Branch Refusal (`D-JL15`)

**Owner ruling, 2026-11-19: an item cannot be mis-filed in a way that leads to bad downstream work; fork handling is decided in planning and execution** (paired with [`D-PT9`](../design/tillr-planning-node-model-tiering.md#59-deciding-fork-versus-repository-delivery-at-plan-time)).

1. **No path list at filing.** `tillr item request` ignores `--path` with a notice.
2. **Delivery is classified before the build.** The `plan` step of `planned-build@v1`, or a short read-only `classify` step on a single-worker item, decides whether the change delivers through repository files, one named fork, or both in order (`PlanDelivery` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)).
3. **`OBSTACLE: delivery` restages automatically ([`D-JL40`](#D-JL40)).** *Designer's decision; the owner may overturn this.* (`0b93367d`, `9725b59f`).
   - **Parser and adapter contract:** `ObstacleDelivery` (`"delivery"`) requires `FORK: <name>` naming one bare fork identifier (no whitespace, commas, or slashes) in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go), [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), and the worker brief templates ([`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) and [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md)), with shared cases in [`tools/tillr-run/backends/pi/testdata/obstacle-cases.json`](../../tools/tillr-run/backends/pi/testdata/obstacle-cases.json). Both `RESULT: blocked` footers and suspended `obstacle` tool calls carry it.
   - **Validation against `DeliveryCatalog`:** At settlement, `tillr-drain` checks `FORK` against `DeliveryCatalog` (`bin/pi-forks.list`). When the repository declares no forks, when `FORK` is absent from `DeliveryCatalog`, when the lane is already staged on that fork's checkout, or when the item is a generated repair item, `tillr-drain` returns to the same worker session (`RefusalNoOp`) naming the valid fork names (or stating why `delivery` does not apply) instead of restaging or raising a design conflict.
   - **Single-worker and workflow writing nodes:** Both `routeObstacle` ([`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), evaluated ahead of the filed-request `requestWordsFor` bypass so `tillr item request` items also restage) and `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), on writing agent stages of `classify -> work` and `planned-build@v1` before `reportedBlock`) route a valid `delivery` obstacle to fork restaging rather than a design conflict.
   - **Recorded delivery, preserved repository edits, and fresh fork session:** When the worker's repository checkout is clean at `base`, `tillr-drain` appends `drain.delivery-decision` `{"kind": "fork", "fork": "<name>"}` and resets the lane. When the worker already made repository commits or uncommitted edits, `abandon` preserves them under `refs/tillr/preserved/<run>` and `tillr-drain` appends `{"kind": "both", "fork": "<name>"}` so the fork piece runs and lands `patch/<name>` first and the subsequent repository piece receives `preservedFacts`. Any repository workflow selection (`judge_graph`) is cleared for the new delivery shape, and the lane's repository session ID is cleared so the fork worker starts in `.forks/<name>` instead of resuming a repository-cwd transcript.
4. **A worker never delivers a fork itself.** A candidate whose run moved a fork's delivery branch is refused before the gate.

### 4.9 Keeping a Live Trunk Fixer's Work When a Rerun Passes (`D-JL16`)

A check that fails and then passes with no change between is an intermittent failure, not a repair.

1. **A live fixer finishes.** When a proof rerun covers an open fixer's checks, the passing proof is recorded once and releases the items waiting behind the fixer. A fixer whose run is live, or whose latest run left a committed candidate, stays open: a commit is gated and landed as the fixer's own change, titled as a fix for an intermittent check; no commit resolves the fixer as `resolved-elsewhere`.
2. **A resolved fixer's runs are settled**, so none shows as live.

[Section 4.23](#423-a-later-green-proof-resolves-a-trunk-fixer-whose-worker-has-finished-and-whose-candidate-waits-to-gate-d-jl36) narrows the first rule to a rerun on the red commit itself.

### 4.10 Bounded Run IDs, Per-Item Staging Holds, and Adapter Preflight Refusals (`D-JL17`)

1. **A run ID's length is bounded.** Continuations are one numeric counter over a digest-bounded stem (`markRunID`, `boundRunIDBase`), never repeated words; a test pins an ID under 120 characters after 100 continuations.
2. **A staging failure of one run holds one item.** The claim is retracted, the lane freed, and the item held as `stage-failed` with the operator as mover; the loop keeps running ([Section 4.25](#425-every-staging-refusal-held-for-the-operator-uses-stage-failed-and-accepts-tillr-drain-retry-d-jl37)).
3. **An adapter's refusal of a brief is the item's fault, not the backend's.** An adapter that exits 2 with `run-<adapter>: refused: …` holds the item as `adapter-refused` and closes no backend. No attempt limit is involved.

### 4.11 Instant Start Decisions From a Background-Maintained Queue View (`D-JL18`)

**Owner ruling, 2026-11-19: what to start is an instant decision from a list that may be up to 30 seconds old, and a re-rank never cancels a decided start.**

1. **A start view is kept in memory** ([`tools/tillr-drain/drain/start_coordinator.go`](../../tools/tillr-drain/drain/start_coordinator.go), [`tools/tillr-drain/drain/start_stage.go`](../../tools/tillr-drain/drain/start_stage.go)): queue order, each item's holds, and free lanes, updated from the loop's writes, other processes' store writes, a filesystem watcher on tracked documents, and ref updates. Reads happen off the view's lock.
2. **A start is decided when a lane frees or an item is filed**, without waiting for a planning pass. Everything that must be exact (the item is not running, no hold was recorded, the backend is open, the lane is free) is checked in the one short write transaction that claims the lane. The claim latency is recorded as `claim_ms` and shown by `tillr view passes`.
3. **Re-ranking or a trunk advance affects only later decisions.** Settling, judging, and proof stay off the start path.

Measured by filing an item against a copied store in a scratch repository: filing-to-start took 406–752 ms with the start view and 2.4–3.6 s without. No fixed millisecond target applies. A latency measurement never constructs a loop against a live checkout or its store.

### 4.12 Verify exits without a verdict; gate refusals without detail (`D-JL20`)

A missing `eval.output` is a consequence, never a cause. The drain records the verify run, its exit code, and that it wrote no verdict, keeps the candidate, and resumes at verify, not at plan:

- **The adapter refused the brief:** hold the item as `adapter-refused` (`D-JL17`); resume at verify once cleared.
- **The verifier ran and wrote nothing:** return the candidate to verify. An absent verdict is not an unreadable one and not a finding against the candidate.

Every gate refusal has detail: the failing check, or that the gate produced no verdict and where its log is.

### 4.13 What the attempt number and refusal counts tell the operator (`D-JL21`)

- **The attempt number** starts at 1 and advances by one on each redispatch after a refusal, conflict, or hold. Waiting, a planner pass, progress to the next node, and a restart of an interrupted run do not advance it. Only a node record with a recorded run behind it counts; abandoned claims are cleared at the next claim.
- **Refusal tallies** for verify, gate, fence, and conflict are shown per item by `tillr drain why` and the item page, counted when the refusal occurs.
- **Neither routes anything.** Routing follows the ending and its evidence.
- **The delivered copy is not a separate piece.** The copy of `tools/tillr*` under `yolo-packs/tillr/` is regenerated in the commit that changes the source; a piece asked only to regenerate it and finding nothing to change is finished.

### 4.14 When a workflow restart is claimed but never starts (`D-JL22`)

A claim is not a running successor. An interrupted node restarts on the same backend, or holds as `backend-closed` until that backend reopens. A claim that did not launch is recovered under `D-JL14`: its lane is released and the node offered again without an operator retry.

### 4.15 No Automatic Move to Another Model (`D-JL24` to `D-JL27`)

**Owner ruling, 2026-11-20: no fallbacks. A failure is diagnosed and fixed, not routed around by trying something else, and a judge whose backend cannot run is an alarm that gets fixed.** Under [`OQ-JL5`](#OQ-JL5) (`3ec96100`), automatic escalation on a worker's `seat` obstacle is also removed: `Policy.CheckEscalate` (`tools/tillr-drain/internal/policy/seat_escalation.go`) rejects non-empty `escalate` entries while keeping `SeatEscalatedKind` registered for historical events, and a tested `seat` obstacle routes directly to the `design` seat to plan or split the work (or an owner hold for generated repair items).

#### A failed run holds with its cause (`D-JL24`)

The drain never moves a run, a node, or an item to another backend because something failed. A seat runs on one backend the policy names, and changing it is a person's edit.

1. **An infrastructure ending holds the item on its own backend** as `backend-closed`, stating the run, the backend, the exit code or end cause, and the harness's last error words. It closes the backend ([recorded backend availability](../../tools/tillr-drain/README.md#recorded-backend-availability)).
2. **The operator is the mover.** A successful `tillr-drain probe-backend`, or a later run on that backend ending outside the infrastructure class, reopens it. A restart, a policy edit, or elapsed time reopens nothing (see also [the unbuilt failure-diagnosis design](../design/tillr-failure-diagnosis.md)).
3. **When the backend reopens, the same node runs again on it.**
4. **An identical infrastructure ending of the same item holds for the operator** with both runs' records: the fault is that item's run, not the backend.
5. **The policy.** A seat names one backend; there is no `preference` key, and a seat listing several backends without shares is refused. Shares ([the drain README](../../tools/tillr-drain/README.md#seat-backend-shares-and-selection)) are a written choice of where a new item starts.

Same-backend restarts are tracked separately in [the fallback inventory](../design/tillr-fallback-inventory.md#3-the-inventory).

#### A backend or a judge that cannot run is an alarm (`D-JL25`)

An **alarm** *(coined here)* is a statement that part of tillr itself cannot run, shown ahead of every item on every operator face until the fact that raised it is gone. A wait is about one item; an alarm is about the machinery and lists the items behind it.

| Alarm | Raised by | Cleared by |
| :--- | :--- | :--- |
| **Backend closed** | The backend's latest recorded ending is in the infrastructure class | A successful probe, or a later run ending outside that class |
| **Backend out of quota** | Its quota window is shut, or its reading is stale or failing | The stated reset time, or a fresh reading under the reserve |
| **Judge cannot run** | The review seat's backend is under one of the two alarms above | That backend's alarm clearing |

- **Derived, not stored.** Nobody raises or clears one by hand.
- **Shown first** in `tillr view status`, `tillr drain why`, `tillr view waiting`, and the Observatory header, with the cause, the items and lanes behind it, and the operator's command. `tillr view alarms` exits 1 when any is active.
- **The hold rules have a class `alarm`**, holding `backend-closed` and `backend-window`.
- **The loop keeps running**, and nothing is sent elsewhere to get around an alarm.

#### Quota exhaustion is not an exception (`D-JL26`)

Within one policy file, a run refused for quota waits for its own backend's window and resumes there; a first-message refusal waits as `backend-window`. No other seat's backend in that policy continues it. Changing one policy's backend is a person's edit ([`OQ-LD2`](../design/tillr-live-drain-config.md#OQ-LD2), [seat profiles](../design/tillr-seat-profiles.md)). Under the owner's separate multi-profile ruling `R-QPS1` ([`tillr-quota-profile-switching.md`](./tillr-quota-profile-switching.md#why-its-this-way), `37dc7d0a`, `52496df7`), passing an explicit ordered `--profiles` list switches the whole policy profile when the active profile's provider quota closes, and holds on `backend-window` once every configured profile is closed.

#### The lane release for judge waits is dropped (`D-JL27`)

A finished change waiting for a judge under an alarm keeps its lane and its inputs, and the alarm prints the lanes it holds. Releasing risks losing inputs the judge needs, for a state meant to last minutes. Every other hold of [Section 4.6](#46-a-held-item-never-occupies-a-lane-d-jl13) is released.

### 4.16 An operator retry that waits for a lane says so (`D-JL29`)

- **An authorized retry carries its own reason**, `operator-retry`.
- **A retry the plan can start names its lane.** One it cannot start says "operator retry waiting for a lane" and names each eligible lane with its holder, or says none is offered and that the mover is `--lanes`.
- **The JSON reason of a lane wait stays `no-lane`**, so a reader of that field is not broken.

### 4.17 A backend wait holds a lane only for work that is in it (`D-JL30`)

One fact decides: an item waiting for a closed backend holds a lane only when it has something in that lane (an unlanded commit, an uncommitted change, staged workflow output, fork work, or a live run).

- **An item that has never run holds nothing**; the plan holds it before any lane is offered.
- **A first-message refusal that changed nothing releases its lane** in the pass that records it, and the node is planned onto any free lane at the reset.
- **No other backend and no timer.**
- **A backend wait is never reported as `no-lane`**; `no-lane` means every eligible lane has a named holder.

### 4.18 A fork piece's brief states the write scope that staging enforces (`D-JL31`)

A **fork piece** is a node staged on the lane's fork checkout. Staging narrows the node's write scope to paths inside that checkout (`forkFence` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)).

1. **On a fork piece the fork checkout fence is the write scope.** A repository path in the node's recorded scope grants and forbids nothing there.
2. **The brief states one scope, the one staging enforces.** When narrowing leaves no path the brief prints no node line. A repair node's brief follows the same rule.
3. **A brief that contradicts itself is a tool defect**, routed as `tooling`, not `definition`: nothing in a design document reaches a build worker's brief.
4. **A planned delivery names exactly one fork.**

### 4.19 A worker returned by a design answer starts from a trunk that holds the answer (`D-JL32`)

A **landing conflict** is a candidate that does not apply when the lander squashes it; it returns to its producer and never dispatches the design seat. A **design conflict** is the record of a blocked worker ([Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)).

A worker returned by a landed design answer is staged on a commit that contains the answer, whichever run landed it, including an answer that landed through conflict-fix runs. `DesignAnswerLanded` in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go) finds that commit by the head of the candidate that answered the conflict, and does not read a run id suffix. `retry_brief.go` injects the design run's answer into the returned worker's brief, and `RepeatedAnsweredObstacle` ([`tools/tillr-drain/internal/triage/answered_obstacle.go`](../../tools/tillr-drain/internal/triage/answered_obstacle.go)) holds an item on `repeated-obstacle` when it repeats the same obstacle kind on the trunk containing the answer without requiring identical `EVIDENCE` text (`5522d9d5`).

### 4.20 Leftover Work in a Lane Is an Alert, Never an Automatic Sweeper (`D-JL33`)

**Owner ruling, 2026-11-21: leftover work is an alert to clean by hand and trace to its cause; a sweeper would cover over the defect that left it.**

1. **Nothing in tillr clears a lane's leftover work automatically.** Saving a live item's work when it goes on hold is a known transition, not a sweep.
2. **Leftover work raises a `tillr-watch` alert.** Staging refuses the lane (`drain.lane-refused`), the watch rule `drain-lane-refused` in `config/tillr/watch/` reports it ([OQ-TW2](../design/tillr-watch.md#OQ-TW2)), and the lane returns to rotation once the condition clears.
3. **Fixing a transition that leaves work behind is wanted**, and is distinct from sweeping.

Trunk-contained dirty-lane refusal in `ensureWorktree` ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) checks `git status --porcelain --untracked-files=all` (`9a154b4d`, `e1b7cf26`). Terminal and ended-item lane reclamation (`discardTerminalLane` and `reclaimEndedItemLanes`) is tracked in [`tillr-ended-item-saves.md`](../design/tillr-ended-item-saves.md).

### 4.21 An Investigation That Finds Nothing to Change Ends Inside Tillr (`D-JL34`)

A worker whose reproductions show the repository needs no change (including when the requested target is already satisfied on trunk) ends with `no_change` on eligible workflows, whether or not the request pre-stated that outcome.

1. **Where it is offered.** On the current tree, `allowsNoChangeDecision` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) enables `no_change` on `single-worker@v1`'s `work` stage (`allowsSingleWorkerNoChange` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) and `planned-build@v1`'s read-only `plan` stage (`allowsPlanNoChange` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)), excluding conflict answers, desk documents, comment items, and generated repairs; `planned-build@v1`'s unsplit `work` stage is not currently enabled by `allowsNoChangeDecision`. Under [`D-JL43`](#D-JL43) *(designer's decision from a filed request, 2026-12-22; not an owner ruling, and the owner may overturn it; unbuilt / filed)*, eligibility extends to `work-then-judge@v1` and `work-then-judge-long@v1` `work` stages (`stage.ID == "work"`, `stage.Kind == "" || stage.Kind == "agent"`, `stage.Access == "write"`), keeping all existing exclusions. On suspending harnesses it is offered as the separate `no_change` tool ([the landing-call reference](./tillr-landing-call.md#26-the-no_change-tool-on-planned-buildv1)), and on `footer` harnesses as `RESULT: no_change`. A commit ending (`land`) still requires a commit above base and never accepts `no_change`.
2. **What it carries.** Three non-empty fields: `cause`, `evidence`, and `why_no_change`. It is refused when a commit exists above base or the worktree is dirty.
3. **It never self-closes.** Preserving owner ruling [`D-LC12`](./tillr-landing-call.md#D-LC12) and Rule `T5` / `D-OD6` ([operator decisions inside tillr](../design/operator-decisions-inside-tillr.md#4-the-rules)), the `no_change` tool suspends while an independent verifier reproduces the claim at the base commit against every criterion and may not cite the worker's finding or `no-change.json` as its own evidence (`verify` / `judgeCandidate` on `single-worker@v1` and `planned-build@v1`, and the workflow's read-only `review`-seat `judge` stage on `work-then-judge@v1` / `work-then-judge-long@v1` under [`D-JL43`](#D-JL43)).
4. **On a pass** the drain records the verdicts (when a structured judge receipt exists), stores the finding on the item with `JudgeRun` naming the verifier/judge run (shown by `tillr item show`), closes the item (`state: "closed"`, reason `no_change: …`, `closed_by` naming the verifier/judge run), and closes any open `no_change` landing call silently with reason `closed-no-change` (plus `settleBlockingLandingCall` for `call-blocks`) so no parked call or `in-queue` item remains. The gate and the lander do not run, and no alert fires. **On rejection (`not-done` or `judgeRejected`)** the findings return to the stage that made the claim (answering the parked `no_change` call with `ANSWER: refused`, `stage: judge`).

**`work-then-judge@v1` `no_change` settlement contract (`D-JL43`, unbuilt / filed).** *Designer's decision from a filed request (2026-12-22; not an owner ruling, and the owner may overturn it).* On `work-then-judge@v1` and `work-then-judge-long@v1`:

- **Work settlement:** when `work` ends with `no_change`, `settleNode` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) validates a clean worktree at `head == base && head == nodeBase` (`RefusalFence` otherwise) and non-empty `cause`, `evidence`, `why_no_change` (`RefusalNodeOutput` otherwise), persists `no-change.json` and `drain.no-change` via `settleNoChangeNode`, writes `node-report.md`, and advances to `judge`.
- **Judge brief:** `LaneStager.workflowNodeBrief` ([`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) / [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) injects the recorded `attemptNoChangeFinding` (`node_id`, `run_id`, `base_sha`, `cause`, `evidence`, `why_no_change`) into the `judge` brief with independent-reproduction instructions.
- **Judge approval and clean closure:** on `Verdict: APPROVE` and `RESULT: done` with no blockers, `finishWorkflow` ([`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) checks `attemptNoChangeFinding` before the `policy == "commit_required"` fallthrough, verifies clean worktree and `head == base` (`RefusalFence` otherwise), attaches `candidate.NoChange` and the `judge` run ID (`rec.RunID`) so `completeNoChangeExit` ([`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)) records `JudgeRun = rec.RunID` and `closedBy = "run:" + rec.RunID`, runs `stampMirroredDesignBuiltOnNoChange` when applicable, closes the item and the open `no_change` call (`closed-no-change`), abandons the lane, and marks examined without invoking gate or lander.
- **Judge rejection and parked refusal return:** on `judgeRejected` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), `settleNode` calls `attachWorkflowCandidateWriters` and populates the producing `work` stage's `WorkerSession` on the refusal `Candidate` so `l.refuse(..., RefusalVerifyNotDone)` delivers `ANSWER: refused` (`stage: judge`) to the parked `no_change` call via `answerLandingRefusal`.
- **Report extraction:** [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go) recognizes a valid `--landing-offer` with `tool: "no_change"` (`call_id`, `base`, non-empty `finding.{cause, evidence, why_no_change}`, no `commit`) and formats `CAUSE:`, `EVIDENCE:`, `WHY_NO_CHANGE:`, and `RESULT: no_change` (with `no_change` recognized as a valid footer in `extract`), leaving `tool: "land"` extraction, gate verdicts, and landing of real commits (`head != base`) unchanged.

### 4.22 Post-Verdict Gate-Failure Replay Never Reports `run-live` or Runs Whole-Tree Go Tests (`D-JL35`)

When a candidate's gate fails, the drain replays the failing checks on the candidate's base, in a scratch checkout, to tell the candidate's failure from a trunk that is already red. The candidate's lane is released first.

1. **The Go replay is scoped.** It runs only the failing tests the gate log names; without names, the affected-package selection over the candidate's changed paths. Replay children carry `TILLR_RUN_ID` and `TILLR_ITEM_ID`.
2. **The wait has its own reason, `gate-replay`.** A run with a terminal record or a final gate verdict and no live worker never reports `run-live`.
3. **No timer.** When the replay settles, the refusal is recorded and the next pass returns the item to a worker.

### 4.23 A Later Green Proof Resolves a Trunk Fixer Whose Worker Has Finished and Whose Candidate Waits to Gate (`D-JL36`)

A **later green proof** is a proof on a commit that descends from the fixer's red commit; a **same-commit rerun** is a proof on the red commit itself.

- **Later green proof:** commits have landed between red and green, so a fixer whose worker has finished and whose candidate waits to gate is marked `resolved-elsewhere` and is never gated or landed. Its candidate is preserved under `refs/tillr/preserved/<run_id>` and its lane is reset before the examination is recorded.
- **Same-commit rerun, or a fixer still running a worker:** [Section 4.9](#49-keeping-a-live-trunk-fixers-work-when-a-rerun-passes-d-jl16) applies unchanged.

### 4.25 Every Staging Refusal Held for the Operator Uses `stage-failed` and Accepts `tillr drain retry` (`D-JL37`)

*Designer's decision from an operator request of 2026-11-25 (the owner may overturn it); carries out `D-JL17` ([Section 4.10](#410-bounded-run-ids-per-item-staging-holds-and-adapter-preflight-refusals-d-jl17)) and `D-JL6` ([Section 4.2](#42-sending-a-failed-item-again-under-its-own-id-d-jl6-d-jl8)), built in `6fe99905`.*

1. **One per-item staging hold path (`stage-failed`).** Every fork-checkout staging refusal in `fork_checkout.go` - uncommitted work (`refreshForkCheckout`, `restageForkAtKeptHead`), unretained commits (`forkCheckoutUnretainedError`), unlanded or divergent commits, a non-`main` branch, or a missing, aliased or non-isolated fork checkout - is a per-item staging refusal (`isPerItemStageFailure`), never an infrastructure failure. Any other staging failure that repeats unchanged and is held for the operator in `stageDispatches` (`loop.go`) also records a durable `stage-failed` item fault (`holdStageFailed` in [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) rather than an in-memory local hold (`holdLocal` with `staging-failed: <lane>`, which stays in `holdrules` only for historical events).
2. **Recorded fault, alert, and operator hold in `tillr drain why`.** `holdStageFailed` appends `drain.item-fault` (`reason: "stage-failed"`, `run_id: <the run id whose staging failed>`, `lane_id: <lane>`, `detail: <staging error>`), retracts the unlaunched claim and frees the lane (`unlaunched_claim.go`), and triggers the `drain-item-fault` alert rule in `config/tillr/watch/drain-item-fault.toml`. Because the hold is stored as `drain.item-fault`, `tillr drain why` in any process shows the item held for the operator (`position: "held"`, `reason: "stage-failed"`, `class: "needs you"`, `where: "lane"`), names `run <run_id>` in `why` whenever `run_id` is non-empty (matching `tillr view waiting`), and recommends `tillr drain retry` naming that held `run_id` (or `tillr drain clear-fault` bound to `--fault <seq>`).
3. **`tillr drain retry` accepts the `run_id` in an active `stage-failed` hold.** When an item has an active `stage-failed` fault naming `run_id`, `AuthorizeRetry` ([`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go)) accepts `tillr drain retry --store <path> --item <id> --run <run_id> --by <who> --why <reason> --now <RFC3339>` with no `--acknowledge`, even when `runs` holds no row for that unstarted `run_id` (including on a first run or an unstarted workflow node such as `-a1-n2`). Like a design retry (`drain.retry.design`), it clears the `stage-failed` fault (`drain.item-fault-cleared`) and appends a `drain.retry.stage` event echoed by `RetryEnvelope`, writing no row to `retries`: the unstarted `run_id` is offered again on the next pass, keeping completed earlier workflow nodes, and is not treated as superseded once it runs. Authorizing a build retry of the item's latest finished run while `stage-failed` is active also clears `stage-failed` alongside `adapter-refused` and `verify-triage`; `tillr drain clear-fault` remains accepted, and `settle-failed` pre-worker refusals (`execSetupRefused`) are unchanged.

### 4.26 Operator Retry of a Refused Piece From Kept Work, and Exit-Zero Runs With No Report (`D-JL38`)

*Designer's decision from an operator request of 2026-11-28 (not an owner ruling; the owner may overturn any part of it); built in `3d56b735` and `6662c2e0`.*

1. **Operator retry of a refused writing piece restores kept work (`operatorRetryCandidate`, `keptPieceCandidate`, `ReplayRange`, `ensureNodeWorktree`).** When `tillr drain retry` supersedes a writing stage (`Access == "write"`) that ended in `RefusalFence` (`!e.Restart`) after earlier work was kept (`nodeBase != base` on the item frontier, or passed concurrent sibling `NodePinRef`s in that attempt), `operatorRetryCandidate` (`planItems` and `decide` in `plan.go`) restores that kept work via `keptPieceCandidate` ([`tools/tillr-drain/drain/retry_candidate.go`](../../tools/tillr-drain/drain/retry_candidate.go)):
   - It reads `base` (`ItemBaseSHAFile`, falling back to `e.BaseSHA`), `nodeBase` (`d.NodeBaseSHA`, falling back to `BaseSHAFile`), and `head` (`refs/tillr/runs/<run_id>`, falling back to `refs/tillr/items/<item_id>` or `e.HeadSHA`), requiring `base` to be an ancestor of `nodeBase` and `nodeBase` an ancestor of `head`. When the trunk tip `tip` has not moved past `base`, `RetryCandidate` is `Available: true` with `BaseSHA = base`, `HeadSHA = head`, and `WorkerSession` at `d.NodeIndex` with `NodeBaseSHA = nodeBase`, keeping both the earlier pieces (`base..nodeBase`) and any clean commit (`nodeBase..head`) of the refused piece while bounding its per-node scope check to `nodeBase..HEAD`.
   - When `tip` moved past `base`, `joinmerge.ReplayRange` ([`tools/tillr-drain/internal/joinmerge/replay.go`](../../tools/tillr-drain/internal/joinmerge/replay.go)) replays `base..nodeBase` onto `tip` without a worktree (`git merge-tree --write-tree` and `git commit-tree` using the repository's configured Git identity, preserving author dates, and filtering generated `PackMirrorModule` conflicts via `boundary`). When `base..nodeBase` replays cleanly to `replayedBase`, any commit `nodeBase..head` is replayed onto `replayedBase`: if clean (`replayedHead`), `BaseSHA = tip`, `HeadSHA = replayedHead`, and `NodeBaseSHA = replayedBase`; if only `nodeBase..head` conflicts, the earlier pieces' replayed work is kept (`BaseSHA = tip`, `HeadSHA = replayedBase`, `NodeBaseSHA = replayedBase`) and the refused piece's conflicting paths are noted in `retryCandidateBrief`. Any passed concurrent sibling `NodePinRef`s in the attempt are replayed onto `tip` under the same rule.
   - If the earlier pieces' kept work (`base..nodeBase` or a passed concurrent sibling's `NodePinRef`) cannot replay cleanly onto `tip`, `RetryCandidate` records `Available: false` and `ReplayConflict` (`ReplayedFrom`, `KeptBaseSHA`), clears `e` so `planItems` starts the item's workflow again at stage `0` with `ReplayConflict` recorded on the decision and rendered in `retryCandidateBrief`, while `LaneStager.Stage` (`stage.go`) skips restoring `ItemPinRef` onto a cold worktree whenever `len(ReplayConflict) > 0`.
   - For a concurrent writer (`isNodeCheckout` in `stage.go`), `ensureNodeWorktree` cuts the node worktree and `NodeLaneBranch` from `worktreeSpec.BaseSHA` when `!spec.Continue` (which holds `KeptHeadSHA`) and from the primary worktree's `HEAD` when `spec.Continue` holds, and `carryReturnedNodeInputs` (`worker_session.go`) records `node_reused` for passed predecessors `< d.NodeIndex` and any already-passed concurrent siblings in that attempt.
2. **An exit-zero agent run with no report settles as a `report-missing` refusal to its builder, and concurrent writers complete examination (`LogTail`, `RefusalReportMissing`, `settleNodeFormat`, `settleParallelWriters`).**
   - **No raw-log report substitution on agent runs:** When `rec.Backend != "command"` and `rec.ArtifactRefs` is non-empty, report reading inspects only `Kind == "report"` (`command` and in-process `join` runs continue to read `Kind == "log"`).
   - **`RefusalReportMissing` (`"report-missing"`) return to builder:** When a worker or workflow agent node (other than `evaluator_slot`, which keeps `D-JL20` `RefusalVerifyNoVerdict`, and design conflict or desk runs, which keep `D-JL9`) ends with `rec.State == run.StateExited`, `rec.ExitCode != nil && *rec.ExitCode == 0`, outside `AttemptInfrastructure`, with no accepted ending or landing call, and either `rec.ArtifactRefs` is non-empty without `Kind == "report"` or the report text is whitespace-only, settlement records `drain.refusal` with `step: "report-missing"` (`RefusalReportMissing` in `ReturnedCauses`, `ReturnedReasons`, and `ConcludingRefusals`, detail via `missingOutputDetail`). On a workflow node, `node_runs.outcome` is `'refused'`, `commandNodeHold` ([`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go)) returns `""` for `RefusalReportMissing`, `WorkerSession` retains the graph, `NodeIndex`, `BaseSHA`, `HeadSHA`, `NodeBaseSHA`, `Attempt`, and resumable session metadata, `abandonFromBase` / `pinLane` preserves an existing non-base `ItemPinRef` when `head == base`, and `markExamined` completes examination. A workflow node whose non-empty report has an absent or unrecognized `RESULT:` footer restarts at most once on that node (`restartUnreadWorkflowNode` / `restartUnreadParallelNode`, setting `UnreadReportRestart: true`), after which a repeat takes `RefusalReportMissing` ([Section 4.27](#427-provider-refused-turns-stopping-unreadable-report-restarts-and-parallel-reader-fault-races-d-jl39)), and an identical `report-missing` repeat escalates to `design` under `D-JL10`.
   - **Concurrent-writer examination completion:** `settleNodeFormat` defers successor advancement on `isParallelWriterDecision(d)` only inside `settleParallelWriters` (`d.Action == ActionSettleParallel` / `len(d.Parallel) > 0`). When `len(d.Parallel) == 0`, a passing concurrent writer runs `nextWorkflowNode` and `advanceNode` or `markExamined(ctx, d)`. In `settleParallelWriters`, when `!allPassed` and no replacement `nodeAdvancedKind` superseded `work.Decision.RunRequest.RunID`, settlement calls `markExamined(ctx, d)` before returning.
3. **Automatic continuation of pre-fix `"examination released run "` `settle-failed` holds (`releaseUnsettledExaminationFaults`).** In `observeAndSyncTrunk` (`heavy_loop.go`), the loop automatically clears active `ReasonSettleFailed` faults whose detail begins `"examination released run "` when the named workflow run is still unsettled and settles under rule 2, restoring `operatorRetryCandidate(d.ItemID, d.SupersedesRunID)` when a pre-fix bare retry run settles as `RefusalReportMissing`.

### 4.27 Provider-Refused Turns, Stopping Unreadable-Report Restarts, and Parallel-Reader Fault Races (`D-JL39`)

*Designer's decision from an operator request of 2026-11-28 (not an owner ruling; the owner may overturn any part of it); built in `ab4bfb37` and `3d56b735`.*

1. **A last turn that ended with a provider error is a failed run in `AttemptInfrastructure` (`EndProviderError`, `ProviderError`, `PiDialect`, `ClassifyAttempt`, `infrastructureWords`).**
   - In [`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go) and [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), `settledMonitor.observe` tracks the latest assistant turn in the current execution segment (reading from `streamOffset`, never a prior resumed segment). When the segment's last assistant message ends with `stopReason == "error"` (on `message`, `message_end`, `turn_end`, or the final assistant entry of `agent_end.messages`, or an `auto_retry_end` with `success == false` not followed by a non-error assistant message) and no parked landing-call offer was staged, `Exec` reports a failed run: `run.Record` sets `EndCause = EndProviderError` (`"provider-error"`), sets `ProviderError` to the provider's trimmed `errorMessage` (falling back to `finalError`, persisted on `run.finish`), and sets a non-zero `ExitCode` (`1` when the adapter process exited `0`). An earlier provider error recovered by a subsequent assistant turn in the same segment (`stopReason != "error"`) is cleared.
   - In [`tools/tillr-run/extract/dialects.go`](../../tools/tillr-run/extract/dialects.go), when `lastAssistant` has `stopReason == "error"`, `PiDialect` records `EndedInfo{Cause: "provider-error", Detail: <provider message>}` instead of `"[Pi's last assistant turn had no text or tool call.]"`.
   - In [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go), `ClassifyAttempt` returns `AttemptInfrastructure` whenever `rec.EndCause == run.EndProviderError` on every seat and backend. `piTransportError` (`design_transport_error.go`) applies to all seats and matches a final assistant message with `stopReason == "error"` even without `auto_retry_end`, and `infrastructureWords` ([`tools/tillr-drain/drain/infrastructure_hold.go`](../../tools/tillr-drain/drain/infrastructure_hold.go)) prefers `rec.ProviderError` so `backend-closed` (`D-JL24`, `D-JL25`) closes the backend with the provider's message (while a stated quota reset time keeps `backend-window` under `D-JL26`).
2. **Unreadable-report workflow node restarts stop structurally after one restart (`UnreadReportRestart`, `RefusalReportMissing`, `settleParallel`).** `restartUnreadWorkflowNode` (`workflow_failover.go`) and `restartUnreadParallelNode` (`parallel_failover.go`) set `UnreadReportRestart: true` on the replacement `Decision` (cleared on stage advance or new attempt; interrupted and infrastructure restarts leave it false). When a serial or parallel workflow agent node (other than `evaluator_slot` and design runs) with `d.UnreadReportRestart` - or a pre-fix `-restart` run whose predecessor on the same node exited `0` outside `AttemptInfrastructure` without a readable `RESULT:` footer - again exits `0` outside `AttemptInfrastructure` with no accepted ending, landing call, or readable `RESULT:` footer, settlement takes `D-JL38`'s `RefusalReportMissing` (`"report-missing"`) refusal route instead of restarting again. In `settleParallelReader` and `settleParallel` ([`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go)), `"refused"` ends that reader without allocating a replacement and completes collective settlement (`markExamined`).
3. **Parallel-reader bracket registration and open-fault guards (`activeBrackets`, `claimParallelReplacement`, `ReadItemFaults`).** `runParallel` keeps `l.activeBrackets` registered for the current primary `nodes[0].RunRequest.RunID` across replacements until the `launchRun` bracket closes; `claimParallelReplacement` refuses to claim a replacement whenever `work.Examining || work.Examiner != nil` or `ReadItemFaults(tx.Reader())` holds an open fault for `replacement.ItemID`; `runParallel` stops launching further replacements when `ReadItemFaults` holds an open fault for `d.ItemID`; and `findStageableRuns`, `recordDispatchStaged`, and `findLaunchableRuns` skip any item with an open `ReadItemFaults` entry.

### 4.28 Read-Only Step Worktree Boundary Refusals (`D-JL41`)

*Designer's decision from an operator request of 2026-11-29 (not an owner ruling; the owner may overturn any part of it); extends `D-JL10` alongside `pieceScopeReturn` in [`tools/tillr-drain/drain/verify_return.go`](../../tools/tillr-drain/drain/verify_return.go), built in `6ceb7f3b`.*

1. **First refusal returns to the same read-only agent step.** On a read-only agent stage (`stage.Kind == "agent"` and `effectiveAccess == "read_only"`), when `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) detects a worktree mutation (`head != nodeBase` or `strings.TrimSpace(dirty) != ""`) with no host-boundary or deny-list/outside-item-scope violation and `!readOnlyBoundaryReturnTo(d, stage)`, settlement records `node_runs.outcome = 'refused'` and `drain.refusal` with `step: RefusalFence`, `ReadOnlyEscape: true` on `refusalPayload` and `ReturnedEnding`, and a fresh-session `WorkerSession` at `d.Workflow`, `d.NodeIndex`, `BaseSHA: base`, `HeadSHA: nodeBase`, `NodeBaseSHA: nodeBase`, `Attempt: d.Attempt`, `SessionID: ""`. `commandNodeHold` ([`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go)) returns `""`, `returnedBrief` ([`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go)) names `stage.ID`, what it changed, and the preserved refs, and `plan.go` dispatches `stage` cleanly at `nodeBase` carrying passed prior and sibling nodes (`carryReturnedNodeInputs`). Read-only `command` nodes (`stage.Kind == "command"`), host-boundary violations, and deny-list/outside-item-scope escapes stay held immediately.
2. **Unauthorized commits and edits are preserved without advancing `refs/tillr/items/<item>`.** Before resetting the worktree hard to `nodeBase` and cleaning untracked files, `abandon` preserves dirty/untracked edits at `refs/tillr/preserved/<run_id>` (`preserveWorkFromBase`) and pins any unauthorized commit at `refs/tillr/runs/<run_id>` (`writeRunPin`), leaving `refs/tillr/items/<item_id>` at `nodeBase` (or unset when `nodeBase == base`) so prior writing stages `base..nodeBase` remain intact.
3. **Structural repeat hold without a count or clock.** When the returned run of `stage` (`readOnlyBoundaryReturnTo(d, stage)`) violates `read_only` again (on the same or a different path), settlement records `RefusalFence` without `ReadOnlyEscape` so `commandNodeHold` returns `ReasonBoundaryScopeEscape` (`"boundary-scope-escape"`), holding the item for the operator and naming both runs' preserved refs.
4. **Defense in depth beyond confinement.** Even with `f9dc3765` (`TILLR_ACCESS=read_only` shims and Linux read-only bind-mount confinement in [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go)), post-run `RefusalFence` covers uncommitted edits when only commits are blocked, confinement fallback hosts (`confinement.jsonl`), main-checkout targets, and non-confined read-only `command` nodes. Pinned by `TestReadOnlyBoundaryReturnAndRepeatHold` in [`tools/tillr-drain/drain/read_only_boundary_return_test.go`](../../tools/tillr-drain/drain/read_only_boundary_return_test.go) and `TestWorkflowReadOnlyEscapeStopsNextNode` in [`tools/tillr-drain/drain/workflow_loop_test.go`](../../tools/tillr-drain/drain/workflow_loop_test.go).

---

## 5. Core Boundary for External AutoQA (`D-JL7`)

AutoQA is a client of tillr, not a part of it. The `autoqa` actor kind, the `qa-verification` claim class, and the `autoqa` decider are refused on new writes (`actor-retired`); stored rows that carry them stay readable.

1. **Authority kind and client identity are two fields.** `actor_kind` (`mechanical`, `agent`, or `human`) names the rule the store checks; `actor` names who ran, such as `autoqa/<suite>`. The item page shows both.
2. **An external client uses four existing faces only** ([the AutoQA design](../design/tillr-autoqa.md)):
   - file an item with `tillr item apply`;
   - record a deterministic result with `tillr item verdict record` as `mechanical` and `verification-only`;
   - record an agent's review tied to the selected workflow's judging step;
   - escalate with `tillr item mail send` or a move to `blocked` on the owner.

---

## 6. The judge is a step in the flow

**Owner ruling, 2026-11-20: a judge is a step of the workflow that judges by that step's rulebook. Nothing is granted, and nothing expires.** There is no grant table, no grant command, and no hold for an absent grant.

### Rulebook and its enforcement

The rulebook is the selected workflow definition in `config/tillr/workflows/` and its expanded graph, the judging step's instructions and inputs, and each criterion's stored class. A selected graph is persisted; editing the source does not rewrite it.

- **An evaluator stage carries a non-empty `judge_classes` list** drawn from `verification-only`, `red-gate-triage`, and `direction`; `owner-only` is rejected. The shipped evaluators list only `verification-only`. A class is added by a reviewed change to the workflow definition, never by a request, a policy, model output, or a clock.
- **The evaluator is read-only, required, and after every writer.**
- **Intake binds the verdict** to the persisted selection, the evaluator node, the item, and the exact candidate head and tree, and checks that the class is in `judge_classes` and matches the stored class. Dry-run and write intake, `tillr item verdict record`, and `tillr item judge` enforce the same rule.
- **A missing or incompatible judging step is a definition fault** naming the workflow and class, never a request to the owner. No verdict is invented when the evaluator does not answer.
- **A passed evaluator receipt survives the gate and the landing** without rejudging ([landing principles](../design/landing-principles.md)).
- **No-slot workflows.** A workflow without an evaluator is judged by an agent only when the item asks with `judge="agent"`; that request is materialized as a read-only review evaluator in the selected graph before dispatch. An agent verdict with no judging step behind it is refused.

### Stores that hold grant rows

A store holding an `item_grants` table is migrated once, atomically: the rows are archived as inert data in one event, the table is dropped, and stored `item.grant` and `item.verdict` events stay readable byte for byte (`archiveJudgeGrants` in [`tools/tillr-item/schema/migrations.go`](../../tools/tillr-item/schema/migrations.go)). No criterion is reclassified or rejudged.

---

## 7. Named Lifecycle Invariants

Four lifecycle invariants are cited by name from other documents and from `tillr-loop` error messages:

### Hold an item that still owes an owner's ruling

An item whose only unmet criterion is the owner's gains nothing from a worker. The planner holds it as `owner-only-owed` before any lane is leased, and the waiting view names the owner and the owed criterion.

### Prevent a failed landing from freezing the item's criteria

A landing that did not take is recorded against the run like a failed gate, and the item's criteria are left alone (`composeVerdict` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) refuses any `--verdict` other than `pass` or `pass-inherited`).

### Prevent landed and resolved states without their evidence

`landed` claims this item's work is on the trunk; `resolved-elsewhere` claims something else satisfied it. The store asks for the evidence.

- **The rules cover every write** that changes a stored item's state to either: `tillr item state`, the library calls behind it, and `tillr item apply` on an existing item. A record that creates an item already in a finished state is an import and is accepted.
- **A landing record** is a row of the lander's `landings` table naming the item. A store without that table holds none, and the move is refused as `landed-receipt-missing`.
- **A reverted landing is not evidence.** When the full suite proves a landing broke the trunk and tillr reverts it, the loop returns the item from `landed` to `in-queue` with a reason and an actor (`ReturnLanded`). Only a record whose event follows that return is current.
- **An item whose workflow ends without a commit** (`requires_candidate: no_commit`) has no landing record. The loop records its criteria `done` and appends a `drain.graph-completed` event naming the item, which is its receipt.
- **A change the trunk already carries** is resolved with `commit:<sha>`. If that is refused as `already-landed`, the item is moved to `landed`.

<a id="return-a-design-runs-gate-refusal-to-its-own-session"></a>

### Route design gate refusals back to the same session

**Owner ruling, 2026-11-17:** a gate refusal of a design commit is feedback, not a failed design run. The failing checks and their output return to the session that wrote the commit, without a retry limit, and each revised commit passes the same checks as any design answer. A killed design run resumes its recorded session when available; otherwise a fresh one starts and the conflict says why ([Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9), [the designer sessions reference](./tillr-designer-sessions.md#the-desk)).

---

## Decision Ledger

A row dated "owner" is the owner's ruling. Every other row is the designer's decision (or an open-question gate settlement), which the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-JL5"></a>[`OQ-JL5`](#OQ-JL5) | **Settled under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) by the 2026-11-20 no-fallback ruling (`R-BP2`) and [`OQ-OD3`](../design/operator-decisions-inside-tillr.md#OQ-OD3) (Option A; owner may overturn).** Stop automatic escalation to a stronger model on a `seat` obstacle; route the task to the `design` seat to plan or split the work instead. | 2026-12-02, open-question gate | [Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) | ✅ (`3ec96100`) |
| <a id="D-JL1"></a>`D-JL1` | A judge runs after the writers and before the gate. One intake checks its file, the drain stamps the judge's identity, and `done` verdicts are recorded only after the landing. Amended by `D-JL42` (2026-12-18, on the owner's ruling) to add the `accept-partial` outcome. | 2026-11-14, designer | [Section 2.1](#21-topology-relative-to-gate-and-land-d-jl1), [Section 2.3](#23-accepting-part-of-a-candidate-accept-partial-d-jl42) | ✅ (amendment not built) |
| <a id="D-JL2"></a>`D-JL2` | No second judge runs after the gate when a workflow has an evaluator. The claim class is stored on the criterion; a mechanical actor retires only `verification-only`, and `owner-only` is retired by a person. | 2026-11-14, designer | [Section 2.2](#22-when-generic-judging-survives---and-closing-the-mechanical-stamp-hole-d-jl2) | ✅ |
| <a id="D-JL3"></a>`D-JL3` | `in-progress` is not a stored state. Six stored states say what the owner wants; `working` is derived. | 2026-11-14, designer | [Section 3.1](#31-stored-owner-disposition-vs-derived-execution-projection-d-jl3) | ✅ |
| <a id="D-JL4"></a>`D-JL4` | Each move between stored states has a checked precondition, a landing wins over a close, and a failed attempt waits under a derived reason. | 2026-11-14, designer | [Section 3.2](#32-transition-preconditions-and-attempt-holds-d-jl4) | ✅ |
| <a id="D-JL5"></a>`D-JL5` | An attempt that did not land writes no criterion verdict. | 2026-11-14, designer | [Section 4.1](#41-attempt-outcomes-are-not-criterion-verdicts-d-jl5) | ✅ |
| <a id="D-JL6"></a>`D-JL6` | A failed item is worked again under its own id and is never cloned. | 2026-11-14, designer | [Section 4.2](#42-sending-a-failed-item-again-under-its-own-id-d-jl6-d-jl8) | ✅ |
| <a id="D-JL7"></a>`D-JL7` | The store has no AutoQA vocabulary; an external client uses the ordinary verdict kinds and is named in `actor`. Replaces `D-AQA1`. | 2026-11-14, designer | [Section 5](#5-core-boundary-for-external-autoqa-d-jl7) | ✅ |
| <a id="OQ-JL1"></a>[`OQ-JL1`](#OQ-JL1) | A single-node item whose criteria are all test-checkable is retired mechanically when the gate and the landing succeed. An agent judge runs only where a workflow or the item asks. For code landings this is overridden by the owner's review requirement of 2026-11-18 ([the diff-review design](../design/tillr-diff-review.md#decision-ledger)). **Rejected:** an agent judge on every item. | 2026-11-15, designer | [Section 2.2](#22-when-generic-judging-survives---and-closing-the-mechanical-stamp-hole-d-jl2) | ✅ |
| <a id="OQ-JL2"></a>[`OQ-JL2`](#OQ-JL2) | The store refuses a judge that shares a run or a session with the writer. Whether the judge uses a different model is backend policy. **Rejected:** refusing a verdict on a shared model route, which would stop every judged item on a one-route setup. | 2026-11-15, designer | [Section 2.1](#21-topology-relative-to-gate-and-land-d-jl1) | ✅ |
| <a id="OQ-JL3"></a>[`OQ-JL3`](#OQ-JL3) | Withdrawn: `D-JL10` rules that no count routes a worker's endings. | 2026-11-17, owner | [Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10) | - |
| <a id="D-JL8"></a>`D-JL8` | A criterion's class is declared in its block with `claims`; an item asks for an agent judge with `judge="agent"`. No `tillr drain rework` command. | 2026-11-16, designer | [Section 4.2](#42-sending-a-failed-item-again-under-its-own-id-d-jl6-d-jl8) | ✅ |
| <a id="D-JL9"></a>`D-JL9` | A design run's ending is never counted and nothing is re-dispatched because an input changed. An item reaches the owner only by an objection naming the owner. **Rejected:** a re-raise per input change; handing a second unanswered design run to the owner by count. | 2026-11-17, owner | [Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9) | ✅ |
| <a id="D-JL10"></a>`D-JL10` | No count of worker endings routes anything and nothing re-runs because a hash changed. Every refusal returns to the worker with evidence; only an identical repeat goes to the design seat. The verifier-repeat hold is the designer's. **Rejected:** bounded re-admission, a `conflict-exhausted` hold, any numeric threshold. *Narrowed for `split-closing-extend` by the owner's 2026-12-18 ruling ([`OQ-SP3`](../design/tillr-item-split.md#OQ-SP3), mechanism [`D-SP20`](../design/tillr-item-split.md#D-SP20)): a bounded 3-refusal retry circuit breaker and cumulative refusal history prevent indefinite schema-validation loops on `split-closing-extend`.* | 2026-11-17, owner; narrowed 2026-12-18, owner ([`OQ-SP3`](../design/tillr-item-split.md#OQ-SP3)) | [Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10) | ✅ (amendment not built) |
| <a id="D-JL11"></a>`D-JL11` | A worker run ends with its commit or a named obstacle of a closed set of kinds. `fence` is not a kind; `RESULT: failed` is a missing output. The principle is the owner's; the kinds, fields and routes are the designer's. **Rejected:** "stop and report" conditions; a direct owner hold from a worker; escalation by count or timer. | 2026-11-18, owner | [Section 4.5](#45-what-a-worker-may-end-with-d-jl11) | ✅ (`0b93367d`, `9725b59f`) |
| <a id="OQ-JL4"></a>[`OQ-JL4`](#OQ-JL4) | A design run's objection names `build` or `owner`; any other name is read as none. The set widens only with [the graph design's next actors](../design/tillr-graph-is-the-path.md#33-endings). | 2026-11-18, designer | [Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9) | ✅ |
| <a id="D-JL12"></a>`D-JL12` | The second identical landing conflict in a retry cycle discards the candidate and restarts the workflow from the current trunk; a further conflict parks the item for the operator. **Rejected:** parking on the second conflict; another conflict-fix run. | 2026-11-20, owner | [Section 4.4](#44-how-a-worker-runs-ending-moves-its-item-d-jl10) | ✅ |
| <a id="D-JL13"></a>`D-JL13` | Held work is saved under a drain-owned ref, the lane is released in the same pass, and the work is restaged on the next lane. A lane is kept only where the work cannot be restored, with the reason reported. The goal is the owner's; the mechanism is the designer's. | 2026-11-19, owner | [Section 4.6](#46-a-held-item-never-occupies-a-lane-d-jl13) | ✅ |
| <a id="D-JL14"></a>`D-JL14` | Offered commits are pinned at once; an item's next node may use its own candidate's lane; an unlaunched claim is retracted in full; every hold names a mover. | 2026-11-20, designer | [Section 4.7](#47-offered-commits-own-candidate-lanes-unlaunched-claims-and-named-hold-movers-d-jl14) | ✅ |
| <a id="D-JL15"></a>`D-JL15` | Fork or repository delivery is decided in planning and execution, never at filing. A worker never delivers a fork itself. Owner ruling, 2026-11-19: *"There should not be a way to mis-file an item such that it leads to bad downstream work. That should be decided later in the process."* | 2026-11-19, owner | [Section 4.8](#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15) | ✅ (`0b93367d`, `9725b59f`) |
| <a id="D-JL16"></a>`D-JL16` | A live trunk fixer finishes when a rerun passes its check, and lands any commit it produces; a resolved fixer's runs are settled. Narrowed by `D-JL36`. | 2026-11-20, owner | [Section 4.9](#49-keeping-a-live-trunk-fixers-work-when-a-rerun-passes-d-jl16) | ✅ |
| <a id="D-JL17"></a>`D-JL17` | Run IDs are bounded; one item's staging failure holds that item; an adapter's refusal of a brief holds the item and closes no backend. **Rejected:** an attempt limit. | 2026-11-19, owner | [Section 4.10](#410-bounded-run-ids-per-item-staging-holds-and-adapter-preflight-refusals-d-jl17) | ✅ |
| <a id="D-JL18"></a>`D-JL18` | Starts are decided at once from a background-maintained view and claimed in one short transaction; a re-rank never cancels a decided start. No fixed latency target. | 2026-11-20, owner | [Section 4.11](#411-instant-start-decisions-from-a-background-maintained-queue-view-d-jl18) | ✅ |
| <a id="D-JL19"></a>`D-JL19` | Every design-seat brief states the provenance rule. | 2026-11-20, designer | [Section 4.3](#43-how-a-design-runs-ending-moves-its-conflict-d-jl9) | ✅ |
| <a id="D-JL20"></a>`D-JL20` | A verify run that wrote no verdict is recorded as such and resumes at verify; every gate refusal has detail. | 2026-11-20, designer | [Section 4.12](#412-verify-exits-without-a-verdict-gate-refusals-without-detail-d-jl20) | ✅ |
| <a id="D-JL21"></a>`D-JL21` | The attempt number counts redispatches backed by a run; refusal tallies are shown per kind; neither routes anything. **Rejected:** a cap or reset. | 2026-11-21, designer | [Section 4.13](#413-what-the-attempt-number-and-refusal-counts-tell-the-operator-d-jl21) | ✅ |
| <a id="D-JL22"></a>`D-JL22` | A restart claim without a start is not a running node; it is retracted under `D-JL14`. | 2026-11-20, designer | [Section 4.14](#414-when-a-workflow-restart-is-claimed-but-never-starts-d-jl22) | ✅ |
| <a id="D-JL23"></a>`D-JL23` | A reverted landing is a record of the original run, not grounds to refuse a close or sweep rework pins. | 2026-11-20, designer | [Section 3.2](#32-transition-preconditions-and-attempt-holds-d-jl4) | ✅ |
| <a id="D-JL24"></a>`D-JL24` | No failover and no preference walk. An infrastructure ending holds the item on its own backend until evidence reopens it. The principle is the owner's; the mechanism is the designer's. Replaces `D-CB3` of [the Claude backend reference](./tillr-claude-backend.md#why-its-this-way). **Rejected:** a walk behind a switch; a re-run without evidence; a failure count. | 2026-11-20, owner | [Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) | ✅ |
| <a id="D-JL25"></a>`D-JL25` | A backend or judge that cannot run is an alarm: derived, shown first, testable through `tillr view alarms`. The loop keeps running. **Rejected:** a quiet wait for a quota window; a stored alarm. | 2026-11-20, owner | [Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) | ✅ |
| <a id="D-JL26"></a>`D-JL26` | Within one policy file, a quota-refused run waits for its own backend's window. Multi-profile `--profiles` switching is governed separately by `R-QPS1` ([`tillr-quota-profile-switching.md`](./tillr-quota-profile-switching.md#why-its-this-way), `37dc7d0a`, `52496df7`). Replaces `D-CB4` of [the Claude backend reference](./tillr-claude-backend.md#why-its-this-way). | 2026-11-20, designer | [Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) | ✅ |
| <a id="D-JL27"></a>`D-JL27` | A change waiting for a judge under an alarm keeps its lane. | 2026-11-20, designer | [Section 4.15](#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) | ✅ |
| <a id="D-JL28"></a>`D-JL28` | The judge is a step in the flow and follows its rulebook; no grant is issued or expires. The `judge_classes` field and the store migration are the designer's. | 2026-11-20, owner | [Section 6](#6-the-judge-is-a-step-in-the-flow) | ✅ |
| <a id="D-JL29"></a>`D-JL29` | An operator retry is recorded as `operator-retry` and, when it waits, names each lane and its holder. The JSON reason stays `no-lane`. | 2026-11-21, designer | [Section 4.16](#416-an-operator-retry-that-waits-for-a-lane-says-so-d-jl29) | ✅ |
| <a id="D-JL30"></a>`D-JL30` | A backend wait holds a lane only for work in it. **Rejected:** a timed release; another backend. | 2026-11-21, designer | [Section 4.17](#417-a-backend-wait-holds-a-lane-only-for-work-that-is-in-it-d-jl30) | ✅ |
| <a id="D-JL31"></a>`D-JL31` | A fork piece's brief states the one write scope staging enforces. **Rejected:** widening the item's fence; a retry reason; another seat. | 2026-11-21, designer | [Section 4.18](#418-a-fork-pieces-brief-states-the-write-scope-that-staging-enforces-d-jl31) | ✅ |
| <a id="D-JL32"></a>`D-JL32` | A worker returned by a design answer is staged on a commit containing the answer; landing-conflict routing is unchanged. **Rejected:** a limit on design answers. | 2026-11-21, designer | [Section 4.19](#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32) | ✅ (`5522d9d5`) |
| <a id="D-JL33"></a>`D-JL33` | Leftover work in a lane is an alert, never swept automatically. The principle is the owner's (2026-11-21: *"It seems to me that this sweeper should actually be part of tiller watch because this should just be an alert that there's work left over. You can like then manually clean it and file the root cause, but there should not just be like work left over at a random time."*), and the mechanism is the designer's. | 2026-11-21, owner | [Section 4.20](#420-leftover-work-in-a-lane-is-an-alert-never-an-automatic-sweeper-d-jl33) | ✅ (`9a154b4d`, `e1b7cf26`; ended-item reclamation is tracked in [`tillr-ended-item-saves.md`](../design/tillr-ended-item-saves.md)) |
| <a id="D-JL34"></a>`D-JL34` | `no_change` on `planned-build@v1` ends an investigation that finds nothing to change, after `verify` checks it (reconciled and extended to `work-then-judge@v1` by [`D-JL43`](#D-JL43)). **Rejected:** a separate workflow; `commit_optional`; closing without `verify`. | 2026-11-22, designer | [Section 4.21](#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34) | ✅ |
| <a id="D-JL35"></a>`D-JL35` | Post-verdict replay is scoped to the named failing Go tests and waits as `gate-replay`. **Rejected:** a re-examination timer; keeping the lane across replay. | 2026-11-23, designer | [Section 4.22](#422-post-verdict-gate-failure-replay-never-reports-run-live-or-runs-whole-tree-go-tests-d-jl35) | ✅ |
| <a id="D-JL36"></a>`D-JL36` | A later green proof resolves a fixer whose finished candidate waits to gate; a same-commit rerun keeps `D-JL16`. | 2026-11-23, designer | [Section 4.23](#423-a-later-green-proof-resolves-a-trunk-fixer-whose-worker-has-finished-and-whose-candidate-waits-to-gate-d-jl36) | ✅ |
| <a id="D-JL37"></a>`D-JL37` | Designer's decision from an operator request (the owner may overturn it): every fork-checkout staging refusal and repeated-unchanged staging hold takes the `stage-failed` path (`drain.item-fault`, `drain-item-fault` alert, `why` showing held for the operator with `run <run_id>`), and `tillr drain retry` accepts the unstarted `run_id` named in an active `stage-failed` hold (`drain.retry.stage`, clearing `stage-failed` without writing a `retries` row). **Rejected:** holding uncommitted-work fork refusals or repeated staging failures only in memory (`staging-failed: <lane>`); rejecting the `run_id` named in an active `stage-failed` hold at `tillr drain retry`. | 2026-11-25, designer | [Section 4.25](#425-every-staging-refusal-held-for-the-operator-uses-stage-failed-and-accepts-tillr-drain-retry-d-jl37) | ✅ (`6fe99905`) |
| <a id="D-JL38"></a>`D-JL38` | Designer's decision from an operator request answering a build conflict (not an owner ruling; the owner may overturn any part of it): (1) an operator retry of a `RefusalFence`-refused workflow writing piece restores kept work (`operatorRetryCandidate` / `keptPieceCandidate`), replaying `base..nodeBase` (and `nodeBase..head`, plus any passed concurrent sibling `NodePinRef`s) onto moved trunk via `joinmerge.ReplayRange` - or returning to stage `0` with `ReplayConflict` recorded when earlier pieces cannot replay cleanly - while `ensureNodeWorktree` cuts concurrent-writer node checkouts from `worktreeSpec.BaseSHA` / primary `HEAD` and `carryReturnedNodeInputs` carries passed prior/sibling nodes; (2) agent runs (`Backend != "command"`) never fall back from a missing `Kind == "report"` artifact to `Kind == "log"`, exit-zero runs without a report settle immediately as `RefusalReportMissing` (`"report-missing"`) returning to their builder (`pinLane` preserving non-base `ItemPinRef` when `head == base`) while non-empty reports lacking a recognized `RESULT:` footer restart at most once on that node before also taking `RefusalReportMissing` (`D-JL39`), and single-dispatched or non-passing concurrent writers complete examination (`advanceNode` or `markExamined`) rather than hitting `settle-failed`; (3) `observeAndSyncTrunk` auto-clears pre-fix `"examination released run "` `settle-failed` faults and restores `operatorRetryCandidate(d.ItemID, d.SupersedesRunID)` when a pre-fix bare retry run settles as `RefusalReportMissing`. **Rejected:** staging a retried late piece or its node branch on bare trunk; substituting `Kind == "log"` for a missing `report` artifact; restarting an exit-zero no-report run via `restartUnreadWorkflowNode`, restarting an unreadable-report node more than once, or leaving a concurrent writer as `settle-failed`; requiring another operator command after an already-recorded retry. | 2026-11-28, designer | [Section 4.26](#426-operator-retry-of-a-refused-piece-from-kept-work-and-exit-zero-runs-with-no-report-d-jl38) | ✅ (`3d56b735`, `6662c2e0`) |
| <a id="D-JL39"></a>`D-JL39` | Designer's decision from an operator request answering a build conflict (not an owner ruling; the owner may overturn any part of it): (1) when a Pi segment's last assistant turn ends with `stopReason == "error"` (and no parked landing-call offer was staged), `tillr-run` reports a failed run (`EndCause = "provider-error"`, `ProviderError` set to the provider's message, non-zero `ExitCode`, `PiDialect` recording `EndedInfo` instead of the no-text/tool-call placeholder), and `ClassifyAttempt` / `piTransportError` / `infrastructureWords` classify it as `AttemptInfrastructure` on every seat with the provider's message as cause so `backend-closed` (`D-JL24`, `D-JL25`) closes the backend and holds the item on it; (2) `restartUnreadWorkflowNode` and `restartUnreadParallelNode` mark `UnreadReportRestart: true`, and any already-restarted node run that again exits `0` outside `AttemptInfrastructure` without an accepted ending or readable `RESULT:` footer settles as `RefusalReportMissing` (`"report-missing"`, with `"refused"` ending parallel-reader replacement and collective settlement) instead of restarting again; (3) `runParallel` keeps `activeBrackets` registered across primary-reader (`nodes[0]`) replacements, `claimParallelReplacement` refuses claims while `work.Examining || work.Examiner != nil` or `ReadItemFaults` is open, and `runParallel`, `findStageableRuns`, `recordDispatchStaged`, and `findLaunchableRuns` stop on open `ReadItemFaults` entries. **Rejected:** exiting `0` with `"[Pi's last assistant turn had no text or tool call.]"` on a final provider error; restricting `piTransportError` to `design` or requiring `auto_retry_end`; a count or timer cap on unreadable-report restarts; leaving `nodes[0]` replacements outside `activeBrackets` or continuing replacements/launches under an open item fault. | 2026-11-28, designer | [Section 4.27](#427-provider-refused-turns-stopping-unreadable-report-restarts-and-parallel-reader-fault-races-d-jl39) | ✅ (`ab4bfb37`, `3d56b735`) |
| <a id="D-JL40"></a>`D-JL40` | **Designer's decision; the owner may overturn this.** Carry out `D-JL15`'s `delivery` obstacle across `tillr-run` and `tillr-drain`: `OBSTACLE: delivery` requires `FORK: <name>` (one bare fork token) in footer and `obstacle`-tool forms; `tillr-drain` validates `FORK` against `DeliveryCatalog` (`bin/pi-forks.list`), returning `RefusalNoOp` to the same session when unknown, when no fork catalog exists, when already staged on that fork, or on generated repair items; both `routeObstacle` (ahead of the `requestWordsFor` bypass) and `settleNodeFormat` on writing workflow nodes (`classify -> work` and `planned-build@v1`) restage valid `delivery` obstacles onto `<name>` by recording `drain.delivery-decision` (`"fork"` when clean at base, or `"both"` after preserving repository edits under `refs/tillr/preserved/<run>`), clearing repository `judge_graph` selections, and clearing the repository session ID so the fork worker starts in `.forks/<name>`. **Rejected:** routing workflow-node or filed-request `delivery` obstacles to a design conflict; resuming a repository-cwd transcript inside `.forks/<name>`. | 2026-11-28, designer | [Section 4.8](#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15) | ✅ (`0b93367d`, `9725b59f`) |
| <a id="D-JL41"></a>`D-JL41` | **Designer's decision from an operator request (not an owner ruling; the owner may overturn any part of it).** On a read-only agent stage (`stage.Kind == "agent"`, `effectiveAccess == "read_only"`), a first worktree boundary refusal (`head != nodeBase` or `dirty != ""`, with no host-boundary or deny-list/outside-item-scope violation) returns automatically to the same read-only step in a fresh session with the refusal named (`RefusalFence` with `ReadOnlyEscape: true`, `WorkerSession` at `d.NodeIndex` and `nodeBase`, `commandNodeHold` returning `""`); any unauthorized commit is pinned at `refs/tillr/runs/<run>` and dirty edits at `refs/tillr/preserved/<run>` without advancing `refs/tillr/items/<item>`, and the worktree resets cleanly to `nodeBase` (preserving prior writing stages `base..nodeBase`). A repeat on that returned run is ended structurally without a count or a clock by `readOnlyBoundaryReturnTo(d, stage)` - recording `RefusalFence` without `ReadOnlyEscape` so the item holds on `boundary-scope-escape` for the operator - while read-only `command` nodes, host-boundary violations, and deny-list escapes continue to hold immediately. Post-run refusal cases still remain even after commit prevention (`f9dc3765`) for uncommitted edits when only commits are blocked, confinement fallback hosts (`confinement.jsonl`, `!linux`, or restricted Linux), main-checkout targets, and non-confined read-only `command` nodes. Pinned by `TestReadOnlyBoundaryReturnAndRepeatHold` in `tools/tillr-drain/drain/read_only_boundary_return_test.go`. **Rejected:** holding a first read-only agent worktree violation on `boundary-scope-escape`; a retry counter or timer; advancing `refs/tillr/items/<item>` to the unauthorized commit; returning a read-only `command` node; routing a repeat to `plan` or `design`. | 2026-12-01, designer | [Section 4.28](#428-read-only-step-worktree-boundary-refusals-d-jl41) | ✅ (`6ceb7f3b`) |
| <a id="D-JL42"></a>`D-JL42` | The principle is the owner's ruling of 2026-12-18: *"Approved - amend D-JL1 in docs/reference/tillr-judge-and-lifecycle.md to define ACCEPT-PARTIAL incremental landing with verified partial progress and remaining-work follow-up filing."* **The mechanism is the designer's decision, from an operator request; the owner may overturn it.** The judge file gets `outcome: "accept-partial"` (`OutcomeAcceptPartial`) and `remaining` (`[]PartialRemaining`). `CheckJudge`/`RecordJudge` accept it only on a filed request on the build seat (`request_words`, no `item_splits` parent, empty `body_ref`, seat `""`/`"build"`), Git candidate with tree changes (`len(ChangedPaths) > 0` or `CandidateChanged`), no `defective`/`blocked` verdict, no `"regression"` or `"unasked-change"` finding on any entry, no findings on `done` entries and only `gap` findings on `not-done` entries, the three whole-diff checks `CheckJudge` applies to `pass` (no top-level `DiffFinding`, `examined` present with `examined.whole == true` and no unexamined paths regardless of `LandingReview`, every shim bypass acknowledged via `checkShimBypassReview` translated to `"accept-partial-shim-bypass"`) without its every-verdict-`done` check, `c1`–`c4` and checklist-locked criteria `done` plus at least one non-standard, non-checklist criterion `done`, every `not-done` criterion listed in `remaining` with `normalizeFindingLocator`-valid `paths`, and the exact follow-up `RequestFiling` passing `normalizeRequest` pre-gate (built by the same helper `RecordJudge` files with, using `o.Landed` or a 64-character SHA placeholder, and refused with `"accept-partial-remaining"` otherwise, so post-land filing cannot hit `"words-too-large"`, `"too-many-criteria"` for more than `MaxRequestFilerCriteria` moved criteria, or any other `normalizeRequest` refusal); `isJudgeFormRejection` adds only the twelve `accept-partial-*` intake refusal rules (including `"accept-partial-shim-bypass"`) as judge form rejections eligible to resume under `judgeCandidate`'s existing `seenErrors`/session/lane-tip guards, leaving ordinary `pass` handling of `"shim-bypass-review"` unchanged. `judgeCandidate` sets `JudgeOptions.CandidateChanged = len(candidateChangedPaths(ctx, c)) > 0` for Git candidates (leaving `JudgeOptions.ChangedPaths` untouched so `pass` and `fail` drain behavior does not change), and both `judgeCandidate` and the empty-`EvaluatorBinding` legacy-receipt recheck branch of `checkJudgeForLanding` route `accept-partial` through the single gate and landing (bound receipts already pass `checkJudgeForLanding` by validating evaluator binding, amendment, and edit revision without re-calling `CheckJudge`); `RecordJudge` checks `(item_id, landed_sha)` in `request_partial_followups` before `CheckJudge` for idempotent replay (since moved rows are deleted on first landing), and on first landing writes `done` verdicts only, inserts one new build-seat follow-up directly via `normalizeRequest` + `ensureRequestWordsNonUnique` + fresh unique `item_id` allocation + `insertRequest` (`BlockedBy: nil`, bypassing external-filing `FileRequest` `findOpenByDedupKey` and `words_hash` collisions while `request_partial_followups` owns `(item_id, landed_sha)` idempotency), records moved criteria in `request_criterion_replacements` and deletes them from `item_criteria`, and `SetState` moves the item to `landed`. Implementation design: [`accept-partial-landing.md`](../design/accept-partial-landing.md). **Rejected:** keeping the item open across a second landing (breaks [`OQ-IG1`](./tillr-item-graphs.md#why-its-this-way)); sending the remaining work through the design seat; downgrading a refused `accept-partial` to `pass` or `fail`; accepting it on an item with a document block or on a filed request whose seat is not `build`; checking finding kinds only on `not-done` verdicts while ignoring the top-level diff findings; checking `c5` numerically instead of excluding `item_checklist_criteria`; blocking the follow-up on the already-landing original; running `CheckJudge` ahead of the replay lookup on an already-landed `(item_id, landed_sha)`; accepting a partial file pre-gate whose follow-up filing `normalizeRequest` would refuse (formatted words over `MaxIdeaWords`, more than `MaxRequestFilerCriteria` moved criteria); raising or bypassing the filer-criteria cap for follow-ups; splitting the moved criteria across several follow-ups (one landing files exactly one follow-up); populating `JudgeOptions.ChangedPaths` for all Git candidates in `judgeCandidate` (alters unrelated `fail` intake); adding `"shim-bypass-review"` to `isJudgeFormRejection` (alters ordinary `pass` retry behavior); routing post-land follow-up creation through `FileRequest`'s external-filing `findOpenByDedupKey`/`words_hash` lookups (risks `request-differs`, `request-closed`, or binding to an unrelated open item). | 2026-12-18 (updated 2026-12-20), owner (principle) / designer (mechanism) | [Section 2.3](#23-accepting-part-of-a-candidate-accept-partial-d-jl42) | - |
| <a id="D-JL43"></a>`D-JL43` | **Designer's decision from a filed request; not an owner ruling, and the owner may overturn it.** Extend `no_change` eligibility and verified clean closure (`allowsNoChangeDecision` in `tools/tillr-drain/drain/workflow.go`, `tools/tillr-drain/drain/stage.go`) to `work-then-judge@v1` and `work-then-judge-long@v1` `work` stages (`stage.ID == "work"`, `stage.Kind == "" || stage.Kind == "agent"`, `stage.Access == "write"`, keeping all existing exclusions), reconciling Section 4.21 with `single-worker@v1` `work` and `planned-build@v1` `plan` on HEAD. Preserve owner ruling [`D-LC12`](./tillr-landing-call.md#D-LC12) and Rule `T5` / `D-OD6` / `D-JL34`: `land` still refuses `HEAD == base` and never accepts `no_change`; `no_change` suspends briefly for independent verification by `work-then-judge@v1`'s read-only `review`-seat `judge` stage (which receives the recorded `attemptNoChangeFinding` in its brief via `LaneStager.workflowNodeBrief` with independent-reproduction instructions). On `judge` approval, `finishWorkflow` (`tools/tillr-drain/drain/workflow_exit.go`) verifies clean `head == base` and calls `completeNoChangeExit` (`tools/tillr-drain/drain/workflow_exit_record.go`) attributing `JudgeRun` and `closedBy` to the `judge` run (`rec.RunID`), closing the item (`state: "closed"`, `"no_change: ..."`) and silently closing the open `no_change` call (`closed-no-change`, plus `settleBlockingLandingCall`) with no gate or lander run. On `judge` rejection (`judgeRejected` in `workflow.go`), attach writers (`attachWorkflowCandidateWriters`) and the producing `work` node's `WorkerSession` so `RefusalVerifyNotDone` delivers `ANSWER: refused` (`stage: judge`) to the parked `no_change` call via `answerLandingRefusal`. Update `tools/tillr-run/extract/report.go` to format valid `tool: "no_change"` offers as `RESULT: no_change` reports without altering `land`, gate verdicts, or real-commit landing. **Rejected:** self-closing an item directly from a worker's `land` or `no_change` call without independent `judge` verification; overloading `land` to accept `no_change`; short-circuiting `work-then-judge@v1` through `judgeCandidate` where non-`"agent"` `judge_mode` would skip verification. | 2026-12-22, designer (from filed request) | [Section 4.21](#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34) | - (filed) |
