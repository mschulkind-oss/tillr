---
title: "Retain failing subcheck IDs and logs in gate.verdict and drain.gate-verdict"
status: accepted
stage: DECIDED
created: 2026-12-22
tags:
  - tillr
  - tillr-gate
  - tillr-drain
  - tillr-watch
  - verdicts
  - flakes
  - design
summary: "Preserve failing inner subcheck IDs, non-overwritten fail_log_ref files, and bounded fail_log_tail excerpts through RunGate and RunWith into drain.gate-verdict so gate-fail-then-pass triage can name and diagnose a flipping check."
vantage:
  status-chip: true
---

# Retain failing subcheck IDs and logs in `gate.verdict` and `drain.gate-verdict`

**Status:** Settled designer specification against `75be4201d8ad15b8023b057de2dc6ca973b1d7fe` (unbuilt on trunk; answers filed-request conflict on `item-request-5b523ae423`). Every `D-GSR*` row below is a designer decision derived from the filed request and standing gate rulings, open to owner overturn; no owner ruling is altered or invented.

Standing flake policy establishes that a flake is a defect and a later pass never erases an earlier failure ([`docs/reference/gate-check-rules.md`](../reference/gate-check-rules.md#a-red-is-read-once-never-re-run), [`docs/reference/gate.md`](../reference/gate.md#remembered-passes), [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md#33-alerts-link-to-items-and-force-investigation)). Today, when a tree fails the gate and later passes on the same tree (`gate-fail-then-pass`), the store's failing `drain.gate-verdict` event exposes only the synthetic outer wrapper check (`gate:tillr-gate`) and its mutable triage path, leaving triage unable to identify which subcheck flipped or read its failure output.

---

## 1. Diagnosis on `75be4201`

Every ordinary candidate gate dispatched by `tillr-drain` through the built-in adapter (`composeGate` in `tools/tillr-loop/loop/loop.go`) invokes `tillr-gate run` with `--gate tillr-gate --gate-arg change-gate ... --logs <runDir>/logs` and `--gate-arg --logs --gate-arg <runDir>/change-logs`, while `ProcessSteps` (`tools/tillr-drain/drain/steps.go`) supplies `TILLR_FAST_VERDICT_OUT=<runDir>/gate.fast.verdict.json`.

Because `--gate` is set, `runFace` (`tools/tillr-gate/main.go`) dispatches to **`RunGate`** (`tools/tillr-gate/gate.go`), not `RunWith` (`tools/tillr-gate/run.go`). Inside `RunGate` and `runGateProgram`, three gaps hide failing subcheck evidence from the store:

1. **Inner failing subchecks are discarded on exit 1.** `changeGateFace` (`tools/tillr-gate/change_gate.go`) invokes `tillr-gate checks --fast-tree` (`RunWith`), which writes every subcheck's `check_id`, `result`, and `log_ref` to `TILLR_FAST_VERDICT_OUT` (`<runDir>/gate.fast.verdict.json`) before returning exit 1. In `runGateProgram` (`tools/tillr-gate/gate.go`), only the `DetailStalled` branch reads `fastPath` via `readFastVerdict` (`tools/tillr-gate/watchdog.go`) and copies `fast.Checks` into `out.checks`. On `judged.Outcome == checkresult.Fail`, `runGateProgram` leaves `out.checks` empty. In addition, `RunGate` currently unconditionally sets `verdict.Result = ResultStalled` whenever `len(outcome.checks) > 0`.
2. **The store event copies only the outer verdict.** `recordGateJudgment` (`tools/tillr-drain/drain/events.go`) reads `<runDir>/gate.verdict.json` through `storelog.GateJudgmentPayload` (`tools/tillr-drain/internal/storelog/events.go`) and appends `drain.gate-verdict`. Because `gate.verdict.json` carries only `[{"check_id": "gate:tillr-gate", "result": "fail", "log_ref": "<runDir>/logs/00-gate_tillr-gate.triage.log"}]`, the store's failing record names neither the failing subcheck nor its log.
3. **Later regates and directory GC erase mutable failure logs.** When the same run is re-gated (`tools/tillr-drain/drain/steps.go` startup cleanup and `GateWithBinary` in `tools/tillr-drain/drain/gate_recovery.go`), `gate.fast.verdict.json` is deleted, `runGateProgram` truncates `<runDir>/logs/00-gate_<program>.log` and overwrites `00-gate_<program>.triage.log`, and `RunWith` overwrites `<runDir>/change-logs/<index>-<check-id>.log` in place. Separately, `gcLoopRuns` (`tools/tillr-drain/internal/dirgc/gc.go`) eventually removes terminal `<runDir>` directories under age, count, or byte caps.

### Why `record_state: "absent"` is out of scope

When `<runDir>/gate.verdict.json` does not exist, `storelog.GateJudgmentPayload` (`tools/tillr-drain/internal/storelog/events.go`) emits `record_state: "absent"` with only run/step observation fields and `result: obs.Outcome` — it carries no `tree_sha`. Because `gate-fail-then-pass` (`tools/tillr-watch/rules/gate-fail-then-pass.toml`) groups strictly by `tree_sha`, absent-record events cannot trigger `gate-fail-then-pass`. Moreover, `gateFailureContextChecked` (`tools/tillr-drain/drain/steps.go`) already treats a missing `gate.verdict.json` from the standard adapter as `GateErrored`, not `GateFailed`. No synthetic absent-record check contract is needed.

---

## 2. Settled target contract (`D-GSR1`–`D-GSR5`)

All five decisions below are designer decisions (open to owner overturn). Standing rulings (`docs/reference/gate-check-rules.md#a-red-is-read-once-never-re-run`, `docs/reference/gate.md#remembered-passes`) and existing record schemas (`tools/tillr-gate/gate/gate.go`) settle the design with zero open questions.

### 2.1 Import failing inner subchecks in `RunGate` (`D-GSR1`)

When `runGateProgram` (`tools/tillr-gate/gate.go`) observes `judged.Outcome == checkresult.Fail` (exit 1):

- Keep `out.check` (`check_id: "gate:" + filepath.Base(program.Command[0])`, `result: ResultFail`, `log_ref: triagePath`) as `verdict.Checks[0]`. Keeping `ResultFail` on the wrapper check with its original `log_ref` (`triagePath`) — together with keeping `EndingCheck.LogRef` set to `check.LogRef` in `D-GSR4` — preserves `finishDetachedGate` (`tools/tillr-drain/drain/steps.go`) deriving `wrapperWholeLog` (replacing `.triage.log` with `.log`) for `extractForkCheckLogs` and preserves backward compatibility for wrapper-only callers.
- Inspect `fastPath` (`TILLR_FAST_VERDICT_OUT`, defaulting to `<logDir>/fast.verdict.json`) through a new helper `readFastFailingChecks(path string) ([]VerdictCheck, bool)` alongside `readFastVerdict` (`tools/tillr-gate/watchdog.go`). Unlike `readFastVerdict`, `readFastFailingChecks` decodes via `gate.DecodeVerdict` and selects every check with a non-empty `CheckID` (distinct from `out.check.CheckID` and deduplicated by `CheckID` in plan order) whose `Result` classifies as `checkresult.Fail` via `classifyCheck`.
- Only failing subchecks are imported into `out.checks`; passing, skipped, disabled, and unavailable inner checks are omitted so inline SQLite `drain.gate-verdict` payloads stay compact.
- If `fastPath` is absent, empty, or does not decode to a `gate.verdict` with failing checks (such as a standalone `--gate /bin/false` program), `readFastFailingChecks` returns `(nil, false)` and `RunGate` emits the existing single-check `[gate:<basename>]` `fail` verdict without turning `fail` into `error`.
- Replace `RunGate`'s `if len(outcome.checks) > 0 { verdict.Result = ResultStalled }` rule with an explicit `stalled bool` (or aggregate result field) on `gateRun`, so `verdict.Result` is `ResultStalled` only on stall and remains `ResultFail` when failing subchecks are imported.

### 2.2 Retain non-overwritten failure logs via `fail_log_ref` (`D-GSR2`)

`VerdictCheck` (`tools/tillr-gate/gate/gate.go`) already defines `FailLogRef string` (`json:"fail_log_ref,omitempty"`).

- Whenever a check in `RunWith` (`tools/tillr-gate/run.go`) classifies as `checkresult.Fail` with a non-empty `LogRef`, copy that log file into `<logs>/retained-failures/` using a unique, non-clobbering filename created with `os.O_CREATE|os.O_EXCL` (for example `<utc-unix-nano>-<counter>-<base>`) and record its path in `outcome.FailLogRef`.
- Whenever `runGateProgram` (`tools/tillr-gate/gate.go`) finishes with `judged.Outcome == checkresult.Fail`:
  - Retain the wrapper's own `triagePath` into `<logDir>/retained-failures/` and set `out.check.FailLogRef`.
  - For each failing subcheck imported via `D-GSR1`: if `check.FailLogRef` is already populated and readable on disk (retained by the inner `RunWith`), preserve it; otherwise, if `check.LogRef` is non-empty and readable, copy it into `<logDir>/retained-failures/` and set `check.FailLogRef`.
- Because neither `tools/tillr-drain/drain/steps.go` startup cleanup nor `GateWithBinary` (`tools/tillr-drain/drain/gate_recovery.go`) nor `runGateProgram` deletes `retained-failures/`, a subsequent passing regate in the same `<runDir>` cannot overwrite the earlier failing log.
- If copying a retained log fails (e.g., disk error or unreadable source), leave `FailLogRef` empty and preserve `LogRef` and the failing `CheckID` rather than converting a candidate `fail` into an internal crash.

### 2.3 Inline a bounded `fail_log_tail` excerpt in `VerdictCheck` (`D-GSR3`)

Add one optional field to `VerdictCheck` (`tools/tillr-gate/gate/gate.go`):

```go
FailLogTail string `json:"fail_log_tail,omitempty"`
```

- Populated **only** on checks whose classified outcome is `checkresult.Fail` (zero bytes on passing, skipped, disabled, or unavailable checks).
- Uses a dedicated bounded trailing-line excerpt rule (distinct from `gateTriage` in `tools/tillr-gate/gate.go`, which caps raw bytes per line without UTF-8 boundary checking or a total byte cap and prefers `gatePrefixes`-marked lines over the ordinary tail in `lines()`): take at most 24 non-empty trailing lines (the numeric limit of `triageLines`), truncate each line at a valid UTF-8 boundary within 400 bytes (the numeric limit of `triageLineLen`) with a `...[truncated]` suffix, and enforce a 4 KiB total byte cap.
- For `missing_needs` failures (`(*treeMemory).run` in `tools/tillr-gate/memory.go`), where no subprocess runs and `log_ref` is empty, format the structured `MissingNeeds` entries (`needs <need>; provide with: <command>`) into `FailLogTail` so the store event remains self-describing without inventing an empty log file.
- Because `recordGateJudgment` (`tools/tillr-drain/drain/events.go`) copies the entire `gate.verdict.json` payload into the `drain.gate-verdict` store event via `storelog.GateJudgmentPayload`, `check_id`, `fail_log_ref`, and `fail_log_tail` survive in the SQLite event stream even after `gcLoopRuns` (`tools/tillr-drain/internal/dirgc/gc.go`) prunes `<runDir>`.

### 2.4 Drain failure-reader and regate compatibility (`D-GSR4`)

- `GateFailingChecksWith` (`tools/tillr-drain/internal/steps/failing_checks.go`): extend its decoded check struct with `FailLogRef string` (`json:"fail_log_ref"`). Keep `EndingCheck.LogRef` set to `check.LogRef` (falling back to `check.FailLogRef` only when `check.LogRef == ""`), so `finishDetachedGate` (`tools/tillr-drain/drain/steps.go`) continues deriving `wrapperWholeLog` from the wrapper's original `<runDir>/logs/00-gate_<program>.triage.log` path rather than pointing `.log` into `retained-failures/` where no whole log is copied. Separately, compute a local evidence-read path that prefers `check.FailLogRef` when non-empty and readable on disk (falling back to `check.LogRef`) when reading the file for `c.Digest` (`runhistory.EvidenceDigest`) and `c.Failing` (`runhistory.ReadTriageBlock`).
- `gateFailureContextChecked` (`tools/tillr-drain/drain/steps.go`): when `gate.fast.verdict.json` and `gate.spans.json` yield no failing IDs (`len(actual) == 0`) but `gate.verdict.json` contains both a synthetic `gate:` wrapper check and one or more non-`gate:` failing subchecks, return the non-`gate:` failing subchecks so replay and fixer targeting receive the real check IDs.
- Keep `tools/tillr-land/land/verdict.go` and `tools/tillr-land/land/landing.go` (`decide`) unchanged: `gate.DecodeVerdict` already tolerates optional `VerdictCheck` fields, and `decide` validates `TreeSHA`, `BaseSHA`, and aggregate `Result`.

### 2.5 Point `gate-fail-then-pass` triage guidance at the store record (`D-GSR5`)

Update `[rule.guidance]` `check` in `tools/tillr-watch/rules/gate-fail-then-pass.toml` (and keep its synced pack copy `yolo-packs/tillr/files/local/share/tillr/tillr-watch/rules/gate-fail-then-pass.toml` and `tools/tillr-watch/gate_fail_then_pass_rule_test.go` in sync in the build commit) so triage inspects the failing `drain.gate-verdict` store event's failing `checks[]` (`check_id`, `fail_log_ref`, `fail_log_tail`, `log_ref`) for tree `{{subject}}` first, alongside any remaining `gate.verdict.json` and check logs under `.tillr/loop/`. Do not expand the generic alternation engine in `tools/tillr/watch/pattern.go`.

---

## 3. State ownership, failure modes, and invariants

| Surface | Owner | Invariant |
| :--- | :--- | :--- |
| `<runDir>/gate.verdict.json` | `tillr-gate run` (`RunGate` / `RunWith`) | On exit 1 from a `--gate` program writing `TILLR_FAST_VERDICT_OUT`, `result == "fail"`, `checks[0]` is `gate:<basename>` (`fail`), and `checks[1:]` holds every failing inner subcheck with `check_id`, `log_ref`, `fail_log_ref`, and bounded `fail_log_tail`. |
| `<logs>/retained-failures/` | `tillr-gate` (`RunWith` / `RunGate`) | Created with `O_CREATE|O_EXCL` unique names; never deleted or overwritten by regate startup cleanup in `steps.go` or `GateWithBinary`. |
| `drain.gate-verdict` store event | `tillr-drain` (`recordGateJudgment` / `GateJudgmentPayload`) | Unchanged recording path; automatically persists imported failing subchecks, `fail_log_ref`, and bounded `fail_log_tail` in SQLite. |
| `gate.verdict.json` for plain external `--gate` | `tillr-gate` (`RunGate`) | When `TILLR_FAST_VERDICT_OUT` is absent or non-verdict, `len(checks) == 1` (`gate:<basename>`) and `result == "fail"`, preserving all existing wrapper-only contracts. |

---

## 4. Verification scope for the build item

The build commit implementing this design should add targeted tests covering:

1. `tools/tillr-gate/gate_test.go`:
   - `RunGate` on exit 1 with a `TILLR_FAST_VERDICT_OUT` inner verdict containing both passing and failing checks produces `result == "fail"`, preserves `checks[0]` as `gate:<basename>` (`fail`), appends only the failing subchecks with `check_id`, `log_ref`, readable `fail_log_ref`, and bounded `fail_log_tail`, and does not flip `result` to `stalled`.
   - `RunGate` on exit 1 with no `TILLR_FAST_VERDICT_OUT` file (plain external gate) still produces `len(checks) == 1` (`gate:<basename>`, `fail`) with retained `fail_log_ref` and `fail_log_tail`.
   - Re-running `RunGate` or `RunWith` in the same log directory where the second run passes leaves the first run's `fail_log_ref` file intact with the failing output.
   - `RunWith` on a `missing_needs` failure populates `fail_log_tail` with the missing-need detail while keeping `check_id` and `missing_needs`.
2. `tools/tillr-drain/`:
   - `recordGateJudgment` records a failing `RunGate` verdict whose `drain.gate-verdict` store payload exposes the failing subcheck `check_id`, `fail_log_ref`, and `fail_log_tail`; after a subsequent passing regate on the same run/tree, both the store fail event and its `fail_log_ref` file remain intact.
   - `GateFailingChecksWith` keeps `EndingCheck.LogRef` as the original `check.LogRef` (preserving `finishDetachedGate`'s `wrapperWholeLog` `.triage.log` -> `.log` derivation) while reading `fail_log_ref` when present for digest and triage extraction; `gateFailureContextChecked` extracts non-`gate:` failing subchecks from `gate.verdict.json` when `gate.fast.verdict.json` is absent.
3. `tools/tillr-watch/gate_fail_then_pass_rule_test.go` (and synced pack mirror):
   - Updated guidance assertions and watch lint pass.

---

## 5. Decision ledger

All rows below are designer decisions (originating from filed request `item-request-5b523ae423`) and remain open to owner overturn. Standing rulings cited in prose ([`docs/reference/gate-check-rules.md`](../reference/gate-check-rules.md#a-red-is-read-once-never-re-run), [`docs/reference/gate.md`](../reference/gate.md#remembered-passes), [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md#33-alerts-link-to-items-and-force-investigation)) remain unchanged.

| ID | Provenance | Decision |
| :--- | :--- | :--- |
| D-GSR1 | Designer (from request `item-request-5b523ae423`; open to owner overturn) | On exit 1 (`checkresult.Fail`), `RunGate` (`tools/tillr-gate/gate.go`) keeps `gate:<basename>` (`ResultFail`) at `checks[0]`, imports only failing inner subchecks from `TILLR_FAST_VERDICT_OUT` via `readFastFailingChecks`, preserves single-check verdicts when no inner verdict exists, and sets `verdict.Result = ResultStalled` only on actual stall rather than on `len(outcome.checks) > 0`. |
| D-GSR2 | Designer (from request `item-request-5b523ae423`; open to owner overturn) | `RunWith` and `RunGate` copy each failing check's log to a unique `O_CREATE\|O_EXCL` path under `<logs>/retained-failures/` and record it in existing `VerdictCheck.FailLogRef` (`fail_log_ref`), which regate cleanup never removes or overwrites. |
| D-GSR3 | Designer (from request `item-request-5b523ae423`; open to owner overturn) | Add optional `VerdictCheck.FailLogTail` (`json:"fail_log_tail,omitempty"`), using a new bounded trailing-line rule (up to 24 non-empty trailing lines, valid-UTF-8 truncation at 400 bytes/line with `...[truncated]`, 4 KiB total cap; distinct from `gateTriage`'s raw-byte/marked-line selection) populated only on failing checks (including formatted `missing_needs` when no subprocess ran), so `drain.gate-verdict` stays self-describing even after `dirgc` prunes `<runDir>`. |
| D-GSR4 | Designer (from request `item-request-5b523ae423`; open to owner overturn) | Update `GateFailingChecksWith` (`tools/tillr-drain/internal/steps/failing_checks.go`) to keep `EndingCheck.LogRef` on the original `check.LogRef` (preserving `finishDetachedGate`'s `wrapperWholeLog` derivation, falling back to `fail_log_ref` only when `log_ref` is empty) while reading readable `fail_log_ref` first for digest and triage extraction; update `gateFailureContextChecked` (`tools/tillr-drain/drain/steps.go`) to return non-`gate:` failing subchecks from `gate.verdict.json` when `gate.fast.verdict.json` is absent. |
| D-GSR5 | Designer (from request `item-request-5b523ae423`; open to owner overturn) | Update `tools/tillr-watch/rules/gate-fail-then-pass.toml` guidance (and its pack mirror) to inspect the failing `drain.gate-verdict` store event's `checks[]` (`check_id`, `fail_log_ref`, `fail_log_tail`, `log_ref`) first; leave the generic alternation engine in `tools/tillr/watch/pattern.go` unchanged. |
