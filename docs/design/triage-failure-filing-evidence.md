---
title: "A fix item for a failed triage run that no seat can build"
status: draft
stage: DESIGN
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - tillr-drain
  - watch
  - triage
  - design
summary: "When a triage run fails with an error, a timeout or a non-zero exit, the drain files a fix-fault request for the build seat. Pre-existing items filed before triageFailureDetail carry only the run ID and exit code, and even with triageFailureDetail an empty StderrTail leaves only 'no stderr recorded' while omitting Backend, Route, the raw stream log tail, and EndingException. The cause sits under .tillr/, which the build seat may not read, and the amendment rules forbid the design seat from amending the request into different work. What the drain should file when stderr is absent or insufficient, and who settles the bare item already filed, is the owner's call, OQ-TFE1 (hosted in escalation-ladder.md)."
next: "Answer OQ-TFE1 in escalation-ladder.md. Until then, the item filed for run triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7 waits on that answer."
depends-on:
  - ./escalation-ladder.md#OQ-TFE1
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/tillr-request-amendment.md
  - landing-principles.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "b041363d8211c63c0846a9a6ba30d8e308f45632e395691e3bc4ab4aebb4345a"
  open-oqs:
    - docs/design/escalation-ladder.md#OQ-TFE1
---

# A fix item for a failed triage run that no seat can build

**Status:** 2026-12-20. Draft (`stage: DESIGN`). Nothing proposed in [`OQ-TFE1`](./escalation-ladder.md#OQ-TFE1) is built; `triageFailureDetail` (`EndCause`, `Signal`, `StderrTail`) is already on trunk. [`D-TFE1`](#D-TFE1) is the designer's decision, and the owner may overturn it. [`OQ-TFE1`](./escalation-ladder.md#OQ-TFE1) (hosted in [Section 5.5 of the escalation ladder](./escalation-ladder.md#55-failed-triage-defect-filings-that-no-seat-can-build)) waits for the owner.

> **In short.** When a triage run fails, the drain files a fix item for the build seat. Trunk's `triageFailureDetail` now appends end cause, signal, and `StderrTail`, but the item already filed for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` predates it and says only `"exited with code 1"`, and any new failure with an empty `StderrTail` still records `"no stderr recorded"` without checking `Backend`, `Route`, the raw stream log tail, or `EndingException`. The full run output sits under `.tillr/`, which the build seat may not read, and the amendment rules forbid the design seat from turning a single-run failure request into different work. Nobody on the drain's own path can move such an item, so the owner must choose what the drain files and who settles the item already filed.

**Why it matters.** The drain filed "Fix alert triage failure for rule drain-operator-hold" for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`. A build run and earlier design runs stopped on it on 2026-12-20, and an escalation to the operator session made no progress either. [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) requires a held state to name a mover that can still act. Every bare or empty-stderr fix item filed this way breaks that principle.

**Needs your ruling:** [`OQ-TFE1`](./escalation-ladder.md#OQ-TFE1) (hosted in [Section 5.5 of the escalation ladder](./escalation-ladder.md#55-failed-triage-defect-filings-that-no-seat-can-build)), what the drain files when stderr is absent or insufficient and who settles the bare item already filed.

**Reads with:** [The escalation ladder](./escalation-ladder.md), [Alert triage seat](../reference/tillr-alert-triage-seat.md) ([Section 5.1](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops), failure backstops), and [Request amendment](../reference/tillr-request-amendment.md) ([principles P1 to P8](../reference/tillr-request-amendment.md#11-standing-principles)).

---

## 1. Diagnosis

Checked on 2026-12-20 by reading the named functions and documents on trunk.

1. **A failed run files a fix item for the build seat.** The "Run failure or missing outcome" bullet in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops) says that run errors, timeouts and non-zero exits also file a deduplicated `fix-fault` item (`dedup_key = "triage-run-failed:<rule_id>"`) carrying the run's end cause, signal, and stderr tail. This is separate from the escalation through `RecordTriageFailure` that [`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15) decides. `fileTriageDefect` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) files the item with `Seat: item.SeatBuild`.
2. **Pre-existing bare filings and empty-stderr filings still lack a cause.** `RecordTriageFailureAndDefect` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) builds `reason` in a five-branch `switch` (run error `h.runErr`, timeout, missing exit code naming `h.rec.State`, non-zero `*h.rec.ExitCode`, and exit `0` with no recorded outcome), and when `h.runErr != nil || in.TimedOut || (h.rec.ExitCode != nil && *h.rec.ExitCode != 0)` appends `triageFailureDetail(h.rec)` (`EndCause`, `Signal`, and `StderrTail`, defaulting to `"none recorded"` / `"no stderr recorded"`). A separate guard files the item when `in.HasRunErr || in.NonZeroExit || in.TimedOut` with words `Triage run %s for alert %s (%s) failed: %s`. That leaves two unbuildable cases:
   - The item already filed for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` was filed before `triageFailureDetail` landed; its immutable saved words (`P1`) name only the run and `"exited with code 1"`.
   - Even with `triageFailureDetail`, a run that fails without writing to stderr files `"no stderr recorded"` and still dispatches `Seat: item.SeatBuild`.
3. **The run record holds additional diagnostic fields that `triageFailureDetail` does not carry.** `run.Record` in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go) also carries `Backend`, `Route`, `ArtifactRefs`, and `EndingException` alongside `EndCause`, `Signal`, and `StderrTail` (bounded to `StderrTailBytes = 4096` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)). `replaceFailedDesigner` in [`tools/tillr-drain/drain/designer.go`](../../tools/tillr-drain/drain/designer.go) already falls back from `StderrTail` to `rawLogTail(rec.ArtifactRefs)` (`policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)) and then `EndingException`.
4. **The build seat may not read the run's output.** [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) lists `.tillr` with the reason `"the store and lane state belong to the loop"`.
5. **The design seat may not read the request as other work.** [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles) says: `"An amendment adds no work the words do not ask for."` The saved words name one failed run. They do not ask for any change to how later failures are filed.

