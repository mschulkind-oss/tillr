---
title: "Before an item's commits land, an agent with no memory of writing them reads the diff and checks it against what was claimed"
status: in-review
stage: DESIGN
updated: 2026-12-24
tags:
  - tillr
  - landing
  - review
  - judge
  - design
summary: "Every in-scope code or config landing under [review] in .tillr.toml (OQ-RJ2) gets one post-gate review before landing, by a fresh read-only agent on the review seat alongside any parallel compliance check: it reads the diff, the item, and the tree, omitting missing-test when every in-scope file is config or prose (D-RJ3). Documents-only and out-of-scope landings skip the landing review (D-DR2, OQ-RJ2), objections return uncounted to the writing session, and an identical repeat enters the whale-routed repeat breaker (OQ-DR2 and operating-rulings #1.9)."
next: "Re-audited on 2026-12-22 against the current tree and kept at DESIGN. dr1 (ee9aa561; retired in the plan via Cancelled by ruling under D-DR14) and post-gate scope, landing-reader, return-routing, and repeat-key slices from rj1–rj4 are built; dr2–dr9 still own the review seat, unified criterion retirement (dr7), workflow deferral (dr8), the git-lean charter (dr9, D-DR15), cannot-judge movers, tillr-view/why/store enforcement, and live spend. dr2 was split on 2026-12-24 (D-DR16). OQ-DR4 needs an owner ruling; OQ-DR3 remains blocked on a live repeated objection."
design-audit:
  content-sha256: "dd8173d28e71d719081aa835db6c4a17fefe0f3ca154a789b6448175d82b7288"
  open-oqs:
    - OQ-DR3
    - OQ-DR4
---

# Before an item's commits land, an agent with no memory of writing them reads the diff and checks it against what was claimed

