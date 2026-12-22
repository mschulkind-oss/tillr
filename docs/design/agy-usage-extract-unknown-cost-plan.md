---
title: "Exempt agy run reports from usage-extract cost-usd alarms: implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
next: "Maintain the shipped implementation if its verified contract changes."
depends-on:
  - agy-usage-extract-unknown-cost.md
summary: "Built in 41fc5c9e9764e18251b5b9db9f242dd7edb2cf2e and verified on HEAD at 3537bed9b836829a43a22f16795490721fc858ee: agy, agy-*, and run-agy-backed reports are exempt from cost usd: unknown usage-extract failures with unit coverage and a synchronized pack mirror."
---

# Exempt `agy` run reports from `usage-extract` `cost usd` alarms: implementation plan

**Status:** Task `aue1` built in `41fc5c9e9764e18251b5b9db9f242dd7edb2cf2e` on 2026-12-15 and verified against `HEAD` (`3537bed9b836829a43a22f16795490721fc858ee`) on 2026-12-22. No build work remains.
**Design:** [`agy-usage-extract-unknown-cost.md`](./agy-usage-extract-unknown-cost.md).
**Precedence:** The design doc wins on behavior, the tree wins on cosmetic fact, and this plan is general advice ([Section 2.4 of the operating rulings](../reference/operating-rulings.md#24-companion-plans-are-general-advice-no-design-blob-restamping)). Stop and report an obstacle rather than guessing if a named symbol is missing, a file is dirty with unrelated work, or a gate check outside this task's scope fails.

All decisions ([`D-AUE1`](./agy-usage-extract-unknown-cost.md#D-AUE1) and [`D-AUE2`](./agy-usage-extract-unknown-cost.md#D-AUE2)) are designer's decisions from operator request Flapboard `` and standing rulings ([`OQ-FB2`](./tillr-fallback-inventory.md#OQ-FB2), [Operating Rulings Section 2.1](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only), and [Operating Rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), which the owner may overturn. Task `aue1` waits on zero open questions.

## Ground truth on HEAD (`62dfa95bf495`)

- **Call site in `Exec`:** [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) calls `recordRunSideDuties(writeCtx, s, finishedAt, req.Backend, payload.State, sideDutyDir, payload.Usage, note, reportBody, harnessErr, extSetErr)` after `writeTerminal`, where `req.Backend` is the policy backend key and `req.Command` (`[]string`) holds the adapter argv (`req.Command[0]` is the runner executable path when `len(req.Command) > 0`).
- **Side-duty recorder and inspector:** [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) defines `recordRunSideDuties` and `inspectReportSideDuties(report, backend string) (unparseable int, unknownFields []string)`. `unparseable > 0` latches `failed["stream-parse"]`; `len(unknownFields) > 0` latches `failed["usage-extract"] = fmt.Sprintf("report missing %s", strings.Join(unknownFields, ", "))`; and `len(unknownFields) == 0` with `backend != "command"` sets `failed["usage-extract"] = ""`, which causes `appendRunSideDuty` to append `SideDutyClearedKind` (`run.side-duty-cleared`, `object_id = "usage-extract"`) whenever an un-cleared `SideDutyFailedKind` (`run.side-duty-failed`) row is active in SQLite `events`.
- **Existing tests:** [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) defines `TestRecordRunSideDuties` and `TestRecordRunSideDutiesMissingModelDoesNotLatch`, opening an isolated store via `store.Open(ctx, storePath, true)` and asserting `SideDutyFailedKind` and `SideDutyClearedKind` rows in `events`.

## Map, reuse, and traps

| Path | Change |
| :--- | :--- |
| [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) | Add `isAgyBackend`, accept variadic `command ...string` on `recordRunSideDuties` and `inspectReportSideDuties`, scan the report header before filtering `"cost usd"` so `backend:` line order cannot affect detection, and omit `"cost usd"` from `unknownFields` when `isAgyBackend` holds while keeping `"tokens"` required |
| [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) | Pass `req.Command[0]` (when `len(req.Command) > 0`, via `req.Command...` or a one-element slice) into `recordRunSideDuties` |
| [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) | Add unit tests for `inspectReportSideDuties` and `recordRunSideDuties` covering `agy`, `agy-designer`, `agy-build`, and a custom backend key executing `.../backends/agy/run-agy` with `cost usd: unknown` (passing and clearing a latched `usage-extract` alarm), `tokens: unknown` on `agy` (failing), and `cost usd: unknown` on `pi`/`claude` (failing) |
| `yolo-packs/tillr/files/local/share/tillr/tillr-run/run/` | **Constraint:** Derived pack mirror; regenerate via `just pack-sync` after `just format` and never hand-edit |

- **Reuse:**
  - Mirror `IsBufferedEnvelopeBackend` in [`tools/tillr-run/run/silence.go`](../../tools/tillr-run/run/silence.go) for `"agy"`, `"agy-"`, and `filepath.Base(...) == "run-agy"` normalization (and also check `filepath.Base` on `backend` / report `backend:` header values per [`D-AUE1`](./agy-usage-extract-unknown-cost.md#D-AUE1)).
  - Mirror `TestRecordRunSideDutiesMissingModelDoesNotLatch` in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) (`store.Open`, `Usage{Tokens: &toks}`, SQLite `events` queries on `SideDutyFailedKind` and `SideDutyClearedKind` for `object_id = 'usage-extract'`).
- **Traps:**
  - **Constraint:** Run `git add` on modified files, then `just format`, then `just pack-sync` (`just format` inspects tracked and staged files, and `just pack-sync-test` fails if the mirror under `yolo-packs/tillr/` lags `tools/tillr-run/`).
  - **Advice:** Keep `command ...string` variadic on both `recordRunSideDuties` and `inspectReportSideDuties` so existing two-argument and eleven-argument test calls in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) stay valid without edits.
  - **Constraint:** Scope the `cost usd: unknown` exemption strictly to `agy` (`"agy"`, `"agy-*"`, and `"run-agy"` backend or runner executable); do not change `"pi"`, `"claude"`, `"command"`, or `"muse"`.

## Tasks

### Task aue1: Exempt `agy` backends from `cost usd: unknown` `usage-extract` failures

Update `inspectReportSideDuties` and `recordRunSideDuties` in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) and the `recordRunSideDuties` call in `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) per [Section 2.1](./agy-usage-extract-unknown-cost.md#21-identifying-an-agy-run-across-policy-names-and-runner-commands-d-aue1) and [Section 2.2](./agy-usage-extract-unknown-cost.md#22-field-validation-rules-in-inspectreportsideduties-d-aue2) ([`D-AUE1`](./agy-usage-extract-unknown-cost.md#D-AUE1), [`D-AUE2`](./agy-usage-extract-unknown-cost.md#D-AUE2)) so `agy` runs (`"agy"`, `"agy-*"` policy backends such as `"agy-designer"` and `"agy-build"`, or runners executing `run-agy`) do not treat `cost usd: unknown` as a `usage-extract` failure and clear any previously latched `usage-extract` alarm when `tokens` is valid. Write the failing unit tests in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) first, confirm they fail before editing `side_duty.go`, then implement the fix, run `just format`, and sync the pack mirror with `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test -timeout 60s ./run -run '^TestRecordRunSideDuties|TestInspectReportSideDuties' && just pack-sync-test`
- **Criteria:**
  - **c1:** When an `agy` backend (including `"agy"`, role-named policy backends such as `"agy-designer"` and `"agy-build"`, or a policy backend whose runner command in `Exec` executes `run-agy`) writes a run report with valid `tokens` and `cost usd: unknown`, `inspectReportSideDuties` in [`tools/tillr-run/run/side_duty.go`](../../tools/tillr-run/run/side_duty.go) returns no `"cost usd"` entry in `unknownFields`, `recordRunSideDuties` does not latch `run.side-duty-failed` for `usage-extract`, and a previously latched `usage-extract` alarm is cleared via `run.side-duty-cleared`.
  - **c2:** Missing tokens (`tokens: unknown`) still latch `usage-extract` (`detail = "report missing tokens"`) for `agy` backends (and `unparseable lines > 0` still latches `stream-parse`), while non-`agy` backends that report USD cost (such as `"pi"` and `"claude"`) retain existing `cost usd` validation (`report missing cost usd` when `cost usd: unknown`).
  - **c3:** Unit tests in [`tools/tillr-run/run/side_duty_test.go`](../../tools/tillr-run/run/side_duty_test.go) cover `agy`, `agy-designer`, `agy-build`, and `run-agy`-backed reports with `cost usd: unknown` (passing without latching and clearing a previously latched `usage-extract` alarm), missing `tokens` on `agy` (still failing), and `cost usd: unknown` on non-`agy` backends (still failing); `just format` and `just pack-sync` (`just pack-sync-test`) pass cleanly in the same commit.
