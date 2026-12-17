---
title: "Plan first, then spend each model where it is enough"
status: in-review
stage: DESIGN
tags:
  - tillr
  - graphs
  - routing
  - cost
  - models
  - design
summary: "A build item can be planned first: a planning node cuts it into pieces, each piece names a seat, the backend policy puts each seat on a model, and a verify node checks the joined result against the item's criteria before the gate. Everything settled in this design is built on HEAD (a966775da3f6): the planning stage, pairwise-disjoint parallel writing pieces with write_scope and join merge, builder-first verify returns, planner guidance and definition-obstacle prompts (t1, 8accdd53), flaw-call.json reporting, the cost report, and OBSTACLE: delivery restaging. OQ-PT8 was closed by the owner's 2026-11-20 ruling OQ-PSS2 and tillr-item request now defaults ordinary build requests to single-worker@v1, while accepted mirrored designs run planned-build@v1 under OQ-QM3. Only blocked question OQ-PT7 and companion task t2 remain."
next: "OQ-PT7 and companion plan task t2 in tillr-planning-node-model-tiering-plan.md remain blocked until a planned item with pieces has landed and ./tillr-storage.md#OQ-TS1 is answered; task t1 landed in 8accdd53."
depends-on:
  - ../reference/tillr-item-graphs.md
  - ../reference/tillr-judge-and-lifecycle.md
  - tillr-plan-step-and-seat-selection.md
---

# Plan first, then spend each model where it is enough

