---
title: "Conflict-answer check (conflict-answer@v1)"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: a966775da3f6289974714f27ca8a3e3689226995
covers:
  - config/tillr/workflows/conflict-answer@v1.json
  - tools/tillr-drain/internal/conflictcheck/conflictcheck.go
  - tools/tillr-drain/drain/workflow_defaults.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/workflow_exit.go
  - tools/tillr-drain/drain/design_repeat.go
  - tools/tillr-drain/drain/design_continuation.go
  - tools/tillr-drain/drain/judge_landing.go
tags:
  - tillr
  - drain
  - conflict
  - review
  - workflows
  - reference
summary: "How conflict-answer@v1 runs a fresh read-only review stage (check) over every committing conflict-design answer before it lands, validating code, type, decoder, hook and tracked-config claims across five closed categories without overwriting the blocked item's workflow_selections row, returning tree proof to the warm answer session on contradiction, and stopping for the owner on an identical repeat."
vantage:
  status-chip: true
---

# Conflict-answer check (`conflict-answer@v1`)

> **Delivered copy.** This is `docs/reference/tillr-conflict-answer-check.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-conflict-answer-check.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-03 against `a966775da3f6289974714f27ca8a3e3689226995`.

Every committing `conflict-design` dispatch runs through the tracked two-stage workflow [`conflict-answer@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/conflict-answer@v1.json) (`answer` on `design` followed by `check` on `review`) before the fast gate squashes the answer onto `main` and wakes the blocked item. `check` verifies every repository path, Go symbol or type shape, schema or decoder rule, tracked configuration file, and ledger claim the answer relies on against the live tree at `head_sha`. Any contradiction withholds landing and returns exact tree proof to `answer`'s warm session; an identical repeat, or the fourth consecutive contradiction cycle, stops for the whale (the owner when no whale is active).

| Component | Lives in |
| :--- | :--- |
| Tracked two-stage workflow | [`config/tillr/workflows/conflict-answer@v1.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/conflict-answer@v1.json) (mirrored in `yolo-packs/tillr/files/local/share/tillr/workflows/conflict-answer@v1.json`) |
| Verdict validation, mechanical corrections, citation detection, formatting, repeat key | [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tillr-drain/internal/conflictcheck/conflictcheck.go) (`ValidateVerdict`, `ValidateCorrections`, `ApplyCorrections`, `DiffCitesCodeOrConfig`, `ContradictionKey`, `FormatContradictions`) |
| Planner workflow attachment | [`tools/tillr-drain/drain/workflow_defaults.go`](../../tillr-drain/drain/workflow_defaults.go) (`conflictDesignWorkflow`), [`tools/tillr-drain/internal/planner/plan.go`](../../tillr-drain/internal/planner/plan.go) |
| Node staging and `answer`/`check` settlement | [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) (`advanceNode`, `settleNode`, `validateConflictCheckVerdict`, `settleConflictAnswerContradiction`), [`tools/tillr-drain/drain/node_brief.go`](../../tillr-drain/drain/node_brief.go) |
| Candidate propagation on workflow exit | [`tools/tillr-drain/drain/workflow_exit.go`](../../tillr-drain/drain/workflow_exit.go) (`finishWorkflow`) |
| Warm-session return and repeat detection | [`tools/tillr-drain/drain/design_continuation.go`](../../tillr-drain/drain/design_continuation.go) (`prepareDesignContinuation`), [`tools/tillr-drain/drain/design_repeat.go`](../../tillr-drain/drain/design_repeat.go) (`designEndingKey`, `designRepeatOf`, `routeDesignRepeat`) |
| Post-gate review deduplication | [`tools/tillr-drain/drain/judge_landing.go`](../../tillr-drain/drain/judge_landing.go) (`conflictAnswerArtifacts`), [`tools/tillr-drain/internal/postgatereview/classify.go`](../../tillr-drain/internal/postgatereview/classify.go) |

**Reads with:** [Conflict-answer `write_scope` base](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/conflict-answer-write-scope-base.md) (`NodeBaseSHA` binding and ancestor-safe diff/settlement bases), [Item graphs](tillr-item-graphs.md) (workflow stage, edge, and output rules), [Drain README](../../tillr-drain/README.md) (shipped workflows and return routing), [Review rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md) ([`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger) design fact-and-ledger audit and [`D-RJ6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#D-RJ6) deduplication), [Landing diff review](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md) (the fresh reader, evidence key, and repeated objection), [Judge and lifecycle](tillr-judge-and-lifecycle.md) ([`D-JL9`](tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9) and [`D-JL32`](tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)), and [Designer scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md) (in-session `scout` subagents during drafting).

---

## 1. Terms

Node, seat, workflow, ending, evidence key, and identical repeat keep the meanings in [Item graphs](tillr-item-graphs.md) and [Landing diff review Section 2](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#2-the-words). Candidate, gate, lander, and trunk keep the meanings in [The vocabulary Section 5.4](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#54-checking-and-landing). Three terms are specific to this flow:

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Conflict answer** | A candidate commit under `docs/` written by a `conflict-design` dispatch to resolve a raised `item.conflict` (`OBSTACLE: definition` on a document block or filed request). | Not a non-committing `NEXT-ACTOR: owner` or `NEXT-ACTOR: build` objection, and not the blocked item's own code commit. |
| **Conflict-answer check** | The read-only `check` stage on `review` in `conflict-answer@v1` that verifies every code, type, decoder, hook, and tracked-config claim in a conflict answer against the repository at `head_sha` before landing. | Not criterion retirement on the blocked item, and not critique of design direction or trade-offs. |
| **Tree contradiction** | One falsified factual or config-compatibility claim in a conflict answer's diff, carrying a closed category, the quoted claim, the inspected repository path or symbol, and what `head_sha` holds. | Not a Markdown or style finding, and not an opinion on scope or architecture. |

---

## 2. The `conflict-answer@v1` workflow and attachment

### 2.1 Workflow definition

[`config/tillr/workflows/conflict-answer@v1.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/conflict-answer@v1.json) declares two stages, one edge, and a commit-required exit without an `evaluator_slot`:

- **`answer`:** `kind: "agent"`, `seat: "design"`, `access: "write"`. Reads `conflict.json` and writes the specification update (or ends blocked without committing when naming `NEXT-ACTOR: owner` or `NEXT-ACTOR: build`).
- **`check`:** `kind: "agent"`, `seat: "review"`, `access: "read_only"`, `outputs: {"verdict": "json"}`. Audits the committed diff against `conflict.json` and the live tree at `head_sha`, writing its verdict as strict JSON to the absolute output path printed in the node instructions. The target worktree is read-only, so a relative `artifacts/verdict` path is refused.
- **Edge and exit:** `answer -> check`; `exit` sets `requires_nodes: ["answer", "check"]` and `requires_candidate: "commit_required"`.

```mermaid
flowchart LR
    A["answer (seat: design, write)"] -- "no commit + NEXT-ACTOR: owner/build" --> S["settle objection directly (no check run)"]
    A -- "commits docs/ answer" --> F["fence + item-block + fast doc checks"]
    F -- "refused" --> A
    F -- "green" --> C["check (seat: review, read_only)"]
    C -- "contradiction (first or changed key)" --> A
    C -- "contradiction (identical repeat or 4th cycle)" --> O["whale hold (owner when no whale)"]
    C -- "pass" --> L["gate verdict + squash land + recordBlockAnswer"]
```

### 2.2 Planner attachment and `workflow_selections` isolation

`workflow_selections` is keyed by `item_id` and stores the blocked item's own build workflow. Conflict resolution attaches `conflict-answer@v1` without modifying that row:

