---
title: "Record one run's spend or usage extraction failure on that run, and raise side-duty-failed only on a streak"
status: accepted
stage: DECIDED
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - tillr-run
  - alarms
  - side-duty
  - design
summary: "For the spend-extract and usage-extract side duties only, a single run's extraction failure becomes a per-run defect event on that run. The standing side-duty-failed alarm is raised only after two consecutive failing runs, or at once when the spend extractor cannot be run at all, and its detail names the failure count, the failing run IDs, the latest error, and the last success time."
vantage:
  status-chip: true
---

# Record one run's spend or usage extraction failure on that run, and raise `side-duty-failed` only on a streak

**Status:** 2026-12-20. Decided; not built. The change in behavior is the owner's, from an owner-filed request dated 2026-12-19 (quoted verbatim in [Section 1](#1-the-request-and-what-it-changes)). The mechanism, threshold, event names, and field names in [`D-SDS1`](#D-SDS1) through [`D-SDS5`](#D-SDS5) are designer's decisions carrying out that request, and the owner may overturn any of them.

> **In short.** Today a run whose spend or usage cannot be read raises a standing `side-duty-failed` alarm, and the next run that reads cleanly clears it, even if that run has nothing to do with the first failure. After this change, a one-off failure is recorded on the run that had it and stays there. The standing alarm is raised only when two runs in a row fail the same duty, or when the spend extractor cannot be run at all, and it says how many runs failed, which ones, why, and when the duty last worked.

**Why it matters.** An alarm that clears itself on the next success teaches the operator to wait instead of look, and when it clears, the failed run's missing spend or usage is no longer shown as an open fault: only a `run.usage` note on the run records a spend failure, and nothing on the run records a usage failure.

**Needs your ruling:** None. The owner-filed request sets the behavior. The threshold is the request's own example (`>= 2`), and the remaining choices follow the repository's standing rulings (no silent fallback, convention over configuration, and [the open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)).

---

## 1. The request and what it changes

The owner's words, filed 2026-12-19: "Record single-run side-duty extraction failures as per-run defects/events on that run (rather than immediately raising a persistent subsystem alarm that gets silently wiped by a different run)" and "Raise the persistent `side-duty-failed` subsystem alarm only when the side duty fails consecutively (e.g., >= 2 consecutive failures or broken extractor exit), and include in the alarm detail: consecutive failure count, failing run IDs, error reason, and last-success timestamp".

This narrows [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) (Option A, a designer's decision) for two of its duties (`spend-extract` and `usage-extract`), and lifts, for those two duties only, the rejection of "a count of failures before failing" in [`D-FB3`](./tillr-fallback-inventory.md#D-FB3) (also a designer's decision). Both rows note that the owner may overturn them; this owner-filed request does so for these two duties. Every other side duty keeps Option A unchanged.

What the tree does on `d0c9fec90db0` (checked 2026-12-20):

