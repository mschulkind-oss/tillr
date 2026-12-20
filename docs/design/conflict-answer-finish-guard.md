---
title: "Refuse finish_node on a conflict-answer node until an accepted answer exists"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-18
tags:
  - tillr
  - tillr-run
  - ending-guard
  - design
summary: "tillr-run records the worktree commit a conflict-answer node starts on, once, in the run's durable directory. The Claude, Pi and agy ending guards refuse finish_node on that node until HEAD has moved past it, an answer file exists, or the summary or report carries an answer line, and the refusal names every accepted answer."
vantage:
  status-chip: true
---

# Refuse `finish_node` on a conflict-answer node until an accepted answer exists

**Status:** 2026-12-18. Decided; not built. [`D-CAFG1`](#D-CAFG1) through [`D-CAFG3`](#D-CAFG3) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** A conflict-answer node is the `answer` node of the `conflict-answer@v1` workflow, where the design seat answers a worker's objection. Today its `finish_node` call is accepted whether or not the seat answered anything, so a run can end `RESULT: done` with no answer and is only refused later by the drain. Each backend's ending guard will refuse that call until one accepted answer exists. "A new commit since the node started" needs the commit the node started on, so `tillr-run` writes it once, before the session starts, to a file the guards read.

**Why it matters.** A build run stopped on 2026-12-18 because the accepted criterion asks the guards to accept "a new commit since the node started", and no guard is given that commit: `callNodeEndingTool` in [`tools/tillr-run/claude/ending_guard.go`](../../tools/tillr-run/claude/ending_guard.go) sees only the tool call, the durable directory and the ending contract, and the contract (`EndingContract` in [`tools/tillr-drain/workflow/ending.go`](../../tools/tillr-drain/workflow/ending.go)) carries `kind`, `required_tools` and `max_nudges` only.

**Needs your ruling:** None. Where the start commit comes from and how the guards read answers are settled below from the tree and standard practice.

---

## 1. Diagnosis

Checked on `682df12b3e0b` on 2026-12-18:

1. **The ending already exists.** The `answer` node of [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) declares `"ending": "conflict-answer"`, which `EndingKind.RequiredTools` serves with `finish_node` or `obstacle`. `run.Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) exports the contract to every backend as `TILLR_NODE_ENDING_CONTRACT`.
2. **The guards check only an all-of artifact list.** `checkNodeEndingArtifacts` (Claude), and `checkRequiredArtifacts` in [`tools/tillr-run/backends/pi/ending-guard.ts`](../../tools/tillr-run/backends/pi/ending-guard.ts) and [`tools/tillr-run/backends/agy/ending-guard`](../../tools/tillr-run/backends/agy/ending-guard), require every listed path to exist. None of them knows the answer forms, which are any-of.
3. **No guard knows the start commit.** No environment variable or file names the commit a non-land node's session starts on: `TILLR_GOAL_BASE` is the lane's staged base, read by the land tools in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) and as a fallback for the staged base and staged node base in [`tools/tillr-run/run/lane_rebase.go`](../../tools/tillr-run/run/lane_rebase.go), and neither records the `HEAD` a session actually starts on; the drain's node base for an answer node is resolved after the run, by `conflictAnswerDiffBase` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go).
4. **The drain reads answer lines with two parsers.** `parseNoAmendmentReport` and `parseOwnerEscalation` in [`tools/tillr-drain/internal/amendment/settle.go`](../../tools/tillr-drain/internal/amendment/settle.go) read `NO-AMENDMENT:` and `OBSTACLE: owner` after `stripMarkdownEmphasis`, matching the prefix with any letter case: `parseNoAmendmentReport` compares the line's leading slice with `strings.EqualFold`, and `parseOwnerEscalation` calls `cutFoldPrefix`. `DesignNextActor` in [`tools/tillr-drain/internal/triage/blocked.go`](../../tools/tillr-drain/internal/triage/blocked.go), which the drain's conflict routing calls as `designNextActor` ([`tools/tillr-drain/drain/triage_bridge.go`](../../tools/tillr-drain/drain/triage_bridge.go)), reads `NEXT-ACTOR`: it trims `*` and backticks around the field name, trims `*`, backticks and spaces before the value, lowercases the value and takes its leading run of letters as the actor, so `NEXT-ACTOR: build - continue the fix` names `build`.

---

## 2. The contract

### 2.1 Recording the start commit (`D-CAFG1`)

`run.Exec` writes the start commit, and the guards only read it:

- **When.** After the run's durable directory (`durableDir`) and working directory (`workDir`) are resolved and before the harness starts, and only when the request's `EndingContract` has `kind` `conflict-answer`.
- **What.** The output of `git rev-parse HEAD` in `workDir`, one line, written to `node-start-head` in `durableDir`.
- **Once per run.** It is written only when the file is absent, so a resumed session of the same run keeps the commit its first session started on.
- **No Git, no record.** When `workDir` is not a Git worktree, or `rev-parse` fails, no file is written and the run continues; the guard then reports the commit answer as uncheckable ([`D-CAFG3`](#D-CAFG3)).

**Rejected:** a `start_sha` field in the drain's `EndingContract`. The drain resolves the answer node's base after the run, and it can differ from the commit the session starts on. **Rejected:** each guard capturing `HEAD` on its own. That makes three writers, and the agy guard is a new process on every call, so it has no memory of the start.

### 2.2 Accepted answers (`D-CAFG2`)

When the contract's `kind` is `conflict-answer`, each guard accepts `finish_node` only when at least one of these holds. The checks run after the existing required-artifact check, which is unchanged:

1. **A new commit.** `node-start-head` exists in the durable directory, and `git rev-parse HEAD` in the guard's working directory (the one each guard already resolves required artifacts against) names a different commit.
2. **An answer file.** `amendment-statement.json`, `left-undone-answer.json` or `split-statement.json` exists and is non-empty in the run's durable directory, which `run.Exec` creates for the run and hands to every backend: the Claude guard receives it as its `--durable` flag, and the Pi and agy guards read it from the same environment variable they already use to place `ending.json`.
3. **An answer line.** A line of the `finish_node` summary, or of the file its report path names when that file can be read, is one of `NO-AMENDMENT: <reason>` with a non-empty reason, `OBSTACLE: owner`, `NEXT-ACTOR: owner` or `NEXT-ACTOR: build`. Each form is read with the drain parser that settles it ([Section 1](#1-diagnosis), item 4): `NO-AMENDMENT:` and `OBSTACLE: owner` with the `settle.go` rules, and `NEXT-ACTOR` with the `DesignNextActor` rules, so a reason after the actor's first word is accepted. The guards call no drain code; each backend carries its own copy of these rules, pinned by its tests. The report path is the `report_path` argument for Claude and Pi, and the `--report` flag of `ending-guard record` for agy.

Other ending kinds, the `obstacle` tool and the design seat's tool-budget guard in [`tools/tillr-run/claude/design_guard.go`](../../tools/tillr-run/claude/design_guard.go) behave as before.

**Rejected:** carrying the answer list in the ending contract. It would widen the drain's contract and every guard's decoder for one ending kind. The three guard tests keep the copies in step; revisit this if a second ending kind needs any-of answers.

### 2.3 Refusing (`D-CAFG3`)

A refused call returns the guard's existing error form (`blockingToolError` for Claude, a thrown error for Pi, exit 2 for agy) and writes no `ending.json`. The message names every accepted answer from [`D-CAFG2`](#D-CAFG2). When `node-start-head` is missing or `HEAD` cannot be read, the message also says the commit answer could not be checked, and why, rather than treating the commit as present or absent without saying so. The Stop hook's existing nudges (`max_nudges`, default 2) are the correction turn; their wording does not change.

---

## 3. Verification and scope

- **Each guard gets a refused and an accepted ending.** The Claude guard ([`ending_guard_test.go`](../../tools/tillr-run/claude/ending_guard_test.go)), the Pi guard ([`testdata/ending-guard.test.mjs`](../../tools/tillr-run/backends/pi/testdata/ending-guard.test.mjs)) and the agy guard ([`testdata/ending-guard.test.sh`](../../tools/tillr-run/backends/agy/testdata/ending-guard.test.sh)) each refuse `finish_node` on a `conflict-answer` contract with no answer, check that the message names the answers, and accept it with one answer present.
- **Other kinds are unchanged.** In each of those test files, a `report` contract with no answer file or answer line still accepts `finish_node`.
- **The start record is tested.** A `run.Exec` test with a `conflict-answer` contract writes `node-start-head` equal to the worktree `HEAD`, and leaves an existing file unchanged on a second call with the same durable directory.
- **Out of scope.** The drain's own settlement of answers, which already reads commits, answer files and report lines, and the land node's guard in [`landing.go`](../../tools/tillr-run/claude/landing.go).

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-CAFG1"></a>`D-CAFG1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `run.Exec` writes `git rev-parse HEAD` of the working directory to `node-start-head` in the durable directory once per run, for `conflict-answer` contracts only, before the harness starts. **Rejected:** a contract field set by the drain; a capture inside each guard. | 2026-12-18, designer | One writer for every backend, and it records the commit the session actually starts on. |
| <a id="D-CAFG2"></a>`D-CAFG2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** On `conflict-answer`, `finish_node` needs one of: `HEAD` differs from `node-start-head`; a non-empty answer file in the durable directory; an answer line in the summary or report, read with the same rules as the drain parser for that form (`settle.go` for `NO-AMENDMENT:` and `OBSTACLE: owner`, `DesignNextActor` for `NEXT-ACTOR`). **Rejected:** the answer list in the ending contract. | 2026-12-18, designer | Matches the answers the drain already settles, with no new contract field. |
| <a id="D-CAFG3"></a>`D-CAFG3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** A refusal writes nothing, names every accepted answer, and says when the commit answer could not be checked; the existing nudges are the correction turn. | 2026-12-18, designer | No silent fallback, and no new correction mechanism. |
