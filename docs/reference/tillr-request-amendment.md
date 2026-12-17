---
title: "Request amendment and in-place open-item editing"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 2107a1b865db213049fe5ca16885fd2a29306eac
covers:
  - config/tillr/request-flaws.json
  - tools/tillr-item/item/amendment.go
  - tools/tillr-item/item/amendment_left_undone.go
  - tools/tillr-item/item/amendment_deferral.go
  - tools/tillr-item/item/edit.go
  - tools/tillr-item/item/deny_list.go
  - tools/tillr-item/item/request.go
  - tools/tillr-item/item/verdict.go
  - tools/tillr-item/item/judge.go
  - tools/tillr-item/item/show.go
  - tools/tillr-item/amend_call.go
  - tools/tillr-item/release_deferred.go
  - tools/tillr-drain/internal/amendment/
  - tools/tillr-drain/drain/amendment_bridge.go
  - tools/tillr-drain/drain/verify_return.go
  - tools/tillr-drain/drain/split.go
  - tools/tillr-drain/drain/judge.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-view/serve.go
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
tags:
  - tillr
  - drain
  - request
  - amendment
  - editing
  - design-seat
  - verify
  - reference
summary: "How tillr amends flawed filed requests via append-only design-seat amendments, defers cases to transactional follow-ups, handles worker left-undone lists and pre-worker filing flaw checks, enforces filing-time declared-path deny-list checks, and supports audited in-place editing of open items with active-run cancellation."
vantage:
  status-chip: true
---

# Request amendment and in-place open-item editing

