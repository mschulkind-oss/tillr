---
title: "Fresh-session recovery on retry and unbacked resume after parked calls or run-link-missing"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - run
  - sessions
  - pi
  - retry
  - design
summary: "Settles the clear-versus-refuse policy and layered ownership between tillr-drain and tools/tillr-run/backends/pi/run-pi when retrying or resuming an item whose prior run ended via a parked ending call or run-link-missing. Existing Pi resume_unusable protection and ActionRetry fresh staging remain intact; four designer decisions (D-PSR1 to D-PSR4) close the remaining drain-side retry/continuation and Pi-adapter landing-answer bypass gaps with zero open questions."
depends-on:
  - ../reference/tillr-landing-call.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Fresh-session recovery on retry and unbacked resume after parked calls or run-link-missing

**Status:** Decided, not yet built in full as of `b1172a41f2ab` (2026-12-22). Two partial protections are already live on `b1172a41f2ab`: ordinary `ActionRetry` dispatches in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) skip session reuse so `LaneStager.Stage` mints a fresh UUID, and [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) replaces `missing`, `parked`, or `invalid` Pi transcripts when `landing-answer.json` is absent (`3ab1d32013c0`, `29f1499bf8bc`, `11f35df72d26`). The remaining `tillr-drain` and Pi-adapter gaps specified in [`D-PSR1`](#D-PSR1)–[`D-PSR4`](#D-PSR4) are not yet built. Zero open questions remain under [Open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); all four decisions in the [Decision Ledger](#decision-ledger) are designer decisions that the owner may overturn.

---

## 1. Diagnosis on `b1172a41f2ab`

When a suspending Pi session ends on an unanswered ending tool call (`land`, `obstacle`, `surface_work`, `no_change`, or `rebase_trunk`), reopening that transcript with a normal prompt rather than a valid `call-suspends` answer replay causes Pi to emit `agent_end` with `messages: []` immediately and exit without a report, offer, or refusal. `unclassifiedRunReason` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) then classifies the finished run under `run-link-missing`.

Direct inspection of `b1172a41f2ab` establishes what already works and what still fails:

- **Already on trunk:**
  - Ordinary operator retries (`ActionRetry` in `tools/tillr-drain/internal/planner/plan.go`) leave `SessionTurn` and `Resume` unset and skip `bindNodeSession`, `stageNodeSession`, and `stageWorkerSession`, so `LaneStager.Stage` (`tools/tillr-drain/drain/stage.go`) calls `sessionIDFor("")` and writes a new UUID to `<lane-root>/<item-id>/session-id` (where `resolveLaneRoot` in `tools/tillr-drain/main.go` selects `--lane-root`, existing `.tillr/lanes`, or `.tillr/items`).
  - `tools/tillr-run/backends/pi/run-pi` detects `resume_unusable=missing|parked|invalid` when `TILLR_SESSION_MODE=resume` and `landing-answer.json` is absent from the run's durable directory, replaces `<lane-root>/<item-id>/session-id` with a fresh UUID, switches to `session_mode=new` with `prompt=$brief`, and removes `landing-answer.json`, `landing-prompt`, `landing-call-id`, and `landing-delivery`.