**Status:** 2026-12-22. Re-audited against `3537bed9b836829a43a22f16795490721fc858ee` by reading the named design, plan, review-routing, verdict, and drain paths. This remains `stage: DESIGN`: [`OQ-DR4`](#OQ-DR4) is a genuine owner choice about landing with a non-blocking late finding, while [`OQ-DR3`](#OQ-DR3) waits for live disagreement evidence and holds no build slice. The companion plan in [`tillr-diff-review-plan.md`](./tillr-diff-review-plan.md) cuts the unbuilt work as `dr2` through `dr9`, after `dr2` was split on 2026-12-24 ([`D-DR16`](#D-DR16)); `dr1` is built and retired there via `Cancelled by ruling` under [`D-DR14`](#D-DR14).

The landing-review foundation and post-gate execution path are present. `dr1` (`ee9aa561`) supplied verdict, path-classification, brief, and evidence-key helpers; the `rj1`, `rj3`, and `rj4` slices (`7324c8b2`, `850ea0dd`, `ff8c177d`) supplied `[review]` scope, strict landing verdict validation, parallel post-gate readers, writer returns, and identical-repeat keys. The unified `judgeCandidate` / workflow-evaluator move, complete cannot-judge movers, required-review landing receipt, dedicated user-visible review history, and live-spend measurement remain unclosed in this plan. The 2026-12-19 owner ruling in [Operating rulings §1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) supersedes the old owner-wait destination for a repeat breaker: the repeated objection and writer response are retained, but the mover is the whale.

> **In short.** One fresh agent on the named `review` seat, after a green gate and before the landing, reads the diff and checks it against the item's claim and the tree. It runs for every landing of an item's code, not only when an item asks.

**Why it matters.** Without it, a criterion is marked done because the gate was green, and no agent reads a change for sense before it lands. Measured over one store's whole history: 803 landings and 1,221 criterion verdicts, every one mechanical, and no judge run.

**The shape.** One read-only step, the landing review, after the gate run passes and before the land attempt. One reader does both jobs: it checks each criterion and it reads the diff for anything that looks wrong. Its outcomes are pass, an objection, and cannot judge.

**Cost.** One agent run per code landing on the `review` seat's backend, and one more wait before each landing. An objection costs a worker turn, a gate run and a second review. A fix for a red trunk waits on a review too.

**Start at [Section 4](#4-one-reader-and-what-stands-in-its-way).** [Section 5](#5-the-three-outcomes) has the outcomes and [Section 8](#8-cost) the cost.

**Needs your ruling:** [`OQ-DR4`](#OQ-DR4), whether a re-review's non-blocking findings may land as a follow-up request (raised 2026-12-19 by [Judges that ratchet](./judge-ratchet-convergence.md)). Fourteen designer's decisions (`D-DR3` through `D-DR16`, with `D-DR6` superseded) await review in the [Decision Ledger](#decision-ledger); [`OQ-DR3`](#OQ-DR3) in [Open Questions](#open-questions) is blocked until live reviews run.

**Reads with:** [implementation plan](./tillr-diff-review-plan.md), [which reviewer reads which change](./tillr-review-rules.md), [the compliance officer](./tillr-design-document-check.md), [who made the decisions](../tillr/decision-provenance-review.md), [judge and lifecycle](../reference/tillr-judge-and-lifecycle.md), [the graph design](./tillr-graph-is-the-path.md), [the landing call](../reference/tillr-landing-call.md) and [planning](./tillr-planning-node-model-tiering.md).

---

## 1. The requirement

The owner's requirement, in three statements (`D-DR1`, `D-DR2`):

> when an item is going to go land, do we have a final judge that takes a look at it and sees that it matches whatever was claimed? … I want to make sure that there's an agent at the end, before things land, that looks at nothing but the git diff to make sure that it looks reasonable. That's often the time that you catch things.

> I don't want it to look at nothing but the diff. I just meant that, like, it shouldn't rely on its memory of having made the change like a human would. Like, it needs to, at the end, consider everything while looking at the diff. Not just the diff, but the diff has to be one of the things.

> doc only landings have no review, no. this is for items that land as commits from a design doc.

> [!WARNING]
> The first statement does not limit what the reviewer reads to the diff. The second corrects that reading: the reviewer needs the item and the tree as well.

So:

- **Every code landing in `[review]` scope gets one ([`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)).** A landing that changes only companion plans and live design documents, or only paths outside `[review]` scope, gets no landing review ([Section 3.2](#32-which-landings)).
- **It is an agent, at the end.** After the work is written and checked, before the trunk moves.
- **It did not write the change and has no memory of writing it.** A different run and a different session from every writer.
- **The diff as it will land is one of the things it reads,** and it considers the item and its criteria, the tree, the design and the tests as well.
- **It answers the first sentence:** does the change match what was claimed.

**What an ordinary item's path does without it.** The worker commits; the deny-list check reads which paths changed; structural checks read the item's own text; the gate runs programs; the lander squashes the change onto the trunk; and every criterion is marked done by a mechanical actor with the gate's verdict as its evidence. Nothing in that list reads the change for sense. An agent reads a candidate only when the item asks for a judge or its workflow names an evaluator.

"Mechanical by default" is [`OQ-JL1`](../reference/tillr-judge-and-lifecycle.md#decision-ledger), a designer's decision. The owner's requirement is what that row rejected.

## 2. The words

Node, seat, ending, objection, producer, chain, evidence key and identical repeat keep the meanings of [the graph design](./tillr-graph-is-the-path.md#2-the-words). Candidate, gate, lander and trunk keep those of [the vocabulary](./tillr-vocabulary.md#54-checking-and-landing). Document paths keep the meaning of [early design landing](./tillr-early-design-landing.md#2-the-words). These are added.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Landing review** *(coined here)* | The one read-only agent run that reviews a candidate after its gate run passes and before it lands. It is the judge step, run for every code landing with a wider brief | Not a second reader beside the judge. An item has one |
| **Reviewer** *(coined here)* | The agent that runs a landing review | Never a run or a session that wrote any part of the change |
| **Code landing** *(coined here; scoped by [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2))* | A landing in which at least one changed, non-deleted path is neither a companion plan nor a live design document and falls inside `[review]` project scope (`in_scope` minus `out_of_scope` in `.tillr.toml`; every path when `[review]` is unset) | Not "a landing with no documents": an in-scope roadmap or reference document makes a landing a code landing. Not decided by a charter's `document_paths` (`D-DR7`) |
| **Documents-only landing** *(coined here)* | A landing in which every changed path is a companion plan (`docs/design/*-plan.md`) or a live design document (other Markdown under `docs/`, outside `docs/reference/`, not a `roadmap.md`, whose frontmatter `stage` is set and is not `CURRENT`) | Not "any Markdown". Roadmaps, reference documents, documents with no `stage`, and instruction files that agents load (`AGENTS.md`, skills, packs) are governed by `[review]` scope ([`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) |
| **Finding** *(coined here)* | One thing the reviewer objects to in the diff that is not a criterion: a category from a closed list, a path, the place, what is wrong and why | Not a style preference and not a rewrite |

## 3. What the reviewer reads, and which landings

### 3.1 What the reviewer is given

The reviewer runs in the item's worktree, read-only, at the head the gate just passed. It is given:

| Given | How |
| :--- | :--- |
| **The diff as it will land** | A file holding the difference between the candidate's base and its head: the pair the gate's verdict is bound to and the range the lander squashes. A commit the loop itself added to the candidate is shown as a labelled second part, so the reviewer knows no agent wrote it |
| **The commit message it will land under** | The lander takes it from one commit of the candidate, so it is known |
| **The item** | Its title, its text, and every criterion with its id |
| **The tree** | The whole candidate worktree, to read: the code around the change, the tests, the design the item came from |
| **What the gate ran** | The list of checks that passed, so the reviewer does not run the tests again |
| **Earlier reviews of this item** | Each earlier objection and what the worker answered, when this is not the first review |

**What is withheld is the writer's memory.** The reviewer is never the worker's session, never a resume or a fork of it, and is not given its transcript. The store refuses a judge that shares a run or a session with the writer, and the judge step starts every review in a new session ([`OQ-JL2`](../reference/tillr-judge-and-lifecycle.md#decision-ledger)). Which model wrote the change has no bearing on which reviews it ([Section 3.3](#33-the-review-seat)).

**Read-only is enforced in the runner and verified after the run:** `postGateReview` launches readers with `run.AccessReadOnly` ([`judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), which `tools/tillr-run` enforces in lane shims and confinement (`f9dc3765`), and after the review the loop still compares the worktree with the head it started from so a reviewer that changed anything has its changes saved and removed and its verdict discarded ([the judge step](../../tools/tillr-drain/drain/judge.go)).

#### The worker's report

The owner excluded the worker's report from judgment on 2026-11-21 (`d48f778501a7`, enforced by `checkJudgeScope` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)). The reviewer reads the candidate against the item's words and criteria, and every criterion it marks met must point at a place in the diff or the tree. [`D-DR6`](#D-DR6), an earlier designer decision that showed the report last and barred it as evidence, is superseded by that change.

### 3.2 Which landings

The trigger is exact: a gate run on a candidate ended pass, the candidate is a [code landing](#2-the-words) at its item's final merge, it is not an automatic revert, and no review of that candidate has ended.

**What runs today.** `reviewrules.ClassifyCandidate` ([`classify.go`](../../tools/tillr/reviewrules/classify.go)) makes this decision for the post-gate readers at the `final_merge` stage. `postGateReviewEnabled` ([`judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)) turns every post-gate reader off on a store whose charter is `git-lean`, so the routing below is live only on other charters.

**The `git-lean` charter is not exempt ([`D-DR15`](#D-DR15), designer's decision; the owner may overturn this).** [`D-DR1`](#D-DR1) asks for a review before an item lands and names no charter, and `git-lean` is [the sole Git landing charter](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter), so an exemption there would leave `D-DR1` without effect on built-in stores. The exemption in the code follows [the charter's own description](../../config/tillr/charters/git-lean/README.md), which omits "any post-gate loop" and cites no owner ruling for it. Only the landing review turns on. The compliance, plan-readiness and design-audit readers stay off on `git-lean`, as that charter describes. The switch is the last review slice (`dr9`), after a repeated objection and every cannot-judge outcome have a mover.

**Project `[review]` scope replaces the ad-hoc documents-only list ([`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)).** On 2026-11-20 (`c92f06c1`), the owner generalized `D-DR2`'s documents-only skip into explicit `[review]` scope in `.tillr.toml`: *"We can have an in-scope and an out-of-scope. Let's keep the PyFork stuff and PyExtensions in scope. Tiller is in scope. Everything else is out of scope. Out-of-scope stuff can skip whatever landing review."* In `tools/tillr/settings/review.go` (`InLandingScope`) and `tools/tillr/reviewrules/classify.go`:

- When `.tillr.toml` sets `[review] in_scope` and/or `out_of_scope` (for example in a multi-project repository: `tools/tillr*/**`, `tools/gate/**`, `yolo-packs/**`, `.agents/skills/**`, `AGENTS.md`, `.tillr.toml`, and `config/tillr/**`, plus `pi-fork/**` and `pi-extensions/**` when present), a path is in scope iff it matches `in_scope` (when non-empty) and does not match `out_of_scope`.
- When `.tillr.toml` omits `[review]` (as in this standalone `tillr` repository's `.tillr.toml`), every path is in scope.
- **Companion plans, live design documents and deleted files never trigger the landing review,** whatever the scope says. This is what keeps `D-DR2`'s documents-only skip working with zero configuration. Roadmaps and reference documents do trigger it when in scope.
- **A charter's `document_paths` play no part in this decision (`D-DR7`).** They bound early document cuts and owner-question commits ([`D-EL3`](./tillr-early-design-landing.md#D-EL3)). `Loop.withSyncDocumentPaths` in [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) extends them for the built-in `git-lean` charter from `[sync] design_dirs` and `[sync] roadmaps`, after `65e0e34e` retired `tools/tillr/definition/landing.json`; those derived paths exempt nothing from landing review.
- **Config-and-prose `missing-test` exemption ([`D-RJ3`](./tillr-review-rules.md#D-RJ3), designer's decision; the owner may overturn this).** When every in-scope path on a candidate is configuration or prose (`*.toml`, `*.json`, `*.yaml`, `*.yml`, `*.md`, `Justfile`, `.gitignore`, `.agents/skills/**`, `yolo-packs/**`), the landing review still checks defects, boundaries, and scope while `reviewcheck.ExemptFromMissingTest` (`tools/tillr-drain/internal/reviewcheck/landing.go`) strips `missing-test` from the prompt and rejects any `missing-test` finding at validation.

| Landing | Reviewed | Why |
| :--- | :--- | :--- |
| An item's executable code in `[review]` scope (`tools/tillr*/**`, `tools/gate/**`, etc.), on any workflow | Yes | `D-DR1` and [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) |
| An item whose in-scope changes are only config, pack, or non-`docs/` prose (`AGENTS.md`, `.tillr.toml`, `config/tillr/**`, `.agents/skills/**`, `yolo-packs/**`) | Yes (`missing-test` omitted) | In-scope per [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2); `missing-test` omitted per designer decision [`D-RJ3`](./tillr-review-rules.md#D-RJ3) (owner may overturn) while compliance checks `repo-pack-and-scope-rules` in parallel |
| A landing that changes in-scope code and documents | Yes, in parallel with compliance / plan / design checks | In-scope code triggers landing review while `postgatereview.RunReaders` runs any matched compliance, plan, or live-design readers concurrently |
| A candidate changed by a conflict fix | Yes (when in-scope) | It is the item's landing, and its diff is new |
| A candidate replayed by the lander onto a moved trunk | Not again | The same change; the review stands, as the gate verdict does ([landing principle 2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch)) |
| A fix for a red trunk, or for a defective tool, written by an agent in `[review]` scope | Yes, against the criterion it was filed with | It is an item that lands commits. Deleting a test or loosening a check is the cheapest way to turn a red trunk green, and it is the first thing the review looks for |
| A revert that an agent edited in `[review]` scope | Yes | An agent wrote part of it |
| A landing that changes an in-scope roadmap or reference document, even with no code | Yes (`missing-test` omitted) | [Which reviewer reads which change](./tillr-review-rules.md) gives both classes a landing review for in-scope projects, and no other `review`-seat check reads them |
| **A candidate whose changes, apart from companion plans and live design documents, are all outside `[review]` scope** | **No landing review** | Owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2): out-of-scope changes skip the landing review (matched compliance rulebooks still run) |
| **An early landing of documents (a cut), a design item's own landing, or any documents-only landing** | **No landing review** | The first two stand at the `early_cut` stage (`postGateStage`), where the landing review never runs, whatever the paths. For the third, `D-DR2` and [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2): skips the code landing review; instead routes through compliance ([`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1)), `DECIDED` companion-plan readiness ([`OQ-RJ3`](./tillr-review-rules.md#OQ-RJ3)), or live-design fact audit ([`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)) per [which reviewer reads which change](./tillr-review-rules.md) |
| **A mechanical `**Design stamped at:**`-only refresh on `docs/design/*-plan.md`** | **No** | `postgatereview.StampRefreshOnly` ([`D-RJ5`](./tillr-review-rules.md#D-RJ5)) skips LLM readers when only the stamp line changed |
| **An automatic revert** | **No** | No agent wrote it: it is the exact inverse of a landing, made by the loop, with no session to send an objection to |
| A candidate whose diff is empty | No review runs | The lander refuses it as already on the trunk |

Full routing across `[review]` scope, companion implementation plans, live design documents, reference documents, and compliance rulebooks is specified in [which reviewer reads which change](./tillr-review-rules.md).

### 3.3 The review seat

By the owner's ruling ([`OQ-DR1`](#OQ-DR1)), code review is its own named seat, `review`, whose backend is configured in the backend policy like any other seat's. The judge step reads `review` from the active policy.

- **The writer's model has no bearing.** A review runs on whatever backend the `review` seat is set to when the review starts. A fresh session already withholds the writer's memory, and routing by the writer's model would make seat selection depend on past policy state.
- **Set to the build seat's backend to begin with.** Until live reviews give evidence to separate them, `review` uses the same backend as `build`. The tracked example policy [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) maps `review` to `pi` while `build` maps to `pi-build`; aligning `review` with `build` is part of step 1 (`dr2`), and changing it later is a one-line policy edit.

## 4. One reader, and what stands in its way

### 4.1 One reader, not two

The owner's first sentence asks whether the change matches what was claimed, and his second asks for a fresh agent that reads the diff and considers everything. Those are the same reading. The judge step is already a fresh, read-only agent that is given the criteria and the exact diff, in the worktree. It lacks only the instruction to look for what is wrong beyond the criteria, and the item's text.

So the design is to **make that review run for every code landing**, with one brief that does both. Two readers would be better only when the second is a different model from the first, so that their blind spots differ; keeping `review` a named seat lets the operator point it at a different model if live counts show missed faults.

### 4.2 What stands in the way, and what changes

| Obstacle | What changes |
| :--- | :--- |
| **Judgment is opt-in.** It runs only when an item asks (`judge_mode == "agent"`) or a workflow names an evaluator | The review runs for every code landing (`D-DR1`, `D-DR3`). Standing `item_grants` are already gone (`archiveJudgeGrants` in [`tools/tillr-item/schema/migrations.go`](../../tools/tillr-item/schema/migrations.go)); the default code-landing review retires `verification-only` criteria without an opt-in, while workflows that declare `judge_classes` keep those classes and `owner-only` remains human-only (`D-DR5`) |
| **Criterion-only verdicts.** [`CheckJudge`](../../tools/tillr-item/item/judge.go) requires at least one criterion entry and attaches findings only under criteria | The verdict file allows zero criterion entries when the item has zero criteria, keeps one entry per criterion otherwise, and gains top-level diff findings from the closed category list ([Section 5.2](#52-an-objection)) alongside required `examined` path coverage (`D-DR10`, `D-DR11`) |
| **Ordinary judge refusals still hold, and multi-writer routing is whole-candidate.** Workflow `verify` refusals (`RefusalVerifyNotDone`) already return to `WorkerSession` unless `plan-wrong:` triggers replanning ([`verifyBuildReturn`](../../tools/tillr-drain/drain/worker_session.go)), whereas compatibility judge `not-done` still holds under `eval-failed` ([`settleJudgeFailure`](../../tools/tillr-drain/drain/judge.go)) and `collectVerifyFeedback` ([`verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go)) compares exact reason wording | Every landing-review objection returns uncounted to the session that wrote the change (or the writer of the named path in a multi-writer workflow), and repeat detection uses the wording-independent evidence key (`D-DR9`, `D-DR10`) |
| **The judge is a step of the loop, not a node.** It swaps the worker's brief and session in the lane for the length of the review | It stays a step until the graph executor is built, moved after a green gate (`D-DR4`) and recorded as a run with its own id |

### 4.3 The position: after the gate

| Place | Verdict |
| :--- | :--- |
| **After the gate run passes, before the land attempt** | **Chosen.** It is the owner's "at the end, before things land". The reviewer reads the head the lander will squash, including a commit the loop added. A red candidate goes back to its worker without a reviewer being paid to read a change that is about to be rewritten: one store held 360 gate refusals against 803 landings. An objection after a green gate wastes one gate run, which costs no tokens |
| **Before the gate, where the judge step runs** | Rejected, for the cost of reviewing candidates the gate then refuses |
| **The last node of each workflow** | Rejected as the mechanism: a workflow file could be written without the node. The loop adds the review itself |
| **A check inside the gate** | Rejected. The gate is programs; a red check there can be acquitted by replaying it on the base, which means nothing for an agent's opinion |

```mermaid
flowchart LR
    W[last writer ends with a commit] --> F[deny-list and structural checks]
    F --> G[gate run]
    G -- refused --> W
    G -- pass --> C[compliance officer, if matched]
    G -- pass --> R[landing review, if in-scope]
    C -- objection --> W
    R -- objection --> W
    C & R -- all triggered pass --> L[land attempt]
```

### 4.4 The verify node and the opted-in judge

**A workflow's evaluator is this review (`D-DR12`).** `planned-build@v1` ends with a read-only `verify` node that the loop runs through the judge step. For a commit-producing candidate (`head != base`), the loop defers that evaluator out of pre-gate node execution into the single post-gate landing review on the `review` seat, carrying `planned-build@v1`'s extra instruction (attributing each met criterion to `node:<id>`, and preserving `uncovered:` and `plan-wrong:` routing). When a workflow exits with `no_change` (`head == base`), no gate or landing runs, so in-graph `verify` stays on that path to check the `no_change` claim at `base_sha`. It also stays in the graph for a candidate that gets no landing review (documents-only or outside `[review]` scope), so deferring it never removes a candidate's only reader ([`D-DR16`](#D-DR16)).

**An item that asks for a judge** gets the same one review. The selected workflow's `judge_classes` (or `["verification-only"]` when the workflow names no evaluator) decide which criteria the reviewer may retire, not whether a code landing is reviewed.

## 5. The three outcomes

The reviewer ends with one of three outcomes, in a verdict file the loop checks. Pass requires three things: every criterion met, no finding, and every changed path read.

### 5.1 Pass

The land attempt follows. After the landing succeeds, each criterion the reviewer may retire is recorded as met by the reviewer, bound to the landed commit. Notes in a passing verdict are kept on the item's page and reach nobody.

### 5.2 An objection

An objection holds one or both of:

- **A criterion not met:** its id, the reason, and where in the diff or the tree that shows.
- **A finding:** a category from the closed list in [Section 6](#6-the-brief), a path in the diff, the place, what is wrong, and why it matters. A finding missing any of the five makes the verdict invalid.

**The route.** The objection goes back to the session that wrote the change, with its text, exactly as a gate refusal does: a turn in the same session, under a new run id, uncounted and unlimited ([the return rules](../../tools/tillr-drain/drain/returned.go), [the retained session](../../tools/tillr-drain/drain/worker_session.go)). In the landing call's closed set of answers it is `refused` with the stage `judge`.

- In a workflow with several writers, a finding goes to the session that last wrote the path it names. A criterion not met goes to the last writing node's session.
- The worker answers by changing the change, or by keeping it and saying why. Either way it makes a new commit, and the candidate passes the deny-list check and the gate again.
- The next review is a fresh session. It is given the earlier objection and the worker's answer, so a reason the worker gave is weighed and not rediscovered.

> [!WARNING]
> In `tools/tillr-drain/drain/judge.go` (`settleJudgeFailure`), a non-workflow judge's `not-done` still holds under `eval-failed`, and `collectVerifyFeedback` in [`verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go) matches exact reason text and file-blob snapshots. This design replaces that hold with the retained-session return above (`D-DR9`) and replaces text/blob repeat matching with the wording-independent evidence key in [Section 5.4](#54-when-the-reviewer-and-the-worker-disagree) (`D-DR10`), while preserving `plan-wrong:` routing back to `plan` on `planned-build@v1`.

### 5.3 Cannot judge

This is never a pass, and each kind names who moves next.

| Kind | What happens | Who moves |
| :--- | :--- | :--- |
| **Some changed paths were not read.** The verdict lists every changed path as read or not | Another review, in a fresh session, is given the unread paths and the first one's verdict. Their objections are joined; the change passes when every path has been read and nothing is objected to | The loop, by rule |
| **A criterion cannot be decided:** it is vague, contradicts the tree, or needs something the reviewer cannot see | It goes to the design seat, with the criterion ID and review evidence; the seat amends the criterion or authors a contextualized open question. The conflict has a named executable mover, and any resulting question waits only on `question-open` | The design seat |
| **The work waits on something else:** another item, or a genuine owner product choice | The verdict names the dependency or the concrete product question; a questionless owner wait is invalid. A product question goes to the design seat to record an `OQ-*` in the owning design; the item then waits on `question-open`, never `conflict-owner` or an obstacle-owner hold | The named item, or the design seat |
| **The verdict file is missing or invalid** | The reviewer's own session is told what is missing. A repeat of the same fault files a tooling-defect item and holds the candidate on that named dependency, through a tested executable transition that exposes the defect ID | The reviewer's session, then the tooling-defect mover |
| **The reviewer changed the worktree** | Its changes are saved and removed; the verdict is discarded and a fresh review runs. A second dirty run files a tooling-defect item and holds the candidate on that named dependency, through a tested executable transition that exposes the defect ID | The loop, then the tooling-defect mover |

A reviewer's `defective` verdict does not close an item under this design: it is the second row, and the design seat decides.

### 5.4 When the reviewer and the worker disagree

No retry count stops them, per [the graph design's rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules). Two things do.

**A new objection is not a disagreement.** If the second review objects to something else, the worker fixes that too.

**An identical repeat enters the circuit breaker and goes to the whale.** The evidence key of an objection is the sorted set of the criterion ids not met and of each finding's category and path. Wording is not in the key, because a model words the same objection differently each time. When an objection's key equals that of an earlier objection in the item's chain, no dismissal mechanism runs and no third turn goes to the worker ([`OQ-DR2`](#OQ-DR2)): the item stops with the repeated objection and the worker's reason together. Under the later owner ruling in [Operating rulings §1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), the whale then decides whether to overrule, land, retry, or split and retry without waiting for the owner. What lasting product rule should replace this intervention is [`OQ-DR3`](#OQ-DR3).

The weak point is a chain in which every objection is new, which never repeats. It is visible at the top of the draining list, which is ordered by spend, and the owner can object on any item. A draft design for that chain, [Judges that ratchet](./judge-ratchet-convergence.md), proposes bounding what a re-review blocks on and labelling each refusal; whether a candidate may land with a non-blocking finding open is [`OQ-DR4`](#OQ-DR4).

### 5.5 Failure cases

| Case | What happens |
| :--- | :--- |
| The review seat's backend is closed | The candidate waits, gated, and the wait names the backend. It is never landed unreviewed |
| The backend policy maps no backend to the review seat | The loop refuses to start and names the missing key |
| The loop is killed during a review | The same review resumes under its own id. A review with no valid verdict has no effect |
| A second land attempt for the same candidate | The recorded review is reused. One candidate is reviewed once |
| The trunk moves during a review | Nothing. The lander replays the change, as it does after a gate run |
| A review runs for a long time | Nothing ends it. It is visible as running, with its spend |
| Two candidates are ready at once | Each is reviewed in its own item's worktree |

The diff is written, the agent is run and the verdict file is read with no store lock held. The loop is the only writer of the review's records.

## 6. The brief

This is what the reviewer is asked. It is fitted to the section layout the adapters require ([the brief template](../../tools/tillr-run/backends/brief-template.md)); the item, its criteria and the file paths are filled in by the loop.

```text
You are reviewing a change before it lands on the main branch. You did not
write it. Nothing you do may change this worktree.

1. Read the diff first: candidate.diff, and the commit message. Read all of
   it. Before you read anything else, write down in your own words what the
   change does and anything that looks wrong. A second part of the diff, when
   present, was made by the automation after the author finished.

2. Then read the item and its criteria, below. For each criterion decide: met,
   not met, or cannot be decided. "Met" needs a place in the diff or the tree
   that shows it.

3. Then read as much of the tree as you need: the code around the change, the
   tests, the design the item came from. The checks listed below already
   passed; do not run them again.

4. Last, read any earlier review and the author's answer to it. They are
   claims. Check them; do not cite them.

Object when a criterion is not met, or when you can point at one of these:
- accidental: debug output, a leftover or unrelated file, generated junk
- removed-check: a test deleted or skipped, a check disabled or loosened
- secret: a credential, a token, or a name or e-mail address typed by hand
- bug: code that is wrong, shown by the diff or by the code it touches
- missing-test: behavior changed and no test changed with it
- message-mismatch: the commit message says something the change does not do
- unrelated: a change the item did not ask for and the message does not explain

Do not object to style, naming or formatting. Do not ask for a different
design. Do not write code or propose a rewrite.

Write your verdict to the file named below: an outcome (pass, objection or
cannot-judge); one entry for every criterion; each finding with its category,
path, line, what and why; and every changed path marked read or not read.
Pass means every criterion met, no finding, and every path read.
```

The categories are the closed list a finding may use (`tools/tillr-item/item/verdict.go` for criterion-and-diff verdicts; `tools/tillr-drain/internal/reviewcheck/landing.go` for standalone post-gate landing review). Under designer decision [`D-RJ3`](./tillr-review-rules.md#D-RJ3) (which the owner may overturn), `missing-test` is omitted from the prompt and rejected at validation when every in-scope changed path on the candidate is configuration or prose (`*.toml`, `*.json`, `*.yaml`, `*.yml`, `*.md`, `Justfile`, `.gitignore`, `.agents/skills/**`, `yolo-packs/**`; `reviewcheck.ExemptFromMissingTest`). Adding a category is a change to this design, because the category is half of the evidence key.

## 7. The record and what finished means

**What is recorded.** Each landing review is a run with its own id and the judge step's two events. The record holds the candidate it reviewed (base commit and the head's tree, with the diff's size); the seat, backend, model and spend; the outcome, each criterion's entry, each finding in full and each path not read; and, for an objection, the run it was returned to.

**Where it is read.**

- **The item's page** lists the reviews in order with the rest of the item's path.
- **`tillr drain why`** on a waiting item says which holds: a review is running; a review objected and the worker has it; a repeated-objection breaker is waiting for the whale; or the review waits on a closed backend.
- **A daily count** of reviews by outcome, and of objections after which the change was altered, tells the owner whether the review pays.

**What finished means.** An item whose landing is a code landing is marked landed only when that candidate has a review that ended pass. The store checks this when it records the landing. Each criterion's verdict says who decided it:

| Criterion's class | Who retires it under this design |
| :--- | :--- |
| `verification-only` on a code landing | The reviewer, as an agent's verdict with its evidence. The mechanical stamp is not written |
| `verification-only` on a documents-only landing | The mechanical actor |
| `red-gate-triage` or `direction` | A reviewer only if the selected workflow step lists that class; the shipped evaluators do not |
| `owner-only` | The owner |

This answers [`OQ-PR2`](../tillr/decision-provenance-review.md#OQ-PR2), which asks whether tillr may mark work finished with no person and no reviewing agent looking at it: for an item's code, no; for a documents-only landing, yes, by the owner's ruling.

## 8. Cost

No review of this kind has run, so there is no measured figure. A reviewer with the tree open decides for itself how much to read.

- **What a review reads.** The diff, a fixed prompt, and as much of the item and tree as it needs. Over 85 landings measured in one day, the median diff was 27,000 bytes and the ninetieth percentile 108,000 bytes; four exceeded about 50,000 tokens. Documents-only landings are in that sample and are not reviewed, so the ninetieth percentile is the fairer figure for a code landing.
- **How often.** One review per code landing. Each objection adds a worker turn, a gate run and another review, and how often that happens is unknown.
- **A very large change** is read across more than one review ([Section 5.3](#53-cannot-judge)) and costs in proportion.

There is no spend target ([`OQ-GP3`](./tillr-graph-is-the-path.md#decision-ledger)), so cost informs the seat's configuration and does not gate the review. The first step of the build measures a real review on the `review` seat.

## 9. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| A second reader that is shown only the diff, beside the opted-in judge | Rejected by the owner's clarification: the reviewer considers everything |
| Leave the judge opt-in and ask item authors to opt in | Rejected. In the measured store no item had asked |
| Sample landings after the fact and review those | Rejected. The owner asked for the review before the landing, and for every one |
| Review after the landing and revert on an objection | Rejected. The same cost, with the trunk carrying the change in between |
| Resume one reviewer session across an item's reviews | Rejected. A fresh session with the earlier objection as a file gives the same knowledge and does not depend on a session surviving |
| Stop after a number of objections | Refused by [the graph design's rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) |

## 10. What this does not cover

- **Documents-only landings and paths outside `[review]` scope,** by the owner's rulings (`D-DR2`, [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). Compliance policies, `DECIDED` companion-plan readiness review, and live-design fact-and-ledger audits are specified in [the compliance officer](./tillr-design-document-check.md) and [which reviewer reads which change](./tillr-review-rules.md).
- **Landings tillr does not make.** A commit put on the trunk by hand is outside the loop.
- **What the gate runs,** and what may land while the trunk is red.
- **Enforcing read-only in the runner.** Enforcing `read_only` access in lane shims and confinement belongs to `tools/tillr-run` (`f9dc3765`); this design adds the post-run worktree taint check and recovery rule.
- **Who may judge a class.** The proposal does not widen the [workflow rulebook](../reference/tillr-judge-and-lifecycle.md#rulebook-and-its-enforcement) or let agents judge `owner-only` criteria.

## 11. Build order

Steps 1 to 4 map to concrete build tasks `dr1` through `dr9` in [`tillr-diff-review-plan.md`](./tillr-diff-review-plan.md), built in the order `dr2`, `dr7`, `dr8`, `dr3`, `dr4`, `dr9`, `dr5`, `dr6` ([`D-DR16`](#D-DR16)). Step 1 finishes with `dr9`, after steps 2 and 3, because the review reaches the `git-lean` charter only once its stops have movers ([`D-DR15`](#D-DR15)). Step 5 waits on the graph executor in [the graph design](./tillr-graph-is-the-path.md). [`OQ-DR3`](#OQ-DR3) holds nothing here.

1. **Review every code landing after its gate run passes (`dr1` built in `ee9aa561` and retired in the plan under [`D-DR14`](#D-DR14); `dr2`, `dr7`, `dr8`, `dr9`, `dr6`).**
   - *Changes:* `document_paths` parsing and validation on `definition.Definition` (originally declared as `["docs/**/*.md"]` on `tools/tillr/definition/landing.json` in `ee9aa561`, then retired in `65e0e34e` in favor of built-in `git-lean` with empty static `document_paths` extended by `Loop.withSyncDocumentPaths` in `tools/tillr-drain/drain/owner_question.go`); top-level diff findings, zero-criteria support, and `examined` coverage checks in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) and [`judge.go`](../../tools/tillr-item/item/judge.go); pure path-classification, two-part diff, brief, and evidence-key helpers in `tools/tillr-drain/internal/diffreview/`; post-gate execution of `judgeCandidate` on the `review` seat with documents-only and automatic-revert exemptions and deferred workflow evaluator execution; `seats.review` aligned to `pi-build` in [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) and validated at loop startup.
   - *Files:* [`tools/tillr/definition/`](../../tools/tillr/definition/), [`tools/tillr-item/item/`](../../tools/tillr-item/item/), `tools/tillr-drain/internal/diffreview/`, [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (moved to `internal/planner` since), [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json), [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json), and [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md).
   - *Done when:* a test candidate with a planted debug line is held from landing with a finding that names the place; one that misses a criterion is held with that criterion's id; a clean one lands with the reviewer's verdict on each `verification-only` criterion; a documents-only candidate and an automatic revert land with no review; a second land attempt starts no second review; and one real review has run (`dr6`), with its spend recorded in [Section 8](#8-cost).
2. **Return an objection to the session that wrote the change, and send an identical-repeat breaker to the whale (`dr3`).**
   - *Files:* [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`returned.go`](../../tools/tillr-drain/drain/returned.go), [`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go), [`verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go), [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go), [`tools/tillr-drain/faults/`](../../tools/tillr-drain/faults/), and [`tools/tillr-drain/holdrules/`](../../tools/tillr-drain/holdrules/).
   - *Done when:* an objection arrives as a turn in the worker's own session under a new run id (or the writer of the named path in a multi-writer workflow); a second objection with the same criterion ids, categories and paths but different words retains both sides and routes the breaker to the whale; one that differs goes back to the worker; no count is read on the worker route.
3. **Give every cannot-judge a mover (`dr4`).**
   - *Files:* [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go), and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go).
   - *Done when:* each row of the table in [Section 5.3](#53-cannot-judge) has a test, and no test ends in a hold without a named mover.
4. **Show the review, and require it to mark a code item landed (`dr5`).**
   - *Files:* [`tools/tillr/store/`](../../tools/tillr/store/), [`tools/tillr-land/land/`](../../tools/tillr-land/land/), [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), and [`tools/tillr-view/`](../../tools/tillr-view/).
   - *Done when:* an item page shows an objection's text and, on a repeat, the worker's reason beside it; `tillr drain why` surfaces running reviews, repeated-objection whale movers, closed-backend waits, and daily review counts; and the store refuses a `landed` state for a code landing with no passing review.
5. **Make the review a node the policy function adds.**
   - *Waits on:* [the graph design](./tillr-graph-is-the-path.md)'s executor and policy function.

## 12. Amendments owed

These land with the build once the owner reviews the `D-DR` rows.

- **[Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md):** [`OQ-JL1`](../reference/tillr-judge-and-lifecycle.md#decision-ledger) is overturned for code landings, and mechanical retirement stays for documents-only landings; `D-JL1` puts the judge after the gate; [`D-JL2`](../reference/tillr-judge-and-lifecycle.md#22-when-generic-judging-survives---and-closing-the-mechanical-stamp-hole-d-jl2) makes review the default for code landings; `D-JL8` no longer decides whether a code landing is reviewed; the judge's `not-done`, `defective` and unreadable outcomes take the routes of [Section 5](#5-the-three-outcomes).
- **[The graph design](./tillr-graph-is-the-path.md):** [the starting rule table](./tillr-graph-is-the-path.md#53-the-starting-rule-table) adds a judge node after a passed gate run for a code landing; [the node kinds](./tillr-graph-is-the-path.md#31-node-kinds) give the judge a cannot-judge ending; [what stops repetition](./tillr-graph-is-the-path.md#7-what-stops-repetition) adds each finding's category and path to the judge's evidence key.
- **[Planning](./tillr-planning-node-model-tiering.md):** the verify node is the landing review with that workflow's extra instruction, runs after the gate, and returns to the writer's session.
- **`config/tillr/workflows/planned-build@v1.json`:** its `verify` stage's text. No other workflow file changes, because the loop adds the review.

## 13. Risks

| Risk | Mitigation |
| :--- | :--- |
| The reviewer objects to things that are fine, and workers spend turns answering | The brief asks for objections it can point at. The daily count shows objections after which nothing changed |
| The reviewer passes everything | The same count shows it. A small set of planted defects is kept as a standing test of the brief |
| The same model wrote the change and reviews it | Chosen to begin with ([`OQ-DR1`](#OQ-DR1)): a fresh session withholds the writer's memory, and one policy line switches the seat to another model |
| The review costs what a worker costs | Step 1 measures it before anything else is built on an estimate |
| A fix for a red trunk waits on a review | One review. If measurement shows it matters, that is evidence for a ruling, not for a silent exemption |
| The judge step has tests and has not run with a real model on every landing | Step 1 is not done until one real review has run |

## Decision Ledger

[`D-DR1`](#D-DR1), [`D-DR2`](#D-DR2), [`OQ-DR1`](#OQ-DR1) and [`OQ-DR2`](#OQ-DR2) are the owner's rulings (plus the 2026-11-21 exclusion of the worker's report in `d48f778501a7`, the 2026-11-20 `[review]` project-scope ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) in `c92f06c1`, and the 2026-12-17 sole-`git-lean` charter ruling in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter)). [`D-DR3`](#D-DR3) through [`D-DR16`](#D-DR16) are the designer's decisions, which the owner may overturn (`D-DR6` is superseded; [`D-RJ3`](./tillr-review-rules.md#D-RJ3) narrows `missing-test` on config-and-prose diffs). `dr1` (`ee9aa561`, retired in the companion plan under [`D-DR14`](#D-DR14)) and the post-gate `[review]` scope, runner, and routing slices in [`tillr-review-rules-plan.md`](./tillr-review-rules-plan.md) (`7324c8b2`, `850ea0dd`, `ff8c177d`) are built; `dr2` through `dr9` remain in [`tillr-diff-review-plan.md`](./tillr-diff-review-plan.md).

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DR1"></a>`D-DR1` | **Owner ruling.** Before an item lands, a fresh agent reviews it: "it shouldn't rely on its memory of having made the change … it needs to, at the end, consider everything while looking at the diff. Not just the diff, but the diff has to be one of the things." It checks that the change "matches whatever was claimed" | 2026-11-18, owner | [Section 1](#1-the-requirement) | Partly (`850ea0dd`, `ff8c177d` post-gate diff review on charters other than `git-lean`; criterion retirement in `dr7`, `git-lean` in `dr9`) |
| <a id="D-DR2"></a>`D-DR2` | **Owner ruling (generalized by [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)).** "doc only landings have no review, no. this is for items that land as commits from a design doc." Generalized on 2026-11-20 (`c92f06c1`, [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) to `[review] in_scope` and `out_of_scope` in `.tillr.toml` ("We can have an in-scope and an out-of-scope. Let's keep the PyFork stuff and PyExtensions in scope. Tiller is in scope. Everything else is out of scope. Out-of-scope stuff can skip whatever landing review.") | 2026-11-18 & 2026-11-20, owner | [Section 3.2](#32-which-landings) | Built (`ee9aa561`, `7324c8b2`, `ff8c177d`) |
| OQ-DR1 | **Owner ruling.** Code review is its own named `review` seat, independent of which model wrote the change, and set to the build seat's backend to begin with: "it has to be a named seat that we can pick a model for, because we don't know, and it shouldn't be the original one, that has no bearing, it's the currently active one ... For review, let's just stick with the implementer seat right now, although we may change this later with more evidence." | 2026-11-19, owner | [Section 3.3](#33-the-review-seat) | Partly (`seats.review` wired in `ff8c177d`; aligning example `backend-policy.json` to `pi-build` in `dr2`) |
| OQ-DR2 | **Owner ruling, amended 2026-12-19.** The owner originally said, "if we hit a situation like this, let's step back and evaluate and figure out a better change." No dismissal mechanism therefore runs after an identical repeat. On 2026-12-19, the owner changed the mover rather than the stop: "it should be obvious. Either the judge is being crazy and we need to overrule something, we need to land. And manually, we need to retry, or we need to split and retry. One of those is gonna get through it, and I want you to do that without waiting for me." The repeat breaker retains the objection and worker response and routes to the whale; what lasting automated rule follows is [`OQ-DR3`](#OQ-DR3) | 2026-11-19; 2026-12-19, owner | [Section 5.4](#54-when-the-reviewer-and-the-worker-disagree) | Partly (`850ea0dd`, `ff8c177d` key and repeat stop; whale routing and dedicated review history remain) |
| <a id="D-DR3"></a>`D-DR3` | **Designer's decision; the owner may overturn this.** One reader: the judge step, run for every code landing, checks the criteria and reads the diff for what is wrong (`D-RJ3` omits `missing-test` when every in-scope path is config or prose). **Rejected:** a second reader beside it | 2026-11-18, designer | [Section 4.1](#41-one-reader-not-two) | Partly (`ee9aa561`, `850ea0dd`, `ff8c177d`; folding pre-gate `judgeCandidate` in `dr7`) |
| <a id="D-DR4"></a>`D-DR4` | **Designer's decision; the owner may overturn this.** The review runs after the gate passes (concurrently with any matched compliance or `review`-seat checks), and the loop adds it, never a workflow file. **Rejected:** before the gate; a workflow's last node; a check in the gate | 2026-11-18, designer | [Section 4.3](#43-the-position-after-the-gate) | Partly (`ff8c177d` `postGateReview`; pre-gate judge move in `dr7`, evaluator deferral in `dr8`) |
| <a id="D-DR5"></a>`D-DR5` | **Designer's decision; the owner may overturn this.** A reviewer retires a `verification-only` criterion under its workflow step's declared classes (defaulting to `verification-only` when no workflow evaluator is declared), with no hold before the worker starts. **Rejected:** a standing grant, which must expire | 2026-11-18, designer | [Section 4.2](#42-what-stands-in-the-way-and-what-changes) | Partly (`ee9aa561` `checkEvaluator`; post-gate retirement wiring in `dr7`) |
| <a id="D-DR6"></a>`D-DR6` | **Designer's decision (superseded).** The worker's report is shown last and may not be cited as evidence. **Superseded** on 2026-11-21 when the owner excluded the worker's report from judgment (`d48f778501a7`) | 2026-11-18, designer | [The worker's report](#the-workers-report) | Superseded (`d48f778501a7`) |
| <a id="D-DR7"></a>`D-DR7` | **Designer's decision (narrowed by [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) and reconciled with the 2026-12-17 sole-`git-lean` owner ruling in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter)); the owner may overturn this.** The landing review's trigger is decided by artifact class and project scope, not by charter `document_paths`: `reviewrules.ClassifyCandidate` never triggers it for a companion plan, a live design document or a deleted file, and triggers it for any other changed path inside `[review] in_scope` / `out_of_scope` in `.tillr.toml` ([`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)), which is every path when `[review]` is unset. `document_paths` (originally `["docs/**/*.md"]` on `tools/tillr/definition/landing.json` in `ee9aa561`; since `65e0e34e` extended for built-in `git-lean` by `Loop.withSyncDocumentPaths`) bound early document cuts and owner-question commits ([`D-EL3`](./tillr-early-design-landing.md#D-EL3)). **Superseded:** this row's first form, in which `document_paths` defined documents-only landings. **Rejected:** exempting instruction files outside `docs/` as documents; restoring retired `tools/tillr/definition/landing.json` | 2026-11-18, designer; updated 2026-12-24 | [Section 3.2](#32-which-landings) | Built (`ee9aa561`, `65e0e34e`, `7324c8b2`, `ff8c177d`) |
| <a id="D-DR8"></a>`D-DR8` | **Designer's decision; the owner may overturn this.** An agent-written fix for a red trunk or a defective tool, a conflict fix and an agent-edited revert in `[review]` scope are reviewed. The automatic revert is exempt. **Rejected:** exempting fixes to shorten a red trunk | 2026-11-18, designer | [Section 3.2](#32-which-landings) | Built (`ff8c177d`) |
| <a id="D-DR9"></a>`D-DR9` | **Designer's decision; the owner may overturn this.** An objection returns to the session that wrote the change (combined with any worker-repaired compliance findings via `reviewcheck.CombineReturn`, [`D-RJ4`](./tillr-review-rules.md#D-RJ4)), as a gate refusal does. Each review is a fresh session given the earlier objection and answer. **Rejected:** the judge's `eval-failed` hold and restarting the workflow | 2026-11-18, designer | [Section 5.2](#52-an-objection) | Partly (`850ea0dd`, `ff8c177d`; multi-writer path routing in `dr3`) |
| <a id="D-DR10"></a>`D-DR10` | **Designer's decision; the owner may overturn this.** The evidence key is wording-independent (`diffreview.EvidenceKey` in `ee9aa561`; `reviewcheck.LandingKey` in `850ea0dd`). **Rejected:** the objection's text as the key | 2026-11-18, designer | [Section 5.4](#54-when-the-reviewer-and-the-worker-disagree) | Built (`ee9aa561`, `850ea0dd`, `ff8c177d`) |
| <a id="D-DR11"></a>`D-DR11` | **Designer's decision; the owner may overturn this.** Pass requires every changed path read; unread paths get a further review; an undecidable criterion goes to the design seat; a reviewer's `defective` does not close an item. **Rejected:** passing what was not read; holds with no mover | 2026-11-18, designer | [Section 5.3](#53-cannot-judge) | Partly (`ee9aa561` `CheckJudge` `examined` check; mover routing in `dr4`) |
| <a id="D-DR12"></a>`D-DR12` | **Designer's decision; the owner may overturn this.** A workflow's evaluator is the one landing review with that workflow's extra instruction, after the gate (while `no_change` exits without a commit keep in-graph verification). **Rejected:** an evaluator before the gate and a review after it | 2026-11-18, designer | [Section 4.4](#44-the-verify-node-and-the-opted-in-judge) | Planned (`dr8`) |
| <a id="D-DR13"></a>`D-DR13` | **Designer's decision; the owner may overturn this.** A code item is marked landed only with a review that passed. **Rejected:** recording the review beside an unchanged mechanical stamp | 2026-11-18, designer | [Section 7](#7-the-record-and-what-finished-means) | Planned (`dr5`) |
| <a id="D-DR14"></a>`D-DR14` | **Designer's decision; the owner may overturn this.** Retire companion-plan task `dr1` (`item-tillr-diff-review-dr1`) from active dispatch in [`tillr-diff-review-plan.md`](./tillr-diff-review-plan.md#task-dr1-landing-review-verdict-schema-document-path-definition-and-diff-review-helpers) via `- **Cancelled by ruling:**` because all five criteria (`c1`–`c5`) already landed on trunk in `ee9aa561`, and `65e0e34e` subsequently retired `tools/tillr/definition/landing.json` (`git-landing`) under the 2026-12-17 owner sole-`git-lean` ruling ([`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter)), leaving built-in `git-lean` ([`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and [`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json)) with empty static `DocumentPaths` (asserted by `TestDocumentPaths` and `TestGitLeanLiteralValues` in `tools/tillr/definition/definition_test.go`) and `Loop.withSyncDocumentPaths` in `tools/tillr-drain/drain/owner_question.go` supplying sync-derived `document_paths`, leaving no remaining repository diff and answering `conflict-run-item-tillr-diff-review-dr1-a3-n1`. **Rejected:** restoring retired `tools/tillr/definition/landing.json` in violation of the 2026-12-17 owner ruling; leaving `dr1` uncancelled in `## Tasks`, which re-queues an already-built task on fresh sync; or deleting the `### Task dr1` heading, which drops the task's identity and `body_ref` anchor | 2026-12-22, designer | [Section 11](#11-build-order) | Built (`ee9aa561`, `65e0e34e`) |
| <a id="D-DR15"></a>`D-DR15` | **Designer's decision; the owner may overturn this.** The landing review runs on the `git-lean` charter too. Only that review turns on there; the compliance, plan-readiness and design-audit readers stay off. It is switched on after repeats and cannot-judge outcomes have movers (`dr3`, `dr4`) and before the store requires a review (`dr5`). It does not settle [`OQ-PCV3`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV3), the open question on small `fast` fixes. Answers the charter question in `conflict-run-item-tillr-diff-review-dr2-a1-n2`. **Rejected:** keeping `git-lean` exempt, which leaves [`D-DR1`](#D-DR1) without effect on the sole Git landing charter; turning on every post-gate reader there; switching it on first, while a repeated objection still waits on the owner | 2026-12-24, designer | [Section 3.2](#32-which-landings) | Planned (`dr9`) |
| <a id="D-DR16"></a>`D-DR16` | **Designer's decision; the owner may overturn this.** The original task `dr2` is split into four build tasks: the seat, the startup refusal and coverage tests (`dr2`); the judge step after the gate, retiring criteria (`dr7`); the deferred `planned-build@v1` `verify` node (`dr8`); and `git-lean` (`dr9`). One predicate decides where the landing review runs, and where it answers no, today's paths are unchanged, including `verify` in the graph. Until the graph executor exists, the landing review runs before the other post-gate readers and not beside them, so its objection returns alone. Answers the plan request in `conflict-run-item-tillr-diff-review-dr2-a1-n2`. **Rejected:** one longer `dr2` block, because it changes the gate path, the workflow exit and the verdict record at once; deferring `verify` for every commit, which would leave a documents-only `planned-build@v1` candidate with no reader; retiring the `dr2` heading, which drops the item's identity | 2026-12-24, designer | [Section 11](#11-build-order) | Planned (`dr2`, `dr7`, `dr8`, `dr9`) |

## Open Questions

1. 💬 **OQ-DR4: When a re-review's only findings are ones [`D-JR1`](./judge-ratchet-convergence.md#D-JR1) classifies as non-blocking, may the candidate land with those findings filed as one follow-up request?**

   Raised 2026-12-19 by [Judges that ratchet](./judge-ratchet-convergence.md), from an operator-filed request about judges that keep an item looping by raising a new minor point on each re-review after the worker fixed every earlier one ([Section 5.4](#54-when-the-reviewer-and-the-worker-disagree) names that chain as this design's weak point). Under the designer's decision `D-JR1`, a re-review still reads everything but blocks only on an unfixed earlier finding, a finding inside the lines changed since the last review, a `secret` or `removed-check` finding, or a finding that cites an item criterion or a recorded decision. Any other new finding is recorded as non-blocking. This question is what happens to such a finding.

   It is the owner's call because two owner rulings stand in the way of landing with an open finding. [`D-DR1`](#D-DR1) made this review a requirement, and its pass needs "no finding". [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) returns "every unanswered finding" to the worker. Partial landing ([`D-JL42`](../reference/tillr-judge-and-lifecycle.md#D-JL42)) was ruled for unfinished criteria, not for open findings.

   **Options:**

   - **Option A (land, and file every non-blocking finding as a follow-up):** The candidate goes through the gate and the lander like a pass. In the same store write as the landing, one follow-up request is filed with the findings as its words (category, path, line, what and why), keyed on the item and the landed commit so a replay files nothing twice, the same key `D-JL42` uses. It links back to the item and the commit and is an ordinary `in-queue` request with the four standard criteria. Every safety, regression, unfixed and stated-rule finding still blocks under `D-JR1`. This amends the pass condition of `D-DR1` for re-reviews only and narrows ending 1b of `D-JL10` to blocking findings.
   - **Option B (as A, but a `bug` finding still blocks):** Only `accidental`, `unrelated`, `message-mismatch` and `missing-test` findings go to the follow-up. A new `bug` claim on lines outside the changed lines still returns to the worker. This keeps more of `D-DR1`, but most speculative edge cases arrive as `bug` claims, so much of the loop stays.
   - **Option C (do not land with an open finding):** Non-blocking findings still return to the worker as today, but carry the non-blocking mark, and the refusal is labelled under the designer's decision [`D-JR2`](./judge-ratchet-convergence.md#D-JR2). The breaker and whale see the loop ([`D-JR3`](./judge-ratchet-convergence.md#D-JR3)); the loop itself is not shortened. `D-DR1` and `D-JL10` are unchanged.

   <!-- vantage: question id=OQ-DR4 leaning="Option A: the first review read the same lines and did not flag them, every regression, safety and stated-rule finding still blocks, and the finding is kept as tracked work instead of another attempt." -->

   _Leaning:_ Option A, the designer's. The first review read the same lines and did not flag them. Every regression, safety and stated-rule finding still blocks. The late finding is kept as tracked work rather than spent as another attempt.

   Holds the bounded re-review's intake classification (`jr3` in [Judges that ratchet](./judge-ratchet-convergence.md#7-build-items-and-what-done-looks-like)); its convergence label and breaker text (`jr1`, `jr2`) wait on no answer.

   **Answer:**

   > _(empty - fill in when decided)_

2. 🔒 **OQ-DR3: Once a live review hits a repeated objection, what lasting rule settles a repeated disagreement between reviewer and worker?**

   A reviewer objects to a change, the worker keeps the change and explains why, and a fresh reviewer raises the same objection. The repeat breaker preserves both sides and routes to the whale under the later operating ruling. This question waits for live evidence before choosing a lasting automated rule.

   <!-- vantage: question id=OQ-DR3 blocked-on="steps 1 and 2 running live and hitting a repeated objection" -->

   Waits on seeing a repeated objection in a live review; no build step waits on it.

   **Answer:**

   > _(empty - fill in when decided)_