**Status:** Verified 2026-12-03 against `2107a1b865db213049fe5ca16885fd2a29306eac`. Owner rulings [`R-RA1`](#8-why-its-this-way), [`OQ-RA1`](#8-why-its-this-way), and [`OQ-RA2`](#8-why-its-this-way) are preserved in [Why it's this way](#8-why-its-this-way); designer decisions `D-RA1`–`D-RA13` (with `D-RA1`–`D-RA3` partially overturned by [`OQ-RA2`](#8-why-its-this-way)) remain open to owner overturn.

How a request is worded does not decide how hard the work is. When a filed request carries a wording or scope flaw, the `design` seat writes an append-only **amendment** beside the saved request words that states how the request is read, which unjudged filer criteria are replaced or moved, and which named cases follow as ordinary follow-up requests. Separately, authorized roles may edit any open item in place (singly or in batch) with a full append-only audit history, verdict revision binding, and automatic cancellation of stale active runs. Workers that meet a flaw finish the buildable work, commit, and submit a **left-undone list**, stopping with an obstacle only when nothing can be built.

| Component | Lives in |
| :--- | :--- |
| Tracked flaw catalog (`F1`–`F7`) | [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json), embedded in `tools/tillr-item/item` (`RequestFlaws`, `LookupFlaw`) |
| Rewrite calls, amendments, criterion replacements, filing reads | `tools/tillr-item/item` (`amendment.go`: `RecordRewriteCall`, `RecordAmendment`, `AnswerRewriteNoChange`, `RecordFilingRead`, `LatestAmendmentID`) |
| Left-undone lists and per-entry answers | `tools/tillr-item/item` (`amendment_left_undone.go`: `ValidateLeftUndoneEntries`, `RecordLeftUndone`, `AnswerLeftUndone`) |
| Case deferrals, gap recording, and owner release | `tools/tillr-item/item` (`amendment_deferral.go`: `RecordAmendmentGaps`, `ReleaseDeferred`, `ReadDeferralSummary`, `ReadDeferralOrigin`) |
| Audited in-place open-item editing and `edit-stale` binding | `tools/tillr-item/item` (`edit.go`: `EditItem`, `EditItemsBatch`, `CurrentEditRevision`, `EditHistory`) |
| Filing-time declared-path deny-list check | `tools/tillr-item/item` (`deny_list.go`: `ReadDenyList`) |
| Verdict amendment/edit revision guards and deferred gaps | `tools/tillr-item/item` (`verdict.go`, `judge.go`) |
| CLI subcommands (`amend-call`, `edit`, `release-deferred`, `show`) | `tools/tillr-item` (`amend_call.go`, `main.go`, `release_deferred.go`, `item/show.go`) |
| Drain amendment planning, settlement, filing reader, left-undone, and edit cancellation | `tools/tillr-drain/internal/amendment` (`settle.go`, `brief.go`, `filing_reader.go`, `planner_call.go`, `left_undone.go`, `obstacle_amendment.go`, `verifier_call.go`, `edit_cancel.go`) and `tools/tillr-drain/drain` (`amendment_bridge.go`, `verify_return.go`, `split.go`, `judge.go`, `why.go`) |
| HTTP API and Observatory item-detail display | `tools/tillr-view` (`serve.go`, `web/src/components/ItemDetailPane.tsx`) |

**Reads with:** [Settled-decision conflicts](./tillr-settled-decision-conflicts.md) (first-conflict person bypass when a `definition` obstacle cites a settled decision), [Worker outside work](./tillr-worker-outside-work.md) (`request_amendment_deferrals` and `request_left_undone` stay separate from `item_followups`), [An oversized item lands in parts](../design/tillr-item-split.md) (split statements as an alternative answer to a call), [Criterion repair](./criterion-repair.md) (supersession once a verdict freezes a criterion), [Item checklists](../design/tillr-item-checklists.md) (checklist-derived criterion locking), [Judge and lifecycle](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32) (returned worker base rules), and [Landing principles](../design/landing-principles.md).

**Terms:**

- **Filed request:** an item filed from the command line whose statement is stored in `request_words` rather than backed by a Markdown item block.
- **Flaw:** a property of a request from the tracked catalog (`F1`–`F7`) that makes it hard to deliver as written; not a defect in the worker's change.
- **Amendment:** an append-only record on a filed request, written by the `design` seat and recorded by the drain, stating how the request is read without altering `request_words`. Not a criterion supersession (which replaces a verdict-frozen criterion) and not an in-place edit.
- **Rewrite call:** a recorded statement that a filed request needs an amendment, naming the caller, flaw IDs, and evidence; it decides nothing on its own.
- **Left-undone list:** a worker's structured list, delivered alongside a commit, of sentences or filer criteria it did not carry out, each with a reason from the fixed set and evidence. Not an obstacle, because a commit exists.
- **Deferred case:** a named case of a request moved out of an amended item into its own request in the same transaction.
- **Follow-up:** the ordinary request filed by the drain for a deferred case, carrying the original request's saved words verbatim followed by the deferred case.
- **In-place edit:** an audited update to an open item's saved wording, fields, or non-standard criteria that preserves its `item_id`, lane history, and edges while appending prior and updated snapshots to `item_edit_history`.

---

## 1. Principles and invariants

### 1.1 Standing principles

- **P1. An amendment never alters saved words; in-place edits keep full audit history.** An amendment stays append-only beside `request_words` and never mutates it. Separately, under [`OQ-RA2`](#8-why-its-this-way), authorized roles may edit an open item's saved wording and fields in place while preserving every prior version and editor identity in `item_edit_history`, so prior wording is never lost.
- **P2. One seat writes an amendment; authorized roles may edit open items in place.** The `design` seat authors amendments and the drain checks and records them. Under [`OQ-RA2`](#8-why-its-this-way), operators/whales, planners, fixers, designers, and other authorized roles may also edit open items in place with audit history; a `worker` held to an item's criteria and a `verifier` judging it are refused from editing that item in place.
- **P3. Nothing is dropped and nothing is added.** After an amendment, every sentence of the saved words and every filer criterion is in one of four places: delivered by this item, delivered by a named seat as its own share, deferred to a named follow-up, or stated with evidence as something the tree cannot establish or contradicts. Only the owner releases a deferred case outright. An amendment adds no work the words do not ask for.
- **P4. A ruling is not amendable.** Neither an amendment nor an in-place edit may contradict the owner's quoted words or a recorded owner ruling.
- **P5. Both texts are shown.** The verifier brief, `tillr item show`, and Observatory show the saved words, the current amendment, every earlier amendment, and for each replaced criterion the old text, the new text, and the reason, marked *replaced*.
- **P6. One turn settles the request.** Whenever any rewrite call reaches the `design` seat, it reads the entire request against the flaw catalog rather than only the single sentence reported.
- **P7. A worker is stopped only when nothing can be built.** A flaw that leaves buildable work is reported with the commit in a left-undone list.
- **P8. Nothing here counts.** No rewrite call is triggered by attempt counts, refusal counts, obstacle counts, or elapsed time, and no amendment holds an item on the owner for approval.

### 1.2 Split of responsibilities

| Seat / role | May | May not | Enforcement |
| :--- | :--- | :--- | :--- |
| Worker | Build; decline a flawed sentence/criterion with evidence in a left-undone list | Edit a design document; edit the item in place; decide its own left-undone entry stands | Brief rules; store deny-list; `EditItem` refuses `worker`; entries take effect only via `design`; verifier sees both texts |
| Design seat | Write an amendment or split statement; edit a design document when a design decision changes | Build; judge; mutate `request_words` via an amendment; drop a case | Drain validation in `RecordAmendment`; both texts visible to verifier and on item page |
| Verifier | Judge against the current statement; report `deferred_gaps` | Write an amendment; edit the item in place; ignore a newer amendment or edit revision | `EditItem` refuses `verifier`; verdict binds `AmendmentID` and `EditRevision` |
| Planner | Plan within the statement; amend its plan; emit `flaw-call.json`; edit open items in place | Mutate standard or frozen criteria | Planner output contract and `EditItem` validation |
| Filing reader | Report flaws in `filing-read.json` for requests skipping planning | Write repository files or record amendments | Read-only run |
| Operator / whale | File; call `amend-call`; edit open items in place (single or batch) | Author an amendment record directly; edit terminal items | `RecordAmendment` accepts design-run output; `EditItem` rejects terminal items and requires `--by` |
| Drain | Validate and record amendments, deferrals, and calls; cancel stale active runs on edit | Author amendment prose | Copies validated statements or refuses them whole |
| Owner | Release a deferred case (`release-deferred`); overturn any decision here | — | Dated verbatim `--owner-words` required on release |

### 1.3 What an amendment may not do

`RecordAmendment` (`tools/tillr-item/item/amendment.go`) enforces these hard boundaries in one store transaction:

- **Never alter `request_words`:** every `readings[].quote` must match the saved bytes verbatim (`P1`).
- **Never drop a filer criterion or touch locked criteria:** the four standard request criteria (`c1`–`c4`) are immutable; checklist-derived criteria (`item_checklist_criteria`) are locked like `c1`–`c4` (`keep` only; `replace` or `move` is refused as `criterion-checklist`); any criterion already frozen by a verdict is refused as `criterion-frozen` (owned by [criterion repair](./criterion-repair.md)); every remaining filer criterion must be explicitly `keep`, `replace`, or `move`.
- **Never exceed criterion capacity:** the item and every follow-up must stay within `MaxRequestCriteria` (`tools/tillr-item/item/request.go`).
- **Never amend a split parent or non-filed item:** split parents are refused (calls target the part they concern); document-backed items keep their existing design-conflict route.
- **Never contradict a recorded owner ruling:** operator-filed requests are read to keep the ruling; owner-quoted requests later than an existing ruling escalate to `owner`. Blind or non-owner-vs-owner `definition` obstacles citing settled decisions bypass `design` on the first conflict per [settled-decision conflicts](./tillr-settled-decision-conflicts.md).

> [!WARNING]
> Do not relax `criterion-checklist`, `criterion-frozen`, or `request_words` quote verification in `RecordAmendment`. Those checks are what prevent an amendment from silently waiving required checklist steps, rewriting judged criteria, or paraphrasing away what was asked.

---

## 2. Flaw catalog and rewrite callers

### 2.1 The flaw catalog (`F1`–`F7`)

The tracked catalog lives in [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) and is embedded into `tools/tillr-item/item` (a test keeps the embedded copy byte-identical to the tracked file). Adding or changing a flaw requires a reviewed commit.

- **Amendable flaws (`F1`–`F4`, `F6`, `F7`):** `F1` another seat's work, `F2` a fact the worker cannot establish, `F3` a statement the tree contradicts, `F4` unbounded reach, `F6` a criterion joining multiple testable clauses, and `F7` against a recorded ruling, design decision, or `config/tillr/deny-list.json`.
- **Non-amendable flaw (`F5`):** several independent behaviors that should split rather than amend; `RecordAmendment` refuses `F5`, routing it to a split statement ([an oversized item lands in parts](../design/tillr-item-split.md)).

Three situations are **not** request flaws and are not answered by an amendment: a wrong plan node or write scope (routed directly to `plan`), an underspecified or contradictory design document (answered by editing the design doc first, then citing the section), and work the tree already does (resolved elsewhere).

### 2.2 The five callers

| Caller | When | Payload / trigger | What happens meanwhile |
| :--- | :--- | :--- | :--- |
| **Filing reader** (`filing`) | After filing, before the first worker starts, on requests that skip planning | One-time read-only check writing `filing-read.json` (`FilingReadResult`, `ReasonFilingRead`); requests using a planned workflow rely on the planner instead | Item shows `"being read"` while running; clean requests start at once; flaws record a `"filing"` rewrite call |
| **Planner** (`planner`) | At the `plan` stage | Writes `flaw-call.json` (`PlannerFlawCall`) alongside `proposal.json` or alone when `F5`/whole-request flaws block cutting pieces | Build pieces wait for `design` (`ReasonRewriteCallDesign`). If the amendment leaves the proposal valid, work proceeds; if `AmendmentAltersPlan` holds or no proposal exists, `plan` re-runs |
| **Worker** (`worker`) | At run end with a commit (`left_undone`), or `OBSTACLE: definition` when nothing can be built | `left_undone` entries on `land` (`landing-offer.json`) or `LEFT-UNDONE:` JSON block, each with `quote` or `criterion_id`, one of four reasons (`other-seat`, `tree-does-not-establish`, `tree-contradicts`, `ruling-forbids`), and `evidence` | Committed candidate waits for `design` before `verify`. Accepted entries become an amendment and advance directly to `verify`; rejected entries return to the worker's own session as findings; a left-undone list without a commit is treated as an obstacle |
| **Verifier** (`verifier`) | On a not-done verdict that triggers a split call | Existing split signals (`ReasonSplitCallDesign`); `settleSplitCallRun` accepts `amendment-statement.json` in addition to `split-statement.json` or `NO-SPLIT` | Candidate stays in its lane; advances to `verify` if `requires_candidate_change` is false, else returns to the worker's session |
| **Operator** (`operator`) | At any time | `tillr item amend-call <id> --flaw <F1..F7> --evidence <text>` | Any active worker run finishes first before `design` runs |

Calls arriving while another call is pending coalesce onto the pending call so one `design` turn settles all of them (`RecordRewriteCall`). Calls naming no valid catalog flaw are refused immediately.

### 2.3 Plan flaws go straight to the planner

When any writing stage in a workflow with a reachable `plan` step — including a first-pass build worker with no prior return — ends `RESULT: blocked` with `OBSTACLE: definition` whose `EVIDENCE` begins `plan-wrong:` (case-insensitive) or includes a `PLAN-WRONG:` line, `builderPlanWrong` (`tools/tillr-drain/drain/verify_return.go`) routes directly to `RefusalPlanWrong` → `plan` without recording `item.conflict` or dispatching `design`. Node write-scope enforcement stays intact.

---

## 3. Amendment record, deferral, and design-seat settlement

### 3.1 What an amendment holds and how it settles

An `AmendmentStatement` (`tools/tillr-item/item/amendment.go`) contains:

1. **Reasons:** one or more amendable flaw IDs with evidence.
2. **Readings:** quoted sentences from `request_words` (checked byte-for-byte) paired with how each is read, plus optional `share_seat` (`AmendmentReading.ShareSeat`) when a sentence belongs to another seat's share under `F1`.
3. **Scope:** testable scope sentences for this item, plus any `deferred_cases` and mandatory `remaining_followup` when deferring.
4. **Criteria:** per-criterion action (`keep`, `replace`, or `move`) covering every filer criterion.
5. **Design sections:** cited `docs/` sections when a design document also changed.

When a filed request on a non-`design` seat (`build`, `edit`, `docs`, `test-write`, or `tricky`) asks to edit or delete files under `docs/design/` — which `DesignDocumentRule` and `CarriesDesignDocumentRule` (`tools/tillr-drain/internal/stager/stage.go`) reserve to the `design` seat, matching `planDesignGraduations` assigning `Seat: "design"` (`tools/tillr-item/item/sync_design.go`) — an `F1` amendment keeps non-`docs/design/` deliverables (such as `docs/reference/`, `docs/tillr/`, `tools/`, and synced mirrors) on the item and records the `docs/design/` edits or deletions under `readings[].share_seat: "design"` (per `P3`).

Each amendment is the full current reading; later amendments supersede earlier ones while every prior amendment remains stored. Recording is atomic in one `store.Tx` and idempotent on `(item_id, content_hash)`.

When a `design` turn runs for a rewrite call or filed-request `definition` obstacle (`tools/tillr-drain/internal/amendment/settle.go`, `obstacle_amendment.go`), it answers with one of four outcomes:

- **Amendment (`amendment-statement.json`):** recorded in the store. When no `docs/` file changed (`HeadSHA == BaseSHA`), no gate or trunk landing is required and the item resumes immediately with the amendment in its next brief. When a `docs/` edit also commits in the same turn, `recordBlockAnswerThen` (`tools/tillr-drain/drain/blocked.go`) records `amendment-statement.json` alongside the landed `AnswerHead`, and trunk-containment applies to that commit.
- **Split statement (`split-statement.json`):** settled via `item.FileSplit` and `MarkCallSplit`.
- **No change (`NO-AMENDMENT: <reason>`):** recorded via `AnswerRewriteNoChange`; `ShouldSuppressRepeatCall` suppresses identical repeat calls lacking new evidence.
- **Owner (`OBSTACLE: owner` / `NEXT-ACTOR: owner`):** recorded via `MarkCallOwner`, holding the item on `owner`.

Malformed statements are refused whole with the validation reason (`RecordCallRejection` / `RefuseObstacleStatement`) and returned to `design` without mutating the item.

### 3.2 Deferring cases and verifying amended items

When `RecordAmendment` includes `deferred_cases` (`tools/tillr-item/item/amendment_deferral.go`), it validates and files every follow-up in the same transaction (rolling back completely if any follow-up fails):

- Each new follow-up is an ordinary request whose `request_words` is the original's `request_words` verbatim followed by the deferred case, carrying the four standard criteria plus any criteria moved to it (or links an existing open item).
- Whenever at least one case is deferred, a `remaining_followup` for unnamed remaining cases is mandatory.
- The amended item keeps its lane, candidate, worker session, and history.
- During verification, the verifier sees the stated scope and all deferred cases. Findings for a deferred or unnamed case where trunk behavior with the candidate matches trunk behavior without it are reported in `JudgeOutput.DeferredGaps` and recorded idempotently against the owning follow-up (`RecordAmendmentGaps`, `item.amendment-gap`). Regressions, unasked changes, missing tests, and unmet stated scope are refused as usual.
- **Owner-only release:** a deferred follow-up closed without `tillr item release-deferred <followup-id> --owner-words <dated-verbatim-quote>` (`ReleaseDeferred`) surfaces as needing the owner on both its own page and the original item's page.

### 3.3 Verdict binding on amendments

`CheckJudge` and `RecordVerdict` (`tools/tillr-item/item/verdict.go`, `judge.go`) bind the active `AmendmentID` from `LatestAmendmentID`. If a newer amendment is recorded while a verifier run is in flight, the stale verdict is refused as `amendment-stale` and the item is re-judged against the updated statement.

---

## 4. In-place editing of open items with audit history

Under [`OQ-RA2`](#8-why-its-this-way), open (non-terminal) items may be edited in place — singly via `EditItem` or in batch via `EditItemsBatch` (`tools/tillr-item/item/edit.go`; CLI `tillr item edit`) — preserving the item's `item_id`, lane history, and dependency edges:

- **Editable fields:** `request_words` (recomputing `words_hash` and `input_hash`), `title`, `task`, non-standard `criteria`, `seat`, `allowed_paths`, `workflow`, and `express`.
- **Refusals:** closed, landed, or withdrawn items; missing `--by` actor; forbidden actors (`worker`, `verifier`); edits to standard criteria (`c1`–`c4`); declared `allowed_paths` violating `config/tillr/deny-list.json` (`denied-path`); and edits exceeding `MaxRequestCriteria`.
- **Append-only audit history:** every edit writes an immutable row to `item_edit_history` (`edit_id`, `item_id`, monotonic `revision`, `edited_by`, `reason`, `edited_at`, `before_json`, `after_json`, `wording_changed`) and appends `item.edited` in the same transaction. Prior versions are never overwritten or deleted.
- **Relaxed `words_hash` uniqueness:** `request_words.words_hash` uses a non-unique index rather than a global `UNIQUE` constraint so edited items keep their ID without colliding with earlier or closed requests; `FileRequest` scopes idempotent re-filing lookup to matching open items.
- **Revision increment, verdict reset, and active-run cancellation:** when an edit changes `request_words`, `task`, or `criteria`, the transaction increments `items.edit_revision` and resets `item_criteria.state = ''`. Verifier outputs bind `EditRevision` alongside `AmendmentID` and fail with `edit-stale` if outdated. In `tillr-drain`, `EditTracker` (`tools/tillr-drain/internal/amendment/edit_cancel.go`, bridged in `drain/amendment_bridge.go`) tracks each active run's staged `edit_revision`; when a loop pass observes a higher stored revision, it cancels the stale active run and re-dispatches cleanly against the updated wording.

> [!WARNING]
> Do not re-add a global `UNIQUE` constraint on `request_words.words_hash`. Editing an open item's wording back to text that appeared in a closed or earlier request would break in-place editing and re-introduce close-and-refile workarounds.

---

## 5. Filing-time declared-path deny-list check

Candidate settlement checks every committed diff against `config/tillr/deny-list.json` (`DenyListViolation` in `tools/tillr-drain/internal/boundary/deny_list.go`). To catch explicitly forbidden declared paths before spending a worker run, `tillr-item` also runs `ReadDenyList` (`tools/tillr-item/item/deny_list.go`) before opening `store.WriteTx`:

- **Checked inputs:** structured `allowed_paths` on `item.record` intake (`apply`, `idea`, `doc-triage`, and newly added `allowed_paths` on `apply` updates or `edit`) and `--path` / `RequestFiling.Paths` on `tillr item request` (checked before normalization clears request paths).
- **Matching rule:** downward prefix containment (`P == E` or `P` starts with `E + "/"` for `path` entries `E` in `<root>/config/tillr/deny-list.json`), skipping `content` entries and canonical fork-lane checkouts under `.forks/lanes/<lane>/<fork>`.
- **Refusal behavior:** synchronous `item.rejection` with `rule: "denied-path"` (exit `1`) carrying the matched entry's path and reason, with zero store writes. A missing `config/tillr/deny-list.json` acts as an empty list; a malformed file fails with usage exit `2`.
- **Negative space:** free-text `title`, `task`, `words`, and `criteria` are never token-scanned at CLI filing so negative mentions (*"do not touch `.tillr/`"*) file cleanly; prose instructions asking to modify a denied path are handled as flaw `F7` by the post-filing reader or planner. An ancestor directory such as `tools/` is not refused merely because a narrower child `tools/secret` is denied (candidate-time `DenyListViolation` guards the child).

---

## 6. Queue, CLI, and Observatory surfaces

- **`tillr item show`, `GET /api/v1/items/{id}`, and `ItemDetailPane.tsx`:** project `request_words`, `filed_by`, pre-worker `"being read"` filing-check state, every amendment newest-first (timestamp, design run, caller, flaw reasons, reading, scope, deferred cases with follow-up state, and replaced criteria with both texts marked *replaced*), rewrite calls, `"no change"` answers, left-undone lists with per-entry answers, deferral origin on follow-ups, and `edit_revision` / `edit_history` newest-first (omitted on unedited items).
- **Worker and verifier briefs:** worker briefs render the current amendment above the byte-counted saved request words; verifier briefs render the same plus every replaced criterion's old text marked *replaced*, all deferred cases (including `remaining_followup`), and any left-undone list with answers.
- **Queue reasons (`why.go`) and landed reports:** pending rewrite calls report `"waiting on the design seat: amendment called by <caller> for <flaws>"` with `mover: "design"`. Landed items with open deferred cases display `"landed; <K> of <N> deferred cases landed"` until every deferred case lands or is released by the owner.

---

## 7. Current values

Verified at `2107a1b865db213049fe5ca16885fd2a29306eac`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Flaw catalog path | `config/tillr/request-flaws.json` (7 flaws: `F1`–`F7`, `F5` non-amendable) | `tools/tillr-item/item/amendment.go` (`//go:embed`) |
| Deny-list path | `config/tillr/deny-list.json` | `tools/tillr-item/item/deny_list.go` (`DenyListPath`) |
| Max total request criteria | `16` (4 fixed + up to 8 checklist steps + up to 4 filer criteria) | `tools/tillr-item/item/request.go` (`MaxRequestCriteria`) |
| Store tables | `request_rewrite_calls`, `request_amendments`, `request_criterion_replacements`, `request_filing_reads`, `request_left_undone`, `request_amendment_deferrals`, `request_amendment_gaps`, `request_deferred_releases`, `item_edit_history` (+ `items.edit_revision`) | `tools/tillr-item/item/` (`amendment.go`, `amendment_left_undone.go`, `amendment_deferral.go`, `edit.go`) |
| Event kinds | `item.rewrite-call`, `item.rewrite-answer`, `item.request-amended`, `item.filing-read`, `item.left-undone`, `item.left-undone-answer`, `item.amendment-gap`, `item.deferred-released`, `item.edited` | `tools/tillr-item/item/` (`amendment*.go`, `edit.go`), `tools/tillr/eventcontract/contract.json` |
| Key rejection rules | `amendment-stale`, `edit-stale`, `criterion-frozen`, `criterion-checklist`, `denied-path`, `too-many-criteria`, `owner-words-required` | `tools/tillr-item/contract/names/rejection-rules.txt` |
| Drain hold / dispatch reasons | `rewrite-call-design`, `filing-read` | `tools/tillr-drain/internal/amendment/` (`ReasonRewriteCallDesign`, `ReasonFilingRead`) |
| Stage output filenames | `amendment-statement.json`, `filing-read.json`, `flaw-call.json` | `tools/tillr-drain/internal/amendment/` (`FilingReadFile`, `FlawCallFile`, `settle.go`) |
| CLI subcommands | `tillr item amend-call`, `tillr item edit` (single or `--batch`), `tillr item release-deferred` | `tools/tillr-item/` (`amend_call.go`, `main.go`, `release_deferred.go`) |
| Forbidden in-place edit actors | `worker`, `verifier` | `tools/tillr-item/item/edit.go` |

---

## 8. Why it's this way

`R-RA1`, [`OQ-RA1`](#8-why-its-this-way), and [`OQ-RA2`](#8-why-its-this-way) are owner rulings; `D-RA*` rows are designer decisions open to owner overturn. Only decisions a maintainer might otherwise undo — or IDs cited in code comments and sibling documents — are retained here.

| ID | Ruling / rationale |
| :--- | :--- |
| R-RA1 | **Owner ruling (2026-11-21):** Request wording must not dictate implementation difficulty; seat boundaries stay enforced without trigger-happy back-and-forth, and the right seat has permission to rewrite a hard-to-deliver request. |
| OQ-RA1 | **Owner ruling (2026-12-02):** Every request is inspected by an agent before reaching a worker. Planned workflows use the `plan` seat (`flaw-call.json`); requests skipping planning run the one-time read-only pre-worker filing reader (`filing-read.json`). Tracing root causes of flaws in whale-filed requests remains an operational follow-up outside automated request rewriting. |
| OQ-RA2 | **Owner ruling (2026-12-02; partially overturns `D-RA1`–`D-RA3`):** Open items may be edited in place (single or batch) by operators/whales, planners, fixers, designers, and other authorized roles with a full append-only audit history (`item_edit_history`), relaxed `words_hash` uniqueness, verdict reset (`edit-stale`), and active-run cancellation. Do not force close-and-refile for open-item corrections. |
| D-RA1 | `design` is the sole author of append-only amendments (partially overturned by [`OQ-RA2`](#8-why-its-this-way) for in-place open-item edits, which permit authorized non-worker/non-verifier roles). |
| D-RA2 | Amendments stay append-only beside `request_words` rather than mutating it (partially overturned by [`OQ-RA2`](#8-why-its-this-way) for audited in-place open-item edits). |
| D-RA3 | Amendments never rewrite `request_words` or drop owner-ruled scope (partially overturned by [`OQ-RA2`](#8-why-its-this-way) for audited in-place edits; dropping owner-ruled scope remains forbidden). |
| D-RA4 | Narrowed cases are deferred to transactional follow-ups rather than dropped; only the owner releases a deferred follow-up via dated verbatim words. |
| D-RA5 | Deferring keeps the item's lane, candidate, and worker session intact; a gap in a deferred case is filed on the follow-up while a regression is refused. |
| D-RA6 | Request flaws are a fixed, tracked catalog (`config/tillr/request-flaws.json`, `F1`–`F7`) so expanding what triggers an amendment requires a reviewed commit. |
| D-RA7 | Workers finish buildable work and submit a `left_undone` list rather than stopping on every flaw; entries take effect only when `design` accepts them. |
| D-RA8 | `design` reads the whole request on any call (`P6`) and edits `docs/` only when a design decision is missing or changes. |
| D-RA9 | Plan-node task or write-scope defects (`plan-wrong:`) route straight to `plan` without spending a `design` turn. |
| D-RA10 | Saved words, amendments, replaced criteria's two texts, left-undone lists, and edit history are shown on the item page and verifier brief instead of gating on owner approval. |
| D-RA12 | No call or hold is triggered by counts of attempts, refusals, obstacles, or elapsed time (`P8`). |
| D-RA13 | CLI filing checks only structured declared paths against `config/tillr/deny-list.json` (`denied-path`) before opening a write transaction; free-text prose is never token-scanned so negative mentions are spared and prose `F7` goes to the post-filing reader/planner. |