- **Residual gaps on `b1172a41f2ab`:**
  1. **`AuthorizeRetry` leaves answered calls and `node_sessions` intact:** `AuthorizeRetry` (`tools/tillr-drain/drain/retries.go`) closes an unanswered `call.offered` via `projectLandingCall(..., "superseded", at)`, but `projectLandingCall` (`tools/tillr-drain/drain/landing_call_lifecycle.go`) returns early without closing when `call.answered` already exists. In addition, `AuthorizeRetry` never deletes `node_sessions` rows for the superseded run (negative check on `b1172a41f2ab`: `rg -n 'DeleteNodeSession|node_sessions|session-id|SessionIDFile' tools/tillr-drain/drain/retries.go` returns zero matches).
  2. **Non-`ActionRetry` drain continuation and session-reuse paths lack parked and `run-link-missing` guards:** `bindNodeSession` (`tools/tillr-drain/internal/planner/plan.go`), `stageNodeSession` (`tools/tillr-drain/drain/worker_session.go`), `stageInfrastructureSession` (`tools/tillr-drain/drain/infrastructure_hold.go`), `(*Loop).runContinuation` (`tools/tillr-drain/drain/loop.go`), and `Resume` (`tools/tillr-drain/drain/resume.go`) do not check whether the prior run ended unclassified (`run-link-missing`) or offered a parked ending call without a valid undelivered answer for that session.
  3. **`run-pi` skips `resume_unusable` unconditionally when `landing-answer.json` exists:** `tools/tillr-run/backends/pi/run-pi` bypasses `resume_unusable` whenever `landing-answer.json` exists in the run's durable directory, before checking whether the run is a `call-suspends` writer run. A leftover `landing-answer.json` on a `footer`, `call-blocks`, or read-only/non-writer resume suppresses `resume_unusable` without entering the `call-suspends` answer validator, passing the parked `--session` straight to Pi.
  4. **Incomplete adapter cleanup and unverified transcript session identity:** When `resume_unusable` replaces `session`, `BOARD_DRAIN_SESSION` remains exported with the old UUID, and `landing-offer.json`, `landing-transcript`, and `landing-state.json` open entries remain on disk. Separately, `pihelper.LandingCallHeld` (`tools/tillr-run/pihelper/landing_call_held.go`) checks `entries[0]["type"] == "session"` but does not verify `entries[0]["id"]` matches the selected session UUID.

---

## 2. Clear to fresh session, never hard-refuse into an operator hold (`D-PSR1`)

*Designer's decision ([`D-PSR1`](#D-PSR1)); the owner may overturn this.*

