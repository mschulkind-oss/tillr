---
title: "Convergence: rebuilding the queue, holds with a mover, and derived copies"
status: accepted
stage: CURRENT
verified: 2026-12-25
verified_commit: d9f5c72f121ebb2da1891ec64fc6816231cd8d9b
covers:
  - tools/tillr-item/item/sync.go
  - tools/tillr-drain/drain/retire.go
  - tools/tillr-drain/drain/document_prerequisite.go
  - tools/tillr-drain/internal/docintake/document_prerequisite.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/internal/boundary/pack_mirror.go
  - tools/tillr-drain/internal/holdcause/
  - tools/tillr-drain/internal/unrelatedstop/
  - tools/tillr-drain/internal/runhistory/readmit.go
  - tools/tillr-drain/internal/whyview/why.go
  - tools/tillr-view/why_pass.go
tags:
  - tillr
  - drain
  - sync
  - holds
  - reference
summary: "How the drain keeps a queue moving: document sync rebuilds the shared queue on a cold store, every hold reason has a class and a mover, post-run holds record a cause statement, two unrelated items with one failure stop dispatch behind one defect item, and the pipeline regenerates derived copies before the gate."
vantage:
  status-chip: true
---

# Convergence: rebuilding the queue, holds with a mover, and derived copies

