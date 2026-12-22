---
title: "Should external-fix settlements suppress new-instance reopens or autonomous triage re-dispatch?"
author: "Agent"
date: 2026-12-10
updated: 2026-12-22
status: in-review
stage: DESIGN
stage-since: 2026-12-10
tags: [tillr, watch, alerting, triage, settle, external-fix, design]
summary: "Design record raising OQ-TWEFR1 for owner ruling on how tillr-watch and autonomous alert triage should behave when a new matching instance arrives on an alert episode previously settled with --outcome external-fix, weighing standing owner rulings R-AW4, R-AW5, OQ-AW1, and R-AT7 against repeated futile triage runs and whale-optionality (Operating Ruling 1.1)."
next: "Owner ruling on OQ-TWEFR1 (keep R-AW4/R-AW5 unchanged, add a bounded --until window on external-fix, or keep watch reopening intact while suppressing only autonomous LLM triage re-dispatch)."
depends-on:
  - ../tillr-watch.md
  - ../../reference/tillr-watch-alert-workflow.md
  - ../../reference/tillr-watch-alert-workflow.md#R-AW4
  - ../../reference/tillr-watch-alert-workflow.md#R-AW5
  - ../../reference/tillr-watch-alert-workflow.md#OQ-AW1
  - ../../reference/tillr-watch-alert-workflow.md#D-AW5
  - ../../reference/tillr-watch-alert-workflow.md#D-AW14
  - ../../reference/tillr-watch-alert-workflow.md#D-AW17
  - ../../reference/tillr-alert-triage-seat.md#R-AT7
  - ../../reference/operating-rulings.md
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
vantage:
  status-chip: true
design-audit:
  content-sha256: "f1f9c70fb7a06c676b718db90b2fe8ac4ba6aa796d153e881a415ccd7b3fc717"
  open-oqs:
    - OQ-TWEFR1
---

# Should `external-fix` settlements suppress new-instance reopens or autonomous triage re-dispatch?

