---
title: "A question and its design reach the trunk ahead of their item, and nothing is rebased"
status: in-review
stage: DESIGN
updated: 2026-12-23
tags:
  - tillr
  - graphs
  - landing
  - design
summary: "How a question for the owner, and the design documents it is about, land on the trunk before the item that raised them: a cut of those documents onto the trunk tip, the ordinary gate, post-gate compliance and the review-seat live-design fact-and-ledger audit (OQ-RJ4), the lander, and the item's next take-in. The item branch is never rewritten. Every design change lands early."
next: "Tasks el1 through el6 (2c03f827, 1477521f, 6a64102c, a7f881d5, 84ded70a, 18c9e4ae), document_paths (ee9aa561; git-lean charter migration in 65e0e34e; sync path widening in 0540170a), post-gate early_cut compliance + live-design audit (7324c8b2, 6c788339, 850ea0dd, ff8c177d), and D-EL8 (d6b30ed9) are built on main (2c2514a86449); build D-EL9 (reviewed plan-split early-cut definition parity and unavailable-cut conflict-whale recovery); review D-EL1 to D-EL9; unblock OQ-EL3 once giving an item up is designed."
depends-on:
  - tillr-graph-is-the-path.md
  - ../reference/tillr-per-step-question-holds.md
---

# A question and its design reach the trunk ahead of their item, and nothing is rebased

