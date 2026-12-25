---
title: "A landing is a suspended tool call"
status: accepted
stage: CURRENT
verified: 2026-12-04
verified_commit: ac9560678d9cfe79581a5b15ca76fc521e0d5aa1
covers:
  - tools/tillr-run/backends/pi/land.ts
  - tools/tillr-run/backends/pi/obstacle.ts
  - tools/tillr-run/backends/pi/no_change.ts
  - tools/tillr-run/backends/pi/keep-going.ts
  - tools/tillr-run/backends/pi/run-pi
  - tools/tillr-run/pihelper/landing_call_held.go
  - tools/tillr-run/backends/claude/run-claude
  - tools/tillr-run/backends/claude/ending-capability
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/backends/native/ending-capability
  - tools/tillr-run/native/ending.go
  - tools/tillr-run/native/keep_going.go
  - tools/tillr-drain/drain/landing_call.go
  - tools/tillr-drain/drain/landing_call_lifecycle.go
  - tools/tillr-drain/internal/briefending/brief_ending.go
  - tools/tillr-drain/internal/drainmodel/landing_call_answer.go
  - tools/tillr-drain/drain/conflict.go
  - tools/tillr-drain/drain/worker_session.go
  - tools/tillr-drain/drain/heavy_revert.go
  - tools/tillr-drain/drain/ended_item_lane.go
  - tools/tillr-drain/drain/worktree_collect.go
  - tools/tillr-drain/drain/designer_compaction.go
  - tools/tillr-drain/internal/storelog/events.go
  - tools/tillr-view/landing_calls.go
  - tools/tillr-view/counts.go
tags:
  - tillr
  - landing
  - sessions
  - pi
  - claude
  - native
  - reference
summary: "How a worker ends its run by calling one suspending tool (`land`, `obstacle`, or `no_change`), how tillr records the call in the store, keeps landed calls open until `refs/tillr/green` proves the merge or a revert answers it, delivers refusals/conflicts/reverts back as that call's `tool_result` across pi, Claude Code, and `native`, guards sessions against compaction while a call is open or answered, retains landed item worktrees idle until proven, and falls back to the `footer` form for harnesses that cannot suspend."
related:
  - ./gate.md
  - ./tillr-claude-backend.md
  - ./tillr-designer-sessions.md
  - ./tillr-green-trunk-worker-rebase.md
  - ./tillr-judge-and-lifecycle.md
  - ./tillr-request-amendment.md
  - ./tillr-worker-outside-work.md
  - ../design/landing-principles.md
  - ../design/tillr-graph-is-the-path.md
  - ../design/tillr-native-agent-backend.md
  - ../design/tillr-vocabulary.md
vantage:
  status-chip: true
---

# A landing is a suspended tool call

