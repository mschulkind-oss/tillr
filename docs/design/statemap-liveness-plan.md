---
title: "statemap liveness, bounded-retry, and non-retryable-error checks: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-26
planning-actions: none
next: "Build sml-10 in four parts: admission-path, retry-withdrawal, stale-base-mechanic, and hold-lifecycle-spec"
depends-on:
  - statemap-liveness.md
  - ../reference/statemap.md
summary: "Five tasks (sml-9 through sml-13) build the automatic-recovery layer decided on 2026-12-25: the checker, the exits in hold-lifecycle, run-recovery and heavy-proof, and enforcement on every router. The first layer (sml-1 through sml-8) and sml-9 (5be60c15) have landed on main; sml-10 through sml-13 remain unbuilt, with sml-10 planned in four independently landable parts. The tasks are filed as the parts of a split request, so sync must not file them as well."
---

# `statemap` liveness, bounded-retry, and non-retryable-error checks: implementation plan

**Design:** [`statemap-liveness.md`](./statemap-liveness.md)
**Status:** 2026-12-25. Written against `b147968a` and updated against `f832432b`. The first layer (`sml-1`–`sml-8`) and `sml-9` (`5be60c15`) are on `main`; `sml-10` through `sml-13` are not built.

Precedence: the design wins on behavior, the tree wins on fact, and this file is advice. All decisions (`D-SML1`–`D-SML14` in the [ledger](./statemap-liveness.md#6-decision-ledger)) are designer's decisions open to owner overturn.

The five tasks are filed as the parts of a split request. Sync does not file them a second time because the design's own frontmatter says `planning-actions: none`, which keeps the design out of roadmap routing and so keeps sync from reading this plan. Do not remove that line while a part is open.

## Landed baseline

These are on `main` and are not re-queued:

- **`sml-1` (`68e92c94`):** parser and model for `locks=`, `held`, `error`, `on_error`, `error_field`, `escalate_effect`, `retry_column` and `error_column`.
- **`sml-2` (`ece59498`):** rules `SM006`–`SM010`.
- **`sml-3` (`bf86d475`):** Go router generation. **`sml-4` (`ac51bdf2`):** SQLite trigger generation.
- **`sml-5` (`c466e49d`, `dea0b38d`):** Markdown export, `verify.Options.Liveness` and the `--liveness` flags.
- **`sml-6`, closed by [`D-SML8`](./statemap-liveness.md#D-SML8)** (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`): trunk-refusal routing, split witnesses, and `--liveness` in the gate.
- **`sml-7` (`ff16bf2b`)** and **`sml-8` (`cc533acc`):** `held`, `locks=` and `on_error` annotations, and lane-lock ownership in `lane-lease.sm`.
- **`sml-9` (`5be60c15`):** `State.Role`, top-level `actor` stanza, transition `trigger` and `admission`, Markdown export, and automatic-recovery rules `SM011`–`SM013` in `tools/statemap/check/automatic.go`.

The tree at `b147968a` has 18 specs (`fd -e sm . tools`): 10 routers and 8 storage specs. The design's section 5 table lists the 16 that existed on 2026-12-19.

## Map

| Task | Path | What changes |
| :--- | :--- | :--- |
| `sml-9` | `tools/statemap/spec/model.go`, `parser.go` | `State.Role`, a top-level `actor` stanza, `trigger` and `admission` on a transition |
| `sml-9` | `tools/statemap/check/automatic.go`, `check.go` | The automatic graph and `SM011`–`SM013` (landed in `5be60c15`) |
| `sml-9` | `tools/statemap/export/export.go` | Role, trigger and admission in the state and transition tables |
| `sml-9` | `docs/reference/statemap.md` | The new syntax and rules |
| `sml-10` | `tools/tillr-drain/internal/holdlifecycle/` | Spec, handlers and classification |
| `sml-10` | `tools/tillr-drain/drain/item_fault.go`, `retries.go`, `trunk_repair.go`, `pass.go`, `why.go` | Admission at raise and on each pass; withdrawal of a refused retry; `why` output |
| `sml-10` | `tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go` | Release on any terminal investigation; an edge that is not written is an error |
| `sml-10` | `tools/tillr-drain/internal/runhistory/retries.go` | `ReadRetries` and `ReadRetriesForItems` ignore a withdrawn retry instance |
| `sml-10` | `tools/tillr-run/shims/lib/store.sh`, `tools/tillr-run/backends/brief-template-mechanic.md` | Permit and document `restage-lane` on the `mechanic` seat |
| `sml-11` | `tools/tillr-drain/internal/runrecovery/`, `drain/repeating_call.go`, `drain/retries.go`, `internal/selfheal/self_heal.go` | Spec, admission, and the self-heal edge |
| `sml-12` | `tools/tillr/heavy/`, `tools/tillr-drain/drain/heavy_loop.go`, `tools/tillr-watch/rules/drain-heavy-fault.toml` | Spec, admission with the fault event, the shared key |
| `sml-13` | `alert-triage.sm`, `candidate-landing.sm`, `check-round.sm`, `escalation-routing.sm`, `lane-lease.sm`, `roll-lifecycle.sm`, `watch-episode.sm` | Actor stanzas and roles; then remove the opt-in from `SM011` |
| `sml-10` to `sml-12` | `.statemap.json` | Live-consumer entries for edges that another program performs |

## Reuse before you write

- `tarjanSCC` in `tools/statemap/check/check.go` finds the cycles `SM013` reports.
- `appendItemFaultTx` and `fileRoutineHoldDefectTx` in `item_fault.go` are the admission path. Extend them; do not write a second one.
- `item.FileRequest` with a `DedupKey` already joins an open item.
- `tillr-drain restage-lane` is the guarded way to move a stale lane. The investigation runs that command. The loop's only call to it is the proof-backed one that [operating ruling 3.11](../reference/operating-rulings.md#311-narrow-automatic-stale-base-restaging) permits (`restageHeldStaleBases`); add no other.
- `TestLivenessRules` and `TestLivenessGraphCases` in `tools/statemap/check` are the table shape for the new cases.

## Traps

- **`SM005` needs a distinct guard on every transition that shares a state and event.** An unguarded fallback beside a guarded retry on one event is refused. Put the admission pair on its own event.
- **`SM003` still wants a witness on every new cycle edge:** the failed-admission self-loops and the withdrawal back to `unheld`.
- **Do not add an edge from `faulted` back to `unjudged`.** It makes a cycle through `running`, which holds locks, and brings in `SM007` and `SM010`. The design uses `fault_released`.
- **`fileRoutineHoldDefectTx` returns an empty string when filing fails,** and the fault is then recorded unlinked with no error. That is the failed admission the design forbids hiding.
- **`RecordEdge` writes nothing, and says nothing, for a missing item or a cycle.** Admission must be able to tell.
- **`ClearItemFaultWithTx` must remove the fault-owned `blocked_by` edge and clear both `"drain"` and `"operator"` holds.** Admitted faults write `AuthorizedMover: "drain"` and a `blocked_by` edge to `f.ClearItem`, while `item.ClearHold` enforces exact mover equality and existing `ClearItemFaultWithTx` / `ClearItemFaultHoldBy` hardcode `"operator"` and leave `item_edges` intact. Clear each active `item-fault` hold with its recorded `authorized_mover`, delete `(f.ItemID, f.ClearItem, 'blocked_by')` inside `ClearItemFaultWithTx` when `f.ClearKind == "item"` and `f.ClearItem != ""`, and drop the duplicate `"operator"` hold-clear call in `ClearItemFaultHoldBy`.
- **Retry supersession in `internal/planner/plan.go` must exclude the superseded fault's own `ClearItem` edge.** When `faultSuperseded` is true and `fault.ClearKind == "item"` with `fault.ClearItem != ""`, ignore only `(fault.ClearItem, "blocked_by")` during dependency blocking so a seeded `drain.retry` plans, reports, and dispatches cleanly without weakening unrelated `blocked_by` edges.
- **The `mechanic` seat currently refuses `restage-lane` in `tools/tillr-run/shims/lib/store.sh` (`shim__mechanic_cli_allow`) and omits it in `tools/tillr-run/backends/brief-template-mechanic.md`.** Allow `restage-lane` under the `drain)` case in `shim__mechanic_cli_allow`, document it in the mechanic brief template with its `D-OD22` checks and `--by` attribution, and add shim test coverage.
- **Retry withdrawal must bind to the authorization instance, not bare `RetryID(itemID, runID)`.** `runhistory.RetryID` is deterministic per `(itemID, runID)`, and both `ReadRetries` and `ReadRetriesForItems` read active retries. Keying withdrawal on the recorded authorization instance keeps an intervening operator replacement intact, and both readers must filter withdrawn instances.
- **In `hold-lifecycle.sm`, six states will need `role=fault`, and `withdraw_refused_retry` must be unguarded (none of the six declares `role=fault` yet at `f832432b`).** When `hold-lifecycle-spec` adds roles, mark all six fault states `role=fault`: the four parked states (`triage_fault_held`, `stale_base_fault_held`, `non_retryable_fault_held`, `retry_refused`) plus the two `held` states (`transient_fault_held` and `candidate_fault_held`) ([section 8.7](./statemap-liveness.md#87-the-exit-for-each-parked-state), [`D-SML9`](./statemap-liveness.md#D-SML9)). Under `SM012`, `retry_refused -> unheld` (`withdraw_refused_retry`) must be an unguarded automatic transition with a witness, not a guarded edge.
- **Generated routers and Markdown are compared byte for byte.** Regenerate both after any spec edit.
- **`tools/statemap` stays standard library only ([D-SM2](../reference/statemap.md#D-SM2)).**
- **`TestArchitecture` in `tools/tillr-drain/architecture_test.go`** refuses new domain files directly in `tools/tillr-drain/drain/` and new fields on `Loop`. Put pure decisions under `internal/`.
- **`errorWireValue` turns underscores into hyphens** in generated error constants.
- **Run one Go package per command, with `-run`, and `-timeout 60s`.** The lane guard refuses whole-suite runs.
- **Commits that touch `tools/tillr*` or `tools/statemap`** need `just format` after staging new files and `just pack-sync`.

## Tasks

Every task writes its failing test first and changes a spec together with the code that performs its new edges. Behavior is settled in the design section named; do not re-open it.

### Task sml-9: Teach the statemap checker which recovery steps are automatic

- **After:** none
- **Settled in:** [section 8.2](./statemap-liveness.md#82-state-roles) to [section 8.5](./statemap-liveness.md#85-three-rules).
- **Tests first:** a table with one failing and one passing fixture for each case in the first criterion, plus a multi-state automatic cycle, an unmapped actor, a missing role on a held state, and `idle` on a held state.
- **Criteria:**
  - **c1:** `TestAutomaticRecovery` in `tools/statemap/check` covers manual-only escape, shutdown-only escape, self-loop, conditional retry without fallback, and committed versus failed investigation admission, with a failing and a passing fixture for each.
  - **c2:** The parser, model and Markdown export in `tools/statemap` carry role, actor trigger, transition trigger and admission, and `docs/reference/statemap.md` describes them and `SM011`–`SM013`.
  - **c3:** `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` passes with no tracked `.sm` spec edited.

### Task sml-10: Give every fault hold on an item an automatic way out

- **After:** sml-9
- **Settled in:** [section 8.6](./statemap-liveness.md#86-admitting-an-investigation) and [section 8.7](./statemap-liveness.md#87-the-exit-for-each-parked-state).
- **Split parts:** planned in four independently landable parts — `admission-path` (shared transactional admission, terminal settlement, `why`), `retry-withdrawal` (replacement-safe refused-retry withdrawal and `runhistory` readers), `stale-base-mechanic` (follows `admission-path`: `ReasonStaleBase` mechanic admission and `store.sh` / brief `restage-lane` permission), and `hold-lifecycle-spec` (follows the first three: `hold-lifecycle.sm` roles/actors/triggers/admission pairs/unguarded withdrawal, `holdlifecycle.Step` wiring, regenerated router/docs/README/pack mirrors, and `--liveness --live-consumers`).
- **Tests first:** use a real store. Cover a fault of each kind, a second item that joins, a forced filing error, and each terminal state of the investigation. Then test the withdrawn retry and the stale-base investigation separately.
- **Fence:** leave the transaction and claim rules of landing alone.
- **Criteria:**
  - **c1:** `TestHoldAdmissionCommitsOrRetries` in `tools/tillr-drain` shows that a fault, its open investigation, its hold and its `blocked_by` edge are written together, that a filing error leaves the fault open and unlinked and the next pass admits it, and that any terminal investigation releases the hold.
  - **c2:** Tests in `tools/tillr-drain` show that a refused retry is withdrawn without an operator, that a stale-base fault admits a `mechanic` investigation, that the loop moves a stale lane only through the proof-backed restage of [operating ruling 3.11](../reference/operating-rulings.md#311-narrow-automatic-stale-base-restaging), and that a base still stale after settlement admits a new investigation.
  - **c3:** `hold-lifecycle.sm` declares its actors and roles and passes `statemap-repo-check --liveness --live-consumers` with all six fault states (`triage_fault_held`, `stale_base_fault_held`, `non_retryable_fault_held`, `retry_refused`, `transient_fault_held`, `candidate_fault_held`) marked `role=fault`.

### Task sml-11: Give every held run an automatic way to a new attempt

- **After:** sml-10
- **Settled in:** [section 8.7](./statemap-liveness.md#87-the-exit-for-each-parked-state).
- **Tests first:** one case for each of the four states, plus one for the breaker after a settled investigation.
- **Criteria:**
  - **c1:** `TestRunRecoveryHeldStatesAdmit` in `tools/tillr-drain` shows that each of the four states admits an investigation with no operator, and that a settled investigation allows one fresh attempt without tripping the breaker again at once.
  - **c2:** `run-recovery.sm` declares its actors and roles and passes `statemap-repo-check --liveness --live-consumers` with its four parked states marked `role=fault`.

### Task sml-12: Give a faulted trunk proof an automatic way to run again

- **After:** sml-10
- **Settled in:** [section 8.7](./statemap-liveness.md#87-the-exit-for-each-parked-state).
- **Tests first:** one case for each clause of the first criterion.
- **Criteria:**
  - **c1:** `TestHeavyFaultAdmitsInvestigation` in `tools/tillr-drain` shows that a repeated fault admits one investigation, a later tip with the same cause joins it, a failed admission is retried on the next pass, and settlement allows a new attempt at the same tip.
  - **c2:** `heavy-proof.sm` declares its actors and roles and passes `statemap-repo-check --liveness --live-consumers` with `faulted` marked `role=fault` and no shutdown edge counted as recovery.

### Task sml-13: Require every state-machine router to prove automatic recovery

- **After:** sml-10, sml-11, sml-12
- **Settled in:** [section 8.5](./statemap-liveness.md#85-three-rules).
- **Tests first:** the two cases in the second criterion.
- **Change:** annotate the seven routers before removing the opt-in. If a router fails `SM012` or `SM013` once annotated, that is a real parked state: stop and report it. Do not relabel it to pass.
- **Criteria:**
  - **c1:** `statemap-repo-check --liveness` fails when any non-owner fault state exits only via manual, operator or shutdown edges, or loops without an automatic path to recovery or durable investigation admission, for every tracked router and with no opt-in.
  - **c2:** Tests in `tools/statemap` show that a router with no `actor` stanza fails `SM011`, and that `hold-lifecycle.sm`, `run-recovery.sm` and `heavy-proof.sm` each fail `SM012` when one automatic exit is removed.

## Ships with

- `tillr drain why` shows the investigation a held item waits on, or the last failed admission.
- `docs/reference/statemap.md`, the generated reference page of each changed spec, the hold-reason table in `tools/tillr-drain/README.md`, and the packaged copies.
