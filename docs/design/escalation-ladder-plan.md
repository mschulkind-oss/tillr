---
title: "The escalation ladder — implementation plan (unified ladder and executable handler map)"
status: accepted
stage: DECIDED
updated: 2026-12-05
planning-actions: none
depends-on:
  - escalation-ladder.md
summary: "Surveyed at commit e243d6e86623: builds the unified escalation ladder (worker -> designer -> whale if active/available -> owner) with waiting_on='whale' distinct from waiting_on='owner', migrates all 19 WaitingOn='owner' sites in tools/tillr-drain/drain/ (plus 2 in internal/amendment/), binds every non-terminal item, conflict, and hold state to a live registered executable handler, and enforces the anti-prose-mover invariant in CI across five single-commit build slices (ecl1 through ecl5) with zero open-question waits."
---

# The escalation ladder — implementation plan

**Design:** [`escalation-ladder.md`](./escalation-ladder.md)
**Tree surveyed at:** `e243d6e86623` (2026-12-04)

Standing owner rulings — originally the 2026-12-04 ladder ruling (whose direct `owner` conflict/obstacle rung was later superseded on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), retiring `conflict-owner` and `obstacle-owner` while keeping the executable-handler invariant) and [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) — governed this build track. [`D15`](./escalation-ladder.md#D15) through [`D19`](./escalation-ladder.md#D19) and the task boundaries, package paths, registry shapes, and cancellation reconciliation below are the designer's engineering decisions, which the owner may overturn. All five tasks (`ecl1` through `ecl5`) have landed on `main` and are retired from active dispatch via `Cancelled by ruling:` on 2026-12-20 so `tillr-item sync` closes their task rows cleanly ahead of plan-file removal (the separate `D1`–`D14` / [`OQ-ECL1`](./escalation-ladder.md#open-questions) policy-ledger track was never part of this plan).

## Ground truth on HEAD (`e243d6e86623`)

- **No `whale` conflict status or `conflict-whale` hold reason exists:** `rg -n '"conflict-whale"' tools/` returns nothing; [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`RecordConflict`) accepts only `"raised"`, `"awaiting"`, `"owner"`, `"question"`, `"answered"`, and `"closed"`.
- **19 production `WaitingOn = "owner"` sites span 6 files in `tools/tillr-drain/drain/` (plus 2 in `internal/amendment/`):** `blocked.go` (7 `Status = "owner"` + 1 `Status = "question"`), `repeated_ending.go` (4), `loop.go` (3), `document_prerequisite.go` (2), `design_repeat.go` (1), `owner_question.go` (1 `Status = "question"`), plus `internal/amendment/left_undone.go` (1) and `internal/amendment/settle.go` (1).
- **Prose-only movers are unchecked:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) defines `type Rule struct{ Class, Where, Mover string }` across 160 hold reasons ([`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt)), and `TestContractEveryHoldReasonHasARule` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) verifies only `rule.Mover != ""`.

## Map and traps

- **Drain architecture limits (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/` (`drainAllowlist`). Place new escalation and handler-registry code in `tools/tillr-drain/internal/escalation` with an integer `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`, keep any `*_bridge.go` or `*_aliases.go` forwarding file in `drain/` to `<= 10` lines per wrapper, and add zero fields or mutexes to `struct Loop` (`maxLoopFields = 159`, `maxLoopMutexes = 26`).
- **Definition import boundary (`TestNameOnlyInOneConstantAndOnlyLifecycleConsumers` in [`tools/tillr/definition/definition_test.go`](../../tools/tillr/definition/definition_test.go)):** Never type the literal `"git-landing"` outside `definition.GitLandingName`; read item states through `definition.GitLanding()` inside allowed lifecycle consumers.
- **Contract snapshots (`tools/tillr-drain/contract_test.go`):** Changing `holdrules.Rule`, adding `conflict-whale`, or adding `whale` to `mover-owners.txt` requires regenerating `tools/tillr-drain/contract/holds/hold-rules.json`, `tools/tillr-drain/contract/names/hold-reasons.txt`, and `tools/tillr-drain/contract/names/mover-owners.txt` via `TILLR_CONTRACT_UPDATE=1` and updating every listed consumer (`tools/tillr-view`, `tools/tillr-drain/drain/why.go`) in the same commit.
- **Formatting and pack mirror:** Every commit touching `tools/tillr*` must run `just format` (after `git add`) and `just pack-sync`, committing the synced pack mirror in the same commit.

## Tasks

### Task ecl1: Add `waiting_on = "whale"`, `conflict-whale`, and `internal/escalation` router

Extend `tools/tillr-item/item/conflict.go` with conflict status `"whale"` (`WaitingOn = "whale"`), add `ReasonConflictWhale = "conflict-whale"` to `tools/tillr-drain/internal/drainmodel` and `tools/tillr-drain/holdrules`, and create `tools/tillr-drain/internal/escalation` implementing `WhaleActive` (reading `foreground_delivery`) and `RouteEscalation` (`worker -> designer -> whale (if active/available) -> owner`) plus `conflictDecision` / `why.go` / `tillr-view` rendering ([Section 3.3](./escalation-ladder.md#33-unified-operational-escalation-ladder-d15), [`D15`](./escalation-ladder.md#D15)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Cancelled by ruling:** `docs/design/escalation-ladder.md#D15` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `ecl1` already landed on `main` (`tools/tillr-drain/internal/escalation/whale.go`, `"whale"` conflict status in `tools/tillr-item/item/conflict.go`, and `ReasonConflictWhale` in `tools/tillr-drain/internal/drainmodel/constants.go`; the direct `owner` conflict/obstacle rung was later superseded on 2026-12-19 under [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'TestRecordConflict' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/escalation -run 'TestRouteEscalation|TestWhaleActive' && go -C tools/tillr-drain test ./drain -run 'TestConflictDecision|TestWhy' && go -C tools/tillr-view test . -run 'TestWaiting'`
- **Criteria:**
  - **c1:** `item.RecordConflict` accepts `Status = "whale"` with `WaitingOn = "whale"` (transitioning the item to `blocked` and owning the wait in `ownsWait`), distinct from `Status = "owner"` / `WaitingOn = "owner"`.
  - **c2:** `tools/tillr-drain/internal/escalation` (with an integer `// tillr-arch:` header in `doc.go` and zero new `struct Loop` fields) provides `WhaleActive(ctx, storePath)` reading `foreground_delivery` and `RouteEscalation(in)` that routes non-owner-only escalations to `Status = "whale", WaitingOn = "whale", Mover = "whale"` when a whale is active and falls through cleanly to `Status = "owner", WaitingOn = "owner", Mover = "owner"` when no whale is active.
  - **c3:** `conflictDecision`, `why.go`, `holdrules.Rules` (`conflict-whale`), and `tools/tillr-view` render `conflict-whale` distinctly from `conflict-owner`, and `drain:whaleBoundPromote` promotes whale-held conflicts to `owner` after `whale_escalation_bound` (`30m`) of zero progress; `TestArchitecture`, `just format`, and `just pack-sync` pass cleanly.

### Task ecl2: Migrate all 19 `WaitingOn = "owner"` sites in `drain/` (plus 2 in `internal/amendment/`) and add AST guard

Migrate every site listed in [Section 5.4](./escalation-ladder.md#54-migration-of-all-19-waitingon--owner-sites-in-toolstillr-draindrain-plus-2-in-internalamendment-d16) across `blocked.go` (8), `repeated_ending.go` (4), `loop.go` (3), `document_prerequisite.go` (2), `design_repeat.go` (1), `owner_question.go` (1), `internal/amendment/left_undone.go` (1), and `internal/amendment/settle.go` (1) onto `escalation.RouteEscalation` or the narrow owner-only exceptions, and add `TestNoUnapprovedDirectOwnerWaitingOn` in `tools/tillr-drain/contract_test.go` ([`D16`](./escalation-ladder.md#D16), [`D19`](./escalation-ladder.md#D19)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ecl1
- **Cancelled by ruling:** `docs/design/escalation-ladder.md#D16` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `ecl2` already landed on `main` (`RouteEscalation` wired across `tools/tillr-drain/drain/` and `TestNoUnapprovedDirectOwnerWaitingOn` in `tools/tillr-drain/contract_test.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$|^TestNoUnapprovedDirectOwnerWaitingOn$' && go -C tools/tillr-drain test ./drain -run 'TestReportedBlock|TestRepeatedEnding|TestDesignRepeat|TestTriageDecision|TestOwnerQuestion' && go -C tools/tillr-drain test ./internal/amendment -run 'TestMarkLeftUndoneOwner|TestMarkCallOwner'`
- **Criteria:**
  - **c1:** All 19 production `WaitingOn = "owner"` sites in `tools/tillr-drain/drain/` match the migration/retention table in [Section 5.4](./escalation-ladder.md#54-migration-of-all-19-waitingon--owner-sites-in-toolstillr-draindrain-plus-2-in-internalamendment-d16): non-owner operational, repeat, triage, and blockless-item paths route along `designer -> whale (if active) -> owner` using `waiting_on = "whale"`, while only the narrow owner-only exceptions retain direct `waiting_on = "owner"`.
  - **c2:** `MarkLeftUndoneOwner` (`internal/amendment/left_undone.go`) and `MarkCallOwner` (`internal/amendment/settle.go`) normalize `Status` to `"owner"` alongside `WaitingOn = "owner"`.
  - **c3:** `TestNoUnapprovedDirectOwnerWaitingOn` AST-scans all non-test `.go` files under `tools/tillr-drain/` and fails if any assignment sets `WaitingOn` to `"owner"` outside the explicitly allowlisted narrow owner-only helpers and `RouteEscalation`'s no-whale fallback.

### Task ecl3: Add structured `HandlerKind`/`HandlerID` on `holdrules.Rule` and live handler registries

Extend `holdrules.Rule` with `HandlerKind` (`drain`, `worker`, `designer`, `whale`, `owner`, `history`) and `HandlerID`, populate all 161 hold reasons per [Section 13.3](./escalation-ladder.md#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale), wire live `LoopHandlerRegistry`, `SeatHandlerRegistry`, `ItemStateHandlers`, and `ConflictStateHandlers` in `tools/tillr-drain`, and replace dead-end prose-only `drain;` movers (including `boundary-scope-escape` + `SPLIT-ANSWER: no-split` escalation) with live executable handlers ([Section 14.1](./escalation-ladder.md#141-structured-handler-fields-on-holdrulesrule-d17), [Section 14.2](./escalation-ladder.md#142-live-handler-registries-in-tillr-drain-d18), [`D17`](./escalation-ladder.md#D17), [`D18`](./escalation-ladder.md#D18)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ecl2
- **Cancelled by ruling:** `docs/design/escalation-ladder.md#D17` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `ecl3` already landed on `main` (structured `HandlerKind`/`HandlerID` on `holdrules.Rule` in `tools/tillr-drain/holdrules/holdrules.go` and live handler registries in `tools/tillr-drain/drain/why.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./holdrules -run 'Test' && go -C tools/tillr-drain test ./drain -run 'TestLoopHandlerRegistry|TestBoundaryScopeEscapeNoSplit'`
- **Criteria:**
  - **c1:** `holdrules.Rule` carries closed `HandlerKind` and non-empty `HandlerID` for every one of the 161 hold reasons (`160` existing + `conflict-whale`), matching [Section 13.3](./escalation-ladder.md#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale).
  - **c2:** `drain.LoopHandlerRegistry()`, `drain.SeatHandlerRegistry()`, `drain.ItemStateHandlers()`, and `drain.ConflictStateHandlers()` bind every `drain:*` and `seat:*` `HandlerID` directly to live executable transition functions/dispatchers in `tillr-drain loop` (with zero nil entries and zero new fields on `struct Loop`).
  - **c3:** `boundary-scope-escape` with `SPLIT-ANSWER: no-split` routes through the unified ladder (`designer -> whale (if active) -> owner`) rather than landing on an unhandled prose mover, proved by a targeted regression test.

### Task ecl4: Enforce `TestContractEveryNonTerminalStateHasExecutableHandler` and sync contract artifacts

Reclassify `node-answer-unread` from `HandlerHistory` (`"retired"`) to `HandlerWhale` (`"rung:whale"`) in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and update `TestHandlerKindCountsMatchTheDesignTable` in [`tools/tillr-drain/holdrules/holdrules_test.go`](../../tools/tillr-drain/holdrules/holdrules_test.go) (`HandlerWhale: 46`, `HandlerHistory: 0`, asserting `Rules["node-answer-unread"]` uses `HandlerWhale` / `"rung:whale"`), because `commandNodeHold` -> `unreadAnswerHold` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) is a live production writer of `ReasonNodeAnswerUnread`. Add `TestContractEveryNonTerminalStateHasExecutableHandler` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) covering all non-terminal item states, conflict states, and hold reasons, banning prose-only `drain;` movers, and AST-verifying zero live writers for `HandlerHistory` entries (with a negative-control subtest proving the scanner catches a live writer such as `ReasonNodeAnswerUnread`); regenerate `contract/holds/hold-rules.json` (with `handler_kind` and `handler_id`), `contract/names/hold-reasons.txt`, and `contract/names/mover-owners.txt` ([Section 14.3](./escalation-ladder.md#143-contract-and-ast-tests-in-ci-d19), [`D17`](./escalation-ladder.md#D17), [`D19`](./escalation-ladder.md#D19)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ecl3
- **Cancelled by ruling:** `docs/design/escalation-ladder.md#D19` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `ecl4` already landed on `main` (`TestContractEveryNonTerminalStateHasExecutableHandler` in `tools/tillr-drain/contract_test.go` and `node-answer-unread` reclassified).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./holdrules -run '^TestHandlerKindCountsMatchTheDesignTable$|^TestEveryRuleCarriesAClosedHandler$' && go -C tools/tillr-drain test . -run '^TestContract|^TestArchitecture$' && go -C tools/tillr-view test . -run 'TestHoldRules'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/holdrules/holdrules.go` classifies `node-answer-unread` as `HandlerWhale` / `"rung:whale"` (with `TestHandlerKindCountsMatchTheDesignTable` in `tools/tillr-drain/holdrules/holdrules_test.go` updated to `HandlerWhale: 46, HandlerHistory: 0`), and `TestContractEveryNonTerminalStateHasExecutableHandler` asserts every non-terminal item state (`definition.GitLanding()`), every non-terminal conflict status (`item.Conflict`), and every hold reason in `holdrules.Rules` maps to a registered live executable handler, refuses any `"drain;"` prose mover lacking a registered non-nil `LoopHandlerRegistry` function, and fails if any production `.go` file in `tools/tillr-drain/` emits a `HandlerHistory` reason (proved with a negative-control subtest).
  - **c2:** `tools/tillr-drain/contract/holds/hold-rules.json` serializes `handler_kind` and `handler_id` for every hold reason in `holdrules.Rules`, `tools/tillr-drain/contract/names/mover-owners.txt` includes `whale`, and `tools/tillr-view` reads the updated contract cleanly.
  - **c3:** `TestHandlerKindCountsMatchTheDesignTable`, `TestEveryRuleCarriesAClosedHandler`, `TestContract*`, `TestArchitecture`, `just format`, and `just pack-sync` pass cleanly.

### Task ecl5: Scripted end-to-end verification of the unified escalation ladder

Add scripted fake integration tests under `tools/tillr-drain/drain/` (landed in `1ad8ed54` at `tools/tillr-drain/drain/unified_escalation_ladder_test.go`) proving the unified escalation ladder flows ([Operating rulings §3.5](../reference/operating-rulings.md#35-fake-driven-testing-and-native-backend-boundaries); note that the 2026-12-19 update to [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) later superseded the direct `owner` conflict/obstacle rung). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ecl4
- **Cancelled by ruling:** `docs/design/escalation-ladder.md#D15` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `ecl5` already landed on `main` in `1ad8ed54` (`tools/tillr-drain/drain/unified_escalation_ladder_test.go`, later updated for the 2026-12-19 retirement of `conflict-owner` and `obstacle-owner` in `7382f964` and `d73ae026`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestUnifiedEscalationLadder'`
- **Criteria:**
  - **c1:** Scripted fake test proves a non-owner repeated/unanswered conflict escalates `worker -> designer -> whale` (`waiting_on = "whale"`, `conflict-whale`, `operator-session` wake) when `foreground_delivery` shows an active whale, and never lands on `conflict-owner`.
  - **c2:** Scripted fake test proves the same escalation falls through directly to `waiting_on = "owner"` (`conflict-owner`) when no whale is active, and promotes `whale -> owner` when the `30m` zero-progress bound expires.
  - **c3:** Scripted fake test proves narrow owner-only exceptions (`OBSTACLE: access`, design-published Vantage `question`, and design-emitted `NEXT-ACTOR: owner`) route directly to `waiting_on = "owner"` even when a whale is active.