> **Delivered copy.** This is `docs/reference/tillr-landing-call.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-landing-call.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-04 against `ac9560678d9cfe79581a5b15ca76fc521e0d5aa1` (completed across `6079c019`, `c9455679`, `10302089`, and `2bd05bd3`). Owner rulings [`D-LC12`](#D-LC12) (2026-11-20) and [`OQ-LC1`](#OQ-LC1) (2026-11-30) and designer decisions [`D-LC1`](#D-LC1)–[`D-LC11`](#D-LC11) and [`D-LC13`](#D-LC13) (open to owner overturn) are preserved in [Why it's this way](#9-why-its-this-way).

On every suspending harness (`pi`, Claude Code, and `native`), a worker's last act is a tool call (`land`, `obstacle`, or `no_change`). The commit at `HEAD` when `land` is called is the offer. The harness ends its process with the call unanswered; the gate, judge, and lander work without a live worker process; and a refusal, conflict, revert, or design answer comes back as that call's `tool_result` in the same session. A landing that holds never wakes the session. Harnesses that cannot suspend keep the `footer` report form.

| Component | Lives in |
| :--- | :--- |
| pi ending tools (`land`, `obstacle`, `no_change`), missing-call nudge (`keep-going`), transcript check (`pi-landing-call-held`), and promptless resume | [`tools/tillr-run/backends/pi/land.ts`](../../tillr-run/backends/pi/land.ts), [`obstacle.ts`](../../tillr-run/backends/pi/obstacle.ts), [`no_change.ts`](../../tillr-run/backends/pi/no_change.ts), [`keep-going.ts`](../../tillr-run/backends/pi/keep-going.ts), [`run-pi`](../../tillr-run/backends/pi/run-pi), [`tools/tillr-run/pihelper/landing_call_held.go`](../../tillr-run/pihelper/landing_call_held.go) |
| Claude Code stdio MCP server, `PreToolUse` deferral/deny/allow hook, `Stop` hook, capability declaration, and promptless `--resume` | [`tools/tillr-run/claude/landing.go`](../../tillr-run/claude/landing.go), [`tools/tillr-run/backends/claude/run-claude`](../../tillr-run/backends/claude/run-claude), [`tools/tillr-run/backends/claude/ending-capability`](../../tillr-run/backends/claude/ending-capability) |
| `native` Go adapter in-process ending tools, unanswered `tool_use` flush, `keep_going` nudge, and `SessionTurn` replay | [`tools/tillr-run/native/ending.go`](../../tillr-run/native/ending.go), [`tools/tillr-run/native/keep_going.go`](../../tillr-run/native/keep_going.go), [`tools/tillr-run/backends/native/ending-capability`](../../tillr-run/backends/native/ending-capability) |
| Drain call records, capability probes, answer chooser, staging, delivery reconciliation, lifecycle (`call.landed` -> `proven` / `reverted` / `superseded` / `withdrawn`), and `Finishing` brief | [`tools/tillr-drain/drain/landing_call.go`](../../tillr-drain/drain/landing_call.go), [`landing_call_lifecycle.go`](../../tillr-drain/drain/landing_call_lifecycle.go), [`tools/tillr-drain/internal/drainmodel/landing_call_answer.go`](../../tillr-drain/internal/drainmodel/landing_call_answer.go), [`tools/tillr-drain/internal/briefending/brief_ending.go`](../../tillr-drain/internal/briefending/brief_ending.go) |
| Conflict and revert return on the worker's own branch, compaction call guard, and post-landing worktree retention | [`tools/tillr-drain/drain/conflict.go`](../../tillr-drain/drain/conflict.go), [`worker_session.go`](../../tillr-drain/drain/worker_session.go), [`heavy_revert.go`](../../tillr-drain/drain/heavy_revert.go), [`designer_compaction.go`](../../tillr-drain/drain/designer_compaction.go), [`tools/tillr-drain/internal/storelog/events.go`](../../tillr-drain/internal/storelog/events.go), [`ended_item_lane.go`](../../tillr-drain/drain/ended_item_lane.go), [`worktree_collect.go`](../../tillr-drain/drain/worktree_collect.go) |
| Per-item landing-call state and queue-wide open-call counts in `tillr-view` | [`tools/tillr-view/landing_calls.go`](../../tillr-view/landing_calls.go), [`tools/tillr-view/counts.go`](../../tillr-view/counts.go) |

**Reads with:** [the gate reference](gate.md) (fast tier, trunk proof, `refs/tillr/green`, and revert), [judge and lifecycle](tillr-judge-and-lifecycle.md) (`no_change` and run endings), [request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md) (`left_undone` on `land`), [worker outside work](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-worker-outside-work.md) (`outside_work` on `land` and `no_change`), [green-trunk worker rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md) (`resolveEffectiveBase` and `obstacle(kind: "trunk")` guards), [the Claude backend reference](tillr-claude-backend.md), [designer sessions](tillr-designer-sessions.md), [landing principles](../design/landing-principles.md), [the graph design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md), [the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md), and [the native backend design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-native-agent-backend.md).

---

## 1. The words

Each term is used in this sense throughout this reference.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Item** | One unit of work in tillr's queue, with criteria and a fence (the paths it may write) | - |
| **Worker session** | The saved conversation of the agent that builds an item's change: a transcript the harness keeps on disk, plus whatever the model provider has cached of it | Not a process. Between two turns nothing runs |
| **Harness** | The agent program that runs a session: pi, Claude Code, `native`, muse, or agy. An **adapter** is tillr's wrapper around one | - |
| **Node** | One act on an item, recorded in the item's graph, with a stated ending ([the graph design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md)) | Not a session: several nodes can continue one session |
| **Trunk** | The branch landings go to | - |
| **Landing** | The lander ([`tillr-land`](../../tillr-land/README.md)) putting an item's change on the trunk as one squashed commit | Not the push to a remote |
| **Offer** | The commit at the head of the item's branch at the moment the worker calls `land` | Not the worktree's uncommitted state, and not a later commit |
| **Landing call** | One invocation of `land` (or `obstacle` / `no_change`), identified by the tool call id the harness gave it | Not the item: an item may make several calls |
| **Park** | The harness ends its process on purpose with a tool call that has no result yet | Not a kill, and not a process that waits |
| **Answer** | The one result delivered to the worker for a landing call. A call has at most one | Not every outcome: a landing that holds is recorded and never delivered |
| **Fast gate** | The checks that run on the offer before the merge | - |
| **Proof** | The run of the whole suite on a trunk commit, after the merge. The **green pointer** is `refs/tillr/green`, the newest trunk commit whose proof passed ([the gate reference](gate.md)) | - |
| **Ending capability** | What an adapter declares about how its harness can end a worker's run: `call-suspends` or `footer` | Not the pause kind, which says how a run can be stopped and continued |

**Landed** means the lander moved the trunk to a commit that contains the offer's change; the fact is the squash commit's sha. **Proven** means `refs/tillr/green` has reached or passed that commit and the landing has not been reverted. Both are facts about the trunk, written by the lander and the proof runner, never by the worker.

---

## 2. The contract from the worker's seat

### 2.1. The `land` call

**`land` takes no required arguments.** The judge reads the item's words and criteria and verifies the commit itself rather than trusting a worker summary; the worker offers only its own branch `HEAD`. Calling `land` means: the commit at `HEAD` right now is the change; put it on the trunk. Uncommitted work is not offered.

Optional structured side-channel parameters carried on `land` (validated in [`executeLand`](../../tillr-run/backends/pi/land.ts), [`claude/landing.go`](../../tillr-run/claude/landing.go), and [`native/ending.go`](../../tillr-run/native/ending.go)) are `left_undone` ([request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md)), `outside_work` ([worker outside work](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-worker-outside-work.md)), and `flake_claims` (up to 3 unrelated-flake evidence entries per run).

### 2.2. Immediate pre-park checks

Before parking, `land` validates the offer inside the running process. A failed check returns immediately as an error tool result; no node ends, and the worker continues.

| Check | Result text names |
| :--- | :--- |
| `HEAD` equals the effective base (`resolveEffectiveBase`, accounting for any in-run green-trunk rebase) | That there is no commit to offer |
| The worktree has uncommitted, staged, or untracked paths | Each path |
| Tracked format check (`tools/gate/checks/format.json`, when present) reports unformatted paths | Each unformatted path, instructing the worker to format (and run `just pack-sync` when `tools/tillr*` changed) and amend |
| `HEAD` equals an offer already refused or reverted for this item (excluding `report_only` refusals) | That offer's answer, and that a new commit is required |
| Another `land` call from this session is open in `landing-state.json` | That call's id |
| On pi, the session still owes a wake to a background task (`queryOwedWakes`) | The task |

An explicit operator retry may reopen a retained candidate whose offer was refused.

### 2.3. Closed set of answers

Once the immediate checks pass, the call parks. The answers below are the closed set (`chooseLandingCallAnswer` in [`tools/tillr-drain/internal/drainmodel/landing_call_answer.go`](../../tillr-drain/internal/drainmodel/landing_call_answer.go), wrapped in [`tools/tillr-drain/drain/model_aliases.go`](../../tillr-drain/drain/model_aliases.go)), each delivered as an error `tool_result` whose first line is `ANSWER: <kind>`:

| Answer | When | Evidence it carries | What the worker does |
| :--- | :--- | :--- | :--- |
| `refused`, stage `fence` | The offer changes paths outside the item's fence | The paths | Moves the change inside the fence, or calls `obstacle` |
| `refused`, stage `judge` | The item's judge failed the offer | Each failed criterion id with the judge's finding | Fixes, commits, calls `land` again |
| `refused`, stage `gate` | A fast-gate check failed on the offer | Each failing check's id, command, and output, with failing cases at the head | Fixes, commits, calls `land` again |
| `conflict` | The offer does not apply to the trunk at take-in or squash | The conflicting paths and the trunk commit | Reconciles with that trunk by merge or rebase and calls `land` again |
| `reverted` | The offer landed, the trunk proof failed on a check pinned to it, and tillr reverted it | The landed commit, the revert commit, and the check's id and output | Fixes, commits, calls `land` again; the next fast gate runs that check as required |
| `design-answer` | The ending repeated an earlier one, or an obstacle/question was answered by the design seat | The design seat's answer and its commit on the item branch | Continues from that commit |

Rules for every answer (`answerLandingRefusal` and `stageLandingAnswer` in [`tools/tillr-drain/drain/landing_call.go`](../../tillr-drain/drain/landing_call.go)):

- **Whole output within cap.** Check output is included inline up to 30,000 characters per check; longer output carries the first 5,000 and last 25,000 characters plus the path of the full log readable from the worktree.
- **Branch state.** Every answer states the offered commit, the current branch head, and the trunk commit the branch last took in. Landing nodes never rewrite the offer's commit and never leave uncommitted changes.
- **Turn identity.** Every answer names the run id and scratch directory of the resumed node.
- **Uncounted.** Answers are never counted against an item; the same session is answered as often as it calls.

### 2.4. Outcomes that never come back

| Outcome | What happens instead |
| :--- | :--- |
| **Landed** | Recorded as `call.landed` on the open call (`recordLandingCallLanded`); the session is not opened |
| **Proven** | The call closes silently with reason `proven` (`reconcileLandingCalls`); the session is not opened |
| Clean trunk take-in | Recorded as a field on any later answer ([landing principle 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)) |
| Machinery wait (gate stall, dirty trunk, red-cap hold, `gate-no-verdict`) | A wait naming its mover; the same offer is tried again ([landing principles](../design/landing-principles.md)) |
| Change already on trunk | The call closes silently as `superseded` |
| Owner closed the item | The call closes silently as `withdrawn` |

### 2.5. The `obstacle` tool

A worker stopped by an external fact calls `obstacle` with `kind` (`access`, `definition`, `trunk`, `tooling`, `seat`, or `owner`, declared in `OBSTACLE_REQUIRED` in [`keep-going.ts`](../../tillr-run/backends/pi/keep-going.ts) and shared across [`obstacle.ts`](../../tillr-run/backends/pi/obstacle.ts), [`claude/landing.go`](../../tillr-run/claude/landing.go), and [`native/ending.go`](../../tillr-run/native/ending.go)) and that kind's lowercase required fields. The harness validates required fields, repository-relative `paths` on `tooling`, a real attempt on `seat`, and the green-trunk guard on `trunk` ([green-trunk worker rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md)) before parking. Replies (a design answer, an owner answer, or a base-replay contradiction) return as that call's `tool_result` in the same session. Under `footer`, an obstacle is a `RESULT: blocked` footer.

### 2.6. The `no_change` tool on `planned-build@v1`

On eligible writing stages — currently `single-worker@v1`'s `work` stage (`allowsSingleWorkerNoChange` in [`tools/tillr-drain/drain/stage.go`](../../tillr-drain/drain/stage.go)), and extended to `work-then-judge@v1` and `work-then-judge-long@v1` `work` stages by [`D-JL43`](tillr-judge-and-lifecycle.md#D-JL43) *(designer's decision from a filed request, 2026-12-22; not an owner ruling, and the owner may overturn it; unbuilt / filed)*, alongside `planned-build@v1`'s read-only `plan` stage (`allowsPlanNoChange`; `planned-build@v1`'s unsplit `work` stage is not currently enabled by `allowsNoChangeDecision`), excluding `seat == "verify"` runs and active definition-obstacle recovery runs (`BlockConflict != nil`) under [`D-JL45`](tillr-judge-and-lifecycle.md#D-JL45) *(designer's decision from a filed request answering a build conflict, 2026-12-23; not an owner ruling, and the owner may overturn it; unbuilt / filed)* — a worker whose reproductions establish that nothing in the repository needs changing ends with `no_change` ([`D-JL34`](tillr-judge-and-lifecycle.md#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34), [`D-JL43`](tillr-judge-and-lifecycle.md#D-JL43), [`D-JL45`](tillr-judge-and-lifecycle.md#D-JL45), [`D-LC13`](#D-LC13)): [`no_change.ts`](../../tillr-run/backends/pi/no_change.ts) on pi, `mcp__tillr__no_change` in [`claude/landing.go`](../../tillr-run/claude/landing.go) on Claude Code, `no_change` in [`native/ending.go`](../../tillr-run/native/ending.go) on `native`, and `RESULT: no_change` with `CAUSE:`, `EVIDENCE:`, and `WHY_NO_CHANGE:` under `footer`.

- **Arguments:** required non-empty trimmed `cause`, `evidence`, and `why_no_change`, plus optional `outside_work`.
- **Immediate checks:** rejects missing or blank fields, `HEAD != effectiveBase` (a commit exists, so call `land`), uncommitted or untracked paths, an identical `(base, cause, evidence, why_no_change)` already refused, another open ending call, and on pi an owed background-task wake.
- **Offer, answer, and silent close:** writes `landing-offer.json` with `tool: "no_change"` and parks (or waits on `landing-settled.json` / `landing-answer.json` under `call-blocks`). When independent verification (`verify` / `judgeCandidate` on `single-worker@v1` / `planned-build@v1`, or the workflow's read-only `review`-seat `judge` stage on `work-then-judge@v1` under [`D-JL43`](tillr-judge-and-lifecycle.md#D-JL43)) passes the finding, the drain records any structured judge verdicts, stores the finding on the item, closes the item, and closes the call silently with reason `closed-no-change` (plus `settleBlockingLandingCall` for `call-blocks`). When verification fails it, the call receives `refused` with stage `judge` (unless a reason starts `plan-wrong:`, which closes the call and returns the item to `plan`). Under [`D-JL43`](tillr-judge-and-lifecycle.md#D-JL43) (unbuilt / filed), [`tools/tillr-run/extract/report.go`](../../tillr-run/extract/report.go) also formats valid `tool: "no_change"` offers as `RESULT: no_change` reports without altering `tool: "land"`. Under [`D-JL45`](tillr-judge-and-lifecycle.md#D-JL45) (unbuilt / filed), `seat=verify` runs and active `BlockConflict != nil` runs are never offered `no_change`; any disallowed `tool: "no_change"` offer or `RESULT: no_change` footer emitted on a `seat=verify` worker run (`BlockConflict == nil`) settles via `RefusalNoOp` leaving the item in `state="in-queue"` unheld (instead of closing or holding on `settle-failed`), active `BlockConflict != nil` runs never close or clear their conflict on `no_change`, and `completeNoChangeExit` refuses `d.BlockConflict != nil` or self-originated `seat=verify` findings while preserving `planned-build@v1` `verify` approval of an earlier `plan`-stage finding.

### 2.7. The `Finishing` brief section

For `call-suspends` runs, `CallEndingBrief` in [`tools/tillr-drain/internal/briefending/brief_ending.go`](../../tillr-drain/internal/briefending/brief_ending.go) replaces the footer form's `## Report shape` and `## Stop conditions` sections with `briefending.Finishing` (and appends `NoChangeFinishingNote` when `no_change` is staged), telling the worker to end with `land`, `obstacle`, or `no_change` and describing the four answer kinds (`refused`, `conflict`, `reverted`, `design-answer`).

