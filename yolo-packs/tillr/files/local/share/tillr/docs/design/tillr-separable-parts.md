---
title: "What tillr promises a consumer, what it changes for one, and what it will not change"
status: accepted
stage: BUILT
updated: 2026-12-03
tags:
  - tillr
  - design
  - store
  - boundaries
summary: "What tillr promises a program other than its own loop: the stable surface of commands and records, what is internal, how a breaking change is announced, and the state of each request an example consumer, a bug-finding pipeline that lands nothing, makes of tillr. All five unheld companion-plan tasks (s1 through s5 in tillr-separable-parts-plan.md: P3, P2, P4, the remaining D-FQ3 output/receipt surfaces, and P6) have landed on HEAD (7aca104c, e375b693, c988c8df, a3f0cb26, d6454051) while OQ-FQ7 and OQ-FQ8 remain blocked on AutoQA leaving the Icebox."
next: "None for unheld consumer work — tasks s1 through s5 in tillr-separable-parts-plan.md have landed (7aca104c, e375b693, c988c8df, a3f0cb26, d6454051); OQ-FQ7 and OQ-FQ8 stay blocked until AutoQA leaves the Icebox."
depends-on:
  - tillr-core-and-git-landing.md
  - ../reference/tillr-item-graphs.md
  - ../reference/tillr-judge-and-lifecycle.md
  - tillr-idea-pipeline.md
---

# What tillr promises a consumer, and what it will not change