> **Delivered copy.** This is `docs/reference/tillr-convergence.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-convergence.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-25 against `d9f5c72f121e` by reading the code; no test was run for this stamp. Designer's decisions [`D-TC1`](#D-TC1) through [`D-TC5`](#D-TC5) and [`OQ-TC1`](#OQ-TC1) are open to owner overturn and are preserved in [Why it's this way](#why-its-this-way).

A queue converges when it can be rebuilt from tracked documents, when the drain can work through it, and when each item that is not moving names the act that will move it. Three mechanisms provide this. Document sync is the only way a document's work enters the store. A hold carries a reason that maps to a class and a mover, and a failure shared by unrelated items stops dispatch instead of using up the queue. The pipeline, not the worker, regenerates files that are copies of other files.

| Component | Lives in |
| :--- | :--- |
| Item-block parser and document sync | `tools/tillr-item/item` ([`sync.go`](../../tillr-item/item/sync.go)) |
| Missing-block check and triage | `tools/tillr-drain/internal/docintake` ([`document_prerequisite.go`](../../tillr-drain/internal/docintake/document_prerequisite.go): `DocumentPrerequisites`), `tools/tillr-drain/drain` ([`document_prerequisite.go`](../../tillr-drain/drain/document_prerequisite.go): `triageDecision`) |
| Loop-owned commit before the gate: block retirement and pack mirror | `tools/tillr-drain/drain` ([`retire.go`](../../tillr-drain/drain/retire.go): `prepareCandidate`) |
| Pack mirror renderer call | `tools/tillr-drain/internal/boundary` ([`pack_mirror.go`](../../tillr-drain/internal/boundary/pack_mirror.go): `StagePackMirror`) |
| Hold classes, movers and phrases | `tools/tillr-drain/holdrules` ([`holdrules.go`](../../tillr-drain/holdrules/holdrules.go): `Classes`, `Rules`) |
| Cause statements | `tools/tillr-drain/internal/holdcause` ([`holdcause.go`](../../tillr-drain/internal/holdcause/holdcause.go)) |
| Inputs recorded at dispatch | `tools/tillr-drain/internal/runhistory` ([`readmit.go`](../../tillr-drain/internal/runhistory/readmit.go): `RunInputs`) |
| Stop on one failure across unrelated items | `tools/tillr-drain/internal/unrelatedstop` ([`unrelatedstop.go`](../../tillr-drain/internal/unrelatedstop/unrelatedstop.go)) |
| Read faces | `tools/tillr-drain/internal/whyview` ([`why.go`](../../tillr-drain/internal/whyview/why.go)), `tools/tillr-view` ([`waiting.go`](../../tillr-view/waiting.go), [`why_pass.go`](../../tillr-view/why_pass.go)) |

**Reads with:** [Queue persistence](tillr-queue-persistence.md) (block grammar, scoped roadmaps, rank and residue), [Judge and lifecycle](tillr-judge-and-lifecycle.md) (what a run's ending does to its item), [Seat profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md) (which model runs a seat), [Self-hosted build](../design/tillr-selfhosted-build.md) (delivery of the pack from Git), and [Landing principles](../design/landing-principles.md).

**Terms:**

- **Item block**: an HTML comment directive in tracked Markdown, with its heading and criteria, that declares one queue item. [Queue persistence](tillr-queue-persistence.md#document-item-blocks-and-tillr-item-sync) gives its grammar.
- **Cold store**: a new, empty `.tillr/state.db`, as on a fresh machine.
- **Hold**: the drain's recorded decision not to dispatch an item, with a reason.
- **Mover**: the act that will next change a held item, such as an owner's answer, another item's landing or the loop's next pass.
- **Post-run hold**: a hold placed because of how the item's last run ended.
- **Cause statement**: the recorded stage and normalized error behind a post-run hold.
- **Derived copy** *(coined for this system)*: a tracked file whose whole content follows from another tracked file. It is not a cache, which is untracked and can be deleted.
- **Pack mirror**: the derived copy of tillr's shipped source under `yolo-packs/tillr/files/local/share/tillr/`.
- **Seat**: a role an item may ask for, such as `design` or `review`.

---

## Invariants and boundaries

- **The shared queue rebuilds from the documents ([`D-TC1`](#D-TC1), [`D-TC2`](#D-TC2)).** Delete `.tillr/`, run sync, run the drain: the open work that documents declare is queued again and the drain proceeds. Facts private to one machine do not come back: hand-set order (unless the repository records it), runs, verdicts, landed rows and requests filed only in the store. [What stays private](tillr-queue-persistence.md#what-stays-private-d-rs5) lists them.
- **Sync is the only document intake ([`D-TC2`](#D-TC2), [`OQ-TC1`](#OQ-TC1)).** No seed file exists, and `tillr item seed` is refused with a pointer to `tillr item sync`. A tree that declares no blocks is a valid queue.
- **Sync never rewrites judged work.** Once a criterion carries a recorded state, sync reports a changed definition as frozen. It leaves runs and criterion states alone.
- **A missing block is not a finished item ([`D-TC2`](#D-TC2)).** Absence alone closes nothing. Only the loop's post-worker step removes the block of the item being landed, and it does so in that item's candidate.
- **Every hold reason has a class and a mover ([`D-TC3`](#D-TC3)).** A new reason ships with its row in `Rules`. A reason without a row reads as "needs a cause", so the gap is visible.
- **Nothing re-runs because an input changed.** The inputs in a cause statement are evidence for a reader, not a trigger.
- **The pipeline owns derived copies ([`D-TC5`](#D-TC5)).** A worker edits the source. Tests of the shipped module list assert its structure, never a count.

> [!WARNING]
> **Do not issue a cloned item to revise a judged one.** Sync refuses a new versioned copy of an unfinished item with `clone-of-held-item` and points to `tillr drain retry`. A clone leaves the first item held and splits its history.

> [!WARNING]
> **Do not add a retry door, cooldown or attempt count for a hold reason.** A failure is [diagnosed, not waited out](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out). The fix is the reason's mover, or a defect item when the fault is shared.

### What this mechanism does not cover

- It adds no item state. A hold is a decision beside the item, and its class is resolved when it is read.
- It changes neither the gate's checks nor the squash onto the trunk.
- It commits no queue snapshot, puts no rank in a document and puts no item id in a commit message.
- It does not choose models. [Seat profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md) own the map from seat to model.
- It does not deliver the pack to other machines. The committed pack mirror remains until the [self-hosted build](../design/tillr-selfhosted-build.md#OQ-SH2) replaces it with delivery from Git.

---

## How it works

### Rebuilding the queue from documents

Sync reads tracked Markdown. A directive counts only when its comment opener is the first thing on the line, apart from whitespace, and the line is outside a fenced code block. Prose that mentions a directive inline, or shows one in an example, declares nothing.

For each declared item, sync does one of these:

- **Creates it**, queued, or not started when its document is parked.
- **Updates it** while no criterion carries a recorded state. The operator's seat override survives, and so does a stored workflow that the block omits.
- **Freezes it** when a criterion has been judged. The difference is reported, and only parking, rank and milestone routing still apply.
- **Reports it unchanged** when nothing differs. This makes a repeated sync safe.

A file with a finding, such as a duplicate id or an unknown blocker, writes nothing, while the other files still apply. `--dry-run` reads the same documents and writes nothing.

An open item that no document declares is counted as `unshared_open`, by a sync that reads every document. Filed requests and document-triage items are not counted, because the store itself declares them. Sync does close some items for other reasons, such as a mirrored design whose document is finished, so absence is the only case this rule covers.

### Restoring a missing block

Sync only reports a missing block. The planner acts on it, with the reason `triage-no-block`: it does not build the item, and it dispatches a run on the `design` seat to write the declaration (`triageDecision` in `tools/tillr-drain/drain`). That run may change only the Markdown document under `docs/` that the item's body reference names. Before the gate, the loop checks the run's candidate with sync's own parser and refuses it if the block is absent or has any finding or warning.

The route applies when the landing workflow requires a document (the `design-document` prerequisite) and the documents declare at least one stored item. It skips loop-generated repairs, mirrored design items, owner comments and saved ideas, as well as the items that sync does not count.

Triage gets one completed run for each version of the request. The version is a hash of the item's title, body reference and criteria, so a change of rank does not earn another run.

- **The run leaves the block missing.** The item escalates to [the whale](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#terms), the coordinating session, and is held as `conflict-whale`. The same version is not triaged again. The whale answers the conflict or closes the item, or a changed request starts a new version.
- **The run was interrupted, or its backend failed.** That was not an attempt, and triage is dispatched again.
- **The body reference names no Markdown document under `docs/`.** The item escalates at once, without a run.

> [!NOTE]
> `tillr drain why` skips this check by default and lists it under omitted details. Pass `--questions-index` or `--questions-cmd` to include it.

A decided design removes this route once item comments are retired: see [intake paths](../design/tillr-intake-paths.md#31-the-missing-block-triage-route-goes-with-every-exemption-from-it).

### Preparing a candidate before the gate

When a worker's commit passes its fence check, `prepareCandidate` runs before the gate:

1. It takes in a newer trunk when the candidate needs one.
2. It regenerates the pack mirror for the shipped modules the candidate touched, along with the loop adapter, workflows and support files.
3. It removes the landed item's block from the documents when the item has one.
4. It records the tree it is about to commit, then makes one commit.

The gate therefore judges the tree that will land, with the copies already current. After a restart, the loop accepts an existing preparation commit only when its parent and tree match the record. A candidate for a patch branch skips these steps.

The mirror step does nothing when no mirrored source changed or the repository has no tillr pack. It requires a clean worktree and refuses any change outside the mirrors it selected. When the candidate changes the renderer itself, the candidate's own renderer runs.

### Holds, classes and movers

`Rules` maps each reason to a class, a place, a mover and a phrase for a person to read. The classes separate what needs a person from what waits on other work, on the loop or on a diagnosis. Reasons that no pass writes any longer keep their rows, so old records still read correctly.

> [!NOTE]
> The table is the default, not the only source. `WhyPresentation` classifies some reasons itself before it consults the table: `gate-failed` and `boundary-scope-escape` read as "needs you" there, while the table has "needs a cause" and "waits on work". Compare faces by reason, not by class.

### Cause statements

Six post-run holds record a cause statement as an event when the hold is decided. Each belongs to one stage:

| Hold reason | Stage |
| :--- | :--- |
| `boundary-scope-escape` | `fence` |
| `candidate-no-op` | `no-op` |
| `gate-failed` | `gate` |
| `report-missing` | `report` |
| `run-unjudged` | `run` |
| `run-link-missing` | `run-link` |

The error is taken from the most specific evidence available: failing check ids, refusal detail or conflicting paths, then the hold's own detail, then the run's ending. Normalizing it removes run ids, lane and scratch paths, timestamps and temporary directories. Two runs that fail the same way in different lanes therefore produce the same text.

The statement also carries hashes of the inputs recorded at dispatch: the item block, the workflow definition, the allowed paths, the backend policy and the tillr build. It has none when none were recorded. The base commit is not among them.

### One failure across unrelated items

When two queued items have the same stage and error in their latest cause statements, and their allowed paths do not overlap, the shared part is probably the machinery. The planner then holds each new dispatch as `unrelated-failure-stop`, and the loop files one defect item for that failure. Runs already in flight finish. Loop-generated items are exempt, so the defect item itself can run. The stop ends when the defect item is finished.

The defect item's id is derived from the stage and the error, so the same failure never files a second one. Defect items do not count toward a stop, and neither do items without allowed paths, because an overlap cannot be ruled out for them.

> [!WARNING]
> In a repository that uses tillr but does not hold its source, a fault in tillr's own tooling is reported and no defect item is filed, because that repository cannot fix it (`fileUnrelatedFailureStop`). The planner still holds new dispatches, and the stop line still names the defect item that was not filed. The stop then ends only when the held items no longer share the failure, for example when one leaves the queue or records a different cause.

### Reading why an item is not moving

- `tillr drain why` gives each item's class, place and mover, the cause of a post-run hold, and the dispatch stop when one is in force.
- `tillr view waiting` lists the items that wait, with the same facts and how long each has waited.
- The observatory's `/why` page shows each open item's newest recorded decision, with the latest pass and its age. It falls back to planning afresh when no loop is live or no pass is recorded.

These faces read more than the store: `waiting` also takes the backend policy and the documents' open questions. Run them from the repository whose queue they describe.

### Failure modes

| Failure | What happens |
| :--- | :--- |
| A document has a finding | That file writes nothing, other files apply, and sync exits with findings |
| An open item has no block in any document | The planner sends it to the `design` seat as `triage-no-block`; if the block is still missing after that run, the item is held as `conflict-whale` and the same request is not triaged again |
| A required block is missing at retirement | A conflict is raised for the design seat, and the item is held as `settle-failed` |
| The pack mirror cannot be regenerated | The item is held as `pack-sync-failed`; its worker is not asked to repair the copy |
| A post-run hold has no cause statement | The read faces say so in a cause note |
| A hold reason has no row | It reads as "needs a cause", and the hold-rule test fails |
| One failure recurs only on items with overlapping paths | Dispatch continues, and each item keeps its own hold |

---

## Verification coverage

| Behavior | Test |
| :--- | :--- |
| Each of the six post-run holds carries its stage, error and dispatch-time inputs; other holds carry none | `TestCauseStatementOnEverySixPostRunHolds` in `tools/tillr-drain/drain` |
| The same failure normalizes to one error across lanes and times | `TestCauseStatementNormalizesAcrossLanesAndTimes` in `tools/tillr-drain/drain` |
| A changed block, fence, policy or build re-dispatches nothing | `TestAChangedInputReDispatchesNothing` in `tools/tillr-drain/drain` |
| Triage that leaves the block missing escalates once for each request, and a changed request is triaged again | `TestTriageSettledWithoutBlockEscalatesOncePerRequest` in `tools/tillr-drain/drain` |
| Title, body reference and criteria make a new request version; rank does not | `TestTriageRequestVersionTracksEveryRequestFieldOnly` in `tools/tillr-drain/drain` |
| An interrupted triage run is dispatched again | `TestAnInterruptedTriageRunIsTriagedAgainNotSentToTheOwner` in `tools/tillr-drain/drain` |
| Two unrelated items with one failure stop dispatch and file one defect item, and landing it resumes dispatch | `TestUnrelatedFailureStopStopsDispatchFilesOneDefectAndResumes` in `tools/tillr-drain/drain` |
| Items with overlapping paths do not stop dispatch | `TestUnrelatedFailureStopIgnoresOverlappingPaths` in `tools/tillr-drain/drain` |
| A repository without tillr's source files no defect item for a tillr fault | `TestToolingDefectConsumerRepoNeverFilesTillrLandGateDefect` in `tools/tillr-drain/drain` |
| Every hold reason has a rule | `TestEveryReasonConstantHasAHoldRule`, named in the `holdrules` package comment |

The table lists part of the coverage. Sync's own tests are described in [Queue persistence](tillr-queue-persistence.md).

---

## Current values

Verified at `d9f5c72f121e`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Hold classes | "alarm", "needs you", "parked", "waits on work", "needs a cause", "ready", "moving", "waits on the loop" | `holdrules.Classes` |
| Longest stored cause error | 400 | `holdcause.MaxErrorLen` |
| Cause statement event | `drain.hold-cause` | `internal/holdcause` |
| Dispatch inputs event | `drain.inputs` | `runhistory.InputRecordedKind` |
| Dispatch stop event | `drain.dispatch-stop` | `internal/unrelatedstop` |
| Unrelated items that make a stop | 2 | `unrelatedstop.Find` |
| Defect item id suffix | `unrelated-` and 12 hex digits of the SHA-256 of stage and error | `unrelatedstop.DefectItemID` |
| Preparation commit subjects | `chore: retire landed document block`; `chore: regenerate tillr pack mirror` when no block was retired | `prepareCandidate` |
| `tillr item sync` exit codes | 0 clean, 1 findings, 2 usage, 3 store, 4 Git | `tools/tillr-item` |
| Shipped module list | `tools/tillr/modules/modules.json` | `tools/tillr/modules` |

---

## Why it's this way

Each row is a designer's decision that the owner may overturn, unless it says otherwise. Two reviews of decisions made by agents remain open: [`OQ-PR6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR6) and [`OQ-PR10`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR10).