---

## 3. Landed and proven: one call, two events

Under the trunk strategy, fast-gate merge (`landed`) and full-suite trunk proof (`proven`) are separate events. **The call stays open at `landed`, closes silently at `proven`, never opens the session for either, and delivers a later revert as the open call's answer.**

- **At merge:** `recordLandingCallLanded` ([`tools/tillr-drain/drain/landing_call_lifecycle.go`](../../tillr-drain/drain/landing_call_lifecycle.go), called from [`loop.go`](../../tillr-drain/drain/loop.go)) appends `call.landed` with the squashed trunk commit and leaves the call open.
- **At proof:** `reconcileLandingCalls` ([`landing_call_lifecycle.go`](../../tillr-drain/drain/landing_call_lifecycle.go), called from [`heavy_loop.go`](../../tillr-drain/drain/heavy_loop.go)) closes open landed calls with `reason: "proven"` once `refs/tillr/green` contains the landing commit, and closes open calls on terminal items as `superseded` or `withdrawn`.
- **At revert:** `appendRevert` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tillr-drain/drain/heavy_revert.go)) calls `answerLandingRefusal` to record `call.answered` (`Kind: "reverted"`), and `stageLandingAnswer` delivers `ANSWER: reverted` as the open call's `tool_result`.
- **Visibility:** [`tools/tillr-view/landing_calls.go`](../../tillr-view/landing_calls.go) and [`tools/tillr-view/counts.go`](../../tillr-view/counts.go) project per-item call states (`open`, `landed, proof pending`, `answered`, `delivered`, `closed`) and parked-session status on item pages, and count open calls (including `landed, proof pending`) on queue status surfaces.