**Status:** 2026-12-23. Companion implementation plan in [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) (all six tasks `el1` through `el6` retired as already built on `97e4eb74aefa`). All build slices (`el1` through `el6`) and [`D-EL8`](#D-EL8) are built on `2c2514a86449`: `document_paths` validation and matching (`ee9aa561`, `2c03f827` in `tools/tillr/definition/`; legacy `landing.json` later retired in `65e0e34e` in favor of `tools/tillr/definition/builtin/git-lean/definition.json`, with `Loop.withSyncDocumentPaths` added in `0540170a` in `tools/tillr-drain/drain/owner_question.go`), `landings.kind` (`2c03f827` in `tools/tillr-land/`, `tools/tillr-item/`, `tools/tillr-drain/obstacles/`, with schema registration in `tools/tillr-land/schema/schema.go`), detached three-way cuts and merge take-in (`1477521f` in `tools/tillr-drain/internal/earlycut/`), item-branch `conflict-design` routing with preserved objector sessions (`6a64102c` in `tools/tillr-drain/drain/` and `tools/tillr-item/item/`), owner-question early cuts and merge take-in (`a7f881d5` in `tools/tillr-drain/drain/`), non-blocking early landings for every design answer (`84ded70a` in `tools/tillr-drain/drain/`, `tools/tillr-drain/landed_cost.go`, and `tools/tillr-drain/internal/bgactors/early_cut.go`), post-gate `early_cut` compliance plus the `review`-seat live-design audit ([`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4), built in `7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`), `tillr-view` display plus utility/reference/status docs (`18c9e4ae`, task `el6`), and trunk-mode `conflict-answer@v1` non-final landing kind (`d6b30ed9`, [`D-EL8`](#D-EL8)). [`D-EL9`](#D-EL9) (reviewed plan-split early-cut definition parity and unavailable-cut `conflict-whale` recovery) is decided and awaiting build. [`OQ-EL3`](#OQ-EL3) remains blocked until giving an item up is designed. [`OQ-EL1`](#OQ-EL1) (together with [`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6), `D-DR2` in [the landing review design](./tillr-diff-review.md#decision-ledger), [`OQ-DP1`](./tillr-design-document-check.md#decision-ledger), and [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)) is the owner's ruling; the `D-EL1` to `D-EL9` rows of the ledger are the designer's decisions, which the owner may overturn, and await review.

> **In short.** Landing design early is safe once the worker stays on its own branch, because what makes a worker stale is being started anew from the trunk, not the design being there. So an item's documents can be copied onto the trunk tip, gated and landed like any candidate, and the item branch picks them up at its next take-in with no history rewritten.

**Why it matters.** The owner reads and answers questions in Vantage, which serves the trunk. A question that lives only on an item's branch is one the owner cannot see, and an item waiting on it would wait forever.

**The shape.** One new command node, the cut, which builds a documents-only candidate on the trunk tip. The existing gate run and land attempt carry it. The existing take-in brings it back under the branch. The owner's answer returns as a fact that names the question.

**Cost.** An item may have more than one landing: one for its deliverable, and one for each time its documents go ahead. Each early landing costs a gate run, a landing and a proof. A design on the trunk can outlive the item that wrote it.

**Start at [Section 3](#3-the-operation)** for how an early landing works, step by step. [Section 6](#6-always-or-only-with-a-question) says which endings trigger one and what that costs.

**Needs your ruling:** None. **Blocked:** [OQ-EL3](#OQ-EL3), until giving an item up is designed.

**Reads with:** [Implementation plan](./tillr-early-design-landing-plan.md), [review rules](./tillr-review-rules.md) and [the compliance officer](./tillr-design-document-check.md) (post-gate compliance and the `review`-seat live-design fact-and-ledger audit [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4) before an early-landed live design merges), [the graph design](./tillr-graph-is-the-path.md) (the parent: every node kind and rule used here is its own, and [Section 8](#8-amendments-to-the-parent) lists what it carries for this design), [per-step question holds](../reference/tillr-per-step-question-holds.md) (planning buildable tasks ahead of blocked [`OQ-EL3`](#OQ-EL3)), [the landing principles](./landing-principles.md) (a landing change is checked against them).

---

## 1. The ruling and what it leaves open

The parent commits every design edit on the item's branch (its rule R11). The owner ruled ([OQ-GP6](./tillr-graph-is-the-path.md#OQ-GP6)) that when an item raises a question for the owner, the question and the design text that changed land on the trunk, and that the operation gets its own design if it is complicated. This document is that design.

| | |
| :--- | :--- |
| **Settled by the owner** | A question for the owner, and the design text that changed, land on the trunk. Every design answer lands this way, not only one that carries a question ([OQ-EL1](#OQ-EL1)) |
| **Decided here** | The operation ([Section 3](#3-the-operation)); what exactly lands ([Section 4](#4-what-lands-early)); how the answer comes back ([Section 5](#5-the-owners-answer)) |
| **Blocked** | What becomes of early-landed documents when their item is given up ([OQ-EL3](#OQ-EL3)) |

The parent's rules bind this design unchanged: no counts and no clocks (R1), no guess triggers (R2), the owner reached only by a written question (R3), work built on the latest trunk (R8), and a done node never changes.

## 2. The words

The parent's words keep its meanings: node, in fog, fixed, done, claim, ending, objection, item branch, take-in, fact, wait, seat. Three are added.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Early landing** *(coined here)* | A landing on the trunk of some of an item's documents, before the item's deliverable lands | Not the item's landing. The item is still unlanded, and its block is not retired |
| **Cut** *(coined here)* | A command node that builds a candidate commit on the trunk tip holding only documents, and the candidate it builds | Not a rebase and not a take-in. It writes nothing to the item branch |
| **Document paths** *(coined here)* | The path patterns a landing definition declares as prose a person reads and no program builds or runs. Only files matching them may be in a cut | Not the item's fence. A document may be inside or outside it |

Custom charters declare `document_paths` explicitly in their definition JSON; the retired `git-landing` charter originally declared `"document_paths": ["docs/**/*.md"]` (`ee9aa561`). After `65e0e34e` retired `tools/tillr/definition/landing.json` in favor of `git-lean` ([`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and [`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json), which declare no static `document_paths`), `Loop.withSyncDocumentPaths` in [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) dynamically extends the built-in `git-lean` charter with `<dir>/**/*.md` for every configured `[sync] design_dirs` entry and exact paths for `[sync] roadmaps`.

## 3. The operation

### 3.1 The nodes

An item's node ends, having changed documents that must be read on the trunk. The trigger is that ending and nothing else ([Section 6](#6-always-or-only-with-a-question) says which endings). The policy function then adds:

```mermaid
flowchart LR
    E[node ends<br/>documents changed] --> C[cut]
    C -->|cut| G[gate run]
    C -->|empty| Q
    G -->|pass| P[compliance +<br/>live-design audit]
    P -->|pass| L[land attempt]
    L -->|landed| Q[owner question,<br/>when one was asked]
    Q -->|answered| R[resume the objector]
    R -.->|preceded by| T[take-in]
```

| Step | Node | What it does |
| :--- | :--- | :--- |
| 1 | **cut** | Reads the item branch's pinned head and the trunk tip. For each path to land, merges three ways: the path at the trunk commit the branch last took in, at the head, and at the tip. Commits the result with the tip as its parent |
| 2 | **gate run** | Runs the gate on that candidate ([Section 3.4](#34-what-the-gate-checks)) |
| 2a | **post-gate compliance & live-design audit** | Runs matched compliance rulebooks on `compliance` ([`OQ-DP1`](./tillr-design-document-check.md#decision-ledger), [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1)) and the live-design fact-and-ledger audit on `review` ([`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)) concurrently before merging ([Section 3.4](#34-what-the-gate-checks)) |
| 3 | **land attempt** | The lander puts the candidate on the trunk, unchanged in how it works: it checks that the verdict binds the candidate, squashes it onto the tip and records the landing, marked as early with the item and the cut |
| 4 | **take-in** | Not added by this operation. The parent already runs one before the item's next node that needs the worktree. The branch and the trunk now hold the same text in those documents, so the merge is clean and the branch's difference from the trunk is its remaining work |

The cut's endings are `cut` with the candidate and its paths; `empty`, when the tip already holds the same text; and `conflict` with the paths, when another landing changed the same lines.

**When it may run.** At once. The cut reads a head that a done node recorded, which cannot change, and writes only a new commit that no node has read. It never touches the item branch, so it needs no quiet moment and interrupts nothing. A read-only node of the item that is running keeps the head it was claimed with.

**One at a time per item.** A second cut of the same item is added after the first one's land attempt. It reads the head pinned when it is claimed, so it carries anything written since, and ends `empty` if nothing was.

**The item's own landing overtakes it.** When a node of the item ends `submitted`, a cut still in fog is removed with its followers: the item's landing carries the documents. A cut already claimed finishes; identical text landing twice merges clean.

### 3.2 When a step fails

| What happens | What follows | Who learns |
| :--- | :--- | :--- |
| The cut or its land attempt ends `conflict` | The parent's conflict rule: the session that last wrote those paths is resumed on the latest trunk, after a take-in, and reconciles on the item branch. The cut is added again after it | That session |
| The gate refuses the cut, or post-gate compliance / live-design audit objects | The refusal or objection (`reviewcheck.CombineReturn`) resumes the `design` session that wrote the documents (stopping for the owner on an identical repeat per [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2) and [`D-RJ4`](./tillr-review-rules.md#D-RJ4)), followed by a new cut | That session (or the owner on a repeated objection) |
| The trunk is red on a check that reads the documents, and the cut does not fix it | The land attempt waits, by the parent's one waiting rule, with the remedy as mover. An owner question behind it waits too, and the item is under "draining" | The trunk panel |
| A proof later attributes a red to the early landing | The parent's revert, then the documents' session is resumed with the check's output | That session |
| The fixing session is a writer, and another writer of the item is running | The fix is claimed when that writer ends. The early landing is later; no other node waits on it | The item page shows the cut waiting on the writer |
| A branch design answer adds new child tasks or dependencies (`Loop.branchAnswerAddsTasksOrDependencies`), and no qualifying document-only cut can be prepared (for instance, a custom charter omits the `BodyRef` plan file from `document_paths`, `nonLanding` mode is active, or definition/path selection fails) | Keep the lane pinned at the reviewed branch head (`pinLane`), record `DesignRunID` and `DesignBranchHeadSHA` on the conflict, skip `recordBlockAnswer` and `queueAsyncEarlyCut`, and hold the conflict on `conflict-whale` (`Status: "raised"`, `WaitingOn: "whale"`, `Mover: "whale"`) naming the exact blocker, pinned ref (`refs/tillr/runs/<runID>`), and recovery options rather than re-raising unchanged work to `design` ([Section 6.2](#62-reviewed-plan-splits-and-unavailable-early-cuts-d-el9), [`D-EL9`](#D-EL9)) | The whale (`conflict-whale`, `rung:whale`) |
| An asynchronous early cut for a held plan split (`Status: "awaiting"`, `WaitingOn: "design"`, non-empty `DesignBranchHeadSHA`) ends `earlycut.OutcomeEmpty` or hits a setup/build error before verification | `OutcomeEmpty` only means the three-way merged tree equals `trunkTip` (`merge3` returns `tip` when `head == base` even if `tip != head`). Settle the held conflict once from trunk via `recordBlockAnswer` and signal a pass **only** after verifying every selected cut path (including `BodyRef`) has the identical blob at `trunkTip` and `branchHead`. If `trunkTip` differs from `branchHead` on any selected cut path, or on an unrecoverable setup/build error (definition lookup, `ensureCommitInRoot`, `revParse`, `BuildCut`, `prepareCutWorktree`), skip `recordBlockAnswer`, preserve `DesignRunID` and `DesignBranchHeadSHA`, and escalate the held conflict to `conflict-whale` with the mismatched paths/error and pinned ref instead of logging and leaving it stranded in `awaiting`/`design` ([Section 6.2](#62-reviewed-plan-splits-and-unavailable-early-cuts-d-el9), [`D-EL9`](#D-EL9)) | Drain settles verified-identical `empty`; the whale learns of mismatched `empty` or setup/build errors (`conflict-whale`) |

> [!WARNING]
> **A reverted early landing removes the documents from the branch at the next take-in.** The branch took in the trunk that held them, the trunk then removed them, and a merge reads that as the trunk's newer change and applies it cleanly. So the resume after such a revert is told which documents were pulled, and restores them from the head its earlier node recorded, which still exists because nothing was rewritten.

### 3.3 Why nothing is rebased

The effect wanted is that the trunk holds the design and the branch holds only what remains. A literal "integrate, then rebase" gets there by rewriting every commit on the branch, and that is where it meets the parent's invariant that a done node never changes.

| | Cut, land, take-in by merge | Integrate, then rebase |
| :--- | :--- | :--- |
| **When it may run** | Any time; it does not write the branch | Only when no node of the item is running, since every running node's base would vanish under it |
| **Heads recorded by done nodes** | Still ancestors of the branch | Unreachable from the branch. The records stay, and name commits the branch does not contain |
| **A session resumed later** | Its transcript's commits are in `git log` | Its transcript names commits that are gone from the branch, and it must be told to distrust its own memory |
| **A commit that mixed design and work** | Untouched; the design half is simply equal to the trunk | Replayed; its design half becomes an empty change or a conflict |
| **What "only the remaining work" is true of** | The branch's difference from the trunk, which is all the lander ever lands | The commit list as well |
| **Cost** | Merge commits on the branch | A history that reads cleanly |

The design takes the first. The second buys a tidier commit list on a branch nobody reads, and pays with records that stop being checkable. It follows that the take-in must merge: with early landings the choice between merge and rebase is visible in the record, so it is not the implementer's.

### 3.4 What the gate checks

- **The same gate, with no documents tier.** The candidate is an ordinary commit on the tip. The gate's document checks are what can fail: links and anchors, and the rules in [the repository guide](../../AGENTS.md#documents-state-the-evidence-never-cite-scratch). One of them matters here: a document that cites a commit found only on the item branch is refused, and returns to its writer.
- **No item-criterion judge and no code landing review - instead, post-gate compliance and the live-design fact-and-ledger audit.** A cut has no item criteria (those are judged when the item's deliverable lands) and skips the code landing review (`D-DR2` in [the landing review design](./tillr-diff-review.md#decision-ledger), [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). After the gate passes and before the land attempt, `postGateReview` (`tools/tillr-drain/drain/judge_landing.go` and `tools/tillr-drain/internal/postgatereview/`, built in `850ea0dd` and `ff8c177d`) runs two read-only checks in parallel so the owner never meets an unreadable or factually false live design on the trunk:
  1. **Post-gate compliance (`compliance` seat, [`OQ-DP1`](./tillr-design-document-check.md#decision-ledger), [`OQ-DP4`](./tillr-design-document-check.md#decision-ledger), [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1)):** `design-document-style` on live design documents (`SKETCH`, `DESIGN`, `DECIDED`, `BUILT`, excluding `docs/design/*-plan.md` per designer decision [`D-RJ1`](./tillr-review-rules.md#D-RJ1), which the owner may overturn) and `implementation-plan-style` when a companion plan is cut ([`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5)).
  2. **Live-design fact-and-ledger audit (`review` seat, [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)):** By the owner's 2026-11-20 ruling (`c92f06c1` - *"B - Add a narrow fact-and-ledger audit on the review seat"*), a fresh `review`-seat session (`reviewcheck.AuditBrief` and `ValidateAudit` in `tools/tillr-drain/internal/reviewcheck/audit.go`) checks live design documents against `HEAD` for four closed factual categories (`unquoted-owner-ruling`, `missing-designer-label`, `false-tree-claim`, `false-built-claim`) without second-guessing framed `OQ-*` trade-offs. Under designer decision [`D-RJ6`](./tillr-review-rules.md#D-RJ6) (which the owner may overturn), when [`conflict-answer@v1`](../../config/tillr/workflows/conflict-answer@v1.json)'s `check` step already passed on the same `head_sha`, `postgatereview.Classify` / `reviewrules.ClassifyCandidate` (given a passing `reviewrules.CheckArtifact` for `reviewrules.ConflictAnswerWorkflow` bound to `head_sha`) marks that audit satisfied rather than running a duplicate `review` session.
- **No take-in before it.** The cut is already on the tip. If the trunk moves before the landing, the lander's three-way merge places it, as it does for every candidate.
- **tillr's own check.** Every changed path of the candidate is a path the cut named, and every such path matches the document paths. A failure is a tooling defect, since the cut builds nothing else.

**What a cut costs at the gate and proof.** Each gate check declares the paths it reads, and a result is remembered by its inputs. At the pre-merge gate, a `docs/`-only cut skips `go-affected`, `go-build`, `go-vet`, `format` and `workflows` (`TestChangeMarkdownRunsAllDeclaredChecksAgainstCallerBase` in [`change_checks_test.go`](../../tools/gate/change_checks_test.go)), running only the fast checks whose `reads` is `"."`; `documents` remembers passes per changed document blob and linked inputs in [`change_common.go`](../../tools/gate/change_common.go) ([the gate's guide](../../tools/tillr-gate/README.md#declaration-directories)). At the after-merge proof, none of the whole-module `go-test-*.json` checks lists `docs/design/` in `reads` (`rg -n 'docs/design/' tools/gate/go-test-edges.json tools/gate/checks/go-test-*.json` returns nothing), so their remembered passes stand across a `docs/design/`-only tip (`LoadHeavyProgress` in [`heavy_progress.go`](../../tools/tillr-drain/heavyrun/heavy_progress.go)) and only the heavy tree checks declaring `docs/` ([`tillr-docs.json`](../../tools/gate/checks/tillr-docs.json) and [`pack-sync-test.json`](../../tools/gate/checks/pack-sync-test.json)) re-run.

## 4. What lands early

**Whole documents, chosen by path.** A cut holds the documents the triggering node changed, plus any its ending names as needed to read the question. Each lands as it stands at the branch head, merged with the trunk's copy. A named path outside the document paths ends the naming node `refused-by-check`. A node that changed no document and names none gets no cut; when a branch design answer adds new child tasks or dependencies (`Loop.branchAnswerAddsTasksOrDependencies`) and therefore requires a verified document-only cut carrying its `BodyRef` plan file before those tasks may be imported, an unavailable cut preserves the candidate and holds on `conflict-whale` rather than importing unlanded tasks or redispatching unchanged design work ([Section 6.2](#62-reviewed-plan-splits-and-unavailable-early-cuts-d-el9), [`D-EL9`](#D-EL9)).

| Way to separate design from work | Verdict |
| :--- | :--- |
| **By path, whole file** | Chosen. The trunk gets a document that a node wrote and read as a whole |
| **By commit**, replaying the designer's commits | Rejected. A commit that also touched code cannot be replayed without it, and an earlier unlanded edit to the same file makes the replay conflict for no one's reason |
| **By the designer's lines only** | Rejected. The trunk would hold a version of the document that no node ever wrote, read or checked |
| **By a path guess**, such as "anything under a docs directory changed on the branch" | Rejected. It lands documents nobody asked to show, which is a guess |

**What comes along.** A whole file carries every change the branch made to it, by any node.

- **The item's own block,** when it lives in a cut document. The trunk's copy of the block then matches the branch's. That is harmless: a block on the trunk describes work that is not built yet. The definition in force is still the latest revision recorded in the graph, as the parent rules; the store keeps both readings and the view shows them equal. Sync reads the changed block on the trunk and re-runs nothing (R2). The block is retired at the item's deliverable landing.
- **A rewrite's edit** to that block. A rewrite reaches the trunk with its item only when its document did not go ahead.
- **A new item block** a designer added to the document. It becomes an item when the cut lands, by ordinary intake.
- **A worker's edit to the same document.** A worker who wrote "built" beside a ruling before the code merged would make the document false on `main`. Both the triggering node's brief and `reviewcheck.AuditBrief`'s `false-built-claim` / `false-tree-claim` check on the `review` seat ([`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4); [Section 3.4](#34-what-the-gate-checks), [Section 10](#10-risks)) guard against landing an unbuilt claim on an early cut.

**Degenerate cases.** A question whose anchor is not in the named document at the node's head is `missing-output`, as the parent rules for an owner named without a question. A document deleted on the branch is deleted by the cut. Two items cutting the same document meet as a `conflict` in the second cut.

## 5. The owner's answer

**The event is "question Q in document D was answered", with the answer.** No rule reads a trunk hash or a changed file.

**An answer counts when it is committed on the trunk.** The question index reads the trunk commit, not the checkout, and writes the fact once for each question: the document, the question id, the answer's text and the trunk commit that holds it. The drain already works this way. An uncommitted edit to a document records no answer ([the drain's guide](../../tools/tillr-drain/README.md#owner-decisions-in-documents); the test `TestUncommittedOwnerAnswerDoesNotChangeTheConflict` pins it), and uncommitted content in the main checkout belongs to the owner, so tillr never commits it.

**An answer given in a Vantage review is not yet an answer to tillr.** Vantage never writes the repository. The answer reaches the document when an agent records it there, and counts when that commit is on the trunk. Which session does that inside tillr is not designed here.

A later edit to the answer is not an event (R2); a changed ruling is the owner objecting on the item, which the parent already makes an event.

**What follows the fact.**

1. The owner question node ends `answered`. The item leaves "needs you".
2. The objector is resumed with the question's id and the answer, word for word. Its take-in brings the committed answer under the branch.
3. The resumed session folds the ruling into the design on the item branch, as the design seat does for any ruling. The fold lands when that node ends ([Section 6](#6-always-or-only-with-a-question)).

## 6. Always, or only with a question

**Always** (owner ruling [OQ-EL1](#OQ-EL1)). A cut is added in two cases:

- a node ends with an objection naming the owner;
- a design answer ends `answered` having changed documents. The objector's resume does not wait for it.

A design seat's work node is not included: for a design item the document is the deliverable, and it lands judged, with the item.

**The drain previously did neither.** Before `el3`–`el5`, a design answer that passed the gate landed by itself, and a new worker was then started from the trunk ([the drain's guide](../../tools/tillr-drain/README.md#a-design-run-that-ends-without-answering)). The design reached the trunk at once, and the price was the first worker's session.

**Early landing does not make workers stale.** The staleness in the pre-`el3` drain came from starting a new worker from the trunk, at a commit that is neither the one the answer was written against nor the one the first worker stood on. Under the parent the answer is committed at the objector's head and the same session resumes from it. Whether a copy of that text is also on the trunk changes nothing the worker reads.

The alternative, landing early only a change that carries a question, was not taken:

| | Only with a question (rejected) | Always (ruled) |
| :--- | :--- | :--- |
| **Other items reading the design** | See it when the item lands. Until then they need an inter-item edge and wait | See it at once and build on it. They may build on a design whose work is later given up |
| **Two items' designs in conflict** | Found when the second item lands, after work was built on both | Found at the second cut, while the designer's session is warm |
| **After the owner answers** | The trunk shows the answer; the folded ruling waits for the item | The fold lands when the designer ends |
| **An item given up** | Its design never lands, except what a question took ahead | Its design stays on the trunk ([Section 7](#7-an-item-that-is-given-up)) |
| **Landings per item** | One, plus one per question | One deliverable landing, plus one documents landing for each design answer |
| **Rules** | Two cases: questions land early, other design does not | One: a designer's documents land when the designer ends |

**What "always" costs.**

- **One more landing for each design answer that changes a document.** Each is a gate run, a landing and a proof of the new tip; both tiers skip the Go build and test suites on a `docs/`-only cut ([Section 3.4](#34-what-the-gate-checks)).
- **A design can outlive its work.** When an item is dropped after its design landed, the design stays on the trunk until someone takes it out ([OQ-EL3](#OQ-EL3)).
- **A document can say more than is built.** A worker who edited the same file has its words on the trunk before its code ([Section 4](#4-what-lands-early)). Nothing checks that. This is the ordinary state of a repository where a design and its item blocks are on the trunk before the work is; the ledger's built column says what exists.

### 6.1 Trunk-mode conflict answers (`D-EL8`)

Not every `conflict-answer@v1` / `BlockConflict` candidate goes through an asynchronous detached cut (`queueAsyncEarlyCut` in `tools/tillr-drain/drain/owner_question.go`, invoked from `tools/tillr-drain/drain/loop.go`). When `conflictAnswerSkipsObjectorHead` (`tools/tillr-drain/drain/blocked.go`) is true - for instance when an objector raised `OBSTACLE: definition` without committing (`ObjectorHeadSHA == LastTakeInSHA`) or after a landing conflict - or when `ObjectorHeadSHA` is empty or `TriageVersion` is non-empty, `verifyStepOnce` (`tools/tillr-drain/drain/loop.go`) gates and lands the answer directly from the lane worktree before `completeItem` (`tools/tillr-drain/drain/workflow_exit.go`) routes `HasBlockConflict: true` to `answerBlock` (`tools/tillr-drain/drain/blocked.go`).

Designer decision [`D-EL8`](#D-EL8) (which the owner may overturn) separates two concepts that `Candidate.LandingKind` previously conflated:

1. **Recorded receipt kind (`landings.kind`, passed to `tillr-land --kind`):** Under owner ruling [`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2) and designer decision [`D4`](./tillr-state-machines.md#D4) in [`tillr-state-machines.md`](./tillr-state-machines.md), `landings.kind` remains strictly two-valued (`final` and `early`, enforced by `NormalizeKind` in `tools/tillr-land/land/landing.go`, `--kind` in `tools/tillr-land/main.go`, and `candidate_records.kind` `CHECK (kind IN ('final', 'early'))` in `tools/tillr-land/schema/ddl/ddl.go`). Only a deliverable landing that closes the parent item records `kind = 'final'`. Because a `conflict-answer@v1` / `BlockConflict` landing never completes the parent item (`recordBlockAnswerThen` refuses terminal transitions and returns the item to `in-queue` or an `owner` hold), `landArgs` in `tools/tillr-drain/drain/step_check.go` passes `--kind early` whenever `c.LandingKind == "early" || c.BlockConflict != nil` (built in `d6b30ed9`). Recording `landings.kind = 'early'` keeps `statepartition.Reconcile` (`tools/tillr/statepartition/reconcile.go`) from emitting `FaultFinalReceiptOpen` (`final-receipt-on-open-item`) on the reopened parent item.
2. **Drain workflow routing (`Candidate.LandingKind`):** `Candidate.LandingKind == "early"` remains reserved for detached three-way document cuts staged in `cutWorktreePath(laneID)`. Trunk-mode `BlockConflict` candidates keep `Candidate.LandingKind` empty (`""`) so they retain trunk-mode drain routing: pre-gate `designBlockAnswer` / `validateObstacleAmendment` checks and `prepareCandidate` (with `retireBlock == false`) in `tools/tillr-drain/drain/loop.go`, `conflictFix` on squash conflicts (rather than `handleEarlyCutConflict`), ordinary gate/post-gate refusal handling (rather than `handleEarlyCutGateRefusal`), `candland.StateCandidateFinalLanded` completion (the non-early-cut drain completion route in `tools/tillr-drain/internal/candland/candidate-landing.sm` and [`candidate-landing-transitions.md`](../reference/candidate-landing-transitions.md), which calls `answerBlock` with `MarkItemLanded: false` without calling `cleanupCutWorktree` or `recordEarlyCutGraph`), and `abandon` on lane cleanup in `finishCandidateOutcome` (`tools/tillr-drain/drain/settle_judge.go`). `finalLandedReceipt` (`tools/tillr-drain/drain/loop.go`) stays `final`-only and returns early when `candidate.LandingKind == "early" || candidate.BlockConflict != nil` (built in `d6b30ed9`), while `durableLandedRun` continues recovering any landed run by `run_id` regardless of `kind`.

**Rejected alternatives:**

- **Setting `Candidate.LandingKind = "early"` on trunk-mode `BlockConflict` candidates** misroutes them into detached cut-worktree handlers (`handleEarlyCutConflict`, `handleEarlyCutGateRefusal`, `cleanupCutWorktree`, `recordEarlyCutGraph`, `releaseItemLaneWithoutReset`) and skips `designBlockAnswer`, `validateObstacleAmendment`, and `prepareCandidate`.
- **Adding a third `landings.kind` value in `tillr-land`** adds an unnecessary `candidate_records` DDL migration and churns every `landings.kind` reader across `tillr-land`, `tillr-item`, `tillr-view`, `tillr-drain`, and `statepartition`, when [`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2) already classifies intermediate non-closing design landings as `'early'`.
- **Transitioning the parent item to `landed` on a conflict-answer landing** violates owner ruling [`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2), because a `conflict-answer@v1` run on the `design` seat never implements or verifies the item's deliverable.

### 6.2 Reviewed plan splits and unavailable early cuts (`D-EL9`)

**Diagnosis on `2c2514a86449`:** Commit `df95e7a6` installed the no-premature-sync guard in `tools/tillr-drain/drain/loop.go` using `Loop.branchAnswerAddsTasksOrDependencies` (`tools/tillr-drain/drain/blocked.go`): when a branch-mode `BlockConflict` answer (`LandingKind != "early"`, `TriageVersion == ""`, `ObjectorHeadSHA != ""`, `!ConflictAnswerOnTrunk`) adds new plan tasks or unsatisfied dependencies, the loop holds the conflict in `awaiting`/`design` until the asynchronous early cut lands on trunk instead of importing children from an unlanded lane ref. Two defects in `tools/tillr-drain/drain/owner_question.go` and `tools/tillr-drain/drain/loop.go` currently turn that guard into a dead-end loop:

1. **Missing `git-lean` / `[sync]` document-path widening in asynchronous early cuts:** After `65e0e34e` retired `landing.json` in favor of built-in `git-lean` (whose static `DocumentPaths` is empty), `0540170a` added `Loop.configuredDefinition` and `Loop.withSyncDocumentPaths` in `tools/tillr-drain/drain/owner_question.go` and wired them into owner-question helpers (`prepareOwnerQuestion`, `ownerQuestionDefinition`), but left `Loop.earlyCutPaths` and `Loop.executeAsyncEarlyCut` calling raw `Loop.readDefinition`. On repositories using built-in `git-lean`, asynchronous early cuts therefore see empty `DocumentPaths` and return `earlycut.OutcomeNoDocuments` (`hasCut == false`), and `loop.go` does not check whether the conflict's own `BodyRef` file is included in the selected cut paths.
2. **Dead-end re-raise to an isolated designer and stranded async holds:** When `branchAnswerAddsTasksOrDependencies` is true and `!hasCut`, `tools/tillr-drain/drain/loop.go` clears `DesignRunID`, re-raises `Status = "raised"`, `WaitingOn = "design"` telling an isolated lane designer `"no early cut lands on trunk; answer them on trunk"`, and still invokes `queueAsyncEarlyCut`. An isolated designer cannot write directly to trunk, so each redispatch repeats the same reviewed plan split until `runhistory.EvaluateCircuitBreaker` trips the `15,000,000`-token `retry-circuit-breaker` with zero failed attempts. Separately, in `Loop.executeAsyncEarlyCut`, both `earlycut.OutcomeEmpty` and setup/build errors (`readDefinition`, `ensureCommitInRoot`, `revParse`, `BuildCut`, `prepareCutWorktree`) return without settling or escalating a held `awaiting`/`design` conflict.

Designer decision [`D-EL9`](#D-EL9) (which the owner may overturn) settles the recovery contract directly from standing rulings ([`OQ-EL1`](#OQ-EL1), [`D-EL3`](#D-EL3), [operating rulings](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) on spend circuit breakers, no silent fallbacks, and `conflict-whale` routing without owner holds, and [landing principles](./landing-principles.md#4-every-outcome-is-state-changing) on state-changing outcomes and live movers):

1. **Shared early-cut definition with built-in `git-lean` parity:** Both `Loop.earlyCutPaths` (extended with a diagnostic helper returning `(paths []string, blocker string)`) and `Loop.executeAsyncEarlyCut` resolve `document_paths` through one shared early-cut definition helper so `earlycut.SelectPaths` and `earlycut.VerifyCutCandidate` agree:
   - Read the raw charter with `rawDef, err := l.readDefinition(ctx)` and test `isBuiltinGitLean(rawDef)` **before** widening.
   - Apply `Loop.withSyncDocumentPaths(rawDef)` so built-in `git-lean` admits `<dir>/**/*.md` for every `settings.Sync.EffectiveDesignDirs()` entry (defaulting to `settings.DefaultDesignDirs`, `"docs/design/"`) and exact paths for `[sync] roadmaps`.
   - Strictly when `isBuiltinGitLean(rawDef)` is true, also admit the item's own synced Markdown `BodyRef` file, its `item.CompanionParentPath` parent if `.md`, and its `DesignDoc` if `.md` (escaped with `globLiteral`), so roadmap-linked Markdown plans outside `[sync] design_dirs` still receive a verified document-only cut under built-in `git-lean`.
   - Custom charters (including any custom charter named `git-lean` where `!isBuiltinGitLean(rawDef)`) keep their declared `document_paths` boundary unchanged (`TestCustomGitLeanDeclarationKeepsItsDocumentBoundary`). Non-document paths, including worker code commits on `ObjectorHeadSHA`, are never selected or admitted; `earlycut.BuildCut` and `earlycut.VerifyCutCandidate` continue to produce a strictly document-only candidate on `trunkTip`.
2. **Required `BodyRef` coverage before holding for async cut:** When `Loop.branchAnswerAddsTasksOrDependencies` is true, a safe cut is available only when the selector succeeds with non-empty `paths` **and** (when `BodyRef` names a file) that `BodyRef` file is in `paths`. When it is available, hold the conflict (`Status = "awaiting"`, `WaitingOn = "design"`, `DesignRunID = candidate.RunID`, `DesignBranchHeadSHA = candidate.HeadSHA`) and call `queueAsyncEarlyCut`. Never import child tasks or dependencies from an unlanded branch ref; once the early cut lands, `recordBlockAnswer` reads `BodyRef` from trunk and calls `syncAnswerBlock` once to import the new tasks and dependencies.
3. **Preserve and hold on `conflict-whale` when no safe cut can be prepared:** When `Loop.branchAnswerAddsTasksOrDependencies` is true and no qualifying document-only cut is available (for example, a custom charter's `document_paths` omits the `BodyRef` plan file, `nonLanding` is set, repo root or lane target is missing, or definition/path selection returns an error):
   - Keep the lane pinned at `candidate.HeadSHA` (`pinLane` at `refs/tillr/runs/<runID>`) and record `c.DesignRunID = candidate.RunID` and `c.DesignBranchHeadSHA = candidate.HeadSHA`.
   - Do **not** call `recordBlockAnswer` (preserving the no-premature-sync guard) and do **not** call `queueAsyncEarlyCut`.
   - Save the conflict with `c.Status = "raised"`, `c.WaitingOn = "whale"`, `c.Mover = "whale"` (which `conflictDecision` in `tools/tillr-drain/drain/blocked.go` surfaces as `ReasonConflictWhale` with `DeferredBy = c.DesignRunID`, mapped in `holdrules.Rules["conflict-whale"]` to `HandlerWhale` / `rung:whale`).
   - Record the precise actionable blocker in `c.Text`: why no safe document-only cut could be prepared (the unmatched `BodyRef` / changed paths and charter name, `non-landing` mode, or the exact definition/selector error), the preserved commit SHA and `refs/tillr/runs/<runID>`, and the concrete recovery actions (declare the document path in the charter's `document_paths` or `[sync]` config and retry, or land the document-only change to trunk and sync without landing objector code). Never re-raise to `design` asking an isolated designer to `"answer them on trunk"`, and never emit `conflict-owner` or `obstacle-owner`.
4. **Verify blob equality on `OutcomeEmpty` and escalate mismatches or setup/build errors in `executeAsyncEarlyCut`:** When `Loop.executeAsyncEarlyCut` runs for a held conflict (`latest.Status == "awaiting" && latest.WaitingOn == "design" && latest.DesignBranchHeadSHA != ""`):
   - On `earlycut.OutcomeEmpty`, do **not** assume `trunkTip` holds the reviewed split text on `OutcomeEmpty` alone: `BuildCut` returns `OutcomeEmpty` whenever the three-way merged tree equals `trunkTip`, and `merge3` (`tools/tillr-drain/internal/earlycut/earlycut.go`) returns `tip` whenever `head == base` even if `tip != head`. Compare the Git blob of every selected cut path (including `BodyRef`) at `trunkTip` against `branchHead`:
     - If every selected cut path has the identical blob at `trunkTip` and `branchHead`, trunk truly holds the reviewed document text; settle the held conflict once from trunk via `recordBlockAnswer` (with `LandingKind: "early"` and `HeadSHA: trunkTip` so `recordBlockAnswerWith` reads from trunk and runs `syncAnswerBlock` once) and call `l.actors.SignalPass()`.
     - If any selected cut path differs between `trunkTip` and `branchHead` (or blob comparison fails), do **not** call `recordBlockAnswer`; preserve `DesignRunID` and `DesignBranchHeadSHA`, save `Status = "raised"`, `WaitingOn = "whale"`, `Mover = "whale"` (`ReasonConflictWhale`) naming the mismatched path(s) and pinned ref (`refs/tillr/runs/<runID>`), and call `l.actors.SignalPass()`.
   - On an unrecoverable setup/build error (definition lookup, `ensureCommitInRoot`, `revParse`, `BuildCut`, `prepareCutWorktree`), preserve `DesignRunID` and `DesignBranchHeadSHA`, save `Status = "raised"`, `WaitingOn = "whale"`, `Mover = "whale"` (`ReasonConflictWhale`) with the exact error and pinned ref, and call `l.actors.SignalPass()`.
   - `earlycut.OutcomeConflict` (`handleEarlyCutConflict`) and gate/post-gate refusal (`handleEarlyCutGateRefusal`) keep their existing [Section 3.2](#32-when-a-step-fails) repair paths.
5. **Retain spend circuit breakers:** Keep `runhistory.EvaluateCircuitBreaker` (`retry-circuit-breaker`, `15,000,000`-token generation ceiling) active even when `FailedAttempts == 0`; stopping unchanged paid redispatch on unavailable cuts prevents hitting that ceiling unnecessarily while keeping the ceiling intact.

**Rejected alternatives:**

- **Re-raising `WaitingOn = "design"` asking the lane designer to `"answer them on trunk"`:** Impossible for an isolated lane designer and loops unchanged paid work until the `15,000,000`-token generation breaker fires.
- **Landing the whole branch head when no cut is available:** Violates [`D-EL1`](#D-EL1) and [`D-EL3`](#D-EL3) and would land unverified worker code commits sitting on `ObjectorHeadSHA`.
- **Importing child tasks or dependencies from the unlanded branch ref:** Violates [the graph design](./tillr-graph-is-the-path.md#37-the-item-branch-and-the-latest-trunk) ("Other items read decisions on trunk, never another item's unlanded branch") and the no-premature-sync guard (`df95e7a6`).
- **Settling from trunk on `earlycut.OutcomeEmpty` without checking blob equality against `branchHead`:** `merge3` can return `tip` when `head == base` while `tip != head`, so `OutcomeEmpty` alone does not prove the reviewed split text or its tasks and dependencies exist on trunk.
- **Silently widening custom charters' `document_paths` or emitting `conflict-owner`:** Violates [`D-EL3`](#D-EL3) (`TestCustomGitLeanDeclarationKeepsItsDocumentBoundary`), the no-silent-fallbacks principle, and [operating ruling 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).

## 7. An item that is given up

tillr has no act of giving an item up. An item can be closed, and closing changes nothing on the trunk. Neither the parent nor this document designs giving up, so what becomes of documents that went ahead cannot be settled yet. It is [OQ-EL3](#OQ-EL3), blocked until that design exists. Until then a closed item's documents stay on the trunk.

**The proposal for then: a designer takes them out.** The item's last node is a design answer that removes from those documents what should not outlast the item and keeps what is a ruling, in the document's ledger. Its documents are cut and landed, and the graph is then complete. A plain revert of the early landings is rejected: it deletes the owner's answers with the questions, and it fails once another item has edited the same text.

## 8. Amendments to the parent

[The graph design](./tillr-graph-is-the-path.md) carries everything this design needs from it, in its own text:

- **Rule R11** says a document that a design answer changed, or that carries a question for the owner, reaches the trunk by an early landing.
- **The cut** is among its node kinds, the take-in merges, and an answered question is a fact.
- **Its rule table** follows a design answer that ended `answered` having changed documents with a cut, and claims a repair of a refused or conflicting cut after the item's running writer ends. The objector's resume does not wait for the cut.
- **A dependent item** reads a decision on the trunk once the design answer's documents land. An item that depends on the work, and not only on the decision, gets an inter-item edge until the item lands.
- **Its migration table** has a step for the cut and the owner question, and a later step for landing every design answer's documents.

## 9. Migration and drafted items

The two items below are the parent's migration steps for this design. The parent's earlier steps neither wait on them nor change for them: design answers are first committed on the branch only, and until the first item below is built an item that names the owner is handled as the drain handles it today.

**State that already exists.** Design answers landed by the drain's separate design landing are on the trunk and need nothing. An item waiting on the owner under the drain's holds is imported by the parent's rule; its question is already on the trunk, so its cut ends `empty`.

These are drafted items from the parent's migration order: proposals in prose, not filed, which nothing reads and from which nothing is dispatched; the synced, per-file build tasks for the current tree live in [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md).

#### Land a question for the owner, and its documents, ahead of the item

When a designer on an item's branch writes a question only the owner can answer, the owner cannot see it on the trunk. This item copies the documents the question is in onto the trunk through the ordinary gate and lander, shows the item under "needs you" once they are there, and resumes the same session with the answer. The item's branch is never rewritten.

- **Paths:** `tools/tillr-drain/`, `tools/tillr-land/`, `tools/tillr-view/`, `config/tillr/`, `yolo-packs/tillr/`, `docs/`
- **Waits on:** Route an objection to a design answer on the item's own branch.
- **c1:** A node that ends with an objection naming the owner is followed by a cut whose candidate sits on the trunk tip and changes only the documents that node changed or named. A test asserts the candidate's parent and its changed paths.
- **c2:** The cut is gated and landed by the same gate and lander as any candidate, and its landing is recorded as early, with the item and the cut. The item is still unlanded and its block is still on the trunk. A test asserts all three.
- **c3:** The owner question node becomes ready only when the cut has landed or ended `empty`. A test asserts the item is not under "needs you" while the cut is at the gate.
- **c4:** No commit on the item branch is rewritten. After the early landing and the next take-in, every head an earlier node recorded is an ancestor of the branch, and the branch's difference from the trunk leaves the landed documents out. A test asserts both.
- **c5:** An answer committed on the trunk ends the owner question `answered` with the question's id and the answer's text. An uncommitted edit to the document, and an unrelated trunk commit, end nothing. A test asserts each.
- **c6:** The objector's session is resumed with the answer after its take-in. No new session is started. A test asserts the session id and the message.
- **c7:** A refused cut returns to the session that wrote the documents with the gate's output, and a conflicting cut to the session that last wrote the conflicting paths. A test asserts each.
- **c8:** The take-in merges. Tests that assert a design answer and a rewrite reach the trunk only in the item's landing cover only documents that did not go ahead.

#### Land every design answer's documents when it ends

Once design answers are committed on the item's branch, a design answer reaches the trunk only when its item lands, so other items and the owner read an older design until then. This item lands a design answer's documents as soon as the designer ends, beside the worker's resume, which does not wait.

- **Paths:** `tools/tillr-drain/`, `config/tillr/`, `yolo-packs/tillr/`, `docs/`
- **Waits on:** Land a question for the owner, and its documents, ahead of the item.
- **c1:** A design answer that ends `answered` having changed a document is followed by a cut of those documents. One that changed none is followed by none. A test asserts both.
- **c2:** The objector's resume is claimed without waiting for the cut, its gate run or its landing. A test holds the cut at the gate and asserts the resume runs.
- **c3:** A second cut of one item waits for the first one's landing. A cut in fog is removed when a node of the item ends `submitted`. A test asserts both.
- **c4:** A resume that repairs a refused or conflicting cut starts only after the item's running writer has ended. A test asserts the order.
- **c5:** A design seat's work node is followed by no cut. A test asserts a design item's document reaches the trunk only in the item's landing.

## 10. Risks

| Risk | What is done about it |
| :--- | :--- |
| **A document lands saying something is built that is not,** because a worker edited the same file | The triggering node's brief says its documents are read ahead of the work, the gate refuses a citation of a branch-only commit, and [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)'s post-gate `review`-seat live-design audit (`false-built-claim`, `false-tree-claim` in `tools/tillr-drain/internal/reviewcheck/audit.go`) checks every early-cut live design against `HEAD` before it merges |
| **A reverted early landing silently strips the branch** | The resume after the revert restores the documents from its recorded head ([Section 3.2](#32-when-a-step-fails)) |
| **Every early landing makes the tip unproven** and schedules a proof | Whole-module `go-test-*` checks omit `docs/` from `reads`, so only `tillr-docs` and `pack-sync-test` re-run at proof ([Section 3.4](#34-what-the-gate-checks)) |
| **A worker writes the question itself and then runs for hours after the answer** | The trunk holds the answer, because an answer counts only once it is committed there. The fold waits for that node's end |
| **Other items build on a design that is then withdrawn** | The withdrawal is a document change they take in; a conflict goes to the session that wrote the lines. The queue planner orders what it can see |

**What this does not cover.** How an item is given up. Which session records an answer the owner gave in a Vantage review. Spend ceilings on early landings. The gate's checks and the lander's internals, which are unchanged. Per-file build detail lives in [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md).

---

## Decision Ledger

[OQ-EL1](#OQ-EL1) is the owner's ruling, which also accepts the operation as a whole. The `D-EL1` to `D-EL9` rows are the designer's decisions that work the operation out in detail; the owner may overturn any of them, and all await review. [OQ-EL2](#OQ-EL2) is closed without a ruling, for the reason its row gives.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-EL1 | **Owner ruling: always.** Every design change made while an item is being built is landed on the trunk right away, by the operation this document designs: "let's go with always and this design." Merge or rebase is left to the design. The reason: "I think not landing them immediately creates too many issues." Landing early only a change that carries a question is not taken. | 2026-11-18 | [Section 6](#6-always-or-only-with-a-question) | Yes (`2c03f827`, `1477521f`, `6a64102c`, `a7f881d5`, `84ded70a`, `18c9e4ae`) |
| <a id="D-EL1"></a>`D-EL1` | **Designer's decision (the owner may overturn this).** An early landing is a cut on the trunk tip, the ordinary gate run and land attempt, and the item's next take-in. The item branch is never rewritten. **Rejected:** a literal rebase, which may run only when the item is idle and leaves done nodes naming commits the branch does not hold. | 2026-11-17 | [Section 3](#3-the-operation) | Yes (`1477521f`, `6a64102c`, `a7f881d5`, `84ded70a`) |
| <a id="D-EL2"></a>`D-EL2` | **Designer's decision (the owner may overturn this).** The take-in merges. **Rejected:** leaving merge or rebase to the implementer, which early landings make visible in the record. | 2026-11-17 | [Section 3.3](#33-why-nothing-is-rebased) | Yes (`1477521f`, `a7f881d5`) |
| <a id="D-EL3"></a>`D-EL3` | **Designer's decision (the owner may overturn this).** A cut holds whole documents by path: those the triggering node changed, and those its ending names. Only document paths qualify (`document_paths` on charter definitions, extended for built-in `git-lean` from `[sync]` config via `Loop.withSyncDocumentPaths` after `65e0e34e` retired `landing.json`). **Rejected:** replaying commits, and landing only the designer's lines. | 2026-11-17 | [Section 4](#4-what-lands-early) | Yes (`ee9aa561`, `2c03f827`, `1477521f`, `65e0e34e`) |
| <a id="D-EL4"></a>`D-EL4` | **Designer's decision (the owner may overturn this).** The item's block may land early inside a cut document. The definition in force stays the graph's latest revision. **Rejected:** stripping the block from the cut, which lands a file no node wrote. | 2026-11-17 | [Section 4](#4-what-lands-early) | Yes (`2c03f827`, `a7f881d5`) |
| <a id="D-EL5"></a>`D-EL5` | **Designer's decision (amended by owner rulings [`OQ-DP1`](./tillr-design-document-check.md#decision-ledger) and [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4); the owner may overturn the designer parts).** The gate for a cut is the same gate with no item-criterion judge, no code landing review (`D-DR2`), and no take-in, followed before landing by post-gate compliance (`compliance` seat) and the live-design fact-and-ledger audit (`review` seat, [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4); satisfied when `conflict-answer@v1` already passed on `head_sha` per [`D-RJ6`](./tillr-review-rules.md#D-RJ6)). **Rejected:** a separate documents gate tier. | 2026-11-17 | [Section 3.4](#34-what-the-gate-checks) | Yes (`7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`, `a7f881d5`, `84ded70a`) |
| <a id="D-EL6"></a>`D-EL6` | **Designer's decision (the owner may overturn this).** The answer returns as a fact naming the question, written once the answer is committed on the trunk. tillr writes no answer onto the trunk itself. **Rejected:** resuming on a changed trunk hash; taking an uncommitted edit as the answer, which the drain refuses; and a fact written by the view, which cannot exist because Vantage never writes the repository. | 2026-11-18 | [Section 5](#5-the-owners-answer) | Yes (`a7f881d5`; `TestUncommittedOwnerAnswerDoesNotChangeTheConflict`) |
| <a id="D-EL7"></a>`D-EL7` | **Designer's decision (the owner may overturn this).** The worker's resume does not wait for the design's early landing, and a repair of that landing waits for the item's writer. **Rejected:** holding the worker until the design lands, which stops work behind a red trunk. | 2026-11-17 | [Section 6](#6-always-or-only-with-a-question) | Yes (`84ded70a`) |
| <a id="D-EL8"></a>`D-EL8` | **Designer's decision (the owner may overturn this).** Keep `landings.kind` strictly two-valued (`final` and `early` per [`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2) and [`D4`](./tillr-state-machines.md#D4)). Pass `--kind early` in `landArgs` (`tools/tillr-drain/drain/step_check.go`) whenever `c.LandingKind == "early" || c.BlockConflict != nil` so trunk-mode `conflict-answer@v1` / `BlockConflict` landings record `landings.kind = 'early'` without tripping `FaultFinalReceiptOpen`, while leaving `Candidate.LandingKind` empty (`""`) on trunk-mode `BlockConflict` candidates so they keep trunk-mode drain routing (`prepareCandidate`, `conflictFix`, `candland` `answerBlock`, and `abandon`) instead of detached cut-worktree routing. **Rejected:** setting `Candidate.LandingKind = "early"` on trunk-mode conflict answers, adding a third `landings.kind` value, or transitioning the parent item to `landed`. | 2026-12-16 | [Section 6.1](#61-trunk-mode-conflict-answers-d-el8) | Yes (`d6b30ed9`) |
| <a id="D-EL9"></a>`D-EL9` | **Designer's decision (the owner may overturn this).** Resolve asynchronous early-cut `document_paths` in both `Loop.earlyCutPaths` and `Loop.executeAsyncEarlyCut` through one shared helper that applies `Loop.withSyncDocumentPaths` (plus the item's own synced Markdown `BodyRef`, `item.CompanionParentPath`, and `DesignDoc` strictly when `isBuiltinGitLean(rawDef)` holds, leaving custom charters untouched). For a branch answer that adds tasks or dependencies (`Loop.branchAnswerAddsTasksOrDependencies`), require the `BodyRef` file to be in the selected cut paths before holding in `awaiting`/`design` and queueing an async cut; when no qualifying document-only cut can be prepared, keep the lane pinned at `candidate.HeadSHA`, record `DesignRunID` and `DesignBranchHeadSHA`, skip `recordBlockAnswer` and `queueAsyncEarlyCut`, and hold on `conflict-whale` (`ReasonConflictWhale`) with the exact blocker, pinned ref (`refs/tillr/runs/<runID>`), and recovery actions instead of re-raising unchanged work to `design`. In `executeAsyncEarlyCut` for a held `awaiting`/`design` conflict, treat `earlycut.OutcomeEmpty` as trunk-settled via `recordBlockAnswer` **only** after verifying every selected cut path (including `BodyRef`) has the identical blob at `trunkTip` and `branchHead` (because `merge3` can return `tip` when `head == base` even if `tip != head`); escalate mismatched `OutcomeEmpty` or unrecoverable setup/build errors to `conflict-whale` while preserving `DesignRunID` and `DesignBranchHeadSHA`. Retain `runhistory.EvaluateCircuitBreaker` token-ceiling enforcement with zero failed attempts. **Rejected:** re-raising `WaitingOn = "design"` asking an isolated designer to `"answer them on trunk"`, landing a whole branch head containing objector code, importing tasks from an unlanded branch ref, settling on `OutcomeEmpty` without blob-equality verification, silently widening custom charters, or emitting `conflict-owner`. | 2026-12-23 | [Section 6.2](#62-reviewed-plan-splits-and-unavailable-early-cuts-d-el9), [Section 3.2](#32-when-a-step-fails) | No |
| `OQ-EL2` | **Closed without a ruling: the drain as built already settles it. The owner may overturn this.** The question asked whether an answer typed into a document and not committed counts. It does not: an answer counts when it is committed on the trunk, and tillr never commits in the owner's checkout. | 2026-11-18 | [Section 5](#5-the-owners-answer) | Yes: answer sync reads the trunk commit, and `TestUncommittedOwnerAnswerDoesNotChangeTheConflict` pins it |

---

## Open Questions

2. 🔒 **OQ-EL3: When an item is given up, what happens to its design that already reached the trunk?**

   <!-- vantage: question id=OQ-EL3 blocked-on="a design of how an item is given up, which does not exist yet" -->

   Waits on a design of how an item is given up. tillr has no such act: an item can be closed, and closing changes nothing on the trunk. The question becomes askable when that design exists and says what closing does to an item's branch and to its early landings. Nothing is built that depends on the answer.

   **Answer:**
   > _(empty - fill in when decided)_
