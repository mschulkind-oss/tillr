---
title: "A request that is hard to deliver as written is amended once, by the design seat, and both texts are kept"
status: accepted
stage: BUILT
updated: 2026-12-03
tags: [tillr, drain, request, design-seat, verify, design]
summary: "How a request is worded should not decide how hard the work is. The design seat may write an amendment: an append-only record beside a filed request's saved words; under OQ-RA2, authorized roles may also edit open items in place with a full audit history. A worker that meets a flaw does the rest of its work and lists what it left, and is stopped only when nothing can be built. All ten slices (s1–s10c, including OQ-RA1's pre-worker filing flaw reader, OQ-RA2's audited in-place open-item editing with active-run cancellation and Observatory display, and D-RA13's filing-time deny-list check) are built on HEAD."
next: "None — Slices 1 through 10 (all tasks s1–s10c in docs/design/tillr-request-amendment-plan.md) are built on HEAD and ready to graduate to docs/reference/; tracing whale-filed request flaws per OQ-RA1 remains an operational follow-up."
depends-on:
  - tillr-item-split.md
  - criterion-repair.md
  - tillr-judge-and-lifecycle.md
  - ../reference/tillr-settled-decision-conflicts.md
  - tillr-per-step-question-holds.md
vantage:
  status-chip: true
---

# A request that is hard to deliver as written is amended once