**Status:** 2026-12-22, verified at `3dcb4c0e459b`. Design record in review; nothing is built, and implementation waits on owner ruling [`OQ-TWEFR1`](#OQ-TWEFR1). Recent updates to [`../tillr-watch.md`](../tillr-watch.md) (`de797b69`, `44b73f55`) were link-graduation and punctuation edits requiring no change to this record. Per [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this record lives in its own file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or any existing record under `docs/design/tillr-watch/`. All option mechanics and trade-off analyses below are the designer's proposals for owner decision and are not owner rulings.

> **In short.** Settling an alert with `--outcome external-fix` covers only one observed instance and has no open local queue item, so any later matching observation reopens the episode, clears its `settled_*` columns and `triaged_at`, resets `triage_state` to `'untriaged'`, and makes it immediately eligible for autonomous LLM triage on an upstream condition that triage cannot fix. Suppressing reopens collides with standing owner rulings [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and [`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7), while routing every recurrence directly to `operator-session` is in tension with the whale-optionality ruling ([Operating Rulings §1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)); choosing among the three options requires an owner ruling.

**Why it matters.** On an un-fingerprinted rule, every new matching observation after an `external-fix` settlement reopens the episode and resets `triage_state` to `'untriaged'` and `triaged_at` to `NULL`, making the episode immediately eligible for `SeatTriage` again. Because `SeatTriage` cannot land an upstream fix or settle with `--outcome external-fix` ([§1.5](../../reference/tillr-watch-alert-workflow.md#15-alignment-with-the-alert-triage-seat)), each re-dispatched run (up to `DefaultTriageMaxTurns = 15` turns in [`tools/tillr-drain/drain/alert_triage.go`](../../../tools/tillr-drain/drain/alert_triage.go)) burns autonomous LLM spend and triage slot capacity only to re-investigate and escalate the same upstream condition again until the fix rolls out.

**The shape.** Three mutually exclusive policy choices are presented in [`OQ-TWEFR1`](#OQ-TWEFR1): keep single-instance reopen unchanged ([§2.1](#21-option-a-keep-standing-rulings-unchanged)), add a bounded `--until` window to `--outcome external-fix` ([§2.2](#22-option-b-add-a-bounded---until-window-on-external-fix)), or keep watch reopening intact while suppressing only autonomous LLM triage re-dispatch ([§2.3](#23-option-c-keep-watch-reopening-intact-suppress-only-autonomous-llm-triage-re-dispatch)).

**Cost.** Option A leaves repeat `SeatTriage` runs on un-fingerprinted rules governed only by `when.fingerprint`, per-run turn caps, and orthogonal dispatch guards (same-process in-memory cooldown, recent matching sibling episodes, active-lane checks, and consumer-core escalation); Option B narrows [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) to allow bounded suppression without an open local queue item; Option C adds a prior-external-fix check on triage dispatch and routes recurrences directly to `operator-session` (waking the whale until the upstream fix rolls out or the rule is fingerprinted).

**Start at** [§3](#3-open-questions) for [`OQ-TWEFR1`](#OQ-TWEFR1), and [§2](#2-the-three-options-and-their-trade-offs) for the behavior and invariants of each option.

**Needs your ruling:** [`OQ-TWEFR1`](#OQ-TWEFR1).

**Reads with:** [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) (standing owner rulings [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and designer decisions [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5), [`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14), [`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)), [`../../reference/tillr-alert-triage-seat.md`](../../reference/tillr-alert-triage-seat.md) (autonomous `SeatTriage` eligibility and [`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7)), [`../../reference/operating-rulings.md`](../../reference/operating-rulings.md) (correctness vs. efficiency routing [§0.1](../../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing) and whale-optionality [§1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)), [`../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md`](../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) (item-linked quiet periods for local `fix-fault`/`fix-rule` items), and [`./settled-fingerprint-reopen.md`](./settled-fingerprint-reopen.md) (fingerprinted `settle` reopen).

---

## 1. Current behavior and the ruling collision

### 1.1 Verified code behavior at `3dcb4c0e459b`

Four code paths govern what happens after an episode is settled with `OutcomeExternalFix` (`"external-fix"`):

1. **External-fix settlement carries no open local item (`tools/tillr/watch/lifecycle.go`, `tools/tillr/watch/autosettle.go`).** Manual `tillr watch settle <alert-id> --outcome external-fix` (`OutcomeExternalFix`) populates `settled_repo`, `settled_commit`, `settled_ref`, and `settled_reason` (`externalSettleColumnNames`) on `alert_episodes`, leaves `tracking_item_id` empty, and writes no row to `alert_item_links` ([`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14)). Since `8cf5f7c9`, `autoSettleInvestigated` in `tools/tillr/watch/autosettle.go` also auto-settles a resolved investigated episode with `outcome = OutcomeExternalFix` when its governing linked item ends in terminal state `resolved-elsewhere`. In both cases, no open local queue item backs the settlement.
2. **New-instance reopen checks (`tools/tillr/watch/eval.go`, `tools/tillr/watch/source.go`).** In `(episode).reopenCause`, a settled episode whose rule declares `when.fingerprint` stays settled while matching observations carry the same concrete scalar `settled_fingerprint` ([`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)); any changed fingerprint, or any matching event past `settled_seq` on a rule without `when.fingerprint`, returns `"new-instance"`. In SQLite reconciliation (`eval.go`), item-linked quiet suppression (`qDec.QuietActive`) applies only when `tracking_item_id` names an open local `fix-fault` or `fix-rule` item (and never activates in standalone in-memory `source.go` reconciliation under [`D-TW-AF2`](../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2)), so an `external-fix` episode always falls through to reopen (`changes.reopen` when `tracking_item_id` is empty, or `changes.reopenSettledTerminal` if a terminal `resolved-elsewhere` item was linked).
3. **Reopening clears `settled_*` and persisted triage state (`tools/tillr/watch/eval.go`, `tools/tillr/watch/lifecycle.go`, `tools/tillr/watch/triage.go`).** `changes.reopen` resets `settlement_state` to `'uninvestigated'`, clears `outcome` and the `settled_*` watermarks, calls `appendExternalSettleResetSets` to null `settled_repo`, `settled_commit`, `settled_ref`, and `settled_reason`, and calls `appendTriageResetSets` to set `triage_state = 'untriaged'` and null `active_triage_run_id`, `escalated_to`, `triage_outcome`, `triage_run_id`, and **`triaged_at`** (with `clearMemSettlement` mirroring the reset in `source.go`). Historical `watch.alert.settled` events remain in the event log.
4. **Immediate triage eligibility vs. dispatch guards (`tools/tillr/watch/triage.go`, `tools/tillr-drain/drain/alert_triage.go`).** `ReadEligibleTriageEpisodes` selects every `open` episode (or `resolved` + `uninvestigated` episode) with `active_triage_run_id IS NULL` and `triage_state = 'untriaged'` whose rule routes to `triage`, so a reopened `external-fix` episode is **immediately eligible** for dispatch. In `dispatchAlertTriage` (reading via `watch.ReadSidecarOrStore` when a sidecar `watch.db` exists), the reopened episode's own prior triage provides **no persisted cooldown**: `readRecentTriagedEpisodes` queries only `alert_episodes` rows with `triaged_at IS NOT NULL` inside `(now - DefaultTriageCooldown, now]` (`DefaultTriageCooldown = 10m`), and `appendTriageResetSets` cleared the reopened row's `triaged_at` to `NULL`. Dispatch is still subject to orthogonal guards:
   - **Same-process in-memory cooldown (`Loop.triageRT.recent`, `recordTriageCooldown` / `isRecentlyTriagedInMemory`):** if the same live `Loop` process launched or finished a `SeatTriage` run matching any key from `triageEpisodeDebounceKeys` (`alert:`, `rule-subject:`, or `item:`) within `10m`, the reopened episode stays debounced until that in-memory timestamp expires or the loop restarts (an episode settled manually without a recent triage run in that process, or reopened after a loop restart, has no in-memory cooldown entry).
   - **Matching sibling-episode SQL cooldown (`readRecentTriagedEpisodes`):** another `alert_episodes` row whose `triaged_at` is non-null within `10m` and shares a `rule-subject:` or `item:` debounce key also suppresses dispatch for that window.
   - **Other guards:** `consumerCoreRuleIDs` deterministically escalates shipped core rules in consumer repositories directly to `operator-session` without launching an LLM; `hasActiveRunningLaneForEpisode` skips episodes whose item has an active running lane; dispatch-scope filtering, closed-backend escalation, and concurrency/ad-hoc caps also apply.
   - When none of those guards applies (such as an eligible reopened `external-fix` episode in the `tillr` repository or a repository-local rule in a consumer repository with no active in-memory or sibling cooldown match), `dispatchAlertTriage` immediately launches a new `SeatTriage` run (capped at `DefaultTriageMaxTurns = 15`), even though `SeatTriage` cannot settle `external-fix` directly ([§1.5](../../reference/tillr-watch-alert-workflow.md#15-alignment-with-the-alert-triage-seat)) and can only re-investigate and escalate again.

### 1.2 Standing rulings in tension (why an owner ruling is required)

Under [Section 2.2a of the operating rulings](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), [`OQ-TWEFR1`](#OQ-TWEFR1) stays open because two sets of standing owner rulings pull in opposite directions:

- **Single-instance settlement and item-bound suppression:**
  - **[`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) (owner, 2026-11-23):** Acknowledging an alert covers one instance only and never ignores later instances. Designer decision [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5) applies the same single-instance bound to `settle` so settlement never becomes an unbounded mute.
  - **[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (owner, 2026-11-23):** Continuing suppression is parameterized by what is ignored, linked to an open queue item, and lifted automatically once that item is in. An `external-fix` settlement has no open local queue item by definition ([`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14)).
  - **[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) (owner, 2026-11-23):** Every silence carries `--until` or `--until-change` in addition to its open item; whichever comes first lifts it.
  - **[`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7) (owner, 2026-11-23):** Re-confirms [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) and [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) for autonomous triage: new instances reopen as `untriaged`, and triage never creates silences.
- **Whale-optionality and spend efficiency:**
  - **[Operating Rulings §1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) (owner, 2026-12-02 / 2026-12-03):** The whale (`operator-session`) is for exceptions, not steady-state or already-known noise.
  - **[Operating Rulings §0.1](../../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing) (owner, 2026-12-18):** Routine efficiency handling should not burn expensive LLM runs where the seat cannot settle the condition.

Because Option B narrows [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (time-bounded suppression without an open local item), Option C trades away [§1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) quietness by waking `operator-session` on every recurrence, and Option A leaves un-fingerprinted `external-fix` episodes immediately eligible for repeat `SeatTriage` runs whenever no orthogonal dispatch guard matches, a design or build seat cannot settle this policy choice unilaterally.

---

## 2. The three options and their trade-offs

*Designer's specification of candidate mechanisms; none is settled until [`OQ-TWEFR1`](#OQ-TWEFR1) is answered.*

### 2.1 Option A: Keep standing rulings unchanged

- **Behavior:** No change to `tools/tillr/watch` or `dispatchAlertTriage`. `external-fix` continues to settle one observed instance; a new matching instance reopens the episode, clears `settled_*` and `triaged_at`, and makes the episode immediately eligible for `SeatTriage` (dispatched whenever no same-process in-memory cooldown entry, recent matching sibling episode in `readRecentTriagedEpisodes`, active running lane, or consumer-core guard suppresses it).
- **Consequences:** Preserves [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and [`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7) with zero schema, evaluator, or CLI additions. Rules that want one notice per underlying instance must declare `when.fingerprint` ([`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)); shipped core rules in consumer repositories are already escalated without an LLM by `consumerCoreRuleIDs`. Un-fingerprinted rules settled as `external-fix` in the `tillr` repository (or repository-local rules in consumer repositories) continue to re-dispatch `SeatTriage` (up to `DefaultTriageMaxTurns = 15` turns per run) on recurrences whenever no in-memory or sibling cooldown or other dispatch guard blocks them until the upstream fix is rolled into the local environment.

### 2.2 Option B: Add a bounded `--until` window on `external-fix`

- **Behavior:** Narrow [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) and [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) strictly for manual `--outcome external-fix` so `tillr watch settle --outcome external-fix` accepts an optional explicit `--until <dur|time>` (never an unbounded default; rejected on `fix-rule`, `fix-fault`, and `no-change`). While `now < settled_until_ms`, `(episode).reopenCause` treats later matching observations on that episode as covered (refreshing `last_observed_seq`, `observation_count`, and `bundle_json` quietly). Once `now >= settled_until_ms`, the next matching observation reopens the episode (`cause = "external-fix-expired"`), clears `settled_*` (including `settled_until_ms`), and wakes the receiver normally. `autoSettleInvestigated` (`resolved-elsewhere`) keeps `settled_until_ms = NULL` (single-instance).
- **State ownership and compatibility:** Adds nullable `settled_until_ms INTEGER` on `alert_episodes` (registered via `store.RegisterColumn` in `eval.go`, mirrored in `state_sqlite.go` and `memEpisode` in `source.go` so standalone `--state` mode stays neutral under [`D-AW10`](../../reference/tillr-watch-alert-workflow.md#D-AW10)), updates `checkSettleConflict` to require matching `settled_until_ms` for idempotency, and exposes `settled_until` in `watch.alert.settled`, `tillr watch status`, and Observatory `#/alert/<id>` ([`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6)).
- **Consequences:** Stops both autonomous `SeatTriage` re-dispatch and `operator-session` wake noise (serving [Operating Rulings §1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)) while an upstream fix is rolling out, while remaining strictly time-bounded and auditable. Requires an explicit owner narrowing of [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (permitting time-bounded suppression without an open local queue item).

### 2.3 Option C: Keep watch reopening intact; suppress only autonomous LLM triage re-dispatch

- **Behavior:** Leave [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and the watch evaluator's reopen rules completely unchanged. When a new matching instance arrives on an `external-fix`-settled episode, `alert_episodes` still reopens as `open` / `uninvestigated` and surfaces in `tillr watch status`, `tillr watch wait`, `unsettled-watch-alerts`, and the Observatory. However, `dispatchAlertTriage` checks whether the episode's immediately preceding `watch.alert.settled` event (read via `watch.ReadSidecarOrStore`, or via a retained prior-external-fix marker) recorded `outcome == "external-fix"` with no intervening non-external settlement. When it did, `dispatchAlertTriage` does **not** allocate a triage slot or launch `SeatTriage`; instead, following the same deterministic zero-LLM escalation pattern used for `consumerCoreRuleIDs` in [`tools/tillr-drain/drain/alert_triage.go`](../../../tools/tillr-drain/drain/alert_triage.go), it calls `eval.RecordTriage` (`outcome = "escalated"`, `escalate_to = "operator-session"`) carrying the prior `external-fix` target (`repo@commit`, `ref`, or `item_id` for `resolved-elsewhere`) and `reason` as context. Once an operator later settles the episode with `fix-fault` or `fix-rule`, normal triage behavior resumes.
- **State ownership and compatibility:** Lives strictly in `tools/tillr-drain` (plus a read-only helper in `tools/tillr/watch` if needed), keeping `tools/tillr/watch` free of `tillr-drain`/`tillr-item` imports (`TestBoundaries`, [`D-AW10`](../../reference/tillr-watch-alert-workflow.md#D-AW10)) and leaving standalone `--state` watch mode unchanged.
- **Consequences:** Eliminates futile autonomous LLM triage runs (`SeatTriage` cannot land an upstream fix or issue `external-fix` anyway) with zero relaxation of [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), or [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) - no alert is silently hidden. Trade-off: `operator-session` still wakes on each recurrence (in tension with [Operating Rulings §1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)) until the upstream fix is rolled out or the rule declares `when.fingerprint`.

---

## 3. Open Questions

1. 💬 **OQ-TWEFR1: How should `tillr-watch` and autonomous triage handle new-instance reopens on an episode settled with `--outcome external-fix`?**

   <!-- vantage: question id=OQ-TWEFR1 leaning="Option C - keep watch reopening intact under R-AW4/R-AW5/OQ-AW1 and suppress only autonomous LLM triage re-dispatch, routing recurrences with prior external-fix context directly to operator-session." -->

   When an alert is settled with `--outcome external-fix`, no open local queue item exists, so any new matching event on an un-fingerprinted rule reopens the episode, clears `settled_*` and `triaged_at`, and makes it immediately eligible to re-dispatch `SeatTriage` (whenever no in-memory or sibling cooldown or other dispatch guard suppresses it), spending autonomous LLM runs on an upstream condition that triage cannot settle as `external-fix`. Choose one policy:
   - **Option A:** Keep [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) unchanged (no suppression; rely on `when.fingerprint`, per-run turn caps, and existing dispatch guards).
   - **Option B:** Narrow [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) to allow an explicit bounded `--until <dur|time>` window on manual `--outcome external-fix` (quieting both `SeatTriage` and `operator-session` until the deadline).
   - **Option C:** Keep watch reopening intact under [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and suppress only autonomous LLM triage re-dispatch (deterministically escalating recurrences to `operator-session` with the prior `external-fix` reference).

   _Leaning:_ Option C - keep watch reopening intact under [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) and suppress only autonomous LLM triage re-dispatch, routing recurrences with prior external-fix context directly to operator-session.

   **Answer:**
   > _(empty - fill in when decided)_

---

## Decision Ledger

No decision is settled yet; this section will record the settled ruling once [`OQ-TWEFR1`](#OQ-TWEFR1) is answered.
