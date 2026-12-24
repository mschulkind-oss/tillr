---
title: "Exclude run-report headers from infrastructure failure words and fall back to raw logs"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - tillr-drain
  - infrastructure-repeat
  - design
summary: "Strip extracted # run report metadata headers before scanning infrastructureWords in tools/tillr-drain/drain/infrastructure_hold.go, and fall back to the pinned raw log artifact via rawLogTail when the report body is empty, so synthetic lines such as result: missing never masquerade as failure words or falsely collide in recordInfrastructureFailure."
vantage:
  status-chip: true
---

# Exclude run-report headers from infrastructure failure words and fall back to raw logs

**Status:** 2026-12-24. Decided; not built. [`D-IWR1`](#D-IWR1) through [`D-IWR3`](#D-IWR3) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made while answering a conflict on a drain-filed `infrastructure-repeat` request, and the owner may overturn any of them. No new owner ruling is needed.

> **In short.** When an adapter exits non-zero without structured provider/adapter error fields or harness `StderrTail`, `extract.Render` writes an empty-body `# run report` ending in `result: missing` followed by `---`. `infrastructureWords` skips `---` and returns the synthetic header line `result: missing`, never inspecting the pinned raw `log` artifact. Strip the `# run report` header before reading body lines, fall back to `rawLogTail(rec.ArtifactRefs)` when the body is empty, and preserve `D-JL24` same-backend repeat holds.

**Needs your ruling:** None. Standing rulings ([`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) same-backend retention and [Operating rulings 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) internal routine-hold settlement) already decide the policy; the evidence-extraction rules below are standard engineering.

---

## 1. Diagnosis

Checked on `58c698e488cb` on 2026-12-24:

1. **Report headers end with `result: missing` right above `---`.** `Render` in [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go) renders `# run report\n\n`, the `headerKeys` lines (ending with `complete` and `result`, using `"missing"` when no footer was found and `in.Ended` is empty), then `\n---\n` and `in.Text`. When a run exits 1 before producing any assistant text, `in.Text` is empty and the last alphanumeric line of `report.md` is `result: missing`.
2. **`infrastructureWords` walks back into the report header.** `holdFailedWorkflowNode` in [`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go) passes `log := logTail(rec.ArtifactRefs)` (`policy.LogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go), which prefers the first `Kind == "report"` artifact) to `recordInfrastructureFailure` in [`tools/tillr-drain/drain/infrastructure_hold.go`](../../tools/tillr-drain/drain/infrastructure_hold.go). `infrastructureWords(rec, log)` checks `rec.AdapterFault`, `rec.ProviderError`, `piTransportError(rec)` (`desk.PiTransportError` in [`tools/tillr-drain/internal/desk/design_transport_error.go`](../../tools/tillr-drain/internal/desk/design_transport_error.go)), and `stderrSummary(rec.StderrTail)`, then scans `log` backwards for the last line carrying a Unicode letter or digit (added in `617ca09461b4` so `---` would not match). On an empty-body `report.md`, skipping `---` lands on `result: missing`.
3. **Adapter stdout and stderr written to the raw `log` artifact are skipped.** `StderrTail` (`tools/tillr-run/run/exec.go`, `readStderrTail`) reads `stream.err` beside the brief on non-zero exit, whereas adapter stdout and stderr go to `logFile` (the pinned `Kind == "log"` artifact). `desk.ParsePiTransportError` inspects that `log` artifact only for JSONL `agent_end` (`stopReason == "error"`) or failed `auto_retry_end` events. Non-JSON adapter or harness diagnostic lines written to `logFile` are skipped as `unparseable` by `extract.Records` (`tools/tillr-run/extract/report.go`) before `extract.Render` formats `in.Text`, and are never read by `infrastructureWords`, even though `rawLogTail` in [`tools/tillr-drain/drain/policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go) already bridges `policy.RawLogTail` (`tools/tillr-drain/internal/policy/failover.go`).
4. **False collisions in `recordInfrastructureFailure`.** Because `recordInfrastructureFailure` compares `prior.Backend == failure.Backend`, `prior.Cause == failure.Cause`, and `prior.Words == failure.Words`, two empty-body exit-1 runs on the same backend and execution slot collapse onto `"result: missing"` even when their raw `log` artifacts carry distinct error lines, and the raised `ReasonInfrastructureRepeat` detail and auto-filed defect hide the real diagnostic text behind `result: missing`.
5. **Automatic clearing is already wired.** Under [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), infrastructure endings stay on their recorded backend with no automatic failover. Under [Operating rulings 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), `appendItemFaultTx` and `fileRoutineHoldDefectTx` in [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go) attach a deduplicated repair request (`ClearKind = "item"`, `ClearItem = <id>`) when `isRoutineDefectEscalatable` holds for `ReasonInfrastructureRepeat`, and `clearLandedItemFaults` (`itemfaultclear.Sweep` in [`tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go`](../../tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go)) clears the hold automatically once the repair item lands and any pending drain binary roll contains it.

---

## 2. The contract

### 2.1 Strip `# run report` metadata headers before scanning body lines (`D-IWR1`)

In `infrastructureWords(rec run.Record, log string) string` ([`tools/tillr-drain/drain/infrastructure_hold.go`](../../tools/tillr-drain/drain/infrastructure_hold.go)), after checking `rec.AdapterFault`, `rec.ProviderError`, `piTransportError(rec)`, and `stderrSummary(rec.StderrTail)`:

- **Header detection.** When trimmed `log` begins with `# run report` (the fixed title written by `extract.Render`), isolate the body after the first header separator (`\n---\n`, or a trailing `\n---` at EOF) and scan only that body backwards for the last line containing a Unicode letter or digit.
- **No synthetic metadata fallback.** Lines above the separator (`backend:`, `complete:`, `result: missing`, etc.) are never returned as failure words.
- **Plain logs unchanged.** Inputs that do not begin with `# run report` keep the existing backwards scan skipping punctuation-only lines (`TestInfrastructureWordsSkipsPunctuationOnlyLines`).

### 2.2 Fall back to pinned raw `log` tail when the report body is empty (`D-IWR2`)

When the structured fields (`AdapterFault`, `ProviderError`, `piTransportError`, `StderrTail`) and the report body after `---` all yield no word-bearing line:

- **Read the pinned raw log.** Call `rawLogTail(rec.ArtifactRefs)` ([`tools/tillr-drain/drain/policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go) -> `policy.RawLogTail`), which reads up to 64 KiB from the first `Kind == "log"` `run.ArtifactRef`.
- **Prefer non-JSON diagnostic lines.** Scan lines of the raw log tail backwards, skipping blank and punctuation-only lines. Prefer the last word-bearing line that is not a JSON object (does not start with `{`), bounded to the same `500`-byte cap used by `stderrSummary`, so plain adapter/harness error lines written to `logFile` surface ahead of routine JSONL stream events. If every word-bearing line in the raw log tail is JSON and `piTransportError` found no error event, return `""` rather than a routine JSON event line.

### 2.3 Preserve `D-JL24` repeat holds and existing automatic clearing (`D-IWR3`)

- **Truly silent repeats still hold.** `recordInfrastructureFailure` continues to compare `Backend`, `Cause`, and normalized `Words` across distinct runs of the same item and execution slot. When two consecutive exit-1 runs on the same backend both produce empty `Words` (`""`), they still hold on `ReasonInfrastructureRepeat` so a silently crashing harness cannot loop indefinitely.
- **No backend failover and no `itemfaultclear` change.** Same-backend retention ([`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)) and blocker-driven automatic clearing (`clearLandedItemFaults` / `itemfaultclear.Sweep`) remain unchanged.

---

## 3. Build scope and verification

- **Target files (`write_paths`):**
  - [`tools/tillr-drain/drain/infrastructure_hold.go`](../../tools/tillr-drain/drain/infrastructure_hold.go)
  - [`tools/tillr-drain/drain/infrastructure_words_test.go`](../../tools/tillr-drain/drain/infrastructure_words_test.go)
  - [`tools/tillr-drain/drain/infrastructure_hold_test.go`](../../tools/tillr-drain/drain/infrastructure_hold_test.go)
- **Required unit tests:**
  1. An extracted `# run report` whose body after `\n---\n` is empty (ending with `result: missing\n\n---\n`) returns `""` from `infrastructureWords` instead of `"result: missing"`.
  2. A `# run report` carrying body text after `\n---\n` still returns the last word-bearing line of its body.
  3. An empty-body `# run report` paired with a `Kind == "log"` artifact containing a non-JSON adapter/harness error line returns that diagnostic line from `infrastructureWords`, while a `Kind == "log"` artifact containing only routine JSONL events returns `""`.
  4. In `recordInfrastructureFailure`, two exit-1 runs on the same backend/slot with empty `report.md` bodies and distinct raw-log diagnostic lines do not trigger `ReasonInfrastructureRepeat`, whereas two runs with identical raw-log diagnostic lines (or both truly empty) do hold on `ReasonInfrastructureRepeat`.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-IWR1"></a>`D-IWR1` | **Designer's decision (the owner may overturn it):** When `log` passed to `infrastructureWords` starts with `# run report`, inspect only the report body after the first `\n---\n` (or trailing `\n---`) separator; never return synthetic report header lines such as `result: missing`. | 2026-12-24, designer | Report metadata rendered by `extract.Render` is not harness error text and caused unrelated empty-body failures to match as identical endings. |
| <a id="D-IWR2"></a>`D-IWR2` | **Designer's decision (the owner may overturn it):** When structured error fields, `StderrTail`, and the report body yield no word-bearing line, fall back to `rawLogTail(rec.ArtifactRefs)` and return the last bounded non-JSON word-bearing line (or `""` if only routine JSONL events exist). | 2026-12-24, designer | Adapter stdout/stderr lands in the pinned `Kind == "log"` artifact (`logFile`), not `stream.err`, and `rawLogTail` already exists in package `drain`. |
| <a id="D-IWR3"></a>`D-IWR3` | **Designer's decision (the owner may overturn it):** Keep `D-JL24` same-backend retention, keep `recordInfrastructureFailure` holding on genuinely identical repeats (including two truly silent empty-word runs), and leave `itemfaultclear.Sweep` unchanged. | 2026-12-24, designer | Prevents infinite restart loops on silent exit-1 crashes while keeping settled no-fallback and blocker-clearing contracts intact. |