Items 1, 2, 4, and 5 collide. A bare or empty-stderr failed-triage filing sends `build` an item whose only path to a cause is denied to that seat, and `P3` stops `design` from turning it into different work. In-place edits by an operator or the whale ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way), under P2) and closing the item both sit outside the design seat.

---

## 2. Routed owner question

The open question is hosted in the already-routed owning escalation design at [`OQ-TFE1`](./escalation-ladder.md#OQ-TFE1) ([Section 5.5 of the escalation ladder](./escalation-ladder.md#55-failed-triage-defect-filings-that-no-seat-can-build)):

- **Option A (recommended — extend `triageFailureDetail` with fallback evidence; `operator-session` settles the pre-existing bare item):** Keep filing a build-seat `fix-fault` item, and extend `triageFailureDetail` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) to include `Backend`, `Route` (when set), and a bounded fallback excerpt choosing the first non-empty value of `StderrTail`, `rawLogTail(rec.ArtifactRefs)` (`policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)), or `EndingException` — the same order `replaceFailedDesigner` in [`tools/tillr-drain/drain/designer.go`](../../tools/tillr-drain/drain/designer.go) already uses — cut to the last `StderrTailBytes` (`4096`) bytes on a UTF-8 rune boundary (since `item.IdeaHash` in [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go) refuses invalid UTF-8), and explicitly stating when all three sources are empty. File that extension as its own request; `operator-session` closes or edits in place ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way)) the item already filed after inspecting the run under `.tillr/`.
- **Option B (stop auto-filing a build item on triage run failure):** Stop filing a `Seat: item.SeatBuild` `fix-fault` item from `RecordTriageFailureAndDefect`; keep only the `RecordTriageFailure` escalation to `operator-session`, which files a fix item once it knows a cause, and close the item already filed. This overturns the filing in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops).
- **Option C (keep `triageFailureDetail` as built; handle bare or empty-stderr items by hand):** Keep `triageFailureDetail` (`EndCause`, `Signal`, `StderrTail`) unchanged; `operator-session` inspects `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` under `.tillr/` to close or edit the already-filed item in place, and handles any future `"no stderr recorded"` filings the same way.

---

## 3. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-TFE1"></a>`D-TFE1` | **Designer's decision, made in answer to a drain-filed request. The owner may overturn it.** The request for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` is not amended into a change to how later failures are filed. **Rejected:** an amendment reading `"fix alert triage failure"` as building the evidence extension in Option A. | 2026-12-20, designer | P3 forbids an amendment from adding work the words do not ask for. A conflict check on 2026-12-20 refused that reading for this reason. |
| [`OQ-TFE1`](./escalation-ladder.md#OQ-TFE1) | **Open (awaiting owner ruling; hosted in [Section 5.5 of the escalation ladder](./escalation-ladder.md#55-failed-triage-defect-filings-that-no-seat-can-build)).** Decide what the drain files when a triage run fails with absent or insufficient stderr (Option A: extend `triageFailureDetail` with fallback evidence; Option B: stop filing a build item; Option C: keep `triageFailureDetail` as built) and who settles the bare item already filed for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`. | 2026-12-20 | Standing rules collide: `alert_triage.go` files a `SeatBuild` item whose failure cause lives under `.tillr/` (denied to `build`) whenever stderr is absent or predates `triageFailureDetail`, while P3 forbids `design` from amending the request into different work. |