1. **Both duties are judged once per run.** `recordRunSideDuties` in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) runs after `writeTerminal` in `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)). For a run that is not on the `command` backend and did not fail to start (`StateFailedToStart`), it marks `spend-extract` failed when `readSpend` returned a non-empty note or nil usage. For a run not on the `command` backend that has a non-empty report (`len(reportBody) > 0`), it marks `usage-extract` failed when `inspectReportSideDuties` finds `tokens` or `cost usd` reading `unknown` (with `cost usd` exempt for `agy`).
2. **One failure raises, one success clears.** `appendRunSideDuty` appends `run.side-duty-failed` on a failure: object type `duty`, object ID the duty name, payload `duty` and `detail` (suppressing a duplicate append only when an active failure already has the exact same `detail`). On a success while a failure is active it appends `run.side-duty-cleared`: object type `duty`, object ID the duty name, and an empty JSON object (`{}`) as its payload. Neither event names the run.
3. **The alarm reads the latest of the two.** `sideDutyAlarms` in [`tools/tillr-drain/alarms/side_duty.go`](../../tools/tillr-drain/alarms/side_duty.go) shows each duty whose latest failed event (`drain.side-duty-failed` or `run.side-duty-failed`) is newer than its latest cleared event (`drain.side-duty-cleared` or `run.side-duty-cleared`), with `Clears` set to `"the <duty> side duty next succeeds"`.
4. **Spend already leaves a per-run note.** `writeTerminal` appends a `run.usage` event on the run (object type `run`, object ID `payload.RunID`, payload `run_id`, `backend`, `error`) whenever `readSpend` returned a note. `usage-extract` has no per-run record.

---

## 2. The per-run defect record (`D-SDS1`)

When a run fails `spend-extract` or `usage-extract`, `recordRunSideDuties` appends one `run.side-duty-defect` event for each failed duty:

- **Object.** Object type `run`, object ID the run's ID (`payload.RunID`). `Exec` passes `payload.RunID` into `recordRunSideDuties`, which does not receive it today.
- **Payload.** `run_id`, `duty`, `detail` (the same reason text written today), and `backend`.
- **Kept.** A later success does not clear or supersede it. It is the durable record that this run's spend or usage is missing and why.

The existing `run.usage` event is unchanged: it states the run's spend is unknown, while `run.side-duty-defect` states which side duty failed and is the event the streak counts. Both new event kinds (`run.side-duty-defect` and `run.side-duty-succeeded`) are registered beside `run.side-duty-failed` (`SideDutyFailedKind`) in [`tools/tillr-run/run/schema.go`](../../tools/tillr-run/run/schema.go).

A single failing run no longer appends `run.side-duty-failed` for these two duties, with one exception: when the spend extractor cannot be run at all, the first failing run appends both its `run.side-duty-defect` event and the standing `run.side-duty-failed` alarm ([Section 3.2](#32-raising), case 2).

---

## 3. The streak and when the standing alarm is raised (`D-SDS2`, `D-SDS3`)

### 3.1 Counting

For each of the two duties, every run judged under [Section 1](#1-the-request-and-what-it-changes) item 1 is either a failure or a success, using the exact same recording predicates `recordRunSideDuties` uses today; this design does not change which runs are judged. Runs that are not judged neither break nor extend a streak:

- **`spend-extract`** judges runs that are not on the `command` backend and did not fail to start (`StateFailedToStart`).
- **`usage-extract`** judges runs that are not on the `command` backend and have a non-empty report (`len(reportBody) > 0`). It does not check the run's state, so a run that failed to start but left a report is judged, as it is today.

- **A success** appends `run.side-duty-succeeded` (object type `duty`, object ID the duty name, payload `run_id`) for every judged successful run. This event gives the last success time and closes any open streak.
- **The streak** is the `run.side-duty-defect` events for the duty (`json_extract(payload, '$.duty') = <duty>`) whose `seq` is greater than the duty's latest `run.side-duty-succeeded` event (`object_type = 'duty'`, `object_id = <duty>`). "Consecutive" means consecutive in the store's event order, which is the order `recordRunSideDuties` commits in.
- **One writer.** Reading the streak and appending the defect, success, failed, or cleared events all happen inside the same `WriteTx` that already holds `recordRunSideDuties`'s writes, so two runs finishing at once cannot both count the same streak length.

**Rejected:** writing a success event only when it closes a streak. It is smaller, but the "last success" it gives would be the first success after the previous streak, not the most recent one. **Rejected:** deriving the last success from `run.finish` events. A finished run says nothing about whether its spend or usage report was complete.

### 3.2 Raising

`recordRunSideDuties` appends `run.side-duty-failed` for the duty when either of these holds:

1. **Streak of two.** The streak, counting this run's defect, has at least 2 failures. The threshold is a constant in code, `2`, matching the request's own example. It is not a setting: no case in the request or the tree needs a different number.
2. **The spend extractor cannot be run.** `readSpend` returns before running any extractor because `backendsDir` is empty, `extractorFor` returns empty because the adapter names no directory, or `os.Stat` shows no extractor file (or a directory) at that path; or `exec.CommandContext` fails to start the extractor program at all (for example, non-executable file or missing interpreter, distinct from an `*exec.ExitError` or context cancellation after the process started). A later run cannot repair any of these, so the first such failure raises `run.side-duty-failed` immediately (in addition to recording its `run.side-duty-defect`, with `consecutive: 1` on that first failing run and `broken_extractor: true`). `readSpend` reports this case with a typed result next to its note, which `recordRunSideDuties` reads; it is never recognized by matching the note's text. Every other `spend-extract` failure is a single-run defect that counts toward the streak. A failure remains what [Section 1](#1-the-request-and-what-it-changes) item 1 already calls one: `readSpend` returned a non-empty note or nil usage, for example because the extractor wrote no report or its report carries no spend. The extractor's nonzero exit status alone is not a failure: as `readSpend` documents, exit 4 means an incomplete report, and when that report still parses to non-nil `Usage` with an empty note, `recordRunSideDuties` treats the run as a success, today and after this change. A nonzero exit that does produce a `spend-extract` failure (non-empty note or nil usage) is an ordinary per-run defect that counts toward the streak. `usage-extract` has no broken-extractor case: its input is a report body that was already read.

While a streak continues, each further failing run appends a new `run.side-duty-failed` with the updated `consecutive`, `run_ids`, `detail`, and `last_success_at` fields even when the raw `detail` string equals the previous failure's (unlike the `activeDetail == detail` suppression that other single-duty alarms keep in `appendRunSideDuty`).

### 3.3 What the alarm says

The `run.side-duty-failed` payload for `spend-extract` and `usage-extract` carries, besides `duty` and `detail`:

- `consecutive`: the streak length (`int`);
- `run_ids`: the failing run IDs of the streak, the first failing run first. When the streak is longer than 10, the list keeps the first failing run and the 9 most recent; `consecutive` still gives the full count, and every run keeps its own `run.side-duty-defect` event;
- `last_success_at`: the RFC 3339 timestamp of the latest `run.side-duty-succeeded` for the duty, or omitted when none was ever recorded;
- `broken_extractor`: `true` (omitted when `false`) when [Section 3.2](#32-raising) case 2 raised the alarm.

`sideDutyAlarms` in [`tools/tillr-drain/alarms/side_duty.go`](../../tools/tillr-drain/alarms/side_duty.go) reads these fields when present (`consecutive > 0`) and builds the alarm's `Cause` from them using `easternTime` (from [`tools/tillr-drain/alarms/alarms.go`](../../tools/tillr-drain/alarms/alarms.go)) for `last_success_at`, for example: `"spend-extract failed on 3 consecutive runs (run-a, run-b, run-c): the extractor wrote no report …; last succeeded 2026-12-20 21:14:00 EST"` (and for a first-run broken extractor, `"spend-extract extractor cannot run (1 failing run: run-a): …; last succeeded …"`). When `last_success_at` is absent it says `"no success recorded"` rather than omitting the clause. Legacy or other-duty `run.side-duty-failed` events with `consecutive == 0` keep rendering `detail` directly. For `spend-extract` and `usage-extract`, `Clears` reads `"a later run's <duty> succeeds; the failing runs keep their defect records"`, and `Command` names the per-run `run.side-duty-defect` events to inspect. Every other side duty keeps its existing `Clears` and `Command` text.

**Rejected:** a separate alarm kind for a streak. The request names the existing `side-duty-failed` alarm, and its readers stay unchanged.

---

## 4. Clearing and existing alarms (`D-SDS4`)

A judged success clears an active standing alarm through the existing `run.side-duty-cleared` event, appended only when the alarm is active, as today. The success ends an outage; it does not touch any run's `run.side-duty-defect` events, so the earlier run's missing usage/spend defect remains recorded.

An alarm for either duty that is already active in a store when this ships (carrying the older `duty`/`detail`-only payload) stays active until the next clean judged run clears it. No migration is needed.

---

## 5. Scope and verification (`D-SDS5`)

**In scope:** `spend-extract` and `usage-extract` only, the two duties the request names. The other side duties of [`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2) (`stream-parse`, `shell-trace`, `run-evidence`, `harness-record`, `compile-cache`, `gate-spans`, `watchdog-output`, `roll-failure-record`, and the rest) keep raising on one failure.

