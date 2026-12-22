---
title: "Replaying the drain's recorded tasks against several models"
status: accepted
stage: DECIDED
next: "Preparation is built in tillr-bench; round execution and reading use tillr-trace benchmark and the Observatory Benchmark Explorer under D-MB3. OQ-MB1, OQ-MB5, and OQ-MB10 govern an operator's first fair round, not more build tasks. Sandboxed blinding follows sandboxed-blind-benchmarking.md."
tags: [tillr, models, benchmarks, design]
summary: "A finished drain run keeps its starting commit, brief, allowed paths, report, change, spend and session log. It does not keep the environment it ran in, so a replay is compared with other replays made together, never with history. This decided design preserves the freeze/dry-run preparation path, adopts tillr-trace benchmark for replay execution and the Observatory Benchmark Explorer for reading, and leaves first-round choices to the owner."

---

# Can a finished drain run be started again for another model?

**Status:** Decided, with a settled [companion build plan](./model-benchmarks-from-drain-records-plan.md).
The no-model preparation tools from [Section 8](#8-what-would-happen-in-order) Steps 1–2 are landed
on trunk in [`tools/tillr/bench/`](../../tools/tillr/bench/) and
[`tools/tillr/cmd/tillr-bench/`](../../tools/tillr/cmd/tillr-bench/) (`tillr-bench shortlist` and
`tillr-bench freeze` in `fc166838`, with Task `s1` retired under [`D-MB2`](#D-MB2); `tillr-bench
dry-run` in `80199e2b`, satisfying Task `s2`). Replay execution and reading are now the
[`tillr-trace benchmark`](../../tools/tillr-trace/README.md#node-level-benchmarking-benchmark-benchmark-aggregate)
path and the [Benchmark Explorer](./observatory-benchmark-explorer.md), not a second `round` and
`packet` implementation in `tillr-bench`; [`D-MB3`](#D-MB3) retires Tasks `s3`–`s4`. The trace
runner replays recorded nodes into detached checkouts with model candidates chosen on the command
line, while the explorer reads its reports, matrices, diffs and gate evidence read-only. Physical
mount blinding remains a separate prerequisite in
[`sandboxed-blind-benchmarking.md`](./sandboxed-blind-benchmarking.md). No first round has been
settled: [`OQ-MB1`](#OQ-MB1), [`OQ-MB5`](#OQ-MB5), and [`OQ-MB10`](#OQ-MB10) remain owner choices
for that invocation, not blockers on the implemented tools.

**Origin (owner request, 2026-11-17, commit `0dbc35b6`):** *"we now have lots of very bounded tasks
where there's completely known inputs: Git tree, machine state, task, whatever, parameterized
completely. And we run them and we have historical records of them. So this seems like the perfect
opportunity to capture some of this stuff and rerun it. We have both design type things as well as
more mechanical coding tasks, and I would love to run the exact same tasks isolated, so they appear
to be starting from the exact same point, repository state, everything, and then run the same thing
against multiple models and see how it differs. ... I don't know the rubric to evaluate these
things yet. I would like to see the different implementations and judge them subjectively before we
make some sort of objective rubric here. ... Not ready to run these just yet, but I want to start
mining ideas here."* Every concrete mechanism below beyond those stated premises is a **designer's
decision** recorded in the [Decision Ledger](#decision-ledger) that the owner may overturn.

> **In short.** Yes for the task, no for the surroundings. The drain keeps a run's starting
> commit, brief and allowed paths well enough to start it again. It does not keep the briefing,
> the harness build or the model version the run had. So a replay can only be compared fairly with
> other replays made at the same time in the same surroundings, and the recorded original is a
> reference beside them, not one of the results.

**Why it matters.** The drain's tasks are bounded and their inputs are recorded, which makes them
a ready source of comparisons between models on this repository's own work. The only comparison
available without a replay is one model's run against history, and the surroundings of a run are
not recorded ([Section 1.2](#12-what-is-not-kept-or-does-not-survive)).

**The shape.** Three parts, none of them inside the live loop:

- a **task record**, a frozen copy of one finished run's inputs, with its outcome sealed apart;
- a **replay root**, a separate clone that one replay runs in and that nothing lands from;
- a **reading packet**, one directory per task that puts the results beside each other.

**Cost.** A replay pays for the model again, and a round needs the owner to start a separate jail.

**Start at** [Section 3](#3-how-a-replay-is-kept-apart), the isolation. The shortlist and the
packet follow from what it can and cannot hold fixed.

**Needs your ruling:** Three runtime questions remain for the first round -
[OQ-MB1](#OQ-MB1) (what the first round is), [OQ-MB5](#OQ-MB5) (whether you read the results blind),
and [OQ-MB10](#OQ-MB10) (what happens to a replay that overspends). They no longer hold any
companion-plan implementation task. The designer's decisions in the [Decision Ledger](#decision-ledger),
including the implementation convergence in [D-MB3](#D-MB3), may be overturned by the owner.

**Reads with:**

- [`model-benchmarks-from-drain-records-plan.md`](./model-benchmarks-from-drain-records-plan.md):
  companion build plan splitting the unblocked no-model preparation (`freeze`, retired as landed in
  `fc166838` under [D-MB2](#D-MB2), and `dry-run`, `Waits on questions: none`) from round
  execution, overspend stopping, and packet rendering held on [OQ-MB1](#OQ-MB1), [OQ-MB10](#OQ-MB10)
  and [OQ-MB5](#OQ-MB5).
- [`tillr-planning-node-model-tiering.md`](./tillr-planning-node-model-tiering.md): which model
  does which kind of work, and the other way to compare them
  ([Section 6](#6-how-this-relates-to-planning-and-model-tiering)).
- [`tillr-muse-backend.md`](../reference/tillr-muse-backend.md): the lane layout and the brief every adapter
  reads.

---

## The words

Each of these is coined here.

| Word | What it is | What it is not |
| :--- | :--- | :--- |
| **Task record** | A frozen copy of what one finished run was given: its starting commit, brief, allowed paths and, where it had one, its conflict record. The run's outcome is kept with it but sealed apart | Not the queue item, which may have changed since |
| **Replay** | One new run of a task record's brief from its starting commit | Not a retry: the queue never hears of it, and it cannot land |
| **Arm** | One combination of adapter, model and effort that a replay is run with | Not a backend row in the policy; the policy is not consulted |
| **Control arm** | The arm that repeats the original run's own adapter, model and effort | Not the recorded original, which ran in other surroundings |
| **Replay root** | The directory one replay runs in: its own clone, its own lane directory and its own store | Not a worktree of the working repository |
| **Round** | A set of tasks and arms run together with one timeout policy and operator-estimated exposure, in one jail | Not a pass of the loop; not an automatically enforced spending cap |
| **Reading packet** | What the owner is handed for one task | Not a report card: it holds no score |

## 1. What a finished run keeps

### 1.1 What is kept, and where

`<run>` is the run id and `<lane>` the lane directory the run used (`<item-id>` for item-owned
directories under `.tillr/lanes/`, or a desk/pool lane name). The events are read with
`tillr store events` and the run record with `tillr run status`.

| What | Where it is kept |
| :--- | :--- |
| **Starting commit** | The `drain.started` event's `base_sha`; the file `.tillr/loop/<run>/base_sha`; the brief's header |
| **Brief** | `.tillr/loop/<run>/brief.md`, written when the run is staged |
| **Allowed paths** | `.tillr/loop/<run>/fence.txt`. The `drain.inputs` event holds only a hash of them, and `tillr item show` gives the item's paths as they are now |
| **Report** | `.tillr/lanes/<lane>/scratch/<run>/report.md` (legacy `durable/<run>/report.md`), named in `artifact_refs` under `scratch`, and `.tillr/loop/<run>/node-report.md` on workflow nodes. Ended-item collection deletes `<lane>/worktree` and `<lane>/scratch` once the item's landing reaches `refs/tillr/green`, leaving `<lane>/<run>.log` (from which `extract-report` can recover a non-workflow report) and `node-report.md` |
| **Change** | `<git-common-dir>/tillr/runs/<run>/commits.txt` (written by `Trunk.PreserveRange` in [`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go)), and the `land.landing` event / `landings` row (`base_sha`, `head_sha`, `trunk_before`, `trunk_after`, `gated_tree`, `landed_tree`). Refs under `refs/tillr/runs/` and `refs/tillr/landed/` pin a run's commits while kept |
| **Spend** | The `run.finish` event's `usage`; `.tillr/loop/<run>/run.record.json` |
| **Session log** | `.tillr/lanes/<lane>/<run>.log`, the raw stream. Its first message is the system prompt, so the briefing, the tool list and the skill list the run received are in it |
| **Model and effort** | The run request, in the `drain.inputs` event and in `.tillr/lanes/.requests/<run>.request.json` |
| **Gate result** | `.tillr/loop/<run>/gate.verdict.json`, with `gate.plan.json` and the check logs beside it: the verdict, `gated_tree` (`tree_sha`) and `registry_digest` |
| **What the run executed** | `.tillr/loop/<run>/proc-exec.jsonl` (every shell command via `tools/tillr-trace/bash-shim.sh` on `BASH_ENV`), tool calls in `.tillr/lanes/<lane>/<run>.log`, and refused Git mutations in `.tillr/loop/shim-refusals.jsonl`. Adapters unset `GIT_TRACE2_*`, so no `git-trace2.jsonl` is written ([`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md)) |
| **Conflict record** (design runs that answer a conflict) | `.tillr/loop/<run>/conflict.json` |

**The lane's own copies are not the record.** A lane's `brief.md`, `fence.txt`, `base_sha` and
`report.md` belong to whichever run used the lane last. The copy under `.tillr/loop/<run>/` is the
one that stays.

### 1.2 What is not kept, or does not survive

| Input | What happens to it | What it means for a replay |
| :--- | :--- | :--- |
| **Briefing, skills and tool list** | Generated when a jail starts. The log holds the text a run received, and nothing can restore it | A replay gets today's |
| **Harness build and extension set** | `runs.harness` (`run.finish`) names the resolved binary and series or installed version, `runs.extension_set` names the Pi extension set key, and `drain.inputs` records `tillr_build`; older builds and agent directories are not archived permanently | A replay runs today's build and records its own `harness` and `extension_set` |
| **Model version** | The id is recorded and the model behind it is the provider's | The original's model may stop being served |
| **Memory and past sessions** | A harness's memory notes and its session search are outside the repository | Left as they are, they hold the original run itself ([Section 3.5](#35-kept-from-seeing-the-original)) |
| **Store contents** | The events are append-only, so the queue at any moment could be rebuilt in principle; no tool does it | A brief that takes its item from the tree does not need the store |
| **Worktree leftovers and caches** | Untracked files a lane's earlier run left, and the shared build caches, are not recorded | They change wall time, and could change a result that depends on a stray file |
| **Network** | `uvx` fetches its tool at run time, and a run may search the web | The checker's version, and anything public, can differ |
| **A run's own commits** | A landing squashes the run's commits. The originals stay reachable only while a ref under `refs/tillr/` names them | Git's housekeeping may delete them, so a task record never depends on a ref |
| **The loop record itself** | `.tillr/` is ignored by Git, and `.tillr/loop/<run>/` is keyed by run id | A record can be removed, or overwritten by a later run under the same id, before it is frozen |
| **Spend on older runs** | A `run.finish` event may carry no `spend_status` | Cost is comparable only between runs recorded the same way |

The table sorts into one conclusion. **The task survives and the surroundings do not.** A replay
can hold the commit, the brief and the allowed paths fixed. It cannot run inside the briefing, the
build or the model version the original had. The design therefore holds the surroundings *equal
across arms* and makes no attempt to make them *equal to history*.

## 2. Principles

- **P1. Compare replays with replays.** Every arm of a task runs in the same round, in the same
  jail. The recorded original is shown as a reference and is never one of the arms.
- **P2. The task text is held fixed.** Frozen records preserve `brief.md` byte for byte. The live
  trace runner may only canonicalize historical `/workspace/...` paths to the detached cell's
  paths, and records that rewrite beside the result; it may not change the task, criteria or
  protocol.
- **P3. Nothing a replay can reach holds an answer.** That covers the original's change and
  report, every later commit, and the other arms.
- **P4. A replay cannot touch live work.** It has no route to the live store, the trunk or the
  working repository's refs. This is a property of where it runs, never a rule it is asked to
  follow.
- **P5. No composite quality score.** The reader sees command results, gate outcomes, telemetry and
  the work itself. Operational agreement and pass/fail counts are recorded facts, but the benchmark
  does not turn them into a cross-task quality ranking or an implementation rubric.

## 3. How a replay is kept apart

### 3.1 Freezing a task

A task record is made once, by copying, before any replay of that task. It has two halves that
never share a directory.

- **The inputs:** the brief, the allowed paths, the conflict record if the brief names one, the
  original's run request, and the starting commit as a Git bundle that holds that commit's whole
  history and nothing after it.
- **The sealed outcome:** the original's change over `base_sha` as a patch (exported directly from
  `base_sha..head_sha` when `head_sha` still resolves in Git, or reconstructed from `landings` only
  when replaying `trunk_after` onto `base_sha` reproduces `landings.gated_tree` byte-for-byte), its
  report, its gate verdict (`gate.verdict.json`), its spend (`run.record.json`) and its session log.

A bundle is used so that the record depends on no ref in the working repository. A task record is
written once and never edited. If the copy finds a file missing or a commit gone, that task is
not frozen, and the freeze says which piece was missing.

### 3.2 The replay root

Each replay gets its own replay root, made from the task record's inputs and from nothing else:

- a clone made from the bundle, with no remote configured;
- a lane directory at the path the brief names, holding the brief, the allowed paths, the starting
  commit, a new session id and a worktree checked out at the starting commit;
- an empty store of its own.

A brief names absolute paths under the workspace's `.tillr/lanes/`: the lane's worktree, the run's
scratch directory and, where it has one, the lane's conflict file. When the replay root is what a
jail mounts as its workspace, every one of those paths exists inside it, and the brief needs no
edit (P2). In the no-model gate dry run of [Section 8](#8-what-would-happen-in-order) Step 2,
nothing reads `brief.md`, so the replay root can be staged in ordinary scratch without starting a
separate jail; a separate jail is needed only when a round runs models ([OQ-MB6](#OQ-MB6)).

Replay roots are large and disposable. They live in the jail's scratch area, outside the
repository's tracked tree, and each is deleted once its results have been copied into the packet.
Where results are kept is [Section 5.4](#54-where-results-and-notes-are-kept).

### 3.3 Varying the model, and nothing else

Preparation still lives in `tools/tillr/bench` and `tools/tillr/cmd/tillr-bench`
([D-MB1](#D-MB1)). Replay execution is now owned by `tillr-trace benchmark`
([D-MB3](#D-MB3)): it selects completed nodes from the read-only store, creates a detached checkout
per cell at `base_sha`, runs explicitly supplied `(harness, model, effort)` candidates, and records
the `RESULT` footer, gate outputs, diff, telemetry and failure class. This is one implementation of
the arm concept, rather than a second `tillr-bench round`. Frozen `tillr-bench` records are
retained for archival reference and for the no-model `tillr-bench dry-run`; they are **not** an
input format accepted by `tillr-trace benchmark`. The trace runner selects current records from the
live read-only store and its sibling loop directory. Therefore an operator must run the trace
round before the selected store and loop artifacts are cleaned up. After cleanup, the frozen record
can still be inspected and gate-dry-run, but it cannot be replayed by the shipped runner; a
frozen-record import path (or an explicitly scoped replay command for frozen records) is a remaining
integration gap.

- **What stays fixed across the arms of a task:** the starting commit, the brief, the allowed
  paths, the jail and so the briefing, the skills, the harness build and the tools.
- **What is checked, not assumed:** each replay's log opens with its system prompt. The packet
  compares them, and marks an arm whose prompt differs from the others.
- **What changing the adapter costs:** an arm on another harness changes the harness as well as
  the model. The packet names all three parts of every arm, so the reader can tell.
- **Concurrency is an invocation choice.** The default is one replay at a time. A round may opt in
to `--concurrency` only when its isolation and cache choices are enough to compare the resulting
cells; the default preserves a single-lane quota draw and avoids shared-cache contention.

**Every task has a control arm.** The operator supplies the original's own adapter, model and
effort again in each round, and the other arms are compared with it (P1). The trace command does
not infer that candidate: the round definition must name it explicitly. Without it a difference
could come from the model or from surroundings that changed since the original ran. A control
costs about what the original did. Which other arms run is [OQ-MB1](#OQ-MB1).

### 3.4 Kept from landing and from the live queue

| What must not happen | Why it cannot |
| :--- | :--- |
| A replay's commit reaches the trunk | The replay root is a separate clone with no remote. A commit there is in another object store, and no ref of the working repository can name it |
| The lander picks a replay up | The lander reads the live store. A replay is recorded only in its replay root's own store |
| A replay writes the live queue | The live store is not inside the replay root, and it is not mounted in the replay's jail at all |
| Replay spend is counted as drain spend | It is recorded in the replay root's store. The round has its own limit ([OQ-MB1](#OQ-MB1)) |
| A replay's result is applied by habit | The packet holds each change as a patch file. Applying one to the working repository is a deliberate act by the owner, outside this design |

### 3.5 Kept from seeing the original

Each row is a way a replay could find the answer, and what closes it.

| Where the answer is | Closed by |
| :--- | :--- |
| Later commits and `refs/tillr/runs/*` in the object store | The clone comes from a bundle that ends at the starting commit |
| The working checkout, which holds the landed change | It is not mounted in the replay's jail |
| `.tillr/loop/<run>/`, the lane logs and the reports | Not mounted; the sealed half of the task record is never inside a replay root |
| A harness's session search, which indexes the original's session | The replay's jail starts with an empty session index |
| A harness's memory notes, which may record lessons from the original | The replay's jail starts with empty memory, the same for every arm |
| The remote, which has the landed trunk | No remote in the clone, and no Git or GitHub grant for that jail |
| The brief itself, when it carries an earlier attempt's findings | The shortlist rule ([Section 4](#4-which-runs-are-shortlisted)) admits only briefs that stand alone |
| Another arm's work | Each arm has its own replay root and never sees another |
| The public web | Not closed. It matters only if the repository's history is public |

Prevention is checked afterwards as well. Each replay leaves `proc-exec.jsonl` (every shell
command), `shim-refusals.jsonl` and `<run>.log` (tool calls and results). The packet scans all
three for the original's commit ids (`head_sha` and `trunk_after`) and for paths outside the replay
root, and prints the result as **leak check: clean** or the hits.

**A fair round must be mount-blinded.** `tillr-trace benchmark` currently makes detached checkout,
home, credential and result boundaries, but its history also shows why environment-only home
redirection is insufficient: the outer `/workspace` and prior session files can still be named by
absolute path. Therefore a round that claims the isolation in this design is not runnable until
[`sandboxed-blind-benchmarking.md`](./sandboxed-blind-benchmarking.md) lands its fail-closed
`yolo-sandbox` cell. The separate-manual-jail mechanism in the original proposal is retained as an
interim operator option, not as another implementation.

### 3.6 The gate, as a check only

The gate that judges a replay is the one in the starting commit's tree, run against the replay's
commit inside the replay root. It records pass or fail for each check, with the logs.

- **No landing follows it.** There is no lander in a replay root.
- **A check that lacks an input says so.** A check that needs something the replay root does not
  have is recorded as **not run** with the reason, and never as a pass.
- **The registry is compared.** The original verdict records the digest of the check registry it
  used. The packet says whether the replay's gate used the same one.
- **The item's criteria are not judged again.** The owner reads the work first; no rubric exists
  to judge against.

Whether the gate program can run against a freshly made root is untested. The dry run in
[Section 8](#8-what-would-happen-in-order) finds out without running a model.

### 3.7 When something goes wrong

| What happens | What the round does | Who finds out, and how |
| :--- | :--- | :--- |
| An arm ends with a non-zero exit, or without the report's result line | Keeps what it produced; does not run it again | The packet row says so in the model's own terms |
| The provider refuses for quota or a fault | Marks the arm **not run: provider**, which is a different word from failed; it may be run again within the limit | The packet row |
| The operator judges that the estimated remaining exposure is too high | The operator stops the command before further cells are started; the runner has no automatic round-spend gate | The cohort records completed cells, and the operator log records the stop |
| A cell reaches the runner's `--timeout` | The process is stopped, partial output is kept and the outcome is `timeout` | The cohort report and Explorer |
| One replay costs far more than its original | The shipped runner has no automatic cost threshold. The operator uses the retained timeout and watches provider/accounting telemetry; any automatic three-times-cost stop is deferred to [OQ-MB10](#OQ-MB10) | The cohort's per-cell accounting and the operator log |
| The round is interrupted | On restart, an arm with a finished run record is never run again; a half-made replay root is deleted and made afresh | The round's own log |
| A frozen input turns out to be missing | The task is ineligible for `tillr-bench dry-run`; it is not silently passed to the live-store runner | The freeze and dry-run output name the missing piece |

A replay does have a wall-clock bound: `tillr-trace benchmark --timeout` defaults to ten minutes per
cell. That timeout is not a spend cap. Cost is accounted after execution, and the shipped runner
does not stop a cell at a fraction or multiple of the original's cost.

### 3.8 One writer for each thing

| State | Its one writer |
| :--- | :--- |
| A task record | The freeze, once; nothing afterwards |
| A replay root, its clone and its store | The one replay that runs in it |
| A reading packet | The step that builds it after the round; the owner writes only the notes file |
| The live store, the trunk, the working repository's refs | Nothing in this design |

### 3.9 Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| **Run the task again as a live queue item on another model**, with a policy override | Rejected. It starts from today's trunk, where the work is already done; it writes the live store; and a pass lands |
| **A linked worktree of the working repository at the starting commit**, as lanes are made | Rejected. A worktree shares the object store and the refs, so `git show refs/tillr/runs/<run>` prints the original's change, and a replay's commits join the shared store |
| **Keep the frozen commits as refs in the working repository** | Rejected. Run refs clutter the history a person reads; a bundle needs none |
| **Rewrite the brief's paths to wherever the replay is** | Rejected. It edits the one input that is meant to stay fixed, and it is needed only in the same-jail arrangement below |
| **Replay in the loop's own jail, in a separate clone** | Rejected. Nothing for the owner to start, but the answer stays reachable, the brief's paths must be rewritten, and a replay that read the answer is found only after it has been paid for (P3, P4) |
| **Rebuild the original's surroundings** from the log's recorded prompt | Rejected. The prompt text is kept; the harness build and the model version are not, so the result would look faithful and not be |
| **Have a model score or rank the results** | Rejected for now. The owner reads first, and the rubric comes from the reading |
| **Use a public benchmark's tasks** | Rejected. The subject is this repository's own work, and its records already exist |

## 4. Which runs are shortlisted

A recorded run is on the shortlist only when all of these hold.

1. **It finished once.** Its run id appears in exactly one `run.finish` event, with a normal exit.
2. **Its work was good enough to keep.** The gate passed its change, and the item has landed. A
   task nobody finished gives no reference to read the replays against.
3. **Its inputs are all there.** `.tillr/loop/<run>/` holds the brief, the allowed paths and the
   starting commit, and Git still has that commit.
4. **Its brief stands alone.** It carries no facts from an earlier attempt, and it reads the item
   from the tree. A first attempt is preferred. A later attempt is admitted only when the earlier
   ones landed nothing and ran in other sessions. A brief that names a conflict record is admitted
   only when that record was kept.
5. **It needs nothing outside the tree.** Its allowed paths touch nothing the replay root cannot
   hold, such as host configuration.
6. **Its spend was recorded**, so a replay's cost has something to stand beside.
7. **Together they vary** in size and in kind: mechanical coding tasks from the smallest
   one-cause fix to a change across many files, and design tasks from a new document to a short
   ruling on a conflict.

No shortlist is frozen. Choosing it is the first step of [Section 8](#8-what-would-happen-in-order),
and two facts apply to whatever is chosen:

- **Every record has a deadline.** Until a run's inputs and commits are copied, Git's housekeeping
  and the loop record's own cleanup can remove them
  ([Section 1.2](#12-what-is-not-kept-or-does-not-survive)).
- **Every record passes a dry run before a model is paid for.** Applying the original's own
  change in a replay root and running the gate there must reproduce the original's pass. A task
  that fails this is not replayable, whatever the rule above says.

## 5. What the owner is handed

The durable contract below describes what an owner must be able to inspect. The implemented form
is a `tillr-trace benchmark` cohort plus the read-only
[Benchmark Explorer](./observatory-benchmark-explorer.md), not the unbuilt `tillr-bench packet`
command. The explorer's matrix and cell drill-down supply the side-by-side reading; exported
operator notes remain human-owned.

### 5.1 The cohort view

A cohort report and the Explorer must keep the following facts visible:

| Surface | What it holds |
| :--- | :--- |
| Cohort and case | Seat, node, selection rules, baseline verdict/model, base commit and the recorded task prompt |
| Candidate | Label plus harness, model, effort; [OQ-MB5](#OQ-MB5) may control when those names are revealed to a human reader |
| Outcome | `PASS`, `FAIL`, `BLOCKED`, no footer, timeout, provider error, or another explicit terminal class |
| Verification | Per-cell gate results, check output, and optional cross-grade evidence |
| Work | The captured diff, committed state, report/reasoning where available, and fence or isolation findings |
| Cost shape | Tokens by kind, turns, latency and accounting provenance; dollar display follows the Observatory priceless ruling |
| History | The recorded original beside replay cells, marked as having run in different surroundings |

These are case-level facts, not one score. The trace report may show agreement and protocol counts,
and the Explorer may lay them out in a leaderboard, but neither invents a quality rubric or a
cross-task winner.

### 5.2 Coding and design cells

- **Coding cells:** the per-cell drill-down shows the captured patch/diff, reasoning, verification
  output, committed state and telemetry; the work directory may be reopened only within the
  benchmark's path-confinement boundary.
- **Design cells:** the same surface shows the complete changed document through the captured diff
  and artifact, plus gate or document-check output. A round may additionally export whole
  side-by-side document snapshots to scratch for visual comparison without tracking them.
- **Blind dossiers:** Track 2 output removes candidate labels and model outcomes for adjudication.
  Whether ordinary human reading is blinded is [OQ-MB5](#OQ-MB5), not a property inferred from the
  report format.

### 5.3 Notes

Human notes are a separate file with one heading per candidate and no model-generated judgment.
They are the raw material for a later rubric and are never used to silently reclassify the run.

### 5.4 Where results and notes are kept

- **Raw cohorts stay outside the tracked tree.** They can hold prompts, candidate documents, logs
  and work definitions that must not become live queue input.
- **The owner may export a self-contained opening summary and notes under `docs/`.** The export
  states figures inline and cites no scratch path. Whole result trees are not tracked merely to
  make a browser view.

These paragraphs replace the former `tillr-bench packet` format under [D-MB3](#D-MB3); the
Explorer's accepted contract in
[`observatory-benchmark-explorer.md`](./observatory-benchmark-explorer.md) is the build-level
specification.

## 6. How this relates to planning and model tiering

[Planning and model tiering](./tillr-planning-node-model-tiering.md) decides which model does
which kind of work. Its
[Section 1.5](./tillr-planning-node-model-tiering.md#15-what-the-history-cannot-say) lists what
the run history cannot say, among them a cheaper model's failure rate and turn count on this
repository's work.

The two designs measure different things, and neither replaces the other:

| | The tiering design's cost report | A replay round |
| :--- | :--- | :--- |
| What is compared | What landed items cost in production, before and after a change of model or workflow | Several models on the identical task, from the identical start |
| What it can show | Whether the bill moved | How each model's work differs, and how each fails |
| What it cannot show | Whether two models would have done the same task differently: no two items are the same | A rate, or anything about the live path |

**What a replay could give the tiering design:**

- **A cheaper model's turns, tokens and cost on a task a dearer one is known to have passed**,
  beside a control run of the dearer one in the same round.
- **What a cheap model's failure looks like here:** a wrong change that passes the gate, a change
  that fails it, or no change at all.

**What a replay could not give it:**

- **A rate.** A handful of tasks, run once or twice, shows whether something works and how it
  fails. It does not measure how often.
- **Anything about a task no recorded run performed.**

The two stay separate documents that link to each other.

## 7. What this design does not do

- This document executes no model run itself. `tillr-trace benchmark` is operator-invoked and the
  first round remains unsettled.
- It computes no score, and proposes no rubric.
- It does not change the drain, the lander, the gate or the store.
- It does not make old runs reproducible: what [Section 1.2](#12-what-is-not-kept-or-does-not-survive)
  lists as lost stays lost.
- It does not propose that the drain keep more per run. Several rows of that table suggest it, and
  that is work for another design once a round has shown which gaps matter.

## 8. What would happen, in order

Steps 1 and 2 run no model and are implemented by `tillr-bench`. Steps 3–5 are operational
`tillr-trace` and Observatory actions, with the shape and command-line selection chosen by the
owner. Frozen records produced by Step 1 do not hand off to Step 4: the trace runner still needs the
selected run's live store and loop artifacts. The operator therefore must finish the first trace
round before those artifacts are cleaned up, or accept that frozen cases remain archival and
gate-dry-run records only until a frozen-record replay path exists. No new companion-plan task is
waiting on the runtime choices, but the post-cleanup replay handoff remains an explicit integration
gap.

1. **Choose and freeze the shortlist.** Copying only. The frozen records go to the jail's scratch
   area. A record's size is dominated by its bundle; records that share history can share it, as
   long as each replay's clone still ends at its own starting commit.
2. **Dry-run each record**, as [Section 4](#4-which-runs-are-shortlisted) describes: the
   original's change, in a replay root, through the gate. No model runs. This proves the replay
   root and the gate work together, and drops any task that cannot be replayed.
3. **The owner picks the first round** ([OQ-MB1](#OQ-MB1)), selects the corresponding run or item
   ids from the still-live store through `tillr-trace benchmark`, and starts its jail. The frozen
   record is not imported at this step; it is the provenance copy of the selection.
4. **The round runs**, at the invocation's chosen concurrency and with `--timeout` set explicitly.
5. **The owner reads the packets** ([OQ-MB5](#OQ-MB5)) and writes his notes.
6. **A larger round, or a rubric**, whichever the reading calls for. That is a new decision, and
   this document does not make it.

### 8.1 What a first round can be made of

These are the separate choices inside [OQ-MB1](#OQ-MB1), kept apart here so each can be changed
alone. A round's cost is estimated from the originals' recorded spend, on the assumption that a
cheaper model needs the same number of turns, which is the very thing not yet measured. The
control arms are most of the cost, because each costs about what its original did.

| Choice | Smallest | Largest |
| :--- | :--- | :--- |
| **Tasks** | Two: the cheapest coding task and the cheapest design task | The whole shortlist |
| **Models beside the control** | One for each kind of task | Every model on every task, with one comparison of harnesses on the same model |
| **Controls** | One for each task | Two on the cheap coding tasks, to show how far one model differs from itself |
| **Estimated exposure** | A few times the two originals' spend, monitored by the operator | Set and optionally automated from the first round's real costs |

## 9. Risks

| Risk | What limits it |
| :--- | :--- |
| A replay finds the original's answer, and the comparison is worthless | [Section 3.5](#35-kept-from-seeing-the-original), and the leak check printed in every packet |
| One run per arm is taken for a property of the model | The control arm, and a second control where one is paid for, show how far two runs of one model differ; the packet never sums across tasks |
| The gate passes a poor change, and a pass is read as quality | The packet puts the gate result beside the work, and the owner reads the work |
| A round draws on the quota the live loop needs | One replay at a time ([Section 3.3](#33-varying-the-model-and-nothing-else)) |
| A cheap model loops and spends without finishing | The per-cell `--timeout`; the operator monitors exposure as [OQ-MB10](#OQ-MB10) describes, until automatic cost enforcement is decided |
| A replayed design holds work definitions, and a sync imports them as live work | Raw cohorts are outside the tree a sync reads ([Section 5.4](#54-where-results-and-notes-are-kept)) |
| The records are cleaned up before they are frozen | The freeze is the first step and waits on no question ([Section 8](#8-what-would-happen-in-order)) |
| The original's model is retired before a control can be run | The packet names the model each arm really used; a missing control is stated, never replaced silently |

## Decision Ledger

The owner commissioned this exploration on 2026-11-17 (commit `0dbc35b6`, quoted verbatim under
**Origin** above) - asking to isolate recorded coding and design tasks at their starting repository
state, replay them against several models, judge implementations and side-by-side designs
subjectively before defining a rubric ([P5](#2-principles)), and hold off on running rounds until
ready - and has ruled on none of the open questions below. Every **designer's decision** row was
made by a design seat from the evidence named, and the owner may overturn any of them. A **merged**
row says where its question went.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-MB2 | **Merged into [OQ-MB1](#OQ-MB1).** How many tasks the first round replays is one of that question's choices, since the number of tasks, the models and the limit cannot be chosen apart | 2026-11-18 | [Section 8.1](#81-what-a-first-round-can-be-made-of) | - |
| OQ-MB3 | **Designer's decision; the owner may overturn this.** Every task has one control arm: the original's own model run again in the round. **Evidence:** the surroundings are not recorded, so a replay read against the recorded original cannot put a difference down to the model. **Rejected:** no control, which saves the control's cost and makes the comparison unreadable; two controls everywhere, kept as a paid extra on cheap coding tasks | 2026-11-18 | [Section 3.3](#33-varying-the-model-and-nothing-else) | - |
| OQ-MB4 | **Merged and reconciled.** The first round's estimated exposure is part of [OQ-MB1](#OQ-MB1); it is an operator estimate, not an enforced runner limit. Automatic stopping at three times the original's cost is deferred to [OQ-MB10](#OQ-MB10), separately from the shipped per-cell timeout. | 2026-11-18 / reconciled 2026-12-22 | [Section 8.1](#81-what-a-first-round-can-be-made-of) | - |
| OQ-MB6 | **Designer's decision; the owner may overturn this.** A round runs in a separate jail, which the owner starts with one command; the no-model gate dry run needs no separate jail because no model runs or reads `brief.md`. **Evidence:** in the loop's jail the landed answer to every task is one command away, and principles P3 and P4 require that a replay cannot reach it. **Rejected:** the same jail with a separate clone, which can only report after the fact that a replay read the answer | 2026-11-18 | [Section 3.5](#35-kept-from-seeing-the-original) | - |
| OQ-MB7 | **Designer's decision; the owner may overturn this.** The shortlisted records are copied and dry-run through the gate before any round is approved (`Waits on questions: none` on Tasks `s1`–`s2` of [`model-benchmarks-from-drain-records-plan.md`](./model-benchmarks-from-drain-records-plan.md)). **Evidence:** nothing guarantees that a landed run's own commits, scratch `report.md` or loop record are kept; copying and gate dry-running invoke no model, change nothing in the queue, and are undone by deleting the copy. **Rejected:** waiting until a round is approved, which lets ended-item collection and ref sweeping remove inputs first | 2026-11-18 | [Section 8](#8-what-would-happen-in-order) | Tooling built (`fc166838`, `80199e2b`; no live shortlist frozen yet) |
| OQ-MB8 | **Designer's decision; the owner may overturn this.** This stays a separate document from planning and model tiering, each linking the other. **Evidence:** that design changes how the loop runs and this one only reads what it has done; side-by-side reading of design documents has nothing to do with routing. **Rejected:** folding this in as that design's measuring stage | 2026-11-18 | [Section 6](#6-how-this-relates-to-planning-and-model-tiering) | ✅ |
| OQ-MB9 | **Designer's decision; the owner may overturn this.** Packets stay in scratch storage; the owner's notes and each packet's opening page are committed under `docs/`. **Evidence:** committed packets hold work definitions a sync would file as work, and the notes are the one part that cannot be made again. **Rejected:** committing whole packets behind an exclusion that must hold; committing nothing, which leaves the notes in storage that is cleaned up | 2026-11-18 | [Section 5.4](#54-where-results-and-notes-are-kept) | - |
| <a id="D-MB1"></a>D-MB1 | **Designer's decision; the owner may overturn this.** Keep no-model shortlist, freeze and gate dry-run preparation in `tools/tillr/bench` and `tools/tillr/cmd/tillr-bench`. **Evidence:** `tools/tillr` already holds `store`, `record` and `event`; `fc166838` and `80199e2b` landed the complete preparation path without coupling `tillr-drain` or `tillr-land` to benchmarking. The original `round` and `packet` scope is replaced by [D-MB3](#D-MB3). **Rejected:** a second offline runner beside the trace benchmark, which would duplicate cohort selection, harness execution, telemetry, grading and reading surfaces. | 2026-11-29 / reconciled 2026-12-22 | [Section 3.3](#33-varying-the-model-and-nothing-else) | Built (`fc166838`, `80199e2b`) |
| <a id="D-MB2"></a>D-MB2 | **Designer's decision; the owner may overturn this.** Retire companion-plan task `s1` (`item-model-benchmarks-from-drain-records-s1`) from active dispatch in [`model-benchmarks-from-drain-records-plan.md`](./model-benchmarks-from-drain-records-plan.md#task-s1-shortlist-finished-drain-runs-and-freeze-task-records-tillr-bench-freeze) via `- **Cancelled by ruling:**` because all four criteria (`c1`–`c4`) already landed on trunk in `fc166838` (with subsequent test/edge updates in `82a8a26e`, `84ec39d2`, and `982fb043`): `Shortlist` (`tools/tillr/bench/shortlist.go`), `Freeze` (`tools/tillr/bench/freeze.go`), shared store/verdict/request/Git helpers (`tools/tillr/bench/bench.go`), the `shortlist` and `freeze` subcommands (`tools/tillr/cmd/tillr-bench/main.go`), unit and CLI coverage (`tools/tillr/bench/shortlist_test.go`, `tools/tillr/bench/freeze_test.go`, `tools/tillr/cmd/tillr-bench/main_test.go`, `tools/tillr/bench/benchfixture/benchfixture.go`), and the synced pack mirror under `yolo-packs/tillr/files/local/share/tillr/tillr/bench/` and `yolo-packs/tillr/files/local/share/tillr/tillr/cmd/tillr-bench/`, leaving no remaining repository diff and answering `conflict-run-item-model-benchmarks-from-drain-records-s1-a2-n1` (identical repeat `no-op` refusals on `run-item-model-benchmarks-from-drain-records-s1-a1-n1` and `run-item-model-benchmarks-from-drain-records-s1-a2-n1`). Note that `changePatch` in `tools/tillr/bench/freeze.go` exports `base_sha..head_sha` or reconstructs `trunk_before..trunk_after` verified against `landings.gated_tree` directly from the read-only store and Git objects without reading `<git-common-dir>/tillr/runs/<run>/commits.txt`. **Rejected:** leaving `s1` uncancelled under `## Tasks`, which re-queues a no-op build whenever the store syncs fresh; or deleting the `### Task s1` heading, which drops the task's identity and `body_ref` anchor from the plan | 2026-12-22 | [Section 3.1](#31-freezing-a-task), [Section 4](#4-which-runs-are-shortlisted) | Built (`fc166838`) |

| <a id="D-MB3"></a>D-MB3 | **Designer's decision; the owner may overturn this.** Use `tillr-trace benchmark` as the round runner and the Observatory Benchmark Explorer as the reading surface; retire companion-plan Tasks `s3` and `s4` instead of building `tillr-bench round` and `tillr-bench packet`. **Evidence:** on 2026-12-22, [`main.go`](../../tools/tillr-trace/main.go) names `benchmark` as a primary command and [`runBacktestCommand`](../../tools/tillr-trace/backtest_cli.go) accepts candidate, cohort, concurrency, timeout, gate, cross-grade, adjudication and output flags while opening the store read-only; [`(*server).routes`](../../tools/tillr-view/serve.go) registers `/api/v1/benchmarks`, its detail route and cell-drill route. The repository's roadmap lists the trace benchmark and Explorer as the shipped/accepted benchmark path, and [sandboxed blind benchmarking](./sandboxed-blind-benchmarking.md) owns the remaining physical-isolation work. **Rejected:** duplicating those surfaces under `tillr-bench`; blocking implemented replay tooling behind choices that can be supplied at invocation time; treating the owner's open runtime choices as missing code. Frozen `tillr-bench` records remain the retention and dry-run preparation path only; the trace runner cannot consume them after live-record cleanup. | 2026-12-22 | [Section 5](#5-what-the-owner-is-handed), [Section 8](#8-what-would-happen-in-order) | Implemented runner/reader; fair-round sandbox and frozen-record replay handoff pending separately |

## Open Questions

All three are runtime choices for the first round. They no longer block any companion-plan task;
the freeze and dry run, `tillr-trace benchmark`, and the Explorer are already implemented.

1. 🔒 **OQ-MB1: How big should the first replay round be, and how much may it spend?**

   You decide to try a round. Each shortlisted task is run again from its starting commit, once on the model that originally did it, as a control, and once on each other model you want to see. You then read one packet per task. Nothing has been replayed yet, so nobody knows whether a replay reproduces a gate pass or whether a packet is readable.

   - **A - Two tasks, a small estimated exposure.** The cheapest coding task and the cheapest design task, with one other model each. Two packets; the operator watches spending because this is not an enforced runner limit.
   - **B - About half the shortlist.** Several packets, some holding long design documents.
   - **C - The whole shortlist.** One packet for every task, and the largest bill.

   The other model is yours to name.

   <!-- vantage: question id=OQ-MB1 blocked-on="owner-ready-to-run-a-round" leaning="Two tasks, a small estimated exposure (A): the first round's real product is knowing whether the replay and the packet work, and any later cap is better set from its real costs." -->

   _Leaning:_ Two tasks, a small estimated exposure (A): the first round's real product is knowing
   whether the replay and the packet work, and any later automatic cap is better set from its real
   costs.

   Blocked until you are ready to run a round. The choices inside each option are in [Section 8.1](#81-what-a-first-round-can-be-made-of).

   **Answer:**
   > _(empty - fill in when decided)_

2. 🔒 **OQ-MB5: Do you want to read the results without knowing which model made which?**

   You open a packet with three results side by side. You already hold views on these models. If each result is named, those views read along with you. If they are lettered, the cost must be hidden too, because a cheap result beside a dear one gives the model away.

   - **A - Names shown.** Model and cost sit beside each result from the start.
   - **B - Hidden until your notes are written.** Results are lettered and cost is on a second page. You write your notes, then open the key. You may open it first.
   - **C - Hidden for design tasks only**, where taste weighs most; coding packets show names.

   <!-- vantage: question id=OQ-MB5 blocked-on="owner-ready-to-run-a-round" leaning="Hidden until your notes are written (B): a rubric found while knowing the names inherits the views you already hold." -->

   _Leaning:_ Hidden until your notes are written (B): a rubric found while knowing the names inherits the views you already hold.

   Blocked until a round is approved; no packet exists before then.

   **Answer:**
   > _(empty - fill in when decided)_

3. 🔒 **OQ-MB10: Should the runner add automatic cost enforcement beyond its timeout?**

   `tillr-trace benchmark` already stops every cell at `--timeout` (ten minutes by default) and
   records the result as `timeout`. It does **not** have a round spending limit or an active stop at
   three times the original's recorded cost, and a wall-clock timeout is not a spend cap. For the
   first round the operator procedure is to choose a task-appropriate timeout, estimate a round from
   the original costs, monitor provider/accounting telemetry, and stop the command if its exposure
   becomes unacceptable. Automatic cost enforcement is deferred, not supplied by the timeout.

   - **A - Defer automatic enforcement.** Keep the explicit timeout plus operator monitoring for the first round; use its measured costs to specify a later cap.
   - **B - Build a three-times-cost stop.** Extend the trace runner to terminate a live cell once available accounting reaches three times that case's original cost, while retaining partial output as a stopped outcome.
   - **C - Build a round-level spend cap.** Stop before starting more cells when the recorded total reaches an operator-supplied amount; combine it with the existing per-cell timeout.

   <!-- vantage: question id=OQ-MB10 blocked-on="owner-ready-to-run-a-round" leaning="Defer automatic enforcement (A): the first timeout-bounded round should establish real cost behavior before a cost stop is specified." -->

   _Leaning:_ Defer automatic enforcement (A): the timeout and operator procedure bound the first
   invocation, and its measured costs should define the later enforcement rule.

   Blocked until a round is approved. A timeout is already shipped; only automatic spend enforcement
   remains undecided.

   **Answer:**
   > _(empty - fill in when decided)_
