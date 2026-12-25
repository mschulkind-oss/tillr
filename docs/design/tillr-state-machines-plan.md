---
title: "Declared state machines for the queue - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-17
planning-actions: none
depends-on:
  - tillr-state-machines.md
summary: "Surveyed at commit c926753ee84f (sm1 through sm7 built 2026-12-06) and 6e0c0d43342d (sm8 pending): sm1 through sm7 shipped the statemachine kernel, read-only reconciler and snapshot partition, epoch-guarded Run and Lane transitions, Candidate and scoped Landing machines, Hold/Trunk-proof/Backend-closure machines with why/view cutover, reconciler admission enforcement, and store adjudication plus SQLite trigger activation; follow-up task sm8 implements D11 by filtering reverted, reopened-past, design-item, and conflict-answer final receipts out of FaultFinalReceiptOpen in tools/tillr/statepartition."
---

# Declared state machines for the queue - implementation plan

**Design:** [`tillr-state-machines.md`](./tillr-state-machines.md)
**Tree surveyed at:** `c926753ee84f` (2026-11-29; `sm1`–`sm7` built 2026-12-06; `sm8` surveyed at `6e0c0d43342d` on 2026-12-17)

Only [`R-TSM1`](./tillr-state-machines.md#R-TSM1) and the parent rulings closing [`OQ-TSM1`](./tillr-state-machines.md#OQ-TSM1) ([`R-VO2`](./tillr-vocabulary.md#R-VO2)) and [`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2) ([`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6), [`OQ-EL1`](./tillr-early-design-landing.md#OQ-EL1)) are owner rulings. [`D1`](./tillr-state-machines.md#D1) through [`D11`](./tillr-state-machines.md#D11) and the task boundaries, package paths, and schemas below are the designer's engineering decisions, which the owner may overturn. Tasks `sm1` through `sm7` are built; follow-up task `sm8` waits on zero open questions.

## Ground truth on HEAD

- **Nothing from [`tillr-state-machines.md`](./tillr-state-machines.md) is built on `c926753ee84f`:** `rg -n 'RAISE\(ABORT\)' tools -g '*.go'` and `rg -n 'TestDeclaredItemMachineRejectsUndeclaredSQLMove' tools` return nothing on 2026-11-29, and `tools/tillr/statemachine` does not exist.
- **State writes are scattered across utilities without compare-and-swap epochs or SQLite triggers:** `lanes` has 31 `INSERT`/`UPDATE` sites across 17 non-test `.go` files plus 1 idle `DELETE FROM lanes` site in `tools/tillr-drain/drain/ended_item_lane.go`; `items` is updated both in `tools/tillr-item/item` and directly in `tools/tillr-drain/drain/` (`defect.go`, `trunk.go`, `gate_recovery.go`, `fork_drift.go`); `backend_windows` in `tools/tillr-drain/internal/policy/quota_window.go` (`RecordBackendWindow`, `ReadBackendWindows`, `ClearBackendWindow`) carries no window generation counter; `trunk.proof.green` / `trunk.red.detected` state is scanned from `events`; and `tillr-drain` (`why.go`) and `tillr-view` (`ProjectItemState`, `boardCountsOf`) compute independent status precedence ladders.
- **Runtime invariant checks are post-hoc observers only:** `tools/tillr-drain/internal/invariants/check.go` and `tools/tillr-watch` detect broken conditions after writes commit rather than preventing undeclared transitions at write time.
- **Additional ground truth for `sm8` (`6e0c0d43342d`):** `reconcileLandedItems` / `findUnreconciledLandedItems` (`tools/tillr-drain/drain/terminal_item.go`, invoked in `reconcileBeforeAdmission` and loop pass in `tools/tillr-drain/drain/pass.go`, landed at `dfad50b5975c`) and `tillr-item state --finish-existing-landing` (`tools/tillr-item/item/terminal_evidence.go`, backed by `hasCurrentLanding` / `CurrentLanding` in `tools/tillr-item/item/current_landing.go`) already reconcile `in-queue` items that have a current, unreverted final landing receipt. However, `statepartition.ReadSnapshot` and `statepartition.ReadSnapshotForItems` (`tools/tillr/statepartition/snapshot.go`) load every `landings` row with `result = 'landed'` and `kind = 'final'` without filtering reverted (`drain.revert` / `trunk_rewrites`), reopened-past (`item.add` or `landed -> in-queue` / `reopen` / `state` after `landings.event_seq`), design-item, or conflict-answer landings, so `statepartition.Reconcile` (`tools/tillr/statepartition/reconcile.go`) still raises `FaultFinalReceiptOpen` (`invalid-tuple`) for legitimately open items that `reconcileLandedItems` skips.

## Map and traps

- **Module inventory and `definition` import boundary (`go-module-inventory` and `TestNameOnlyInOneConstantAndOnlyLifecycleConsumers` in [`tools/tillr/definition/definition_test.go`](../../tools/tillr/definition/definition_test.go)):** Never add a `go.mod`; `tools/tillr/statemachine` lives inside the existing `tools/tillr` module. `tools/tillr/statemachine` must **not** import `github.com/mschulkind-oss/tillr/definition`, and no `.go` file anywhere may contain the literal string `"git-landing"` outside `definition.GitLandingName`. Bind `definition.GitLanding()` onto `statemachine.Declaration` inside `tools/tillr-item/item` (an allowed lifecycle consumer).
- **Event contract manifest ([`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)):** Every new `event.Register` kind (such as `statemachine.transition.refused` or machine transition kinds) must be added in sorted order to its owning provider slice in `tools/tillr/eventcontract/contract.json` so provider pin tests and `tillr-watch` rule checks pass.
- **Drain architecture limits (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/` (`drainAllowlist`). Place new drain packages under `tools/tillr-drain/internal/<pkg>` with an integer `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`, keep any `*_bridge.go` or `*_aliases.go` file in `drain/` to `<= 10` lines, and add zero fields or mutexes to `struct Loop` (`maxLoopFields = 159`, `maxLoopMutexes = 26`).
- **Coexistence with [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) and `D-VO18` ([`tillr-vocabulary.md`](./tillr-vocabulary.md#decision-ledger)):** In `sm4`, register `landings.kind` using the identical `store.RegisterColumn(Utility, "landings", "kind", "TEXT NOT NULL DEFAULT 'final'")` (`KindFinal = "final"`, `KindEarly = "early"`) contract as `el1` in [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) so either task landing first composes cleanly. In `sm1` and `sm3`, mark `Lane` state `free` (and `landing_claims` settlement) reclaimable in `Declaration` so `BEFORE DELETE` triggers permit idle ended-item lease deletion (`ended_item_lane.go`) while aborting `DELETE` on active or retained states.
- **Keep [`tillr-state-machines.md`](./tillr-state-machines.md) untouched in `sm1` through `sm6`:** Editing [`tillr-state-machines.md`](./tillr-state-machines.md) while [`OQ-TSM3`](./tillr-state-machines.md#OQ-TSM3) or [`OQ-TSM4`](./tillr-state-machines.md#OQ-TSM4) remains open changes its blob SHA and invalidates `**Design stamped at:**` (`openDesignState` in `tools/tillr-drain/drain/plan.go`). Update `Built` columns and `stage: BUILT` only in `sm7`. Every commit touching `tools/tillr*` must run `just format` and `just pack-sync`, and never add a flag table to any module `README.md` (`CheckNoFlagTable`).

## Tasks

### Task sm1: Build tools/tillr/statemachine kernel and fixture item-machine proof

Create `tools/tillr/statemachine` (pure declaration model, SQLite `CHECK` and `RAISE(ABORT)` trigger compiler, compare-and-swap transition helper, and post-rollback refusal diagnostic writer) and bind `definition.GitLanding()` to a declared `Item` machine in `tools/tillr-item/item` verified against isolated fixture stores without activating triggers on existing live stores ([Proposed contract](./tillr-state-machines.md#proposed-contract), [`D1`](./tillr-state-machines.md#D1), [`D3`](./tillr-state-machines.md#D3), [`D6`](./tillr-state-machines.md#D6), [`D9`](./tillr-state-machines.md#D9)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./statemachine -run 'TestDeclared|TestCompile|TestTransition|TestRefusal' && go -C tools/tillr test ./eventcontract -run 'Test' && go -C tools/tillr test ./definition -run '^TestNameOnlyInOneConstantAndOnlyLifecycleConsumers$' && go -C tools/tillr-item test ./item -run 'TestDeclaredItemMachine'`
- **Criteria:**
  - **c1:** `tools/tillr/statemachine` (with zero import of `github.com/mschulkind-oss/tillr/definition`) defines `Declaration`, `Edge`, `Guard`, and `RefusalError`, validates non-empty state sets, initial/terminal/reclaimable subsets, and in-vocabulary edges, and compiles deterministic SQLite DDL (`NOT NULL`, `CHECK (state IN (...))`, `BEFORE INSERT`, `BEFORE UPDATE OF <state_col>`, and `BEFORE DELETE` `RAISE(ABORT, ...)` triggers that block undeclared edges and disallow deleting non-reclaimable states).
  - **c2:** `statemachine.Transition` runs inside `*store.Tx` with compare-and-swap on `(id, state = expected_from, generation = expected_gen)`, evaluates the Go edge guard, increments `generation`, and appends the transition event in the same transaction; on an undeclared edge or failed guard, the transaction rolls back leaving the row untouched, appends `statemachine.transition.refused` (registered in `tools/tillr/event` and `tools/tillr/eventcontract/contract.json`) in a separate diagnostic write, and returns `*RefusalError`.
  - **c3:** `DeclaredItemMachine(d definition.Definition)` in `tools/tillr-item/item` derives the `Item` declaration from `definition.GitLanding()` without typing `"git-landing"`, and `TestDeclaredItemMachineRejectsUndeclaredSQLMove` proves Go-to-SQLite edge parity across all `(from, to)` pairs in `d.States × d.States`, rejects unknown labels, undeclared SQL `UPDATE`s, and `DELETE`+reinsert transitions via `RAISE(ABORT)`, and leaves live `items` stores unmigrated until `sm7`; `just format` and `just pack-sync` leave zero drift.

### Task sm2: Add read-only cross-table reconciler and shared snapshot partition in shadow mode

Create `tools/tillr-drain/internal/statepartition` (with an integer `// tillr-arch:` header in `doc.go` and zero new fields on `struct Loop`) implementing the read-only cross-table tuple reconciler and snapshot partition that keeps lifecycle facts and recorded reasons separate from the five-bucket operator projection, and shadow it in `tillr-drain` and `tillr-view` without halting admission ([The reconciler and the shared snapshot partition](./tillr-state-machines.md#the-reconciler-and-the-shared-snapshot-partition), [`D2`](./tillr-state-machines.md#D2), [`D3`](./tillr-state-machines.md#D3), [`D7`](./tillr-state-machines.md#D7)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/statepartition -run 'TestReconcile|TestPartition' && go -C tools/tillr-view test . -run 'TestShadowStatePartition'`
- **Criteria:**
  - **c1:** `ReconcileSnapshot` in `tools/tillr-drain/internal/statepartition` reads one consistent SQLite snapshot without mutating rows and flags contradictory cross-table tuples (`blocked` or `paused` item with an active `running` attempt or `leased` checkout, `landed` item lacking a `final` landed receipt, `final` landed receipt on a non-terminal open/running item, and `active` revision-bound hold violated by a newer `running` attempt) while passing legitimate in-flight transitions (worker running, candidate awaiting `verify`, `early` landing on an open item, and restart examination).
  - **c2:** `PartitionSnapshot` preserves terminal, running and settling lifecycle facts separately. Each other unfinished item projects to exactly one operator bucket (`ready`, `waiting`, `deferred`, `needs-owner`, `faulted`) with its structured reason and evidence reference. An invalid tuple projects as `faulted`, not a separate display bucket.
  - **c3:** `tillr-drain` pass observation and `tillr-view` shadow-evaluate `PartitionSnapshot` and emit structured mismatch diagnostics (registered in `contract.json`) without changing dispatch admission or blocking queue progress; `TestArchitecture` passes and `just pack-sync` is clean.

### Task sm3: Unify Run and Lane worktree-lease transitions under epoch guards

Declare the `Run` (`staged`, `running`, `stopping`, `succeeded`, `failed`, `interrupted`, `cancelled`) and `Lane` (`free`, `leased`, `retaining-candidate`, `examining`, `preserved`, `reclaiming`) machines and route run and worktree-lease state mutations across `tools/tillr-run/run` and `tools/tillr-drain` through epoch-guarded transactional transitions ([The eight machines](./tillr-state-machines.md#the-eight-machines), [`D2`](./tillr-state-machines.md#D2), [`D5`](./tillr-state-machines.md#D5), [`D6`](./tillr-state-machines.md#D6)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-run test ./run -run 'TestLeaseEpoch|TestRunMachine|TestClaimLease' && go -C tools/tillr-drain test ./internal/procguard/... ./drain -run 'TestEndedItemLane|TestHeldLane|TestRestartExamination'`
- **Criteria:**
  - **c1:** `lanes` and `runs` add monotonic `lease_epoch` / `generation` and explicit retention-state columns via `store.RegisterColumn` (keeping existing stores readable without installing SQLite triggers yet), and `tools/tillr-run/run` exposes declared `Run` and `Lane` transition writers that atomically increment `lease_epoch` on `free -> leased` and check `(lane_id, lease_epoch)` on every settlement, retention (`retaining-candidate`, `examining`, `preserved`), or release move.
  - **c2:** Direct `UPDATE lanes` / `INSERT INTO lanes` sites in `tools/tillr-run/run` (`apply.go`, `lease.go`) and `tools/tillr-drain` (`internal/procguard/orphan.go`, `internal/runhistory/build_readers.go`, `drain/pass.go`, `drain/loop.go`, `drain/recovery.go`, `drain/held_lane.go`, `drain/restart_examination.go`, `drain/comments.go`, `drain/designer.go`, `drain/judge_landing.go`, `drain/settle_judge.go`, `drain/worker_gate.go`, `drain/retry_supersede.go`, `drain/item_fault.go`, `drain/unlaunched_claim.go`) route through the declared transition writers, and `ended_item_lane.go` transitions an ended item's idle row through `reclaiming -> free` before `DELETE` (`D-VO18` in [`tillr-vocabulary.md`](./tillr-vocabulary.md#decision-ledger)).
  - **c3:** Unit tests prove a late worker exit or orphan reaper carrying a stale `lease_epoch` is refused with `RefusalError` without clobbering a newer run's lease, and interrupted launch/reap transitions settle `Run` and `Lane` atomically in one transaction; `TestArchitecture` passes and `just pack-sync` is clean.

### Task sm4: Introduce Candidate and scoped Landing machines with revision-bound receipts

Declare the `Candidate` (`captured`, `checking`, `awaiting-evidence`, `eligible`, `rejected`, `publishing`, `published`, `superseded`) and `Landing` (`prepared`, `publishing`, `recorded`, `abandoned`) machines across `tools/tillr-land/land`, `tools/tillr-item/item`, and `tools/tillr-drain`, enforcing `final` vs `early` landing scope ([`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2), [`D4`](./tillr-state-machines.md#D4)) and crash-safe receipt recovery. Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-land test ./land -run 'TestCandidateMachine|TestLandingMachine|TestCrashAfterGitUpdate' && go -C tools/tillr-item test ./item -run 'TestTerminalEvidence|TestDeclaredItemMachine'`
- **Criteria:**
  - **c1:** `tools/tillr-land/land` registers a new `candidate_records` table keyed by `(item_id, base_sha, tree_sha, kind)` (leaving retired `candidates` and `landing_attempts` untouched as read-only history per [`D4`](./tillr-state-machines.md#D4)) and ensures `landings.kind` (`'final'` | `'early'`, via `store.RegisterColumn(Utility, "landings", "kind", "TEXT NOT NULL DEFAULT 'final'")` compatible with `el1` in [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md)) scopes every candidate and landing.
  - **c2:** `Candidate` refuses `checking -> eligible` for a `final` deliverable when a revision-bound gate or `verify` verdict is missing, moving to `awaiting-evidence` while keeping `Lane` in `retaining-candidate`, and marks older candidates on the same item and kind `superseded` when a newer `(base_sha, tree_sha)` is captured.
  - **c3:** `Landing` records `prepared -> publishing` (`landing_claims`) before updating Git refs, settles `publishing -> recorded` (`landings`) or `publishing -> abandoned` idempotently on startup recovery after a simulated crash between the Git ref move and the SQLite receipt, and ensures `early` landings leave the item unclosed while `Item -> landed` requires a `final` `recorded` receipt ([`OQ-TSM2`](./tillr-state-machines.md#OQ-TSM2)); `TestArchitecture` passes and `just pack-sync` is clean.

### Task sm5: Introduce Hold, Trunk proof, and Backend closure machines and cut over why and tillr-view

Declare the `Hold` (`active`, `cleared`, `superseded`), `Trunk proof` (`unproved`, `proving`, `proved`, `failed`), and `Backend closure` (`open`, `closed`) machines, wire live `Item` transition writers to abolish external `UPDATE items` mutations, and switch `tillr drain why`, `tillr-view`, and remedy guards onto the shared snapshot partition ([The eight machines](./tillr-state-machines.md#the-eight-machines), [`OQ-TSM1`](./tillr-state-machines.md#OQ-TSM1), [`D3`](./tillr-state-machines.md#D3), [`D5`](./tillr-state-machines.md#D5)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'TestBackendClosure|TestQuotaWindow' && go -C tools/tillr-drain test ./internal/statepartition/... ./drain -run 'TestWhyUsesSharedPartition|TestTrunkProofMachine|TestHoldMachine' && go -C tools/tillr-view test . -run 'TestSharedPartitionProjection'`
- **Criteria:**
  - **c1:** `Backend closure` in `tools/tillr-drain/internal/policy/quota_window.go` adds `window_gen` via `store.RegisterColumn` so `closed -> open` timer expiry and probe clears refuse stale `window_gen` values, and `Trunk proof` stores `(trunk_sha, proof_epoch, state)` so `trunk-red` holds clear deterministically when a descendant tip reaches `proved`.
  - **c2:** `Hold` records typed causes, authorized movers, and revision/input release predicates (enforcing changed-input digest guards on repeated refusals and conflicts with no per-item `allowed_paths` widening per [`OQ-TSM1`](./tillr-state-machines.md#OQ-TSM1)), and remaining direct `UPDATE items` sites in `tools/tillr-drain/drain/` route through `tools/tillr-item/item`.
  - **c3:** `tillr drain why`, `tillr-view` (`ProjectItemState` in `serveread.go`, `boardCountsOf` in `counts.go`), and operator remedy preconditions read `statepartition.PartitionSnapshot` as their single source of status buckets, eliminating shadow mismatches; `TestArchitecture` passes and `just pack-sync` is clean.

### Task sm6: Promote reconciler faults to admission and publication refusal

Wire `statepartition.ReconcileSnapshot` into `tillr-drain` admission and `tillr-land` publication preflight using the fault-isolation scope settled by [`OQ-TSM3`](./tillr-state-machines.md#OQ-TSM3) ([The reconciler and the shared snapshot partition](./tillr-state-machines.md#the-reconciler-and-the-shared-snapshot-partition), [`D7`](./tillr-state-machines.md#D7), [`OQ-TSM3`](./tillr-state-machines.md#OQ-TSM3)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm5
- **Waits on questions:**
  - [`docs/design/tillr-state-machines.md#OQ-TSM3`](./tillr-state-machines.md#OQ-TSM3) - chooses whether a reconciliation fault stops all admission and publication globally across the queue (Option A) or quarantines the faulty item subgraph and lets proven-independent items continue (Option B).
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/statepartition/... ./drain -run 'TestReconcilerAdmissionRefusal'`
- **Criteria:**
  - **c1:** Before admitting new runs and after startup landing recovery, `tillr-drain` and `tillr-land` evaluate `ReconcileSnapshot`, emit a structured reconciliation fault event (registered in `contract.json`), never mutate rows or kill live workers, and enforce the exact blast-radius rule ruled in [`OQ-TSM3`](./tillr-state-machines.md#OQ-TSM3).
  - **c2:** Fixture tests cover both a per-item cross-table contradiction and a shared-state (`Trunk proof` / `Backend closure` / cross-item lease) contradiction, proving that in-flight workers settle cleanly while disallowed admissions and publications are refused until cleared; `TestArchitecture` passes and `just pack-sync` is clean.

### Task sm7: Ship store adjudication dry-run/apply, activate SQLite triggers, and retire legacy paths

Add explicit per-machine adjudication (`dry-run` and snapshot-checked `apply`) to `tools/tillr-store`, install the generated `CHECK` and `RAISE(ABORT)` triggers on activated stores under [`OQ-TSM4`](./tillr-state-machines.md#OQ-TSM4), align `tools/tillr/definition/landing.json` and `tools/tillr-item/item/lifecycle_policy.go` so `resolved-elsewhere -> in-queue` is declared and Go carries no `lc.Allows` bypass ([`D10`](./tillr-state-machines.md#D10)), remove superseded fallback readers and writers, and mark [`tillr-state-machines.md`](./tillr-state-machines.md) and this plan `stage: BUILT` ([Proposed contract](./tillr-state-machines.md#proposed-contract), [`D6`](./tillr-state-machines.md#D6), [`D8`](./tillr-state-machines.md#D8), [`D10`](./tillr-state-machines.md#D10), [`OQ-TSM4`](./tillr-state-machines.md#OQ-TSM4)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm6
- **Waits on questions:**
  - [`docs/design/tillr-state-machines.md#OQ-TSM4`](./tillr-state-machines.md#OQ-TSM4) - chooses whether `apply` refuses activation until every unmapped existing row is adjudicated (Option A) or exports and quarantines unmapped rows read-only with no dispatch rights while activating triggers for clean rows (Option B).
- **Verify:** `go -C tools/tillr-store test . -run 'TestMachineAdjudication|TestMachineActivation' && go -C tools/tillr test ./definition -run '^TestGitLandingLiteralValues$' && go -C tools/tillr-item test . -run '^TestTerminalStateMoves$' && go -C tools/tillr-item test ./item -run 'TestDeclaredItemMachineRejectsUndeclaredSQLMove|TestReopenFinishedDesignItemsAndWithdrawVerdicts' && go -C tools/tillr test ./tillrdocs -run 'Test' && go -C tools/tillr-item test ./item -run '^TestSyncOverThisRepositorysDocuments$' && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** `tillr-store` exposes machine adjudication `dry-run` (reporting every existing row's mapped state or unmapped column tuple with evidence) and `apply` (verifying the inspected store snapshot has not changed, recording adjudications, handling unmapped rows per [`OQ-TSM4`](./tillr-state-machines.md#OQ-TSM4), and installing `statemachine.CompileSQLiteDDL` triggers per machine), while fresh stores install all eight machines' triggers at creation. Per [`D10`](./tillr-state-machines.md#D10), declare `{"from": "resolved-elsewhere", "to": "in-queue"}` in `tools/tillr/definition/landing.json`, remove the `receipt.reopenFinished` bypass of `!lc.Allows(from, to)` in `tools/tillr-item/item/lifecycle_policy.go` (`checkMove`) while keeping `receipt.reopenFinished` in `tools/tillr-item/item/state.go` only for `checkClosedTransition`, and update `tools/tillr/definition/definition_test.go` (`TestGitLandingLiteralValues`), `tools/tillr/definition/README.md`, and `tools/tillr-item/terminal_state_test.go` (`TestTerminalStateMoves`, expecting `transition-reason-missing` on receiptless `resolved-elsewhere -> in-queue`, matching `landed -> in-queue`, while keeping `state-terminal` for all other moves and `TestTerminalApplyChanges`) so `TestDeclaredItemMachineRejectsUndeclaredSQLMove` and `TestReopenFinishedDesignItemsAndWithdrawVerdicts` pass with `items_sm_update` active on fresh stores.
  - **c2:** Replay, rollback, and raw-SQL `RAISE(ABORT)` tests pass across all eight activated machines while keeping pre-activation historical `landings`, `candidates`, and `landing_attempts` receipts readable without dispatch rights, and superseded fallback writers/readers are removed.
  - **c3:** `tools/tillr-store/README.md` names the new adjudication face without adding a flag table (keeping the shared `Known gaps` callout intact across all eight module READMEs), and [`tillr-state-machines.md`](./tillr-state-machines.md) and `tillr-state-machines-plan.md` update their `Built` status and advance to `stage: BUILT` (`status: implemented`); `just format` and `just pack-sync` leave zero drift.

### Task sm8: Filter non-current final receipts out of FaultFinalReceiptOpen in tools/tillr/statepartition

Update [`tools/tillr/statepartition/snapshot.go`](../../tools/tillr/statepartition/snapshot.go), [`tools/tillr/statepartition/reconcile.go`](../../tools/tillr/statepartition/reconcile.go), and unit tests in [`tools/tillr/statepartition/`](../../tools/tillr/statepartition/) per [The reconciler and the shared snapshot partition](./tillr-state-machines.md#the-reconciler-and-the-shared-snapshot-partition) ([`D11`](./tillr-state-machines.md#D11)) while keeping `statepartition.Reconcile` strictly read-only ([`D7`](./tillr-state-machines.md#D7)):

1. In both `ReadSnapshot` and `ReadSnapshotForItems` (`tools/tillr/statepartition/snapshot.go`), align `FaultFinalReceiptOpen` eligibility with current unreverted final receipts so reverted final landings (`drain.revert` events with `result = 'reverted'`, following `trunk_rewrites` aliases), final landings superseded by a later `item.add` or explicit `landed -> in-queue` / `reopen` / `state` transition (`seq > landings.event_seq`), design-item landings, and conflict-answer landings (`item.conflict` `design_run_id`) do not trigger `FaultFinalReceiptOpen` on open items, while preserving minimal-schema fallback for fixture tests lacking `events`, `trunk_rewrites`, or `items.kind` / `intake_source` columns.
2. Preserve `FaultFinalReceiptOpen` for genuinely unreconciled open items carrying a current, unreverted final landing receipt (which `reconcileLandedItems` in `tools/tillr-drain/drain/terminal_item.go` and `tillr-item state --finish-existing-landing` in `tools/tillr-item/item/terminal_evidence.go` cleanly settle to `landed`) and preserve `FaultLandedNoReceipt` for `landed` items lacking a final receipt.
3. Add deterministic unit tests in `tools/tillr/statepartition/` covering both `ReadSnapshot` and `ReadSnapshotForItems` across reverted landings (including `trunk_rewrites` aliases), reopened-past landings, design-item landings, conflict-answer landings, minimal-schema stores, and genuine unreconciled final receipts, then return [`tillr-state-machines.md`](./tillr-state-machines.md) and `tillr-state-machines-plan.md` to `stage: BUILT` (`status: implemented`), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** sm7
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./statepartition -run 'TestReconcile|TestReadSnapshot|TestPartition' && go -C tools/tillr-drain test ./drain -run 'TestReconcileLanded' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `statepartition.ReadSnapshot`, `statepartition.ReadSnapshotForItems`, and `statepartition.Reconcile` (`tools/tillr/statepartition/snapshot.go`, `reconcile.go`) remain strictly read-only ([`D7`](./tillr-state-machines.md#D7)) and do not emit `FaultFinalReceiptOpen` (`invalid-tuple`) for reverted (`drain.revert` / `trunk_rewrites`), reopened-past (`item.add` or `landed -> in-queue` / `reopen` / `state` after `landings.event_seq`), design-item, or conflict-answer final receipts, while retaining minimal-schema fallback for fixture tests.
  - **c2:** Genuine unreconciled `in-queue` items with a current, unreverted final landing receipt still emit `FaultFinalReceiptOpen` when un-reconciled and reconcile cleanly to `landed` via `reconcileLandedItems` (`tools/tillr-drain/drain/terminal_item.go`) and `tillr-item state --finish-existing-landing` (`tools/tillr-item/item/terminal_evidence.go`).
  - **c3:** Unit tests in `tools/tillr/statepartition/` cover every filtered and unfiltered receipt case across both `ReadSnapshot` and `ReadSnapshotForItems`; [`tillr-state-machines.md`](./tillr-state-machines.md) and `tillr-state-machines-plan.md` return to `stage: BUILT` (`status: implemented`); `just format` and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.