Standing ruling [The whale is optional: abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) requires routine lifecycle and machinery faults (`run-link-missing`, `resume-failed`) to settle automatically inside tillr without waiting for an operator CLI action or manual file deletion. Likewise, [the landing-call reference](../reference/tillr-landing-call.md#43-delivery-forms) and [`D-LC11`](../reference/tillr-landing-call.md#D-LC11) already establish `fresh-session` as the fallback whenever a session cannot be reopened.

Therefore:

1. **Clear/replace to a fresh session on unbacked parked or `run-link-missing` reuse.** Whenever a retry or an unbacked resume/continuation encounters a session whose prior run ended via a parked ending call without a valid held answer for that exact session and call, or ended unclassified (`run-link-missing`), tillr clears/replaces the session with a freshly minted UUID, runs in `new` mode with the full staged brief, and clears stale landing artifacts so work starts fresh automatically.
2. **Preserve `call-not-held` for genuine `call-suspends` answer deliveries.** When `tillr-drain` stages a `landing-answer.json` to deliver an undelivered `call.answered` to an open parked call on a `call-suspends` writer run, `tools/tillr-run/backends/pi/run-pi` preserves its existing `call-not-held` refusal behavior (covered by `tools/tillr-run/backends/pi/testdata/land-extra.test.mjs`) if `landing-transcript` is missing or no longer holds that `call_id`. A genuine broken answer delivery must not silently degrade into a plain user message or silently drop the answer.

---

## 3. Layered ownership between `tillr-drain` and `tillr-run` (`D-PSR2`)

*Designer's decision ([`D-PSR2`](#D-PSR2)); the owner may overturn this.*

Neither layer alone holds all the facts required to prevent parked or `run-link-missing` session reuse:

| Layer | Facts it owns | Responsibility |
| :--- | :--- | :--- |
| **`tillr-drain`** (primary owner) | SQLite `retries`, `node_sessions`, `runs`, `refusals`, `landings`, `gate.verdict`, and `call.*` events (`call.offered`, `call.answered`, `call.delivered`, `call.closed`) | Invalidate superseded `node_sessions` and undelivered `call.*` records on `AuthorizeRetry`; refuse to reuse prior sessions from `run-link-missing` or unbacked parked runs across all resume and continuation entry points; clean stale landing artifacts when flipping to fresh-session mode |
| **`tools/tillr-run/backends/pi/run-pi` and `tools/tillr-run/pihelper/landing_call_held.go`** (adapter safety net) | Local Pi JSONL transcript (`$resume_session_file`), `ending-capability`, writer detection, `landing-*` hand-off files in the run's durable directory, and `<lane-root>/<item-id>/session-id` | Gate the `landing-answer.json` exemption strictly on `call-suspends` writer runs; verify the transcript header's session ID matches the selected `$session`; replace unusable transcripts (`missing`, `parked`, `invalid`) with a fresh UUID, re-export `BOARD_DRAIN_SESSION`, and remove stale landing offer/state/transcript artifacts |

**Adapter scope:** The Pi adapter safety net is in scope for this contract. Adapter-side changes to `tools/tillr-run/backends/claude/run-claude` and `tools/tillr-run/native/` are out of scope: the `tillr-drain` contract in [Section 4](#4-tillr-drain-invalidation-and-continuation-guards-d-psr3) protects all adapters uniformly, and `tools/tillr-run/native/` already repairs unanswered trailing tool calls in `RepairInterruptedTools`.

---

## 4. `tillr-drain` invalidation and continuation guards (`D-PSR3`)

*Designer's decision ([`D-PSR3`](#D-PSR3)); the owner may overturn this.*

### 4.1 `AuthorizeRetry` store invalidation

Inside `AuthorizeRetry` (`tools/tillr-drain/drain/retries.go`), within the existing SQLite write transaction (keeping `AuthorizeRetry` store-only with no direct filesystem mutations):

1. **Supersede any undelivered call offered by the retried run:** For the latest `call.offered` belonging to `req.RunID` (and, when clearing an eligible blocked conflict, `c.RunID`), append `call.closed` with `reason: "superseded"` whenever the call has neither `call.delivered` nor `call.closed` — including when `call.answered` was already recorded for that call. Preserve `projectLandingCall`'s single-answer immutability ([`D-LC6`](../reference/tillr-landing-call.md#D-LC6)) for normal landing projections by adding an explicit supersession helper for retry rather than weakening `projectLandingCall` for ordinary answer recording.
2. **Invalidate superseded `node_sessions` bindings:** Delete any `node_sessions` row for `req.ItemID` whose `last_run_id` equals `req.RunID` (or the superseded conflict's `c.RunID`), using a helper in [`tools/tillr-drain/internal/flowgraph/node_session.go`](../../tools/tillr-drain/internal/flowgraph/node_session.go) alongside `DeleteNodeSession`. That guarantees no subsequent `bindNodeSession` or `stageNodeSession` pass inherits a session handle from the retried run.

### 4.2 Session-reuse and continuation guards

Across drain planning, staging, and same-attempt continuation:

1. **Prior-run usability check for `SessionTurn` reuse:** Add a store helper reporting whether a candidate prior run is ineligible for unbacked session reuse because either:
   - the run is unclassified (matches the `run-link-missing` condition: no refusal, landing, or gate verdict recorded, or run record missing/unfinished), or
   - the run recorded `call.offered` whose call has no `call.delivered` and no valid undelivered `call.answered` being staged for the current turn (for example, the call is still open unanswered or closed as `superseded`).
2. **Apply the guard to `bindNodeSession`, `stageNodeSession`, and `stageInfrastructureSession`:**
   - In `bindNodeSession` (`tools/tillr-drain/internal/planner/plan.go`) and `stageNodeSession` (`tools/tillr-drain/drain/worker_session.go`), skip reusing `binding.SessionID` (leaving `SessionTurn = false` so `LaneStager.Stage` mints a fresh UUID) when `binding.LastRunID` is ineligible under rule 1 and the turn is not delivering a valid `call.answered` for that session.
   - In `stageInfrastructureSession` (`tools/tillr-drain/drain/infrastructure_hold.go`), apply the same check to `rec.RunID` before setting `spec.SessionID` and `d.RunRequest.SessionTurn = true`.
3. **Same-attempt continuation (`(*Loop).runContinuation` in `tools/tillr-drain/drain/loop.go` and `Resume` in `tools/tillr-drain/drain/resume.go`):**
   - After `reconcileStagedLandingAnswerForResume` runs on a non-fresh continuation (`!resumed.FreshSession` in `(*Loop).runContinuation`, `!request.FreshSession` in `Resume`), if `landing-answer.json` does not exist in the run's durable directory and the prior run offered an undelivered parked call (`call.offered` without `call.delivered`) or is unclassified (`run-link-missing`), flip the continuation to fresh-session mode (`FreshSession = true`, `SessionTurn = false`) and run `clearStaleLandingSessionArtifacts` before launching `l.runRestartable(ctx, resumed)` (in `(*Loop).runContinuation`) or `cfg.Steps.Run(ctx, *request)` (in `Resume`). When `Exec` (`tools/tillr-run/run/exec.go`) runs that `run.Request`, `prepareContinuationSession` (`tools/tillr-run/run/pause.go`) honors `req.FreshSession` by switching to `mode = "new"`, minting a new UUID, and building the continuation prompt from the full staged `brief.md`.

---

## 5. Pi adapter safety net (`D-PSR4`)

*Designer's decision ([`D-PSR4`](#D-PSR4)); the owner may overturn this.*

Update [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) and [`tools/tillr-run/pihelper/landing_call_held.go`](../../tools/tillr-run/pihelper/landing_call_held.go) as follows:

1. **Compute `call-suspends` writer eligibility before the `resume_unusable` guard:** Determine whether the run is a lane-worktree writer run whose effective ending capability is `call-suspends` (not `footer`, `call-blocks`, read-only, or non-writer) before checking `resume_unusable`. Exempt a resume from `resume_unusable=missing|parked|invalid` **only** when both hold: the run is an eligible `call-suspends` writer run AND `landing-answer.json` exists in the run's durable directory. Any other resume (including `footer`, `call-blocks`, or read-only/non-writer runs with a stale `landing-answer.json` on disk) runs the `resume_unusable` check normally.
2. **Verify transcript session ID in `pi-landing-call-held`:** Support checking the expected session UUID in `pihelper.LandingCallHeld` (for example via an optional `--session-id <uuid>` flag on `tillr-run pi-landing-call-held`, keeping existing two-argument callers compatible) so `run-pi` verifies `entries[0]["id"] == $session` before accepting `landing-transcript` as holding the answer's `call_id`. A transcript whose header ID does not match `$session` fails `pi-landing-call-held` and is never replayed against the wrong `--session`.
3. **Complete state reset when `resume_unusable` replaces the session:** When `resume_unusable` mints a new UUID and switches `session_mode=new` with `prompt=$brief`:
   - Re-export `BOARD_DRAIN_SESSION=$session` with the newly minted UUID.
   - Remove `landing-offer.json` and `landing-transcript` alongside `landing-answer.json`, `landing-prompt`, `landing-call-id`, and `landing-delivery`, and clear the `open` list in `landing-state.json` (preserving `refused` entries) so the fresh session's ending tools never observe a stale open offer from the replaced parked session.
4. **Preserve existing `call-not-held` refusal tests:** On an eligible `call-suspends` writer run with `landing-answer.json` staged, keep the existing `call-not-held` refusal path when `landing-transcript` is missing or fails `pi-landing-call-held`.

---

## 6. Verification and build scope

The build commit implementing [`D-PSR1`](#D-PSR1)–[`D-PSR4`](#D-PSR4) must include failing-first targeted tests covering:

- **`tools/tillr-drain`:**
  - `AuthorizeRetry` closing an answered-but-undelivered `call.offered` as `superseded` and deleting `node_sessions` rows for the superseded run.
  - `bindNodeSession` / `stageNodeSession` / `stageInfrastructureSession` starting a fresh session instead of reusing a session from a `run-link-missing` or unbacked parked run.
  - `(*Loop).runContinuation` and `Resume` flipping to `FreshSession` and clearing stale landing artifacts before invoking `l.runRestartable` / `cfg.Steps.Run` when no valid `landing-answer.json` remains on a parked or `run-link-missing` run.
  - A full retry cycle where a prior run ended in a parked ending call (`land` or `obstacle`) or `run-link-missing`, verifying the retried run mints a fresh `session-id` and starts fresh work without manually deleting `<lane-root>/<item-id>/session-id`.
- **`tools/tillr-run`:**
  - `run-pi` replacing a parked transcript with a fresh session even when a stale `landing-answer.json` exists on a `footer`, `call-blocks`, or read-only/non-writer run, updating `BOARD_DRAIN_SESSION` and clearing `landing-offer.json`, `landing-transcript`, and `landing-state.json` `open` entries.
  - `pihelper.LandingCallHeld` / `pi-landing-call-held` rejecting a transcript whose session header `id` disagrees with the selected `$session`.
  - Existing `tools/tillr-run/backends/pi/testdata/land-extra.test.mjs` and `tools/tillr-run/pi_session_relocate_test.go` regressions remaining green (including `call-not-held` on genuine `call-suspends` answer deliveries).
- Run `just pack-sync` if tracked files under `tools/tillr*` mirror into the embedded pack, and verify changed packages with targeted `go test` and `node --test` commands.

---

## Decision Ledger

All decisions below are designer decisions open to owner review and overturn.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PSR1"></a>[`D-PSR1`](#D-PSR1) | **Designer's decision; the owner may overturn this.** Clear/replace an unusable parked or `run-link-missing` session with a fresh session (`session_mode=new`, full staged brief, stale landing artifacts cleared) instead of hard-refusing into an operator hold, following [No `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [`D-LC11`](../reference/tillr-landing-call.md#D-LC11); preserve `call-not-held` refusal on genuine `call-suspends` writer answer deliveries whose transcript no longer holds the call. **Rejected:** hard-refusing retries until an operator deletes `session-id`, or silently dropping broken `call-suspends` answers. | 2026-12-22 | [Section 2](#2-clear-to-fresh-session-never-hard-refuse-into-an-operator-hold-d-psr1) | Partial (`run-pi` without `landing-answer.json` in `3ab1d32013c0`); remaining gaps unbuilt |
| <a id="D-PSR2"></a>[`D-PSR2`](#D-PSR2) | **Designer's decision; the owner may overturn this.** Split ownership across both layers: `tillr-drain` owns durable retry/resume session eligibility, `call.*` supersession, and `node_sessions` invalidation (the only layer with SQLite state), while `tools/tillr-run/backends/pi/run-pi` and `tools/tillr-run/pihelper/landing_call_held.go` own the local Pi transcript safety net. Adapter-side edits to `claude` and `native` are out of scope. **Rejected:** adapter-only ownership (cannot see `run-link-missing` or `node_sessions`) and drain-only ownership (leaves direct Pi resumes unprotected). | 2026-12-22 | [Section 3](#3-layered-ownership-between-tillr-drain-and-tillr-run-d-psr2) | No |
| <a id="D-PSR3"></a>[`D-PSR3`](#D-PSR3) | **Designer's decision; the owner may overturn this.** In `tillr-drain`: (1) `AuthorizeRetry` supersedes any undelivered `call.offered` for the retried run even when `call.answered` exists and deletes `node_sessions` rows whose `last_run_id` matches the superseded run, staying store-only; (2) `bindNodeSession`, `stageNodeSession`, and `stageInfrastructureSession` skip session reuse when the prior run is unclassified (`run-link-missing`) or has an unbacked parked call; (3) `(*Loop).runContinuation` and `Resume` flip to `FreshSession` with `clearStaleLandingSessionArtifacts` before calling `l.runRestartable` / `cfg.Steps.Run` when no valid `landing-answer.json` remains on a parked or `run-link-missing` run (so `tools/tillr-run/run/pause.go`'s `prepareContinuationSession` mints a fresh session from `brief.md`). | 2026-12-22 | [Section 4](#4-tillr-drain-invalidation-and-continuation-guards-d-psr3) | No |
| <a id="D-PSR4"></a>[`D-PSR4`](#D-PSR4) | **Designer's decision; the owner may overturn this.** In `tools/tillr-run/backends/pi/run-pi` and `tools/tillr-run/pihelper/landing_call_held.go`: (1) gate the `landing-answer.json` exemption from `resume_unusable` strictly on `call-suspends` writer runs; (2) verify `entries[0]["id"] == $session` in `pi-landing-call-held` when validating `landing-transcript`; (3) when `resume_unusable` replaces `session`, re-export `BOARD_DRAIN_SESSION`, delete `landing-offer.json` and `landing-transcript`, and clear `open` entries in `landing-state.json`. | 2026-12-22 | [Section 5](#5-pi-adapter-safety-net-d-psr4) | No |