> **Delivered copy.** This is `docs/design/tillr-separable-parts.md` from this repository at commit `61085a8a9f` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Built for all unheld consumer work, verified on `HEAD` (`3e35c17dc7d5`, 2026-12-03).
MEASURED: `go -C tools/tillr test ./tillrdocs -run 'TestExplicitStore|TestConsumerContract'` passed
(exercising the explicit-store standalone recipe end to end on a fresh store outside Git and
checking every face, flag, and record constant in
[the consumer contract reference](../reference/tillr-consumer-contract.md)), and all five
companion-plan slices in [`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md)
(`s1`–`s5`, [Section 3](#3-proposed-work)) landed with tests: standalone plain-command
`tillr run exec` and stock `command` adapter (`s1` / `P3`, `7aca104c`), explicit-store standalone
recipe (`s2` / `P2`, `e375b693`, `8035a56e`), published consumer contract and dated change feed
(`s3` / `P4`, `c988c8df`), `drain.node-output-accepted` events and CLI output/receipt printing on
`tillr item show` (`s4` / `D-FQ3`, `a3f0cb26`), and shared `/proc` liveness with `interrupted`
reporting on `tillr run status` (`s5` / `P6`, `d6454051`), alongside `P1`
([`tools/tillr/examples/recorded-verdict/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/examples/recorded-verdict/)) and `P5`
(terminal and charter-state guards). Remaining core charter units live in
[the unbuilt charter units](tillr-core-and-git-landing.md#85-the-unbuilt-units). Only
[`OQ-FQ1`](#decision-ledger) and the 2026-11-17 graph-change ruling
([Section 7.2](#72-graph-change)) are owner rulings; `D-FQ1` through `D-FQ5` and the
companion-plan slices are the designer's decisions, which the owner may overturn. The commands
behind the behavior claims are in [Evidence](#evidence).

> **In short.** tillr is a general core plus one definition per use, and Git landing is the first
> definition. A second project uses the core through commands and records, never through Go
> packages or SQL, and tillr announces every change to that surface.

**Why it matters.** A consumer builds against what this document promises. A promise that is stale
costs it a wrong build; [Section 2](#2-the-contract-between-tillr-and-a-consumer) is the
part it relies on.

**Cost.** tillr keeps a stable surface of commands and records for a second project, and announces
every change to it.

**Start at [Section 2](#2-the-contract-between-tillr-and-a-consumer)**, the contract, then
[Section 7](#7-a-consumers-requests-and-the-state-of-each) for the fate of each request.

**Needs your ruling:** None. [OQ-FQ7](#OQ-FQ7) and [OQ-FQ8](#OQ-FQ8) are blocked until
[AutoQA](tillr-autoqa.md) leaves the Icebox, and hold none of Tasks `s1` through `s5` in
[`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md). `D-FQ1` through `D-FQ5` in
[the ledger](#decision-ledger) are the designer's decisions, which the owner may overturn.

**Reads with:** [Implementation plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md),
[the toolbox mandate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-toolbox-mandate.md) (the short list of what tillr builds and
what a consumer builds),
[tillr-core-and-git-landing.md](tillr-core-and-git-landing.md) (the direction
this sits under, and its unbuilt units), [tillr-charter-kinds-moves-and-owner-handoff.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md)
(two item kinds, decision moves and non-finishing owner handoffs),
[tillr-non-landing-workflow-gaps.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md) (non-landing `evaluator_slot`,
skippable preconditions, `release-run` and plain-directory boundaries),
[tillr-item-graphs.md](../reference/tillr-item-graphs.md) (graphs inside
one item), [tillr-judge-and-lifecycle.md](../reference/tillr-judge-and-lifecycle.md) (item states),
[tillr-idea-pipeline.md](tillr-idea-pipeline.md) (item kinds and child items),
[board-utilities.md](../reference/board-utilities.md) (the process-and-record seam),
[the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md) (which keeps this contract's lane names as aliases).

## For a consumer's agent

Read, in this order:

1. [The tillr design index](../tillr/design-status.md), which the tillr pack ships.
2. [Section 2](#2-the-contract-between-tillr-and-a-consumer): what you may rely on.
3. [Section 7](#7-a-consumers-requests-and-the-state-of-each): each request and its state.
4. The worked example under `examples/recorded-verdict/` in the core library: a store that lands
   nothing, run from an empty directory.

Where the real thing differs from what this document says, that is a defect in tillr or in this
document. [Section 2.4](#24-how-requests-and-answers-travel) says how a reply travels.

A **definition** is the layer that turns tillr's core into one use, and the **landing definition**
is the one for Git landing. [The vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md) names the layer a **charter**
and the first use **`git-landing`**; the code and the flag `--definition` keep the older word.

---

## The words this document uses

- **Product QA:** the example consumer this document uses: a bug-finding pipeline that runs tillr
  stores of its own and lands nothing.
- **AutoQA:** not Product QA. [tillr-autoqa.md](tillr-autoqa.md) is tillr's own design for a
  standalone exploratory-testing tool, aimed first at tillr itself.
- **Consumer:** a program other than tillr's own loop that uses tillr's commands on a store.
- **Store:** tillr's SQLite database of items, runs and events.
- **Face:** one subcommand of a tillr program, such as `tillr item apply`. **Record:** the JSON
  document a face reads or writes, in the envelope [board-utilities.md](../reference/board-utilities.md)
  defines.
- **Drain:** the loop that plans, runs, gates and lands items. **Keeper:** the program that restarts
  the drain when it exits ([`tillr-drain keep`](../../tillr-drain/keep/keep.go)).
- **Lane:** a leased slot with its own directory, where one run executes. **Lease:** the claim on a
  lane.
- **Gate:** the check run on a candidate commit. **Lander:** the program that puts a gated commit
  on the trunk.
- **Workflow, graph and node:** as defined in [tillr-item-graphs.md](../reference/tillr-item-graphs.md).
- **Criterion:** one testable condition on an item. **Verdict:** a ruling on one criterion.
- **Hold:** the planner's named reason for not dispatching an item.
- **`no_commit` exit:** a workflow's declaration that its item finishes without a commit, so no
  gate or landing runs.
- **Unshared item:** an item in a store that no tracked document declares, so it cannot be rebuilt
  by deleting the store and syncing.

---

## 1. What tillr will change

### 1.1 Now, or queued at once

**A1. Every read face and the planner answer on a store the drain never opened.** Built: after
`tillr store init` alone, `tillr view waiting`, `tillr drain why` and `tillr run lanes` exit 0.

- **Promised:** every read face exits 0 on a store holding only `init` and `apply`.
- **Not promised:** that a write face creates another utility's tables.

**A2. A raw `tillr item state` cannot forge or undo a finished item.** Built
(`checkTerminalEvidence` in [`terminal_evidence.go`](../../tillr-item/item/terminal_evidence.go)
and `SetStateWithReceipt` in [`state.go`](../../tillr-item/item/state.go)): a raw write that would leave a
finished state is rejected unless the charter's transitions list the move with `--reason` (and a
valid item target when `--resolves-via` names an item); under `git-landing`, a raw move *into*
`landed` is rejected without every criterion done (`landed-criteria-unmet`) and a landing receipt
(`landed-receipt-missing`), and a move into `resolved-elsewhere` without `--resolves-via` is
rejected (`resolved-pointer-missing`); under `completes: "hook"`, `tillr item state --require-verdicts`
refuses a move into a finished state when any criterion lacks a current verdict (`criteria-unjudged`,
called by `CompleteItem` in [`hook_completion.go`](../../tillr-drain/drain/hook_completion.go)).

- **Promised:** a finished item stays finished against a raw writer, and moves into finished states
  check the charter's terminal evidence.
- **Not promised:** a check of *who* may write a state; actors are recorded, not authorized.

**A3. The explicit-store route is written down.** Built (`e375b693`, `8035a56e`; Task `s2` / `P2`
in [`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md)). Every face takes `--store`,
and a plain command runs as a leased run with an end cause on a store the drain never opened. A
store has one dispatcher: the drain holds an item whose run it did not dispatch as
`run-link-missing` (`retryHoldReason` in [`plan.go`](../../tillr-drain/internal/planner/plan.go)).

- **Promised:** a recipe in [`SKILL.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/tillr-operating/SKILL.md)
  whose every command is checked to answer `--help` and exercised end to end by
  [`tools/tillr/tillrdocs`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/tillrdocs).
- **Not promised:** two dispatchers on one store, ever.

**A4. Plain commands run through `tillr run exec` without an agent adapter stub.** Built
(`7aca104c`; Task `s1` / `P3` in
[`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md)). `Exec` in
[`exec.go`](../../tillr-run/run/exec.go) executes `backend: "command"` (`command` and
lane-relative `working_dir`) without `pause-kind` or `extract-report`, setting `route: ""` and
`spend_status: "not-applicable"`; `execFace` in [`tools/tillr-run/main.go`](../../tillr-run/main.go)
skips `run.ResolveBackendsDir()` when `--backends-dir` is omitted for `backend: "command"`; and
[`tools/tillr-run/backends/command/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-run/backends/command/) ships a tracked
`command` adapter (`pause-kind` declaring `cannot-resume`, `extract-report` writing an empty
report) for callers passing `--backends-dir`.

- **Promised:** running a plain command via `tillr run exec` with no agent backend directory and a
  tracked `cannot-resume` `command` adapter when `--backends-dir` is supplied.
- **Not promised:** resuming a plain command.

**A5. The contract is published, and each change to it is recorded.** Built (`c988c8df`; Task `s3` /
`P4` in [`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md)).
[The consumer contract reference](../reference/tillr-consumer-contract.md) publishes
[Section 2](#2-the-contract-between-tillr-and-a-consumer) alongside a dated
[Changes](../reference/tillr-consumer-contract.md#changes) feed.

- **Promised:** the contract in a tracked reference (`docs/reference/tillr-consumer-contract.md`), a
  test in [`tools/tillr/tillrdocs`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/tillrdocs) that every face, flag and record
  kind it names exists, and a dated line in it for every change to the stable surface.
- **Not promised:** that the surface stops changing; only that a change is announced.

### 1.2 On the existing design path

- **B1. Command nodes.** Built (`ResolveCommand` in
  [`workflow.go`](../../tillr-drain/workflow/workflow.go), reading
  `<root>/config/tillr/commands.json` under the drain's `--root`, and `CommandOnlyWorkflows` in
  [`command.go`](../../tillr-drain/drain/command.go)). **Not promised:** skipping a node whose
  inputs did not change (clean precondition skipping is built in
  [`tillr-non-landing-workflow-gaps.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#3-skippable-command-preconditions-when_outcome-skip-and-optional-inputs-d-nlw2-oq-nlw1),
  [`OQ-NLW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#OQ-NLW1)).
- **B2. Node outputs.** Built: `acceptNodeSettlementWithDelivery`
  ([`node_outputs.go`](../../tillr-drain/drain/node_outputs.go)) records name, type, sha256
  and location per accepted output and emits `drain.node-output-accepted` (`a3f0cb26`; Task `s4`),
  served on the Observatory Item API (`readItemGraphIn` in
  [`item_nodes.go`](../../tillr-view/item_nodes.go)) and printed on `tillr item show`
  (`D-FQ3`). **Not promised:** that the drain's table is readable by SQL.
- **B3. Finishing with no commit.** Built: the `no_commit` exit writes `drain.graph-completed`
  ([`workflow_exit_record.go`](../../tillr-drain/drain/workflow_exit_record.go)), and for a
  definition that does not land, `completes: "hook"` runs `complete-item`
  ([`hook_completion.go`](../../tillr-drain/drain/hook_completion.go)) and records
  `lifecycle_reason`, `lifecycle_by` and `resolves_via` on the item; `tillr item show` prints those
  fields and the latest `drain.graph-completed` `no_commit` receipt (`a3f0cb26`; Task `s4`).
  **Not promised:** child items from such an item ([OQ-FQ7](#OQ-FQ7)).
- **B4. The evaluator slot.** Built for both `git-landing` and `completes: "hook"` stores
  (digest-bound `evaluator_slot` before `complete-item` in
  [`tillr-non-landing-workflow-gaps.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#2-digest-bound-exitevaluator_slot-before-complete-item-d-nlw1)).
  A judge is a different actor from the worker it judges.
- **B5. Leases without the drain.** Built: `tillr run exec` claims a lane, leases it, writes the
  end cause and releases it, and `tillr run release` frees a lane by hand. There is no heartbeat,
  on purpose: `run` is one process with nothing resident to renew it. Telling a dead run from a
  live one on `tillr run status` without the drain (`P6`, Task `s5`) landed in `d6454051`
  (`StatusRecordWithLiveness` in [`read.go`](../../tillr-run/run/read.go) and
  [`liveness.go`](../../tillr-run/run/liveness.go)).
- **B6. Events.** A store records `item.add`, `item.update`, `run.allocate`, `run.usage` and
  `run.finish`. **Not promised:** a "purpose" field on run events beyond the node a run belongs to.
- **B7. Dispatch policy.** Built: seat shares, lanes outside the cap and a spend ceiling, beside
  the lane count, the backend policy, and pluggable gate, land and verdict programs. A second
  dispatcher is A3's separate store. **Not promised:** deadlines
  ([C5](#13-what-tillr-will-not-change)).
- **B8. Items fed by `item apply` keep working.** Built: an undeclared item goes to triage instead
  of a hold, and a store where no document block declares any item is left alone.
- **B9. An owner acknowledgment point.** Not built, and no design carries it.
  `tillr view events --since` takes a cursor; a stored "the owner has seen up to here" does not
  exist. A consumer keeps its own cursor.

### 1.3 What tillr will not change

Each row says what holds inside the landing definition. By the owner's decision rule, a choice
that suits Git landing and chafes against another use belongs to each definition and not to the
core, so several of these open up in a consumer's own definition. The reasons are in
[Section 6](#6-why-the-boundary-is-where-it-is).

| | Request | Holds inside the landing definition | What a consumer does | Standing |
| :--- | :--- | :--- | :--- | :--- |
| C1 | New item states per kind | The closed seven-state model. Lifecycle belongs to the definition, so another definition names its own | Names its own finished states in its definition file, as the worked example does | Built: item-page finished projection, per-state finished counts (`finished_by_state` in [`status.go`](../../tillr-view/status.go) and [`serve.go`](../../tillr-view/serve.go)), and per-kind lifecycles (`kinds` / `default_kind`, [`OQ-CK1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)) |
| C2 | Reopening a landed or resolved-elsewhere item | Both are terminal | Lists the move in its own definition's valid moves. Reopening a `closed` item works in the landing definition | Built: the definition's policy |
| C3 | A running step that rewrites the graph freely | Bounded replacement only, no model-written wiring (`D-IG2`, `D-IG3`, `D-IG5`, `D-IG9`) | Keeps its graph in its dispatcher, or one tillr item per finding | Built as charter `graph_policy` (`allow_downstream_insert` and `allow_append_after_finished` in [`definition.go`](../../tillr/definition/definition.go); `InsertGraph` in [`graph_insert.go`](../../tillr-drain/internal/flowgraph/graph_insert.go) and [`graph_proposal.go`](../../tillr-drain/drain/graph_proposal.go)) |
| C4 | An uncertain outside effect as a state inside a graph | No node changes anything outside its worktree | Keeps its send step and its uncertain state. Outside a graph, `blocked` with a waiter works | Built as charter `release-run` ([`tillr-non-landing-workflow-gaps.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#4-shared-dead-pid-liveness-p6-and-charter-release-run-hooks-d-nlw3-oq-nlw2), [`OQ-NLW2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#OQ-NLW2)) |
| C5 | Deadlines and clocks in the plan | No timers | Orders and times work in its dispatcher | Withdrawn |
| C6 | A Go library as the connection | Processes and records | Calls the commands in [Section 2](#2-the-contract-between-tillr-and-a-consumer) | Withdrawn |
| C7 | Completion by "an artifact recorded and judged" | A landing completes an item; another definition completes on its hook's recorded verdict | Declares `completes: "hook"` in its definition file | Built |
| C8 | A second loop and keeper beside the first, in one root | The keeper finds a loop by its working directory and locks per root (`FindLoop` in [`tools/tillr-drain/keep/keep.go`](../../tillr-drain/keep/keep.go)) | Runs a loop with its own store and root | Withdrawn |

---

## 2. The contract between tillr and a consumer

The authoritative contract and its dated change feed live in
[the consumer contract reference](../reference/tillr-consumer-contract.md). The subsections below
summarize it and preserve existing section anchors.

### 2.1 The stable surface

A consumer may rely on these. A change to any of them is announced as
[Section 2.3](#23-how-a-consumer-learns-of-a-breaking-change) says.

- **Commands:** each program as `tillr-<noun> <face>`, or through the umbrella as
  `tillr <noun> <face>`.
- **Faces a consumer may call:**
  - `tillr-store init`, `check`, `events`;
  - `tillr-item apply`, `list`, `show`, `state`, `close`, `reopen`, `verdict`, `judge`, `decision`,
    `mail`;
  - `tillr-run exec`, `status`, `lanes`, `release`;
  - `tillr-view status`, `events`, `waiting`, `passes`, `lanes`, `running`;
  - `tillr-drain why` and `plan`, which only read; and `tillr-drain once` and `loop` on the
    consumer's own store and root.
- **Flags:** `--store`, `--input`, `--now`, `--root`, `--item`, `--lane-root`, `--backends-dir`,
  `--since`, and `--definition` on `tillr-store init`. No face defines `--format`. Store access is
  always explicit: no standalone face opens the live store on its own.
- **Exit codes** ([exit.go](../../tillr/record/exit.go)): 0 done, 1 a negative decision, 2
  usage, 3 store or record version incompatible, 4 an outside dependency prevented a decision,
  5 an internal error.
- **Record envelope:** `record_version`, `kind`, `id`, `producer`, `created_at`, `subject`,
  `payload` and an optional `idempotency_key`. The version is 1 (`SupportedVersion` in
  [envelope.go](../../tillr/record/envelope.go)), and a reader refuses a version it does not
  know.
- **Record kinds a consumer writes:** `item.record` (to `apply`) and `run.request` (to `exec`).
  `Decode` in [`envelope.go`](../../tillr/record/envelope.go) refuses a record whose
  `producer.system` is not `tillr` ("record from another system"), because `producer.system` names
  the record-envelope family; a consumer stamps `"system": "tillr"` and names its own program and
  version in `producer.utility` and `producer.version` (as
  [`finding-confirmed.json`](../../tillr/examples/recorded-verdict/findings/finding-confirmed.json)
  does with `"utility": "product-qa-example"`).
- **What `tillr run exec` sets in a run's environment**
  (`Exec` in [`exec.go`](../../tillr-run/run/exec.go)): `TILLR_RUN_ID`, `TILLR_ITEM_ID`,
  `TILLR_NODE_ID`, `TILLR_LANE_ID`, `TILLR_LOOP_STORE` (when unset), `TILLR_BACKEND`,
  `TILLR_ACCESS`, `TILLR_SEAT`, `TILLR_LANE_DIR`, `TILLR_SCRATCH_DIR`, `TILLR_OUTPUTS_DIR`,
  `TILLR_SESSION_MODE`, `TILLR_RESUME_PROMPT_FILE`, `TILLR_PAUSE_REQUEST`, `TILLR_PROGRESS_FILE`,
  `TILLR_HARNESS_RECORD_FILE`, `TILLR_RUN_EXEC_ID`, `TILLR_LANE_EXEC_ID`, `TILLR_READ_ONLY_GROUP`,
  `TILLR_CHILD_SESSIONS_ROOT` and `TILLR_CHILD_SESSIONS_MARKER`, plus `TILLR_WORKTREE_DIR` on
  worktree targets, `TILLR_NON_LANDING=1` when `non_landing` is set, and `TILLR_EVIDENCE_FILE` when
  staged (the authoritative list lives in
  [the consumer contract reference](../reference/tillr-consumer-contract.md#environment-variables-set-by-tillr-run-exec)).
  Unless `scratch_env` is `false`, it also replaces any inherited durable-scratch variable with the
  run's own scratch directory, `<lane dir>/scratch/<run id>` (`ScratchDir`, aliased as
  `DurableDir`).
- **Names that carry the word "lane"** (`--lane-root`, `TILLR_LANE_ID`, `tillr-run lanes`,
  `tillr-view lanes`) stay as they are; [the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md) keeps them as
  aliases.
- **Kinds a consumer reads:** `run.record`, the item and verdict records `show` prints, and the
  event kinds in the log.
- **The face is `tillr item apply`, not `item add`:** it applies an `item.record` read from
  `--input` as either an add or an update, and writes the event `item.add` or `item.update`
  accordingly (`Apply` in [apply.go](../../tillr-item/item/apply.go), `AddKind` and
  `UpdateKind` in [schema.go](../../tillr-item/item/schema.go)). The name stays
  ([`D-FQ4`](#decision-ledger)).

### 2.2 What is internal, and may change daily

- **Go packages.** Most module packages remain exported across siblings resolved by relative
  `replace` directives (`tools/tillr-drain/internal/`, `tools/tillr-gate/internal/`,
  `tools/tillr-item/internal/`, `tools/tillr-view/internal/`, and `tools/tillr-watch/internal/` are
  module internals, and none of the `github.com/mschulkind-oss/tillr*` modules is published for
  standalone `go get`), and no Go package is a supported consumer interface.
- **The store's schema:** table names, columns and migrations. Read through a face, never SQL.
- **Hold reason names, view text, and file layout** under the drain's root.
- **Anything a module README's "Known Gaps" callout names.**

### 2.3 How a consumer learns of a breaking change

Published in [the consumer contract reference](../reference/tillr-consumer-contract.md#changes)
([A5](#11-now-or-queued-at-once)):

- A change to a record's fields gets a new `record_version`, and readers of the old version are kept
  for one round.
- Every change to the stable surface adds a dated line to
  [the consumer contract reference](../reference/tillr-consumer-contract.md#changes) in the same
  commit, so `git log` on that one file is the change feed.
- The module READMEs' Known Gaps callouts keep saying what is unfinished.

### 2.4 How requests and answers travel

- **A consumer's requests** are written by its agent with the owner, one numbered request per
  entry, each with the behavior it checked. The owner relays them, and
  [Section 7](#7-a-consumers-requests-and-the-state-of-each) holds each with its state.
- **tillr's answers** are this document: [Section 1](#1-what-tillr-will-change) and
  [Section 7](#7-a-consumers-requests-and-the-state-of-each) for each request's fate,
  [the unbuilt units](tillr-core-and-git-landing.md#85-the-unbuilt-units) for what is next,
  [Section 2](#2-the-contract-between-tillr-and-a-consumer) for the contract, and the
  [Open Questions](#open-questions) and [the ledger](#decision-ledger) for what waits on the owner.
- **tillr's designs** reach a consumer's agent through
  [the design index](../tillr/design-status.md), which the tillr pack ships.

---

## 3. Proposed work

*Designer's sequencing decision ([`D-FQ1`](#D-FQ1), [`D-FQ3`](#D-FQ3)); the owner may overturn
this.* All five question-independent build tasks (`s1` through `s5`) in
[`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md) have landed on `HEAD`, alongside
`P1` ([`tools/tillr/examples/recorded-verdict/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/examples/recorded-verdict/)) and
`P5` ([`terminal_evidence.go`](../../tillr-item/item/terminal_evidence.go),
[`hook_completion.go`](../../tillr-drain/drain/hook_completion.go)).

**P3 (`s1` — built in `7aca104c`). Run plain commands through standalone `tillr run exec` and ship
a stock `command` adapter.** *(A4.)*

- `execFace` in [`tools/tillr-run/main.go`](../../tillr-run/main.go) skips
  `run.ResolveBackendsDir()` when `--backends-dir` is omitted and the `run.request` names
  `"backend": "command"`, and [`tools/tillr-run/backends/command/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-run/backends/command/)
  ships a tracked `command/` adapter (`pause-kind` declaring `cannot-resume` and `extract-report`
  writing an empty report) for callers passing `--backends-dir`.
- Tests run `/bin/true` and `/bin/false` through `tillr run exec` with no Git, no `tillr-drain` and
  no external backend directory, asserting `state: "exited"`, `end_cause: "normal-exit"` with
  `exit_code` `0` and `1` (`EndNormalExit` in [`apply.go`](../../tillr-run/run/apply.go)),
  `spend_status: "not-applicable"`, recorded `run.allocate` and `run.finish` events, and zero
  `run.usage` error events (`DescribeSpend` in [`spend.go`](../../tillr-run/run/spend.go) and
  `writeTerminal` in [`exec.go`](../../tillr-run/run/exec.go)).

**P2 (`s2` — built in `e375b693`, `8035a56e`). Document how a program that is not the drain uses
tillr on its own store.** *(A3.)*

- [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/tillr-operating/SKILL.md)
  holds the explicit-store standalone recipe: an explicit `--store`, a `--lane-root` outside the
  checkout, `tillr run exec` for plain commands, and no drain or keeper on that store unless it is
  the sole dispatcher.
- The recipe states that one store has one dispatcher, and names the `run-link-missing` hold the
  drain gives a store with unlinked runs.
- [`tools/tillr/tillrdocs`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/tillrdocs) checks each command in it and runs the
  sequence hermetically on a fresh store outside Git.

**P4 (`s3` — built in `c988c8df`). Publish tillr's consumer contract and record each change to
it.** *(A5.)*

- [The consumer contract reference](../reference/tillr-consumer-contract.md) holds the
  authoritative contract for [Section 2](#2-the-contract-between-tillr-and-a-consumer), and this
  document links to it while keeping its section anchors stable for existing citations.
- [`tools/tillr/tillrdocs`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/tillrdocs) fails when any face or flag it names does
  not answer `--help`, or when any record kind it names is not a constant in the code.
- Its dated [Changes](../reference/tillr-consumer-contract.md#changes) list gains a line in the
  same commit as any change to the stable surface.

**D-FQ3 follow-up (`s4` — built in `a3f0cb26`). Record an event for each accepted node output and
print node outputs and `no_commit` receipts on `tillr item show`.** *(B2, B3,
[`D-FQ3`](#D-FQ3).)*

- `acceptNodeSettlementWithDelivery` in
  [`node_outputs.go`](../../tillr-drain/drain/node_outputs.go) appends
  `drain.node-output-accepted` on each accepted output in the same transaction as `node_artifacts`.
- `Show` in [`show.go`](../../tillr-item/item/show.go) prints accepted `node_artifacts`
  (`node_outputs`) and the latest `drain.graph-completed` `no_commit` receipt (`graph_completed`),
  guarded for stores the drain never opened.

**P6 (`s5` — built in `d6454051`). Let `tillr run status` say when a run's process is gone.**
*(B5, and
[`tillr-non-landing-workflow-gaps.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#4-shared-dead-pid-liveness-p6-and-charter-release-run-hooks-d-nlw3-oq-nlw2).)*

- [`tools/tillr-run/run/liveness.go`](../../tillr-run/run/liveness.go) owns the shared `/proc`
  and runner-owner liveness check, `Exec` stamps `TILLR_LOOP_STORE` on spawned children when unset
  and records `runner_pid` / `runner_start`, and `StatusRecordWithLiveness` in
  [`read.go`](../../tillr-run/run/read.go) makes `tillr run status` report a leased `running`
  run whose runner and marked worker processes are gone as `interrupted` without writing to the
  store.
- [`orphan.go`](../../tillr-drain/internal/procguard/orphan.go) calls `tillr-run/run` for live
  marked-run discovery instead of keeping a separate copy.
- [`status_interrupted_test.go`](../../tillr-run/status_interrupted_test.go) kills a
  standalone `tillr run exec` run with `SIGKILL` and asserts `interrupted` on `tillr run status`,
  with no drain running.

---

## 4. Where the documents disagree

[tillr-autoqa.md](tillr-autoqa.md), tillr's own design for exploratory testing of tillr, is
parked and differs from the code in these places. The code and
[the item-graph reference](../reference/tillr-item-graphs.md) are right in each. None of this
concerns a consumer that files into stores of its own.

1. It describes read faces failing on a fresh store, and a bootstrap that works around it. They do
   not fail (A1).
2. It files confirmed bugs into the tested system's store "solely via `item apply`". Sync is the
   only intake ([tillr-convergence.md](tillr-convergence.md)), and such an item goes to triage
   for its block. Which is right is [OQ-FQ8](#OQ-FQ8).
3. Its `verify_repro` step files a child item from a `no_commit` graph through a `derived_from`
   edge. Those edges are not built, and the drain writes child items only after a landing, which a
   `no_commit` graph never reaches ([OQ-FQ7](#OQ-FQ7)).
4. Its judge stage names `role: "evaluator"`. An agent stage names a `seat` (`D-IG13`), and only
   the policy names a model.

---

## 5. Thirteen general requests, and where each went

Before the numbered lists of [Section 7](#7-a-consumers-requests-and-the-state-of-each), the
consumer asked for thirteen things in general terms. Each is listed with where it went.

| # | Request | Where it went |
| :--- | :--- | :--- |
| 1 | A store that needs neither git nor the drain, where every view works | [A1](#11-now-or-queued-at-once) |
| 2 | Several stores in one workspace, each addressed explicitly, each with its own loop and keeper | [A3](#11-now-or-queued-at-once), [C8](#13-what-tillr-will-not-change) |
| 3 | Outcomes defined by the kind of item, with inconclusive as a first-class outcome | [C1](#13-what-tillr-will-not-change) |
| 4 | Reopening from any finished state, with a reason | [A2](#11-now-or-queued-at-once), [C2](#13-what-tillr-will-not-change) |
| 5 | Graph changes as recorded operations that a running step can request, each applied atomically with its event | [C3](#13-what-tillr-will-not-change) |
| 6 | Steps that are not agents, with declared inputs and outputs | [B1 and B2](#12-on-the-existing-design-path) |
| 7 | Completion that is not a landing, keeping "judged negative" apart from "could not judge" | [B3](#12-on-the-existing-design-path), [C7](#13-what-tillr-will-not-change) |
| 8 | An uncertain outside effect as a state that blocks a retry | [C4](#13-what-tillr-will-not-change) |
| 9 | Leases on their own, with no worktree, brief template or drain | [B5](#12-on-the-existing-design-path), [A4](#11-now-or-queued-at-once) |
| 10 | Dispatch policy a consumer can supply | [B7](#12-on-the-existing-design-path), [C5](#13-what-tillr-will-not-change) |
| 11 | An owner acknowledgment point | [B9](#12-on-the-existing-design-path) |
| 12 | Complete events: each step attempt with its purpose, inputs, actor, time and result | [B6](#12-on-the-existing-design-path) |
| 13 | A Go library as the connection point | [C6](#13-what-tillr-will-not-change) |

---

## 6. Why the boundary is where it is

**tillr is separable where it already is, and that part is made dependable.** The designed seam is
processes and records: each face reads a record and writes a record, and no utility calls another
inside one process. The store, the item face and `tillr run exec` work without git or the drain. A
consumer, a fresh machine and the tests all use them that way.

**tillr does not become a general workflow engine.** The item-graph design draws that line and
enforces it with loader checks: no cycles, no timers, no wiring a model wrote, no node that changes
anything outside its worktree, and one item with one outcome.

**Outcomes per kind.** The landing definition's seven states are closed on purpose: one projector
(the function that turns stored state into displayed state) keeps the board, the counts and the
planner in agreement. A consumer that needs "inconclusive" kept apart from "rejected" names its own
finished states in its own definition; the core does not grow a state for each use.

**Reopening.** In the landing definition `landed` and `resolved-elsewhere` are final, so that a
finished item never quietly returns to the queue. A finding that comes back is a new item that
names the old one, unless the consumer's definition lists the move.

**Graph changes.** A node is fixed once its run is recorded. A planning node may propose replacing
one later node that has not started with a tracked workflow; the drain applies the proposal in one
transaction and records a refused one with its reason (`D-IG3`). Separate deliverables are separate
items (`D-IG2`), and no model writes wiring (`D-IG5`, `D-IG9`).

**Several stores.** The keeper's discovery and lock, the loop's records and lanes, and the default
store path each assume one store per root. A second store gets its own root.

**State in documents.** The rule exists so that deleting the store and running sync rebuilds the
same queue. A consumer whose records are files it can re-import meets the same invariant with its
own importer; tillr does not grow a second sync dialect.

**A Go library.** Records carry a `record_version` and can be versioned. Go packages here change
daily and cannot be versioned cheaply, so linking them would freeze names that are not a contract.

**Does an item hold the record, or point at files?** Both:

- **The store holds what a decision was made against.** Criterion text is stored and frozen, and a
  verdict names its sha256. Verdicts, decisions, states and actors are rows and events.
- **Files hold the bytes.** The item's prose is a document section, named by `body_ref`. Run
  reports, logs and briefs are files the run record points to. Node outputs are files recorded with
  name, type, sha256 and location.

Whatever a verdict relied on is bound by its digest, so an edited file cannot silently change what
was judged.

**Two dispatchers on one store** are never supported: the planner holds the other's items. Keep
the stores separate.

---

## 7. A consumer's requests and the state of each

tillr answers a consumer's requests by building ([OQ-FQ1](#decision-ledger)), so this section maps
each request to what the tree does. Nothing is declined ([`D-FQ5`](#decision-ledger)): a tension
between Git landing and another use puts the choice in the definition, so the answer is the
extension point. "Next unit" is the unbuilt list in
[the direction document](tillr-core-and-git-landing.md#85-the-unbuilt-units).

### 7.1 The use the requests come from

The requests below come from one example consumer, a bug-finding pipeline called Product QA here.
It keeps a queue of its own on tillr's core and has two kinds of item:

- A **finding**: one failure reported by an automated test run. It ends with a verdict.
- A **bug**: one defect, which one or more findings point at. A person approves it and reports
  it.

Neither kind ever makes a commit. Its steps are commands (replay a failure, judge it again) and
read-only agent runs, in a plain directory.

**The shapes the consumer wants**, each of which is what the core has:

- Vocabulary as a data file plus one hook program.
- A generic lifecycle in the core, with each charter naming its finished states.
- Processes and records as the only interface. It does not ask for a Go library.

**The extension points, one case each:**

| Extension point | What the consumer fills it with |
| :--- | :--- |
| Intake | Its own importer calls `tillr item apply`, one item per finding, with an opaque `body_ref` |
| What a node is | A command, a read-only agent run, or a person |
| Where a node runs | A plain directory: no worktree, no Git |
| What completes an item | A recorded verdict, answered by the `complete-item` hook |
| Lifecycle | Finished states of its own, and leaving one only by a recorded move |
| Prerequisites | An item with an open question for the owner is held |
| Outcome vocabulary | Its verdicts and closure reasons, each countable |
| The judge | An actor other than the one whose work is judged |
| The views' vocabulary | The item's evidence on its page, resolved from `body_ref` |

**What it withdrew:** a Go library, deadlines inside tillr's plan, a second loop in one root, a
running step that rewrites its graph freely, and an owner acknowledgment point (it keeps its own
cursor).

### 7.2 Graph change

**Owner ruling, 2026-11-17.** Whether an item may be reopened, and how a graph may change while
it runs, are each charter's policy. The core must not preclude them. A charter declares its valid
state moves, including whether, and from which finished states, an item may leave.

Two changes the core must allow a charter to permit:

- A running step inserts a node directly downstream of itself, with the same output shape and
  its data passed through. A step never replaces itself.
- Nodes are appended to a graph whose every node has finished. The next scheduling pass
  dispatches them.

What the core keeps whatever a charter says: one writer applies each change atomically with its
event, nothing that has started changes or becomes unstarted, and every change passes the check
that the outputs promised to the rest of the graph are still promised.

The consumer needs tracked workflows only, which it can name in advance. It needs child
items from a step, branching on a typed outcome, and reopening as appended steps fed the earlier
result.

### 7.3 The first list

"Today" is what the tree does, checked against the code named in the row.

| Request | Case | Today |
| :--- | :--- | :--- |
| R2-1. Every table created at `store init` | A reader runs before any drain has | Built |
| R2-2. A store declared not to land | A finding never makes a commit | Built: the store records its charter, and a store whose charter is not `git-landing` skips Git, item sync and landing. [The worked example](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/examples/recorded-verdict/) runs it |
| R2-3. Finished states keep a reason, an actor and a pointer, and leaving one is an event | A repeat points at its original; new evidence reopens it | Built: leaving a finished state without a reason is refused as `transition-reason-missing`, and a pointer to an unknown item as `pointer-unknown` |
| R2-4. Raw writes into and out of finished states closed | Nothing rewrites what already ran | Built (`checkTerminalEvidence` in [`terminal_evidence.go`](../../tillr-item/item/terminal_evidence.go), `SetStateWithReceipt` in [`state.go`](../../tillr-item/item/state.go), and `--require-verdicts` in [`hook_completion.go`](../../tillr-drain/drain/hook_completion.go)): moves out require a declared charter transition and `--reason`; moves into `landed` require all criteria done (`landed-criteria-unmet`) and a landing receipt (`landed-receipt-missing`); moves into `resolved-elsewhere` require `--resolves-via` (`resolved-pointer-missing`); hook completion requires current verdicts (`criteria-unjudged`) |
| R2-5. Command steps in workflows, with the item id passed | Replay and re-judge are commands | Built: a stage's kind is `agent`, `command` or `workflow`, and a run's environment carries `TILLR_ITEM_ID` |
| R2-6. Runs, verdicts, decisions and state moves on the item page | One person's audit of one item | Built, except that a move between unfinished states shows no actor or reason ([R3-2](#74-further-requests)) |
| R2-7. A detail panel the charter supplies, resolved from `body_ref` | The item carries one opaque reference; the detail lives in the consumer's store | Built: `itemDetailPayload` (`GET /api/v1/items/{id}/detail` in [`serve.go`](../../tillr-view/serve.go), tested by `TestItemDetailHookOutcomes` in [`item_detail_hook_test.go`](../../tillr-view/item_detail_hook_test.go)) runs the charter `detail` hook and `ItemHookDetailSection` in [`ItemDetailPane.tsx`](../../tillr-view/web/src/components/ItemDetailPane.tsx) renders it |
| R2-8. Outcomes per kind, countable | How many findings a run left inconclusive | Built: `tillr item list --state` counts each state, `ProjectItemState` in [`serveread.go`](../../tillr-view/serveread.go) projects charter finished states as `finished` (`TestCharterFinishedStateProjectsAsFinishedOnItemPage`), and `finished_by_state` in [`status.go`](../../tillr-view/status.go) and [`serve.go`](../../tillr-view/serve.go) counts each finished state ([`non_landing_test.go`](../../tillr-view/non_landing_test.go), [`kind_lifecycle_test.go`](../../tillr-view/kind_lifecycle_test.go)) |
| R2-9. A core that does not preclude a charter's graph changes | [Section 7.2](#72-graph-change) | Built: charter `graph_policy` (`GraphPolicy` in [`definition.go`](../../tillr/definition/definition.go)) declares `allow_downstream_insert` and `allow_append_after_finished`, applied by `InsertGraph` in [`graph_insert.go`](../../tillr-drain/internal/flowgraph/graph_insert.go) and [`graph_proposal.go`](../../tillr-drain/drain/graph_proposal.go) (`TestGraphPolicyDownstreamInsert`, `TestGraphPolicyAppendAfterFinished` in [`graph_policy_test.go`](../../tillr-drain/drain/graph_policy_test.go)) |
| R2-10. No fixed size limit on a graph | A run whose every finding needs a chain of steps | Built: `tillr drain workflow check` reports a graph's size and does not refuse it; a list argument's `most` bound holds as `workflow-invalid` (`needs you` in [`holdrules.go`](../../tillr-drain/holdrules/holdrules.go)), and charter `graph_policy.max_expanded_nodes` (`GraphPolicy.MaxExpandedNodes` in [`definition.go`](../../tillr/definition/definition.go)) holds as `workflow-size-budget` (`needs you`, `owner` mover in [`holdrules.go`](../../tillr-drain/holdrules/holdrules.go), pinned by `TestWorkflowSizeBudgetHoldsPlannedItem` in [`graph_policy_test.go`](../../tillr-drain/drain/graph_policy_test.go)) |
| R2-11. No clock whose only consequence is a kill | An agent works until it is done; a stall detector decides liveness | Built for timeout `0`: a run with `timeout_ms: 0` has no wall kill and no lease expiry; with `timeout_ms > 0` the lease expires at start plus wall plus `LeaseGraceMS` ([`lease.go`](../../tillr-run/run/lease.go)) |
| R2-12. An uncertain outward effect as a state that blocks a retry | A report whose send lost its session | Built as charter `release-run` in [`tillr-non-landing-workflow-gaps.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#4-shared-dead-pid-liveness-p6-and-charter-release-run-hooks-d-nlw3-oq-nlw2) and [`OQ-NLW2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md#OQ-NLW2) |
| R2-13. Time and tokens per step attempt, with their source | The audit of one item | Built: command runs record `spend_status: "not-applicable"` ([`spend.go`](../../tillr-run/run/spend.go)) and are excluded from unreported-spend totals ([R3-5](#74-further-requests)) |
| R2-14. An owner acknowledgment point | "New since you last looked" | Withdrawn |

### 7.4 Further requests

Raised after the consumer ran a charter of its own on the built core. Priority assumes
a person works the queue by hand, so a request that serves only unattended operation is low.

| Request | Priority | Case | Today |
| :--- | :--- | :--- | :--- |
| R3-1. Two item kinds in one charter: per-kind states and moves, or a kind field the moves key on | High | Findings and bugs in one store, joined by edges. With one lifecycle a finding can move into a bug's state; with two stores a bug cannot point at its finding | Built: `Definition.Kinds` (`kinds`) and `DefaultKind` (`default_kind`) with `LifecycleFor` in [`definition.go`](../../tillr/definition/definition.go) (`TestKindsAndLifecycleFor` in [`definition_test.go`](../../tillr/definition/definition_test.go)) declare per-kind lifecycles in one charter, and `itemPayload.Kind` (`kind`) in [`apply.go`](../../tillr-item/item/apply.go) validates and stores each item's kind against the charter (designed in [Two item kinds, recorded decision moves, and hook handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md), [`OQ-CK1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)) |
| R3-2. A reason and an actor stored on a move between unfinished states that the charter marks as a decision | High | A person's decisions to report, approve or hold a bug are what an audit reads | Not built; designed in [Two item kinds, recorded decision moves, and hook handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md) ([`OQ-CK2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK2)): `--reason` or `--by` on such a move is refused as `flag-not-stored` ([`finished_receipt.go`](../../tillr-item/item/finished_receipt.go)) |
| R3-3. A charter's finished states shown as finished | Medium | How many findings are confirmed | Built: `ProjectItemState` in [`serveread.go`](../../tillr-view/serveread.go) checks `item.Finished` (`TestCharterFinishedStateProjectsAsFinishedOnItemPage` in [`non_landing_test.go`](../../tillr-view/non_landing_test.go)) |
| R3-4. `item show` drops the finished-state reason and pointer once the item leaves that state | Medium | A fixed bug that recurs | Built: `SetStateWithReceipt` in [`state.go`](../../tillr-item/item/state.go) clears `lifecycle_reason`, `lifecycle_by` and `resolves_via` when an item transitions out of a finished state |
| R3-5. Not-applicable spend kept apart from unreported spend | Medium | A spend audit of a run made only of commands | Built: `SpendTotals.Add` in [`spend.go`](../../tillr-drain/internal/drainmodel/spend.go) and `readUsage` in [`usage.go`](../../tillr-view/usage.go) ignore `spend_status == "not-applicable"` (`TestCommandNotApplicableSpendNotCountedUnrecorded` in [`non_landing_test.go`](../../tillr-view/non_landing_test.go)) |
| R3-6. `tillr drain workflow check <file>` finds the command registry when given one file | Medium | Checking workflow files before a run | Built: `workflowRoot` in [`workflow.go`](../../tillr-drain/workflow.go) walks upward from `<file>`'s directory for `config/tillr/commands.json` before falling back to Git or the file's directory |
| R3-7. `tillr view waiting` runs when the planner and the server come from the same launcher build | High | "What needs me" | Built: `checkPlannerBuild` in [`siblings.go`](../../tillr-view/siblings.go) compares the source digests in both executable names (`launcherDigest(self.Executable)` and `launcherDigest(planner.Executable)`), not `planner.Digest` (the drain executable's SHA-256), pinned by `TestCheckPlannerBuild` and `TestLauncherBuildsWithNoRevisionRunWaiting` |
| R3-8. A hook's refusal told apart from its crash | Medium | A hook is a program that can fail, and many runtimes exit 1 on an uncaught error | Built: `RunCompleteItemHook` and `parseCompleteItemAnswer` in [`hook_completion.go`](../../tillr-drain/drain/hook_completion.go) treat only valid JSON `{"complete": false, "reason": "..."}` on stdout (exit `0` or `1`) as a deliberate decline, and raise `complete-item-fault` on any uncaught non-zero exit without that JSON ([the hook contract](../../tillr/definition/README.md#completion-and-detail-hooks)) |
| R3-9. No agent backend policy required for a graph of command nodes only | Low | A loop that runs no agent | Built: `CommandOnlyWorkflows` in [`command.go`](../../tillr-drain/drain/command.go) lets `NewLoop` run with `Policy: nil` when every workflow stage is a command (`hook_completion_test.go`) |
| R3-10. An item's open questions shown by `item show` and on the item page | Low | A finding held on a question for the owner | Built: `ShowWithQuestions` in [`show.go`](../../tillr-item/item/show.go) and `itemPost` (`GET /api/v1/items/{id}`) in [`serve.go`](../../tillr-view/serve.go) emit `questions`, `questions_source`, and `questions_state` (`questions-ok`, `questions-unknown`, `design-doc-missing`), and `ItemDetailPane` in [`ItemDetailPane.tsx`](../../tillr-view/web/src/components/ItemDetailPane.tsx) renders them |

### 7.5 The stable-surface corrections

| Correction | State |
| :--- | :--- |
| `--format` is listed and no face defines it | The contract does not list it |
| No face lists items | Built: `tillr item list` |
| `item apply` drops an unknown field | Built; the `producer.system` and `producer.utility` rule is in the contract |
| `run exec` overwrites a scratch-directory variable, undocumented | Documented in the contract |
| The waiting class disagrees between the command and the served answer | Built: [`waiting.go`](../../tillr-view/waiting.go) shares [`holdrules`](../../tillr-drain/holdrules/holdrules.go) with `tillr-drain` (`TestWaitingCLIAndAPI`) |
| A run requested but not started by the drain is held `run-link-missing` | Built: `cancelStaging` in [`item_fault.go`](../../tillr-drain/drain/item_fault.go) calls `retractClaim` in [`unlaunched_claim.go`](../../tillr-drain/drain/unlaunched_claim.go) to retract unlaunched claims (`TestACancelledNodeClaimIsRetractedAndTheNodeIsOfferedAgain` in [`unlaunched_node_claim_test.go`](../../tillr-drain/drain/unlaunched_node_claim_test.go)) |
| An agent step's brief has sections shaped for Git | Built: plain-directory staging (`stagePlain` in [`plain_stage.go`](../../tillr-drain/drain/plain_stage.go)) and [`brief-template-non-landing.md`](../../tillr-run/backends/brief-template-non-landing.md) |

### 7.6 Four questions, answered

1. **A person as a step.** Two shapes. A hold that names the owner between items is built:
   `blocked` with waiter `owner`, the `question-open` hold and `conflict-owner`. A node whose result
   is the owner's recorded answer is not built; the nearest parts are a human verdict under a
   grant, the decision ledger, and the owner-criterion hold in
   [the lifecycle design](../reference/tillr-judge-and-lifecycle.md).
2. **The concern behind the graph caps.** `D-IG4` gives one reason: runaway expansion, and the
   spend that follows it. Expansion is already finite another way, because a cycle among workflow
   files is refused. The guard proposed in its place is the graph's size shown before its first
   node runs, and a budget a definition may set that leads to a named next step for the owner,
   never a silent refusal.
3. **Leases for `run exec`.** With `timeout_ms` above 0 the run is killed at its wall and its lane
   is leased to the start plus the wall plus 300 seconds (`LeaseGraceMS` in
   [lease.go](../../tillr-run/run/lease.go)), after which a reaper may free it as
   `lease-expired`. With `timeout_ms` 0 the lease has no expiry, and only `tillr run release` frees
   the lane. The drain's runs take the second rule (`D-RW1`).
4. **The item page for an item with no workflow.** Such an item is drawn as one node from its run,
   and the page lists every run, whether or not it made a landing candidate.

### 7.7 Questions the requests leave open

Each of the six follow-up questions raised by the requests now either has a home in a dedicated
charter design or is answered in the built tree:

1. **Two kinds (`R3-1`).** Built (`Definition.Kinds` and `LifecycleFor` in
   [`definition.go`](../../tillr/definition/definition.go), `itemPayload.Kind` in
   [`apply.go`](../../tillr-item/item/apply.go)); designed in
   [Two item kinds, recorded decision moves, and hook handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md)
   ([`OQ-CK1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)).
2. **A person's moves (`R3-2`).** Owned by
   [`OQ-CK2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK2) in
   [Two item kinds, recorded decision moves, and hook handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md).
3. **A declared bound on a list argument (`workflow-argument-most`).** Exceeding a workflow's
   declared `most` bound holds the item visibly as `workflow-invalid: workflow-argument-most: ...`
   (`needs you` in [`holdrules.go`](../../tillr-drain/holdrules/holdrules.go)), never dropping
   the item silently, and charter-level `graph_policy.max_expanded_nodes` holds as
   `workflow-size-budget` with `owner` as mover (built in
   [`definition.go`](../../tillr/definition/definition.go) and
   [`holdrules.go`](../../tillr-drain/holdrules/holdrules.go), `D-CG8`).
4. **Hook exit 1 (`R3-8`).** Built in `RunCompleteItemHook` and `parseCompleteItemAnswer`
   ([`hook_completion.go`](../../tillr-drain/drain/hook_completion.go)): a deliberate decline
   writes `{"complete": false, "reason": "..."}` on stdout, whereas an uncaught exit `1` without
   that JSON object raises `complete-item-fault`.
5. **`producer.system` vs. `producer.utility`.** `Decode` in
   [`envelope.go`](../../tillr/record/envelope.go) uses `producer.system` (`"tillr"`) to
   identify the record-envelope family and leaves `producer.utility` and `producer.version` for the
   consumer's own program name and version ([Section 2.1](#21-the-stable-surface)).
6. **A person as a step.** Non-finishing owner/waiter handoffs at `complete-item` are owned by
   [`OQ-CK3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK3) (`D-CK4`) in
   [Two item kinds, recorded decision moves, and hook handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md);
   no charter has needed a mid-graph `"person"` workflow stage kind beyond `blocked` holds and
   `complete-item` handoffs.

---

## Evidence

The behavior claims in this document were run on `HEAD` (`3e35c17dc7d5`, 2026-12-03; earlier sweeps
on `aab7689f9734`, 2026-11-29, and 2026-11-18) against a fresh store file outside the repository
(`$S`):

```text
tillr store init --store $S; tillr view waiting --store $S    "definition: git-landing ... held []", exit 0
tillr drain why / tillr run lanes --store $S                  exit 0
tillr item state --state landed (criterion open, no landing)  exit 1, item.rejection rule landed-criteria-unmet
tillr item state --state resolved-elsewhere (no pointer)      exit 1, item.rejection rule resolved-pointer-missing
tillr item state --state in-queue (on a landed item)          exit 1, item.rejection: raw writes cannot change a
                                                              finished item
tillr item reopen (landed item)                               exit 1, rule item-not-closed
tillr item close …; tillr item reopen …                       exit 0 both; reopened to in-queue
tillr run exec --store $S --input <run.request> \
  --lane-root <dir> (backend "command", no --backends-dir)    exit 0 (/bin/true) / 1 (/bin/false); end_cause normal-exit;
                                                              spend_status not-applicable; events run.allocate, run.finish
  (absolute working_dir)                                      refused: must be relative to the lane
tillr-item apply (producer.system not "tillr")                exit 2: record from another system
tillr-view status --format json                               exit 2: flag provided but not defined: -format
fd -t d internal tools/                                       tools/tillr-drain/internal/, tools/tillr-gate/internal/,
                                                              tools/tillr-item/internal/, tools/tillr-view/internal/,
                                                              tools/tillr-watch/internal/
go -C tools/tillr test ./tillrdocs \
  -run 'TestExplicitStore|TestConsumerContract'               ok (explicit-store recipe + consumer-contract check)
```

**Verified on `HEAD` (`3e35c17dc7d5`, 2026-12-03):**

- **All five companion-plan slices (`s1`–`s5`):** `s1` (`7aca104c`, standalone plain-command
  `tillr run exec` and `tools/tillr-run/backends/command/`), `s2` (`e375b693`, `8035a56e`,
  explicit-store standalone recipe in `SKILL.md` and `tillrdocs` test), `s3` (`c988c8df`,
  `docs/reference/tillr-consumer-contract.md` and `tillrdocs` checks), `s4` (`a3f0cb26`,
  `drain.node-output-accepted` events and `node_outputs` / `graph_completed` on `tillr item show`),
  and `s5` (`d6454051`, shared `/proc` liveness in `tools/tillr-run/run/liveness.go` and
  `interrupted` reporting in `StatusRecordWithLiveness`).
- **Two drain loops with different roots on one machine:** supported (`isFaceForRoot` in
  [`keep.go`](../../tillr-drain/keep/keep.go) scopes loop discovery and `.tillr/keep.lock` to
  `--root`, and `LiveRunProcessIDs` in [`liveness.go`](../../tillr-run/run/liveness.go),
  called from [`orphan.go`](../../tillr-drain/internal/procguard/orphan.go), scopes `/proc`
  worker scans by `TILLR_LOOP_STORE`).
- **Go module publication:** not published for standalone `go get`; sibling `go.mod` files (such as
  [`tools/tillr-drain/go.mod`](../../tillr-drain/go.mod)) require `v0.0.0` with local
  `replace => ../tillr*` directives.

---

## Open Questions

Two questions, both blocked. Neither asks anything of the owner until what it waits on exists.

7. 🔒 **OQ-FQ7: Should work that finishes without a commit be able to file child items inside tillr?**

   A consumer's investigation finds that one reported finding is really two bugs. Its work never
   lands a commit, and tillr files child items only after a landing, so tillr cannot file the two
   bugs from that work. The consumer files them itself with `tillr item apply`, and that works.

   - **A — Yes.** tillr files the children when the work settles, the same single-writer moment a
     landing is.
   - **B — No.** The consumer's own dispatcher files them.

   <!-- vantage: question id=OQ-FQ7 blocked-on="the owner taking the AutoQA design out of the Icebox" -->

   Waits on a consumer that needs tillr, and not its own dispatcher, to file the children. There is
   none: the example consumer files them itself, and tillr's own [AutoQA](tillr-autoqa.md), which has the
   same need, is parked. When one appears, the question belongs to
   [the idea pipeline](tillr-idea-pipeline.md), whose ruling on child items it would amend.

   **Answer:**

   > _(empty — fill in when decided)_

8. 🔒 **OQ-FQ8: How does a bug that tillr's own AutoQA confirms get into tillr's queue?**

   tillr's own AutoQA design files the bugs it confirms into the store of the system it tests,
   which for tillr is tillr's own queue. It is not a consumer's question: a consumer files only into stores of its own.

   - **A — As a document block** that AutoQA writes and sync imports.
   - **B — Through `tillr item apply`, with a store setting** that exempts such items from needing
     a block.
   - **C — Through `tillr item apply`,** so the bug arrives without a block and triage writes one.

   <!-- vantage: question id=OQ-FQ8 blocked-on="the owner taking the AutoQA design out of the Icebox" -->

   Waits on the AutoQA design, which is parked and has no code. When it is picked up, this question
   moves to [tillr-autoqa.md](tillr-autoqa.md).

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Three kinds of row, kept apart on purpose.

### The owner's rulings

| ID | Ruling | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-FQ1 | tillr answers a consumer's requests by building as much as possible for it to try, not by a written proposal and a further round of talk. | 2026-11-17 | [Section 7](#7-a-consumers-requests-and-the-state-of-each) | ✅ |

### The designer's decisions

None is the owner's ruling, and the owner may overturn any of them ([`D-PR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#decision-ledger)).
Under [`OQ-PR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR8) (2026-11-27), all five unheld build
tasks in [`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md) (`s1` through `s5`)
have landed on `HEAD`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-FQ3 | "Are P1 to P4 queued now, and P6 after?" Closed by the designer's [`D-FQ1`](#D-FQ1). | 2026-11-18 | [Section 3](#3-proposed-work) | ✅ (`s1`–`s3`, `s5`) |
| <a id="D-FQ1"></a>`D-FQ1` | **Designer's decision; the owner may overturn it.** P2, P3, P4 and P6 needed no ruling and were built (`s1`–`s3` and `s5` in [`tillr-separable-parts-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-separable-parts-plan.md): `7aca104c`, `e375b693`, `c988c8df`, `d6454051`), P6 last (`s5`). **Evidence:** each of the first three was hours of work, and nothing they waited on remained. **Rejected:** holding them for the owner, who decides direction and leaves item filing to the engineer. | 2026-11-18 (built 2026-12-02) | [Section 3](#3-proposed-work) | ✅ (`s1`–`s3`, `s5`) |
| OQ-FQ6 | "Should the raw state face stop moving items out of a finished state before the rest of the terminal-state block lands?" Closed by the designer's [`D-FQ2`](#D-FQ2). | 2026-11-17 | [Section 1.1](#11-now-or-queued-at-once) | ✅ |
| <a id="D-FQ2"></a>`D-FQ2` | **Designer's decision; the owner may overturn it.** Moves out of and into finished states enforce charter transitions and terminal evidence on both `state` and `apply`. **Evidence:** finished work must neither quietly return to the queue nor enter a terminal state without its required verdict or receipt. **Rejected:** leaving finished states unguarded behind other lifecycle items; and an operator-only flag for writing `landed`, an authorization rule no design has. | 2026-11-17 | [Section 1.1](#11-now-or-queued-at-once) | ✅ |
| <a id="D-FQ3"></a>`D-FQ3` | **Designer's decision; the owner may overturn it.** Three adjustments apply to command nodes (the registry is read from under the drain's `--root`), node outputs (each accepted output emits `drain.node-output-accepted` and `tillr item show` prints them) and the exit condition (`tillr item show` prints the charter receipt and the latest `drain.graph-completed` `no_commit` receipt). All three are built (`ResolveCommand`, `complete-item` receipts, and Task `s4` in `a3f0cb26`). | 2026-11-18 (built 2026-11-30) | [Section 1.2](#12-on-the-existing-design-path), [Section 3](#3-proposed-work) | ✅ (`s4`) |
| <a id="D-FQ4"></a>`D-FQ4` | **Designer's decision; the owner may overturn it.** The face stays `tillr item apply`. **Evidence:** it adds or updates, and records which as the event. **Rejected:** `item add`, which misnames an update. | 2026-11-18 | [Section 2.1](#21-the-stable-surface) | ✅ |
| <a id="D-FQ5"></a>`D-FQ5` | **Designer's decision; the owner may overturn it.** Every one of the fourteen requests of the first list is accepted, and none is declined. **Evidence:** the owner's decision rule, that a tension between Git landing and another use puts the choice in the definition. | 2026-11-17 | [Section 7.3](#73-the-first-list) | Partly (remaining charter units in [`tillr-core-and-git-landing.md`](tillr-core-and-git-landing.md#85-the-unbuilt-units)) |

### Closed without a decision

| ID | What happened | Date | Now lives in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-FQ2 | "Should a finished item record how it ended, in words its kind defines?" Superseded: lifecycle is the definition's, so each definition names its own finished states, and the worked example ends items as confirmed, rejected, inconclusive, repeat or tooling fault. Per-finished-state counts in the views are built (`finished_by_state` in [`status.go`](../../tillr-view/status.go) and [`serve.go`](../../tillr-view/serve.go), tested in [`non_landing_test.go`](../../tillr-view/non_landing_test.go)). | 2026-11-18 | [The direction](tillr-core-and-git-landing.md) | ✅ |
| OQ-FQ4 | "Are tillr's commands and records the only supported connection for another program?" Nothing left to decide: the request for a Go library was withdrawn, and commands and records are the seam [board-utilities.md](../reference/board-utilities.md) sets. | 2026-11-17 | [Section 2](#2-the-contract-between-tillr-and-a-consumer) | ✅ |
| OQ-FQ5 | "Does tillr hold a design round on an artifact recorded and judged as a second way an item completes?" Superseded: a definition may complete its items on a hook's recorded verdict, with no landing. Anything wider is not asked until a second definition shows a case the hook cannot express. | 2026-11-18 | [Section 1.3](#13-what-tillr-will-not-change) | ✅ |
