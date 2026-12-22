---
title: "External origin-commit lifecycles - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - external-origin-commit-lifecycles.md
summary: "Six build slices (eoc1 through eoc6) implementing the origin reconciliation pass. eoc1 is built; the remaining slices add the [hooks] on_external_land setting, origin_reconcile_cursor and pure matcher, the drain pass with settlement and per-batch trunk actions, and tillr-view observability."
vantage:
  status-chip: true
---

# External origin-commit lifecycles - implementation plan

**Design:** [`external-origin-commit-lifecycles.md`](./external-origin-commit-lifecycles.md)

Every entry in the design's [Decision Ledger](./external-origin-commit-lifecycles.md#decision-ledger) (`D-EOC1` through `D-EOC6`) is settled as a designer's decision, and no open question remains, so no task below waits on a question. Tasks `eoc1` through `eoc6` build the decisions in dependency order: the two store-side extensions and the new setting first, then the pure matcher, then the drain pass that uses all three, then the read-only views. Re-audited 2026-12-22: `eoc1` is already built by `f2a8f4ac` (with broader proven-wait handling retained by `3eb4e12d`); `eoc2` through `eoc6` remain.

Two terms from the design are used throughout. An **external origin commit** is a first-parent trunk commit in `origin_reconcile_cursor.cursor_sha..HEAD` with no `landings` row whose `trunk_after` names it and whose `result` is `landed` ([design §1](./external-origin-commit-lifecycles.md#1-terms-and-current-tree-diagnosis)). The **origin reconciliation pass** is the deterministic drain pass that finds those commits and settles the items they match (same section).

## Map and traps

- **`tools/tillr-drain` architecture test:** every task that writes under `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Add no new domain `.go` file in `drain/`: put the pass's logic in `tools/tillr-drain/internal/originreconcile`, and wire it from existing `drain/` files (the trunk-observation and document-refresh call sites in `drain/pass.go`, `drain/loop.go` and `drain/idle.go`). Keep any `*_bridge.go` or `*_aliases.go` file to type aliases, re-exports and forwarding wrappers of at most 10 lines. Add no field or mutex to `struct Loop`; the pass receives its effects (git, store, settlement, hooks, roll) through an interface the `drain` package implements with existing `Loop` methods. Never raise or weaken a ceiling in that test to make a change fit.
- **Pack mirror and formatting:** every task that touches `tools/tillr*` stages new files, runs `just format`, then `just pack-sync`, and commits the [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit. Never hand-edit the mirror.
- **Hook runner signature:** `(*Loop).runLifecycleHooks(ctx, eventName, itemID, itemState, commitSHA)` in [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go) sets a fixed environment (`TILLR_HOOK_EVENT`, `TILLR_ITEM_ID`, `TILLR_ITEM_TITLE`, `TILLR_ITEM_STATE`, `TILLR_COMMIT_SHA`, `TILLR_STORE_PATH`, `TILLR_ROOT`). The design's `TILLR_LAND_ORIGIN` and `TILLR_EXTERNAL_TICKETS` need an extension that passes extra variables; existing `on_land`, `on_close` and `on_blocked` callers must keep their exact environment.
- **Never `landed`, never a synthetic receipt:** `checkTerminalEvidence` in [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go) refuses `landed` without a local `landings` row. External settlement is always `resolved-elsewhere` with `resolves_via = "commit:<sha>"` ([design §4.1](./external-origin-commit-lifecycles.md#41-item-settlement-and-run-cancellation-d-eoc1)).
- **Never push on an external pull:** no path added here may reach `submitTipPush` ([design §4.3](./external-origin-commit-lifecycles.md#43-trunk-level-post-land-actions-per-external-batch)).
- **Existing neighbor:** `settleAlreadyOnTrunk` in [`tools/tillr-drain/drain/already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go) already settles an item `resolved-elsewhere` and ends its runs with `endItemUnfinishedRunsInTx` when the lander finds the change on trunk. Reuse its settle-and-end-runs pattern; do not duplicate it.

## Tasks

### Task eoc1: Close external tickets and release waiters on commit resolutions

**Built:** Yes, by `f2a8f4ac`; `3eb4e12d` later generalized the waiter proof to valid `item:` chains and `doc:` resolutions while preserving the required `commit:` case.

Extend `tools/tillr-item` so a transition to `resolved-elsewhere` whose `resolves_via` starts with `commit:` behaves like a landing for the two consumers that looked only at `landed` ([design §4.1](./external-origin-commit-lifecycles.md#41-item-settlement-and-run-cancellation-d-eoc1) step 4 and [§4.2](./external-origin-commit-lifecycles.md#42-external-ticket-closeout-and-hooks-on_external_land-d-eoc4) step 1):

- `enqueueResolvedOnCommit` (in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), called from [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go)) enqueues, in the same transaction, one `resolved` row in `external_ticket_outbox` per active inbound `external_ticket_links` row, with `commit_sha = <sha>`, the comment ``Landed on trunk in commit `<sha>` (external origin commit).``, and the link-specific idempotency key `tillr:resolved:<bridge_name>:<link_id>:<item_id>:<external_id>:<sha>` (`ON CONFLICT(idempotency_key) DO NOTHING`). The link identity prevents multiple active inbound links from colliding.
- `LandedBlocker` in [`tools/tillr-item/item/wait_release.go`](../../tools/tillr-item/item/wait_release.go) and `releaseWaitersForBlocker` release items waiting on `item:<id>` when that item reaches `resolved-elsewhere` with a valid `commit:` resolution. The landed implementation intentionally also proves fulfilled `item:` chains and `doc:` resolutions; those are compatible supersets, not regressions.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'ResolvedElsewhere|Outbox|WaitRelease|LandedBlocker'`
- **Criteria:**
  - **c1:** Moving an item with one active inbound external ticket link to `resolved-elsewhere` with `resolves_via = commit:<sha>` writes exactly one `resolved` outbox row carrying that `commit_sha` and the link-specific key; repeating the transition writes no second row. **Built.**
  - **c2:** An item waiting on `item:<id>` is released when `<id>` moves to `resolved-elsewhere` with `commit:<sha>`; valid `doc:` and transitive fulfilled `item:` resolutions also release as the stronger proven-outcome invariant. **Built.**
  - **c3:** The `landed` path's outbox rows and wait release remain correct and the pack mirror is synchronized. **Built:** existing targeted coverage lives in `resolved_elsewhere_commit_test.go`; `f2a8f4ac` committed the mirror.

### Task eoc2: Add the `[hooks] on_external_land` setting

Extend `settings.Hooks` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) with `OnExternalLand []string`, parsed from `[hooks] on_external_land` as a string or a list of strings exactly as `on_land` is, defaulting to empty ([design §4.2](./external-origin-commit-lifecycles.md#42-external-ticket-closeout-and-hooks-on_external_land-d-eoc4) step 2). Count it wherever the other hook lists are counted (the "any hooks configured" check and the settings summary line that prints `hooks.on_land=`).

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./settings -run 'Hooks'`
- **Criteria:**
  - **c1:** `on_external_land = "x"` and `on_external_land = ["x", "y"]` both parse into `OnExternalLand`; an absent key yields an empty list; a wrong type is refused with the same error shape as `on_land`.
  - **c2:** A settings file with only `on_external_land` set reports hooks as configured, and the summary line shows its count.
  - **c3:** `just format` and `just pack-sync` pass and the mirror is committed.

### Task eoc3: Add the cursor table and the pure matcher

Add the `origin_reconcile_cursor` singleton table (`id = 1`, `cursor_sha`, `updated_at`) to [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go) as an additive `CREATE TABLE IF NOT EXISTS` ([design §2.1](./external-origin-commit-lifecycles.md#21-dedicated-cursor-table)). Create `tools/tillr-drain/internal/originreconcile` holding the pure part of [design §3](./external-origin-commit-lifecycles.md#3-deterministic-matching-and-ambiguous-overlap-d-eoc3): no store writes and no subprocesses. Given parsed external commits (sha, subject, body, trailers, changed paths), a snapshot of open items (id, title, state, `sync-plan` task id, fence and paths), and active inbound external ticket links, it returns:

- Tier-1 matches: exact, delimiter-bounded open `item_id` tokens; active inbound `external_id` tokens or a bracketed `[<external_id>]` title prefix; plan task ids only in `task <id>`, `(<id>)`, `[<id>]` or `Tillr-Task: <id>` form. An external id or task id matching two or more open items is not a Tier-1 match. One commit may match several items.
- Tier-3 candidates: a commit whose changed paths overlap an open item's fence or paths with no Tier-1 match, returned only when the batch holds at most `MaxExternalCommitsPerPass = 50` commits.
- Tier-2 attribution: for an item that document sync resolved, the latest external commit that touched its `design_doc`, `plan_doc` or roadmap path, falling back to the tip.
- A local-landing filter that removes every sha present in a given set of `landings.trunk_after` values.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/originreconcile && go -C tools/tillr-drain test ./schema/... && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Table-driven tests cover each Tier-1 form, delimiter boundaries (an id that is a prefix of another token does not match), terminal items being ignored, the ambiguous external-id and task-id downgrades, and one commit settling several items.
  - **c2:** Tests cover Tier-3 candidates, their suppression above 50 commits, Tier-2 attribution with and without a touching commit, and the local-landing filter.
  - **c3:** Opening a store that predates the table creates it without touching other tables; `TestArchitecture`, `just format` and `just pack-sync` pass and the mirror is committed.

### Task eoc4: Run the origin reconciliation pass and settle matched items

Wire the pass into `tillr-drain loop` ([design §2.2](./external-origin-commit-lifecycles.md#22-trigger-and-exclusion), [§2.3](./external-origin-commit-lifecycles.md#23-degenerate-inputs-and-failure-paths), [§4.1](./external-origin-commit-lifecycles.md#41-item-settlement-and-run-cancellation-d-eoc1) and [§5](./external-origin-commit-lifecycles.md#5-one-writer-ownership-concurrency-and-idempotency-d-eoc5)). The orchestration lives in `internal/originreconcile`; `drain/` gains only call sites and an effects adapter built from existing `Loop` methods (see [Map and traps](#map-and-traps)).

- **Trigger:** on startup after `observeTrunk`, on every pass where the trunk tip differs from `cursor_sha` (alongside `refreshDocuments`, before planning), and on idle wake after `trunkMovedSinceSync`; skipped entirely when the definition does not land (`l.nonLanding`). Serialized under `l.trunkState.Observe`.
- **Range:** bootstrap an empty cursor to the tip with one `drain.origin-cursor-initialized` event and no backfill; return with no writes when the tip equals the cursor; on a non-ancestor cursor emit `drain.origin-cursor-rewritten`, move the cursor to the tip and skip per-commit matching; otherwise list `git rev-list --first-parent --reverse <cursor>..<tip>`, drop local landings, and if none remain move the cursor and return. Use `git diff-tree --root` for parentless commits. On a git or SQLite error, log, leave the cursor, and retry next pass.
- **Settlement:** for each Tier-1 match, unless the item holds an active landing claim, move it via `item.SetStateWithReceipt` to `resolved-elsewhere` with `ResolvesVia: "commit:<full sha>"`, `By: "tillr-drain/origin-reconcile"` and the reason `external origin commit <short sha>: <subject>`; end its queued and orphaned runs with `endItemUnfinishedRunsInTx` and signal any live local worker on it to stop. Attribute Tier-2 resolutions from the same pass's document sync.
- **Events:** append `land.external-observed` (`commit_sha`, `item_id`, `match_kind`, `external_tickets`, `subject`, `changed_paths`) per settled pair and `drain.external-commit-candidate` per Tier-3 pair, each skipped when an event for that `(commit_sha, item_id)` already exists; emit `drain.origin-reconcile-truncated` above 50 external commits. Advance the cursor to the tip only after settlement and events succeed.

- **Seat:** `tricky`
- **Workflow:** `single-worker@v1`
- **After:** eoc1, eoc3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/originreconcile && go -C tools/tillr-drain test ./drain -run 'OriginReconcile' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** A fixture repository fast-forwarded with a commit naming an open item id or `()` for a linked item settles that item to `resolved-elsewhere` with `commit:<sha>` and `lifecycle_by` `tillr-drain/origin-reconcile`, ends its queued run, releases its waiting dependent, leaves a `resolved` outbox row, and records `land.external-observed`.
  - **c2:** A commit touching only an open item's fence paths leaves the item open and records one `drain.external-commit-candidate`; a commit that is a local landing settles nothing; an item with an active landing claim is skipped.
  - **c3:** The bootstrap, equal-tip, non-ancestor, over-50 and transient-error cases each behave as [design §2.3](./external-origin-commit-lifecycles.md#23-degenerate-inputs-and-failure-paths) states, and a second run of the pass after a restart writes no event, outbox row or state change.
  - **c4:** `TestArchitecture` passes with no new domain file in `drain/` and no new `struct Loop` field or mutex; `just format` and `just pack-sync` pass and the mirror is committed.

### Task eoc5: Run external-land hooks and per-batch trunk actions

Add the effects that follow a reconciled batch ([design §4.2](./external-origin-commit-lifecycles.md#42-external-ticket-closeout-and-hooks-on_external_land-d-eoc4) steps 2–3 and [§4.3](./external-origin-commit-lifecycles.md#43-trunk-level-post-land-actions-per-external-batch)):

- For each newly settled `(commit_sha, item_id)` pair, run `hooks.OnExternalLand` through the lifecycle-hook runner with `TILLR_HOOK_EVENT=external_land`, `TILLR_LAND_ORIGIN=external`, `TILLR_ITEM_STATE=resolved-elsewhere`, `TILLR_COMMIT_SHA=<sha>`, `TILLR_EXTERNAL_TICKETS` (comma-separated active inbound external ids, empty when none) and the existing item, store and root variables. A failure or timeout logs a warning truncated to 500 bytes and never reverts the transition or holds the cursor. Pairs already observed before a restart do not rerun the hook.
- Once per batch with at least one external origin commit: call `reloadSettingsOnLanding(ctx, tip)` when `.tillr.toml` changed in `cursor..tip` (keeping any local `[sync]` overlay), and call `l.rollChanged` when `[roll].command` is set and the batch's changed paths match `[roll].paths`. The non-ancestor case runs the same reload and roll check at the tip. Nothing here calls `submitTipPush`.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** eoc2, eoc4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'OriginReconcile|ExternalLand|LifecycleHook' && go -C tools/tillr-drain test ./internal/originreconcile && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** A configured `on_external_land` hook receives the named environment for each settled pair; `on_land` does not run for external settlements, and existing `on_land`, `on_close` and `on_blocked` hooks see their environment unchanged.
  - **c2:** A failing or timing-out hook leaves the item settled and the cursor advanced; a restart does not run the hook again for the same pair.
  - **c3:** A fast-forward touching a `[roll].paths` path runs `[roll].command` with no local landing; a fast-forward changing `.tillr.toml` reloads settings; a test asserts no push is submitted.
  - **c4:** `TestArchitecture`, `just format` and `just pack-sync` pass and the mirror is committed.

### Task eoc6: Show external landings in `tillr-view`

Add the read-only views from [design §6](./external-origin-commit-lifecycles.md#6-observability-what-done-looks-like-d-eoc6) in [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go):

- `tillr-view events` gains an optional, repeatable `--kind <event-kind>` filter applied after `--since`; with no `--kind` the output is unchanged, and `next_since` still advances to the last returned seq.
- `tillr-view status` gains `origin_cursor` (`cursor_sha`, `updated_at`, omitted when the table is absent on an older store) and `external_landings_recent` (the count of `land.external-observed` events) in JSON and text.
- Update the binary's `--help` and `docs` output for the new flag and fields.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** eoc3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Events|Status|OriginCursor'`
- **Criteria:**
  - **c1:** `events --kind land.external-observed` returns only those events, two `--kind` flags return the union, and the unfiltered output is unchanged.
  - **c2:** `status` reports `origin_cursor` and `external_landings_recent` on a store that has the table and omits `origin_cursor` without error on one that does not.
  - **c3:** `just format` and `just pack-sync` pass and the mirror is committed.