**Status:** accepted, built (2026-12-03, verified at `3841c332`; `MEASURED: go test -C tools/tillr-item -timeout 60s ./item -run '^TestEdit'`, `go test -C tools/tillr-drain -timeout 60s ./internal/amendment -run 'TestEdit'`, `go test -C tools/tillr-drain -timeout 60s ./drain -run '^(TestCancelStaleEditedRunAndRedispatchCleanly|TestJudgeCandidatePassesEditRevisionAndRejudgesOnEditStale)$'`, and `go test -C tools/tillr-view -timeout 60s . -run '^(TestItemRouteOmitsEditHistoryOnUneditedItem|TestItemRouteExposesEditHistoryNewestFirst)$'` pass). All ten slices of [§11](#11-the-build-in-slices-that-each-land-alone) (`s1`–`s10c`) and `D-RA13`'s deterministic filing-time declared-path deny-list check ([`deny_list.go`](../../tools/tillr-item/item/deny_list.go)) are built in the tree ([`request-flaws.json`](../../config/tillr/request-flaws.json), [`amendment.go`](../../tools/tillr-item/item/amendment.go), [`amendment_left_undone.go`](../../tools/tillr-item/item/amendment_left_undone.go), [`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), [`edit.go`](../../tools/tillr-item/item/edit.go), `tools/tillr-drain/internal/amendment/` including [`filing_reader.go`](../../tools/tillr-drain/internal/amendment/filing_reader.go) and [`edit_cancel.go`](../../tools/tillr-drain/internal/amendment/edit_cancel.go), [`amendment_bridge.go`](../../tools/tillr-drain/drain/amendment_bridge.go), [`serve.go`](../../tools/tillr-view/serve.go), and [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx); commits `0f90aae4`, `9218292a`, `861f5294`, `79a47f1c`, `5a40e136`, `5564852c`, `a5db215f`, `976db6b9`, `c9097234`, `f5bc5ab0`, `0a304a43`, `250f03e0`, `abec9733`, and `3841c332`). Both [`OQ-RA1`](#OQ-RA1) and [`OQ-RA2`](#OQ-RA2) are ruled by the owner (2026-12-02) and built: Slice 9 (`s9`, [`f5bc5ab0`](../../tools/tillr-drain/internal/amendment/filing_reader.go)) implements [`OQ-RA1`](#OQ-RA1)'s pre-worker filing flaw reader for requests that skip planning (while planned workflows use Slice 8's planner flaw calls), and Slice 10 (`s10a`–`s10c`, `0a304a43`, `250f03e0`, `abec9733`) implements [`OQ-RA2`](#OQ-RA2)'s in-place open-item editing with audit history ([§6.6](#66-in-place-editing-of-open-items-with-audit-history)), active-run cancellation, and Observatory display. `R-RA1`, [`OQ-RA1`](#OQ-RA1), and [`OQ-RA2`](#OQ-RA2) are owner rulings (quoted verbatim); `D-RA1` through `D-RA13` are designer decisions in the [Decision Ledger](#decision-ledger) (with `D-RA1`–`D-RA3` partially overturned by [`OQ-RA2`](#OQ-RA2)), and the owner may overturn any of them.

> **In short.** A filed request keeps its saved words byte for byte, and the design seat may write an **amendment** beside them that says how the request is read, which named cases follow as their own requests, and which of the request's own criteria are replaced. A worker that meets a flaw in the request finishes what it can and lists what it left, so one design turn settles every flaw the request has.

**Why it matters.** A request whose words are wrong for the seat or the tree stops its worker, and the answer lands as a design record that never reaches the request ([§2](#2-the-measured-basis)).

**The shape.** One record, one writer and five callers. The design seat writes the amendment, the drain checks and records it, and a filing check, a planner, a worker, a verifier or the operator may call for one.

**Cost.** A design turn still stands between a flawed request and its landing. An amendment lets the seat that wants work finished restate what finished means, and the guard is that both texts are in front of the verifier and on the item page.

**Start at** [§4](#4-the-rules-an-amendment-keeps), the rules, then [§7](#7-when-an-amendment-is-called-for-and-what-the-worker-does-meanwhile).

**Needs your ruling:** None — [`OQ-RA1`](#OQ-RA1) and [`OQ-RA2`](#OQ-RA2) are settled (2026-12-02).

**Reads with:** [Implementation plan](./tillr-request-amendment-plan.md), [an oversized item lands in parts](./tillr-item-split.md) (the split, which is one of the answers a call may get), [criterion repair](./criterion-repair.md) (the rule for a criterion a verdict has frozen), [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) (when a `definition` obstacle cites a settled decision blindly or against an owner ruling), [the judge and lifecycle design](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32) (how a definition obstacle on a filed request is answered), and [the landing principles](./landing-principles.md) (the rulings this must not break).

**Words.** [The vocabulary](./tillr-vocabulary.md#5-the-words) defines item, criterion, candidate, lane and verdict. A **filed request** is an item filed from the command line whose statement is its saved words and not a block in a document. These are coined in this document:

- **Flaw**: a property of a request, from the fixed list in [§5](#5-the-flaws), that makes it hard to deliver as written. It is not a defect in the work.
- **Amendment**: an append-only record on a filed request, written by the design seat, that states how the request is read. It is not an edit of the saved words, and it is not a [criterion supersession](./criterion-repair.md#5-the-shape-any-repair-has-to-have), which replaces a criterion a verdict has frozen.
- **Left-undone list**: a worker's list, delivered with its commit, of the sentences and criteria of the request it did not carry out, each with a reason. It is not an obstacle: the worker's commit exists.
- **Rewrite call**: a recorded statement that a request needs an amendment, naming who made it, the flaw and the evidence. It decides nothing.
- **Deferred case**: a named case of the request that an amendment moves out of the item into a request of its own.
- **Follow-up**: the ordinary request the drain files for a deferred case.

---

## 1. The ruling

The owner ruled on 2026-11-21 (`R-RA1`), verbatim:

> "I feel like there's a deeper thing to dig into here because the way a ticket was written should not have such a huge impact on the work of implementing it. I want to have some enforcement of split of responsibilities, but trigger happy back and forth is just going to waste a lot of time and probably not produce a better result. Cool.We probably need like a... we already have like compliance officer, you could think of like a janitor, maybe just give the designer this freedom, but we should... If somehow the criteria of the ticket or whatever implies that it's going to be hard to deliver, then we should give the permission to the right part of this design to rewrite it to be better."

What those words rule:

1. How a request is worded should not decide how hard the work is.
2. The split of responsibilities between seats stays enforced.
3. A back and forth for each flaw is waste, and is not the way that split is kept.
4. Some part of the design gets permission to rewrite a request whose criteria or words make it hard to deliver.

The ruling leaves open which seat that is ("probably", "you could think of", "maybe"). This design chooses the design seat (`D-RA1`, a designer's decision), and the owner may overturn that.

Four standing owner rulings bound the design:

- **No count of attempts or elapsed time fails work** (2026-11-17, [the judge design](./tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)).
- **Part of a change may land while a named case is unmet** (2026-11-21: *"part of desgins can absoutely land. this is generally MORE healthy."* — [`OQ-SP1`](./tillr-item-split.md#1-the-ruling) in [the split design](./tillr-item-split.md#1-the-ruling)).
- **Only an item's designer changes a design document**, and a failed check on a design document goes to the design seat (2026-11-18 and 2026-11-19, [the design document check](./tillr-design-document-check.md#decision-ledger)).
- **The design seat replaces a criterion's text after a verdict has frozen it** (2026-11-20: *"A — the design seat: it already rewrites a criterion before a verdict, it is neither the worker nor the judge, and your ruling of 2026-11-17 chose visibility over a narrower permission."* — [`OQ-CR7`](./criterion-repair.md#decision-ledger) in [criterion repair](./criterion-repair.md#decision-ledger)).

## 2. The measured basis

Measured over one day of the queue, from the store's events filtered by kind and item and from `git log --first-parent` on the trunk:

- 169 requests were filed. Workers ended with a `definition` obstacle 80 times, on 36 items; 13 items had more than one and five had five or more.
- Verifiers refused 22 items 128 times; six items were refused nine or more times.
- In one two-hour window 14 of 30 trunk commits were design records, 11 of them answers to a worker's report or a verifier's refusals.
- Over five measured rounds, 17% of the time from obstacle to the next worker start was the landing of the answer's commit, 37% the wait for the design run and 28% the design run itself.

Reading each obstacle's first evidence line gives this division, which is an interpretation and not a stored field:

| What the evidence says | Obstacles |
| :--- | ---: |
| The words state a fact, a prerequisite or a tree state that is not so | 28 |
| The words ask the seat, the node or its write scope for what it may not do | 20 |
| The words ask for what a recorded ruling or decision forbids | 14 |
| The design the request points at does not say, or contradicts itself | 13 |
| The tree already does what is asked | 5 |

What follows from the measurements:

1. **The answer never reaches the request.** A design record sits in a document. The worker and the verifier are still handed the original words and criteria and must find the record and reconcile the two.
2. **One flaw is answered per round.** The design seat is asked about the one sentence the worker reported, so a request with three flaws can cost three rounds.
3. **The worker stops for flaws that block nothing.**
4. **Many flaws can be read in the words on the day a request is filed**: four of six requests examined closely carried one. The repository's filing guidance names each kind (the drain check-in skill (an operating skill kept outside this repository)).
5. **Some stops are not flaws in the request.** A node of the plan cannot write a file its change requires; that is a flaw in the plan.
6. **Narrowing is done by closing the item** and filing new requests by hand, which drops the lane, the worker's session and the item's history.
7. **Narrower words end refusals about what the request stops naming.** They do not end refusals inside the named scope.

## 3. What exists today

| Mechanism | What it does | What it cannot do |
| :--- | :--- | :--- |
| Saved words and in-place editing (`FileRequest` in [`request.go`](../../tools/tillr-item/item/request.go), `EditItem` / `EditItemsBatch` in [`edit.go`](../../tools/tillr-item/item/edit.go)) | Stores the words once, apart from the item, appends them to every worker's and verifier's brief, exposes them with `filed_by` on `tillr item show` and `/api/v1/items/{id}` (Slice 1, `0f90aae4`), and allows authorized roles to edit open items in place with `item_edit_history` audit trail, `edit_revision` verdict binding (`edit-stale`), relaxed `words_hash` uniqueness, and active-run cancellation (`edit_cancel.go`, Slice 10, `0a304a43`, `250f03e0`) | Edit closed, landed, or withdrawn items, touch standard criteria, or bypass `D-RA13` deny-list checks |
| Amendment record and rewrite calls ([`amendment.go`](../../tools/tillr-item/item/amendment.go), [`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), `tools/tillr-drain/internal/amendment/`) | Records append-only amendments, criterion replacements, case deferrals with transactional follow-ups and owner-only release (`ReleaseDeferred`), `deferred_gaps` (`item.amendment-gap`), `AmendmentID` verdict binding, and one-time `request_filing_reads`; dispatches `design`-seat runs for filing-reader (`filing-read.json`, Slice 9, `f5bc5ab0`), operator (`tillr item amend-call`), planner (`flaw-call.json`), worker (`left_undone` and `definition` obstacles), and verifier (`settleSplitCallRun`) calls (Slices 2–5, 7–9) | Replace a criterion frozen by a verdict (`criterion-frozen`, owned by [criterion repair](./criterion-repair.md#5-the-shape-any-repair-has-to-have)) or replace checklist-derived criteria (`3841c332`) |
| Request criteria | The four standard criteria, then up to four of the filer's, eight in all (`MaxRequestCriteria`); `RecordAmendment` replaces or moves unjudged filer criteria while keeping the old text and reason | Change any of the four standard criteria or a criterion a verdict has frozen |
| `tillr item apply` | Rewrites a criterion that has no verdict; refuses one that has (`criterion-frozen`) | Record an amendment or replace a frozen criterion |
| Definition obstacle on a filed request | Routes to the `design` seat with whole-request flaw reading ([`obstacle_amendment.go`](../../tools/tillr-drain/internal/amendment/obstacle_amendment.go), Slice 3, `c9097234`); records an amendment without a gate or landing when no `docs/` file changed, and lands a `docs/` commit only when a design decision is missing or changes | Override a recorded owner ruling without the owner |
| Left-undone list ([`amendment_left_undone.go`](../../tools/tillr-item/item/amendment_left_undone.go), [`left_undone.go`](../../tools/tillr-drain/internal/amendment/left_undone.go)) | Workers on filed requests finish buildable work, commit, and submit `left_undone` entries (via `land` or `LEFT-UNDONE:`); `design` reviews before `verify`, amending accepted entries and returning rejected ones to the worker's session (Slice 4, `5564852c`) | Accept a left-undone list without a commit (treated as an obstacle) |
| `plan-wrong` | A verifier's reason, a builder's report during a verification, gate, or piece-scope return, or a first-pass planned write worker's `OBSTACLE: definition` with `EVIDENCE: plan-wrong:` (`builderPlanWrong` in [`verify_return.go`](../../tools/tillr-drain/drain/verify_return.go), Slice 6, `79a47f1c`) sends work straight to the `plan` seat | Let a worker write outside its node's `write_scope` |
| The split ([an oversized item lands in parts](./tillr-item-split.md); `FileSplit`, `RecordSplitGaps`, `verifierSplitCall`, and `settleSplitCallRun` in [`split.go`](../../tools/tillr-drain/drain/split.go)) | Replaces one item by part items under a parent; on a filed request, `settleSplitCallRun` also accepts an amendment that defers while keeping the candidate in its lane (Slice 7, `a5db215f`) | Amend a split parent (calls go to the part they concern) |
| The item page and `tillr item show` | Show saved words, `filed_by`, pre-worker `"being read"` filing-check state (Slice 9, `f5bc5ab0`), every amendment newest-first with replaced criteria's two texts marked *replaced*, rewrite calls, left-undone lists and per-entry answers, deferred-case rollups, and in-place edit audit history newest-first (`edit_revision`, `edit_history`, Slice 10, `0a304a43`, `abec9733`; [`show.go`](../../tools/tillr-item/item/show.go), [`serve.go`](../../tools/tillr-view/serve.go), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx)) | Show criterion supersession history (owned by [criterion repair](./criterion-repair.md#5-the-shape-any-repair-has-to-have)) |

## 4. The rules an amendment keeps

- **P1. An amendment never alters saved words; in-place edits keep full audit history.** An amendment stays append-only beside `request_words` and never mutates it. Separately, under [`OQ-RA2`](#OQ-RA2) (which partially overturned `D-RA2`–`D-RA3`), authorized roles may edit an open item's saved wording and fields in place ([§6.6](#66-in-place-editing-of-open-items-with-audit-history)) while preserving every prior version and editor identity in an append-only audit history, so prior wording is never lost.
- **P2. One seat writes an amendment; authorized roles may edit open items in place.** The design seat writes amendments and the drain records them. Under [`OQ-RA2`](#OQ-RA2) (which partially overturned `D-RA1`), operators/whales, planners, fixers, designers, and other authorized roles may also edit open items in place with audit history; a worker held to an item's criteria and the verifier judging it still do not edit that item in place.
- **P3. Nothing is dropped and nothing is added.** After an amendment, every sentence of the saved words and every criterion is in one of four places: delivered by this item, delivered by a named seat as its own share, deferred to a named follow-up, or stated with evidence as something the tree cannot establish or contradicts. Only the owner releases a case outright. An amendment adds no work the words do not ask for.
- **P4. A ruling is not amendable.** An amendment never contradicts the owner's quoted words or a recorded ruling. Where the two disagree, [§6.3](#63-what-an-amendment-may-not-do) says which gives way.
- **P5. Both texts are shown.** The verifier and the item page show the saved words, the current amendment, every earlier one, and for each replaced criterion the old text, the new text and the reason, with the word *replaced*. The prior text is the only thing that makes a weakening visible.
- **P6. One turn settles the request.** The design seat reads the whole request against the list of flaws when any call reaches it, and not only the sentence that was reported.
- **P7. A worker is stopped only when nothing can be built.** A flaw that leaves work to do is reported with the work, in a left-undone list.
- **P8. Nothing here counts.** No call is made by a number of attempts, refusals, obstacles or minutes, and no amendment holds an item on the owner.

## 5. The flaws

A flaw is a fact about the request that a reader can check against the words, the tree or the documents. The list is tracked configuration, so adding a flaw is a reviewed commit.

| # | Flaw | How it is recognized | Example | What the amendment does |
| :--- | :--- | :--- | :--- | :--- |
| F1 | **Another seat's work.** The words tell a worker to do what its seat may not: edit a design document, mark a design slice built, change a status line | The sentence, read against the seat's rules | "Update the slice table to mark this slice built." | Names the seat whose share the sentence is. When that is the design seat, it does the share in the same turn |
| F2 | **A fact the worker cannot establish.** A criterion requires a stated cause or measurement the tree may not hold | The criterion asks the worker to state why something happened | "The commit body states what interrupted the first run" | Replaces the criterion: the worker states what the code establishes, and says so where the cause is not established |
| F3 | **A statement the tree contradicts.** The words name a file, a symbol, a count or a behavior that is not so | The worker's or the reader's evidence from the tree | "Four files have the fault", where one has | States the fact as it is, and reads the sentence against it |
| F4 | **Unbounded reach.** The words bind the work to every case of something without naming the cases, or to the whole of a document | "for every", "any", "all of", "exactly as the design says" | "For every gate run"; "Follow the design's decisions exactly" | Names the cases this item delivers and defers the rest ([§6.2](#62-deferring-a-case)) |
| F5 | **Several behaviors.** The words name behaviors that could each land if the others never shipped | The split design's [signals](./tillr-item-split.md#6-the-signals) for filing | A request for an evaluator, three projections and six commands | Not an amendment: the design seat answers with a split statement |
| F6 | **A criterion that joins clauses.** One criterion holds several testable clauses | The criterion as written | — | Replaces it by one criterion per clause, within the limit of eight |
| F7 | **Against a recorded ruling or decision.** The words ask for what a ruling, a design decision or the repository's `config/tillr/deny-list.json` forbids | The reader's citation of the ruling (structured declared paths are refused deterministically at filing in [§7.6](#76-the-filing-time-deny-list-check)) | — | [§6.3](#63-what-an-amendment-may-not-do); when a worker's `definition` obstacle cites a settled decision that the request did not name (or a non-owner request cites an owner ruling), [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md#11-first-conflict-routing-matrix-d-sdc1-d-sdc2) routes straight to a person on the first conflict ([`OQ-SDC1`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC1), [`OQ-SDC2`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC2)) |

Three things are not flaws in a request, and are not answered by an amendment:

- **The plan is wrong.** A node's task or write list does not fit the change. The plan seat amends the plan ([§7.4](#74-a-flaw-in-the-plan-goes-to-the-planner)).
- **The design does not say.** The request points at a design that is silent or contradicts itself. That is design work, answered in the design document, and the amendment then names the section that answers it ([§6.4](#64-when-a-design-document-also-changes)).
- **The tree already does it.** The item is resolved elsewhere, by the existing route.

## 6. The amendment

### 6.1 What it holds

1. **The reason**: each flaw settled, by its number, with the evidence. An amendment with no reason is refused.
2. **The reading**: for each sentence it qualifies, the sentence quoted from the saved words, and how it is read.
3. **The scope**: what this item delivers, in sentences a verifier can test, and each deferred case with the words of its follow-up or the existing item that owns it.
4. **The criteria**: for each of the request's own criteria, whether it is kept, replaced by new text, or moved to a named follow-up.
5. **The sections of design documents that answer the request**, when there are any.

An amendment is the whole current reading. A later amendment restates everything that still holds and replaces the earlier one; the earlier ones stay in the record. So every reader derives one current statement: the saved words, then the latest amendment.

### 6.2 Deferring a case

Deferring is how an amendment narrows a request without lowering it. The amendment names the case in one sentence, and the drain files a follow-up for it in the same transaction as the amendment.

- **A follow-up is an ordinary request.** Its words are the original's saved words, verbatim, followed by the case. It takes the four standard criteria and any criterion the amendment moved to it.
- **The remaining cases have an owner.** Every amendment that defers also names one follow-up for the cases nobody has named yet.
- **The item keeps what it has.** Its lane, its candidate, its worker's session and its history stay. Nothing is saved at a Git ref and nothing is closed.
- **On the amended item, a gap is filed and a regression is refused.** The verifier is shown the deferred cases. A finding that the item does not handle a deferred case, or a case of the request the amendment's scope does not name, is recorded on the follow-up that owns it when the trunk with the candidate behaves there as the trunk does without it. The item is refused for making the trunk worse, for an unasked change, for a missing test or for not delivering the scope it states. This is the split design's [rule for a part](./tillr-item-split.md#4-the-rules-a-split-keeps), on an item that is not split.
- **Only the owner drops a follow-up.** One closed any other way shows as needing him, on its own page and on the original's.

**Deferring or splitting.** The design seat defers when what stays is one behavior that can land alone and the candidate needs nothing taken out of it. It writes a [split statement](./tillr-item-split.md#71-the-split-statement) when the request is several behaviors, or when part of the candidate must be carved away. A split parent is never amended; its parts are.

### 6.3 What an amendment may not do

| It may not | Because | What happens instead |
| :--- | :--- | :--- |
| Change, shorten or re-order the saved words | P1 | The drain compares every quoted sentence with the saved bytes and refuses a mismatch |
| Drop a sentence or a criterion | P3 | The drain refuses an amendment that leaves one of the request's own criteria unaccounted for. A case nobody will build is released by the owner, in his dated words |
| Add work | P3 | The verifier's first standard criterion covers the amended statement as it covers the words |
| Change one of the four standard criteria | They are the same for every request | Refused by the drain |
| Change a criterion a verdict has frozen | [Criterion repair](./criterion-repair.md#1-the-invariant-the-freeze-protects) owns that | The design seat writes a criterion supersession, when that is built |
| Contradict a recorded owner ruling | P4 | Where the words are the operator's, the amendment reads the request so that it keeps the ruling. Where the words quote the owner and are later than the ruling, only he can say which stands, and the design seat ends on the owner. When a worker raises a `definition` obstacle citing a settled decision, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md#1-first-conflict-routing-and-design-brief-rules) routes blind and non-owner-vs-owner collisions directly to a person |
| Contradict a designer's decision in a design document | The decision is the design seat's to change, in its document | The design seat changes the decision there first, as a design answer, and the amendment cites it |
| Add, edit or remove an item comment in a document | A filed request has none | Refused |
| Carry a verdict or code | The design seat neither judges nor builds | An amendment is prose in fixed fields |

### 6.4 When a design document also changes

A design document is changed when a decision of that design is missing or changes. It is not changed to record how one request is read.

When both are needed, the design seat commits the document change and writes the amendment in the same turn. The amendment names the section, so the worker's brief points at the answer wherever the worker's base is.

### 6.5 How it is recorded

The design seat ends its run with an amendment statement as its output. The drain checks it and records it in one store transaction: the amendment, the criteria it replaces or moves, each follow-up as an item, and each edge. Either all of it is stored or none. Recording is keyed by the item and the amendment's content, so a replay after a crash records nothing twice. The saved words are not written.

The drain checks, and refuses the whole statement with the reason when one fails:

- the reason is present and names at least one flaw from the list;
- every sentence quoted from the saved words is found there byte for byte;
- every one of the request's own criteria is kept, replaced or moved, and none of the standard four is touched;
- no replaced criterion has a verdict;
- every deferred case has follow-up words or names an existing open item, and a follow-up for the remaining cases is named;
- the criteria of the item and of each follow-up fit the limit of eight.

A refused statement goes back to the design seat. Nothing is recorded and the item stays where it was.

### 6.6 In-place editing of open items with audit history

Under [`OQ-RA2`](#OQ-RA2) (owner ruling, 2026-12-02), open items may also be edited in place — singly or in batch — rather than forcing an operator or whale to close and refile them under a new ID. In-place editing complements append-only design amendments rather than replacing them:

- **What may be edited:** Any non-terminal (open) item may have its saved wording (`request_words.words`, updating `words_hash` and `input_hash`), `title`, `task`, non-standard `criteria`, `seat`, `allowed_paths`, `workflow`, or `express` class updated in place while preserving its `item_id`, lane history, and dependency edges. Closed, landed, or withdrawn items are refused. Declared `allowed_paths` edits still pass `D-RA13`'s deny-list check ([§7.6](#76-the-filing-time-deny-list-check)), and edits may not drop owner-ruled scope or contradict a recorded owner ruling (P4).
- **Who may edit:** Operators/whales, planners, fixers, designers, and other authorized roles (`edited_by` is required and recorded on every edit); a worker running on an item or a verifier judging it does not edit that item in place.
- **Full append-only audit history:** Every in-place edit writes an immutable row in `item_edit_history` (recording `edit_id`, `item_id`, monotonic `revision`, `edited_by`, `reason`, `edited_at`, and JSON snapshots of both the prior and updated wording/fields/criteria) and emits an `item.edited` event in the same store transaction. Prior versions are never overwritten or deleted, and `tillr item show`, `/api/v1/items/{id}`, and the Observatory item page display edit history newest-first.
- **Relaxed `words_hash` uniqueness:** `request_words.words_hash` drops its global `UNIQUE` constraint (replaced by a non-unique index on `words_hash`) so an edited item keeps its `item_id` without colliding with earlier or closed requests; idempotent re-filing lookup in `FileRequest` checks matching open items instead of relying on a global unique constraint.
- **Active-run cancellation and verdict reset on wording/criteria changes:** Whenever an in-place edit changes `request_words`, `task`, or `criteria`, the edit transaction increments the item's `edit_revision` and resets prior criterion verification states (`item_criteria.state = ''`). `CheckJudge` / `RecordVerdict` bind `EditRevision` alongside `AmendmentID` so any in-flight verifier output written against an earlier revision is refused as `edit-stale` and re-judged. In `tillr-drain`, when a loop pass observes an active run whose staged `edit_revision` lags the item's current `edit_revision`, the loop cancels that active run (through `activeCancels` and live-run termination) and re-dispatches cleanly against the updated wording.

## 7. When an amendment is called for, and what the worker does meanwhile

### 7.1 The five callers

| Caller | The point | What the call states | What the worker does meanwhile |
| :--- | :--- | :--- | :--- |
| **A reader at filing** ([OQ-RA1](#OQ-RA1)) | After the request is filed, before its first plan or build run | Each flaw found, by number, with the sentence | No worker has started. A request with no flaw found starts at once |
| **The planner** | At the plan step | Each flaw, with the plan it wrote for the rest; or a split call | Nothing is built until the design seat answers, because the plan may change |
| **A worker** | At the end of its run, with its commit | A left-undone list: each sentence or criterion it did not carry out, and one of four reasons ([§7.2](#72-the-left-undone-list)) | It has finished. Its candidate waits for the design seat and then goes to the verifier |
| **The verifier** | At a not-done verdict | Nothing new: the split design's [signals](./tillr-item-split.md#6-the-signals) make the call, and the design seat may answer it with an amendment that defers | The candidate is kept in its lane |
| **The operator** | At any time | The flaw and the evidence | A running worker finishes its run first |

A call made during a run waits for that run to settle. A second call on an item that has one pending is added to the first, so one design turn answers both.

### 7.2 The left-undone list

A worker on a build, edit, docs, test-write or tricky seat that meets a sentence or criterion it cannot carry out does everything else, commits, and lists what it left. Each entry quotes the sentence or names the criterion, and gives one reason:

| Reason | The worker's evidence |
| :--- | :--- |
| It is another seat's | The seat rule it would break |
| The tree does not establish it | What it read, and what that does and does not show |
| The tree contradicts it | The command and its output |
| A recorded ruling or decision forbids it | The ruling, cited |

The worker ends with a `definition` obstacle only when the flaw leaves nothing to build: the request's premise is false, or every part of the work depends on the answer.

A candidate that arrives with a left-undone list goes to the design seat before the verifier. The design seat answers each entry:

- **It stands.** The entry becomes part of an amendment, and the candidate goes to the verifier, which judges it against the amended statement. The worker is not run again.
- **It does not stand.** The request is right as written. The entry goes back to the worker's own session as a finding, as a verifier's finding does.
- **Only the owner can say.** The item waits on him, with the question in a document, by the existing route.

A worker cannot lower its own bar this way. An entry changes nothing until the design seat accepts it, and the verifier is shown the entry, the amendment and the original text.

### 7.3 The design seat's turn

The design seat is given the saved words, every criterion, each pending call with its evidence, the candidate when there is one, the earlier amendments and the list of flaws. It reads the whole request against the list (P6) and answers with one of four things:

| Answer | When | What follows |
| :--- | :--- | :--- |
| **An amendment** | A flaw F1 to F4, F6 or F7 holds | The drain records it. The item goes on from where it was: to its first run, back to its worker's session, or to the verifier |
| **A split statement** | F5 holds, or the candidate must be carved | [The split design](./tillr-item-split.md#7-what-a-split-produces) |
| **No change**, with the reason | The request is right as written | The call's findings return to the caller's seat. The answer is shown, and the same flaw is not called again without evidence the answer did not see |
| **The owner** | Only he can settle it | The item waits on him, with the question written where he reads it |

No landing stands between an amendment and the worker's return: the amendment is in the store and in the next brief, so the worker's base does not have to move. A landing is needed only when a design document changed ([§6.4](#64-when-a-design-document-also-changes)).

### 7.4 A flaw in the plan goes to the planner

A worker whose only obstacle is that its node's task or write list does not fit the change says so, and the item goes to the plan seat, which amends the plan within the unchanged request. No design turn is spent and no design document is written. The route exists for a verifier's `plan-wrong` reason and for a builder during a verification repair; this extends it to an ordinary build worker's report. The worker is still stopped: a node's write list is enforced, so nothing here lets it write outside it.

### 7.5 Failure and edge cases

| Case | What happens |
| :--- | :--- |
| The design run fails or ends with no answer | The item is held on the design seat with the call shown; the existing route for a design run that repeats applies |
| The statement is malformed | Refused whole, with the reason, back to the design seat |
| An amendment is recorded while a verifier's run is in flight | A verdict names the amendment it was judged under. One written under an earlier amendment is discarded and the item is judged again |
| The amendment changes nothing the candidate depends on | The candidate goes on to the verifier without a worker's turn |
| The amendment asks for a change to the candidate | The item returns to its worker's own session with the amendment |
| A call names no flaw from the list | It is refused at once and the caller is told. A flaw that keeps being met and is not on the list is added to the list by a reviewed commit |
| Two calls disagree | Both are in front of the design seat in one turn |
| A follow-up cannot be filed | The transaction fails, and nothing of the amendment is recorded |
| The item is a split parent | It is not amended; the call goes to the part it concerns |
| The item is not a filed request | Not covered: an item with a block in a document keeps its existing path |
| A request in flight on the day a slice ships | Nothing changes for it until its next call |
| A left-undone list arrives with no commit | It is an obstacle, and is treated as one |

### 7.6 The filing-time deny-list check

Candidate settlement already checks every committed change against `config/tillr/deny-list.json` before the gate (`DenyListViolation` in [`deny_list.go`](../../tools/tillr-drain/internal/boundary/deny_list.go)), and that candidate-time guard stays in place. Waiting until candidate settlement to catch an explicitly forbidden path spends a worker run first, so `tillr-item` also checks structured declared paths against `<root>/config/tillr/deny-list.json` when an item is filed (`D-RA13`, a designer's decision from an operator request, which the owner may overturn; [`deny_list.go`](../../tools/tillr-item/item/deny_list.go)):

| Question | Rule (`D-RA13`) |
| :--- | :--- |
| **What the check reads** | Only structured declared paths: `allowed_paths` on `item.record` intake (`tillr item apply`, `tillr item idea`, `tillr item doc-triage`, and newly added `allowed_paths` entries when `apply` updates an existing item) and `--path` / `RequestFiling.Paths` on `tillr item request` (checked before `normalizeRequest` clears `Paths` under `R-VO2` of [the vocabulary](./tillr-vocabulary.md#51-the-work-and-its-statement)). Each cleaned path `P` is matched against `path` entries `E` in `<root>/config/tillr/deny-list.json` by downward prefix containment (`P == E` or `P` starts with `E + "/"`), skipping `content` entries (`"item-declaration"` names candidate diff content) and canonical fork-lane checkouts (`ForkCheckoutPath` under `.forks/lanes/<lane>/<fork>`). Free-text `title`, `task`, `words` and `criteria` are not token-scanned |
| **What a match does** | Refuses the filing synchronously before any row or event is written, returning `item.rejection` with `rule: "denied-path"` (exit `1`) and message `declared path "<path>" matches denied entry "<entry.Path>" (<entry.Reason>)`. Zero rows enter `items`, `request_words` or `events` |
| **How negative prose mentions are spared** | Because the deterministic check reads only structured declared-path fields and never scans free-text tokens, a sentence such as *"Update `tools/tillr-item`; do not touch `vendor/legacy` or `.tillr/`"* files unchanged when no declared path falls under a denied entry |
| **Where prose instructions naming a denied path belong** | Telling *"Edit `vendor/legacy`"* apart from *"Do not touch `vendor/legacy`"* in `title`, `words` or `criteria` is a reading of sentence meaning, not path-prefix matching. That reading is flaw `F7` against `config/tillr/deny-list.json` at the post-filing reader ([§7.1](#71-the-five-callers)), which holds a matched request on the `design` seat via a pending `"filing"` rewrite call rather than refusing at CLI intake (built in Slice 9, `f5bc5ab0`, per [`OQ-RA1`](#OQ-RA1)) |

`ReadDenyList` reads `<root>/config/tillr/deny-list.json` before `store.WriteTx` opens (`apply` uses `--root` when given, the parent of `<repo>/.tillr/<store>` when the store sits under `.tillr`, and `.` otherwise). A repository without `config/tillr/deny-list.json` has an empty deny list and files items unchanged; a malformed `deny-list.json` fails with usage exit `2` before opening the store.

What `D-RA13` is not: it does not match an ancestor prefix against a narrower denied child (declaring `tools/` does not match a denied `tools/secret`, because `tools/` also names allowed siblings while candidate-time `DenyListViolation` still guards `tools/secret`), it does not block non-path updates to an item whose `allowed_paths` already held an entry before `deny-list.json` added it, and it does not run a model synchronously at CLI filing (the post-filing reader runs asynchronously in the drain per [`OQ-RA1`](#OQ-RA1)).

## 8. How the split of responsibilities stays enforced

| Seat | May | May not | What holds it |
| :--- | :--- | :--- | :--- |
| Worker | Build; decline a sentence and say why | Edit a design document; change the words or a criterion; decide that its own entry stands | Its brief's design-document rule; the store is on the deny-list; an entry takes effect only through the design seat; the verifier sees both texts |
| Design seat | Write an amendment or a split statement; change a design document | Build; judge; change the saved words; drop a case | Its task; the drain's checks in [§6.5](#65-how-it-is-recorded); both texts in front of the verifier and on the item page |
| Verifier | Judge against the current statement; state a finding's kind | Write or propose an amendment; ignore one | Its output is a verdict; a verdict names the amendment it judged under |
| Planner | Plan within the statement; amend its own plan; call | Change a criterion | Its output is a plan or a call |
| Reader at filing | Report flaws | Write anything | It is read-only |
| Operator | File; call | Write an amendment | The record is written only from a design run's output |
| Drain | Check and record | Author any text | It copies the statement or refuses it |
| Owner | Release a case; overturn any decision here | — | — |

Two limits on that table. The design-document rule is an instruction in a worker's brief and not a path check: the deny-list (`config/tillr/deny-list.json`) does not name `docs/design/`, and this design adds no fence. And the operator can still close an item and file another by hand; nothing forbids it, and [§11](#11-the-build-in-slices-that-each-land-alone) removes the reasons to.

The split is enforced by who may write which record, not by stopping the worker. The worker never needs to cross the line to keep working, so there is nothing to stop it for.

## 9. What the queue and the status surfaces show

| Surface | What it shows |
| :--- | :--- |
| The item page and `tillr item show` | The saved words. Then each amendment, newest first: when, by which design run, on whose call, the reason, the reading, the scope, each deferred case with its follow-up's state, and each replaced criterion with both texts. Each left-undone list and the answer to each entry. Each "no change" answer |
| A worker's brief | The current amendment, then the saved words, byte-counted at the end |
| The verifier's brief | The same, with every replaced criterion's old text marked *replaced*, the deferred cases, and any left-undone list |
| The queue's reasons | "waiting on the design seat: amendment called by the worker for F2", with the design seat as mover |
| A follow-up's row and page | The request it was deferred from and the case |
| Reports of landed work | An item with deferred cases reads "landed; 2 of 5 deferred cases landed" until the last one lands or the owner releases it |

## 10. How this fits what exists

- **The split.** A split replaces an item by parts under a parent, and the parent's criteria never change. An amendment keeps the item and restates how it is read. The split design's [answer to a call](./tillr-item-split.md#71-the-split-statement) is a split statement or "no split"; this adds a third answer, an amendment that defers. The callers of a split and the five here overlap on purpose: a call reaches the design seat once, and the design seat chooses the answer.
- **Criterion repair.** Before a verdict freezes a criterion, the design seat may rewrite it with no record. An amendment is that act with a record, a reason and both texts shown. After the freeze, [criterion supersession](./criterion-repair.md#5-the-shape-any-repair-has-to-have) applies and an amendment does not. A verifier's refusal of an unlanded candidate is not a freeze, so an amendment written after such a refusal can still make a criterion easier; the guard is visibility.
- **The rule that a build worker does not edit a design document.** Kept whole. What changes is what the worker does when it meets the rule: it finishes and reports instead of stopping.
- **The split design's rule for marking a slice built** ([its section 14](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone)). Unchanged: the mark is the design seat's. Under this design the sentence asking for the mark is flaw F1, and the amendment says whose share it is.
- **The returned worker's base.** [The judge design](./tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32) fixes the base of a worker returned by a landed design answer. An amendment is in the brief whatever the base; the base rule is still needed for an answer that is a document.
- **The design document check.** [That design](./tillr-design-document-check.md) is a read-only check of what an item is about to commit, against written policies, on the cheapest model. It writes nothing, so it is not the rewriter. A reader at filing is the same kind of check at a different point: a request read against a written list.
- **The landing principles.** [A held state names a mover that can still act](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act): a pending call names the design seat. [A surface that hides parked work is a false report](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report): deferred cases are shown on the original. [Land the smallest functional change](./landing-principles.md#15-land-the-smallest-functional-change): deferring is how a request reaches it without being closed.
- **No count.** No call reads a tally or a clock ([§4](#4-the-rules-an-amendment-keeps), P8).

Per round, an amendment removes the landing of the answer and can shorten the restart; the wait for the design seat and the design run remain. The larger effect is in rounds that do not occur: the flaw is read at filing, or the worker is not stopped, or one turn settles what three would. An amendment narrows what is asked; it does not make the candidate right.

## 11. The build, in slices that each land alone

Each slice is staged as a companion-plan task in [`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md) and lands as its own commit. Each is useful on the trunk if no later slice lands, and none makes the trunk worse while the later ones are queued (`D-RA11`, a designer's decision). All ten slices (`s1`, `s2a`, `s2b`, `s3`, `s4`, `s5`, `s6`, `s7`, `s8`, `s9`, `s10a`, `s10b`, `s10c`) are built on `HEAD`. The order puts what only shows facts first, then the record with a person calling for it, then each caller, and then audited in-place editing.

| Slice | What lands | Why it is useful alone | Follows | Status |
| ---: | :--- | :--- | :--- | :--- |
| 1 | The item page (`ItemDetailPane.tsx`, `/api/v1/items/{id}`) and `tillr item show` (`ReadStored` / `ShowWithQuestions`) show a filed request's saved words (`s1`, aligned with [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md#3-surfacing-and-immediate-alert-d-sdc7)) | A reader sees what was asked without opening a brief | — | Built (`0f90aae4`) |
| 2 | The amendment record, without deferral (`s2a`, `s2b`): tracked flaw catalog `config/tillr/request-flaws.json`, append-only store tables and `tillr item amend-call`, `design`-seat dispatch and settlement in `tools/tillr-drain/internal/amendment/`, worker and verifier brief rendering, verdict `amendment_id` binding, and item-page display of every amendment and each replaced criterion's two texts | An operator's correction of a request keeps the item, its candidate and its history | 1 | Built (`9218292a`, `861f5294`) |
| 3 | A definition obstacle on a filed request that routes to `design` is answered by an amendment (`s3`). The design seat is told to read the whole request against the flaws, and to change a design document only where a design decision is missing or changes. A worker returned by an amendment alone waits for no landing | The answer is in the next brief, so the same obstacle is not raised again, and a round costs no gate run and no trunk commit | 2 | Built (`c9097234`) |
| 4 | The left-undone list (`s4`): a worker's brief tells it to finish the rest and list what it left; a candidate with a list goes to the design seat before the verifier; an accepted entry is amended and a rejected one returns to the worker | A worker is not stopped for F1, F2, F3 or F7 when there is other work to do | 2 | Built (`5564852c`) |
| 5 | Deferral (`s5`): an amendment may defer named cases; the drain files each follow-up in the amendment's transaction; the verifier of an amended item is shown the deferred cases and files a gap against the follow-up that owns it; the original's page shows each deferred case's state | Narrowing a request does not mean closing it and filing by hand | 2 | Built (`5a40e136`) |
| 6 | A worker's report that only its node's task or write list is wrong goes to the plan seat (`s6`) | A flaw in a plan costs a plan turn and no design record | — | Built (`79a47f1c`) |
| 7 | The verifier's call is answered by an amendment (`s7`): when `verifierSplitCall` ([`split.go`](../../tools/tillr-drain/drain/split.go), built in [split slice 8](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone)) reaches the design seat, `settleSplitCallRun` also accepts an amendment that defers | An item leaves the repair loop with its candidate in its lane | 5 ([split slice 8](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone) is in the tree) | Built (`a5db215f`) |
| 8 | The planner reports flaws with its plan (`s8`) | A flaw is settled before anything is built on it | 2 | Built (`976db6b9`) |
| 9 | The reader at filing (`s9`), as [`OQ-RA1`](#OQ-RA1) ruled: planned workflows rely on Slice 8's planner flaw calls, while requests that skip planning run a one-time read-only check before the first build worker starts | A flaw readable in the words is settled before any worker starts | 2 | Built (`f5bc5ab0`) |
| 10 | Audited in-place editing of open items (`s10a`, `s10b`, `s10c`), as [`OQ-RA2`](#OQ-RA2) ruled ([§6.6](#66-in-place-editing-of-open-items-with-audit-history)): relax `words_hash UNIQUE`, add `item_edit_history` and single/batch `tillr item edit` with verdict revision binding (`s10a`), cancel active runs on wording/criteria edits in `tillr-drain` (`s10b`), and render edit audit history in Observatory (`s10c`) | Operators/whales, planners, and fixers update open items cleanly in place without close-and-refile churn while preserving full audit history | 2 | Built (`0a304a43`, `250f03e0`, `abec9733`) |

Slices 1 and 6 follow nothing. Slices 3, 4, 5 and 8 each follow only slice 2 and may be built at once in separate lanes.

Each slice's task is written for a build seat alone: it does not ask the worker to mark this table. The design seat marks a slice here when its work lands.

## 12. What this does not do

- **It does not rewrite the owner's words**, in a request or anywhere else.
- **It does not let a worker or a verifier change what is asked.**
- **It does not cover items declared by a block in a document.** Their path is unchanged.
- **It does not replace criterion supersession.** A frozen criterion is still that design's.
- **It does not stop the operator closing and refiling by hand.**
- **It does not add a path fence** on design documents or anything else.
- **Commands, fields, events, store tables and package boundaries live in the companion plan** ([`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md)), so parallel build slices share one specification while this document states the behavioral contract.
- **It does not change the filing guidance.** The guidance tells an operator how to write a request that needs no amendment, and stays the first defense.

## 13. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Edit the saved words in place without audit history | **Partially overturned by [`OQ-RA2`](#OQ-RA2) (2026-12-02):** un-audited overwrite stays rejected, while audited in-place editing of open items with full prior-version history is now adopted ([§6.6](#66-in-place-editing-of-open-items-with-audit-history)) |
| The design seat keeps answering in design documents | Rejected on the measurements of [§2](#2-the-measured-basis): the answer does not reach the brief, each round lands a commit, and one request's reading is recorded in a document about something else |
| A separate janitor seat writes the amendment | Rejected: an amendment restates what finished means, which is the bar. A second seat that writes the bar would need the same context at the same cost |
| The design document check writes it | Rejected: that check is read-only, on the cheapest model. A reader at filing is its kind of work; the rewrite is not |
| The planner writes it | Rejected: the planner is held to the criteria it would be changing |
| The operator writes it | Rejected: the operator wants the queue to drain, and wrote the words in the first place. It may call |
| Let a build worker make small design-document edits, such as marking a slice built | Rejected: it sets aside the ruling that only an item's designer changes a design document |
| Every narrowing is a split with a parent | Rejected: it replaces the item, its lane and its worker's session to take one case out |
| Narrow by closing and refiling | Rejected as the standing mechanism: the history is on a closed item, and each refile is hand work the operator has to notice is needed |
| Stop the worker at every flaw | Rejected by `R-RA1`: a back and forth per flaw is waste |
| Call for an amendment after a number of refusals or obstacles | Rejected: no count routes work |
| Refuse a request at filing for a prose flaw (`F1` to `F7`) | Rejected: the filer is usually an agent that then rewords until the check passes, and a filing check lets some through |
| Scan `title`, `task`, `words` and `criteria` for path-shaped tokens at CLI filing | Rejected: token matching cannot separate *"edit `.tillr/`"* from *"do not touch `.tillr/`"* without brittle negation heuristics, and an agent filer can reword prose around a token check; reading prose meaning against `config/tillr/deny-list.json` is flaw `F7` at the post-filing reader ([§7.1](#71-the-five-callers), [`OQ-RA1`](#OQ-RA1)) |
| File an item with a denied declared path in a held state instead of refusing | Rejected: `items.allowed_paths` would store a forbidden path as an allowed fence, `request_words` would hash-lock the caller's words on a mistaken `--path` flag (`request-differs`), and every structural `apply` and `request` check (`fence-wildcard`, `title-braces`, `workflow-missing`) refuses before writing |

## 14. Risks

| Risk | Mitigation |
| :--- | :--- |
| The design seat lowers a bar to get an item landed | Both texts and the reason are in front of the verifier and on the item page; nothing can be dropped, only deferred to a filed follow-up; only the owner releases a case |
| Follow-ups pile up and are never built | Each is an ordinary queued request, shown on the original with its state; only the owner drops one |
| Workers list what they should have done | An entry takes effect only if the design seat accepts it, and a rejected entry returns as a finding |
| The design seat becomes the queue's narrow point | It already answers every definition obstacle. An amendment needs no landing, one turn settles the request, and how long calls wait is in the queue's reasons |
| A flaw on the list is wrong, and good requests are sent to the design seat | The design seat answers "no change", which is shown; the list is a tracked file |
| The amendment and a design document disagree | The amendment cites the section and does not restate it; a decision is changed in its document first |
| A deferred case hides a regression | A gap is filed only where the verifier shows the trunk with the candidate behaves as the trunk does without it; a finding it cannot classify is a regression, as in the split design |

## Open Questions

None. Both [`OQ-RA1`](#OQ-RA1) and [`OQ-RA2`](#OQ-RA2) are settled in the [Decision Ledger](#decision-ledger) below.

## Decision Ledger

`R-RA1`, [`OQ-RA1`](#OQ-RA1), and [`OQ-RA2`](#OQ-RA2) quote the owner's dated words verbatim. Every `D-RA*` row below is the designer's decision (prompted by an operator-filed request), never an owner ruling, and the owner may overturn any of them (`D-RA1` through `D-RA3` are overturned where they barred in-place edits or restricted edits to the design seat, per [`OQ-RA2`](#OQ-RA2)). All ten slices (`s1`–`s10c`), [`OQ-RA1`](#OQ-RA1), [`OQ-RA2`](#OQ-RA2), and `D-RA1` through `D-RA13` (including [`deny_list.go`](../../tools/tillr-item/item/deny_list.go)) are built on `HEAD`.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-RA1 | **Owner ruling** (2026-11-21): *"the way a ticket was written should not have such a huge impact on the work of implementing it... If somehow the criteria of the ticket or whatever implies that it's going to be hard to deliver, then we should give the permission to the right part of this design to rewrite it to be better."* ([§1](#1-the-ruling)) | 2026-11-21, owner | [§1](#1-the-ruling) | Slices 1–10 (`0f90aae4`–`abec9733`) |
| <a id="OQ-RA1"></a>[`OQ-RA1`](#OQ-RA1) | **Owner ruling (2026-12-02, Option A / planner-integrated pre-worker review):** Every request should be inspected by an agent before going to a worker (because the worker's identity and constraints vary). When a request already passes through a planner (`plan` seat, e.g., `planned-build@v1`), the planner is the natural seat to read it for flaws (Slice 8 already supports planner flaw calls, and [`OQ-RA2`](#OQ-RA2) lets planners edit open items in place with audit history) rather than adding a redundant pre-read; when a request skips planning (e.g., `single-worker@v1` or human-filed requests), a cheap pre-worker reader / planner check reads it against `config/tillr/request-flaws.json` before the first worker starts. Also trace the root cause of flaws in model/whale-filed requests specifically rather than relying only on a second model pass. Owner's verbatim words: *"I haven't filed any itmes directly ,so weren't these filed throug hthe whale? my first reaction is that some model should certainly look at any request from a human ,but in this case I think it alread ywas looked at and filed by a model so no tsure how another would help. I think we need ot trce theses issues more specifically in this case, but in general, I think there should absolutely be an agent that looks at the request before it goes to a worker becaues who knowsk what the owrker is. don't we send tings to planners already? maybe that's the right seat"* | 2026-12-02, owner | Decision Ledger | Built (Slice 9, `f5bc5ab0`; whale-filed flaw root-cause audit remains operational follow-up) |
| <a id="OQ-RA2"></a>[`OQ-RA2`](#OQ-RA2) | **Owner ruling (2026-12-02, Option B+; overturns [`D-RA1`](#D-RA1)–[`D-RA3`](#D-RA3) on immutability and design-seat-only editing):** Allow in-place editing of open items' saved wording and fields (single item or batch) with a full audit history recording prior versions and who made each edit. Editing is not restricted to the design seat: operators/whales, planners, fixers, and other authorized roles may update open items in place. Relax the global `words_hash UNIQUE` constraint so edited items keep their ID without colliding, and cancel active runs / reset prior verification verdicts when wording changes. Owner's verbatim words: *"editing seems like a great idea, especially with an audit history. ... I've already had a whale close and reopen an item to get around this, so it's not a blocker to making these changes, this just prevents clean changes. ... planners, fixers, whale, probably others should be able to update items too. I think B is the answer, but it seems like it goes beyond that a bit."* | 2026-12-02, owner | [§6.6](#66-in-place-editing-of-open-items-with-audit-history), Decision Ledger | Built (Slice 10: `0a304a43`, `250f03e0`, `abec9733`) |
| <a id="D-RA1"></a>D-RA1 | **Partially overturned by [`OQ-RA2`](#OQ-RA2) (2026-12-02, owner).** Previously restricted rewrites to the design seat only. Under [`OQ-RA2`](#OQ-RA2), operators/whales, planners, fixers, and other authorized roles may also edit open items in place with audit history. | 2026-11-21, designer; overturned 2026-12-02, owner | [§4](#4-the-rules-an-amendment-keeps) (P2), [`OQ-RA2`](#OQ-RA2) | Built ([`settle.go`](../../tools/tillr-drain/internal/amendment/settle.go), `861f5294`) |
| <a id="D-RA2"></a>D-RA2 | **Partially overturned by [`OQ-RA2`](#OQ-RA2) (2026-12-02, owner).** Previously kept saved request words strictly immutable behind append-only amendments. Under [`OQ-RA2`](#OQ-RA2), open items may be edited in place with full audit history of prior versions. | 2026-11-21, designer; overturned 2026-12-02, owner | [§4](#4-the-rules-an-amendment-keeps) (P1), [`OQ-RA2`](#OQ-RA2) | Built ([`amendment.go`](../../tools/tillr-item/item/amendment.go), `9218292a`) |
| <a id="D-RA3"></a>D-RA3 | **Partially overturned by [`OQ-RA2`](#OQ-RA2) (2026-12-02, owner).** Previously forbade changing saved request words in place. Under [`OQ-RA2`](#OQ-RA2), authorized roles may edit open items' saved wording in place with audit history; dropping owner-ruled scope or contradicting an owner ruling remains forbidden. | 2026-11-21, designer; overturned 2026-12-02, owner | [§6.3](#63-what-an-amendment-may-not-do), [`OQ-RA2`](#OQ-RA2) | Built (`RecordAmendment` in [`amendment.go`](../../tools/tillr-item/item/amendment.go), [`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)) |
| D-RA4 | **Designer's decision; the owner may overturn it.** Nothing is dropped: a narrowed case is deferred to a follow-up filed in the same transaction, and only the owner releases one | 2026-11-21, designer | [§4](#4-the-rules-an-amendment-keeps) (P3), [§6.2](#62-deferring-a-case) | Built ([`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), `ReleaseDeferred`, `5a40e136`) |
| D-RA5 | **Designer's decision; the owner may overturn it.** An item with deferred cases keeps its lane, candidate and session and lands when its stated scope is met. On it a gap in a deferred or unnamed case is filed against the follow-up and a regression is refused. **Rejected:** every narrowing is a split with a parent | 2026-11-21, designer | [§6.2](#62-deferring-a-case) | Built ([`amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), [`verifier_call.go`](../../tools/tillr-drain/internal/amendment/verifier_call.go), `5a40e136`, `a5db215f`) |
| D-RA6 | **Designer's decision; the owner may overturn it.** The seven flaws of [§5](#5-the-flaws), kept as a tracked list, and the three things that are not flaws in a request | 2026-11-21, designer | [§5](#5-the-flaws) | Built ([`request-flaws.json`](../../config/tillr/request-flaws.json), `9218292a`) |
| D-RA7 | **Designer's decision; the owner may overturn it.** A worker that meets a flaw finishes the rest, commits and lists what it left; it ends with an obstacle only when nothing can be built. An entry takes effect only if the design seat accepts it | 2026-11-21, designer | [§7.2](#72-the-left-undone-list) | Built ([`amendment_left_undone.go`](../../tools/tillr-item/item/amendment_left_undone.go), [`left_undone.go`](../../tools/tillr-drain/internal/amendment/left_undone.go), `5564852c`) |
| D-RA8 | **Designer's decision; the owner may overturn it.** The design seat reads the whole request against the flaws on any call and answers with an amendment, a split statement, "no change" or the owner. A design document changes only where a design decision is missing or changes | 2026-11-21, designer | [§7.3](#73-the-design-seats-turn), [§6.4](#64-when-a-design-document-also-changes) | Built ([`brief.go`](../../tools/tillr-drain/internal/amendment/brief.go), [`obstacle_amendment.go`](../../tools/tillr-drain/internal/amendment/obstacle_amendment.go), [`verifier_call.go`](../../tools/tillr-drain/internal/amendment/verifier_call.go), [`planner_call.go`](../../tools/tillr-drain/internal/amendment/planner_call.go)) |
| D-RA9 | **Designer's decision; the owner may overturn it.** A flaw in a plan node's task or write list goes to the plan seat and not to the design seat | 2026-11-21, designer | [§7.4](#74-a-flaw-in-the-plan-goes-to-the-planner) | Built (`builderPlanWrong` in [`verify_return.go`](../../tools/tillr-drain/drain/verify_return.go), `79a47f1c`) |
| D-RA10 | **Designer's decision; the owner may overturn it.** The saved words, every amendment, every replaced criterion's two texts and every left-undone list are shown on the item page and to the verifier. The owner is not asked to approve an amendment; he sees it | 2026-11-21, designer | [§9](#9-what-the-queue-and-the-status-surfaces-show) | Built ([`show.go`](../../tools/tillr-item/item/show.go), [`serve.go`](../../tools/tillr-view/serve.go), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx), [`judge.go`](../../tools/tillr-drain/drain/judge.go)) |
| D-RA11 | **Designer's decision; the owner may overturn it.** The build is ten slices that each land alone, in the order of [§11](#11-the-build-in-slices-that-each-land-alone) ([`tillr-request-amendment-plan.md`](./tillr-request-amendment-plan.md)) | 2026-11-21, designer | [§11](#11-the-build-in-slices-that-each-land-alone) | Built (Slices 1–10, `s1`–`s10c`) |
| D-RA12 | **Designer's decision; the owner may overturn it.** No call is made by a count of attempts, refusals or obstacles, or by elapsed time | 2026-11-21, designer | [§4](#4-the-rules-an-amendment-keeps) (P8) | Built ([`amendment.go`](../../tools/tillr-item/item/amendment.go), [`settle.go`](../../tools/tillr-drain/internal/amendment/settle.go)) |
| D-RA13 | **Designer's decision; the owner may overturn it.** Filing checks structured declared paths (`allowed_paths` on `item.record` intake and `--path` / `RequestFiling.Paths` on `tillr item request`) against `<root>/config/tillr/deny-list.json` before opening a write transaction and refuses a match with `denied-path` carrying the matched entry's `reason`, writing neither row nor event; free-text prose is not token-scanned at CLI filing (prose `F7` against the deny list belongs to the post-filing reader gated on [`OQ-RA1`](#OQ-RA1)), and candidate-time `DenyListViolation` stays. **Rejected:** token-scanning prose for paths at CLI filing; filing a declared-path match in a held state | 2026-11-30, designer | [§7.6](#76-the-filing-time-deny-list-check), [§13](#13-alternatives-considered) | Built ([`deny_list.go`](../../tools/tillr-item/item/deny_list.go)) |