- **Attachment (`conflictDesignWorkflow` in [`tools/tillr-drain/drain/workflow_defaults.go`](../../tillr-drain/drain/workflow_defaults.go)):** When `Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tillr-drain/internal/planner/plan.go) dispatches a `conflict-design` turn (`decision.BlockConflict != nil`), it skips `workflow_selections(item_id)` and calls `conflictDesignWorkflow`:
  - If `workflows.default["conflict-design"]` is set in `.tillr.toml`, `loadDefaultWorkflow` loads that ref (`"single-worker@v1"` opts out to single-turn `conflict-design`; an explicit workflow whose `review` seat is unmapped holds on `workflow-unknown-seat`).
  - When no override is set and `policy != nil && policy.Seats["review"] != ""`, `loadWorkflow` attaches `conflict-answer@v1` directly to `decision.Workflow`.
  - When no override is set and `review` is unmapped in `policy.Seats`, `conflictDesignWorkflow` returns `nil` and the dispatch falls back to single-turn `conflict-design`.
- **Blocked-item continuation:** An in-flight workflow (`work != nil && !work.Done`) whose `work.Decision.BlockConflict != nil` stays valid in `Plan` while `item.State == def.Blocked` and `conflict.WaitingOn == "design"`.
- **Node and candidate propagation:** `advanceNode` in [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) preserves `BlockConflict` and `ConflictID` from `answer` onto `check`. When `check` passes, `finishWorkflow` in [`tools/tillr-drain/drain/workflow_exit.go`](../../tillr-drain/drain/workflow_exit.go) copies `BlockConflict` and `ConflictID` onto the resulting `Candidate` so `verify` in [`tools/tillr-drain/drain/loop.go`](../../tillr-drain/drain/loop.go) skips `judgeCandidate` (`item.RecordJudge`) and `retireBlock` and runs `recordBlockAnswer` after landing.
- **Exemptions:** Document-triage dispatches (`ReasonTriageNoBlock` in [`tools/tillr-drain/drain/document_prerequisite.go`](../../tillr-drain/drain/document_prerequisite.go)) and `Pass.OwnerMigration` command runs (`conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go), excluded by `decision.RunRequest.Backend != "command"` in [`tools/tillr-drain/internal/planner/plan.go`](../../tillr-drain/internal/planner/plan.go)) keep single-step behavior.

---

## 3. What `check` receives and audits

### 3.1 Staged inputs and withheld narrative

`check` runs with `access: "read_only"` in a fresh `review` session on the candidate worktree at `answer`'s committed `head_sha`. Staging supplies:

- **`conflict.json`:** the raised `item.conflict` payload (`OBSTACLE: definition`, `CRITERIA`, and `EVIDENCE`).
- **The blocked item's statement:** the saved request words or the item's block section, for scope context only (never for retiring the blocked item's criteria).
- **The cumulative conflict-answer diff (`item_base_sha..head_sha`) and the live repository tree at `head_sha`**, inspected with read-only tools.
- **Prior `answer-contradiction` records on a re-check:** assembled in [`tools/tillr-drain/drain/node_brief.go`](../../tillr-drain/drain/node_brief.go) so a fresh `check` session can verify whether earlier contradictions were resolved or repeated.

`answer`'s narrative report (`PreviousReport`) is withheld from `check`'s brief and staged inputs so verification reads only the committed diff and the tree.

### 3.2 The five closed check categories

`Categories` in [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tillr-drain/internal/conflictcheck/conflictcheck.go) defines the five closed categories `check` audits across `item_base_sha..head_sha`:

| Category ID | What `check` verifies against `head_sha` | Carve-out |
| :--- | :--- | :--- |
| `missing-path` | Every repository file, directory, Go package path, CLI subcommand path, gate check script, or test file the answer cites as existing, or tells the worker to read, call, or edit, exists in the tree. | Paths the answer explicitly marks as new files or subcommands to create in the blocked item's build. |
| `wrong-symbol-or-type` | Every existing symbol, struct, type alias (resolved across imports), function signature, constant, flag table, or switch enumeration exists with the stated container kind, field names, and literal cases. | New types, functions, or flags the answer explicitly specifies for the builder to add, provided they do not collide with an incompatible existing declaration. |
| `wrong-schema-or-decoder` | Every JSON or TOML field name, stage `kind`, enum literal, allowlist string, or strict unknown-key rule attributed to an existing loader or validator matches that loader's code (such as `workflowFields` in [`tools/tillr-drain/workflow/workflow_check.go`](../../tillr-drain/workflow/workflow_check.go) or `Policy.UnmarshalJSON` in [`tools/tillr-drain/internal/policy/policy.go`](../../tillr-drain/internal/policy/policy.go)). | Schema extensions the answer explicitly instructs the builder to add to that loader in the same build. |
| `breaks-tracked-config` | Whenever the answer specifies a validation, lint, or decoding invariant that existing tracked files must pass (`config/tillr/workflows/*.json`, `config/tillr/backend-policy*.json`, `tools/tillr-watch/rules/*.toml`, optional `config/tillr/watch/**`, `config/tillr/commands.json`, `tools/tillr/definition/*.json`), every tracked file in scope satisfies that rule at `head_sha`. | Tracked config files the answer explicitly instructs the builder to change (within the blocked item's write scope) or explicitly exempts in the rule. |
| `ledger-or-conflict-mismatch` | New or amended `D-*` rows do not silently contradict a settled owner ruling in the same or a `depends-on` Decision Ledger ([`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger)), and no factual error named in `conflict.json`'s `EVIDENCE` remains asserted as true in the amended section. | An explicit `Superseded by` or amendment note where the owner has ruled, or an owner-only conflict raised with `NEXT-ACTOR: owner`. |

`check` never critiques architectural taste, decomposition granularity, naming style of newly proposed symbols, prose tone, or alternative designs ([`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger)).

### 3.3 Verdict artifact contract

`check` writes its verdict to the absolute path printed in the node instructions (the run directory's `verdict` output). Before settlement, `checkNodeOutputs` in [`tools/tillr-drain/drain/node_outputs.go`](../../tillr-drain/drain/node_outputs.go) verifies the declared JSON output exists, and `validateConflictCheckVerdict` in [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) calls `ValidateVerdict` in [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tillr-drain/internal/conflictcheck/conflictcheck.go).

Example contradiction verdict:

```json
{
  "verdict": "contradiction",
  "read_paths": [
    "docs/design/example.md",
    "tools/tillr-drain/drain/hooks.go"
  ],
  "contradictions": [
    {
      "category": "wrong-symbol-or-type",
      "path": "docs/design/example.md",
      "claim": "Section 7.2 lists preserve and worktree among the hookFlags entries.",
      "checked": "tools/tillr-drain/drain/hooks.go#hookFlags",
      "symbol_or_key": "hookFlags:preserve,worktree",
      "actual": "hookFlags has no preserve or worktree case; both return nil."
    }
  ]
}
```

`ValidateVerdict` enforces:
- **Strict JSON:** rejects duplicate JSON keys (`splitclosing.UniqueJSON`), unknown fields (`DisallowUnknownFields`), and trailing tokens.
- **Outcome:** `verdict` is `"pass"` or `"contradiction"`.
- **Read coverage:** every `read_paths` entry normalizes to a repo-relative path (`NormalizePath`) and covers every changed file in `item_base_sha..head_sha`. When `verdict == "pass"` and `DiffCitesCodeOrConfig` detects a code or config citation on an added diff line, `read_paths` must also include at least one existing path outside `docs/` (`RootExists`).
- **Contradictions list:** empty when `verdict == "pass"`; non-empty when `verdict == "contradiction"`, with every entry carrying one of the five closed `Categories` plus non-empty trimmed `path`, `claim`, `checked`, `symbol_or_key`, and `actual` strings.
- **Optional mechanical `corrections` list:** on `verdict == "contradiction"`, `check` may include `"corrections": [{"path": "...", "old": "...", "new": "..."}]` when every contradiction is `wrong-symbol-or-type` on a changed `docs/` file. `ValidateCorrections` and `ApplyCorrections` verify each substitution matches once in the diff and once in the target `docs/` file without overlap and that `new` is a live symbol at `head_sha` before `tillr-drain` applies the edit in place while keeping `check` read-only. If validation fails, `tillr-drain` ignores `corrections` and falls back to the normal `answer-contradiction` return.

---

## 4. Settlement, warm-session return, and deduplication

### 4.1 `answer`-stage gates and non-committing bypass

In `settleNode` ([`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go)):

- **Non-committing bypass:** When `answer` makes no commit (`head == base`) and ends `RESULT: blocked`, names `NEXT-ACTOR: owner` or `NEXT-ACTOR: build`, or omits an actor on an empty diff, `settleNode` delegates directly to `reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go)) and `settleDesignStatement` ([`tools/tillr-drain/drain/design_repeat.go`](../../tillr-drain/drain/design_repeat.go)) without dispatching `check`.
- **Mechanical checks before `check`:** When `answer` commits `head_sha`, `settleNode` runs the conflict write-fence check (`blockConflictPaths` in [`tools/tillr-drain/drain/stage.go`](../../tillr-drain/drain/stage.go)), the item-block / forbidden-content guard, and the fast document checks before advancing. Any mechanical failure returns to `answer`'s warm session without spending a `review` run.
- **Pinning `answer` for return:** On green, `settleNode` pins `refs/tillr/runs/<answer-run-id>` at `head_sha` and retains `answer`'s `Decision` (`LaneID`, session id, `RunRequest`) in `designHistory` across `nodeAdvancedKind` ([`tools/tillr-drain/drain/pass.go`](../../tillr-drain/drain/pass.go)).
- **One orphan replay per node:** When an `answer` or `check` runner disappears, the drain may restart that node once in the same attempt. If that replacement is orphaned again, `pendingDecisionInternal` settles the pending node as `settle-failed` instead of producing another `-restart` run. Settlement preserves `answer`'s committed head, closes a stranded run, faults the node, files the routine drain defect, releases the lane, and leaves the conflict awaiting recovery. A healthy node advance clears the orphan marker before the next node starts.

### 4.2 `check` outcomes

| `check` outcome | Trunk and `item.conflict` state | Next action |
| :--- | :--- | :--- |
| **`verdict == "pass"`** | `check` settles passed. The fast gate records `gate.verdict` on `(base_sha, head_sha^{tree})`, `tillr-land` squashes onto `main` with `answer`'s commit message, and `recordBlockAnswer` ([`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go)) marks `item.conflict` `answered` (`waiting_on: "build"`). | The blocked item resumes `plan` or `build` on a trunk holding the verified answer (`D-JL32`). |
| **`verdict == "pass"`, candidate lost before landing** | `check` exited 0 and settled passed, but the lane no longer holds its pending candidate while `item.conflict` is still `status: "awaiting"`, `waiting_on: "design"` with `DesignRunID` naming the `check` run. | Before admission, `reconcileOrphanedConflictChecks` ([`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go)) settles the conflict through the trunk-landing recorder when a final landed receipt for the `check` run exists and its answer can be replayed, and otherwise raises it again with `drain.conflict-check-rearmed`. A repeat holds as `settle-failed` (a triage conflict goes to the owner). Every outcome closes the stale examination and releases its lane lease in the same transaction ([`conflict-check-pass-lost-candidate.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/conflict-check-pass-lost-candidate.md)). |
| **`verdict == "contradiction"` with valid mechanical `corrections`** | `tillr-drain` applies the validated `wrong-symbol-or-type` substitutions in place on the changed `docs/` files (`ApplyCorrections`), commits the mechanical fix, and passes the candidate to the fast gate (`b012253c`). | Avoids a full `answer` + `check` round-trip when every finding is a single unambiguous symbol rename; falls back to `answer-contradiction` if validation fails. |
| **`verdict == "contradiction"`, first or changed key** | Nothing lands; `main` does not move; `item.conflict` stays `status: "raised"`, `waiting_on: "design"` with `DesignRunID` naming the `answer` run (`<attempt-run>-n1`); `drain.design-unanswered` is recorded with cause `answer-contradiction`. | `answer` resumes its warm `design` session at its pinned `head_sha` with the formatted contradiction table (`FormatContradictions`), then a fresh `check` session audits `item_base_sha..head2`. |
| **`verdict == "contradiction"`, identical repeat** | Nothing lands; `routeDesignRepeat` ([`tools/tillr-drain/drain/design_repeat.go`](../../tillr-drain/drain/design_repeat.go)) moves `item.conflict` to the whale when one is active, else to `status: "owner"`, `waiting_on: "owner"` (`ReasonConflictOwner`). | Stops with no retry cap ([`OQ-DR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#decision-ledger), [`D-JL9`](tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)), showing both `check`'s proof and `answer`'s response to the owner. |
| **`verdict == "contradiction"`, cycle ceiling reached** | Nothing lands. When the conflict's consecutive `answer-contradiction` records, counting this one, reach `ContradictionCycleCeiling` (4) in [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tillr-drain/internal/desk/design_repeat.go) (`ContradictionCycles`), `routeDesignCycleCeiling` ([`tools/tillr-drain/drain/design_repeat.go`](../../tillr-drain/drain/design_repeat.go)) routes `item.conflict` to the whale when one is active, else the owner, even when every cycle's tuple set differs. | The hold states the cycle count, the item's reported spend, and the last contradiction table, and names the whale's moves: overrule the check, land by hand, or split and retry. A `tillr drain retry` starts a new generation, because the routed record is not counted as a cycle ([operating rulings 1.9](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)). |
| **Malformed `artifacts/verdict` or unread changed path** | Nothing lands and `answer` is not blamed. | `check`'s session is resumed once naming the schema or unread-path defect; a second malformed output holds on `ReasonJudgeUnreadable`. |
| **`check` moves `HEAD` or leaves dirty files** | The read-only guard in [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) resets the worktree to `answer`'s `head_sha`. | One fresh `check` session runs; a repeat holds as a tooling defect. |

### 4.3 Warm-session continuation and wording-independent repeat key

- **Warm-session return:** When `settleConflictAnswerContradiction` ([`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go)) handles a contradiction, it sets `DesignRunID` to the `answer` run (`<attempt-run>-n1`), never the `check` run (`<attempt-run>-n2`). On the next pass, `prepareDesignContinuation` ([`tools/tillr-drain/drain/design_continuation.go`](../../tillr-drain/drain/design_continuation.go)) checks out the pinned `head_sha`, preserves `KeptItemBaseSHA` so the next `check` still diffs the full conflict answer (`item_base_sha..head2`), and resumes `answer`'s conversation with the table from `FormatContradictions`.
- **Wording-independent repeat key:** `designEndingKey` ([`tools/tillr-drain/drain/design_repeat.go`](../../tillr-drain/drain/design_repeat.go)) delegates `answer-contradiction` to `ContradictionKey` ([`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tillr-drain/internal/conflictcheck/conflictcheck.go)), which sorts and deduplicates `(category, checked, symbol_or_key)` tuples and joins them as:
  ```text
  answer-contradiction\x00<category>\x00<checked>\x00<symbol_or_key>\n...
  ```
  Rewording `claim` or `actual` between fresh `review` sessions produces the same key. Fixing any subset of contradictions shrinks the tuple set and grants another warm `answer` turn; emitting the exact tuple set of any earlier `drain.design-unanswered` event on the same conflict chain matches `designRepeatOf` and escalates to `owner`.

### 4.4 Post-gate review deduplication

`conflictAnswerArtifacts` in [`tools/tillr-drain/drain/judge_landing.go`](../../tillr-drain/drain/judge_landing.go) locates the candidate's latest passing `conflict-answer@v1` `check` verdict on `head_sha` (dispatched after the latest `answer` run). [`tools/tillr-drain/internal/postgatereview/classify.go`](../../tillr-drain/internal/postgatereview/classify.go) treats that artifact as satisfying the post-gate live-design fact-and-ledger audit ([`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger), [`D-RJ6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#D-RJ6)), so `review` does not run twice on the same `head_sha`.

---

## 5. What this does not cover

- Document-triage dispatches (`ReasonTriageNoBlock`) and `ownerMigration` remain single-step dispatches (`conflictDesignWorkflow` is called only for `conflict-design`).
- `check` does not retire criteria on the blocked item (`finishWorkflow` propagates `BlockConflict` so `verify` skips `judgeCandidate` and `item.RecordJudge`).
- `check` does not enforce Markdown style or design taste; document formatting and citation rules are checked by the fast `documents` gate checks before `check` runs.

---

## Why it's this way

Four owner rulings in sibling ledgers set the policy boundaries this mechanism builds within: a narrow `review`-seat fact audit on design changes ([`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger)), a fresh reader on the named `review` seat (`D-DR1` and [`OQ-DR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#decision-ledger)), uncounted returns to the previous session ([`D-JL9`](tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)), and stopping for the owner on a repeated objection ([`OQ-DR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#decision-ledger)). Every `D-CA` row below is a **designer's decision (the owner may overturn this)** settled on 2026-11-22 and built in `51f6fa8a`, `028d902f`, and `756714f9`:

| ID | Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="D-CA1"></a>[`D-CA1`](#D-CA1) | **Designer's decision (the owner may overturn this):** Audit every committing `conflict-design` answer after its commit and before landing in a fresh read-only `review`-seat run (`check`), not in a pre-write `scout` pass alone and not on the `scout` seat. | 2026-11-22, designer | Contradictions in symbol names, hook tables, and strict-JSON rules are introduced while drafting, so a pre-write scout has no draft to check; [`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger) places narrow design fact audits on `review`. |
| <a id="D-CA2"></a>[`D-CA2`](#D-CA2) | **Designer's decision (the owner may overturn this):** Dispatch `conflict-answer@v1` (`answer` on `design` -> `check` on `review` with `outputs: {"verdict": "json"}`) attached directly to the conflict attempt without touching `workflow_selections(item_id)` and without the evaluator slot or `item.RecordJudge` (falling back to single-turn `conflict-design` when `workflows.default["conflict-design"]` is `"single-worker@v1"` or `review` is unmapped with no explicit override). | 2026-11-22, designer | `workflow_selections` holds the blocked item's own build workflow, and `item.RecordJudge` retires the blocked item's criteria; declaring `answer -> check` in `config/tillr/workflows/` keeps conflict verification visible to `node_runs` and `tillr-drain workflow check`. |
| <a id="D-CA3"></a>[`D-CA3`](#D-CA3) | **Designer's decision (the owner may overturn this):** Stage `conflict.json`, the blocked item's statement, `item_base_sha..head_sha`, the tree at `head_sha`, and prior `contradictions[]` while withholding `answer`'s narrative report; audit the five closed factual categories, carving out explicitly marked new symbols and files and forbidding subjective design critique. | 2026-11-22, designer | Reading the diff and tree rather than the author's narrative avoids self-confirmation; closed categories keep `check` falsifiable and aligned with [`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#decision-ledger). |
| <a id="D-CA4"></a>[`D-CA4`](#D-CA4) | **Designer's decision (the owner may overturn this):** Require a strict JSON `artifacts/verdict` validated in Go (`ValidateVerdict`) with full `read_paths` coverage and structured `contradictions[]`; resume `check` once on malformed output and hold on `ReasonJudgeUnreadable` on a second failure without blaming `answer`. | 2026-11-22, designer | Free-text verdicts cannot drive deterministic repeat detection or ensure every changed file and cited code path was actually read. |
| <a id="D-CA5"></a>[`D-CA5`](#D-CA5) | **Designer's decision (the owner may overturn this):** Settle non-committing `answer` endings immediately without running `check`, and run free mechanical checks (write fence, item-block guard, fast document checks) on `answer`'s commit before advancing to `check`. | 2026-11-22, designer | Avoids spending a `review` run on non-committing objections or broken Markdown. |
| <a id="D-CA6"></a>[`D-CA6`](#D-CA6) | **Designer's decision (the owner may overturn this):** On `contradiction`, withhold landing and keep `item.conflict` `raised` on `design` with `DesignRunID` naming the `answer` run (`<attempt-run>-n1`); resume `answer`'s warm session at `head_sha` on a first or changed `(category, checked, symbol_or_key)` tuple set, and stop for the owner on an identical repeat. | 2026-11-22, designer | Preserves `D-JL9` and `D-JL32` without numeric retry caps or cold restarts, and keeps repeat detection independent of reviewer prose wording ([`OQ-DR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#decision-ledger)). |