---

## 4. The call record, states, retention, and delivery forms

### 4.1. One record per call, one writer

The drain is the sole writer of `call.*` events in `.tillr/state.db` (`call.offered`, `call.landed`, `call.answered`, `call.delivered`, `call.closed`). The harness writes only its transcript, and the ending tool writes only `landing-offer.json` in the run's durable directory.

```mermaid
stateDiagram-v2
    [*] --> open: call.offered
    open --> open: call.landed (recorded, not delivered)
    open --> answered: call.answered (refused, conflict, reverted, design-answer)
    answered --> delivered: call.delivered (harness persisted tool_result)
    open --> closed: call.closed (proven, superseded, withdrawn, closed-no-change)
    delivered --> [*]
    closed --> [*]
```

- **Single immutable answer:** the store refuses a second answer for a call id; re-delivering an answered call delivers the same text. After delivery, the worker's next `land` creates a new call id.

### 4.2. Post-landing worktree retention and branch return

Each item owns `<lane-root>/<item-id>/worktree`, its per-run scratch, and a pinned branch ref `refs/tillr/items/<item-id>` ([the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md)).

- **Idle until proven ([`OQ-LC1`](#OQ-LC1)):** `collectEndedItemDir` ([`tools/tillr-drain/drain/ended_item_lane.go`](../../tillr-drain/drain/ended_item_lane.go)) keeps a landed item's directory and scratch idle until `refs/tillr/green` proves the merge, deleting them earlier only when `collectIdleWorktrees` ([`tools/tillr-drain/drain/worktree_collect.go`](../../tillr-drain/drain/worktree_collect.go)) evicts oldest-idle directories at the configured count or disk cap. Once proven, the directory and scratch are removed while the pinned ref and logs remain.
- **Conflict return on the worker's branch (`6079c019`):** when `conflictFix` ([`tools/tillr-drain/drain/conflict.go`](../../tillr-drain/drain/conflict.go)) cannot replay a `call-suspends` candidate onto `main`, it keeps the worktree checked out on the worker's candidate branch, advances `base_sha` to `main`, records `call.answered` (`Kind: "conflict"`), and stages `ANSWER: conflict` via `stageLandingAnswer`.
- **Revert return on the worker's branch (`c9455679`):** on `RefusalReverted`, `stageWorkerSession` ([`tools/tillr-drain/drain/worker_session.go`](../../tillr-drain/drain/worker_session.go)) keeps the worker's candidate branch checked out (or restores `<lane-root>/<item-id>/worktree` from `refs/tillr/items/<item-id>` if budget eviction removed it while `<lane-root>/<item-id>/session-id` survived), advances `base_sha` to the post-revert `main` tip, and resumes the worker's own session (`tool-result` on `call-suspends`, `message` on `footer`), falling back to `fresh-session` only when the session cannot be opened.

### 4.3. Delivery forms

| Form | When | What the session receives |
| :--- | :--- | :--- |
| `tool-result` | The adapter's capability is `call-suspends` and the transcript still holds the unanswered or deferred call | The answer as the call's `tool_result`, and nothing else |
| `message` | Fallback when a `call-suspends` session's transcript no longer holds the unanswered/deferred call, or for a `footer` session | The answer as the session's next user message |
| `fresh-session` | The session cannot be opened (`session-missing`, `seat-changed`, `lane-unavailable`, `resume-failed`, `cannot-resume`) | A new session whose brief carries the answer and the pinned refs of the earlier work |

---

## 5. Mechanism on pi

### 5.1. Unanswered-call replay and hand-off files

When pi reopens an existing session without a prompt, it replays any tool call from the last assistant message that has no saved result, invoking the extension's `execute()` with the original call id and saved arguments. The hand-off uses two atomically renamed files in the run's durable directory: `landing-offer.json` (written only by the tool) and `landing-answer.json` (written only by the drain).

```mermaid
sequenceDiagram
    participant M as Model
    participant P as pi process
    participant T as land tool
    participant D as Drain
    M->>P: tool call land(), id C
    P->>T: execute(C)
    T->>T: immediate checks (Section 2.2)
    T->>D: write landing-offer.json (commit)
    T->>P: return { park: true }
    P->>P: save transcript, emit parked event, exit 0
    D->>D: record call.offered, run gate/judge/land
    Note over D: landed and proven: close call, open nothing
    D->>D: otherwise choose answer, record call.answered
    D->>P: write landing-answer.json, open session with no prompt
    P->>T: execute(C) replay
    T->>P: return answer as isError tool_result
    P->>M: next model request sees call C and its result
```

`execute()` branches on what it finds for its call id:

| Found in durable dir | Action |
| :--- | :--- |
| `landing-answer.json` matching `call_id` | Return the answer with `isError: true` (delivery) |
| `landing-offer.json` (or `landing-state.json` open entry) matching `call_id` and no answer | Return `park` again (idempotent re-park) |
| Neither | Run [Section 2.2](#22-immediate-pre-park-checks) checks; on pass write `landing-offer.json` and return `park` |

The drain reads `landing-offer.json` only after the process and its children have exited (`survivingRunProcesses` in [`procguard_bridge.go`](../../tillr-drain/drain/procguard_bridge.go)).

### 5.2. Failure handling, transcript check, and compaction guard

- **Transcript check before promptless resume:** [`run-pi`](../../tillr-run/backends/pi/run-pi) invokes `tillr-run pi-landing-call-held` ([`tools/tillr-run/pihelper/landing_call_held.go`](../../tillr-run/pihelper/landing_call_held.go)) to verify that the active transcript branch's last assistant message holds the call id, no compaction follows it, and the call either has no saved result or has that result as the final message. If the check fails (e.g., compacted or edited out of band), `run-pi` falls back to `message` delivery.
- **Process crashes and partial turns:** a kill before `landing-offer.json` exists is an interruption that resumes and replays `execute()`; a kill after `landing-offer.json` exists ends `submitted`; a crash after the `tool_result` is saved continues from the saved result without re-delivering; a parked process that fails to exit hits the adapter's 120-second exit bound while the offer file still decides the ending.
- **Keep-going and watcher:** parking bypasses settle hooks, so [`keep-going.ts`](../../tillr-run/backends/pi/keep-going.ts) never nudges a parked call and nudges only a plain-text stop without an ending call. The watcher treats the top-level `parked` event as an ending in progress rather than a hung settle.
- **Compaction guard ([`D-LC10`](#D-LC10)):** `ensureDesignerCompaction` ([`tools/tillr-drain/drain/designer_compaction.go`](../../tillr-drain/drain/designer_compaction.go)) queries `storelog.SessionHoldsCall` ([`tools/tillr-drain/internal/storelog/events.go`](../../tillr-drain/internal/storelog/events.go)) and skips compaction whenever a session holds an open or answered (undelivered) `call.*` record (`10302089`).

### 5.3. Required pi capabilities and loop-start probe

`probePiEndingCapability` ([`tools/tillr-drain/drain/landing_call.go`](../../tillr-drain/drain/landing_call.go), called by `recordEndingCapabilities` at loop start in [`loop.go`](../../tillr-drain/drain/loop.go)) runs `pi --features` and enables `call-suspends` for pi only when the JSON feature list includes `parked-tool-calls` (standing for `{ park: true }` exit-0 parking, promptless replay resume, and the `--features` flag). Without it, pi uses the `footer` form whole. A node's ending form is pinned at start in `ending-capability` (`StagedEndingCapability` in [`brief_ending.go`](../../tillr-drain/internal/briefending/brief_ending.go)).

---

## 6. Mechanisms on Claude Code, `native`, and non-suspending harnesses

| Harness | Ending capability | Contract mechanics |
| :--- | :--- | :--- |
| **pi** (with `parked-tool-calls`) | `call-suspends` | [Section 5](#5-mechanism-on-pi): extension tools, promptless replay, `pi --features` probe |
| **pi** (without `parked-tool-calls`) | `footer` | Report footer and `keep-going`; answers as next user message |
| **Claude Code** (with deferred-tool resume) | `call-suspends` | [Section 6.1](#61-the-mechanism-on-claude-code): stdio MCP tools, `PreToolUse` deferral, `Stop` hook, promptless `--resume`, loop-start probe |
| **Claude Code** (without it, or `CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME` set) | `footer` | Report footer; answers as next user message |
| **`native` Go adapter** | `call-suspends` | [Section 6.2](#62-the-mechanism-on-the-native-go-adapter): in-process Go tools, `<session-id>.jsonl` flush, `SessionTurn` replay, static capability |
| **muse, agy** | `footer` | Report footer; cannot resume, so every answer uses `fresh-session` |

### 6.1. The mechanism on Claude Code

When staged with `call-suspends`, [`run-claude`](../../tillr-run/backends/claude/run-claude) wires four pieces implemented in [`tools/tillr-run/claude/landing.go`](../../tillr-run/claude/landing.go) (`tillr-run claude-landing`) around `claude -p`:

1. **Adapter-managed stdio MCP server (`tillr`).** Generated in the run's durable directory and passed via `--mcp-config <file> --strict-mcp-config` ([Claude backend reference](tillr-claude-backend.md)). Exposes `mcp__tillr__land`, `mcp__tillr__obstacle`, and (when staged for `planned-build@v1`'s unsplit `work` stage) `mcp__tillr__no_change`.
2. **`PreToolUse` hook (`deny`, `defer`, `allow`).** Passed via `--settings <generated-settings>` with `--setting-sources ""`:
   - **Replay (`allow`):** if `landing-answer.json` matches `tool_use_id`, allows the call so the MCP server returns the answer text with `isError: true`.
   - **Idempotent re-park (`defer`):** if `landing-offer.json` or `landing-state.json` already holds `tool_use_id` with no answer, defers again.
   - **Immediate checks (`deny`):** runs [Section 2.2](#22-immediate-pre-park-checks) checks (or `obstacle` / `no_change` validation) and returns `permissionDecision: "deny"` with the reason as an immediate error `tool_result`.
   - **Offer and park (`defer`):** writes `landing-offer.json` atomically and returns `permissionDecision: "defer"`; Claude Code writes a `hook_deferred_tool` attachment to the session JSONL, skips `Stop` hooks, emits `stop_reason: "tool_deferred"`, and exits `0`.
   - **Sibling-call guard:** once an unanswered offer exists in the invocation, denies any later sibling tool call in the same assistant batch so `HEAD` and the worktree cannot move after the offer is recorded.
3. **`Stop` hook.** Fires only on plain-text stops without a deferred call. Unless paused or matching the previous nudge's `(HEAD, status, message)` fingerprint, blocks the stop and instructs the worker to call `land` or `obstacle`.
4. **Promptless `--resume` and fallback.** On resume with a staged answer, `run-claude` checks the last 1 MiB of the transcript for an unresolved `hook_deferred_tool` attachment for the call id. When held, it records `tool-result` and runs `claude -p ... --resume <session-id>` with empty stdin (falling back to `message` if `claude` reports `"No deferred tool marker found in the resumed session"`). If the transcript already holds the persisted `tool_result` from an interrupted delivery, it keeps `tool-result` with a minimal continuation prompt; if the transcript is missing, it exits non-zero to trigger `fresh-session` (`resume-failed`).

**Drain reconciliation and probe:** `landingResultPersisted` ([`landing_call.go`](../../tillr-drain/drain/landing_call.go)) recognizes both pi's transcript format and Claude Code's `type: "user"` `tool_result` rows (tolerating trailing-newline trimming on MCP error results) so `reconcileLandingDelivery` records `call.delivered`. At loop start, `probeClaudeEndingCapability` runs `claude -p --setting-sources "" --continue` with empty stdin in an empty temporary directory and requires `"No deferred tool marker found in the resumed session"` on stderr before enabling `call-suspends`.

### 6.2. The mechanism on the `native` Go adapter

The `native` adapter ([native backend design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-native-agent-backend.md)) compiles into `tillr-run` and implements `call-suspends` directly in Go:

- **Static capability:** [`tools/tillr-run/backends/native/ending-capability`](../../tillr-run/backends/native/ending-capability) declares `call-suspends`; `recordEndingCapabilities` reads it directly with no subprocess probe.
- **In-process tools and park:** [`tools/tillr-run/native/ending.go`](../../tillr-run/native/ending.go) registers `land`, `obstacle`, and (when staged) `no_change`, reusing the shared validation helpers in `tools/tillr-run/claude`. A passing call writes `landing-offer.json` and `landing-state.json` atomically, flushes the assistant message with its unanswered `tool_use` to `<artifactDir>/sessions/<session-id>.jsonl`, emits `{"type":"parked","toolCallIds":[...]}` on the stream, and exits `0`. [`tools/tillr-run/native/keep_going.go`](../../tillr-run/native/keep_going.go) nudges a plain-text stop with no ending call.
- **Replay and delivery reconciliation:** on `SessionTurn` with a staged `landing-answer.json`, `native` verifies the unanswered `tool_use` in `<session-id>.jsonl`, appends the matching `is_error: true` `tool_result` row before the next model turn, and falls back to `message` if the call is missing. `nativeLandingResultPersisted` ([`landing_call.go`](../../tillr-drain/drain/landing_call.go)) verifies the persisted row for `reconcileLandingDelivery`.

---

## 7. Graph integration and `footer` parity

- **Graph integration:** a work node ends `submitted` with the offer (`call_id` and `commit`) as its stated ending; gate, judge, and land nodes run against that commit; a parked session simply has no running node using it; an answer adds a resume node with a `resumes` edge to the node that made the call; and immediate checks ([Section 2.2](#22-immediate-pre-park-checks)) happen inside the running node without ending it.
- **`footer` parity:** both `footer` and `call-suspends` share the identical-repeat rule (`repeatedEnding` in [`runhistory_bridge.go`](../../tillr-drain/drain/runhistory_bridge.go)) that routes repeated endings to `design` and delivers `design-answer`, and both share [`worker_session.go`](../../tillr-drain/drain/worker_session.go) for session return.

| Under `footer` | Under `call-suspends` |
| :--- | :--- |
| `RESULT: done`, `RESULT: blocked`, or `RESULT: no_change` read from report tail | `landing-offer.json` is the ending; no result word is parsed |
| `keep-going` nudges missing commit, dirty tree, or missing footer | Immediate tool checks validate commit, tree, and formatting; `keep-going` / `Stop` hook nudges only a missing ending call |
| Refusal arrives as a new user message followed by the brief | Answer arrives as the call's `tool_result`; the brief is not repeated |
| Returned turn must make a new commit | An unchanged offer is rejected immediately inside `land` |

---

## 8. Boundaries

This mechanism does not decide what checks sit in the fast gate versus the trunk proof ([the gate reference](gate.md)), does not own the worktree count/disk budget rules ([the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md)), does not apply to non-landing hook-only items or read-only / judge / design runs, and does not keep provider caches warm across long waits.

---

## 9. Why it's this way

**Provenance.** [`D-LC12`](#D-LC12) (2026-11-20) and [`OQ-LC1`](#OQ-LC1) (2026-11-30) record verbatim owner rulings. [`D-LC1`](#D-LC1)–[`D-LC11`](#D-LC11) and [`D-LC13`](#D-LC13) are designer decisions (the owner may overturn any of them).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LC1"></a>[`D-LC1`](#D-LC1) | **Designer's decision; the owner may overturn this.** A worker's committed change ends with `land`, with no required arguments; `HEAD` at that moment is the offer. **Rejected:** a claimed-criteria or summary argument (not evidence for a commit) and a commit-sha argument (the worker has one branch). | 2026-11-18, amended 2026-11-21 | [Section 2.1](#21-the-land-call) | Yes (`land.ts`, `claude/landing.go`, `native/ending.go`) |
| <a id="D-LC2"></a>[`D-LC2`](#D-LC2) | **Designer's decision; the owner may overturn this.** Checks the worker can fix at once (no commit, uncommitted paths, unformatted files, unchanged offer, second open call, owed wake) return inside the call and end nothing. | 2026-11-18 | [Section 2.2](#22-immediate-pre-park-checks) | Yes (`land.ts`, `PreToolUse` hook, `native/ending.go`) |
| <a id="D-LC3"></a>[`D-LC3`](#D-LC3) | **Designer's decision; the owner may overturn this.** Answers are a closed set: `refused` (`fence`, `judge`, `gate`), `conflict`, `reverted`, `design-answer`. Machinery waits and clean trunk take-ins are never answers. | 2026-11-18 | [Section 2.3](#23-closed-set-of-answers) | Yes (`chooseLandingCallAnswer`, `stageLandingAnswer`, `conflict.go` in `6079c019`) |
| <a id="D-LC4"></a>[`D-LC4`](#D-LC4) | **Designer's decision; the owner may overturn this.** A named obstacle is a second tool, `obstacle`, with typed fields. **Rejected:** an argument on `land` (admits an offer that is also a refusal) and keeping the footer on a suspending harness. | 2026-11-18 | [Section 2.5](#25-the-obstacle-tool) | Yes (`obstacle.ts`, `claude/landing.go`, `native/ending.go`) |
| <a id="D-LC5"></a>[`D-LC5`](#D-LC5) | **Designer's decision; the owner may overturn this.** Landed and proven are both recorded and neither opens the session; the call closes silently at proven, and a revert is the open call's answer. **Rejected:** closing at landed (requires a paid turn or outside transcript edit and a second delivery form for revert). | 2026-11-18 | [Section 3](#3-landed-and-proven-one-call-two-events) | Yes (`recordLandingCallLanded`, `reconcileLandingCalls`, `appendRevert`, `c9455679`, `2bd05bd3`) |
| <a id="D-LC6"></a>[`D-LC6`](#D-LC6) | **Designer's decision; the owner may overturn this.** One call record per call in the store, written only by the drain; one immutable answer per call; delivery form recorded. | 2026-11-18 | [Section 4.1](#41-one-record-per-call-one-writer) | Yes (`landing_call.go`) |
| <a id="D-LC7"></a>[`D-LC7`](#D-LC7) | **Designer's decision; the owner may overturn this.** On pi the answer is produced by the tool when the harness replays the unanswered call. **Rejected:** appending a result to the session file from outside (no lock or supported interface) and a blocking tool that waits (one live process per call). | 2026-11-18 | [Section 5.1](#51-unanswered-call-replay-and-hand-off-files) | Yes (`land.ts`, `run-pi`) |
| <a id="D-LC8"></a>[`D-LC8`](#D-LC8) | **Designer's decision; the owner may overturn this.** pi provides park, open-without-a-prompt, and `pi --features`; `call-suspends` activates only when `parked-tool-calls` is reported. **Rejected:** an interim form that parks by killing the process. | 2026-11-18 | [Section 5.3](#53-required-pi-capabilities-and-loop-start-probe) | Yes (`probePiEndingCapability`) |
| <a id="D-LC9"></a>[`D-LC9`](#D-LC9) | **Designer's decision; the owner may overturn this.** A node's ending form is pinned when it starts; `footer` remains the whole fallback for harnesses or binaries without suspending capability. | 2026-11-18 | [Section 5.3](#53-required-pi-capabilities-and-loop-start-probe), [Section 7](#7-graph-integration-and-footer-parity) | Yes (`brief_ending.go`, `recordEndingCapabilities`) |
| <a id="D-LC10"></a>[`D-LC10`](#D-LC10) | **Designer's decision; the owner may overturn this.** tillr never compacts a session that holds an open or answered (undelivered) call. | 2026-11-18 | [Section 5.2](#52-failure-handling-transcript-check-and-compaction-guard) | Yes (`10302089`, `designer_compaction.go`, `storelog.SessionHoldsCall`) |
| <a id="D-LC11"></a>[`D-LC11`](#D-LC11) | **Designer's decision; the owner may overturn this.** A late `reverted` answer resumes the worker's own session with its candidate branch checked out (restoring `<lane-root>/<item-id>/worktree` from `refs/tillr/items/<item-id>` if budget eviction removed it) when the transcript remains, falling back to `fresh-session` with the reason recorded otherwise. | 2026-11-18, updated 2026-11-30 | [Section 4.2](#42-post-landing-worktree-retention-and-branch-return) | Yes (`stageWorkerSession`, `landing_call.go` in `c9455679`) |
| <a id="D-LC12"></a>[`D-LC12`](#D-LC12) | **Owner ruling (2026-11-20):** *"I still want the experience of that suspended tool call to be the same. Like the agent delivers whatever they think they should deliver and then we gate it by whatever mechanism that we should be gating things and send it back if there's a change."* Every suspending worker backend uses `call-suspends`. **Designer's adapter mechanics (open to owner overturn):** Claude Code uses an adapter-managed stdio MCP server, `PreToolUse` `deny`/`defer`/`allow`, `Stop` nudge, promptless `--resume`, and a loop-start probe; `native` runs the same checks, park flush, and `tool_result` replay in Go with static `call-suspends`. **Rejected:** `call-then-message`, blocking MCP calls across a live gate, and mid-call signals or outside JSONL edits. | 2026-11-20, updated 2026-11-28 | [Section 6.1](#61-the-mechanism-on-claude-code), [Section 6.2](#62-the-mechanism-on-the-native-go-adapter) | Yes (`claude/landing.go`, `probeClaudeEndingCapability`, `native/ending.go`) |
| <a id="D-LC13"></a>[`D-LC13`](#D-LC13) | **Designer's decision; the owner may overturn this.** On eligible `no_change` writing stages — `single-worker@v1` `work` (built in `allowsSingleWorkerNoChange`), and extended to `work-then-judge@v1` / `work-then-judge-long@v1` `work` by [`D-JL43`](tillr-judge-and-lifecycle.md#D-JL43) (2026-12-22, designer from a filed request; unbuilt / filed), excluding `seat == "verify"` and active `BlockConflict != nil` runs under [`D-JL45`](tillr-judge-and-lifecycle.md#D-JL45) (2026-12-23, designer from a filed request; unbuilt / filed) — expose `no_change({cause, evidence, why_no_change})` alongside `land` and `obstacle`; close silently as `closed-no-change` when independent verification (`verify` or `work-then-judge@v1` `judge`) passes and deliver `refused` (stage `judge`) when it fails. Disallowed `no_change` offers/footers on `seat=verify` worker runs settle as `RefusalNoOp` returning to `in-queue` rather than closing or holding on `settle-failed`, and `completeNoChangeExit` refuses `d.BlockConflict != nil` or self-originated `seat=verify` findings while preserving `planned-build@v1` `verify` approval of a `plan`-stage finding (`D-JL45`). **Rejected:** overloading `land` or `obstacle`, closing without independent verification, or allowing `seat=verify` / `BlockConflict != nil` runs to originate `no_change` and self-close. | 2026-11-22, amended 2026-12-22 and 2026-12-23 | [Section 2.6](#26-the-no_change-tool-on-planned-buildv1) | Yes for `single-worker@v1` (`no_change.ts`, `claude/landing.go`, `native/ending.go`); `work-then-judge@v1` extension (`D-JL43`) and `seat=verify` / conflict guard (`D-JL45`) filed |
| <a id="OQ-LC1"></a>[`OQ-LC1`](#OQ-LC1) | **Owner ruling (2026-11-30, Option A):** *"keep an item's directory and scratch idle until the full suite passes, deleting earlier only at the count or disk cap."* After merge to `main`, `<lane-root>/<item-id>/worktree` and scratch stay idle until `refs/tillr/green` proves the merge, evicted earlier only at the configured count or disk cap (`collectEndedItemDir`, `collectIdleWorktrees`). **Rejected:** Option B (deleting the directory and scratch immediately at merge). | 2026-11-30 | [Section 4.2](#42-post-landing-worktree-retention-and-branch-return) | Yes (`ended_item_lane.go`, `worktree_collect.go`) |
