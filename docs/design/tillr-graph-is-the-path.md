---
title: "The item graph is the whole path, and one pure function decides what comes next"
status: accepted
stage: DECIDED
updated: 2026-12-27
tags:
  - tillr
  - graphs
  - dag
  - drain
  - policy
  - landing
  - design
summary: "Every act on a tillr item (build, rewrite, design answer, judge, join, gate, landing, revert, owner question, sub-agent) is a node in that item's graph. Execution data belongs to its node, a node is fixed once it starts and done once it ends, and one pure function over the graph and a short list of facts adds whatever nodes are needed next. An item is scheduled against the running-agent limit and acquires its own worktree; parallel writing nodes run in per-node checkouts that join onto the item branch."
next: "Build the running-agent limit and item-owned worktrees, then the policy-function migration steps of Section 13."
depends-on:
  - ../reference/tillr-item-graphs.md
  - ../reference/tillr-drain-successor.md
  - ../reference/gate.md
  - landing-principles.md
---

# The item graph is the whole path, and one pure function decides what comes next

**Status:** 2026-11-27; reconciled 2026-12-20. Every question is closed; [`OQ-GP8`](#OQ-GP8) (heavy-red attribution and duplicate fixers) was closed 2026-12-20 as a designer's decision whose build belongs to [heavy-red attribution and fixer deduplication](./heavy-red-attribution-and-fixer-dedup.md). Built: the static workflow machinery ([item graphs](../reference/tillr-item-graphs.md)); item-owned worktrees, count/disk bounds and the Observatory's Running work view (slices 2–4 of [Section 13](#13-migration-order)); per-node writer checkouts and item-branch joins (slice 5 of [Section 13](#13-migration-order), [`D-GP16`](#D-GP16), [`D-GP17`](#D-GP17), [`D-GP19`](#D-GP19), [`D-GP20`](#D-GP20)); and, as rules of the drain with no node behind them, the routing rules listed in [Section 12](#12-what-this-replaces), including the waiting rule for a red trunk (automatic revert and inline historical bisection were retired by the 2026-12-22 owner ruling in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)). Not built: the whole-life graph (gate, judge, landing and later acts as nodes), the policy function, the store's fog checks, the running-agent limit, subagent hoisting and the refusal for a check the trunk no longer has ([`D-GP18`](#D-GP18)). In [the ledger](#decision-ledger), `OQ-GP` and `R-GP` rows are owner rulings, except [`OQ-GP2`](#decision-ledger), closed without one, and [`OQ-GP8`](#OQ-GP8), closed as a designer's decision; `D-GP` rows are the designer's engineering decisions. The owner may overturn any designer's decision.

> **In short.** An item's graph stops being a template for its build and becomes the record of everything that happened to it. Nothing routes work except one pure function that reads the graph and adds the nodes it lacks, so every "what next" is a table row with a test, and every repetition has a stated cause.

**Why it matters.** The built graph ends before the gate. What follows the gate (refusals, conflicts, design conflicts, rewrites, a red trunk) is routed by separate rules of the drain, each with its own state, so no one place says what happens next or why.

**The shape.** Four parts: a per-item graph of nodes with stated endings and execution data belonging directly to each node; the fog-of-war invariant (a node that has started can never change), which the store enforces; a pure policy function that transforms only what has not started; and a scheduler that chooses who runs each ready node against the running-agent limit while each item owns its branch and worktree (and concurrent writers run in per-node checkouts that join back onto the item branch). A queue-level pass and the trunk's proof sit above the items under the same invariant.

**Cost.** It overturns seven rows of the item-graph ledger, including the rule that a sub-agent is never a node (`D-IG11`, `D-IG12`) and the rule that writing nodes of one item run strictly one at a time ([`OQ-IG3`](../reference/tillr-item-graphs.md#why-its-this-way), overturned by [`R-GP1`](#R-GP1)). It drops the words "attempt" and "lane", the numbered lane pool and the hold vocabulary. It needs each adapter to state how its node ended instead of leaving that to a reading of the log. There is no landing cap ([OQ-GP7](#OQ-GP7)).

**Start at [Section 5.3](#53-the-starting-rule-table)**, the rule table. The model before it exists to make that table safe, and everything after it is a consequence.

**Needs your ruling:** None.

**Reads with:** [item graphs](../reference/tillr-item-graphs.md) (the built graph machinery this extends and partly overturns), [the drain's successor function](../reference/tillr-drain-successor.md) (the earlier pure function this splits in two), [the core and the landing definition](./tillr-core-and-git-landing.md) (why the rule table belongs to a definition), [the gate reference](../reference/gate.md) (the full-suite tier, the green pointer and the revert setting), [the landing principles](./landing-principles.md) (rulings a landing change is checked against), [early design landing](./tillr-early-design-landing.md) (how a question and its design reach the trunk ahead of their item), [the landing call](../reference/tillr-landing-call.md) (how a worker states its ending), [the storage design](./tillr-storage.md) (the structure behind the store), [the vocabulary](./tillr-vocabulary.md) (one meaning for item, node, run, session and worktree; [Section 6](#6-scheduling) carries its text on worktrees).

---

## 1. The direction and the rules

The owner's direction, restated:

- **Everything is a node.** The item graph shows the entire path an item took: judging, landing, rewrites, gate runs, failures and successes. A function runs over the graph, often and cheaply, and adds whatever nodes are required. When a worker thinks it is done, a gate node is added after it; when the gate ends, the function runs again and sends the work to landing or back to the session that produced it.
- **A node cannot be restarted.** A resume node continues an earlier node's session from where it stopped, and a fork node starts from a copy of it.
- **Fog of war.** Any transformation of the graph is possible except one that changes something already acted on. There are no loops, and a done node stays done; its assets may be reused.
- **A node's definition is fixed as it starts.** Crash recovery resumes the same node. New nodes are created for events, not for exceptions; exceptions are logged for later analysis.
- **Sub-agents are hoisted into nodes** wherever the harness allows.
- **A design answer commits on the item's branch**, so the worker that asked resumes from it and the answer cannot be out of date for that worker.
- **A red trunk has a scoped remedy:** a fix-forward repair for each named failure, or quarantine for a judged flake.
- <a id="R-GP1"></a>**[`R-GP1`](#decision-ledger).** Execution data belongs to the node: an item has a graph, the graph has nodes, and each node holds the data about what it executed. Whether writing nodes run in parallel is up to the item's plan.
- <a id="R-GP2"></a>**[`R-GP2`](#decision-ledger).** A lane has no life of its own. An item is scheduled, it runs, and its execution has a worktree.

The rules this design is held to, numbered so later sections can cite them:

| Rule | What it requires |
| :--- | :--- |
| **R1** | No attempt counts, retry budgets or "exhausted" states. No time limit fails work; a budget is a target that is shown. |
| **R2** | No guess trigger. Nothing re-runs because a hash, a document, a policy file or the trunk tip changed. Each event does only the one thing it means. An edit to an item's description does not by itself re-run a designer or cancel work. |
| **R3** | An item reaches the owner only through an explicit objection that names him, recorded as an open question in a design document. A run that states nothing returns to its producer. The owner sees two categories: "draining" and "needs you". |
| **R4** | A gate refusal returns to the same producing session with the gate's output, uncounted, as often as needed. |
| **R5** | A killed or interrupted run resumes as the same node. Nothing is counted. The interruption is logged. |
| **R6** | Bugs are fixed, not guarded. A held state names who moves it. The loop never stops on one item's condition. |
| **R7** | The prose rewrite stays, as a node in the item's own graph on a cheap, fast model with a small context. |
| **R8** | Work is built against the latest trunk, never a past commit. A design that does not fit the trunk is a redesign, stated as one. Items that churn the same ground get dependencies. By [gate reference `D-GR24`](../reference/gate.md#why-its-this-way), a new item starts from the last proved trunk commit, and only after its blocker's landing is proved; a trunk fixer starts from the tip. See [Section 3.7](#37-the-item-branch-and-the-latest-trunk). |
| **R9** | A pass over the whole queue may fix dependencies and order that no single item can see, without becoming a guess trigger. |
| **R10** | The red cap is not accepted. Reds must not pile up, and there must be a way to pull things out and land them. An unproven trunk is never treated as red. |
| **R11** | A design answer, a rewrite and a triage commit on the item's own branch. The item's deliverable reaches the trunk in one landing. A document that a design answer changed, or that carries a question for the owner, reaches it earlier, by an early landing ([early design landing](./tillr-early-design-landing.md)). |
| **R12** | Nothing depends on a git trace record. The shell-command record stays. |

---

## 2. The words

Each term is used throughout with exactly this meaning. Terms marked *(coined here)* are new in this document.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Item graph** | The one directed, cycle-free graph an item has for its whole life. It holds every act taken on the item. | Not one graph per attempt. This design does not use the word "attempt". |
| **Node** | One act: one invocation of a harness, one command, one landing attempt, or one question put to the owner. It has a definition, a start and an ending. | Not a stage of a template. A template is expanded into nodes and then is gone. |
| **In fog** | The state of a node that has not started. "In fog" and "not started" are the same thing; [item graphs](../reference/tillr-item-graphs.md#the-words) already uses both. | Not "pending in a queue": a node in fog may still be changed or removed. |
| **Fixed** | The state of a node from its start. The part of its definition listed in [Section 3.2](#32-what-is-fixed-and-when) can never change again. | Not finished. A fixed node may still be running. |
| **Done** | The state of a node that has an ending. Nothing about it changes again, and it never runs again. | Not "succeeded". A refused gate run is done. |
| **Claim** *(coined here)* | The single store transaction that starts a node: it moves the node from in fog to fixed and records who runs it. | Not a lease. A lease is liveness bookkeeping and can lapse; a claim cannot be undone. |
| **Ending** *(coined here)* | The record a node is done with: a cause from a closed list for its kind, the evidence, and where the cause requires it, the next actor. | Not an exit code and not a line read from a log. |
| **Objection** | The ending by which an actor says it should not continue and names who must act next: the design seat, the owner, another item, or the tooling. It replaces "blocked". | Not a failure. Nothing is counted against the objector. |
| **Asset** | Something a node leaves that a later node may use: a session, a commit, an output file, a transcript. | Not the node. Reusing a session does not reopen the node that made it. |
| **Item branch** | The commits the item's nodes have made, on top of the trunk commit last taken in. The store pins its head, so the branch survives the collection of the item's worktree. The owner's word is "the branch". | Not the item's worktree. The worktree is a checkout of the branch that the item acquires and that can be deleted and restored. |
| **Event** | Something a participant did or decided that the rule table has a row for: a node ended, the owner answered, a backend closed, a proof ended. | Not an exception. |
| **Exception** | The machinery failing to carry a node to an ending: a killed process, a host restart, a stopped loop, a dropped connection, a stall. It is logged and the same node resumes. | Never a node, never counted, never seen by the rule table. |
| **Premise** *(coined here)* | A part of the graph or a fact that a claim or a rule recorded having read. A premise can never change afterward. | Not everything a program happened to load. Only what was recorded as read is protected, and reading without recording is refused. |
| **Fact** | A typed statement about the world outside the item graph that the policy function is permitted to read, such as "backend X is closed". The list is closed, in [Section 5.2](#52-permitted-facts). | Never a hash or "something changed". |
| **Transformation** | A list of changes to the fog: add a node, remove one, replace one, add or remove an edge into one. | Never a change to a fixed or done node. |
| **Policy function** *(coined here)* | The pure function from an item graph and the facts to a transformation and a set of waits. It holds every routing rule. | Not the scheduler, and not a process that runs anything. |
| **Wait** *(coined here)* | The policy function's statement that it deliberately adds nothing after some ending yet, with the reason and the mover. It is derived on every evaluation and never stored. | Not a hold. Nothing clears it; it stops being produced when its fact changes. |
| **Mover** | The actor or fact a wait names: a node, another item, a backend's reopening, the owner by a named question. | Never "someone". A wait with no mover is a defect in the rule table. |
| **Seat** | The name a node uses for the kind of worker it needs. The repository's backend policy maps each seat to backends and models. | Not a model. No node, template or rule names a model. |
| **Take-in** *(coined here)* | The act of bringing the latest trunk under the item branch before a node that needs the worktree starts. | Not a re-run. It happens only when a node is about to start anyway. |
| **Proof** | One run of the full suite on one trunk commit. The gate reference calls its checks the heavy tier. | Not the gate. The gate judges a candidate before it lands. |
| **Mechanic** | The owner's word for the high-priority item filed to make a red trunk green. The code calls it a trunk fixer. | Not a revert. A revert is a landing with no model in it. |
| **Observed node** and **dispatched child** *(coined here)* | A sub-agent that tillr recorded but did not start, and one that tillr started. Both are nodes inside their parent. | An observed node is never the producer of a checked input. |
| **Identical repeat** *(coined here)* | An ending whose cause and evidence key equal those of an earlier ending in the same chain. Defined in [Section 7](#7-what-stops-repetition). | Not "the second failure". Two different failures are not a repeat. |
| **Cut** and **early landing** | A cut is a command node that builds a documents-only candidate on the trunk tip; an early landing is the landing of that candidate before the item's deliverable. Both are defined in [early design landing](./tillr-early-design-landing.md#2-the-words). | A cut is not a rebase: it writes nothing to the item branch. |
| **Landing call** | The tool call by which a worker ends its run and offers its commit; a refusal comes back as that call's result. Defined in [the landing call](../reference/tillr-landing-call.md#1-the-words). | Not a node. It is the stated ending of a work node. |

---

## 3. The model

### 3.1 Node kinds

Every kind is one of three executions: an agent (a harness invocation), a command (a tracked program with no model), or a person. The lander, the gate and the full suite stay separate programs; a node is the record and the scheduling of one run of them.

| Kind | Execution | What it does | Endings (the closed cause list) |
| :--- | :--- | :--- | :--- |
| **work** | agent | Builds or designs the deliverable on the item branch | `submitted`, `objection`, `backend-closed`, `missing-output`, `refused-by-check` |
| **rewrite** | agent, cheap seat, small context | Proposes wording that follows the writing guide without changing meaning or criteria ids; the worker may not edit the item comment | as work |
| **triage** | agent, design seat | Writes the block for an item that arrived with none | as work |
| **design answer** | agent, design seat | Answers an objection, or diagnoses an identical repeat, by amending the design on the item branch | `answered` (names the actor to resume), `objection`, and the three machinery causes of work |
| **judge** | agent, read-only | Evaluates a candidate it did not write | `pass`, `fail` with findings, and the machinery causes |
| **command** | command | Runs one tracked command from the registry | `pass`, `fail` |
| **join** | command | Three-way merges the committed trees of finished parallel writing nodes onto their shared item-branch frontier ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join)) | `joined` with the new head, `conflict` with the base commit, sibling node heads and conflicting paths |
| **take-in** | command | Brings the latest trunk under the item branch | `clean` with the new head, `conflict` with paths |
| **cut** | command | Builds a candidate on the trunk tip that holds only documents: an item's changed documents. It writes nothing to the item branch ([early design landing](./tillr-early-design-landing.md#3-the-operation)) | `cut` with the candidate and its paths, `empty`, `conflict` with paths |
| **gate run** | command | Runs the gate on the candidate as taken in | `pass`, `refused` with the failing checks |
| **land attempt** | command | Asks the lander to put the candidate, a cut, or a revert, on the trunk | `landed` with the trunk commit, `conflict` with paths |
| **owner question** | person | Carries one question that names the owner, from asked to answered. It needs no worktree and no process | `answered` |
| **resume** | agent | Continues an earlier node's session with one new message | the endings of the kind it continues |
| **fork** | agent | Starts from a copy of an earlier node's session, leaving the original untouched | the endings of the kind it continues |
| **backend move** | agent | Continues the work from the item branch and the earlier transcript on another backend, because the session cannot move | the endings of the kind it continues |
| **hoisted child** | agent | A sub-agent of a running node, observed or dispatched ([Section 9](#9-subagent-hoisting)) | `returned`, and for a dispatched child the endings of work |

Two kinds live in the queue's graph and not in an item's: **proof** and **queue plan** ([Section 8](#8-the-queue-level), [`D-GP21`](#D-GP21), designer's engineering decision; the owner may overturn it). The store also accepts a revert **land attempt** there, which no rule adds ([`D-GP27`](#D-GP27)):

| Queue-graph kind | Execution | What it does | Endings (the closed cause list) |
| :--- | :--- | :--- | :--- |
| **proof** | command | Runs full-suite checks on one trunk commit (`full` mode across all heavy checks; the stored `bisect` mode is retired by [`D-GP26`](#D-GP26)) | `green` (with commit and checked ids), `red` (with commit, failing check ids and their outputs). `no-verdict` is a resumable exception, never an ending ([Section 8.2](#82-proof-and-a-red-trunk)) |
| **queue plan** | agent, planning seat | Reads the whole queue and proposes inter-item edges and rank changes ([Section 8.1](#81-the-queue-planner)) | `proposed` with proposal data, `objection`, and the three machinery causes of work |
| **land attempt** *(revert; stored shape only)* | command | Not scheduled by any rule ([Section 8.2](#82-proof-and-a-red-trunk)) | `landed` with the revert commit, `conflict` with paths, `refused` with the failed safety precondition |

A **mechanic** is not a queue-graph node kind: it is an ordinary item with an ordinary item graph placed in the queue at remedy rank ([Section 8.2](#82-proof-and-a-red-trunk)).

A kind not in these tables is refused when a template, a rule table, or a queue-graph transformation is loaded. A new kind is a change to this design.

### 3.2 What is fixed and when

| Moment | What becomes unchangeable |
| :--- | :--- |
| **The claim** | The kind; the inputs, each by producer node, output name and content hash; the assets consumed (the session resumed or forked, the item-branch head started from, the trunk commit taken in); the seat, backend, model and effort the scheduler chose; the brief; the write scope; the rule that created the node and the facts that rule read |
| **The ending** | The cause, evidence and next actor; every declared output by content hash; the assets produced (session, head, transcript location); the spend |
| **Never fixed while running** | Liveness bookkeeping: the lease, the process segments, the exceptions logged against the node, progress notes, and the list of hoisted children, which only grows |

"Enough of it" is therefore everything another party could have acted on. A running node's bookkeeping changes freely because nothing may be predicated on it: the store offers no way to record it as a premise.

**Execution data belongs to the node, once for its life ([`R-GP1`](#R-GP1), confirming [`D-VO3`](./tillr-vocabulary.md#D-VO3)).** What the stored tables `runs` and `node_runs` (written by [`tools/tillr-run/`](../../tools/tillr-run/) and [`tools/tillr-drain/`](../../tools/tillr-drain/)) call a run is not a peer entity standing beside the graph: it is the node's own execution record (process segments, lease, log, declared outputs, ending and spend). Crash recovery adds a process segment on that same node under the same identity. From the graph, a node that was interrupted five times and one that never was look the same; the difference is in the node's segments and exception log.

### 3.3 Endings

Every node ends with an explicit cause. The rules that apply to all kinds:

1. **An ending is written, never inferred.** An agent node states its ending in a structured record the adapter reads. That record is written by the tool the worker calls to end: `land` for `submitted`, `obstacle` for an objection ([the landing call](../reference/tillr-landing-call.md)). Where the adapter's ending capability (what it declares about how its harness can end a run) is `footer`, the adapter writes the record from the report's footer. No result is read from the tail of a log.
2. **A process that ends by itself and states nothing has ended `missing-output`.** That is an event: the worker stopped without saying why. It returns to the same session with a message naming what is missing.
3. **A process that was stopped has no ending.** That is an exception. The node resumes. This holds equally for a queue-graph `proof` node: a stalled, killed, or interrupted proof (`no-verdict`) records an exception note and resumes from its remembered check results, never an ending ([Section 8.2](#82-proof-and-a-red-trunk)).
4. **tillr's own checks at the end of a node can refuse it.** A dirty worktree or a missing commit is answered inside the `land` call and ends nothing. A write to protected state, or a missing or malformed declared output, ends the node `refused-by-check` with the check's output; so do the first two on an adapter with no tool. It returns to the same session.
5. **An objection names its next actor.** One of: the design seat; the owner, with the anchor of the open question it wrote; another item, by id; the tooling, with evidence of the defect; a stronger seat, with what the worker tried and what it lacks. An objection that names none of these, or names the owner without a question, is `missing-output`. A worker's objections are the obstacle kinds of [`D-JL11`](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11). Its owner question reaches the owner through the design seat, which writes the question; the worker does not decide it.
6. **`backend-closed` is stated by the adapter** when the harness reports that the backend refuses work, with the reopening time when the backend gives one. It is never guessed from an exit code.

### 3.4 Assets and their reuse

- **A session** is reused by a resume (the same session continues, on the backend that holds it), a fork (a copy continues, and the original may be resumed or forked again), or not at all. A backend move reuses the transcript as a file to read, not as a session.
- **A commit** is reused by starting from it. A sequential writing node starts from the item-branch head the previous writer left, after a take-in; concurrent writing nodes placed in parallel by the item's plan start from their shared item-branch frontier commit in isolated per-node checkouts and reconverge at a `join` node ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join)).
- **An output** is reused by an edge that names its producer and its name, as [item graphs](../reference/tillr-item-graphs.md#why-its-this-way) rules in `D-IG6`.
- **How a message is delivered to a resumed session** is an adapter capability: as the result of the suspended call where the harness supports it, otherwise as the session's next message. The model needs only that a session can be continued with one message.
- **A session that cannot be resumed** (its transcript is gone, or its backend is not in the policy) is a fact with a stated reason. The rule table turns a resume in fog into a backend move ([Section 5.3](#53-the-starting-rule-table), row 18).

### 3.5 Edges

| Edge | Meaning | The source must be |
| :--- | :--- | :--- |
| `after` | The target may not start until the source is done | done |
| `input` | As `after`, and the target reads the named output of the source | done |
| `resumes` | The target continues the source's session | done |
| `forks` | The target starts from a copy of the source's session | done, or running for an observed fork |
| `within` | The target is a hoisted child of the source and ends before it | running |

A `within` edge is the one edge whose source is still running. It keeps the graph cycle-free because it depends on the parent's start, which is already fixed, and the child's result reaches the parent as a recorded delivery on the parent node, not as an edge.

Edges carry no general conditions. The rule table decides which node follows an ending. Template `when_outcome` is shorthand for removing a route that can no longer be taken.

Seeding copies `WorkflowEdge.WhenOutcome` to the corresponding `graphstore.Edge.WhenOutcome` (`string`, JSON `when_outcome,omitempty`) on a template `after` or `input` edge. If the template produces both edge types for the same dependency, both carry the same value. Omission or `""` means unconditional; the only other values are `"pass"`, `"fail"`, and `"skip"`. Non-template edges leave the field empty. The field is part of the edge in `gs_items.graph` and `gs_revisions.graph`, so reopening or replaying the graph does not need the template. Older snapshots that lack it read as unconditional. An edge into a fixed or done node cannot be altered to change its shorthand.

For a done predecessor, read its stated ending through this table. Each cell lists ending causes; a dash means the kind has no cause for that outcome. `skip` means the node ended without a positive or negative result for this shorthand. It is not an ending cause and does not suppress ordinary routing for the stated cause.

| Predecessor kind | `pass` | `fail` | `skip` |
| :--- | :--- | :--- | :--- |
| `work`, `rewrite`, `triage` | `submitted` | - | `objection`, `backend-closed`, `missing-output`, `refused-by-check` |
| `design-answer` | `answered` | - | `objection`, `backend-closed`, `missing-output`, `refused-by-check` |
| `judge` | `pass` | `fail` | `backend-closed`, `missing-output`, `refused-by-check` |
| `command` | `pass` | `fail` | - |
| `join` | `joined` | `conflict` | - |
| `take-in` | `clean` | `conflict` | - |
| `cut` | `cut` | `conflict` | `empty` |
| `gate-run` | `pass` | `refused` | - |
| `land-attempt` | `landed` | `conflict` | - |
| `owner-question` | `answered` | - | - |
| `hoisted-child` | `submitted` (dispatched only) | - | `returned`; also `objection`, `backend-closed`, `missing-output`, `refused-by-check` when dispatched |
| `resume`, `fork`, `backend-move` | Use the continued kind | Use the continued kind | Use the continued kind |

For a continuation, follow the same source chain as ending validation (with the same `work` fallback). The table applies only to item graphs: queue nodes cannot be template predecessors. An unknown kind/cause pair is invalid, not `skip`. Fog, running nodes, and exceptions have no outcome to compare. A later retry is a separate node; it cannot change the stated outcome of the original.

Before selecting ready work, policy removes a fog target if a required nonempty `when_outcome` differs from its done predecessor's outcome. A matching or unconditional edge retains its ordinary dependency semantics. Repeat removal for fog followers with at least one `after` or `input` predecessor when all of those predecessors have been removed. Apply the removals and their incident fog edges together through the store's checks; fixed nodes and recorded premises stay untouched. A removed fog node does not acquire a `skip` ending.

### 3.6 Events and exceptions

The line between the two decides what the graph shows and what the log shows.

| | Event | Exception |
| :--- | :--- | :--- |
| What happened | A participant acted or decided | The machinery failed to carry a node to an ending |
| Examples | The gate refused; the worker objected; the lander reported a conflict; a backend closed; the owner answered | The process was killed; the host restarted; the loop was stopped; a check stalled; a lease was lost |
| What follows | A rule table row adds nodes | The same node resumes. A command node is run again from its remembered partial results |
| Where it is recorded | As an ending in the graph | As an exception record against the node, with what was running and what was observed |
| Counted | No | No |

A stall detector is liveness, not a time limit: it may stop a process that makes no progress, and what follows is a resume. It never produces an ending.

### 3.7 The item branch and the latest trunk

**Every node that needs the worktree starts on the latest trunk (R8).** Before a work, rewrite, triage, design answer, judge or gate node is claimed, if the trunk has moved since the item branch last took it in, a take-in node runs first.

- **Clean.** The item branch now sits on the trunk tip, and the node starts. The trunk commit taken in is part of the node's claim.
- **Conflict.** The take-in ends `conflict` with the paths. Nothing is forced. The rule table resumes the session that last wrote those paths, on the latest trunk, with the conflict (row 11, which says [how that session is found](#row-11-writer)). That session resolves it, or objects: `redesign` to the design seat when the trunk has moved so far that the design no longer fits, or an objection naming the item it collides with.
- **The take-in merges.** It adds a merge commit to the item branch and rewrites nothing, so every head a done node recorded stays an ancestor of the branch. The landed result is one squashed commit.

**A new item starts from the last proved commit** ([gate reference `D-GR24`](../reference/gate.md#why-its-this-way), owner ruling, 2026-11-21). The first node of a new item starts on the last proved trunk commit (the green pointer, `refs/tillr/green`), and it does not start until that commit contains the landing of every blocker; a trunk fixer's first node starts on the tip. The ruling covers starting an item. What a later node of a started item takes in is the designer's `D-GP8`: the latest trunk, as this section states. The drain applies the start rule through the gate policy's `lane_base` setting; the take-in node is not built.

**A check the trunk no longer has is not the candidate's defect** (the designer's [`D-GP18`](#D-GP18), from a filed request; the owner may overturn it). On 2026-11-24 a repository worked on the pack's programs dispatched its first run 30 seconds after the loop started. The last proved commit still held tillr's source; the trunk tip was two commits ahead, unproved, and had removed that source and the `pack-sync` check with it. The candidate was built on the proved commit, gated with that tree's checks, and refused on `pack-sync`.

- **The start worked as ruled.** `D-GR24` puts a new item on the last proved commit and holds it only for a blocker's landing, and this item had no blocker. An unproved tip is not a reason to wait (R10).
- **The check set worked as built.** The gate judges a candidate with the declarations in the candidate's own tree ([the landing gate](../reference/gate.md#the-landing-gate)), and it runs once, without requiring the candidate to be on the tip ([landing principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once)). The owner's words in `D-GR24` are about where an item starts and say nothing about which tree's checks judge it.
- **The refusal was wrong.** It listed `pack-sync` as a failing check and nothing else, so it read as a fault in the change. The drain asks the tip about a failing check only after the check is red on the base (`trunkAlreadyRed` in [`trunk.go`](../../tools/tillr-drain/drain/trunk.go)), and a check the tip does not declare cannot be judged there (`revisionCheck` in [`tillr-loop`](../../tools/tillr-loop/loop/loop.go) answers "could not judge"), so neither path reported that the check was gone.

What the loop does instead: when a gate run ends `refused`, each failing check is looked up in the declaration directory of the trunk tip, read from the tip commit without a checkout. For a failing check the tip does not declare:

- **The refusal leads with the cause.** Before the list of failing checks it says, with the values filled in: "Check `pack-sync` failed on this candidate's tree, but the trunk tip `<tip>` no longer declares it. This run started from `<base>`, the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change." The check's output stays attached below as evidence.
- **The lane is taken onto the tip**, the way it is for a failure the trunk has repaired since the base (`moveLaneOntoTip`, `repairedAtTipDetail`), and the refusal ends by saying so: "The loop rebased this lane's commits onto `<tip>`, so the lane's base is now `<tip>`. Continue on the latest trunk." When the rebase conflicts the lane stays on its base and the refusal says that instead. The take-in node replaces this move when it is built.
- **No fixer is filed and nothing is held.** The trunk is not red, and the refusal returns to its producer uncounted (R4, row 9).
- **Other failing checks stay the candidate's.** When some failing checks are still declared at the tip, the refusal names the two groups apart: those the trunk no longer has, and those "still declared at the trunk tip and this change's to fix".
- **Doubt keeps the ordinary refusal.** A tip equal to the base, a declaration directory that cannot be read at the tip, or a failing id that cannot be matched to a declaration changes nothing: the check is treated as still declared.

**The first build slice** is one behavior: a gate refusal whose failing checks are all undeclared at the trunk tip returns to its worker with the lane rebased onto the tip and a refusal that opens with the sentence above, and files no fixer. Its test sits beside `TestAGateFailureRedOnlyOnAnOldBaseFilesNoFixer` in [`tools/tillr-drain/drain`](../../tools/tillr-drain/drain/). The mixed case, where some failing checks are still declared at the tip, is the second slice.

A running node is never interrupted because the trunk moved. The take-in happens only when a node is about to start, so it is not a trigger (R2).

**Definition edits live on the item branch (R11).** A rewrite, a triage or a design answer that edits the item's block or its design document commits that edit on the item branch. The worker resumes from that commit. The edit reaches the trunk in the item's landing, or earlier when its document goes ahead in an early landing ([early design landing](./tillr-early-design-landing.md)). A cut and its gate run are not preceded by a take-in: the cut is made on the trunk tip.

| Consequence | How it is settled |
| :--- | :--- |
| **Which definition is in force** | The one on the item branch. When a node that may edit the definition ends, its ending carries the block as revised, and the store records it against the item with the node's id. Later briefs, the judge, the gate and the verdicts use the latest revision in the graph. Sync still reads the trunk's documents for intake, and the store keeps both: "on the trunk" and "in force on the item branch, revised by node N" |
| **Who may change what** | A design answer may revise decisions in prose, not alter an item declaration. The common deny-list refuses an edit or a removal of an item comment from every worker, including a rewrite or triage. It refuses an addition except in the two turns whose outcome is a new declaration: a saved idea's turn, and a triage that declares the item it triages (the designer's [`D-VO13`](./tillr-vocabulary.md#D-VO13), which the owner may overturn) |
| **A trunk edit to the same block** | Arrives at the next take-in as an ordinary three-way merge. It re-runs nothing by itself (R2). If both sides changed the same lines the take-in ends `conflict`, and the design seat's session that wrote the block resolves it |
| **Shared files** | Most blocks share one roadmap file, and design documents are shared. Concurrent items' edits meet at the take-in before the gate and again in the lander's three-way merge. Disjoint blocks merge cleanly |
| **A real conflict in a design document** | Two items changed the same ruling. It goes to the design session that wrote it, which reconciles the two, or objects naming the other item. That objection is evidence that the queue-level pass should have ordered them, and it triggers that pass ([Section 8.1](#81-the-queue-planner)) |
| **A provisional design** | If the item is abandoned its branch never lands. Documents that went ahead in an early landing are on the trunk; what becomes of them waits on a design of how an item is given up ([early design landing](./tillr-early-design-landing.md#7-an-item-that-is-given-up)) |
| **A lasting ruling** | Goes in the design document's ledger, outside the item's block, on the same branch. Retiring the block at landing would otherwise delete it |
| **Another item that depends on the decision** | Reads it on the trunk once the design answer's documents land. An item that depends on the work, and not only on the decision, gets an inter-item edge until this item lands; the design answer's ending may name those items, and the queue level adds the edges. No item reads another item's unlanded branch |
| **A question for the owner** | Must be visible while the branch is unlanded. The question lands on the trunk together with the design text that changed and that the question is about, so the owner reads both in Vantage ([OQ-GP6](#OQ-GP6)). A cut of those documents is gated and landed ahead of the item, and the branch takes it in ([early design landing](./tillr-early-design-landing.md#3-the-operation)) |

### 3.8 Concurrent writers, checkouts and the join

**Why parallel writers are up to the item's plan ([`R-GP1`](#R-GP1), overturning [`OQ-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)).** The built workflows (`claimParallelWithShut` in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go)) let read-only nodes share one checkout and run an item's writing nodes strictly one at a time. The model drops that blanket serialization: when an item's planner coordinates independent pieces (or, once Step 13 of [Section 13](#13-migration-order) lands, a parent node dispatches parallel child writers), the item's graph decides whether those writers are ordered with `after` edges or run concurrently. How concurrent writers get checkouts, declare piece dependencies, derive `just pack-sync` companions, join the item branch, and handle conflicts - both in the target whole-life graph and in pre-migration Slice 5 - is the designer's <a id="D-GP16"></a>[`D-GP16`](#decision-ledger), <a id="D-GP17"></a>[`D-GP17`](#decision-ledger), [`D-GP19`](#D-GP19) and [`D-GP20`](#D-GP20) below (not the owner's ruling, and the owner may overturn any of them):

- **Per-writer checkouts and disjoint node refs (`D-GP16`, amended by `D-GP19`).** Every item still owns **one item branch** pinned in the store at `refs/tillr/items/<item-id>` (`ItemPinRef` in `run_pin.go`, fallback `refs/tillr/items-long/<sha256>`; `D-IG2`, [`OQ-IG1`](../reference/tillr-item-graphs.md#why-its-this-way): one item, one deliverable, one squashed trunk commit) and **one primary item worktree** (`<lane-root>/<item-id>/worktree` on branch `tillr/<scope>/<item-id>` via `LaneBranch`, with `<lane-root>/<item-id>/scratch`). A writing node with no concurrent sibling writer in the graph runs directly in the primary item worktree on the item branch. When two or more writing nodes in the graph have no ordering edge between them (parallel `piece` stages proposed by `plan` in Slice 5, plus parallel dispatched `hoisted child` writers once Step 13 is built), claiming each node stages **its own isolated Git worktree** at `<lane-root>/<item-id>/nodes/<node-key>/worktree` (with node-scoped run scratch at `<lane-root>/<item-id>/nodes/<node-key>/scratch/<run-id>` and metadata beside it) on branch `tillr/<scope>-nodes/<item-key>/<node-key>` (`NodeLaneBranch`), cut at the shared item-branch frontier commit `<base>` left by their predecessors (after a single `take-in` if the trunk moved). `<node-key>` (`NodeKey(nodeID)`) is a single ref and path component formed by sanitizing `nodeID` (`[a-z0-9_-]`, collapsing `/` and other characters to `-`) and suffixing `-<sha256(nodeID)[:8]>` within `MaxRefComponent` bytes, and each concurrent writer commits to its own pinned node ref under the **disjoint sibling ref namespace `refs/tillr/item-nodes/<item-id>/<node-key>`** (`NodePinRef`, fallback `refs/tillr/item-nodes-long/<sha256(itemID + "\x00" + nodeID)>` when `itemID` fails `safeRefComponent`) - never under `refs/tillr/items/<item-id>` or `refs/heads/tillr/<scope>/<item-id>`, where Git's directory/file ref rule forbids child refs, and never splitting expanded stage IDs like `work/piece-a` on `/`. `LanderRef` and `loopPlaces` in `boundary.go` excuse `NodePinRef` prefixes, `NodeLaneBranch` refs and `<lane-root>/<item-id>/nodes/<node-key>/worktree` checkouts; `sweepRefs` retains `NodePinRef` prefixes alongside `ItemPinPrefix`; `collectIdleWorktrees` never collects an in-use or interrupted node checkout; and `worktreebudget.MeasureLaneRoot` walks active `<lane-root>/<item-id>/nodes/*` checkouts and scratch toward [`D-VO10`](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it). Read-only nodes at the same frontier still share one checkout. If two concurrent writers of one item touch the same fork, the planner either orders them with an `after` edge or stages node-keyed fork checkouts whose commits join before fork export; cross-item fork exclusivity (`fork-held`) is unchanged. Each running writer consumes one slot of the running-agent limit ([`D-VO6`](./tillr-vocabulary.md#35-what-limits-how-many-agents-run-at-once)); when the limit is `1`, ready fan-out writers claim one after another across passes into their per-node checkouts from `<base>` rather than advancing the primary worktree, and still reconverge through the same `join`.
- **Piece ordering in `build-pieces@v1`, `FencePaths` `pack-sync` companions, and `join` synthesis (`D-GP19`, `D-GP20`).** `WorkflowPiece` (`workflow_arguments.go`) carries an optional `after` list (`After *[]string`, `json:"after,omitempty"`). When a piece **omits `after`** (`After == nil`), `repeat: "pieces"` expansion (`workflow_check.go`) preserves backwards-compatible sequential list-order execution: a `"read_only"` piece depends on the most recent preceding `"write"` piece (if any), and a `"write"` piece depends on the preceding `"write"` piece(s) without an outgoing `"write"` edge plus any `"read_only"` pieces since the last `"write"` piece, running serially on the primary item worktree with **no** `join` stage synthesized. When a piece **declares `after` explicitly** (`"after": []` to start at the enclosing stage's entry frontier with no dependency on earlier pieces, or `"after": ["<piece-id>", ...]` to add `WorkflowEdge`s from those sibling piece IDs in the same `pieces` list, validated as distinct in-list IDs with no cycle), the piece participates in explicit DAG ordering; `planned-build@v1`'s `plan` prompt documents optional `after` on `args.pieces`. In `tools/tillr-drain/workflow/workflow.go`, `FencePaths` derives `just pack-sync`'s workflow mirror and `support-revision` companions idempotently (`rg -n 'support-revision|config/tillr/workflows' tools/tillr-drain/workflow/` returns nothing today): naming `tools/tillr/buildstamp/support-revision` derives `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision` before `tillrModule` so `FencePaths(FencePaths(allowed))` never widens into `tools/tillr/`; naming `config/tillr/workflows` (or a path under it) derives `yolo-packs/tillr/files/local/share/tillr/workflows/`, `tools/tillr/buildstamp/support-revision` and `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision`; and naming any `tillrModule` (`tools/tillr*` other than `tillrDocsTest` and `support-revision`) or `yolo-packs/tillr/programs*` also derives `tools/tillr/buildstamp/support-revision` and `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision` - covered by both `TestFencePathsDeriveTheGateCompanions` in `tools/tillr-drain/drain/fence_test.go` and `TestStagingKeepsEachRunsBriefFenceAndBaseSHAAfterTheLaneMovesOn` (`wantFence` and `wantMoved`) in `tools/tillr-drain/drain/observability_test.go`. While the pre-Slice-5 deployed loop built from `refs/tillr/green` executes Slice 5's own `planned-build@v1` graph, every writing piece in `args.pieces` that edits `tools/tillr*`, `config/tillr/workflows/`, or `yolo-packs/tillr/` must explicitly list `"tools/tillr/buildstamp/support-revision"` and `"yolo-packs/tillr/"` in its `write_scope`, whichever piece edits `FencePaths` must list both `"tools/tillr-drain/drain/fence_test.go"` and `"tools/tillr-drain/drain/observability_test.go"` (or `"tools/tillr-drain/drain/"`) in its `write_scope`, and `tools/tillr-drain` pieces must keep `TestArchitecture` in `tools/tillr-drain/architecture_test.go` green (`drainAllowlist` and `checkLoopCeiling`: new non-test domain `.go` files live in `tools/tillr-drain/workflow/` or `tools/tillr-drain/internal/<pkg>/` with a `// tillr-arch` `doc.go`, with only existing `drainAllowlist` files, `*_test.go`, or thin `*_aliases.go` / `*_bridge.go` wrappers in `tools/tillr-drain/drain/`) (`D-GP20`). Whenever an expanded workflow graph (from `repeat: "pieces"` with explicit `after` or from an authored workflow JSON) leaves two or more `"write"` stages unordered in a parallel fan-out without an explicit reconverging `kind: "join"` stage, `expandWorkflow` (and `replaceProposalGraph`) synthesizes a **`kind: "join"` stage** (`access: "write"`, no `seat`, no `command_ref`) wired after every writer in that fan-out and before their downstream dependents and `exit.requires_nodes` (`DecodeWorkflow` and `tools/tillr/watch/lint_workflow.go` likewise accept explicit `kind: "join"` stages with `access: "write"` and no `seat` or `command_ref`).
- **Joining onto the item branch (`D-GP16`, `D-GP19`, `D-GP20`).** Every parallel writer fan-out reconverges at its **`join` stage** (`after` every sibling writer in the fan-out, and `before` downstream `verify`, `judge`, `gate run` or dependent writing nodes; for parallel dispatched child writers in Step 13, before the parent resumes). All started sibling writers run to their own endings before `join` claims - if one writer objects or fails a post-run fence/scope check (`fenceViolationAt` over `<base>..nodeHead` against the deny-list, clean worktree and its own `write_scope`) while a sibling is still running, the running sibling finishes and pins its commit at `NodePinRef` rather than being killed (`R1`, `R5`), and any per-writer failure, refusal or obstacle is settled on that writer before `join` runs. Once every sibling writer in the fan-out has passed, `join` runs in-process in `tillr-drain` as Git plumbing (consuming zero `running_agents` slots, recording `runs` with `backend = "command"` and `node_runs`, and skipped as a non-agent stage in `evaluatorCandidate`'s session/writer list so `verify` judges the agent producer sessions). It folds changed sibling commits (`head != <base>`) onto `<base>` in deterministic stage order via `git merge-tree --write-tree --merge-base=<base> <accumulated-tree> <node-head>` and `git commit-tree -p <base>` using the repository's configured Git identity (never typing an invented author, preserving the first changed sibling's `GIT_AUTHOR_DATE`, and formatting the commit message with the first changed sibling's message plus `- <subject>` bullets for remaining changed siblings to match `Trunk.Squash` and [landing principle 2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch)), filtering `CONFLICT` lines with `boundary.FilterMirrorConflictReports` (`PackMirrorModule` in `internal/boundary/pack_mirror.go`):
  - If zero writers changed files, the item branch stays at `<base>` and `join` ends `joined` (`node_runs.outcome = 'passed'` ahead of Step 2).
  - If one writer changed files, the item branch fast-forwards to that writer's commit (`WriteItemPin` and primary worktree head updated) and `join` ends `joined` (`node_runs.outcome = 'passed'` ahead of Step 2).
  - If two or more writers changed disjoint files or cleanly merging regions (including when `git merge-tree --write-tree` reports conflicts exclusively on generated `PackMirrorModule` paths such as `tools/tillr/buildstamp/support-revision` or `yolo-packs/tillr/files/local/share/tillr/`, which `join` resets to `<base>` via `restorePackMirrorPaths`), `join` runs `boundary.StagePackMirror` on the primary item worktree when `HasPackManifest` holds so `support-revision` and pack mirrors match the combined source tree before `verify` runs, writes the single-parent merged commit onto the item branch, advances `refs/tillr/items/<item-id>`, the item's lane branch and the primary item worktree to it, ends `joined` (`node_runs.outcome = 'passed'` ahead of Step 2), and deletes the per-node writer checkouts, their node scratch and their `NodeLaneBranch` refs immediately (keeping each node's `NodePinRef`, `WriteRunPin`, declared outputs, transcript and execution data).
- **What a conflict at the join does (`D-GP17`, `D-GP19`, `D-GP20`).** When sibling writers make overlapping non-mirror source edits (`len(nonMirror) > 0` after `boundary.FilterMirrorConflictReports`) that `git merge-tree --write-tree` cannot merge cleanly, `join` records `<base>`, every sibling node's id, `NodePinRef` and commit SHA, and the sorted conflicting non-mirror file paths. **Neither writer's commit is discarded, and tillr never guesses or forces a resolution.** Per-node checkouts, node scratch and temporary `NodeLaneBranch` refs are deleted once their commits are pinned on `refs/tillr/item-nodes/<item-id>/<node-key>`. Ahead of Migration Steps 2 and 3, `tillr-drain` records `node_runs.outcome = 'handled-fail'` and splices an intra-item **conflict-reconcile `"agent"` stage** (`id: "<join-id>-reconcile"` or `"-reconcile-<n>"`, `seat: "build"`, `access: "write"`, `write_scope` equal to the union of the fan-out siblings' `write_scope`s or `"inherit"` if any sibling used `"inherit"`, appended in `graph_revisions` + `drain.graph-changed` on the pattern of `insertRepairWorkStage` in `verify_return.go`) immediately after `join` and before `join`'s downstream stages on the primary item worktree starting from `<base>`. Its brief gives `<base>`, each sibling's `node_id`, `NodePinRef`, commit SHA and diff, and the conflicting non-mirror paths (omitting generated pack-mirror conflict markers via `skipPackMirror = true`, matching `conflict.go`) so the worker commits the reconciled tree onto the item branch before `verify` and `gate` proceed - or ends blocked with `OBSTACLE: definition` and `EVIDENCE: plan-wrong: …` (`builderPlanWrong` in `verify_return.go`), which returns to `plan`. Under `D-GP11`, an identical repeated join-conflict key (computed over `<base>`, ordered sibling `(node_id, tree_sha)` pairs and sorted conflicting paths) routes to `design` via a recorded design conflict rather than splicing another reconcile stage - never to the owner unless the design seat writes an explicit owner question (`R3`). Once Migration Steps 2 and 3 land, `'passed'` / `'handled-fail'` and the in-graph splice become stated endings `joined` / `conflict` and rule row 28; parallel `hoisted child` writers (`rg -n 'hoisted' tools/tillr-drain/` returns nothing today) land in Step 13 ([Section 9](#9-subagent-hoisting)) atop the same `NodePinRef`, per-node checkouts and `join`.

---

## 4. The fog-of-war invariant

**Statement.** Once anything has acted on a part of the graph, that part cannot change. Everything else may be transformed in any way that leaves the graph cycle-free and its promises to fixed nodes kept.

Two things make this enforceable: "acted on" is defined by recorded premises, and every change to a graph goes through one writer that checks them.

### 4.1 Premises

Something has **read** a part of the graph when, and only when, it recorded that part as a premise. There are three recorders:

1. **A claim** records the node's own definition, every producer output it reads, every asset it consumes, and the rule and facts that created it.
2. **A rule application** records the endings it answered and the facts it read. A node added by a rule carries those as its premises from birth, so the graph says why each node exists.
3. **A queue-level edge** records the item facts it was predicated on ([Section 8.1](#81-the-queue-planner)).

Reading the graph to draw it, or to compute a plan nobody applies, records nothing and protects nothing. That is the affordance the impure world needs: a view can read anything, and only an act pins what it read.

### 4.2 What a transformation may touch

| Operation | Allowed when |
| :--- | :--- |
| Add a node | Always. It is born in fog. This includes adding nodes after a graph whose every node is done, where the definition permits leaving a finished state |
| Remove a node | It is in fog, and no fixed node names it as a premise |
| Replace a node's definition | It is in fog, and every output promised to another node is still promised |
| Add an edge | Its target is in fog. A `within` edge is added only with its child |
| Remove an edge | Its target is in fog |

A replaced or removed definition is kept in the append-only revision record the built graph code already has. The graph is not append-only; its history is.

### 4.3 What the store refuses

Each refusal is a check in the one transaction that applies a transformation or a claim. A refused transformation is recorded with its reason and changes nothing.

1. Any change to a field that [Section 3.2](#32-what-is-fixed-and-when) lists as fixed, on a fixed or done node.
2. An edge whose target is fixed or done: a new dependency for something already launched.
3. Removing or changing anything a fixed node holds as a premise.
4. A cycle.
5. A transformation computed against an older revision of the item's graph than the one stored. The caller recomputes; the function is cheap.
6. A node in fog whose input names an output no node produces.
7. A claim on a node that is not in fog, or whose `after` sources are not all done. This is what makes a claim happen exactly once.
8. A second ending for a node, or an ending whose cause is not in its kind's list.
9. Write access for a child of a read-only node. A writer needs no predicted path list; see the [shared protections](./tillr-vocabulary.md#51-the-work-and-its-statement).
10. A node whose seat the backend policy does not declare, or a template or command that is not tracked.

### 4.4 How it is tested

- **A table of refused transformations**, one case per row above, each asserting the refusal reason and an unchanged graph.
- **A property over generated graphs:** apply any sequence of accepted transformations and claims, and assert that the fixed fields of every fixed node, and every recorded premise, read back byte for byte.
- **A race:** two writers apply different transformations computed from the same revision; exactly one is accepted and the other is refused by row 5.
- **A kill:** the writer is killed inside the transaction; on reopening, the graph is at the old revision or the new one, never between, and the event that announces the change exists if and only if the change does.

### 4.5 Relation to the item-graph rulings

- **`D-IG3` is kept and widened.** "A node is fixed when its run is recorded" is the claim. "No node rewrites itself" stands. What widens is who may transform the fog: the policy function, not only a planning node's proposal.
- **`D-IG5` is kept.** What may be inserted is still a tracked template, a tracked command or a kind from [Section 3.1](#31-node-kinds). No model writes wiring. A running node asks for a change in its ending, as data, and the policy function decides.
- **`D-IG9` is amended.** Its refusals of cycles, a language on an edge, timers, undo steps, in-process nodes and self-rewriting stand. Its refusals of a landing inside the graph and of a child session as a node are withdrawn. Its "bounded repair written out as nodes" is withdrawn: an unrolled repair is a count spelled as a template.

---

## 5. The policy function

### 5.1 Signature and properties

```text
policy(item graph, facts) -> (transformation, waits)
```

- **Pure.** No clock, no store handle, no file, no process. The same inputs give the same output.
- **Total.** Every ending in the graph is either answered by a node, answered by a wait that names a mover, or final (the graph is complete). An ending in none of the three states is a defect in the table, reported against the table and not held against the item.
- **Idempotent.** Each node a rule adds records the ending it answers. An answered ending matches no rule, so evaluating again after applying the result returns nothing.
- **Local.** It reads one item's graph. What crosses items arrives as facts.
- **Cheap.** It is a table lookup per unanswered ending. It is evaluated after every event that concerns the item, and may be evaluated at any other time without effect.

**One caller applies it.** The loop evaluates the function and hands the transformation to the store's writer. The planning face and the views evaluate it to show what would happen and apply nothing.

**A fault in evaluation** is an exception against that one item. The item shows it with the tooling as mover, and every other item proceeds (R6).

### 5.2 Permitted facts

A fact is a typed statement with a known meaning. A rule may consume a fact only for that meaning.

| Fact | Meaning | Who writes it |
| :--- | :--- | :--- |
| Backend open or closed | A backend refuses work, until a stated time where it gives one | The adapter's stated ending; the quota probe |
| Session available or not | The session a named node ran can or cannot be resumed, with the reason | The scheduler, when a resume of that session cannot be claimed; the next evaluation applies [row 18](#rows-16-18) |
| Question answered | The owner answered the question with a given id in a given document, with the answer's text and the trunk commit that holds it | The question index, reading the committed trunk. Written once for each question |
| Item landed | Another item's deliverable is on the trunk | That item's land attempt |
| Trunk state per check | Proven green at a commit; red on a named check, attributed to a landing or not; the inputs of that check | Proof nodes ([Section 8.2](#82-proof-and-a-red-trunk)) |
| Queue edges | This item's fog waits on another item's landing | The queue level |
| Intake findings | The block has prose findings; no document declares the item | Sync |
| Owner release | The owner named this item to land despite a named red check | The owner, by a command |
| Conflict writers | For a take-in or land attempt that ended `conflict`, the item's done nodes that committed a change to any of the conflicting paths ([`D-GP29`](#D-GP29); not built) | The caller that records the conflict, from the item branch's own commits |

Not on the list, and refused if a rule names them: the clock; any content hash; the trunk tip as a trigger; the number of earlier runs; the policy file's own contents. The trunk tip is read by the take-in and the lander when they run. It is not an input that makes the function produce something new.

An edit to an item's description is not a fact any rule reads. Later nodes read the new text; running nodes keep the brief they were claimed with (R2).

### 5.3 The starting rule table

This is the rule table for this repository's landing definition. "Producer" means the session of the node that last wrote the thing in question. Every resume is uncounted.

| # | When the graph holds | The function adds |
| :--- | :--- | :--- |
| 1 | No nodes; the item has a block with no prose finding | The nodes of the item's template, in fog |
| 2 | No nodes; the block has prose findings | A rewrite node, then the template after it |
| 3 | No nodes; no document declares the item | A triage node, then the template after it |
| 4 | A sequential work, rewrite, triage or resume node ended `submitted` (parallel writers feed a `join` node instead; row 28) | A judge node when the item asks for one, otherwise a gate run; a take-in first when the trunk moved |
| 5 | Any node ended `refused-by-check` | A resume of its session with the check's output |
| 6 | An agent node ended `missing-output` | A resume of its session saying what is missing. Where the harness has a boundary hook, the worker is told inside the running node and no ending is recorded; the row applies only when the process exits anyway |
| 7 | A judge ended `fail`; or `pass` | A resume of the producer with the findings, delivered as the answer to the producer's open landing call; or a gate run |
| 8 | A gate run ended `pass` | A land attempt, unless the trunk facts make it wait ([Section 8.2](#82-proof-and-a-red-trunk)) |
| 9 | A gate run ended `refused` | A resume of the producer with the gate's output (R4), delivered as the answer to the producer's open landing call |
| 10 | A land attempt for the item's deliverable ended `landed` | Nothing. The graph is complete. The producer's landing call stays open until the proof covers the landing, then closes; when the item's worktree is released is [the landing call's ruling](../reference/tillr-landing-call.md#OQ-LC1) |
| 11 | A land attempt or a take-in ended `conflict` | A resume, on the latest trunk, of the session that last wrote the conflicting paths, with the paths, delivered as the answer to the producer's open landing call |
| 12 | A node ended with an objection naming the design seat | A design answer that starts at the objector's head and forks the document's designer session; when it ends `answered`, a resume of the objector from the design's commit, which does not wait for row 27 |
| 13 | A node ended with an objection naming the owner, with its question | A cut of the question's documents, its gate run and its land attempt, then an owner question node after the landing, or directly when the cut ends `empty`. When the owner question ends `answered`, a resume of the objector with the answer |
| 14 | A node ended with an objection naming another item | A queue edge request; the objector resumes after that item lands and a take-in |
| 15 | A node ended with an objection naming the tooling | A defect item filed through intake, a queue edge to it, and a resume after it lands |
| 16 | A node ended `backend-closed` | A backend move of that node when its seat has an open backend; with none open, a wait naming the backend that closed and its reopening ([how it is found](#rows-16-18)) |
| 17 | A resume in fog, ready to claim, whose session is on a closed backend | A wait naming that backend and its reopening, since the session lives there |
| 18 | A resume in fog whose session is not available, whether or not its backend is closed | It is replaced by a backend move that reads the transcript where one exists |
| 19 | The ending just recorded is an identical repeat | A design answer as diagnosis, in place of the resume the row above would add ([Section 7](#7-what-stops-repetition)) |
| 20 | An ending carries a request to replace a later node in fog | The replacement, when the requesting node's template allows it; otherwise the refusal is recorded and the graph is unchanged |
| 21 | A running node asks for a child the harness routes to tillr | A dispatched child within it |
| 22 | A landing of the item, its deliverable or an early landing, was then reverted for a named check | A resume of the producer, with the answer `reverted` to its open landing call carrying that check's output; its next gate run includes that check. For an early landing the producer is the session that wrote the documents, and it is told to restore them from the head it recorded |
| 23 | A cut ended `cut` | A gate run on its candidate, with no take-in and no judge (documents-only landings; [the diff-review design](./tillr-diff-review.md#decision-ledger), `D-DR2`). Rows 8, 9 and 11 apply to it; the producer is the session that last wrote the documents |
| 24 | A cut ended `conflict` | As row 11, then a new cut |
| 25 | A cut ended `empty`, or its land attempt ended `landed` | Nothing for the cut. A node that waited on it is ready |
| 26 | A node ended `submitted` while a cut of the item is in fog | The cut and its followers are removed; the item's landing carries the documents |
| 27 | A design answer ended `answered` having changed documents | A cut of those documents. A resume that repairs a refused or conflicting cut is claimed after the item's running writer ends |
| 28 | A `join` ended `joined`; or `conflict` | The downstream `verify`, `judge`, `gate run` or dependent writer in fog becomes ready on the joined item-branch head; or a conflict-reconcile `work` node on the primary item worktree given `<base>`, the sibling commit SHAs on `refs/tillr/item-nodes/<item-id>/<node-key>` and the conflicting paths ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join); ahead of Step 3, `tillr-drain` splices `<join-id>-reconcile` directly via `graph_revisions` per [`D-GP19`](#D-GP19)) |

<a id="row-11-writer"></a>**Which session row 11 resumes** ([`D-GP29`](#D-GP29), designer's decision; the owner may overturn it; not built). The writer is always one of this item's own nodes. "On the latest trunk" says where the resume starts, not whose commit is looked up: the trunk side of a conflict belongs to another item, and the resumed session names that item in an objection when it has to.

- **The fact.** The caller that records the conflict compares, for each done node that may write, the item-branch head the node was claimed on with the head it recorded. The nodes whose changes touch a conflicting path are the conflict writers. The function reads that list and never reads Git.
- **The choice.** Row 11 resumes the conflict writer with the highest claim revision, with ties broken by node id. It can be a work, rewrite, triage, resume, backend move or design answer node. One resume carries every conflicting path, even when several sessions wrote them.
- **No recorded writer.** When the list is empty (an imported run, for example), row 11 resumes the nearest earlier writer in the graph, and the brief says that the writer of these paths was not recorded.
- **A design answer's session** ends `answered`, not `submitted`. When a resume that is, or continues, a row 11 resume ends `answered` and nothing is wired after it, row 4 applies to it as it does to `submitted`.
- **A cut's conflict** keeps the producer row 23 names.
- **Delivery.** Row 11 always adds a resume node. Whether its text reaches the session as the answer to an open landing call is decided when the node is claimed, by [the landing call's delivery forms](../reference/tillr-landing-call.md#43-delivery-forms).

<a id="rows-16-18"></a>**How rows 16 to 18 find the backend and its reopening** ([`D-GP30`](#D-GP30), designer's decision; the owner may overturn it; not built). They need no new fact and no new field on an ending.

- **Which backend.** A claim fixes the backend the scheduler chose ([Section 3.2](#32-what-is-fixed-and-when)). For row 16 it is the backend in the ended node's own claim. For row 17 it is the backend in the claim of the node the resume's `resumes` edge comes from, because that node ran the session.
- **When it reopens.** The backend fact is a map from each closed backend to its stated reopening time, which is empty when none was given. A backend that is not in the map is open. The function copies the time into the wait's mover and never compares it with a clock. The caller takes a backend out of the map when it reopens.
- **What the wait says.** The mover is "the reopening of backend `<name>` at `<time>`", or "the reopening of backend `<name>`; no time was given". When the claim recorded no backend (an imported run, for example), row 16's mover names the seat and says that the backend was not recorded, and row 17 does not apply.
- **Row 16 moves the node that ended.** A judge or a design answer whose backend closed is moved itself, not the session that last wrote. The move carries that node's seat, write access and brief, so a message the closed backend interrupted is not lost. It names no backend: the scheduler picks an open one at the claim ([`D-GP6`](#decision-ledger)). When the seat's next open backend is the one that closed, it has reopened with the session still on it, so row 16 adds a resume instead.
- **Rows 17 and 18 read resumes in fog, in the same function.** They run after the rules that answer endings, on the graph as those rules leave it, so a resume added in the same call is covered. The session fact is keyed by the node that ran the session, not by the resume.
- **Row 18 comes before row 17.** Waiting for a backend does not bring back a session that is gone. The move takes over the resume's seat, write access, brief, premises, rule and edges, so later rows read it as the resume it replaced.
- **A resume that waits under row 17 gets no take-in** until its backend reopens, because it is not about to be claimed.
- **A backend move counts as the kind it continues** in every row, as its [ending list](#31-node-kinds) already does. A move of a work node that ends `submitted` meets row 4, and a later refusal resumes the move's session, not the one on the closed backend.
- **No row counts moves.**

**Degenerate cases.** An item with no template gets the tracked one-node template. A missing or empty path list does not cause a wait. A template that expands to nothing is refused when it is loaded. Two rules never match one ending: the table is checked for overlap when it is loaded, and row 19 is the one stated precedence.

### 5.4 Waits

A wait is what a hold becomes. It is produced by the function each time, names its reason from a closed list and its mover, and is never stored, cleared or retried.

| Wait | Mover |
| :--- | :--- |
| On a backend | The backend's reopening, with the time when known |
| On another item | That item, shown with its own current node or wait |
| On a red check | The revert or the mechanic that will clear it |
| On the owner | The named question. This is the only wait that puts an item under "needs you" |
| On intake | The author of the block, with the finding |
| On the tooling | The defect item, or the exception record |

### 5.5 How it is tested

- **The table as a table.** One fixture per row: a graph and facts in, the exact transformation and waits out. A row with no fixture fails the check that loads the table.
- **Idempotence**, for every fixture: apply the result and evaluate again; the second result is empty.
- **Totality**, over generated graphs: every ending is answered, waited on with a mover, or final.
- **No forbidden input:** the function's inputs are the two documents it is given; a test evaluates it with the clock, the network and the file system unavailable.
- **Replay:** the stored sequence of events for a finished item, evaluated from an empty graph, reproduces the stored graph.

### 5.6 Another definition supplies its own

The rule table is the landing definition's, not the core's. The core owns the graph, the invariant, the store's checks and the evaluation loop. A definition supplies the kinds it uses, their ending lists, its facts and its policy function.

- **This repository's function** is the table above, tracked and versioned beside the templates.
- **What the core does not preclude**, by the owner ruling recorded in [the graph-change ruling](../reference/tillr-separable-parts.md#72-graph-change): a node inserted directly downstream of a running one, and nodes appended to a finished graph. Both are transformations of the fog.

**Hook transport.** A foreign definition selects `graph-policy` in `hooks.names`. Its [definition hook program](../../tools/tillr/definition/README.md#hook-program-contract) advertises `"graph-policy": []` under `hooks` in `describe`. The core invokes the exact `hooks.argv` vector followed by `graph-policy`, with no flags or shell and outside any SQLite write transaction. Stdin is one UTF-8 JSON object `{"graph": Graph, "facts": Facts}`, followed by EOF. Exit 0 returns one object `{"transformation": Transformation, "waits": [Wait, ...]}` on stdout. Diagnostics go to stderr.

- `Graph` uses the item graph's `graphstore.Graph` JSON: `item_id`, `revision`, `nodes` (an object keyed by node ID), and optional `edges`. Nodes and edges use the graphstore JSON field names, including nested claim, ending and premise records. Do not pass store handles or scheduler state.
- `Facts` is an object with these optional keys; omission means the corresponding empty value:

  | Type | Keys |
  | :--- | :--- |
  | String to string map | `backend_reopens`, `next_backend`, `session_unavailable`, `red_checks`, `reverted_landings` |
  | String to string-array map | `changed_document_paths` |
  | String array | `items_landed`, `questions_answered`, `queue_edges` |
  | String | `intake_finding`, `owner_release` |
  | Boolean | `no_document_declares`, `judge_requested`, `trunk_moved` |

- `Transformation` has all six fields: `rule` (string), `facts` (array of permitted fact names used as premises), `add` (node array), `add_edges` (edge array), `remove` (node-ID array), and `remove_edges` (edge array). Use empty arrays for no changes; `rule` may be empty only for a no-op.
- `Wait` has required string fields `reason`, `mover`, and `node` (the graph node ID it concerns, or `""` for an item-level wait), plus optional string `detail` (defaults to `""`). The reason is one of `backend`, `item`, `red-check`, `owner`, `intake`, or `tooling`, and the mover must be nonblank. Use `"waits": []` when there are none.

**Fixtures and purity.** A definition selecting this hook declares a nonempty top-level `graph_policy_fixtures` array in its definition JSON. Each entry has `name` (a unique nonblank string), `input` (the exact request object above), and `want` (the exact successful response object above). A definition without this hook cannot declare the array. The definition check (`tillr-drain loop --check`) runs the advertised hook in two fresh processes per fixture, with identical stdin bytes and the same invocation settings. It validates both answers and compares the decoded results to each other and to `want`: object member order and JSON whitespace do not matter; array order does. Omitted optional fields and their decoded zero values compare equal. A fixture must also pass the store's transformation checks against its input graph without writing to the store. This test can catch nondeterminism on declared inputs; it does not prove purity.

**Refusal.** Reject malformed or trailing JSON, duplicate or unknown fields, missing required fields, wrong types or null where an object, array, or scalar is specified, nonzero exits, and invalid waits or transformations. The definition check exits 2 for any such refusal, missing or invalid fixtures, a missing hook advertisement, unequal answers, or an answer different from `want`. The diagnostic names `graph-policy`, the fixture when known, and the failure (including the store refusal when applicable). At runtime, apply changes only through `Store.Transform` and its [Section 4.3 checks](#43-what-the-store-refuses). Any invocation, decoding, validation, or store refusal is a policy-evaluation fault under [Section 5.1](#51-signature-and-properties): apply no part of the response, publish no returned waits, and report the hook and failure against that item with tooling as the mover. Never fall back to the landing rule table after a foreign-hook fault.

### 5.7 Relation to the successor function

[The drain's successor function](../reference/tillr-drain-successor.md#the-successor-function-and-derived-positions) is one pure function, `next`, that answers which single transition an item takes, or `none` with a hold. This design keeps its properties (total, deterministic, order-independent, no clock) and splits its job in two:

| `next` answered | Now answered by |
| :--- | :--- |
| Which transition does this item earn? | The policy function: which nodes should exist |
| Is there a lane, a backend, a lease? | The scheduler ([Section 6](#6-scheduling)) |
| `none`, with a reason from the hold vocabulary | A wait, with a mover |
| The transition's identity by item, attempt, from and to | The node's identity in the graph |

The plan face survives as `D-DS10` ruled: it shows the function's result and the schedule that would follow, applying neither.

---

## 6. Scheduling

Scheduling is a separate concern with a separate input: the ready nodes of every item, the resources, and the backend policy. It adds no nodes and reads no rule.

**Ready** means in fog, with every `after`, `input`, `resumes` and `forks` source done.

**What the scheduler chooses, and fixes at the claim:** the backend, from the seat's list; the model and effort, from that backend's row; whether a resumed session is compacted first. It does not choose a worktree: a node that needs one runs in its item's, which the claim creates or restores.

**How a node names what it needs.**

- **A seat, as data.** A node names a seat. A seat is any name the repository's backend policy declares, and loading a template or a rule table that names an undeclared seat is refused. This replaces the closed list of four. This repository would declare `design`, `build`, `review`, `scout` and `prose` to start, and add one per kind of work it wants routed apart.
- **Never a model.** The policy file is the only place a model is named, so a provider change is one edit.
- **Constraints the node carries.** A resume must run on the backend that holds its session. A writing node needs a worktree to itself. A rewrite states a small context: its brief holds the block and the guide and nothing else.
- **A stronger seat is named, not climbed.** There are no rungs. When a diagnosis decides the work needs a stronger worker, its ending names the seat.

**The running-agent limit ([`R-GP2`](#R-GP2), [`D-VO6`](./tillr-vocabulary.md#35-what-limits-how-many-agents-run-at-once)).** The model has no numbered pool slots: the drain's `AvailableLanes`, `freeLanes`, `ordinary_lanes`, the `[lanes] express` setting in `.tillr.toml` and the hold reason `no-lane` have no counterpart. Concurrency is governed by **the running-agent limit** (`running_agents` / `--max-agents`, with `--lanes` and `tillr drain scale --lanes` kept as documented aliases per `D-VO9`): each running agent node consumes one slot up to the limit, ready ordinary nodes past the limit stay in fog with wait reason `agent-limit` naming the running agent nodes as mover, and owner-awaited work (`express = true`) runs outside the ordinary limit without pre-allocated `express-N` directories (`D-IG10`).

**Worktrees ([`R-GP1`](#R-GP1), [`R-GP2`](#R-GP2)).** Lanes do not exist as independent entities: an item is scheduled, runs, and acquires its primary worktree (`<lane-root>/<item-id>/worktree`) at the claim of its first node that needs files. When a node ends, the primary worktree is idle, not free: it stays the item's, and it may be collected and later restored from the pinned item branch. Sequential writing nodes reuse the primary worktree; read-only nodes at one frontier may share it; concurrent writing nodes placed in parallel by the item's plan each stage an isolated per-node checkout (`<lane-root>/<item-id>/nodes/<node-key>/worktree`), commit to a pinned node ref (`refs/tillr/item-nodes/<item-id>/<node-key>`), reconverge at `join`, and delete their per-node checkouts once joined ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join)). An owner question needs no worktree. The lifecycle, the `2x` count and `4 GB x` disk bounds, and collection order are in [the vocabulary, Section 3](./tillr-vocabulary.md#3-what-a-lane-was-and-the-worktree-as-a-resource).

**Order, when ready nodes exceed resources.** Work the owner is waiting on first, outside the running-agent limit, as `D-IG10` rules. Then, nearest to done first: land attempts, gate runs, joins and judges, take-ins, resumes and backend moves, design answers, rewrites and triage, and last the first nodes of items not yet started, by rank. The mechanic and proof nodes are placed by [Section 8.2](#82-proof-and-a-red-trunk). The exact tie-break within a class is the implementer's, provided it is stable.

**Capacity limits are scheduling, not policy.** How many read-only nodes run together is a resource setting. No capacity setting ends, refuses or re-routes a node.

---

## 7. What stops repetition

With no counts, three things stop a chain of resumes: an explicit objection, an identical repeat, or the owner.

**An objection** is the ordinary stop. The producer, the judge or the design seat says it should not continue and names who must act. Nothing else is needed when actors state what they see.

**An identical repeat** is the stop for actors that do not. A **chain** is the sequence of nodes linked by `resumes`, backend move and the endings between them. Each ending has an **evidence key**, declared with its cause:

| Ending | Evidence key |
| :--- | :--- |
| Gate `refused` | The set of failing check ids, with the hash of each check's normalized failure output |
| `refused-by-check` | The check, and the paths or outputs it names |
| `missing-output` | What was missing |
| `conflict` | The conflicting paths and the other side's commits (for a `join` conflict, the sibling node commit trees and conflicting paths) |
| Judge `fail` | The criterion ids judged unmet |
| Objection | The next actor and the normalized objection text |
| Design answer `answered` | The normalized instruction it gives |

An ending is an identical repeat when its cause and key equal those of **any** earlier ending in the chain, not only the last. A producer that alternates between two failures is caught on the third.

`backend-closed` has no evidence key and is never an identical repeat. The same quota message each time a backend closes says nothing about the work, and treating it as a repeat would limit backend moves by count ([`D-GP30`](#D-GP30)).

**What happens.** Row 19 adds a design answer as diagnosis in place of the resume. It reads both endings and the work between them, and it must end in one of three ways: an instruction to the producer that differs from every earlier one in the chain, possibly naming a stronger seat; an objection naming the owner, with its question; or an objection naming the tooling, with a defect. An instruction equal to an earlier one is `missing-output` and returns to the diagnosing session saying which instruction it repeats.

**For an exception**, the same idea without a node: when a node's exception record repeats the earlier one with the same observation, the machinery is at fault. A defect item is filed through intake with both records, the node waits on it with the tooling as mover, and every other item proceeds.

**The weakest point, stated plainly.** Nothing here stops a chain whose every ending is new. A producer that fails a different check each time, or a diagnosis that rewords the same useless instruction past the normalization, runs until someone objects. That is the cost of R1, and it is the right cost: a count stops work that is one message from done and diagnoses nothing. What the design offers instead is information:

- The item page shows the chain.
- The "draining" list is ordered by spend, so a long chain is at the top.
- The owner is the third stop: he can object on any item at any time, which is an event like any other.

There is no spend target for an item to cross, and nothing acts on spend ([OQ-GP3](#OQ-GP3)).

The second weak point is the evidence key. A key that is too fine (raw output with timestamps) never repeats; one that is too coarse (check ids alone) calls real progress a repeat. The normalization for each check's output belongs with the check, and a key that proves wrong is fixed there. It is not compensated with a count.

---

## 8. The queue level

The queue has a graph of its own. Its nodes are proof runs, queue-plan runs and landings of reverts; its edges between items are `after` edges that say "no node of this item is claimed until that item lands". The same invariant governs it.

**An inter-item edge constrains only future claims.** It may be added while the target item has running nodes; they finish. It takes effect at the target's next claim. It never cancels, pauses or re-runs anything.

### 8.1 The queue planner

Two parts, kept apart because one is mechanical and one is judgment.

**The mechanical part** is a pure function over the items' definitions in force and the queue's facts, evaluated like the policy function. It adds edges the definitions already imply: an authored dependency; an objection naming another item; items a design answer names as affected; a defect item an objection filed. Path lists do not decide which items run together.

**The judgment part** is a queue-plan node: an agent on a planning seat that reads the whole queue and proposes dependencies and order.

| | The queue-plan node |
| :--- | :--- |
| **May read** | Every item's definition in force and its graph, including which paths each done node changed; the queue edges; the trunk facts; the order |
| **May change** | Edges of its own class between items, each with a written reason; the rank of items, which affects only future claims. It may remove only edges a queue-plan node added |
| **May never** | Touch a node inside an item; cancel or pause anything running; edit an item's definition; remove an authored dependency; add an edge that makes a cycle |
| **How its proposal is applied** | Its ending carries the proposal as data. The queue's function checks it against the rows above and applies what passes, recording each refusal |
| **Its premises** | The item facts each edge was predicated on. An edge whose premise is gone (the other item landed or was abandoned) is not produced again |

**It must not become a guess trigger.** It runs on events that mean "something crossed items", never on a timer and never because the queue's contents changed in some unread way: a conflict whose other side is a queued or just-landed item; an objection naming another item; the owner asking. A batch of newly admitted items is not such an event ([OQ-GP4](#OQ-GP4)).

**Degenerate cases.** An empty queue produces nothing. A proposal that names an item that has since landed is dropped for that edge. An item made to wait on one that is itself waiting on the owner shows that chain as its mover, and stays under "draining".

### 8.2 Proof and a red trunk

The trunk's health is a set of facts written by proof nodes. Nothing else may call the trunk red.

**The states.**

| State of a trunk commit | What makes it so | What it is not |
| :--- | :--- | :--- |
| **Proven green** | A proof node on it ended `green`: every full-suite check passed. The newest such commit is the green pointer | |
| **Unproven** | No proof on it has ended. A proof may be pending or running | Never red. Nothing waits because a commit is unproven |
| **Red on check K** | A proof node on it ended `red`, naming K and its output | Not a stall, not a cancelled run, not elapsed time |
| **No verdict** | The proof was stalled, stopped or cut off by a restart. This is an exception: the same proof node resumes, running only the checks without a remembered result | Not red. No mechanic is filed for it. A repeated identical stall is a tooling defect ([Section 7](#7-what-stops-repetition)) |

**Proof runs separately from ordinary work.** The [heavy-gate reference](../reference/heavy-gate-decoupling-and-release-mode.md#11-heavy-cadence-gating) defines when routine audits are due and when landed passing evidence makes a new full proof eligible after a red result. Neither red nor missing proof pauses ordinary dispatch or landing.

**Attribution and remedies *(amended 2026-12-22 by owner ruling in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable))*.** Automatic post-gate trunk revert ([`OQ-GP1`](#OQ-GP1) / `D-GR6`) and inline historical bisection (`bisect` proof nodes) are **superseded and removed**: a red proof on check `K` at the tested tip records the tip failure directly and routes to a deduplicated fix-forward mechanic/repair item at `HEAD` (or bounded flake quarantine when `K` is judged flaky), without bisecting historical commits or auto-reverting landings. The legacy attribution table and revert steps below are retained only as historical context:

| What bisection finds | The fact recorded | Why it matters |
| :--- | :--- | :--- |
| Green at the pointer, red from landing L on | Red on K, attributed to L | L can be pulled out |
| Red at the pointer too, with unchanged inputs | Red on K, unattributed: **wrong judge** | No landing is at fault. The check or its environment is broken, and no revert repairs it |
| Red, then green, with no change to K's inputs | K is flaky, and K is disabled | A defect in the check. By owner ruling (2026-11-21), K is disabled and one defect item is filed. The trunk is not red on K, K is not reported green, and nothing waits on K. The mechanism is in [the gate reference](../reference/gate.md#a-contradicted-check-is-disabled) |
| A bisection step has no verdict | Attribution is pending | An exception; the step resumes |

**The remedies, in order.** *(Amended 2026-12-22: automatic revert dispatch and inline historical bisection are retired per [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable); items 1–2 below are retained only as historical context for pre-2026-12-22 `drain.revert` events and explicit operator/mechanic-gated `revert-landing`.)*

1. ~~**Revert L**, when it is safe.~~ *(Retired 2026-12-22 for automatic dispatch; [`OQ-GP1`](#decision-ledger) overturned.)* Automatic `auto_revert` dispatch is removed; explicit operator/mechanic-gated `revert-landing` remains separate in [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md).
2. ~~**L's item gets its work back.**~~ *(Applies only when an explicit operator/mechanic revert is executed.)*
3. **The mechanic (fix-forward at `HEAD`),** the primary remedy for a non-flaky red check on `main`. The mechanic is an ordinary item with an ordinary graph. It starts from the tip, is given K's output, and outranks every item that is not itself a remedy. Its gate run includes K. One mechanic exists per failing check; a later red tip for the same check joins the open one.
4. **How remedies combine.** Non-flaky red checks route directly to the tip-scoped mechanic (fix-forward at `HEAD`), while contradicted flaky checks route to bounded quarantine (`tools/gate/disabled-tests.json`). If a mechanic is already running when another candidate clears the red, its node finishes; its next take-in finds nothing left to do, and it says so.
5. **A mechanic that cannot proceed objects like any other actor.** It names the design seat, L's item, the tooling, or the owner with a question. It never goes to the owner by default (R3).

**What may land while the trunk is red or unproven** ([OQ-GP7](#OQ-GP7), `D-GP14`). There is no landing cap.

| The candidate | Unproven trunk | Already-red candidate check K |
| :--- | :--- | :--- |
| The repair candidate | Ordinary gate | Lands when K passes with it and the ordinary gate accepts it |
| A candidate unrelated to K | Ordinary gate | Continues through the ordinary gate; inherited failures may be acquitted |
| A candidate proved to affect K's inputs, with K still failing | Ordinary gate | May wait on the named repair |
| A candidate the owner released by name for K | Ordinary gate | The release and its reason are recorded |

A wait requires candidate-specific evidence that the change affects a failing check's inputs and does not make the check pass. The check's declared `reads` guide attribution; a whole-tree declaration or missing path detail is not evidence that an unrelated candidate is affected. A heavy post-merge failure in normal mode routes to repair, not an ordinary candidate hold.

**What is built.** The drain records an inherited failure with a passing `pass-inherited` verdict when the candidate is acquitted. If a candidate has a scoped `trunk-already-red` wait, the record names the check, affected paths and repair item. No red-derived board-wide hold or elapsed-time cap is policy. Ordinary workers continue to start, and unrelated candidates continue to land through their ordinary gates.

Proof as scheduled nodes, and the trunk panel below, are not built.

**Queue-graph storage schema (<a id="D-GP21"></a>[`D-GP21`](#decision-ledger), designer's engineering decision, 2026-12-06; the owner may overturn it).** The schema below was built with bisection and revert shapes that no rule uses any more: the owner removed automatic revert and bisection ([`OQ-GP1`](#decision-ledger), [`D-GP26`](#D-GP26)), and item 4 states what a red check does instead. Within [`OQ-GP7`](#OQ-GP7) and designer decision `D-GP14`, queue-level proof and trunk facts are persisted behind `tools/tillr/graphstore.Store` under the same fog-of-war invariant (`fog` -> `fixed` at claim -> `done` at ending, compare-and-swap on queue revision, atomic write with `gs_log` events, and request-id idempotency) as item graphs:

1. **Queue-graph node table and envelope (`gs_queue_nodes` / `QueueNode`).** Queue-graph nodes live outside any `item_id` so item fog checks and item `ListReadyNodes` remain isolated from queue-level work. `Store` exposes `TransformQueue`, `ClaimQueueNode`, `EndQueueNode`, and `NoteQueueNode`, and `ReadQueue` returns the current queue nodes alongside queue items, edges, and facts. Each `QueueNode` carries `id` (`NodeID`), `kind` (`proof`, `queue-plan`, or `land-attempt`), `state` (`fog` | `fixed` | `done`), `rule`, `premises`, `claim` (`*ClaimRecord`), `ending` (`*Ending`), `notes` (`[]NoteRecord`), and a kind-specific spec fixed at claim:
   - **Proof and bisection spec (`ProofSpec`):** `mode` (`"full"` on an unproven trunk tip, or `"bisect"` for single-check attribution between the green pointer and a red commit), `commit_sha`, and `checks` (`[]string` - all heavy checks for `"full"`, `[K]` for `"bisect"`). A `"bisect"` node also fixes `bisect_check` (`K`), `green_sha`, `red_sha`, `parent_proof_id` (the `"full"` proof node whose `red` ending started attribution), and `candidate_landing_id` (when known).
   - **Remembered check results and `no-verdict` exceptions:** As individual checks finish inside a running `proof` node, `NoteQueueNode` appends `NoteProgress` records (`check_id`, `status`: `"pass"` | `"fail"`, `output_hash`, `output_ref` / excerpt). If the proof is stalled, killed, or cut off by a restart (`no-verdict`), `EndQueueNode` is **never** called - `graphstore` refuses `"no-verdict"` as an ending cause under [Section 4.3](#43-what-the-store-refuses) check 8. Instead, `NoteQueueNode` appends a `NoteException` record (observation and interrupted check IDs), the node stays `fixed`, and crash recovery resumes that same node, running only checks lacking a remembered `NoteProgress` result. A repeated identical stall exception files a tooling defect item per [Section 7](#7-what-stops-repetition) without marking the trunk red.
2. **Proof endings (`KindProof` closed cause list: `green`, `red`).**
   - **`green`:** Every check in `checks` passed. The ending payload records `commit_sha`, `checks_passed` (`[]string`), and per-check output hashes.
   - **`red`:** One or more checks in `checks` failed. The ending payload records `commit_sha`, `failing_checks` (each with `check_id`, `output_hash`, `output_excerpt` / output artifact path, and the check's declared `reads` snapshot), and `passing_checks`.
3. **Trunk-fact records (`gs_facts` typed JSON values, written via `RecordFact`).** Four declared fact kinds capture trunk health for the policy function, the waiting rule, and the trunk panel (unproven commits write no `trunk-red` fact and therefore never hold landings):
   - **`trunk-green`** (`subject = "<trunk-ref>"`, e.g. `"main"`): `{ "commit_sha", "proof_node_id", "proved_seq" }` - the green pointer (`refs/tillr/green`), advanced only when a `"full"` `proof` node ends `green` on a commit newer than the previous pointer.
   - **`trunk-red`** (`subject = "<check-id>"`): `{ "check_id", "status": "red" | "cleared", "red_commit_sha", "proof_node_id", "output_hash", "output_excerpt", "reads": [...], "attribution": "pending" | "attributed" | "wrong-judge", "attributed_landing_id", "attributed_item_id", "attributed_commit_sha", "remedy_kind": "none" | "revert" | "mechanic", "remedy_node_id", "remedy_item_id", "opened_seq", "cleared_seq" }`. Covers pending attribution, red-on-`K` attributed to landing `L`, and unattributed `wrong-judge` (no landing at fault, no revert attempted). Setting `status = "cleared"` preserves `opened_seq` and `cleared_seq` for the trunk panel's red-duration history without acting as a cap.
   - **`trunk-check-disabled`** (`subject = "<check-id>"`): `{ "check_id", "disabled": true, "contradicted_commit_sha", "red_proof_node_id", "green_proof_node_id", "defect_item_id", "reason": "contradicted-flaky" }` - written when bisection finds `K` red then green with unchanged inputs ([gate reference `D-GR21`](../reference/gate.md#a-contradicted-check-is-disabled)). Suppresses any `trunk-red` wait on `K` without reporting `K` green.
   - **`owner-release`** (`subject = "<item-id>:<check-id>"`): `{ "item_id", "check_id", "reason", "commit_sha" }` - records the owner's named release of one candidate past red check `K` ([`OQ-GP7`](#OQ-GP7)).
4. **Mechanic placement for a red check (<a id="D-GP27"></a>[`D-GP27`](#decision-ledger), designer's decision, 2026-12-26; the owner may overturn it).**
   - **Trigger:** A `"full"` proof that ends `red` files a mechanic for each failing check that is not disabled. It does not wait for an attribution, because nothing attributes a red to a landing: `trunk-red` keeps `attribution = "pending"`.
   - **Placement:** The mechanic is an ordinary item (`CreateItem`, starting from the trunk tip per R8 / `D-GR24`, with its gate run including `K`) at remedy rank (`ChangeQueue` `SetRank`, ahead of every non-remedy item). The `trunk-red` fact names it in `remedy_kind = "mechanic"` and `remedy_item_id`.
   - **One per check:** At most one mechanic is open per check. A later red tip links the open one, and a red after that mechanic landed files a new one. Filing and linking can be repeated safely, so a restart between them loses neither.
   - **Reverts:** No rule adds a revert `land-attempt` node. An explicit operator or mechanic revert is a command with its own design ([`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md)). Rule row 22 still answers a landing that was reverted that way, and a reverted early landing. The `RevertSpec`, `"bisect"`, `attributed` and `wrong-judge` schema values above remain only so that stored records decode; no new work may write them.
5. **How the waiting rule reads the facts (<a id="D-GP31"></a>[`D-GP31`](#decision-ledger), designer's decision, 2026-12-26, with the wiring point added 2026-12-27; the owner may overturn it).** Not built.
   - **One rule, one more source:** The drain's existing rule gains the trunk facts beside the heavy-proof record and the open trunk fixers. Those two stay, because the existing heavy proof reports through them.
   - **Wiring point:** The rule reads the facts where the drain settles a finished merge gate (`settleGatePassedRedHeavy` and `settleTrunkAlreadyRed` in `drain/trunk.go`). Only that code knows both the candidate's changed paths and whether the check fails with the candidate. Rule row 8 gets the same facts when Step 9's dispatcher evaluates a passed `gate run` node; until then no candidate's merge-gate pass is recorded in the graph.
   - **Active red:** The latest `trunk-red` fact for K counts when its status is `red`, K is not disabled, the owner has not released this item for K, and no later full proof was green (`proved_seq` above `opened_seq`). A release matches on item and check; its `commit_sha` is a record, not a condition.
   - **Affected:** K must have declared `reads`, narrower than the whole tree, that cover a changed path, and K must fail with the candidate. Missing or whole-tree `reads` never hold a candidate.
   - **Release:** A release covers only the check it names. Rule row 8 today lands the candidate past every red check once any release is given; it is corrected to pass over the named check and wait on the others. `gp12d`'s helper removes released checks before the rule sees them, so an item may have several releases.
   - **Mover:** Rule row 8 names the linked mechanic. The stored hold names the mechanic too, but waits on the trunk fixer, because a mechanic is created only in `graphstore` and the drain releases a hold by reading the `items` table.
   - **Red cap:** It is deleted in the same task, as a second part that does not depend on the rule. The cap is switched off in `config/tillr/gate-policy.json`, so deleting it changes no landing decision in this repository. The gate-policy reader that shares its package is kept, and stored `drain.red-cap` events still decode.

**Publishing.** Only a proven commit is pushed: the push sends the green pointer, never the tip (`[push] what = "green"` in `.tillr.toml`).

**Pulling work out** covers four moves, all of them above:

- **Out of the trunk:** only by an explicit operator or mechanic revert, never automatically. L's own session lands it again once repaired.
- **Past the red, by itself:** a built candidate disjoint from K's inputs lands with no one's action.
- **Past the red, as the fix:** a built candidate that makes K pass lands, and the red ends.
- **Past the red, by the owner's word:** the owner releases a named candidate for a named check. It is an event with the owner's reason, it lands, and the trunk panel shows the attribution range it lengthened.

**What the owner sees.** One trunk panel, always present:

- the green pointer, and the landings since it, each marked unproven or red;
- the proof that is running: which commit, which checks have ended and which have not;
- for each red check: its name, the commit it was proved red on, the remedy in progress (the mechanic with its current node), and the exceptions logged against the proof;
- the candidates waiting on that check, each with the paths that put it there, and the candidates that landed past it;
- the history of reds with the time each took to return to green, as a measurement and not a limit.

A red trunk is under "draining" unless a remedy has objected naming the owner.

---

## 9. Subagent hoisting

A sub-agent is hoisted at one of three levels: **L1**, recorded after it ended; **L2**, shown while it runs; **L3**, started by tillr, so that the spawn request becomes a node tillr schedules. L1 and L2 produce observed nodes. L3 produces dispatched children.

**Target level for each harness.** A capability marked "unverified" has no probe in this repository behind it. Hoisting requires a verified L2 reader interface first; L3 job-provider routing remains deferred until the provider path is verified.

| Harness | Target | What makes it possible | What it needs |
| :--- | :--- | :--- | :--- |
| **pi with pi-subagents, asynchronous children** | **L2** for every child; L3 deferred | Each asynchronous run writes a status file and an event file as it goes, with each step's agent, model, tokens, session file and worktree. An agent definition can route its launch to an external job provider or an external command (both unverified) | L2: the reader interface [below](#D-GP28), verified against files a real run wrote. The files are keyed by the parent's tillr run. L3: defer tillr job-provider routing until verified |
| **pi, foreground children** | L1 | They run inside the parent's own process | The parent's tool-call records |
| **Claude Code** | L2 only after reader verification | Stream lines of a sub-agent carry the parent tool call's id, and start and stop hooks fire with an agent id (unverified) | Verify the adapter that reads what it discards before L2 hoisting. Defer L3 until its spawn interception is verified |
| **agy, muse** | none | No child handling was found | Their nodes are shown as "children: cannot be known" |

**What cannot be dispatched by tillr, and why.**

- **A foreground, in-process child.** There is no launch boundary to route.
- **A child inside a workflow script that awaits it and reads its output.** The control flow lives in the script's runner; tillr would have to answer inside another program's call stack.
- **A child that forks its parent's context.** It inherits the parent's transcript and prompt cache; started by tillr it would be a different, colder thing. It is shown as an observed fork.
- **Any child on a harness with no interception point.**

**The write scope of a child.**

- **A dispatched child cannot turn read-only access into write access.** There is no item path list to inherit ([Section 4.3](#43-what-the-store-refuses), row 9).
- **A dispatched writer** runs while its parent is suspended on the call and is checked at its own end as any writing node is. A single dispatched writer runs in its parent's checkout; when a parent dispatches multiple writing children in parallel (`R-GP1`), each concurrent child writer gets its own per-node checkout cut from the parent's head and reconverges through a `join` before the parent resumes ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join)). Parallel read-only children share the parent's checkout, and a commit or changed file from a read-only child is refused.
- **An observed child is checked by nothing of its own.** Its changes are covered only by its parent's check at the parent's end, and only for what reached the parent's worktree. A child that the harness placed in a worktree of its own is outside tillr's sight until its parent brings the work in. The item page says which children were checked and which were only observed.

**What an observed node may be used for.** It is drawn, its transcript opens, and its spend is counted against the item. It cannot be the producer of an `input` edge and no rule fires on it, because its result is whatever its parent says it was.

**The L2 reader interface for pi (<a id="D-GP28"></a>[`D-GP28`](#decision-ledger), designer's decision, 2026-12-26; the owner may overturn it).** [`D-GP26`](#D-GP26) asks for a verified reader before any hoisting. This is the interface to verify. It has two halves: `tillr-run` turns the harness's files into child records, and `tillr-drain` turns child records into observed nodes. A **child record** (coined here) is the latest `run.child-session` event for one child session.

*From files to child records.* The reader is `workerRecords.observe` in `tools/tillr-run/run/progress.go`. It is built, but its tests read status files written by hand, so nothing yet shows that it reads what `pi-subagents` writes.

- **Key.** The parent's tillr run is the key, so the status file need not name it. `tillr-run` gives each run its own directory, `<scratch>/pi-subagents`, and `run-pi` passes it on as `PI_SUBAGENTS_TEMP_ROOT`. Every file under it belongs to that run. The marker file `child-sessions-recorded`, holding `pi-subagents-v1`, says that the run can report children.
- **Files, as `pi-subagents` 0.91.0 lays them out:**

  | File under that directory | What it holds |
  | :--- | :--- |
  | `async-subagent-runs/<run>/status.json` | One asynchronous run, with a `steps` entry for each child |
  | `nested-subagent-runs/<root run>/<run>/status.json` | The same, for a run that a child started |
  | `async-subagent-results/foreground-history/*.json` | One foreground run, with a `children` entry for each child and no start or end time for each |

  A launch with `tasks` also writes a `status.json` of its own, with `mode` set to `workflow`. Its steps name the same `sessionFile` as each child's own run, so an entry is not a child: one `sessionFile` is one child, however many files name it.

  The reader also takes the same fields from the parent's stream log. It does not read the event file, because the status file already holds every field below.
- **Fields read for each child:** `sessionFile` (an absolute path, which identifies the child), `agent`, `status`, `startedAt`, `endedAt`, `exitCode`, `turnCount`, `usage`, `model` and `processTerminal`. Start, end, model and usage that the file lacks come from the child's transcript at `sessionFile`. An entry without a `sessionFile` is not a child session and is skipped.
- **When a child has ended:** it has an end time, or an exit code of 0 or more, or a `status` of `completed`, `complete`, `failed`, `stopped`, `partial` or `rejected`. The last two are missing from the reader today. `pending`, `running` and `paused` are not ends.
- **Output.** One `run.children-recorded` event for each run that can report children, and a `run.child-session` event when a child starts and when it ends. The event's `session_id` is the run ID, `-child-` and a hash of `sessionFile`, so it does not change between samples. A record with no `ended_at_ms` in a run that is still going is a running child.
- **Failure.** A file that cannot be parsed is recorded as `run.observation-error` and read again at the next sample. It never ends the parent.

*What "verified" means here.* A test runs the reader over files that a real `pi-subagents` run wrote, captured once while the children ran and once after they ended. The capture holds two asynchronous children, one nested child and one foreground child. The run uses the real `pi` and the real `pi-subagents`, but its model is a **scripted model**: `pi`'s own `fauxProvider`, which returns prepared answers inside the process. `pi-subagents` writes these files itself, whatever model answers, so a scripted model tests the same interface with no model call, no credentials and no private text. [Task gp13](./tillr-graph-is-the-path-plan.md#task-gp13-verify-the-l2-reader-before-hoisting-children) gives the recipe. A run of it on 2026-12-26 with `pi-subagents` 0.91.0 wrote every file in the table, with each child running and then ended. The capture has no failed, stopped, `partial` or `rejected` child, so those ends are tested with files written by hand. It names the `pi-subagents` version. No node is hoisted until that test passes. If the captured files contradict the table or the fields above, the task ends in an objection that names the difference. A `pi-subagents` upgrade is verified by running the recipe again.

*From child records to observed nodes.*

- **When.** `graphwire` (`tools/tillr-drain/internal/graphwire/wire.go`) claims and ends a stage's node together in `Writer.Record` once its run is over, and ends a policy-added node in `Writer.Execute` (which `fogdispatch.Run` also calls for agent nodes such as `resume`, `fork`, `backend-move`, `work`, `design-answer`, `judge`, `rewrite`, and `triage`, not only command nodes). A `within` edge needs a running source, so the children are written between the claim and the end in both `Record` and `Execute` (skipping command kinds in `commandNames`). In `Execute`, the parent's run ID is `Execution.Run` (falling back to `n.Claim.By`) and its seat is `n.Seat` (falling back to `n.Claim.Chosen.Seat`, then `"work"`), opening the store with that seat declared. Until then the item page shows the children from their child records, which it already reads for each run (`readItemGraphIn` in `tools/tillr-view/item_nodes.go`).
- **Which.** Only children of a run whose `run.children-recorded` event says `pi-subagents-v1`, and only records with a start time. Claude Code's children stay child records until their own reader is verified.
- **What is written.** One transformation adds every missing child, each with a `within` edge from the parent. Each child not yet done is then claimed, named in a child note on the parent, and ended `returned`:

  | Field | Value |
  | :--- | :--- |
  | ID | `<parent node id>/child/<hash from session_id>` |
  | Kind | `hoisted-child`, with `Dispatched` and `Write` false |
  | Seat | The parent's seat, so that the store's declared-seat check passes |
  | Brief | The child's `role` |
  | Rule | `observed` |
  | Claimed by | `session_id` |
  | Ending | `returned`, with the transcript path as evidence |

  A child that has not ended when its parent does is also ended `returned`, and its evidence says that the parent ended first.
- **A failure here changes nothing else.** If reading the child events fails or the store refuses a child, the parent still ends as it would have, and the child stays a child record.
- **Guards, because an observed child (`Kind == KindHoistedChild && !Dispatched`) is a done node that nothing follows (leaving L3 `Dispatched == true` children unaffected once L3 is verified):**
  - `graphpolicy.Evaluate` skips observed children. Otherwise a `returned` ending matches no rule and raises a tooling wait.
  - `doneLeaves` in `graphwire` skips observed children. Otherwise the next stage would be wired after them.
  - `Ready` and `Finished` in `tools/tillr/graphstore/ready.go` skip observed children, so they are never dispatched and never hold their item open.
  - `CheckTransform` (`validateTransform` in `tools/tillr/graphstore/fog.go`) refuses an observed child as the producer of an input on both `Add` and `Replace` nodes and as the source of an `input` edge.

**Rejected:** patching `pi-subagents` to write the tillr run into its status file, which the directory for each run makes unnecessary; claiming the parent when its run starts, which is Step 9's dispatcher; taking the reader as verified because its source agrees with this text; and capturing a run on a paid model, which costs money and brings private text for the same files.

**What this overturns in `D-IG12`.** That row made one node with child sessions the default and ruled that a sub-agent is recorded and shown but never a node. Under this design:

- every sub-agent tillr can see is a node, inside its parent;
- the row's three tests (planned, fenced or judged apart) do not decide node or not-node. They decide dispatched or observed;
- the row's cost argument stands for that choice: a dispatched child pays a staging and a settlement and starts without its parent's cache, which is why the ruling in [OQ-GP5](#OQ-GP5) is not "dispatch everything";
- its worked example survives: a designer may still ask, in its ending, for its remaining node to be replaced by scouts and a join. It may now also simply start scouts with its harness's own tool and have them dispatched on the scout seat.

The trace of shell commands cannot tell one child's commands from another's, since children inherit the parent's run id. Nothing here depends on it doing so (R12).

---

## 10. Storage

What follows is what the graph model needs from storage. Which structure provides it is decided in [the storage design](./tillr-storage.md). The rest of this design depends only on the interface that document defines, not on the structure behind it.

| Need | Why |
| :--- | :--- |
| **A change and its event are one atomic write** | "Node fixed" with no event, or an event with no node, breaks replay and the view |
| **An ordered history for each item** | The policy function, replay and the item page all read one item's events in order |
| **A claim happens exactly once** | Two schedulers must not both start a node; the loser must learn it at once |
| **Compare against the revision read** | A transformation computed from an older graph is refused, not merged |
| **Kill safety** | A writer killed at any point leaves the old state or the new one |
| **No git, file or process work inside a write** | A caller that does anything else while it holds the write lock stalls every other writer, whatever the structure. The interface must leave a caller no way to do it |
| **A store for a test costs almost nothing** | The table tests of [Section 5.5](#55-how-it-is-tested) need hundreds of small stores |
| **Premises are checked in the same write** | The invariant is only as strong as the transaction that checks it |
| **A store-wide order with a cursor** | The view and replay resume from a position; a reader must never skip a write that committed late |
| **No flush on the write path** | Durability need only survive a process kill (owner ruling), so no write has to wait on the file system's slowest operation |

**What no structure fixes.** A caller that does git, file or process work while it holds the store's write lock stalls every other writer, whatever the structure: a single writer process would block in the same place, with every other write queued behind it. The repair is to do nothing else under the lock, which is the owner's standing rule (minimal work under locks; every lock failure gets a root cause and a fix, R6). No such fault is a reason to prefer one structure over another; that choice is [the storage design's](./tillr-storage.md#1-the-verdict) to show, by measurement.

---

## 11. The view

**What stands in for lanes in the Observatory ([`D-VO16`](./tillr-vocabulary.md#36-what-the-observatory-shows-instead-of-lanes), designer's decision; the owner may overturn it).** In [`tools/tillr-view/`](../../tools/tillr-view/), the header's `LanePill` (`N/M lanes running`) becomes **`R of L running`** against the running-agent limit (plus `, E express` when owner-awaited nodes are running outside the limit, or `0 of L running · idle`), never counting idle worktrees on disk as slots. Home's `LaneStrip` becomes **Running work**: a summary of `R of L running`, active express nodes, worktrees on disk, and worktree and scratch bytes against `D-VO10`, followed by one row per running node execution. `#/lane/<id>` (`LanePage`) is not a primary screen; the route stays so that stored lane records still open (`D-VO9`). [`glossary.json`](../../tools/tillr-view/web/src/models/glossary.json) defines `run` as a node's execution data on that node, and defines `node` and `path`. None of this is built: the view shows lanes.

**The top level has two lists.** "Needs you" holds exactly the items with an owner question that is not answered. "Draining" holds everything else, including every item that waits on something other than the owner. Within "draining", items are ordered by spend against target, largest first, so that a chain that is going nowhere is the first thing seen.

**An item's page is its graph, and each node holds its own execution data ([`R-GP1`](#R-GP1), [`D-VO3`](./tillr-vocabulary.md#D-VO3)).**

- Nodes are drawn in causal order, with chains of `resumes` shown as one continuing session and parallel nodes (including concurrent writers feeding their `join` node) drawn side by side.
- Each node carries its execution record directly on `#/item/<id>` (`#/item/<id>?node=<node-id>`): its kind, seat, backend and model, segments, elapsed time, lease/liveness, spend, ending cause and next actor, and links to its log, transcript and declared outputs.
- Hoisted children are drawn inside their parent, marked dispatched or observed, and a parent whose harness cannot report children says "children: cannot be known", never "none".
- Nodes in fog are drawn as such, each with the rule that added it. A wait is drawn where the next node would be, with its reason and its mover as a link.
- Exceptions are marks on the node they interrupted, opening the exception record. Their number is shown as a fact.
- The definition in force is shown beside the definition on the trunk when they differ, with the node that revised it.
- The revision record shows every transformation: what was added, replaced or removed, by which rule or request.

**An item that ran as one node is drawn as one node.** The page never shows an empty graph.

**The queue's page** adds the trunk panel of [Section 8.2](#82-proof-and-a-red-trunk) and the inter-item edges, each with the reason and the node or author that added it.

The built observatory view that [draws an item's nodes on the item page](../reference/tillr-item-graphs.md#observatory) is the starting point. Its rule that a child session is never drawn as a node changes when [subagent hoisting](#9-subagent-hoisting) is built.

---

## 12. What this replaces

The drain applies several of this design's rules as rules of its single-run path, with no node behind them ([the drain's guide](../../tools/tillr-drain/README.md)):

- **A gate refusal returns to its worker's own session**, uncounted (row 9; R4).
- **A reverted landing and a squash conflict return to the session that wrote the change** when its worktree and session remain; when they do not, a fresh session starts and the reason is recorded (rows 11 and 22).
- **A repeated ending goes to the design seat.** The drain compares an ending's producer, cause and evidence with every earlier ending of the item (`repeatedEnding`; row 19).
- **Automatic revert is removed** *(superseded 2026-12-22 by owner ruling in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable), overturning [OQ-GP1](#OQ-GP1); post-merge failures route to fix-forward repairs or flake quarantine, while explicit operator/mechanic-gated revert remains separate).*
- **The waiting rule for a red trunk**, with no landing cap ([Section 8.2](#82-proof-and-a-red-trunk); [OQ-GP7](#OQ-GP7)).
- **A gate that returns no verdict runs again** on the same commit, under a wait named `gate-no-verdict` whose mover is the loop.
- **The proof after a merge judges every check**, and a fixer that is closed releases the items behind it once a proof passes its checks.
- **A worker's run ends with a commit or a named obstacle** ([`D-JL11`](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)).

Step 1 (`c69d73dc`, 2026-12-03) eliminated the implicit `Decision.Workflow == nil` single-worker admission path for ordinary items: every item that names no workflow and whose seat has no other default (along with generated repairs and rebase requests, split parts, and comment items from `0bef1e71`) resolves to the tracked one-node template [`config/tillr/charters/git-lean/workflows/single-worker@v1.json`](../../config/tillr/charters/git-lean/workflows/single-worker@v1.json) via `LoadSingleWorkerWorkflow` ([`tools/tillr-drain/internal/flowgraph/workflow_defaults.go`](../../tools/tillr-drain/internal/flowgraph/workflow_defaults.go)) and `selectWorkflow` / `selectWorkflowFromStored` ([`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)), rather than running with `Decision.Workflow == nil` (designer's scope clarification, 2026-12-16; the owner may overturn it). Remaining `Decision.Workflow == nil` dispatch/settlement checks in [`tools/tillr-drain/`](../../tools/tillr-drain/) belong to paths explicitly retained until later migration steps: legacy gate-refusal/return compatibility (Steps 7 and 9), the `conflictDesignWorkflow` single-turn opt-out (Steps 8 and 9), and internal special-call dispatches (`Decision.SplitCall`, `Decision.RewriteCall`, `Decision.FilingRead`, `Decision.RepeatedUnfixed` declared in [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go) and excluded from ordinary workflow attachment in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)).

### 12.1 The item graph ledger

Every row of [the item-graph ledger](../reference/tillr-item-graphs.md#why-its-this-way), and what this design does to it.

| Row | Verdict | What changes |
| :--- | :--- | :--- |
| `D-IG1` | Kept | Templates still expand into ordinary nodes. Expansion now happens in the fog at any time, not only before dispatch |
| `D-IG2` | Amended | The outside still sees one item, one deliverable and one landing of that deliverable. The graph does not stop before the gate. The item's documents may reach the trunk ahead of it, in early landings ([early design landing](./tillr-early-design-landing.md)) |
| `D-IG3` | Kept, widened | Fixed at the claim. The policy function, and not only a planning node's proposal, transforms the fog |
| `D-IG4` | Amended | Path ids and the parent stage are kept. The depth and size caps go |
| `D-IG5` | Kept | Tracked templates and commands. The rule table is tracked and versioned the same way |
| `D-IG6` | Amended | Producer-bound inputs and checked outputs are kept. Edges gain kinds and lose their role in routing; `when_outcome` is shorthand |
| `D-IG7` | Amended | No item or child path lists. Item comments are protected even in the worker's own design document, and a rewrite has no exception |
| `D-IG8` | Amended | The item keeps one item branch and one primary worktree across sequential nodes, as a resource it acquires and that is collected and restored (`R-GP2`), while concurrent writers placed in parallel by the item's plan stage isolated per-node checkouts that join back onto the item branch (`R-GP1`, `D-GP16`). The gate and the landing are nodes and run as often as the rule table adds them, so "once at the exit" is withdrawn. What survives: a graph runs correctly with a running-agent limit of `1` |
| `D-IG9` | Amended | See [Section 4.5](#45-relation-to-the-item-graph-rulings) |
| [OQ-IG1](../reference/tillr-item-graphs.md#why-its-this-way) | Kept | One commit on the trunk for an item's deliverable, by the lander's squash |
| [OQ-IG2](../reference/tillr-item-graphs.md#why-its-this-way) | Kept | Refinement by a running node's request is row 20 |
| [OQ-IG3](../reference/tillr-item-graphs.md#why-its-this-way) | Overturned (2026-11-23) | Read-only nodes still share a checkout. The serial-writer rule, enforced by `claimParallelWithShut` in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), is overturned by [`R-GP1`](#R-GP1): the item's plan decides when writing nodes (planned pieces or dispatched children) run in parallel in per-node checkouts and join onto the item branch ([Section 3.8](#38-concurrent-writers-checkouts-and-the-join)) |
| `D-IG10` | Kept | It is a scheduling rule and sits in [Section 6](#6-scheduling) |
| `D-IG11` | Amended | A node is one act, which adds the owner question and the hoisted child. "Attempt" is not used. "Never a node" for a child session is withdrawn |
| `D-IG12` | Superseded | See [Section 9](#9-subagent-hoisting) |
| `D-IG13` | Amended | The `workflow` attribute and tracked files stand. A seat is declared by the policy, not drawn from a closed list |

### 12.2 Decisions in other documents

Each of these is an amendment owed in the document that holds the row.

| Where | Row | What this design does |
| :--- | :--- | :--- |
| [The successor function](../reference/tillr-drain-successor.md#why-its-this-way) | `D-DS1`, `D-DS6` | One transition per item per pass becomes: evaluate the function, apply its transformation |
| | `D-DS2` | Identity by attempt ordinal becomes the node's identity |
| | `D-DS4` | The `held` position and the hold vocabulary become waits |
| | `D-DS10` | Kept |
| [Planning and tiering](./tillr-planning-node-model-tiering.md) | `D-PT1` | The seat list is open, not a longer closed list |
| | `D-PT3`, `D-PT6` | Two rungs, one fix per rung and one re-plan are counts and are withdrawn. A stronger seat is named by a diagnosis |
| | `D-PT7` | Kept as a scheduling choice: whether a resumed session is compacted |
| [Designer sessions](../reference/tillr-designer-sessions.md#why-its-this-way) | `D-CD10` | "One automatic fallback" becomes row 18: each reason a session cannot resume is a stated fact |
| [The judge and the lifecycle](../reference/tillr-judge-and-lifecycle.md#return-a-design-runs-gate-refusal-to-its-own-session) | The gate refusal's return to its own session | Kept, and made the rule for every producer |
| [The gate reference](../reference/gate.md#why-its-this-way) | `D-GR21`, a contradicted check is disabled | Kept; the attribution table of [Section 8.2](#82-proof-and-a-red-trunk) follows it |
| | [OQ-GR1](../reference/gate.md#why-its-this-way), the red cap | Overturned by [OQ-GP7](#OQ-GP7) and replaced by the one waiting rule of [Section 8.2](#82-proof-and-a-red-trunk) |
| | [OQ-GR2](../reference/gate.md#why-its-this-way), new work cut from the green pointer | Kept for new work by [`D-GR24`](../reference/gate.md#why-its-this-way): a new item starts from the green pointer once its blocker's landing is proved, and a trunk fixer starts from the tip. R8 states the same |
| | `D-GR6`, automatic revert | **Overturned (2026-12-22)** by owner ruling in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) (superseding [OQ-GP1](#OQ-GP1)); automatic revert and inline bisection are removed in favor of fix-forward repairs at `HEAD` or flake quarantine |
| [The landing call](../reference/tillr-landing-call.md) | Suspend and resume by a tool result | Documents "done is a suspended tool call" for tillr |

### 12.3 Mechanisms of the drain

Each mechanism below acts on a count, a hold or a guess and has no counterpart in the model. Some are already removed from the drain.

| Mechanism | Becomes | Rule |
| :--- | :--- | :--- |
| Rewrite items, with the original held | A rewrite node at the head of the item's graph | Row 2 |
| Conflict-fix runs | A resume of the producer after a `conflict` ending | Row 11 |
| Design-conflict rows, a separate design run and landing, then a new worker | An objection, a design answer on the item branch, a resume of the objector | Row 12 |
| Re-admission when an input hash changes | Nothing. No rule reads a hash | [Section 5.2](#52-permitted-facts) |
| Second-failure routing to the design seat, then the owner | A diagnosis on an identical repeat; the owner only by a named objection | Rows 19 and 13 |
| The one-continuation rule | A resume after `refused-by-check`, uncounted | Row 5 |
| The judge bracket that swaps the lane's brief and session | A judge node with its own run and session | Row 7 |
| Item-level holds and the hold vocabulary | Waits, each with a mover | [Section 5.4](#54-waits) |
| The red cap, and the whole-queue hold while a fixer is open | The one waiting rule; proof as scheduled nodes ([OQ-GP7](#OQ-GP7)) | [Section 8.2](#82-proof-and-a-red-trunk) |
| Stale-base detection and re-staging | The take-in before every node that needs the worktree | [Section 3.7](#37-the-item-branch-and-the-latest-trunk) |
| The failover budget | A backend move, or a wait naming the backend | Rows 16 to 18 |
| One triage run per version of a request | A triage node; an unusable result returns to it | Rows 3 and 6 |
| Invalidating an in-flight workflow when the block changes | Nothing. Fixed nodes do not change, and the edit is no fact | [Section 5.2](#52-permitted-facts) |
| A stalled full-suite run marked red on its second stall | An exception; the proof resumes | [Section 8.2](#82-proof-and-a-red-trunk) |
| A blocked fixer report sent to the owner | The mechanic objects and names its next actor | [Section 8.2](#82-proof-and-a-red-trunk) |
| Classifying a run from its exit code and its log's tail | A stated ending | [Section 3.3](#33-endings) |

### 12.4 Audit findings

The catalog of drain mechanisms that act on a count, a clock or a guess, with what this design does to each. The `F-` ids are cited from code comments and other documents. Severity A can strand work or burn expensive runs; B is noise or owner load; C is harmless.

| Finding | What it is | Under this design |
| :--- | :--- | :--- |
| F-01 A | Re-admission on a whole-input hash | Gone |
| F-02 A | Second failure goes to the design seat, then the owner | Gone |
| F-03 A | First failure of any kind parks the item for the owner | Gone |
| F-04 A | Failover budget of one, then `run-infra-exhausted` | Gone |
| F-05 A | Red cap: 20 landings or 60 minutes past green | Gone |
| F-06 A | A second stall of the full suite is red and holds the queue | Gone |
| F-07 A | An in-flight workflow invalidated when the block or fence hash changes | Gone |
| F-08 A | A rewrite item per item with prose findings | Gone |
| F-09 A | One continuation for uncommitted work, then `candidate-no-op` | Gone |
| F-10 A | Attempt class inferred from an exit code and a log tail | Gone |
| F-11 A | A two-minute wall on the question index holds every item with a design document | Not covered. The question index becomes a fact source, and its failure should be an exception with a mover; that is a separate fix |
| F-12 B | One conflict-fix run, then `conflict-exhausted` | Gone |
| F-13 B | One triage run per version of a request | Gone |
| F-14 B | A gate run killed after 60 silent seconds, rerun once, then `gate-stalled` | Partly. The stall detector stays as liveness. The rerun count and the owner hold go: a stall is an exception |
| F-15 B | `candidate-record-mismatch` held for the owner | Not covered. A guard around a bug, to be fixed at its cause |
| F-16 B | A lane out of rotation, rechecked every ten minutes | Gone. The model has no lane pool ([`R-GP2`](#R-GP2), [`OQ-VO1`](./tillr-vocabulary.md#OQ-VO1)) |
| F-17 B | Recovery of claims that never launched | Partly. A claim is one transaction; the repair of unlaunched claims stays while such rows exist |
| F-18 B | The held-candidate lane state machine | Gone once item-owned worktrees land ([`R-GP2`](#R-GP2), [`D-VO5`](./tillr-vocabulary.md#decision-ledger)): an item owns its branch and worktree, so no lane slot is held by a candidate |
| F-19 B | A run convicted from before-and-after snapshots | Not covered |
| F-20 B | A rewritten trunk holds all landings for the owner | Not covered. It reaches the owner with no objection naming him, which R3 forbids; it needs its own design |
| F-21 B | Stale-base detection by a hash of the block | Gone |
| F-22 B | Prose limits park work; the criteria count goes to the owner | Gone. Findings feed the rewrite node and none routes to the owner |
| F-23 B | The whole queue held while any fixer is open | Gone |
| F-24 B | Infrastructure backoff on elapsed time | Not covered. It is pacing of exceptions and fails nothing |
| F-25 B | An unrecognized hold reads "needs a cause" and names the owner | Gone. A wait without a mover fails the table's check |
| F-26 B | Rolling cadence by landings or minutes | Inactive under this repository's strategy; not covered |
| F-27 to F-32 C | Quota probe ages, shadow-tool and cleanup timeouts, capacity limits, the compaction threshold | Not covered. None fails or re-routes work |

### 12.5 What is reused

From the built graph code:

- **Kept as they are:** the template loader, expander and check; typed template arguments; the check and record of declared outputs; the command registry and command nodes; each node's own output directory; the group that lets read-only nodes share one checkout; the wiring of an evaluator node, which becomes the judge node.
- **Kept and generalized:** the proposal transaction, which already applies one change to nodes that have not started, against the graph it read, in one write, and records refusals. It is the pattern every transformation follows. The append-only revision record is the graph's history.
- **Kept as plumbing:** the session resume built for restarts and for comment runs; the record of each document's last designer session, which design answers fork; the refs that pin a node's head; the definition package's hook shape, which carries another definition's policy function.
- **Removed when the model is built:** the implicit `Decision.Workflow == nil` single-run admission path beside the graph executor (ordinary-item defaulting and the plain-run `decision.Workflow == nil` unformatted-file check in `drain/loop.go` were removed in Step 1, `c69d73dc`; `LoadSingleWorkerWorkflow` and `allowsSingleWorkerNoChange` are part of the `single-worker@v1` graph-executor path and stay, while residual `Decision.Workflow == nil` compatibility branches for legacy gate-refusal returns, `conflictDesignWorkflow`, and internal special-call dispatches retire in Step 9); the walk that runs nodes in a fixed order until an exit condition; the hand-off from the graph's exit to the old admission path; identity by attempt; the numbered lane pool (`AvailableLanes` / `freeLanes`) and the blanket serial-writer gate (`claimParallelWithShut`).

### 12.6 What this does not cover

- **How ideas enter.** [Intake paths](./tillr-intake-paths.md) owns the doors. This design gives each door's steps a place (rows 2 and 3) and settles nothing else there.
- **The lander's internals.** A land attempt is a node; how the lander squashes, binds verdicts and normalizes authorship is unchanged and stays with [the landing principles](./landing-principles.md).
- **The fast gate's checks and budgets.** A gate run is a node; what it runs is [the gate reference](../reference/gate.md)'s.
- **Review-comment items and designer desks.** They stay separate owner-facing deliverables.
- **Spend ceilings.** A budget is a target that is shown. Nothing here enforces one.
- **A worktree's lifecycle, its bound and its collection.** [The vocabulary](./tillr-vocabulary.md#3-what-a-lane-was-and-the-worktree-as-a-resource) holds those.
- **Which session writes an answer the owner gave in a Vantage review into the document.** Vantage never writes the repository, so an agent does; which one, inside tillr, is not designed.
- **Per-file build detail.** None is given. No implementation plan is seeded by this document.

---

## 13. Migration order

The running drain keeps working at every step. Two principles order the work.

**Record first, route later.** Each act becomes a node in the record before the rule table decides anything about it. The item page shows the whole path early, and each routing rule then moves into the table alone, with the old mechanism deleted in the same item - **exception for Steps 5, 7 and 8** (designer's engineering decision, 2026-12-04, extended to Step 5 by [`D-GP29`](#D-GP29) on 2026-12-26; the owner may overturn it): because Steps 3–4 landed `graphstore` and `graphpolicy` as a shadow projection written by `recordGraphEnding` without a fog-node dispatcher claiming `KindResume`, `KindTakeIn`, `KindGateRun`, `KindLandAttempt`, or `KindDesignAnswer` nodes yet, Step 5 settles which session rule row 11 resumes in `graphpolicy` while keeping the live conflict return (`conflictFix` and `routeConflict` in `drain/conflict.go`, `restartConflicted` in `drain/conflict_restart.go`) intact, Step 7 records live gate refusals and applies rule row 9 (with `D-GP18` `TrunkMoved` `take-in` splicing) into `graphstore` while keeping the live legacy gate-refusal dispatch path (`gateBuildReturn`/`gateBuildSession`, `returnedBrief`, `handleUndeclaredAtTipGateRefusal`, and wall-cut `resumeAfterWall`/`Record.Resumed`) intact, and Step 8 routes design objections through rule row 12 (`KindDesignAnswer` -> `answered` -> `KindResume`) in `graphstore`/`graphpolicy` while keeping the live legacy design-conflict dispatch path (`conflictDesignWorkflow` in `drain/workflow_defaults.go`/`drain/plan.go`, `conflictDesignMarks` and `designRepeatOf` in `drain/desk_bridge.go`/`drain/workflow.go`/`drain/design_repeat.go`/`drain/design_unanswered.go`/`drain/split.go`) intact, so the running drain keeps working at every step; retiring all three legacy dispatch paths moves to Step 9 together with the graph-driven fog-node dispatcher cutover.

**Largest waste first.** After the base, mechanisms move in by the runs they waste. A count of runs in one store found 65 conflict-fix runs, 30 runs of 22 rewrite items and 11 judge runs through the bracket; each design conflict also discards a warm worker session and starts a new one from the trunk.

**Ahead of the policy-function migration.** Dropping lanes, attaching worktrees and execution records to items and nodes, and letting an item's plan run writers in parallel do not wait on the steps in the table below. They are five build slices, each waiting on the one before:

1. Replace fixed lane-pool scheduling with the running-agent limit (`D-VO6`).
2. Move worktree and scratch ownership onto items (`D-VO5`, `R-GP2`) - **Built.**
3. Bound idle item worktrees and scratch by count and disk budget (`D-VO10`) - **Built.**
4. Replace Observatory lane views with Running work and node-level execution records (`D-VO3`, `D-VO16`) - **Built.**
5. **Built.** Run planned parallel workflow writing nodes in per-node checkouts (`<lane-root>/<item-id>/nodes/<node-key>/worktree`, pinned at `refs/tillr/item-nodes/<item-id>/<node-key>`) with optional `WorkflowPiece.After` DAG ordering, idempotent `FencePaths` `just pack-sync` companion derivation, built-in `kind: "join"` `git merge-tree --write-tree` item-branch joins (with mechanical mirror-only conflict regeneration), and pre-Step-3 intra-item `<join-id>-reconcile` stage splicing (`R-GP1`, `D-GP16`, `D-GP17`, [`D-GP19`](#D-GP19), [`D-GP20`](#D-GP20); parallel `hoisted child` writers stay in Step 13 below).

| Step | What moves | Waits on |
| :--- | :--- | :--- |
| 1 | Every ordinary item runs on the graph executor via the one-node `single-worker@v1` template (`LoadSingleWorkerWorkflow` in `internal/flowgraph/workflow_defaults.go`, `selectWorkflow`/`selectWorkflowFromStored` in `drain/workflow_defaults.go`), deleting the implicit `Decision.Workflow == nil` single-worker selection path and the plain-run `decision.Workflow == nil` unformatted-file check in `drain/loop.go` (built in `c69d73dc`; designer's scope clarification, 2026-12-16, which the owner may overturn: `LoadSingleWorkerWorkflow` and `allowsSingleWorkerNoChange` belong to the `single-worker@v1` graph path and stay, while residual `Decision.Workflow == nil` paths for legacy gate-refusal returns, `conflictDesignWorkflow`, and internal special-call dispatches stay intact until Step 9) | nothing |
| 2 | Stated endings; exceptions logged apart from endings (built in `40f12974`: structured adapter ending resolution in `tools/tillr-run/run/ending_record.go`, closed cause validation and `node_exceptions` separation in `tools/tillr-drain/internal/statedending/ending.go` and `exceptions.go`, and `CheckEnd` objection validation in `tools/tillr/graphstore/fog.go`; companion-plan task `gp2` retired from active dispatch under [`D-GP22`](#D-GP22), designer's decision, 2026-12-22, which the owner may overturn) | step 1 |
| 3 | The policy function and the store's checks, with a table that reproduces the drain's routing. The checks are pure functions behind [the storage design's interface](./tillr-storage.md#6-the-interface-the-rest-of-tillr-sees), and from here on graph state is written only through it (built in `c4ebdc36`, with fuzz coverage in `030e5144` and `f5ac7b37`: `Evaluate` and closed `Facts`/`Wait`/`Transformation` in `tools/tillr-drain/internal/graphpolicy/policy.go`, checked `graphstore` wiring and `ImportLegacyRuns` in `tools/tillr-drain/internal/graphwire/wire.go`, `recordGraphEnding` in `tools/tillr-drain/drain/workflow.go`, and fog/policy/integration tests in `tools/tillr/graphstore/fog_test.go`, `tools/tillr-drain/internal/graphpolicy/policy_test.go`, `tools/tillr-drain/internal/graphpolicy/fuzz_test.go`, and `tools/tillr-drain/drain/policy_integration_test.go`; companion-plan task `gp3` retired from active dispatch under [`D-GP23`](#D-GP23), designer's decision, 2026-12-22, which the owner may overturn) | step 2 |
| 4 | Take-in, gate run and land attempt recorded as nodes (built in `9804d710`, with same-call applied-graph take-in scheduling in `030e5144`: `Facts.TrunkMoved`, `needsTakeIn`, `scheduleTakeIns`, and rule rows 4 and 8 in `tools/tillr-drain/internal/graphpolicy/policy.go`; `Execution` and `Writer.Execute` attaching `graphstore.NoteSegment` execution data and validated closed-list endings in `tools/tillr-drain/internal/graphwire/wire.go`; and tests `TestTakeInScheduledBeforeReadyNodeWhenTrunkMoved`, `TestTakeInNotScheduledWhenTrunkStillOrNotReady`, `TestTakeInCoversNodesTheSameCallAdds` in `tools/tillr-drain/internal/graphpolicy/policy_test.go` and `TestTakeInGateLandNodes` in `tools/tillr-drain/drain/policy_integration_test.go`; live fog-node dispatch of `KindTakeIn`, `KindGateRun`, and `KindLandAttempt` remains in Step 9 / `gp9a`; companion-plan task `gp4` retired from active dispatch under [`D-GP24`](#D-GP24), designer's decision, 2026-12-22, which the owner may overturn) | step 3 |
| 5 | Rule row 11 resumes [the session that last wrote the conflicting paths](#row-11-writer) after a landing or take-in conflict. The live conflict return stays until Step 9's fog-node dispatcher cutover ([`D-GP29`](#D-GP29), designer's decision, 2026-12-26; the owner may overturn it) | step 4 |
| 6 | Seed prose rewrites as policy nodes and persist the definition in force separately from trunk sync. Live rewrite dispatch and item-branch commit proof follow in Step 9 | step 4 |
| 7 | A gate refusal records as a `gate run` node and routes via rule row 9 to a `resume` node (with `D-GP18` `TrunkMoved` `take-in` splicing); legacy gate-refusal dispatch stays live until Step 9's fog-node dispatcher cutover (built in `1ad5d6a0`: `Candidate.TrunkMoved` in `tools/tillr-drain/internal/judgesettle/candidate.go`, `Loop.handleUndeclaredAtTipGateRefusal` setting `candidate.TrunkMoved = true` in `tools/tillr-drain/drain/trunk.go`, `Loop.refuse` calling `graphwire.Writer.RecordGateRefusal` in `tools/tillr-drain/drain/refusal.go`, `Writer.RecordGateRefusal` in `tools/tillr-drain/internal/graphwire/wire.go`, rule rows 5, 6, and 9 plus `scheduleTakeIns` (`R8`) in `tools/tillr-drain/internal/graphpolicy/policy.go`, and tests `TestGateRefusalPolicyRow9`, `TestGateRefusalPolicyRow9UndeclaredAtTip`, `TestRefusalReturnsAreUncountedAcrossCycles`, and `TestGateRefusalWithTrunkMovedSplicesTakeInAheadOfResume` in `tools/tillr-drain/drain/gate_refusal_row9_test.go` and `tools/tillr-drain/internal/graphpolicy/refusal_return_test.go`; live fog-node dispatch and legacy gate-refusal dispatch retirement remain in Step 9 / `gp9a` and `gp9b`; companion-plan task `gp7` retired from active dispatch under [`D-GP25`](#D-GP25), designer's decision, 2026-12-22, which the owner may overturn) | step 4 |
| 8 | A design-bound objection routes via rule row 12 to a `design answer` node on the item branch (forking the document's last designer session) and back via `resume` of the objector; legacy design-conflict dispatch stays live until Step 9's fog-node dispatcher cutover (designer's engineering decision, 2026-12-04; the owner may overturn it) | step 6 |
| 9 | Delivered in ordered slices (designer's engineering decision, 2026-12-06; the owner may overturn it): (a) backend move and identical-repeat diagnosis policy rows (rows 16–19); (b) graph-driven fog-node dispatcher cutover beside legacy paths (claiming fog `rewrite`, `resume`, `take-in`, `gate run`, `land attempt`, `design answer`, and `backend move` nodes, with live item-branch rewrite commit proof), built in the five parts of [`D-GP32`](#D-GP32), the last of which moves every item in progress onto the dispatcher before slice (c) deletes anything; then per-subsystem retirement of (c) legacy gate-refusal dispatch (`gateBuildReturn`/`gateBuildSession`/`returnedBrief`/`handleUndeclaredAtTipGateRefusal`), (d) legacy design-conflict dispatch (`conflictDesignWorkflow`/`conflictDesignMarks`/`designRepeatOf`), (e) the legacy conflict return (`conflictFix` and the producer-return part of `routeConflict`) and legacy count caps (`Record.Resumed`, `unreadReportRepeats`, `conflictCycle`, gate-stall rerun/second-stall holds, prose criteria-count and single-triage caps, `FleetRecurrenceThreshold`, `nextAttempt`), (f) whole-input hash re-admission and block-hash stale-base paths, and (g) legacy hold-vocabulary and failover-budget paths | steps 5, 7, 8 |
| 10 | The judge and triage are nodes | step 4 |
| 11 | The item page draws the graph | step 4 |
| 12 | Delivered in five ordered slices ([`D-GP21`](#D-GP21), designer's engineering decision, 2026-12-06; the owner may overturn it): (a) `tools/tillr/graphstore` queue-graph nodes (`proof`, `queue-plan`, revert `land-attempt`) and typed trunk facts (`trunk-green`, `trunk-red`, `trunk-check-disabled`, `owner-release`); (b) full-proof scheduling in `tools/tillr-drain` with `no-verdict` resumable exceptions; (c) one deduplicated mechanic filed and linked for each check a full proof finds red ([`D-GP27`](#D-GP27)); (d) waiting rule and `pass-inherited` reading `graphstore` trunk facts, then deletion of the red cap ([`D-GP31`](#D-GP31)); and (e) the trunk panel in `tools/tillr-view`. The waiting rule is built ahead of this step, as a drain rule | step 4 |
| 13 | Observed children for pi, then dispatched children | step 3 |
| 14 | The cut; a question and its documents land ahead of the item; the owner question node, its surface and the answer's return | step 8, [early design landing](./tillr-early-design-landing.md) |
| 15 | The queue planner | step 9 |
| 16 | **Retired by [`D-TS12`](./tillr-storage.md#D-TS12).** The storage interface stays on today's multi-process SQLite record behind `graphstore`; the formerly staged one-writer and per-item-log replacements are not scheduled. | step 3 |
| 17 | Every design answer's documents land when it ends | step 14 |

**State that already exists.** Runs recorded before step 3 are imported as done nodes, one per run in order, with endings mapped from their records and marked as imported. An imported ending with no successor is answered by the rule table like any other, so items parked under the drain's holds resume; the running-agent limit bounds how fast. A session that no longer exists becomes a backend move by row 18.
---

## 14. Risks

| Risk | What is done about it |
| :--- | :--- |
| **A chain that never repeats and never objects** runs without limit | Shown at the top of "draining", which is ordered by spend; the owner can object at any time. There is no spend target. See [Section 7](#7-what-stops-repetition) and [OQ-GP3](#OQ-GP3) |
| **Resumed sessions grow** until each turn is expensive | The scheduler may compact before a resume; a diagnosis may name a fresh start on a stronger seat. Cost is recorded per node, so the growth is visible |
| **The rule table becomes a second program** as rows accumulate | Every row has a fixture, rows may not overlap, and a row can read only the graph and the listed facts. A row that needs a new fact is a design change |
| **Adapters that cannot state an ending** leave everything `missing-output` | The first slice keeps the report footer as one source of the ending record for each adapter, replaced adapter by adapter |
| **A design answer on a branch conflicts at landing** with another item's | It is routed to the design session, and its objection adds the dependency. The queue planner exists for the cases worth preventing |
| **The waiting rule is only as good as each check's declared inputs** | Missing or whole-tree input declarations do not establish that a specific candidate is affected; use candidate-specific gate evidence |
| **A revert removes a landing that was right**, because a check is wrong | Nothing reverts automatically. An explicit revert lands only when the failing check passes with it |
| **Hoisting changes fork behavior** and a pi upgrade breaks the reader | Observed nodes degrade to "not recorded" for that run; nothing routes on them |
| **Migration releases every parked item at once** | The running-agent limit bounds it, and the release is the point: those items were parked by the mechanisms being removed |

---

## Decision Ledger

The `OQ-GP` and `R-GP` rows are owner rulings, except [OQ-GP2](#OQ-GP2), which was closed without one, and [OQ-GP8](#OQ-GP8), which was closed as a designer's decision under the open-question gate. The `D-GP` rows are the designer's engineering decisions, made so that the design is complete; the owner may overturn any of them, and by [`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21) they may be built on meanwhile. The Built column is read from the tree.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-GP1` | An item has one graph for its life, and every act on it is a node. "Attempt" is not used. **Rejected:** a new graph for each attempt chosen by the last one's cause, which keeps the gate and the landing outside the graph and throws finished nodes away at each reset. | 2026-11-17 | [Section 3](#3-the-model) | - |
| `D-GP2` | A node is in fog, then fixed at its claim, then done at its ending. Liveness bookkeeping is never fixed while it runs. **Rejected:** fixing a node only when it emits output, which leaves a window in which a running process can have its definition changed. | 2026-11-17 | [Section 3.2](#32-what-is-fixed-and-when) | - |
| `D-GP3` | An exception resumes the same node and is logged; an event adds nodes. A process that ends by itself and states nothing is an event. **Rejected:** a node for each interruption, which fills the path with noise the owner ruled out. | 2026-11-17 | [Section 3.6](#36-events-and-exceptions) | - |
| `D-GP4` | "Read" means recorded as a premise, and the store checks premises in the write that applies a change. **Rejected:** treating everything a process loaded as read, which cannot be known and would freeze the whole graph. | 2026-11-17 | [Section 4.1](#41-premises) | - |
| `D-GP5` | All routing is one pure function per definition, returning a transformation and waits. Waits are derived and never stored. **Rejected:** conditions on edges, which hide routing in templates and need a second language. | 2026-11-17 | [Section 5](#5-the-policy-function) | - |
| `D-GP6` | Scheduling is apart from policy. A node names a seat; seats are declared in the backend policy; no rungs. **Rejected:** a model or backend field on a node, which breaks one-edit provider changes. | 2026-11-17 | [Section 6](#6-scheduling) | - |
| `D-GP7` | The gate, the judge and the landing are nodes. The lander stays the one program that moves the trunk. **Rejected:** keeping them as a bracket at the graph's exit, which is why refusals and conflicts have no producer to return to. | 2026-11-17 | [Section 3.1](#31-node-kinds) | - |
| `D-GP8` | Every node that needs the worktree starts on the latest trunk, by a take-in that is itself a node. A conflict is routed, never forced. **Rejected:** taking the trunk in whenever it moves, which is a trigger. **Amended on 2026-11-21 by the owner's ruling recorded as [gate reference `D-GR24`](../reference/gate.md#why-its-this-way):** the first node of a new item starts on the last proved trunk commit, after its blocker's landing is proved, and a trunk fixer's starts on the tip. Whether a later node's take-in brings in the latest trunk or the last proved commit is not in the owner's words; the designer keeps the latest trunk as proposed and the owner may overturn it. | 2026-11-17 | [Section 3.7](#37-the-item-branch-and-the-latest-trunk) | - |
| `D-GP9` | Definition edits are committed on the item branch, and the worker resumes from them there; the definition in force is the latest revision recorded in the graph; design answers and triage may revise a definition. **Amended:** no path list is required, and this is not permission for a worker to edit an item comment. A copy of a document may land ahead of the item. **Rejected:** cutting a new worker from the trunk after a design lands by itself, which is the source of stale workers. | 2026-11-17 | [Section 3.7](#37-the-item-branch-and-the-latest-trunk) | - |
| `D-GP10` | An objection is the one ending that changes the actor, and it names the next one. The owner is named only with a written question. **Rejected:** any default mover. | 2026-11-17 | [Section 3.3](#33-endings) | - |
| `D-GP11` | An identical repeat, by cause and evidence key against the whole chain, is answered by a diagnosis that must change something. **Rejected:** comparing only to the previous ending, which a two-step alternation defeats. **Applied by [`OQ-GP8`](#OQ-GP8)** to heavy-red attribution and trunk fixers through two separate rules, both unbuilt: [`D-HRA1`](./heavy-red-attribution-and-fixer-dedup.md#D-HRA1) reuses a recorded attribution across trunk commits when its normalized failure evidence matches, and [`D-HRA2`](./heavy-red-attribution-and-fixer-dedup.md#D-HRA2) keeps one fixer per attributed culprit commit, keyed by the observed red trunk SHA only when no culprit is attributed. | 2026-11-17 | [Section 7](#7-what-stops-repetition) | Partly: the drain compares an ending with every earlier ending of the item (`repeatedEnding`). No diagnosis node |
| `D-GP12` | A sub-agent tillr can see is a node within its parent: observed when tillr only recorded it, dispatched when tillr started it. A child's scope is inside its parent's. **Rejected:** ending the parent's node at every spawn and resuming it after, which is purer and pays a suspend and a resume for every child. | 2026-11-17 | [Section 9](#9-subagent-hoisting) | - |
| `D-GP13` | The queue planner owns one class of inter-item edge and the rank. Its edges constrain only future claims. It runs on events that cross items. **Rejected:** a planner that may pause or re-plan running work. | 2026-11-17 | [Section 8.1](#81-the-queue-planner) | - |
| `D-GP14` | Only an ended proof makes the trunk red. A candidate wait requires evidence of changed inputs to a failing check that the candidate does not fix. Ordinary dispatch and landing continue independently of heavy proof. **Rejected:** the red cap, which holds on elapsed time and on "unproven"; and no rule at all, which lets changes land into a failing check's inputs. The waiting rule is the owner's as [OQ-GP7](#OQ-GP7). | 2026-11-17 | [Section 8.2](#82-proof-and-a-red-trunk) | Partly: the waiting rule, as a drain rule. No proof nodes |
| `D-GP15` | Migration records each act as a node before the rule table routes it, and moves mechanisms in by the runs they waste. **Rejected:** building the whole model beside the drain and switching over. | 2026-11-17 | [Section 13](#13-migration-order) | - |
| `D-GP16` | **Designer's decision; the owner may overturn this.** When an item's plan places two or more writing nodes in parallel ([`R-GP1`](#R-GP1)), each concurrent writer stages an isolated checkout at `<lane-root>/<item-id>/nodes/<node-key>/worktree` on branch `tillr/<scope>-nodes/<item-key>/<node-key>` (with node scratch at `<lane-root>/<item-id>/nodes/<node-key>/scratch/<run-id>` counted against [`D-VO10`](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it)) cut from their shared item-branch frontier commit `<base>`, commits to a pinned node ref under the disjoint prefix `refs/tillr/item-nodes/<item-id>/<node-key>` (fallback `refs/tillr/item-nodes-long/<sha256>`, amended by [`D-GP19`](#D-GP19) so it never collides with `refs/tillr/items/<item-id>`), and reconverges at an explicit `join` stage that three-way merges (`git merge-tree --write-tree`) the completed sibling trees onto the item branch in deterministic graph order and deletes the per-node checkouts once joined. **Rejected:** sharing one working tree across concurrent writers, which races on the Git index; pinning beneath `refs/tillr/items/<item-id>` or `refs/heads/tillr/<scope>/<item-id>`, which Git forbids as a D/F ref collision; and creating a separate queue item per parallel piece, which breaks one-item-one-deliverable (`D-IG2`). | 2026-11-23, amended 2026-11-27 | [Section 3.8](#38-concurrent-writers-checkouts-and-the-join) | Yes (Slice 5) |
| `D-GP17` | **Designer's decision; the owner may overturn this.** When `join` hits overlapping edits that `git merge-tree --write-tree` cannot merge cleanly, `join` records `<base>`, every sibling node's id and pinned commit SHA on `refs/tillr/item-nodes/<item-id>/<node-key>`, and the conflicting paths (discarding neither writer's commit), and routes to an intra-item conflict-reconcile writer node on the primary item worktree before `verify`, `judge` and `gate run` - spliced directly onto the workflow graph as `<join-id>-reconcile` ahead of Step 3 per [`D-GP19`](#D-GP19), and added by rule row 28 once the policy function lands (with `plan-wrong:` objections returning to `plan`/`design` and identical repeats routing to `design` under `D-GP11`). **Rejected:** auto-picking one sibling's edit or discarding a sibling commit; and sending a first intra-item join conflict straight to the owner (`R3`). | 2026-11-23, amended 2026-11-27 | [Section 3.8](#38-concurrent-writers-checkouts-and-the-join), [Section 5.3](#53-the-starting-rule-table) | Yes (Slice 5; rule row 28 awaits Step 3) |
| <a id="D-GP18"></a>`D-GP18` | **Designer's decision, from a filed request; the owner may overturn this.** A candidate that started on the last proved commit is gated with its own tree's checks, as built; that is not changed. When a gate refusal names a failing check the trunk tip no longer declares, the refusal opens by saying the trunk has removed the check since the run's base and that this is not a defect in the change, the lane is taken onto the tip, and no fixer is filed. Failing checks still declared at the tip stay the candidate's and are named apart. **Rejected:** starting a new item on the tip, which contradicts the owner's ruling in `D-GR24`; holding a new item until the tip is proved, which treats an unproved trunk as red (R10); gating with the tip's check set or dropping the absent check's failure and landing, which gives a verdict that does not cover what it ran; and changing the text alone, which leaves the next gate run to fail the same check on the same base. | 2026-11-25 | [Section 3.7](#37-the-item-branch-and-the-latest-trunk) | - |
| <a id="D-GP19"></a>`D-GP19` | **Designer's decision answering the Slice 5 conflict against a filed request (not an owner ruling; the owner may overturn this).** Settles the pre-migration workflow, ref and drain interfaces for Slice 5 of [Section 13](#13-migration-order) ([`D-VO19`](./tillr-vocabulary.md#D-VO19)): (1) concurrent writer pins use `NodePinRef` at `refs/tillr/item-nodes/<item-id>/<node-key>` (fallback `refs/tillr/item-nodes-long/<sha256>`) and worktree branches use `NodeLaneBranch` at `tillr/<scope>-nodes/<item-key>/<node-key>` with single-component `NodeKey(nodeID)` (`<sanitized>-<sha256[:8]>`), excused in `LanderRef` and `loopPlaces`, retained in `sweepRefs`, protected while active in `collectIdleWorktrees`, and counted in `worktreebudget.MeasureLaneRoot`; (2) `WorkflowPiece` adds optional `after` (`*[]string`) where omitted `after` preserves sequential list-order piece edges in `repeat: "pieces"` (`build-pieces@v1`, `planned-build@v1`) with no `join`, explicit `"after": []` / `"after": ["<piece-id>", ...]` declares DAG/parallel piece edges, and `expandWorkflow` (plus `replaceProposalGraph`) synthesizes a `kind: "join"` stage (`access: "write"`, no `seat` or `command_ref`, accepted by `DecodeWorkflow` and `lint_workflow`) across unordered `"write"` fan-outs; (3) `hoisted child` writers stay in Step 13 (`rg -n 'hoisted' tools/tillr-drain/` returns nothing today), while `tillr-drain` executes `kind: "join"` in-process (`git merge-tree --write-tree --merge-base=<base>` + `git commit-tree -p <base>` with the repository's configured Git identity and `Trunk.Squash`-format combined commit message, excluded from `evaluatorCandidate`'s agent-session writer list), recording `node_runs.outcome = 'passed'` on clean merge or `'handled-fail'` on overlap while splicing `<join-id>-reconcile` (`seat: "build"`, union `write_scope`) via `graph_revisions` + `drain.graph-changed` (or routing an identical repeat join-conflict key to `design`). Supplemented by [`D-GP20`](#D-GP20). **Rejected:** moving shipped `ItemPinRef` off `refs/tillr/items/<item-id>`; treating `pieces` without `after` as unordered parallel writers; externalizing `join` into `config/tillr/commands.json`; or holding Slice 5 on Steps 2, 3 and 13. | 2026-11-27, designer | [Section 3.8](#38-concurrent-writers-checkouts-and-the-join), [Section 13](#13-migration-order) | Yes (Slice 5) |
| <a id="D-GP20"></a>`D-GP20` | **Designer's decision from an operator retry instruction and Slice 5 `write_scope` conflicts against a filed request (not an owner ruling; the owner may overturn this).** Settles `just pack-sync` `write_scope` derivation, companion test scopes, and `join` mirror-conflict handling for Slice 5 ([`D-VO20`](./tillr-vocabulary.md#D-VO20)): (1) while the pre-Slice-5 deployed loop built from `refs/tillr/green` executes Slice 5's own `planned-build@v1` graph (`rg -n 'support-revision\|config/tillr/workflows' tools/tillr-drain/workflow/` returns nothing today), every writing piece in `args.pieces` that edits `tools/tillr*`, `config/tillr/workflows/`, or `yolo-packs/tillr/` must explicitly include `"tools/tillr/buildstamp/support-revision"` and `"yolo-packs/tillr/"` in its `write_scope`, whichever piece edits `FencePaths` must include both `"tools/tillr-drain/drain/fence_test.go"` and `"tools/tillr-drain/drain/observability_test.go"` (or `"tools/tillr-drain/drain/"`) in its `write_scope`, and `tools/tillr-drain` edits keep `TestArchitecture` in `tools/tillr-drain/architecture_test.go` green (`drainAllowlist` and `checkLoopCeiling`: new non-test domain `.go` files go in `tools/tillr-drain/workflow/` or `tools/tillr-drain/internal/<pkg>/` with a `// tillr-arch` `doc.go`, with only existing `drainAllowlist` files, `*_test.go`, or thin `*_aliases.go` / `*_bridge.go` wrappers in `tools/tillr-drain/drain/`); (2) in Slice 5, `FencePaths` (`tools/tillr-drain/workflow/workflow.go`) idempotently derives `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision` from `tools/tillr/buildstamp/support-revision` before `tillrModule` (without widening into `tools/tillr/`), derives `yolo-packs/tillr/files/local/share/tillr/workflows/`, `tools/tillr/buildstamp/support-revision` and `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision` from `config/tillr/workflows*`, and derives `tools/tillr/buildstamp/support-revision` and `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision` alongside existing companions for `tillrModule` (`tools/tillr*` other than `tillrDocsTest` and `support-revision`) and `yolo-packs/tillr/programs*` - updating both `TestFencePathsDeriveTheGateCompanions` in `tools/tillr-drain/drain/fence_test.go` and `TestStagingKeepsEachRunsBriefFenceAndBaseSHAAfterTheLaneMovesOn` (`wantFence` and `wantMoved`) in `tools/tillr-drain/drain/observability_test.go`; (3) `join` filters `git merge-tree --write-tree` `CONFLICT` lines with `boundary.FilterMirrorConflictReports`, resets mirror-only conflicts (`len(nonMirror) == 0`) to `<base>` (`restorePackMirrorPaths`), and runs `boundary.StagePackMirror` on the primary item worktree (when `HasPackManifest` holds) before writing the single-parent joined commit across two or more changed siblings, omitting generated mirror markers (`skipPackMirror = true`) on genuine `<join-id>-reconcile` conflicts. **Rejected:** omitting `pack-sync` in piece runs; splitting `FencePaths` edits from `observability_test.go`'s staged `fence.txt` assertions across separate piece `write_scope`s; letting `support-revision` fall into `tillrModule` and break `FencePaths` idempotence; or splicing `<join-id>-reconcile` on generated `support-revision` / pack-mirror conflicts. | 2026-11-27, designer | [Section 3.8](#38-concurrent-writers-checkouts-and-the-join), [Section 13](#13-migration-order) | Yes (Slice 5) |
| `D-GP21` | **Designer's decision, from a filed request (not an owner ruling; the owner may overturn this).** Specifies the concrete queue-graph storage schema behind `tools/tillr/graphstore.Store` and splits Step 12 into five ordered build slices (`gp12a`–`gp12e`), staying within settled owner rulings [`OQ-GP1`](#OQ-GP1) and [`OQ-GP7`](#OQ-GP7) and designer decision `D-GP14`: (1) `gs_queue_nodes` (`QueueNode` envelope + `TransformQueue`/`ClaimQueueNode`/`EndQueueNode`/`NoteQueueNode`, surfaced on `ReadQueue`) storing queue-graph `KindProof` (`ProofSpec` in `"full"` or `"bisect"` mode), `KindQueuePlan`, and revert `KindLandAttempt` (`RevertSpec`) under the fog-of-war invariant; (2) `KindProof` closed endings `green` and `red` with check outputs, while `no-verdict` is refused as an ending (check 8) and recorded as a `NoteException` so the same node resumes from remembered `NoteProgress` check results; (3) typed `gs_facts` trunk-fact records (`trunk-green`, `trunk-red` with `pending`/`attributed`/`wrong-judge`/`cleared` and remedy fields, `trunk-check-disabled`, `owner-release`); and (4) model-free revert as a queue-graph `KindLandAttempt` (`landed`/`conflict`/`refused`) triggering rule row 22 on `landed` and filing a deduplicated remedy-ranked mechanic item on `conflict`/`refused` or `wrong-judge`. **Part (4) is replaced by [`D-GP27`](#D-GP27) (2026-12-26).** **Rejected:** storing proof runs as synthetic item graphs under a dummy `item_id`, which pollutes item fog checks and `ListReadyNodes`; recording `no-verdict` as a terminal ending, which contradicts [Section 3.3](#33-endings) and [Section 8.2](#82-proof-and-a-red-trunk); or keeping Step 12 as a single five-package task. | 2026-12-06, designer | [Section 3.1](#31-node-kinds), [Section 8.2](#82-proof-and-a-red-trunk), [Section 13](#13-migration-order) | - |
| <a id="D-GP22"></a>`D-GP22` | **Designer's decision; the owner may overturn it.** Retire companion-plan task `gp2` (`item-tillr-graph-is-the-path-gp2`) from active dispatch in [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md#task-gp2-record-stated-node-endings-and-separate-exception-logging-from-endings) via `- **Cancelled by ruling:**` because all three criteria (`c1`–`c3`) of [Section 13](#13-migration-order) Step 2 already landed on trunk in `40f12974` (structured adapter ending resolution in `tools/tillr-run/run/ending_record.go`, closed cause validation and `node_exceptions` separation in `tools/tillr-drain/internal/statedending/ending.go` and `exceptions.go`, `CheckEnd` objection validation in `tools/tillr/graphstore/fog.go`, and unit/drain coverage in `ending_record_test.go`, `ending_test.go`, `stated_ending_test.go`, and `exception_record_test.go`), answering `conflict-run-item-tillr-graph-is-the-path-gp2-a4-n1` (where the resumed worker session exposed no `no_change` tool) without dispatching a no-op build. **Rejected:** leaving `gp2` active under `## Tasks` expecting a `no_change` close on sessions that do not expose a `no_change` tool and re-queuing a no-op build whenever the store syncs fresh, or deleting the `### Task gp2` heading, which drops the task's identity from the plan. | 2026-12-22, designer | [Section 13](#13-migration-order) (Step 2) | Built (`40f12974`) |
| <a id="D-GP23"></a>`D-GP23` | **Designer's decision; the owner may overturn it.** Retire companion-plan task `gp3` (`item-tillr-graph-is-the-path-gp3`) from active dispatch in [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md#task-gp3-wire-the-pure-policy-function-and-toolstillrgraphstore-fog-of-war-checks-into-the-drain) via `- **Cancelled by ruling:**` because all three criteria (`c1`–`c3`) of [Section 13](#13-migration-order) Step 3 already landed on trunk in `c4ebdc36` (with fuzz coverage in `030e5144` and `f5ac7b37`): pure, total, idempotent `Evaluate(g graphstore.Graph, f Facts) (Transformation, []Wait)` with closed `Facts`/`FactKinds`/`ForbiddenFacts`/`CheckFactNames` and mover-named `Wait` in `tools/tillr-drain/internal/graphpolicy/policy.go` (isolated from `internal/policy`, with `// tillr-arch:` header in `doc.go`), checked `tools/tillr/graphstore` wiring (`Writer`, `Policy`, `Record`, `Apply`, `ReadGraph`, `ImportLegacyRuns`) in `tools/tillr-drain/internal/graphwire/wire.go` called by `recordGraphEnding` in `tools/tillr-drain/drain/workflow.go`, and test coverage in `tools/tillr/graphstore/fog_test.go`, `tools/tillr-drain/internal/graphpolicy/policy_test.go`, `tools/tillr-drain/internal/graphpolicy/fuzz_test.go`, and `tools/tillr-drain/drain/policy_integration_test.go`, answering `conflict-run-item-tillr-graph-is-the-path-gp3-a1-n1` without dispatching a no-op build. **Rejected:** leaving `gp3` active under `## Tasks` expecting a worker to commit an empty or redundant change on a clean worktree, or deleting the `### Task gp3` heading, which drops the task's identity from the plan. | 2026-12-22, designer | [Section 13](#13-migration-order) (Step 3) | Built (`c4ebdc36`) |
| <a id="D-GP24"></a>`D-GP24` | **Designer's decision; the owner may overturn it.** Retire companion-plan task `gp4` (`item-tillr-graph-is-the-path-gp4`) from active dispatch in [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md#task-gp4-record-take-in-gate-run-and-land-attempt-as-graph-nodes) via `- **Cancelled by ruling:**` because all three criteria (`c1`–`c3`) of [Section 13](#13-migration-order) Step 4 already landed on trunk in `9804d710` (with same-call applied-graph take-in scheduling in `030e5144`): `Facts.TrunkMoved`, `needsTakeIn`, `scheduleTakeIns`, and rule rows 4 and 8 in `tools/tillr-drain/internal/graphpolicy/policy.go`; `Execution` and `Writer.Execute` claiming fog `KindTakeIn`, `KindGateRun`, and `KindLandAttempt` nodes, attaching `graphstore.NoteSegment` execution data per `R-GP1`, and ending them with validated closed-list causes (`clean`/`conflict`, `pass`/`refused`, `landed`/`conflict`) in `tools/tillr-drain/internal/graphwire/wire.go`; and test coverage in `tools/tillr-drain/internal/graphpolicy/policy_test.go` (`TestTakeInScheduledBeforeReadyNodeWhenTrunkMoved`, `TestTakeInNotScheduledWhenTrunkStillOrNotReady`, `TestTakeInCoversNodesTheSameCallAdds`) and `tools/tillr-drain/drain/policy_integration_test.go` (`TestTakeInGateLandNodes`), answering `conflict-run-item-tillr-graph-is-the-path-gp4-a1-n1` without dispatching a no-op build (while live fog-node claiming and dispatch of `KindTakeIn`, `KindGateRun`, and `KindLandAttempt` stay scoped to Step 9 / `gp9a` per the [Section 13](#13-migration-order) preamble). **Rejected:** leaving `gp4` active under `## Tasks` expecting a worker to commit an empty or redundant change on a clean worktree, pulling Step 9's live fog-node dispatcher cutover (`gp9a`) forward into `gp4`, or deleting the `### Task gp4` heading, which drops the task's identity from the plan. | 2026-12-22, designer | [Section 13](#13-migration-order) (Step 4) | Built (`9804d710`) |
| <a id="D-GP25"></a>`D-GP25` | **Designer's decision; the owner may overturn it.** Retire companion-plan task `gp7` (`item-tillr-graph-is-the-path-gp7`) from active dispatch in [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md#task-gp7-route-gate-refusals-back-to-the-producer-via-policy-rule-row-9-and-retire-legacy-refusal-routing) via `- **Cancelled by ruling:**` because all three criteria (`c1`–`c3`) of the scoped [Section 13](#13-migration-order) Step 7 task already landed on trunk in `1ad5d6a0`: `Candidate.TrunkMoved` in `tools/tillr-drain/internal/judgesettle/candidate.go`; `Loop.handleUndeclaredAtTipGateRefusal` setting `candidate.TrunkMoved = true` on the `D-GP18` path in `tools/tillr-drain/drain/trunk.go`; `Loop.refuse` calling `graphwire.Writer.RecordGateRefusal` on `RefusalGate` in `tools/tillr-drain/drain/refusal.go`; `Writer.RecordGateRefusal` claiming the fog `KindGateRun` node with `refused` evidence and applying `graphpolicy.Facts{TrunkMoved: trunkMoved}` in `tools/tillr-drain/internal/graphwire/wire.go`; uncounted rule row 9 (alongside rows 5 and 6) and `R8` `scheduleTakeIns` in `tools/tillr-drain/internal/graphpolicy/policy.go`; the live legacy gate-refusal dispatch path (`gateBuildReturn`/`gateBuildSession` in `tools/tillr-drain/drain/worker_session.go`, `returnedBrief` in `tools/tillr-drain/drain/returned.go`, `handleUndeclaredAtTipGateRefusal` in `tools/tillr-drain/drain/trunk.go`, and `resumeAfterWall`/`continuationStarted` in `tools/tillr-drain/drain/loop.go` and `tools/tillr-drain/drain/commit_continuation.go`) kept intact while `graphstore` remains a shadow projection; and test coverage in `tools/tillr-drain/drain/gate_refusal_row9_test.go` (`TestGateRefusalPolicyRow9`, `TestGateRefusalPolicyRow9UndeclaredAtTip`) and `tools/tillr-drain/internal/graphpolicy/refusal_return_test.go` (`TestRefusalReturnsAreUncountedAcrossCycles`, `TestGateRefusalWithTrunkMovedSplicesTakeInAheadOfResume`), answering `conflict-run-item-tillr-graph-is-the-path-gp7-a1-n1` without dispatching a no-op build (while live fog-node dispatch and retirement of the legacy gate-refusal dispatch path stay scoped to Step 9 / `gp9a` and `gp9b`). **Rejected:** leaving `gp7` active under `## Tasks` expecting a worker to commit an empty or redundant change on a clean worktree, pulling Step 9's fog-node dispatcher cutover (`gp9a`) or legacy gate-refusal retirement (`gp9b`) forward into `gp7`, or deleting the `### Task gp7` heading, which drops the task's identity from the plan. | 2026-12-22, designer | [Section 13](#13-migration-order) (Step 7) | Built (`1ad5d6a0`) |
| `D-GP28` | **Designer's decision; the owner may overturn it.** Answers `conflict-run-item-tillr-graph-is-the-path-gp13-a1-n2`, `conflict-run-item-tillr-graph-is-the-path-gp13-a11-n2` on how to get the capture, and `conflict-run-item-tillr-graph-is-the-path-gp13-a13-n2` on scope, `Execute` wiring, guard precision, and test placement. Names the L2 reader interface that [`D-GP26`](#D-GP26) requires, for pi only. Child files are keyed by the parent run's own `PI_SUBAGENTS_TEMP_ROOT`; the existing reader in `tools/tillr-run/run/progress.go` turns them into `run.child-session` events; and it counts as verified when a test reads files that a real `pi-subagents` run on a scripted model wrote. Only then does `graphwire` write observed nodes, between the claim and the end of their parent in both `Writer.Record` and `Writer.Execute` (skipping command kinds in `commandNames`, because `fogdispatch.Run` also completes policy-added agent nodes through `Execute`), opening the store with the parent's seat declared. Observed-child guards match `Kind == KindHoistedChild && !Dispatched` (preserving L3 dispatched children) and check both `Add` and `Replace` inputs in `validateTransform`. `tools/tillr-view` rendering and tests for `"children: cannot be known"` already landed on trunk (`e1cb8182`), so `gp13` does not edit `tools/tillr-view/` and stays one `build` task with `TestObservedChildNodes` in `tools/tillr-drain/drain/observed_child_test.go`. L3 stays deferred. **Rejected:** a tillr run ID written by `pi-subagents`, claiming the parent at its start ahead of Step 9, verification by reading source, a capture from a paid model, skipping `Writer.Execute` as command-only, and splitting `gp13` after Step 4 already landed on trunk. | 2026-12-26, amended 2026-12-27, designer | [Section 9](#9-subagent-hoisting) | - |
| <a id="D-GP26"></a>`D-GP26` | **Owner ruling (2026-12-26).** Retire `gp12b`'s bisection and historical attribution criteria. Keep its full-proof scheduling as the proof-only prerequisite; dependents name that prerequisite, not bisection. Require a verified L2 reader interface before hoisting. Defer L3 job-provider routing until verified. | 2026-12-26, owner | [Section 8.2](#82-proof-and-a-red-trunk), [Section 9](#9-subagent-hoisting), [Section 13](#13-migration-order) | Retired / deferred in companion plan |
| `D-GP27` | **Designer's decision; the owner may overturn it.** Answers the `gp12c` definition conflict. A full proof that ends red files one mechanic per failing check at the tip and links it on `trunk-red`, without waiting for an attribution. This replaces part (4) of [`D-GP21`](#D-GP21) (the automatic revert `land-attempt` and the `wrong-judge` trigger), which depended on the automatic revert that [`OQ-GP1`](#decision-ledger) records as removed on 2026-12-22 and on the attribution retired by [`D-GP26`](#D-GP26). `gp12c` keeps its place and is cut to this filing; `gp12d`, `gp12e` and `gp12f` name the mechanic as the only remedy. **Rejected:** keeping a revert node in the queue graph for explicit use, because the explicit revert is already a separate command with its own task; retiring `gp12c`, because a red full proof still records its fact and files nothing; and removing the unused schema values, because stored records must still decode. | 2026-12-26, designer | [Section 8.2](#82-proof-and-a-red-trunk), [Section 13](#13-migration-order) (Step 12) | - |
| <a id="D-GP29"></a>`D-GP29` | **Designer's decision; the owner may overturn it.** Answers `conflict-run-item-tillr-graph-is-the-path-gp5-a5-n1`. (1) `gp5` changes the policy function only. The live conflict return stays until `gp9a` dispatches resume nodes, and `gp9d` then deletes it. (2) Row 11 finds its session through a new fact, the conflict writers, taken from the item's own node commits. (3) Row 11 always adds a resume node, and the landing call's delivery forms are applied at its claim. **Rejected:** deleting `conflictFix` in `gp5`, which leaves live conflicts with no route to the producer; moving a resume dispatcher forward into `gp5`, which splits `gp9a`; reading the trunk's commits for the writer, which names another item's session; letting the policy function read Git, which breaks its purity; and retiring `gp5` as already landed, because row 11 today takes the first eligible graph edge without looking at the paths. | 2026-12-26, designer | [Section 5.3](#row-11-writer), [Section 13](#13-migration-order) (Step 5) | - |
| <a id="D-GP30"></a>`D-GP30` | **Designer's decision; the owner may overturn it.** Answers `conflict-run-item-tillr-graph-is-the-path-gp9-a1-n2`. (1) The backend a node or session is bound to is the one its claim fixed, so an ending gains no backend field. (2) The reopening time comes from the backend fact and is written into the wait's mover. (3) The policy function applies rows 17 and 18 to resumes in fog in `gp9`; `gp9a` supplies the facts at the claim. (4) `backend-closed` is never an identical repeat. **Rejected:** a backend field on the ending, which repeats what the claim fixed and says nothing about a resume that has not run; a new fact linking nodes to backends, which the graph already holds; and leaving rows 17 and 18 to the dispatcher, which puts routing outside the one function ([`D-GP5`](#decision-ledger)). | 2026-12-27, designer | [Section 5.3](#rows-16-18), [Section 7](#7-what-stops-repetition), [Section 13](#13-migration-order) (Step 9) | - |
| `D-GP31` | **Designer's decision; the owner may overturn it.** Answers `conflict-run-item-tillr-graph-is-the-path-gp12d-a1-n2`, and `conflict-run-item-tillr-graph-is-the-path-gp12d-a8-n1` on the wiring point. The waiting rule reads the `graphstore` trunk facts as one more source of red checks, holds only on declared inputs narrower than the whole tree, and names the linked mechanic while the stored hold waits on the trunk fixer. It reads them where the drain settles a finished merge gate, with the changed paths already worked out there. Row 8 is corrected so that an owner release covers only the check it names. `gp12d` does this first and then deletes the red cap, including `tools/tillr/redcap`, after moving the gate-policy reader out of it. **Rejected:** passing the facts in `recordGraphEnding`, which records workflow stages and never the merge gate; a hold in the planner, which does not know whether the check fails with the candidate; removing the `owner_release` fact, because it is a key of the `graph-policy` hook input; a separate task for the deletion, because an item-branch design answer that adds a task was refused for want of an early cut to land it ([`D-EL9`](./tillr-early-design-landing.md#D-EL9)), and written steps let one build seat do both parts; holding the deletion until the facts drive the rule, because the cap is switched off and holds nothing; replacing the existing sources with the facts, because the existing heavy proof reports through them; and storing the mechanic as the waiter, because the drain could not release that hold. | 2026-12-26, designer; wiring point and release rule 2026-12-27 | [Section 8.2](#82-proof-and-a-red-trunk), [Section 13](#13-migration-order) (Step 12) | - |
| <a id="D-GP32"></a>`D-GP32` | **Designer's decision; the owner may overturn it.** Answers `conflict-run-item-tillr-graph-is-the-path-gp9a-a1-n2`. The fog-node dispatcher cutover of Step 9 is built in five parts: the dispatcher core with claim and head records (`gp9g`); take-in, gate, and landing nodes (`gp9h`); resumes and design answers (`gp9i`); rewrites, backend moves, and the end-to-end tests (`gp9a`); and adoption of every item in progress (`gp9j`). The dispatcher runs only a **graph-driven item** *(coined here)*: one that a durable fact names, together with the node after which the dispatcher takes over. A graph recorded beside a legacy path does not make an item graph-driven. A node is claimed before its run starts, and its execution data carries the item-branch head before and after the run. The legacy paths start no gate, landing, return, or new attempt for a graph-driven item. A switch decides only whether a new item starts graph-driven, and stays off until `gp9j`. `TestIdenticalRepeatDiagnosis` is the live half of row 19 ([Section 7](#7-what-stops-repetition)): a repeated ending runs a `diagnose-of-…` design answer and no resume, a new instruction resumes the producer, and a repeated instruction is refused as missing output by row 19 and resumes the diagnosing session itself. **Rejected:** one task with ordered steps, because each part needs its own proof and the whole did not fit one build seat; a stronger seat for the whole task, which leaves the same size of change to prove at once; running every ready fog node, because graphs recorded beside the legacy paths hold ready nodes whose work is already done; and deleting the legacy paths without adoption, which would strand the items still on them. | 2026-12-27, designer | [Section 13](#13-migration-order) (Step 9) | Not built: `gp9g`, `gp9h`, `gp9i`, `gp9a`, and `gp9j` in [the plan](./tillr-graph-is-the-path-plan.md) |
| `OQ-GP1` | **Owner ruling (overturned 2026-12-22).** Originally enabled automatic revert of culprit landings (`D-GR6`). **Overturned 2026-12-22** ([operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)): automatic post-gate revert dispatch and inline historical bisection are removed; post-merge failures route exclusively to targeted fix-forward repairs at `HEAD` or flake quarantine, keeping read-only decoding of historical `drain.revert` events and keeping explicit operator/mechanic-gated `revert-landing` distinct from automatic dispatch. | 2026-11-17, overturned 2026-12-22 | [Section 8.2](#82-proof-and-a-red-trunk) | Removal queued |
| `OQ-GP2` | **Closed as superseded; not a ruling on the structure.** The question asked whether one process should own every write to the store. [The storage design](./tillr-storage.md) settled at S2 in [`D-TS12`](./tillr-storage.md#D-TS12): multi-process SQLite remains behind `graphstore`, so one process does not own every write. This design depends on the settled interface. | 2026-11-18 | [Section 10](#10-storage) | - |
| `OQ-GP3` | **Owner ruling.** There is no spend target. Spend is recorded for each node and orders the "draining" list; nothing acts on it. | 2026-11-17 | [Section 7](#7-what-stops-repetition) | Partly: spend is measured without stopping dispatch. The ordering of the list was not checked |
| `OQ-GP4` | **Owner ruling.** The queue planner's agent runs on evidence that crosses items (a conflict between items, a worker naming another item) and on the owner's request, not at intake. | 2026-11-17 | [Section 8.1](#81-the-queue-planner) | - |
| `OQ-GP5` | **Owner ruling.** tillr watches every sub-agent it can see and starts scouts and writers itself; the rest are watched only. | 2026-11-17 | [Section 9](#9-subagent-hoisting) | - |
| `OQ-GP6` | **Owner ruling.** A question for the owner lands on the trunk with the design text that changed. The operation is designed in [early design landing](./tillr-early-design-landing.md), whose [first question](./tillr-early-design-landing.md#OQ-EL1) is ruled "always": every design answer's documents land this way (R11, rule rows 12 and 27, migration step 17). | 2026-11-17 | [Section 3.7](#37-the-item-branch-and-the-latest-trunk) | - |
| `OQ-GP7` | **Owner ruling, as narrowed by standing operating policy.** Ordinary dispatch and landing continue on red or unproven trunk. For candidate-gate failures, report acquitted inherited failures as such; scope any wait to evidence that the candidate affects a named failing check and does not fix it. Show that evidence and name the repair. A whole-tree check does not hold unrelated items. There is no landing cap. | 2026-11-18 | [Section 8.2](#82-proof-and-a-red-trunk) | Yes, as a drain rule (`pass-inherited`, `trunk-already-red`) |
| <a id="OQ-GP8"></a>[`OQ-GP8`](#OQ-GP8) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Standing owner rulings constrain the policy boundaries enough to close this question without a new owner call: [`OQ-GP1`](#decision-ledger) (originally auto-revert; overturned 2026-12-22 in favor of tip-scoped fix-forward / quarantine), [`OQ-GP7`](#decision-ledger) and [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) (keep overlapping acquitted candidates held while a red check stays red on trunk unless the candidate itself passes the check as the fix), [operating ruling 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) (deduplicate fixers and heavy-suite repair items; automatic revert and inline historical bisection removed 2026-12-22), and [Landing Principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) (disabled flaky checks are neither green nor blocking). Within those constraints, the designer selects the concrete Option A mechanisms in [`heavy-red-attribution-and-fixer-dedup.md`](./heavy-red-attribution-and-fixer-dedup.md) ([`D-HRA1`](./heavy-red-attribution-and-fixer-dedup.md#D-HRA1)–[`D-HRA3`](./heavy-red-attribution-and-fixer-dedup.md#D-HRA3), which the owner may overturn): normalized attribution fingerprints and cross-commit `heavy-attributions.json` reuse (`D-HRA1`), canonical per-SHA fixer identity (`D-HRA2`), and acquittal release on green-tip drop or flake quarantine (`D-HRA3`; automatic-revert release retired 2026-12-22). | 2026-12-20, designer (reconciled 2026-12-22) | [heavy-red-attribution-and-fixer-dedup.md](./heavy-red-attribution-and-fixer-dedup.md) | No |
| `R-GP1` | **Owner ruling.** Execution data (what the stored tables call a run) belongs directly to the node in the item's graph and is not an entity beside the graph (confirming [`D-VO3`](./tillr-vocabulary.md#D-VO3)). Whether writing nodes of one item run in parallel is up to the item's plan (overturning the serial-writer rule of [`OQ-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)). Per-writer checkouts, joins and conflict reconciliation are the designer's `D-GP16` and `D-GP17`. | 2026-11-23 | [Section 3.2](#32-what-is-fixed-and-when), [Section 3.8](#38-concurrent-writers-checkouts-and-the-join), [Section 12.1](#121-the-item-graph-ledger) | - |
| `R-GP2` | **Owner ruling.** Lanes have no life of their own: an item is scheduled against the running-agent limit ([`D-VO6`](./tillr-vocabulary.md#35-what-limits-how-many-agents-run-at-once)), runs, and acquires its worktree when its execution needs one (confirming [`OQ-VO1`](./tillr-vocabulary.md#OQ-VO1) and [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2)). Worktree bounds, eviction order and the Observatory surfaces are the designer's [`D-VO5`](./tillr-vocabulary.md#decision-ledger), [`D-VO10`](./tillr-vocabulary.md#decision-ledger) and [`D-VO16`](./tillr-vocabulary.md#36-what-the-observatory-shows-instead-of-lanes). | 2026-11-23 | [Section 6](#6-scheduling), [Section 11](#11-the-view), [Section 12.4](#124-audit-findings) | - |

---

## Open Questions

None open. Every ruling is in [the ledger](#decision-ledger) above.