**Tests**, in the two files that hold these paths today (plus updating any callers in `tools/tillr-run/run/` for the `recordRunSideDuties` / `readSpend` signature change, and running `just pack-sync`):

- [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go):
  - one failing run appends `run.side-duty-defect` naming the run and duty, and no `run.side-duty-failed`, for each of `spend-extract` and `usage-extract`;
  - two failing runs in a row append `run.side-duty-failed` with `consecutive: 2`, both run IDs, and `last_success_at` (and a third failing run with the same `detail` updates the alarm to `consecutive: 3` with all three run IDs);
  - a clean run between two failures records `run.side-duty-succeeded` and resets the count, and a later success clears an active alarm while leaving the earlier `run.side-duty-defect` events in place;
  - a spend extractor that cannot run (such as a missing extractor file) raises `run.side-duty-failed` on the first failing run with `broken_extractor: true` and `consecutive: 1` while still recording `run.side-duty-defect`; a nonzero exit (exit 4) that still parses to non-nil `Usage` with an empty note stays a success.
- [`tools/tillr-drain/alarms/side_duty_test.go`](../../tools/tillr-drain/alarms/side_duty_test.go): `sideDutyAlarms` renders consecutive count, failing run IDs, error reason, and last-success timestamp; says `"no success recorded"` when `last_success_at` is absent; handles broken-extractor single-run alarms and legacy `duty`/`detail`-only events; and emits the new `Clears` and `Command` text for `spend-extract` and `usage-extract` while keeping the existing text for every other duty.

