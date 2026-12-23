---
title: "Diagnosing a Repeated Failure in Tillr - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-failure-diagnosis.md
summary: "Partly completed four-task plan: fd1–fd3 shipped fingerprinting, inputs_hash, schema, admission, fleet suspension, migration, and Tier 1 probes. Only fd4 remains, to wire T1–T4 production actions and add Tier 2/3 diagnosis, ticket clearing, the undiagnosed surface, and end-to-end coverage."
vantage:
  status-chip: true
---

# Diagnosing a Repeated Failure in Tillr - implementation plan

**Design:** [`tillr-failure-diagnosis.md`](./tillr-failure-diagnosis.md)
**Status (2026-12-22):** `fd1`–`fd3` are on `HEAD`; `fd4` is the only remaining task. The parent design is therefore reconciled as **partly built**, not `BUILT`.

**Provenance (`[designer]`; the owner may overturn any choice below):** Decisions [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1) through [`D-FD7`](./tillr-failure-diagnosis.md#D-FD7) in [`tillr-failure-diagnosis.md`](./tillr-failure-diagnosis.md) are settled designer decisions (which the owner may overturn) building on [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10). There are no open questions: completed tasks (`fd1`–`fd3`) declare `Waits on questions: none`, and the remaining `fd4` is immediately dispatchable after its completed predecessor chain.

Sequential `After:` edges (`fd1 -> fd2 -> fd3 -> fd4`) kept each landed slice small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoided concurrent-lane collisions across `tools/tillr-drain/`, `tools/tillr/`, and `tools/tillr-view/`. The completed ancestor commits are `1bcd600b` (`fd1`), `b8aabc9f` (`fd2`), and `142a1819` (`fd3`); `fd4` waits on no questions.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `fd1` through `fd4` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` files directly in `tools/tillr-drain/drain/` (place new failure-diagnosis domain logic under `tools/tillr-drain/internal/diagnosis/` with `// tillr-arch: layer=0` in `doc.go`), keep forwarding wrappers in `tools/tillr-drain/drain/diagnosis_bridge.go` to `<= 10` lines, and add **zero** new fields and **zero** new mutexes to `struct Loop`.
2. **Event contract registration.** Register every new failure-diagnosis, probe, ticket, and clearing event kind in [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
3. **Hold-rule and waiting-view contract sync.** Any new hold reason constant in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) must be registered consistently in [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go) (`GeneralHolds`), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), passing `TestEveryReasonConstantHasAHoldRule` and `TestWaitingEveryDrainReasonHasARule`.
4. **Go formatting and pack mirror.** Stage new Go files first, run `just format`, and run `just pack-sync` so the pack mirror and buildstamp match `tools/` in the same commit. Update the parent design in the same reconciliation or graduation commit when implementation status changes; do not maintain a blob-stamp chain under [Operating rulings Section 2.4](../reference/operating-rulings.md#24-companion-plans-are-general-advice-no-design-blob-restamping).

## Tasks

### Task fd1: Failure fingerprinting, inputs_hash, additive schema, and T1–T4 classifier

**Completed on trunk:** `1bcd600b`. The classifier helper and tests are present; production consumption of its actions is explicitly owned by `fd4` rather than claimed as complete by this slice.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-drain/internal/diagnosis/`, `tools/tillr-drain/drain/diagnosis_bridge.go`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/diagnosis ./internal/storelog ./drain -run 'Fingerprint|InputsHash|Classify|Diagnosis' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/diagnosis/` (`// tillr-arch: layer=0` in `doc.go`) implements deterministic failure fingerprint normalization over failing stage and final quoted error lines, stripping timestamps, run ids, ports, and UUID-containing paths so runs differing only in when or where they ran share one fingerprint ([Section 1](./tillr-failure-diagnosis.md#1-scope-and-terms)).
  - **c2:** `tools/tillr-drain/internal/diagnosis/` computes `inputs_hash` over the lane model string, provider, relevant environment key names (never values), item brief revision, base tip, and gate identity ([Section 1](./tillr-failure-diagnosis.md#1-scope-and-terms)).
  - **c3:** [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) adds additive SQLite failure-observation and diagnosis-ticket tables (recording failing stage, quoted error lines, exit code, duration, candidate-produced flag, `inputs_hash`, fingerprint, ticket status, and clearing condition), and [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) plus [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) register the corresponding event kinds ([Section 2](./tillr-failure-diagnosis.md#2-the-four-tests)).
  - **c4:** `tools/tillr-drain/internal/diagnosis/` implements the ordered T1–T4 classifier bridged via `<= 10`-line wrappers in `tools/tillr-drain/drain/diagnosis_bridge.go`: T1 quoted literal-cause table (quoting real child logs and naming the emitting component, charging the item nothing), T2 repetition on the same item under unchanged `inputs_hash`, T3 fleet recurrence (`>= 3` distinct items in the current drain run), and T4 judged verdict passthrough; an unknown first failure returns to its own session per [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) without re-running as a test, and a changed `inputs_hash` alone re-runs nothing ([Section 2](./tillr-failure-diagnosis.md#2-the-four-tests), [`D-FD2`](./tillr-failure-diagnosis.md#D-FD2)).
  - **c5:** Targeted unit tests in `tools/tillr-drain/internal/diagnosis/` and `tools/tillr-drain/drain/`, `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task fd2: Ticket-referenced admission holds, T3 fleet suspension, clearing checks, and legacy hold migration

**Completed on trunk:** `b8aabc9f`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fd1
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/diagnosis ./drain ./holdrules . -run 'Diagnosis|TicketHold|FleetTrip|Clearing|Migration|TestEveryReasonConstantHasAHoldRule|Contract' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule|Waiting|Diagnosis' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and `tools/tillr-drain/internal/diagnosis/` (bridged via `tools/tillr-drain/drain/diagnosis_bridge.go`) enforce ticket-referenced admission holds ([`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), [`D-FD2`](./tillr-failure-diagnosis.md#D-FD2)): an item whose last run failed is admissible only when a named change occurred in a field the ticket named as its clearing condition or when a failure-stated checkable clearing condition (`Retry-After`, provider-quoted quota reset preserving the existing quota skip, or lock held by a named live holder) is verified clear; a stated duration with nothing to check is treated as unstated, and a repeat fingerprint after a verified-clear condition triggers diagnosis rather than re-waiting ([Section 3](./tillr-failure-diagnosis.md#3-admission-after-a-failure)).
  - **c2:** When T3 trips (`>= 3` distinct items share a fingerprint in the current drain run), admission of further lanes under the tripped `inputs_hash` is suspended until the fingerprint's ticket clears ([Section 2](./tillr-failure-diagnosis.md#2-the-four-tests)).
  - **c3:** Any item found held by a stored timestamp is migrated once by fingerprinting its last failed run from its stored log and converting the hold to a ticket reference, and any remaining time-based cooldown, expiring-bench, or retry-budget holds are removed ([Section 3](./tillr-failure-diagnosis.md#3-admission-after-a-failure), [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1)).
  - **c4:** [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) wire the diagnosis/ticket hold reasons and display ticket references and blocked-item state.
  - **c5:** Targeted tests, `TestEveryReasonConstantHasAHoldRule` in [`tools/tillr-drain/hold_rules_test.go`](../../tools/tillr-drain/hold_rules_test.go), `TestWaitingEveryDrainReasonHasARule` in [`tools/tillr-view/waiting_internal_test.go`](../../tools/tillr-view/waiting_internal_test.go), `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task fd3: Tier 1 agentless pre-admission probes

**Completed on trunk:** `142a1819` (test correction `c73032d2`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fd2
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/diagnosis ./drain -run 'Probe|PreAdmission|FleetTrip|Diagnosis' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/diagnosis/` implements agentless Tier 1 pre-admission probes bridged via `tools/tillr-drain/drain/diagnosis_bridge.go` into [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go): probes run once per unseen `inputs_hash` before admitting a lane and whenever T3 trips ([Section 4](./tillr-failure-diagnosis.md#4-diagnosis)).
  - **c2:** Tier 1 probes verify that the lane model string resolves, that the required provider credential is present in the child's environment (checking key names only, never logging or storing values), and that the tools a lane calls exist ([Section 4](./tillr-failure-diagnosis.md#4-diagnosis)).
  - **c3:** A failed Tier 1 probe writes a complete diagnosis ticket directly (cause, quoted evidence, implicated `inputs_hash` fields, checkable clearing condition, and remedy) with zero agent run dispatched ([Section 4](./tillr-failure-diagnosis.md#4-diagnosis)).
  - **c4:** Targeted unit and drain planner tests covering unseen-`inputs_hash` probe caching, T3 re-probing, and failed-probe ticket creation, `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task fd4: Tier 2 design-seat diagnosis, Tier 3 escalation, ticket clearing, undiagnosed surface, and end-to-end tests

**Remaining.** In addition to the criteria below, production settlement must call the `fd1` T1–T4 classifier and persist its returned tier/action so the helper is not test-only. Tier 3 must use the current escalation ladder, including `question-open` for genuine owner decisions and no direct `conflict-owner` / `obstacle-owner` hold.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fd3
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/diagnosis ./drain -run 'Diagnosis|Tier2|Tier3|Escalat|Clear|Undiagnosed' && go -C tools/tillr-view test . -run 'Waiting|Diagnosis' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/diagnosis/` (keeping `// tillr-arch: layer=0`), [`tools/tillr-drain/drain/diagnosis_bridge.go`](../../tools/tillr-drain/drain/diagnosis_bridge.go), and existing pass/ad-hoc seams in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) / [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) wire production `diagnosis.Classify` routing (persisting the returned `tier` on `failure_observations` and acting on T1–T4) and dispatch Tier 2 as at most one fingerprint-keyed ad-hoc design-seat run per `diagnosis_tickets` row — never via a synthetic item or item-keyed `planner.RecordPassDecision` / `storelog.DispatchRow` ([Section 4.1](./tillr-failure-diagnosis.md#41-tier-2-dispatch-attachment-worktree-and-inputs_hash-isolation-d-fd4), [`D-FD3`](./tillr-failure-diagnosis.md#D-FD3), [`D-FD4`](./tillr-failure-diagnosis.md#D-FD4)):
    - atomically claim open tickets needing diagnosis (T1 literal cause, T2 repetition / `Admission.Diagnose`, or T3 fleet recurrence after a passing Tier 1 re-probe; never a first unknown failure) with `UPDATE diagnosis_tickets SET diagnosis_run_id = ?, updated_at = ? WHERE fingerprint = ? AND status = 'open' AND diagnosis_run_id = ''` (`RowsAffected == 1`);
    - run via `l.cfg.Steps.Run` with `runID = diag-<fp12>-<unixMillis>`, `ItemID = ""`, `LaneID = diag-<fp12>`, `Seat = item.SeatDesign`, `Access = run.AccessReadOnly`, `WorkingDir = "work"`, `ReadOnlyGroup = ""` in `<lane-root>/diag-<fp12>/work` (plus `run.DurableDir(laneDir, runID)` and `brief.md`), accounted via `tryAcquireAdHocCapSlot`/`releaseAdHocCapSlot` (`pool = "diagnosis"`) and `l.triageWG` (zero new `struct Loop` fields or mutexes), settling directly in the diagnosis completion handler so it may reproduce in scratch `work` and cannot land a fix;
    - select the first open `Policy.SeatList(item.SeatDesign)` backend whose `diagnosis.ComputeInputsHash` differs from `ticket.InputsHash` and `ticket.SuspendedInputsHash` (skipping claim and leaving the ticket `"undiagnosed"` when none exists);
    - record per-failure cost in additive nullable `diagnosis_tokens INTEGER` and `diagnosis_cost_usd REAL` columns on `diagnosis_tickets` ([`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go) plus an idempotent additive `ALTER TABLE` migration for existing stores) from `rec.Usage` (falling back to `reclaimedusage.ForRun` / `runs` lookup, leaving `NULL` when unmeasured), emitting cost in `drain.diagnosis-ticket-updated` and CLI/drain output while leaving `runs.item_id = NULL` (zero charge to blocked items) and preserving `withoutPrices` in [`tools/tillr-view/priceless.go`](../../tools/tillr-view/priceless.go) ([Section 4.3](./tillr-failure-diagnosis.md#43-per-failure-cost-accounting-d-fd6), [`D-FD6`](./tillr-failure-diagnosis.md#D-FD6)).
  - **c2:** Tier 2 settlement reads strict JSON from `filepath.Join(run.DurableDir(laneDir, runID), "diagnosis.json")` (falling back to the last fenced `json` block in `l.readRunReport(rec)`), validates single-claim `cause`, non-empty verbatim `quoted_evidence`, non-empty `implicated_inputs`, `diagnosis.ParseCondition`-checkable `clearing_condition` (refusing uncheckable prose such as `"wait a while"` or bare durations), and non-empty `remedy`, and writes the completed ticket ([Section 4.2](./tillr-failure-diagnosis.md#42-tier-2-output-contract-and-validation-d-fd5), [`D-FD5`](./tillr-failure-diagnosis.md#D-FD5)); under Tier 3, any diagnosis run that returns `outcome = "escalate"`, fails validation/parsing, exits non-zero/times out, or fails with the fingerprint it was sent to diagnose transitions the ticket to `TicketStatusEscalated = "escalated"` without writing partial `cause`, `quoted_evidence`, `implicated_inputs`, or unvalidated `clearing_condition` (retained as a holding state alongside `TicketStatusOpen` in `Admit`, `SuspendedBy`, and `Load`, with `diagnosis_run_id` kept set so no second diagnosis run can be claimed) and escalates immediately via `escalation.RouteEscalation` (`whale` or committed `question-open`, never direct `conflict-owner` / `obstacle-owner` holds) and one deduplicated `item.RecordConflict` (`conflict_id = "conflict-diagnosis-" + fingerprint`) on the first affected item (or `drain.diagnosis-ticket-updated` when no item exists) ([Section 4.4](./tillr-failure-diagnosis.md#44-tier-3-escalation-ticket-lifecycle-durable-clearing-and-undiagnosed-surface-d-fd7), [`D-FD7`](./tillr-failure-diagnosis.md#D-FD7)).
  - **c3:** `diagnosis.CloseTicketTx` (`TicketStatusClosed = "closed"`, clearing `suspended_inputs_hash`, setting `closed_at`, emitting `drain.diagnosis-ticket-closed`) and pre-admission `diagnosis.ReconcileClearedTicketsTx` (evaluating `ConditionClear` for every holding ticket — `status IN ('open', 'escalated')` — against `Facts` merging `RunFields` with live `inputs_hash`/probe fields before `diagnosis.Load` and participating in idle wakeup for time-based conditions) close every verified-clear ticket, re-admit every item blocked by it, and lift any T3 `inputs_hash` suspension; `RecordFailureTx` resets stale diagnosis fields on ticket reopen and records the classified `tier`; when no tier can run (`status == "open"`, `cause == ""`, `diagnosis_run_id == ""`), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), and drain output name the fingerprint, the held items, and `"undiagnosed"` (while preserving the existing fallback string when no `diagnosis_tickets` row exists so `TestWaitingDiagnosisTicketHoldNamesTicket` in [`tools/tillr-view/waiting_diagnosis_test.go`](../../tools/tillr-view/waiting_diagnosis_test.go) stays green) ([Section 4.4](./tillr-failure-diagnosis.md#44-tier-3-escalation-ticket-lifecycle-durable-clearing-and-undiagnosed-surface-d-fd7), [`D-FD7`](./tillr-failure-diagnosis.md#D-FD7)).
  - **c4:** End-to-end tests in `tools/tillr-drain/internal/diagnosis/`, `tools/tillr-drain/drain/`, and `tools/tillr-view/` verify T1–T4 production classification and routing, Tier 1 probes, Tier 2 single-run-per-fingerprint ad-hoc claim/dispatch/`inputs_hash` exclusion/JSON validation/per-failure cost persistence, Tier 3 immediate escalation on repeat fingerprint or invalid output with zero second diagnosis run, durable ticket closing and multi-item/T3-suspension re-admission, and `"undiagnosed"` surface output, and `TestArchitecture`, `just format`, and `just pack-sync` pass.