| ID | Ruling | Why, and what not to do instead |
| :--- | :--- | :--- |
| <a id="D-TC1"></a>`D-TC1` | A directive counts only at the start of a line outside a fence (2026-11-15). | Skipping fences alone reads an inline mention in prose as a malformed block. |
| <a id="D-TC2"></a>`D-TC2` | Sync is the only document intake and is idempotent (2026-11-15). A missing declaration is reported and [triaged on the design seat](#restoring-a-missing-block), and only the post-worker step removes a block (2026-12-22). | Retiring an item because its block is absent turns an editing mistake into lost work. A cloned item leaves the judged one held. |
| <a id="D-TC3"></a>`D-TC3` | Every hold has a class and a mover, post-run holds record a cause statement, and two unrelated items with one failure stop dispatch (2026-11-15). | A retry door for each hold reason repeats the failure without diagnosing it. |
| <a id="D-TC4"></a>`D-TC4` | The read faces say why each unlanded item is not moving, and a new hold or stop ships its row in the same commit (2026-11-15). | Fixing the board one field at a time leaves the next new hold unexplained. |
| <a id="D-TC5"></a>`D-TC5` | The pipeline regenerates derived copies between the worker's commit and the gate, and tests assert structure, never a count (2026-11-15). | Asking the worker makes an unrelated change fail on a stale copy. A pre-commit hook runs outside the pipeline's record. Delivery of the pack from Git is a separate owner ruling, [`OQ-SH2`](../design/tillr-selfhosted-build.md#OQ-SH2) (2026-11-20). |
| <a id="OQ-TC1"></a>[`OQ-TC1`](#OQ-TC1) | No seed file, and no working `seed` face (2026-11-15). | A second intake file beside the documents drifts from them. |
| <a id="OQ-TC2"></a>[`OQ-TC2`](#OQ-TC2) | Superseded by [`D-DSP9`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#D-DSP9): named profiles, chosen per user, map seats to models. | The original position was one tracked map from seat to harness, the adapter that runs a seat's work. Do not restore it here; seat profiles own the question. |
| <a id="OQ-TC3"></a>[`OQ-TC3`](#OQ-TC3) | Withdrawn 2026-11-17 and settled by [`D-JL10`](tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10). | Nothing re-runs because an input changed, and no ending is counted toward a limit. |