**Out of scope:** how a run view or report displays `run.side-duty-defect` events. The request asks for the per-run recording and subsystem alarm semantics, not a new UI surface.

---

## 6. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-SDS1"></a>`D-SDS1` | **Designer's decision, carrying out an owner-filed request (2026-12-19); the owner may overturn it.** A failed `spend-extract` or `usage-extract` appends `run.side-duty-defect` on the run (`object_type = "run"`, `object_id = <run_id>`, payload `run_id`, `duty`, `detail`, `backend`), kept after later successes; one failure alone no longer appends `run.side-duty-failed`, except when the spend extractor cannot be run at all, which also raises `run.side-duty-failed` on the first failing run ([`D-SDS3`](#D-SDS3)). | 2026-12-20, designer | The request's first change: a one-off failure belongs to the run, not to an alarm a later run wipes. |
| <a id="D-SDS2"></a>`D-SDS2` | **Designer's decision, carrying out an owner-filed request (2026-12-19); the owner may overturn it.** Every judged success (under the existing `recordRunSideDuties` predicates for each duty) appends `run.side-duty-succeeded` (`object_type = "duty"`, `object_id = <duty>`, payload `run_id`); the streak is the duty's `run.side-duty-defect` events newer than its latest `run.side-duty-succeeded`, counted inside the existing `WriteTx`. **Rejected:** success events only when closing a streak; last success from `run.finish`. | 2026-12-20, designer | Gives an exact last-success timestamp and an atomic streak count without changing which runs are judged. |
| <a id="D-SDS3"></a>`D-SDS3` | **Designer's decision, carrying out an owner-filed request (2026-12-19); the owner may overturn it.** Raise `run.side-duty-failed` at a streak of 2 (a constant matching the request's example), or immediately on the first failing run when the spend extractor cannot be run at all (`backendsDir` empty, adapter with no directory, missing/directory extractor file, or exec start failure — reported by `readSpend` as a typed result, never parsed from note text); carry `consecutive`, `run_ids` (at most 10: first failing run plus 9 most recent), `last_success_at`, and `broken_extractor`; append an updated event on every continuing streak failure even if `detail` is unchanged. **Rejected:** a setting for the threshold; a new alarm kind. | 2026-12-20, designer | The request's second change, reconciling "broken extractor exit" with `readSpend`'s contract that exit 4 with parsed usage is a success. |
| <a id="D-SDS4"></a>`D-SDS4` | **Designer's decision, carrying out an owner-filed request (2026-12-19); the owner may overturn it.** A judged success clears an active standing alarm through the existing `run.side-duty-cleared` event and leaves `run.side-duty-defect` events intact; alarms already active at ship time clear on the next clean run. | 2026-12-20, designer | Ends the outage alarm on recovery without erasing earlier runs' defect records. |
| <a id="D-SDS5"></a>`D-SDS5` | **Designer's decision, carrying out an owner-filed request (2026-12-19); the owner may overturn it.** Scope is `spend-extract` and `usage-extract` only; tests live in `tools/tillr-run/run/side_duty_test.go` and `tools/tillr-drain/alarms/side_duty_test.go` (plus `just pack-sync`). | 2026-12-20, designer | Matches the two duties and alarm test file named in the request and bounds "related tests" to the recording-side test file. |