> **Delivered copy.** This is `docs/design/tillr-planning-node-model-tiering.md` from this repository at commit `61085a8a9f` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-planning-node-model-tiering.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** 2026-12-03. Every settled decision is built on `HEAD` (`a966775da3f6`): the `plan` seat, the seats in [`backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json), [`planned-build@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) and [`build-pieces@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/build-pieces@v1.json), pairwise-disjoint parallel writing pieces with `write_scope` and `join` merge (`896cb821`, `06a16b8c`, `b15a7dbb`), planner guidance and definition-obstacle prompt alignment (`D-PT8` and [`OQ-PT3`](#OQ-PT3), Task `t1` landed in `8accdd53`), `flaw-call.json` reporting (`976db6b9`), builder-first `verify` returns (`D-PSS5`), delivery classification with `write_paths`, mid-run `OBSTACLE: delivery` restaging (`9725b59f`), and the cost report ([Section 5](#5-the-planning-stage-as-built)). [`OQ-PT8`](#OQ-PT8) was closed on 2026-11-20 by owner ruling [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2), and `tillr-item request` now defaults ordinary build requests to `single-worker@v1` (with remaining seat-selection and subagent work tracked in [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md)). Only blocked question [`OQ-PT7`](#OQ-PT7) and Task `t2` in [`tillr-planning-node-model-tiering-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-planning-node-model-tiering-plan.md) remain before `stage: BUILT`. The [Decision Ledger](#decision-ledger) separates verbatim dated owner rulings from designer decisions the owner may overturn.

> **In short.** What an item costs depends more on how its failures are caught than on which model runs it. Where [`planned-build@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) runs, a planning node cuts an item into pieces, each piece goes to the cheapest seat that is enough for its kind of work, and one stronger model checks the joined result before the gate.

**Why it matters.** Measured over this repository's own run records, fewer than half of spend went to runs that landed, and the median landed item ran three times ([Section 1](#1-what-the-run-history-says)). The owner's rule is that work is split by kind across seats, with cheaper models wherever they can do the work.

**The shape.** Three stages inside [`planned-build@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json): a read-only planner that proposes pieces (or leaves `work` unsplit, reports request flaws via `flaw-call.json`, or reports `no_change`), the pieces on the seats they name, and a verify node. Seats are names the backend policy maps to models, so a provider change is one policy edit.

**Cost.** Every item running [`planned-build@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) pays for a planner and a verify node on the mid model before any saving. Measuring that planner overhead on unsplit items led to [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2), which retires upfront `plan` on ordinary build items while keeping seat tiering and [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3)'s accepted-design planning runs.

**Start at** [Section 5](#5-the-planning-stage-as-built), what is built.

**Needs your ruling:** None open. One question remains blocked: [`OQ-PT7`](#OQ-PT7), until a planned item that split into pieces has landed and storage's [`OQ-TS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md#OQ-TS1) is answered. ([`OQ-PT8`](#OQ-PT8) was closed on 2026-11-20 by [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2).)

**Reads with:**

- [`tillr-planning-node-model-tiering-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-planning-node-model-tiering-plan.md): the companion build plan (`t1` landed in `8accdd53`; `t2` waits on [`OQ-PT7`](#OQ-PT7)).
- [`plan-step-skip-and-overlapping-pieces.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md): split-part `plan` skip, retirement of `needs-companion-plan-slice`, and collapsing overlapping `build-pieces@v1` proposals to one `build`.
- [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md): [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) (retiring upfront `planned-build@v1` on ordinary build items for builder-led execution) and `D-PSS5` (builder-first verify return).
- [`tillr-item-graphs.md`](../reference/tillr-item-graphs.md) and [`tillr-vocabulary.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md): workflows, nodes, proposals, `write_scope`, and parallel piece checkouts (`R-VO3`).
- [`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md): what a worker may end with (`D-JL11`, `D-JL15`), including `OBSTACLE: definition` and `OBSTACLE: delivery`.
- [`tillr-graph-is-the-path.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md): the rule against counts, and seats declared in the policy.
- [`model-benchmarks-from-drain-records.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md): replaying recorded tasks, the other way to compare models.

---

## 1. What the run history says

The design rests on one reading of the drain's own records: 334 recorded agent runs over 92 items, each turn priced from the harness's usage record, with every build run as one session on one model. The figures are shares, because prices and models change.

- **Most spend did not land.** 41% of spend went to runs that landed. Of 72 items with a landing, 21 landed on their first run, and the median landed item took three runs.
- **Spend is concentrated in large items.** The most expensive half of items held 87% of spend.
- **Failed runs are expensive, not cheap.** Of the build runs that edited files, 28% ended with their edits uncommitted, and runs that edited and then did not commit or were killed made up 43% of what build runs cost.
- **A build run's cost by phase** *(the phase names are coined here)*: editing 28%, diagnosing after the first edit 26%, running tests and reading their output 22%, orientation 13%, everything else 11%.
- **Orientation**, the reading a run does before its first edit, was 15% to 20% of a build run. It is the cost a split pays again for every node it adds.
- **Context was written to the provider cache more than once.** Build runs wrote about twice as many tokens to the cache as the sum of their largest contexts, which was about a quarter of build-run spend. Idle expiry does not explain it: turns that started five or more minutes after the previous turn carried under 2% of the writes.

### 1.5 What the history cannot say

| Unmeasured | Why | Consequence |
| :--- | :--- | :--- |
| A cheaper model's failure rate and turn count against a stronger one on equivalent work | The history has no side-by-side comparison | Every saving from a cheaper model is an estimate |
| What child sessions spend | A run's recorded cost leaves sub-agent usage out | Spend is understated by an unknown amount |
| The exact test wait | Background-task waits are capped and partly hidden | The test share is a lower bound |
| Why runs write their context to the cache twice | Inferred from totals, not diagnosed | [Section 1.6](#16-what-the-history-means-three-levers-ranked), lever 2 |

### 1.6 What the history means: three levers, ranked

1. **Failed and repeated runs are the biggest lever.** A lever that makes each failure cheaper, or catches it earlier, beats any price ratio.
2. **Context written to the cache more than once is the second lever.** It is independent of planning, except that smaller contexts make each rewrite cheaper.
3. **Routing to cheaper models is the third lever.** It saves the price ratio on whatever moves, provided the cheaper model does not fail more often or take more turns. It is the only lever that needs a planning node: a session cannot change models without losing its cache ([Section 9](#9-alternatives-considered)).

The design follows from this order. A planning node is worth having mainly because it makes failures cheap and early (lever 1) and keeps contexts small (part of lever 2). Giving pieces to cheaper models (lever 3) rides on the same structure.

---

## 2. Principles

- **P1. Each kind of work goes to the cheapest model that is enough for it.** This is the owner's rule, and the planner reads it in its brief from [`plan-guidance.md`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/plan-guidance.md): "Use cheap models for well-specified implementation and mechanical work", "Have a mid model verify the work", "Keep the expensive model for root cause, design and risky core changes."
- **P2. Kinds of work name seats, and models live only in the policy.** An item, a workflow and a plan name seats, never a model, so a provider change is one policy edit.
- **P3. One item outside.** Planning changes only the inside of an item. The queue, the gate and the landing still see one item ([`D-IG2`](../reference/tillr-item-graphs.md#why-its-this-way)).
- **P4. A split pays for its seams.** Each extra node pays a first turn and a partial re-orientation ([Section 1](#1-what-the-run-history-says)). A split is made only where it pays more than that.
- **P5. Failures come first.** Failed and repeated runs are the largest lever ([Section 1.6](#16-what-the-history-means-three-levers-ranked)), so planning is judged first by whether a stop loses one node instead of a whole run.
- **P6. A planner never edits what it is held to.** It names criteria by id. It never rewrites a criterion's text; when a criterion is wrong it says so and the design seat acts ([Section 5.4](#54-when-the-planner-cannot-plan)).
- **P7. Nothing counts attempts.** No node has a retry budget, no item has a number of plans it may use up, and no time limit fails work ([the graph design's rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md)). A node that cannot do its piece names who acts next.

---

## 3. The words

[Item graphs](../reference/tillr-item-graphs.md#the-words) defines workflow, stage, graph, node, node run and child session, and this document uses them unchanged.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Seat** | The name of a role a node asks for, such as `build` or `verify`. The backend policy in force maps each seat to a backend, and a backend names its harness, model and effort. Any well-formed name the policy maps is a seat | Not a model, and not a fixed list in code |
| **Read-only seat** | A seat the policy lists as one whose nodes may not write. A workflow that gives such a seat a writing node is refused when it loads | Not a promise about the model, only about what the node may do |
| **Piece** | One node's share of a planned item, as the planner proposes it: an id, a seat, whether it writes (`read_only` or `write`), optional `after` dependencies, a prompt, optional named outputs, and (when it writes) a `write_scope` | Not an item, and it has no place in the queue. Not a trunk commit: the item still lands as one |
| **Kind of work** *(coined here)* | What a node is for, named by what can tell whether it was done right: plan, design ruling, implement, settled edit, run a check, verify | Not a model and not a size. Each kind maps to one seat ([Section 4](#4-kinds-of-work)) |
| **Seam cost** *(coined here)* | What a new node pays before its first useful edit: its first turn and the orientation it repeats | Not the node's work |
| **Cheap, mid and expensive model** | The three levels the owner's guidance names. Which model each is, is a fact of the policy file in force | Not fixed |

---

## 4. Kinds of work

Each kind is defined by what the work needs and what can tell whether it is right. The seat is where the policy places it. The last column is the backend each seat maps to in the example policy, [`backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json), whose four pi backends are `pi-designer` (expensive), `pi` (mid), `pi-build` (cheap) and `pi-scout` (cheapest); an operator's own policy may map the same seats to other backends.

| Kind | What it needs | What tells whether it is right | Seat | Backend there |
| :--- | :--- | :--- | :--- | :--- |
| **Plan** | Judgment over the whole item; reads the tree; writes the piece list | The loader's refusals, then the verify node | `plan` | `pi` |
| **Design ruling** | Judgment that no test can check; writes prose that changes what gets built | The owner, or a judge | `design` | `pi-designer` |
| **Conflict repair** | A fix to an item's own definition: correct a criterion that contradicts the tree | The next build run and the documentation checks | `design` | `pi-designer` |
| **Implement** | Code against criteria | The gate; in a planned item, the verify node first | `build` | `pi-build` |
| **Escalated implement** | Hard or coupled changes after a cheap build attempt diagnoses model limits | The same | `tricky` | `pi` |
| **Settled edit** | Apply an edit the plan already decided | The same | `edit` | `pi-build` |
| **Write tests** | Tests written from the criteria | The same | `test-write` | `pi-build` |
| **Docs** | READMEs and documents | `vantage-check` and the documentation tests, which check structure and not substance | `docs` | `pi-build` |
| **Run a check** | Run a named check and report its result without fixing it | Its output existing; it may not write | `test-run` | `pi-scout` |
| **Scout** | Read and report; change nothing | The read-only rule and its output existing | `scout` | `pi-scout` |
| **Triage** | Read-only triage of documents or failures; change nothing | The read-only rule and its output existing | `triage` | `pi-scout` |
| **Classify delivery** | Decide whether an item is delivered to the repository, a fork, or both ([Section 5.9](#59-deciding-fork-versus-repository-delivery-at-plan-time)) | The validator; it may not write | `classify` | `pi-scout` |
| **Verify** | Join the pieces and check the result against every criterion | Nothing checks it but the gate that follows | `verify` | `pi` |
| **Review** | An independent verdict on a candidate | Nothing: the reviewer is the check | `review` | `pi` |
| **Command** | No model | The exit code | none: a command node | none |

Four facts about that table:

- **The cheapest backend never writes.** [`backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json) puts `pi-scout` only on `read_only_seats` (`scout`, `classify`, `test-run`, `triage`), and `ParseWorkflowPiece` in [`workflow_arguments.go`](../../tillr-drain/workflow/workflow_arguments.go) also forbids `access: "write"` on `plan`, `review` and `verify`.
- **A stronger model is reached by a diagnosis, never a count.** A build worker that has made and tested an attempt may report that the task exceeds its model; the item then moves to the next backend the policy's `escalate` list names for that seat.
- **A failed check has no seat of its own.** It goes back to the session of the worker that made the change.
- **Work that exists only for landing is never planned.** Conflict repair and the fixers for a broken trunk or a landing conflict run as one node; planning is for build items.

A policy that maps every seat except `design` to one backend has nothing to save by splitting.

---

## 5. The planning stage as built

The drain's [README](../../tillr-drain/README.md) is the reference; this section states the design it implements.

### 5.1 The workflow

[`planned-build@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) is a tracked workflow of three stages:

```text
plan    (seat plan, read-only)     proposes pieces, leaves `work` unsplit, reports request flaws (`flaw-call.json`), or reports `no_change`
work    (seat build, writes)       the single node an unsplit item runs (replaced when `plan` proposes pieces)
verify  (seat verify, read-only)   checks the candidate against the item's criteria before the gate
```

- **An accepted proposal** (`graph.proposal`) replaces `work` with up to 12 pieces, one node each, through [`build-pieces@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/build-pieces@v1.json).
- **A planner that proposes nothing** leaves `work` as it is so one `build` worker implements the item in one commit (including small, clear single-change requests; `do-it-now` commits on `read_only` stages were retired by `planAllowsQuickWay` in [`workflow.go`](../../tillr-drain/drain/workflow.go), documented in [`tillr-shared-path-serialization.md`](../reference/tillr-shared-path-serialization.md)), with `plan`'s report forwarded into `work`'s brief (`PreviousReport` in [`node_outputs.go`](../../tillr-drain/drain/node_outputs.go), `D-PSS6` in [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#decision-ledger)).
- **Request-flaw reporting (`flaw-call.json`, `976db6b9`)** lets `plan` report filed-request flaws (`F1`–`F7` in [`request-flaws.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/request-flaws.json)) alongside a proposal or alone so the design seat answers before any write piece starts.
- **A `RESULT: no_change` exit** (`cac38f0c`) lets `plan` leave the target clean at `base_sha` when reproductions show the repository needs no edit; `verify` independently checks every criterion at `evaluated_head = base_sha`, and for an accepted mirrored design item (`item-design-<slug>`) already satisfied on `HEAD`, `stampMirroredDesignBuiltOnNoChange` ([`workflow_exit_record.go`](../../tillr-drain/drain/workflow_exit_record.go)) stamps `stage: BUILT`.
- **A refused proposal** is recorded with its reason and returns to `plan`'s session without changing the graph — except `proposal-overlapping-write-scope` (`b15a7dbb`), which collapses directly to `planned-build@v1`'s single `work` stage without re-running `plan`.
- **Planning can make an item cheaper, and it never stops one for want of a plan.**

### 5.2 What a piece is, and what refuses one

A proposal holds at most 12 pieces (`WorkflowPiece` in [`workflow_arguments.go`](../../tillr-drain/workflow/workflow_arguments.go)). Each piece carries `id`, `seat`, `access` (`read_only` or `write`), optional `after`, `prompt`, optional named `outputs`, and — when `access` is `write` — a required non-empty `write_scope` naming the repository paths that piece writes (`read_only` pieces must omit `write_scope`). Writing pieces in a `build-pieces@v1` proposal must have pairwise-disjoint `write_scope` (`b15a7dbb`, [`plan-step-skip-and-overlapping-pieces.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md)). Items themselves carry no path fence ([`R-VO2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO2)), whereas piece `write_scope` feeds [`DeclaredPaths`](../../tillr-drain/internal/pathclaims/declared.go) (`06a16b8c`, [`tillr-shared-path-serialization.md`](../reference/tillr-shared-path-serialization.md); pre-dispatch `shared-path-held` holds were later removed in `f2217ef5`) and lets parallel writing pieces merge cleanly.

| The proposal (`graph_proposal.go`) | Recorded as |
| :--- | :--- |
| comes from a stage whose `may_replace` does not permit the target workflow | `proposal-disallowed` |
| fails JSON or schema parsing | `proposal-malformed` |
| exceeds argument bounds (such as `> 12` pieces, missing/forbidden `write_scope`, or bad `after` target) | `proposal-argument-bounds` |
| names a seat the policy in force does not map | `proposal-seat-unmapped` |
| gives a read-only seat (`read_only_seats` or `plan`, `review`, `verify`) a writing piece | `proposal-read-only-seat-writes` |
| declares a `write_scope` outside an active scope constraint | `proposal-scope-outside-fence` |
| gives a piece prompt paths outside its `write_scope` | `proposal-task-outside-scope` |
| tells a piece worker not to commit (or to commit on read-only) | `proposal-task-forbids-commit` |
| introduces a cycle in piece `after` edges | `proposal-cycle` |
| assigns overlapping `write_scope` paths to two writing pieces (collapses to one `build` without re-running `plan`) | `proposal-overlapping-write-scope` |

When `after` is omitted on every piece, writers run sequentially in list order on the item's primary worktree and ready `read_only` pieces run together. When `after` is present (`[]` for the entry frontier or `["<piece-id>", ...]` for explicit DAG edges, built in `896cb821` under owner ruling [`R-VO3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3) and designer decisions `D-VO15`, `D-VO19` and `D-VO20` in [`tillr-vocabulary.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#decision-ledger)), unordered writing pieces run in parallel in isolated per-node checkouts (`<lane-root>/<item-id>/nodes/<node-key>/worktree`) and merge onto the item branch at a synthesized `join` stage (`internal/joinmerge`). A later piece reads an earlier dependency's named outputs. Every writing piece owns real source or documentation edits (`D-PT8`, [Section 5.4](#54-when-the-planner-cannot-plan)).

### 5.3 The verify node

The verify node runs after `work` (or the joined pieces) and before the gate. It independently runs checks against the candidate, never cites worker reports as proof, and for each satisfied `verification-only` criterion names `node:<id>` in its evidence.

- **A not-done finding (including `uncovered:`) returns to the build step on the candidate head.** Under `D-PSS5` ([`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#decision-ledger), implemented in [`verify_return.go`](../../tillr-drain/drain/verify_return.go)), `verify-not-done` returns the candidate and the verifier's findings word for word to the build step (`verifyBuildSession` — resuming `work` when unexpanded, or inserting a repair `work` stage on the verified candidate when expanded into pieces) rather than re-running `plan`. Nothing counts distinct repair findings.
- **`plan-wrong:` returns to `plan` instead.** Only when the verifier begins a not-done reason with `plan-wrong:` (the piece split or scopes cannot meet the criterion), or when the returned builder ends blocked with `OBSTACLE: definition` and `EVIDENCE: plan-wrong:...` (`RefusalPlanWrong`), does the item return to `plan`.
- **An unchanged repeated finding holds on `verifier-triage`.** When the same file-scoped or unchanged finding recurs after repair (`verify_return.go`), the drain releases the lane and holds the item on `verifier-triage` (`D-JL10`) so an unfixable loop cannot spin.
- **The verifier is a model, not a command.** Whether a named piece satisfies a criterion is its judgment; the gate still runs after it.

[The diff-review design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md) proposes unifying landing review with this evaluator step after the gate.

### 5.4 When the planner cannot plan

A planner that cannot cut a piece without an owner-level design decision proposes nothing and ends its report with `OBSTACLE: owner`, a `QUESTION:` line, and `RESULT: blocked`. The design seat receives it as a conflict, answers from settled documents when possible, or surfaces an open question in the design document.

A planner or builder reports `OBSTACLE: definition` when an item's words or criteria contradict the tree, amend or overturn a recorded ledger decision in `docs/design/`, or cannot be met as stated ([`OQ-PT3`](#OQ-PT3), built in [`planned-build@v1.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) via `8accdd53`). For an accepted mirrored design item (`item-design-<slug>` on `planned-build@v1`, [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3)) that requires several commits, `plan` follows the Mirrored design instructions to write `<stem>-plan.md` through the write node (`needs-companion-plan-slice` was retired as an active hold in `fa315f5b`; [`plan-step-skip-and-overlapping-pieces.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md)). That follows [`D-JL11`](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11); who may supersede a frozen criterion is ruled in [`OQ-CR2`](../reference/criterion-repair.md#OQ-CR2).

**How a plan cuts writing pieces (`D-PT8`, reconciled with `write_scope`).** Items carry no path fence ([`R-VO2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO2)), and an unsplit `work` stage inherits the whole repository outside the shared [deny-list](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#51-the-work-and-its-statement). When `plan` splits `work` into `build-pieces@v1`, each writing piece declares a pairwise-disjoint `write_scope` broad enough for the result it owns (used for parallel checkout joins under [`R-VO3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3) and path-claim tracking under [`tillr-shared-path-serialization.md`](../reference/tillr-shared-path-serialization.md)), superseding `D-PT8`'s original assumption that pieces carry no path field. The decomposition rules of `D-PT8` are enforced in [`plan-guidance.md`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/plan-guidance.md) (`8accdd53`):

- **Coupled work stays with one writer.** When an item's criteria share one repair and one verification run across a module, its test runner and `tests/`, `plan` leaves `work` unsplit and forwards `plan`'s report into `work`'s brief.
- **Every writing piece owns real source or documentation edits.** A piece that changes `tools/tillr*` includes `yolo-packs/tillr/` in its `write_scope`, runs `just pack-sync`, and commits the regenerated mirror in its own commit, as [`brief-template.md`](../../tillr-run/backends/brief-template.md) requires.
- **No standalone `pack-sync` piece, and no verification-only writing piece.** Such a piece starts with nothing left to commit and falsely raises an obstacle. Verification-only steps go to `read_only` seats (`test-run`), never to a standalone writing piece, `verify`, `review`, or `plan`.
- **A `verify-not-done` return repairs on the joined candidate.** Under [`verify_return.go`](../../tillr-drain/drain/verify_return.go), an expanded graph inserts a repair `work` stage on the `build` seat over the joined candidate rather than narrowing repair to a trailing documents-only piece.

### 5.5 A worker that still works alone

The worker's brief lists every seat the policy in force maps, one line each with its purpose, and marks the read-only ones. A fixed paragraph tells the worker to give mechanical searching, editing and checking to the cheaper sub-agents its own harness offers. Those sub-agents' models are chosen by the harness's configuration, not by tillr's policy, and their spend is inside the run's.

### 5.6 The cost report

`tillr drain why`, with no item named, prints:

- the recorded cost of each landed item, and the sum for each seat;
- the median cost of the last twenty landed build items;
- once ten items have landed through `planned-build@v1`, the same median for those items.

A run with no recorded cost makes every sum it belongs to print `unknown`, never zero.

### 5.7 What selects `planned-build@v1`, and what is built or deferred

| Thing | State on `HEAD` (`a966775da3f6`) | Evidence |
| :--- | :--- | :--- |
| Which items run through `planned-build@v1` today | Accepted mirrored design items (`item-design-<slug>` on `seat = "plan"`) default to it (`7aa1b377`, [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3)), and document/plan items run it when they name `workflow: planned-build@v1`. Ordinary CLI `build` requests now default to `single-worker@v1` per [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) (with `--workflow` removed from `tillr-item request`), and split parts (`item-part-*`) skip `planned-build@v1` for `single-worker@v1` ([`plan-step-skip-and-overlapping-pieces.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md)) | [`request.go`](../../tillr-item/item/request.go), [`workflow_defaults.go`](../../tillr-drain/drain/workflow_defaults.go) |
| Repo-wide `[workflows.default]` override for every build item | Not set, and superseded by [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) | `rg workflows .tillr.toml` finds nothing |
| Static size rule that plans only large items | Rejected by [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) ([Section 6.2](#62-a-size-rule-tested-on-the-history)) | [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) |
| A command that checks each piece the moment it finishes | Deferred ([Section 9](#9-alternatives-considered)). The command registry holds `pack-sync` | [`commands.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/commands.json) |
| Parallel writing pieces and `join` merge | Built (`896cb821`, [`R-VO3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3)): optional `after` on [`build-pieces@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/build-pieces@v1.json) stages isolated per-node checkouts and merges them | [`workflow_arguments.go`](../../tillr-drain/workflow/workflow_arguments.go) |
| The `delivery` obstacle of [Section 5.9](#59-deciding-fork-versus-repository-delivery-at-plan-time) | Built (`9725b59f`, extended with `write_paths` in `06a16b8c`) | `ObstacleDelivery` in [`obstacle.go`](../../tillr-drain/internal/triage/obstacle.go), [`delivery_obstacle.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/boundary/delivery_obstacle.go), [`delivery_obstacle_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/delivery_obstacle_test.go) |

### 5.8 One writer for each piece of state

| State | Its one writer |
| :--- | :--- |
| The item, its criteria and place in the queue | The item utility, from the documents or from a filing through its command line. Planning writes none of it |
| The proposal | The planning node's run, as an output the drain checks and records |
| The graph and its revisions | The drain, in the one transaction that applies or refuses a proposal ([`D-IG3`](../reference/tillr-item-graphs.md#proposals-and-graph-revisions)) |
| A piece's commits | That piece's node run — sequentially in the item's primary worktree when `after` is omitted, or in its own per-node checkout (`nodes/<node-key>/worktree`) joined onto the item branch when parallel (`R-VO3`) |
| A node's seat, model, outcome and usage | The drain, when the node starts and settles |

### 5.9 Deciding fork versus repository delivery at plan time

Owner ruling (`D-PT9`): *"There should not be a way to mis-file an item such that it leads to bad downstream work. That should be decided later in the process."* The case behind it is an item whose change belongs in a fork the repository tracks rather than in repository files. A filer should not have to know a lane's fork checkout path to file fork work, and fork work filed with repository paths must not be staged as repository work.

The delivery contract that applies the ruling (the implementation choices are the designer's):

1. **File new work from its words.** The request face ignores `--path` with a notice. Fork delivery is never inferred from a path list.
2. **Classification decides the delivery target, repository `write_paths`, and piece order.** Before any writer is dispatched, a read-only classification step (`ClassifyDelivery` in [`delivery.go`](../../tillr-drain/internal/boundary/delivery.go)) decides from the item's words and the tree whether the change is delivered through repository files (`repo`, naming exact `write_paths`), one or more tracked forks (`fork`, naming `forks`), or both (`both`, naming `forks` and exact repository `write_paths`, staged as the fork piece(s) first and the dependent repository piece after; `06a16b8c`). A fork piece gets an isolated fork checkout starting from the fork head, non-delivery worker instructions, the fork's gate, and lander-owned advancement of the fork's delivery branch before any dependent repository piece dispatches or lands.
3. **A mid-run `delivery` obstacle restages without an operator.** A worker that discovers mid-run that its change belongs to a fork it was not staged for ends with `OBSTACLE: delivery` naming `FORK: <fork>` (and optional repository `WRITE_PATHS:`) per [`D-JL15`](../reference/tillr-judge-and-lifecycle.md#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15) and [`D-JL40`](../reference/tillr-judge-and-lifecycle.md#D-JL40); `DeliveryObstacleCase` ([`delivery_obstacle.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/boundary/delivery_obstacle.go)) and `obstacle_route.go` restage the item onto the fork delivery graph and continue without operator intervention (`9725b59f`).
4. **Workers can never move a delivery branch.** The drain checks every candidate before the gate and refuses any run that moved a fork's delivery branch, excluding lander-marked deliveries.

Classification before writer dispatch, fence-independent targets, restart continuation, and mid-run `OBSTACLE: delivery` restaging are covered by `TestDeliveryClassificationPrecedesWriterDispatch`, `TestDeliveryTargetDoesNotComeFromFence` and `TestDeliveryMixedContinuesAfterLoopRestart` in [`delivery_routing_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/delivery_routing_test.go) and by [`delivery_obstacle_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/delivery_obstacle_test.go).

---

## 6. What planning costs, and what would choose it

### 6.1 The estimate

Planning's cost is modeled, not measured. The model starts from one successful single-worker run and splits it into three pieces using the phase shares of [Section 1](#1-what-the-run-history-says), adding a plan, one seam per piece, and a full rerun on the stronger model for any cheap piece that fails. It says three things:

- **Against one cheap-model run that succeeds, planning costs more on every small and medium item.** The planner and the seams exceed the saving until the item is several times the cost of a plan.
- **Planning's case is failure, not price.** The model ignores retries. The items a size rule would pick landed on their first run 16% of the time ([Section 6.2](#62-a-size-rule-tested-on-the-history)), and under a split a stop loses one piece instead of a run.
- **The model leaves out the verify node.**

So the estimate cannot settle whether planning pays. Ten real items can ([Section 7](#7-how-the-owner-learns-whether-it-pays)).

### 6.2 A size rule, tested on the history

No rule decides which items are planned. One was drafted and tested against 85 build items in the run history: plan a build item when it has many criteria or its paths span three or more module directories.

| Rule at first dispatch | Items selected | Share of spend | Landed on the first run: selected, others |
| :--- | ---: | ---: | :--- |
| 5+ criteria, or 3+ modules | 56 | 81% | 9 of 56 (16%), 12 of 29 (41%) |
| 6+ criteria, or 3+ modules | 40 | 57% | 5 of 40, 16 of 45 |
| 4+ criteria, or 3+ modules | 75 | 97% | 15 of 75, 6 of 10 |

The rule is a weak predictor of cost: it separates mean spend per item by about a factor of two. It is a better predictor of trouble. Criteria count alone barely discriminates, because most items have four or more. On 2026-11-20 the owner closed [`OQ-PT8`](#OQ-PT8) in [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) by retiring the separate upfront `plan` step on ordinary build items in favor of builder-led execution (`single-worker@v1`), tillr-controlled subagents, and `OBSTACLE: seat` escalation — eliminating both the no-split planner tax and the need to tune a static size heuristic.

### 6.3 How many pieces

A proposal is capped at 12 pieces. Each added node pays a seam, so many small pieces spend their saving on seams, and every handoff loses context that a piece's outputs only partly restore. The smallest useful split is one package of code plus its documents. This is advice for whoever edits the planner's guidance, not a rule the loader enforces.

---

## 7. How the owner learns whether it pays

1. **Keep the build baseline priced.** The median of the last twenty landed build items (`landed_cost.go`) prints a figure only when each of their runs recorded a cost.
2. **Compare `planned-build@v1` items once ten have landed.** Whenever ten or more items have landed through `planned-build@v1`, `tillr drain why` prints `median cost, last 20 landed planned-build@v1 items` beside the ordinary build median and the per-seat sums.
3. **Production experience closed [`OQ-PT8`](#OQ-PT8) via [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2).** Running `planned-build@v1` on every `tillr item request` paid for a cold `plan` session even on single-commit build requests ([`tillr-plan-step-and-seat-selection.md` Section 2](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#2-retiring-planned-buildv1-on-build-requests-while-keeping-companion-plan-planning-oq-pss2)), leading to the owner's 2026-11-20 rulings ([`D-PSS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#D-PSS1), [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2)) retiring upfront `planned-build@v1` on ordinary build requests while keeping accepted mirrored designs on `planned-build@v1` ([`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3)).

A second way to compare models is designed: replaying recorded tasks for several models side by side, in [the model benchmarks design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md). The cost report compares what landed items cost in production; a replay compares models on the identical task. Neither replaces the other.

The cost medians are the one comparison computed inside tillr. Every other comparison between backends is computed outside it, from the run records (`D-PT5`).

---

## 8. Worked examples

Four shapes of item recur in the run history, and each says something about when to plan:

- **A blocker outside the fence.** An item whose build runs each found that it needed a capability its fence did not include cost several design answers. A planner cannot see such a blocker before trying; it would have found it for about what the build runs did.
- **A small change in one package.** One clean run, mostly orientation and tests. A plan costs more than the whole item, so a small item should never be planned.
- **A large item over several modules.** Most of its cost was runs that stopped or were killed after hundreds of turns with a context near the model's window, and ended without a commit. This is the case planning is for: under a split, each stop costs one piece.
- **A single long design run.** Most of its cost was context written to the cache many times over. Neither routing nor planning touches that.

---

## 9. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| **A cheap model only behind a command that checks it the moment it finishes**, with each piece carrying its own registered check | **Not adopted.** The owner's rule puts cheap models on well-specified work and has a mid model verify. A per-piece command check could be added on top of the verify node; it is not proposed until planned items show what the verifier misses |
| **A ladder of models for each seat**, climbed one rung per failed check, with a fixed number of rungs per piece and re-plans per item | **Rejected.** Each of those is a count, and the owner ruled counts out. A stronger model is reached when a worker's tested attempt shows the task exceeds its model |
| **One session that switches model mid-run** | **Rejected.** A new model has none of the old one's cache, so a switch writes the whole context again. A node is one invocation on one route ([`D-IG12`](../reference/tillr-item-graphs.md#why-its-this-way)) |
| **Many tiny nodes** | **Rejected as a goal; the cap is 12 pieces.** Each node pays a seam, and every handoff loses context |
| **Cheaper sub-agents inside one worker** | **Adopted beside planning, not in place of it.** The worker's brief encourages it ([Section 5.5](#55-a-worker-that-still-works-alone)). tillr cannot fence, check or count a sub-agent apart, which is what a piece is for |
| **Planning on the expensive model** | **Rejected.** The expensive model's orientation alone costs more than most build items cost in total |
| **Committing the plan as a document** | **Open, and blocked:** [OQ-PT7](#OQ-PT7). The plan is kept with its run and shown on the item's page |

---

## 10. What this design does not do

- It does not split one item into several items, and does not change the queue, the gate or the landing (P3).
- It does not let any node edit criteria (P6).
- It does not count attempts, plans or fixes, and it sets no spending limit (P7).
- It does not turn upfront planning on for every ordinary build item: [`OQ-PT8`](#OQ-PT8) was closed by [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2), which retires upfront `planned-build@v1` on ordinary build items in favor of builder-led execution (owned by [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md)).
- It does not route design rulings below the design seat.
- Parallel checkout staging and `join` merge for unordered writing pieces (`after` in [`build-pieces@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/build-pieces@v1.json)) are governed by [`tillr-vocabulary.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3) (`R-VO3`, overturning [`OQ-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)).
- It does not touch the sub-agent seat profiles of [the seat-profile design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md). They govern child sessions, and this design governs nodes.

---

## 11. Risks

| Risk | What limits it |
| :--- | :--- |
| A cheap model takes many more turns than the mid model, so its real price ratio is near 1 | No side-by-side comparison exists ([Section 1.5](#15-what-the-history-cannot-say)); the cost report compares medians and [model benchmarks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md) compare replays |
| A cheap piece is wrong in a way the verifier misses | The gate still runs, and automatic revert is on for a landing that turns the trunk red. A command check per piece is the deferred remedy ([Section 9](#9-alternatives-considered)) |
| A cheap model's change breaks the loop's own code | The same: the module's suite, the gate and automatic revert, as for any model ([`OQ-PT5`](#OQ-PT5) in the Decision Ledger) |
| The planner splits along the wrong seams, so pieces fight or leave a criterion uncovered | `verify-not-done` returns to the build step on the candidate head with findings word for word (`D-PSS5`), or returns to `plan` on `plan-wrong:`; an unchanged repeated finding holds on `verifier-triage` (`D-JL10`) |
| Upfront planning costs more than it saves on unsplit build items | Resolved by [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) (closing [`OQ-PT8`](#OQ-PT8)): ordinary build items move to builder-led execution (`single-worker@v1`) without an upfront `plan` tax |
| The before-and-after comparison is made against `unknown` | Step 1 of [Section 7](#7-how-the-owner-learns-whether-it-pays) |

---

## 12. Rulings this builds on

| Ruling | What it means here |
| :--- | :--- |
| Cheaper models do build work, with a mid model verifying ([`OQ-PT1`](#OQ-PT1) in the Decision Ledger) | The build, edit, test-write and docs seats sit on a cheap backend; plan, verify, tricky and review on the mid one |
| The cheapest model is not a worker | It fills only read-only seats (`scout`, `classify`, `test-run`, `triage`) |
| [`D-IG3`](../reference/tillr-item-graphs.md#why-its-this-way), [`D-IG4`](../reference/tillr-item-graphs.md#why-its-this-way), [`D-IG12`](../reference/tillr-item-graphs.md#why-its-this-way) and [`R-VO3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3) (overturning [`OQ-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)) | Planning is a proposal; nothing loops without a state change; sequential writers share the item worktree while `after`-unordered writers run in isolated node checkouts and `join` |
| [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) (2026-11-20) and [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3) (2026-11-27) | Ordinary build items retire upfront `planned-build@v1` for builder-led execution; accepted mirrored designs (`item-design-<slug>` with `seat = "plan"`) run `planned-build@v1` |
| No attempt counts, retry budgets or exhausted states; seats are declared in the policy, with no rungs ([the graph design's ledger](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md#decision-ledger)) | No ladders and no caps on plans |
| A worker ends with its commit or a named obstacle ([`D-JL11`](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11), [`D-JL15`](../reference/tillr-judge-and-lifecycle.md#48-planning-time-fork-delivery-the-delivery-obstacle-and-patch-branch-refusal-d-jl15)) | A wrong criterion is a `definition` obstacle; fork discovery mid-run is a `delivery` obstacle; there is no `fence` obstacle kind |
| Comparisons between backends are computed outside tillr | Except the cost medians of [Section 5.6](#56-the-cost-report) |
| The observatory shows usage, never a price | The cost report is the drain's own text output, not the observatory's |

---

## Decision Ledger

Each row says which kind it is. An **owner ruling** records dated verbatim words the owner said. A **designer's decision** was made by a design seat from the evidence named; the owner has not reviewed it and may overturn it.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-PT1"></a>[`OQ-PT1`](#OQ-PT1) | **Owner ruling.** Cheaper models do build work: a cheap model implements, the cheapest scouts, and the mid model is used *"where appropriate"*, with work split *"into different seats as we see fit"* | 2026-11-18 | [Section 4](#4-kinds-of-work) | ✅ [`backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json) |
| <a id="OQ-PT2"></a>[`OQ-PT2`](#OQ-PT2) | **Closed without a ruling.** A trial of the cheap model on a few named items before it builds anything else is moot once the owner put it on the build seat | 2026-11-18 | [Section 7](#7-how-the-owner-learns-whether-it-pays) | — nothing to build |
| <a id="OQ-PT3"></a>[`OQ-PT3`](#OQ-PT3) | **Owner ruling, made elsewhere.** A planner that finds a criterion it cannot meet reports it and the design seat acts; it never rewrites the criterion. This is the `definition` obstacle of [`D-JL11`](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11); who may change a criterion is [`OQ-CR2`](../reference/criterion-repair.md#OQ-CR2) | 2026-11-18 | [Section 5.4](#54-when-the-planner-cannot-plan) | ✅ (`8accdd53`, [`planned-build@v1.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json)) |
| <a id="OQ-PT4"></a>[`OQ-PT4`](#OQ-PT4) | **Designer's decision (amended by [`R-VO3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO3)).** Items carry no path fence ([`R-VO2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO2)) and unsplit `work` needs no path list; when `plan` splits `work` into writing pieces, `ParseWorkflowPiece` requires pairwise-disjoint `write_scope` per writing piece (`workflow_arguments.go`, `06a16b8c`, `b15a7dbb`) for parallel checkout joins and path-claim tracking | 2026-11-19 | [Section 5.2](#52-what-a-piece-is-and-what-refuses-one), [Section 5.4](#54-when-the-planner-cannot-plan) | ✅ |
| <a id="OQ-PT5"></a>[`OQ-PT5`](#OQ-PT5) | **Designer's decision.** A cheaper model may change the loop's own code, with no special rule for it: the owner's instruction made no exception, and the gate and automatic revert apply to every model. **Rejected:** starting loop-code work on the stronger model, which would keep most of the queue off the cheaper one | 2026-11-18 | [Section 11](#11-risks) | ✅ nothing to build |
| <a id="OQ-PT6"></a>[`OQ-PT6`](#OQ-PT6) | **Owner ruling.** No item has a number of plans it may use: *"No attempt counts, retry budgets or 'exhausted' states."* Under `D-PSS5` (`verify_return.go`), `verify-not-done` returns uncounted to the build step on the candidate head (`plan-wrong:` returns to `plan`), and an unchanged repeated finding holds on `verifier-triage` (`D-JL10`) | 2026-11-17 | [Section 5.3](#53-the-verify-node) | ✅ |
| <a id="OQ-PT8"></a>[`OQ-PT8`](#OQ-PT8) | **Owner ruling, made in [`D-PSS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#D-PSS1) and [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2).** Quoted verbatim: *"Most tasks are build tasks which shouldn't require a separate planning step."* and [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2) answer *"A"* (*"Retire `planned-build@v1` for build requests; keep lightweight `classify`."*). Retires the separate upfront `plan` step (`planned-build@v1`) on ordinary build items in favor of builder-led execution (`single-worker@v1`), tillr-controlled subagents, and `OBSTACLE: seat` escalation; accepted mirrored designs run `planned-build@v1` under [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3) (`7aa1b377`) | 2026-11-20 | [Section 6.2](#62-a-size-rule-tested-on-the-history), [Section 7](#7-how-the-owner-learns-whether-it-pays) | ✅ for `tillr-item request` (`single-worker@v1` default); remaining subagent policy owned by [`tillr-plan-step-and-seat-selection.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md) |
| <a id="D-PT1"></a>`D-PT1` | **Designer's decision.** Each kind of work is a seat, and the seat list is open: any name the policy maps | 2026-11-16, amended 2026-11-18 | [Section 4](#4-kinds-of-work) | ✅ |
| <a id="D-PT2"></a>`D-PT2` | **Designer's decision.** A planner's list of pieces is a bounded workflow argument: `pieces`, at most 12 entries | 2026-11-16, amended 2026-11-18 | [Section 5.2](#52-what-a-piece-is-and-what-refuses-one) | ✅ |
| <a id="D-PT3"></a>`D-PT3` | **Withdrawn.** Ladders and rungs per piece are counts, which the owner ruled out. The policy's `escalate` list moves an item to a stronger backend on a worker's diagnosis | 2026-11-18 | [Section 9](#9-alternatives-considered) | — |
| <a id="D-PT4"></a>`D-PT4` | **Designer's decision.** The planner is the first node of `planned-build@v1`, and a planner that proposes nothing leaves the item to one worker (forwarding `plan`'s report under `D-PSS6`; ordinary build default retired under [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2)) | 2026-11-16, amended 2026-11-18 | [Section 5.1](#51-the-workflow) | ✅ `planned-build@v1` |
| <a id="D-PT5"></a>`D-PT5` | **Designer's decision.** tillr records each node's seat, model and cost, and comparisons between backends stay outside it, with one exception: `tillr drain why` computes cost medians | 2026-11-16, amended 2026-11-18 | [Section 5.6](#56-the-cost-report) | ✅ |
| <a id="D-PT6"></a>`D-PT6` | **Withdrawn.** "One re-plan, as the next attempt" is a count. A re-plan occurs only on `plan-wrong:` (`verify_return.go`) | 2026-11-18 | [Section 5.3](#53-the-verify-node) | — |
| <a id="D-PT7"></a>`D-PT7` | **Superseded.** A refused run goes back to its worker's own session with no token bound ([how a worker run's ending moves its item](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)) | 2026-11-18 | [Section 4](#4-kinds-of-work) | ✅ elsewhere |
| <a id="D-PT8"></a>`D-PT8` | **Designer's decision.** Coupled cross-module work may stay unsplit; every writing piece owns real edits and runs `just pack-sync` in its own commit when it changes `tools/tillr*`; an expanded `verify-not-done` repairs on the joined candidate (`verify_return.go`). Piece `write_scope` superseded the "no path list per piece" sub-claim (`workflow_arguments.go`). **Rejected:** a standalone `pack-sync`, verification-only or trailing documents-only writing piece | 2026-11-20 | [Section 5.4](#54-when-the-planner-cannot-plan) | ✅ (`8accdd53`, [`plan-guidance.md`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/plan-guidance.md)) |
| <a id="D-PT9"></a>`D-PT9` | **Owner ruling**, with the designer's implementation choices. Quoted verbatim: *"There should not be a way to mis-file an item such that it leads to bad downstream work. That should be decided later in the process."* Filing takes words; `ClassifyDelivery` decides `repo`, `fork` or `both` (with `forks` and exact `write_paths`); mid-run `OBSTACLE: delivery` restages onto the named fork without operator intervention (`9725b59f`); no worker moves a fork's delivery branch. **Rejected:** requiring a filer to write a lane's fork checkout into a fence, and blocking for the operator on a `delivery` obstacle | 2026-11-19 | [Section 5.9](#59-deciding-fork-versus-repository-delivery-at-plan-time) | ✅ (`delivery.go`, `obstacle.go`, `delivery_obstacle.go`) |

---

## Open Questions

1. 🔒 **OQ-PT7: Do you want an item's runtime piece plan committed as a document, as well as shown on the item's page?**

   Design-level companion plans (`<topic>-plan.md`) already commit in Git ([per-step question holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md)). When `planned-build@v1` splits a single item into runtime pieces, the item's page shows the pieces, any refusal and each revision from the store, and nothing extra is committed. A committed runtime plan could be read in Vantage and outlive the store, at the cost of an extra file per split item.

   - **A — The item's page only**, as built. Nothing extra lands with the item.
   - **B — Committed too.** A short runtime plan document rides in the item's commit.

   <!-- vantage: question id=OQ-PT7 blocked-on="first-planned-item-with-pieces-landed, ./tillr-storage.md#OQ-TS1" leaning="The item's page only (A): a runtime piece proposal records how one attempt went, while design documents and companion plans hold what must be built." -->

   _Leaning:_ The item's page only (A): a runtime piece proposal records how one attempt went, while design documents and companion plans hold what must be built.

   Blocked until a planned item that split into pieces has landed, so there is a landed runtime split to inspect, and until [the storage design's first question](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md#OQ-TS1) settles where an item's record lives.

   **Answer:**
   > _(empty — fill in when decided)_
