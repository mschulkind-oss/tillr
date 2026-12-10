---
title: "Should external-fix settlements suppress new-instance reopens or autonomous triage re-dispatch?"
author: "Agent"
date: 2026-12-10
status: draft
stage: DESIGN
stage-since: 2026-12-10
tags: [tillr, watch, alerting, triage, settle, external-fix, design]
summary: "Draft design record raising OQ-TWEFR1 for owner ruling on how tillr-watch and autonomous alert triage should behave when a new matching instance arrives on an alert episode previously settled with --outcome external-fix, weighing standing owner rulings R-AW4, R-AW5, and OQ-AW1 against repeated triage token burn."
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
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
vantage:
  status-chip: true
design-audit:
  content-sha256: "b67cc25bc50ac1222dd026a9b312966952c7ef9eb864902c92e0317732d2a35e"
  open-oqs:
    - OQ-TWEFR1
---

# Should `external-fix` settlements suppress new-instance reopens or autonomous triage re-dispatch?

**Status:** 2026-12-10, verified at `18bb7d0f38ee`. Draft design record answering `conflict-run-item-part-bfb8e54fcbf21116a57d1fb403ce3f65fc66811c3339d1e4b914e609af25376d-a1-n2` (`item-part-bfb8e54fcbf21116a57d1fb403ce3f65fc66811c3339d1e4b914e609af25376d`, split from the 36h efficiency scout + `TILLR-121`). Nothing is built; implementation waits on owner ruling [`OQ-TWEFR1`](#OQ-TWEFR1). Per [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this record lives in its own file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or any existing record under `docs/design/tillr-watch/`.

> **In short.** Settling an alert with `--outcome external-fix` covers only one observed instance and has no local open queue item, so any later matching observation reopens the episode, clears its `settled_*` columns, and re-dispatches autonomous LLM triage on an upstream condition that triage cannot fix. Changing that behavior collides with standing owner rulings [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), and [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) and requires an owner ruling.

**Why it matters.** The 36h efficiency scout (`TILLR-121`) measured 41.6M tokens ($2.03) spent re-triaging `external-fix`-settled alerts after new-instance reopens, because each reopen resets `triage_state` to `untriaged` and sends the episode back to `SeatTriage` even though the fix lives outside the local store.

**The shape.** Three mutually exclusive policy choices are presented in [`OQ-TWEFR1`](#OQ-TWEFR1): keep single-instance reopen unchanged ([§2.1](#21-option-a-keep-standing-rulings-unchanged)), add a bounded `--until` window to `--outcome external-fix` ([§2.2](#22-option-b-add-a-bounded---until-window-on-external-fix)), or keep watch reopening intact while suppressing only autonomous LLM triage re-dispatch ([§2.3](#23-option-c-keep-watch-reopening-intact-suppress-only-autonomous-llm-triage-re-dispatch)).

**Cost.** Option A leaves the re-triage churn to rule fingerprints and sibling debouncing; Option B narrows [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) to allow bounded suppression without a local open item; Option C adds a prior-external-fix check on triage eligibility and routes recurrences directly to `operator-session`.

**Start at** [§3](#3-open-questions) for [`OQ-TWEFR1`](#OQ-TWEFR1), and [§2](#2-the-three-options-and-their-trade-offs) for the behavior and invariants of each option.

**Needs your ruling:** [`OQ-TWEFR1`](#OQ-TWEFR1).

**Reads with:** [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) (standing owner rulings [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and designer decisions [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5), [`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14), [`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)), [`../../reference/tillr-alert-triage-seat.md`](../../reference/tillr-alert-triage-seat.md) (autonomous `SeatTriage` eligibility and [`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7)), [`../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md`](../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) (item-linked quiet periods for local `fix-fault`/`fix-rule` items), and [`./settled-fingerprint-reopen.md`](./settled-fingerprint-reopen.md) (fingerprinted `settle` reopen).

---

## 1. Current behavior and the ruling collision

### 1.1 Verified code behavior at `18bb7d0f38ee`

Four code paths govern what happens after `tillr watch settle <alert-id> --outcome external-fix`:

1. **External-fix settlement carries no local item (`tools/tillr/watch/lifecycle.go`).** `OutcomeExternalFix` (`"external-fix"`) populates `settled_repo`, `settled_commit`, `settled_ref`, and `settled_reason` (`externalSettleColumnNames`) on `alert_episodes`, leaves `tracking_item_id` empty, and writes no row to `alert_item_links` ([`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14)).
2. **New-instance reopen checks (`tools/tillr/watch/eval.go`, `tools/tillr/watch/source.go`).** In `(episode).reopenCause`, a settled episode whose rule declares `when.fingerprint` stays settled while matching observations carry the same concrete scalar `settled_fingerprint` ([`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)); any changed fingerprint, or any matching event past `settled_seq` on a rule without `when.fingerprint`, returns `"new-instance"`. In `reconcile` (`eval.go`) and `reconcileRule` (`source.go`), item-linked quiet suppression (`qDec.QuietActive`) applies only when `tracking_item_id` names an open local `fix-fault` or `fix-rule` item, so an `external-fix` episode always falls through to `changes.reopen`.
3. **Reopening clears `settled_*` and resets triage state (`tools/tillr/watch/eval.go`, `tools/tillr/watch/lifecycle.go`).** `changes.reopen` resets `settlement_state` to `'uninvestigated'`, clears `outcome` and the `settled_*` watermarks, calls `appendExternalSettleResetSets` to null `settled_repo`, `settled_commit`, `settled_ref`, and `settled_reason`, and calls `appendTriageResetSets` to reset `triage_state` to `'untriaged'`.
4. **Autonomous triage immediately re-dispatches (`tools/tillr/watch/triage.go`, `tools/tillr-drain/drain/alert_triage.go`).** `ReadEligibleTriageEpisodes` selects every `open` episode with `active_triage_run_id IS NULL` and `triage_state = 'untriaged'` whose rule routes to `triage`. `dispatchAlertTriage` then launches a new `SeatTriage` run — even though `SeatTriage` cannot settle `external-fix` directly ([§1.5](../../reference/tillr-watch-alert-workflow.md#15-alignment-with-the-alert-triage-seat)) and can only re-investigate and escalate again.

### 1.2 Standing rulings that block a unilateral build change

Three standing owner rulings in [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) (and [`R-AT7`](../../reference/tillr-alert-triage-seat.md#R-AT7)) forbid muting later instances on `external-fix` without an owner ruling:

- **[`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) (owner, 2026-11-23):** Acknowledging an alert covers one instance only and never ignores later instances. Designer decision [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5) applies the same single-instance bound to `settle` so settlement never becomes an unbounded mute.
- **[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (owner, 2026-11-23):** Continuing suppression is parameterized by what is ignored, linked to an open queue item, and lifted automatically once that item is in. An `external-fix` settlement has no local open queue item by definition ([`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14)).
- **[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) (owner, 2026-11-23):** Every silence carries `--until` or `--until-change` in addition to its open item; whichever comes first lifts it.

Because suppressing `external-fix` reopens in the watch evaluator would create cross-instance suppression without an open local queue item, a build or design seat cannot enact that change unilaterally.

---

## 2. The three options and their trade-offs

### 2.1 Option A: Keep standing rulings unchanged

- **Behavior:** No change to `tools/tillr/watch` or `dispatchAlertTriage`. `external-fix` continues to settle one observed instance; a new matching instance reopens the episode, clears `settled_*`, and makes it eligible for `SeatTriage`.
- **Consequences:** Preserves all standing rulings with zero schema or CLI additions. Rules that want one notice per underlying instance must declare `when.fingerprint` ([`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)); un-fingerprinted rules settled as `external-fix` continue to re-dispatch `SeatTriage` whenever a new event arrives until the upstream fix is rolled into the local environment (mitigated only by sibling triage debounce/turn-cap work).

### 2.2 Option B: Add a bounded `--until` window on `external-fix`

- **Behavior:** Narrow [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) and [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) strictly for `--outcome external-fix` so `tillr watch settle --outcome external-fix` accepts an optional `--until <dur|time>` (always explicit and bounded; never an unbounded mute, and rejected on `fix-rule`/`fix-fault`/`no-change`). While `now < settled_until_ms`, `(episode).reopenCause` treats later matching observations on that episode as covered (refreshing `last_observed_seq`, `observation_count`, and `bundle_json` quietly). Once `now >= settled_until_ms`, the next matching observation reopens the episode (`cause = "external-fix-expired"` or `"new-instance"`), clears `settled_*` (including `settled_until_ms`), and wakes the receiver normally.
- **Consequences:** Stops both autonomous `SeatTriage` re-dispatch and `operator-session` wake noise during the window while an upstream fix is rolling out, while remaining strictly time-bounded. Requires a schema column on `alert_episodes` (and `memEpisode` in `tools/tillr/watch/source.go`), CLI flag validation in `tools/tillr-watch`, and an explicit owner narrowing of [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (permitting time-bounded suppression without a local open queue item).

### 2.3 Option C: Keep watch reopening intact; suppress only autonomous LLM triage re-dispatch

- **Behavior:** Leave [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and the watch evaluator's reopen rules completely unchanged. When a new matching instance arrives on an `external-fix`-settled episode, `alert_episodes` still reopens as `open` / `uninvestigated` and surfaces in `tillr watch status`, `tillr watch wait`, `unsettled-watch-alerts`, and the Observatory. However, `dispatchAlertTriage` (or `ReadEligibleTriageEpisodes` plus a durable prior-settlement marker or `watch.alert.settled` event lookup) does **not** re-dispatch an autonomous `SeatTriage` LLM run for an episode whose immediately preceding settlement was `external-fix`; instead, it escalates/hands the reopened episode directly to `operator-session` carrying the prior `external-fix` target (`repo@commit` or `ref`) and reason as context.
- **Consequences:** Eliminates the autonomous LLM token burn (`SeatTriage` cannot land an upstream fix or issue `external-fix` anyway) with zero relaxation of [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5), or [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) — no alert is silently hidden. Trade-off: `operator-session` still sees the reopened alert until the upstream fix is rolled out (or a rule declares `when.fingerprint`), and the implementation must record or read the prior `external-fix` settlement across `reopen` (which currently nulls `settled_*` in `appendExternalSettleResetSets`).

---

## 3. Open Questions

1. 💬 **OQ-TWEFR1: How should `tillr-watch` and autonomous triage handle new-instance reopens on an episode settled with `--outcome external-fix`?**

   <!-- vantage: question id=OQ-TWEFR1 leaning="Option C — keep watch reopening intact under R-AW4/R-AW5/OQ-AW1 and suppress only autonomous LLM triage re-dispatch, routing recurrences with prior external-fix context directly to operator-session." -->

   When an alert is settled with `--outcome external-fix`, no local queue item exists, so any new matching event reopens the episode, clears `settled_*`, and re-dispatches `SeatTriage` (burning 41.6M tokens / $2.03 in the 36h scout). Choose one policy:
   - **Option A:** Keep [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) unchanged (no suppression; rely on `when.fingerprint` or sibling debounce).
   - **Option B:** Narrow [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) to allow an explicit bounded `--until <dur|time>` window on `--outcome external-fix`.
   - **Option C:** Keep watch reopening intact under [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), and suppress only autonomous LLM triage re-dispatch (handing recurrences to `operator-session` with the prior `external-fix` reference).

   _Leaning:_ Option C — keep watch reopening intact under [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) and suppress only autonomous LLM triage re-dispatch, routing recurrences with prior external-fix context directly to operator-session.

   **Answer:**
   > _(empty — fill in when decided)_

---

## Decision Ledger

No decision is settled yet; this section will record the settled ruling once [`OQ-TWEFR1`](#OQ-TWEFR1) is answered.
