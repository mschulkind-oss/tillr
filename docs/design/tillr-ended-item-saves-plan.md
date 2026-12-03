---
title: "When a saved ended-item ref ends, and bounding untracked files in lane saves — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-ended-item-saves.md
summary: "Stamps tillr-ended-item-saves.md into five immediate tasks (t1 to t5) for shared ended-work projection, pre-add untracked metadata and SQLite event capping, non-destructive custody-transfer dispositions and mechanical SweepRefs pruning, active/reopened item recovery, watch rules, and inventory/view surfaces, plus three tasks (t6 to t8) held on OQ-EW1 to OQ-EW3."
---

# When a saved ended-item ref ends, and bounding untracked files in lane saves — implementation plan

**Design:** [`tillr-ended-item-saves.md`](./tillr-ended-item-saves.md)
**Design stamped at:** `ba0fd782dd0348f94bb34f94e942cb2d328b1ed3`
**Tree surveyed at:** `6662c2e0bd6b` (2026-11-28)

## Ground truth on `HEAD` (`6662c2e0bd6b`)

1. **Ref retention and sweep (`tools/tillr-drain/drain/refs.go`):**
   - `planRefSweep` retains every `refs/tillr/ended/<run>` ref unconditionally (`ref.Reason = "ended item's saved uncommitted work; retained"`, `Remove = false`).
   - `pruneRunRefs` checks `"refs/tillr/runs"`, `"refs/tillr/landed"`, `preservedPrefix`, and `remoteSyncRefPrefix`, omitting `endedWorkPrefix`.
2. **Ended-work save paths (`tools/tillr-drain/drain/ended_item_lane.go`, `worktree_collect.go`, `preserved.go`):**
   - `saveEndedItemWork` is called from six sites: `reclaimEndedItemLanes`, `collectEndedItemDir` (`a8b94963`), `collectOneIdleWorktree` (`615c50a4`, which collects idle item worktrees for **active** waiting items), `settleTerminalItem`, orphaned workflow release (`pass.go`), and `abandonFromBase` (`loop.go`).
   - Commit `554eab2d` added `kept_files` and `kept_bytes` to `EndedWorkSaved` via `measureEndedWorkKept`, which runs *after* `snapshotWork` has already executed `git add -A -- .` over every non-ignored untracked file and hashed blobs into `.git/objects/`.
   - `EndedWorkSaved` lives in unexported `drain` (`ended_item_lane.go`), while `tillr-view` reads preserved records through `tools/tillr-drain/preserved` (`preserved/record.go`), which reads only `refs/tillr/preserved/`.
   - `saveEndedItemWork` serializes the full `Files []PreservedFile` slice into both the `refs/tillr/ended/<run>` commit message and `.tillr/state.db`'s `events` row (`drain.ended-work-saved`).
   - `preservedFacts` (`preserved.go`) reads only `refs/tillr/preserved/` and ignores `refs/tillr/ended/`.
3. **Watch, inventory, and view surfaces (`tools/tillr-watch/rules/`, `tools/tillr-store/`, `tools/tillr-view/`):**
   - Shipped watch rules live in `tools/tillr-watch/rules/*.toml` (`da8eedec`) and validate event kinds against `tools/tillr/watch/testdata/shipped_watch_kinds.json`.
   - `tools/tillr-watch/rules/drain-ended-work-large.toml` (`554eab2d`) alerts only when `event.kept_bytes > 1048576` (`1 MiB`) and defines no `clear_when`; no rule alerts on `<= 1 MiB` `drain.ended-work-saved` events.
   - `tools/tillr-store/inventory.go` splits `refs/tillr/<segment>` dynamically and prints `"undescribed"` for `ended` because `refDescriptions` lists only `runs`, `items`, `items-long`, and `preserved`.
   - `tools/tillr-view/preserved.go` and `serve.go` render only `refs/tillr/preserved/`.

## Map and traps

1. **Drain `TestArchitecture` standing structure rules (`tools/tillr-drain/architecture_test.go`):**
   - `checkDrainFiles` freezes the exact `.go` filenames allowed in `tools/tillr-drain/drain/` — **no new domain `.go` file may be added to `drain/`**.
   - New domain packages belong under `tools/tillr-drain/internal/<pkg>` (with a `doc.go` declaring `// tillr-arch: layer=<foundation|mechanism|coordinator> imports=<none|...>`) or in the exported `tools/tillr-drain/preserved` package.
   - Any `*_bridge.go` or `*_aliases.go` file in `drain/` may hold only type aliases, var/const re-exports, and forwarding wrappers whose bodies are at most `10` lines (`maxWrapperLines = 10`).
   - `struct Loop` (`tools/tillr-drain/drain/loop.go`) must stay within `maxLoopFields` (`50`) and `maxLoopMutexes` (`5`).
2. **Pack mirror sync (`just pack-sync`) and formatting (`just format`):**
   - Every commit that modifies `tools/tillr*` or `config/tillr/workflows/*` must stage new Go files, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` stays byte-identical (`pack-mirror` gate check).
3. **Question-index isolation in Go tests:**
   - `vantage.RunIndexCommand` refuses default `uvx` invocations under `go test`. Tests in `tillr-drain` or `tillr-item` that exercise sync or planner paths must pass an explicit `vantage.VantageIndex` or stubbed `QuestionsCmd`.
4. **Per-step question holds ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md)):**
   - Tasks `t1` to `t5` implement mechanism, non-destructive custody transfer (`promote`, `hold`), mechanical `trunk-contains` / `custody-transferred` pruning, active-item recovery, watch rules, and read surfaces (`D-EW1` to `D-EW6`) without assuming any answer to [`OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1), [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2), or [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3).
   - Tasks `t6` (`drop` disposition authorization), `t7` (`[preservation]` untracked bounds and over-bound checkout behavior), and `t8` (idle ended-item lane reclamation policy) declare `- **Waits on questions:**` on [`OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1), [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2), and [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) respectively so `tillr-drain` holds only those three tasks until ruled.

## Tasks

### Task t1: Share ended-work records, inventory untracked files before git add, and cap SQLite file lists

Move `EndedWorkSaved` into `tools/tillr-drain/preserved` (with `ReadEndedWork` reading `refs/tillr/ended/` commits alongside `ReadAll` for `refs/tillr/preserved/`), enumerate non-ignored untracked entries in `snapshotWork` via `git ls-files --others --exclude-standard -z` plus `os.Lstat` *before* staging so named sockets, FIFOs, and device nodes are skipped (`skipped_special`) and `untracked_files`, `untracked_bytes`, and `top_untracked_dirs` are recorded on the snapshot (`D-EW4` metadata without enforcing a rejection cap yet — bounds enforcement waits in `t7`), and cap the `files` slice written to `.tillr/state.db` events (`drain.ended-work-saved` and `drain.work-preserved`) at `64` entries (`files_total`, `files_omitted`, `top_untracked_dirs`) while keeping the full manifest in the Git commit message on `refs/tillr/ended/<run>` and `refs/tillr/preserved/<run>` (`D-EW5`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place shared record/reader code in `tools/tillr-drain/preserved` or `tools/tillr-drain/internal/<pkg>` with `// tillr-arch:` in `doc.go`), keep any `*_bridge.go` / `*_aliases.go` forwarding wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-drain test . ./preserved/... ./drain/... -run 'TestArchitecture|TestEndedItem|TestPreserve|TestSnapshot'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-drain/preserved` exports `EndedWorkSaved` and `ReadEndedWork` for `refs/tillr/ended/*`, and `drain/ended_item_lane.go` uses that shared type without adding new domain files in `drain/`.
  - **c2:** `snapshotWork` enumerates untracked paths with `git ls-files --others --exclude-standard -z` and `os.Lstat` before staging, skips non-regular/non-symlink special files (`skipped_special`) instead of failing `git add`, and records `untracked_files`, `untracked_bytes`, and `top_untracked_dirs`.
  - **c3:** Full `PreservedFile` lists remain in the `refs/tillr/ended/<run>` and `refs/tillr/preserved/<run>` commit messages while `drain.ended-work-saved` and `drain.work-preserved` SQLite event payloads cap `files` at `64` entries with `files_total`, `files_omitted`, and `top_untracked_dirs`, and `just pack-sync` is clean.

### Task t2: Add custody-transfer ended-work dispositions and mechanical SweepRefs pruning

Implement `drain.ended-work-disposed` and `drain.ended-work-pruned` (`D-EW1`, `D-EW2`), add `tillr drain dispose-ended <run-id> --sha <ended-commit-sha> --disposition <promote|hold> ...` in `tools/tillr-drain` (`cmd/tillr-drain` + an `internal/` helper package; `drop` waits on [`OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1) in `t6`) binding `--sha` to `git rev-parse --verify refs/tillr/ended/<run>^{commit}`, update `planRefSweep` and `pruneRunRefs` in `tools/tillr-drain/drain/refs.go` to prune `refs/tillr/ended/<run>` only when the owning item is finished (`closed`, `resolved-elsewhere`, `landed`, or `"removed"`) and either (a) `trunk-contains` holds (`git diff --quiet <ended_sha> <trunk_tip> -- <non-deleted paths>` and all deleted paths absent at `<trunk_tip>`, including any `^2` index parent) or (b) `custody-transferred` holds (`promote` target item is finished, or `--hold-ref` under `refs/tillr/held/<name>` / `refs/heads/recovery/<name>` resolves to `<ended_sha>`), retain active items (`"ended-work save; item active"`) and un-disposed finished saves (`"awaiting disposition"` or `"promoted to <item_id>"`, including pre-existing refs on upgrade per `D-EW6`), and update `tools/tillr-drain/README.md`.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain logic in `tools/tillr-drain/internal/<pkg>` with `// tillr-arch:` in `doc.go`, and CLI subcommand wiring in `tools/tillr-drain/cmd/tillr-drain/`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1
- **Verify:** `go -C tools/tillr-drain test . ./cmd/tillr-drain/... ./drain/... -run 'TestArchitecture|TestSweepRefs|TestDisposeEnded|TestEnded'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr drain dispose-ended` validates `--sha` against `refs/tillr/ended/<run>^{commit}`, verifies `--target-item` exists for `promote` and pins/verifies `--hold-ref` (`refs/tillr/held/<name>` or `refs/heads/recovery/<name>`) for `hold`, and appends `drain.ended-work-disposed` (`object_type = "run"`, `object_id = <run>`).
  - **c2:** `SweepRefs` and `pruneRunRefs` delete `refs/tillr/ended/<run>` (and emit `drain.ended-work-pruned` naming `ended_sha` and `prune_reason`) when the item is finished and `trunk-contains` (including any `^2` index parent) or `custody-transferred` holds, while retaining active items (`ended-work save; item active`), unfinished `promote` targets (`promoted to <item_id>`), and un-disposed saves (`awaiting disposition`) visible in `tillr drain sweep-refs --dry-run`.
  - **c3:** [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) documents `refs/tillr/ended/<run>` in its uncommitted-work section and ref-lifetime table, `TestArchitecture` passes, and `just pack-sync` is clean.

### Task t3: Cite unpruned ended-item saves in active, reopened, and promoted item briefs

Extend `preservedFacts` in `tools/tillr-drain/drain/preserved.go` (and helper logic in `tools/tillr-drain/preserved` or an `internal/` package) so when an item dispatches — whether reopened via `Reopen`, returned to queue via `ReturnLanded`, resumed after `collectOneIdleWorktree` idle directory eviction, or linked as the `target_item_id` of a `promote` disposition on `drain.ended-work-disposed` — unpruned `refs/tillr/ended/<run>` saves are cited in the worker's brief alongside `refs/tillr/preserved/<run>` with exact `git show` / `git checkout` recovery commands (`D-EW1`, `D-EW2`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t2
- **Verify:** `go -C tools/tillr-drain test . ./drain/... -run 'TestArchitecture|TestPreserved|TestReopen|TestEnded'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `preservedFacts` includes unpruned `refs/tillr/ended/<run>` commits belonging to the dispatching active item alongside `refs/tillr/preserved/<run>` without duplicating refs or failing when none exist.
  - **c2:** `preservedFacts` also cites unpruned `refs/tillr/ended/<run>` commits linked to the dispatching item via a `drain.ended-work-disposed` `promote` record (`target_item_id`), and omits them once `SweepRefs` prunes the ref.

### Task t4: Ship the run-grouped drain-ended-work-saved watch rule and clear_when wiring

Add standing watch rule `tools/tillr-watch/rules/drain-ended-work-saved.toml` (`pattern = "predicate_match"`, `group_by = "run_id"`, `receiver = "triage"`, `also_notify = ["subscribers"]`) reading `drain.ended-work-saved`, `drain.ended-work-disposed`, and `drain.ended-work-pruned` with `clear_when` on `drain.ended-work-disposed` or `drain.ended-work-pruned` (`D-EW3`, leaving episode settlement open for root-cause investigation per [`OQ-AW2`](../reference/tillr-watch-alert-workflow.md#OQ-AW2)), add matching `clear_when` on `drain-ended-work-large.toml` when the saved ref is disposed of or pruned, register `drain.ended-work-disposed` and `drain.ended-work-pruned` in `tools/tillr/watch/testdata/shipped_watch_kinds.json`, and add evaluation tests verifying that episodes stay open on terminal items (`group_by = "run_id"` vs `D-TW63`) and transition to `condition-cleared` without auto-settling on disposition or prune. Run `just format` and `just pack-sync` before committing.

- **After:** t2
- **Verify:** `go -C tools/tillr test ./watch/... && go -C tools/tillr-watch test ./...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/drain-ended-work-saved.toml` and updated `drain-ended-work-large.toml` pass shipped-rule lint and kind validation against `tools/tillr/watch/testdata/shipped_watch_kinds.json`.
  - **c2:** Tests verify that `drain.ended-work-saved` opens a `run_id`-grouped triage episode even when the owning item is `closed` or `landed`, and that `drain.ended-work-disposed` or `drain.ended-work-pruned` marks the episode `condition-cleared` while leaving settlement open ([`OQ-AW2`](../reference/tillr-watch-alert-workflow.md#OQ-AW2)), with `just pack-sync` clean.

### Task t5: Surface ended-item saves in tillr store inventory and tillr view

Add descriptions for `ended` (and operator custody refs `held`) in `refDescriptions` in `tools/tillr-store/inventory.go` so `tillr store inventory` describes `refs/tillr/ended` explicitly instead of printing `"undescribed"`, and extend `tools/tillr-view` (`preserved.go`, `serve.go`, templates, and view tests) to read `preserved.ReadEndedWork` plus latest `drain.ended-work-disposed` status so item and run pages display unpruned `refs/tillr/ended/<run>` saves alongside `refs/tillr/preserved/<run>` (`D-EW3`). Run `just format` and `just pack-sync` before committing.

- **After:** t2
- **Verify:** `go -C tools/tillr-store test ./... && go -C tools/tillr-view test ./...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr store inventory` describes `refs/tillr/ended` (and `refs/tillr/held`) in `refDescriptions` rather than `"undescribed"`, covered by `tools/tillr-store` unit tests.
  - **c2:** `tillr-view` item and run pages render unpruned `refs/tillr/ended/<run>` records (run ID, item state at save, file/byte summary, disposition state, and `git show` inspection hint) alongside `refs/tillr/preserved/<run>`, covered by `tools/tillr-view` tests and `just pack-sync`.

### Task t6: Authorize drop dispositions and SweepRefs disposed-drop pruning

Implement `--disposition drop` in `tillr drain dispose-ended` and the `disposed-drop` ending predicate in `SweepRefs` (`D-EW2`) per the owner's ruling on [`OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1), enforcing the ruled actor authorization (`--by` / CLI vs triage vs autonomous whale) and required evidence packet (`--reason` and diff/stat inspection proof bound to `--sha`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place domain logic in `tools/tillr-drain/internal/<pkg>`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t2
- **Verify:** `go -C tools/tillr-drain test . ./cmd/tillr-drain/... ./drain/... -run 'TestArchitecture|TestDisposeEnded|TestSweepRefs'`
- **Waits on questions:**
  - [`docs/design/tillr-ended-item-saves.md#OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1) — decides who may record `drop` on non-trunk `refs/tillr/ended/<run>` work and what evidence packet is required
- **Criteria:**
  - **c1:** `tillr drain dispose-ended --disposition drop` enforces the actor and evidence rules from [`OQ-EW1`](./tillr-ended-item-saves.md#OQ-EW1), refusing unauthorized actors or mismatched `--sha` values.
  - **c2:** `SweepRefs` prunes a finished item's `refs/tillr/ended/<run>` with `prune_reason = "disposed-drop"` only when a valid `drop` disposition matching `ended_sha` is recorded, while retaining reopened/active items (`D-EW1`).

### Task t7: Enforce pre-add untracked bounds and over-bound worktree handling

Add configurable `[preservation]` untracked bounds (`max_untracked_files = 256`, `max_untracked_file_bytes = 2097152`, `max_untracked_total_bytes = 16777216`) to `.tillr.toml` config parsing and `snapshotWork` (`D-EW4`), staging tracked updates (`git add -u -- .`) plus explicit nul-delimited `git update-index --add --` paths when within bounds, and implementing the over-bound checkout behavior ruled in [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2) across both `saveEndedItemWork` (pool lanes and item-owned worktrees in `collectEndedItemDir` / `collectOneIdleWorktree`) and `preserveWork`.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place domain logic in `tools/tillr-drain/internal/<pkg>` or `preserved`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1
- **Verify:** `go -C tools/tillr-drain test . ./drain/... -run 'TestArchitecture|TestUntracked|TestEndedItem|TestPreserve'`
- **Waits on questions:**
  - [`docs/design/tillr-ended-item-saves.md#OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2) — chooses whether over-bound untracked trees hold the checkout without cleaning (Option A), save a subset and clean, or drop and clean
- **Criteria:**
  - **c1:** `[preservation]` bounds parse from `.tillr.toml` with defaults (`256` files, `2 MiB` single file, `16 MiB` total), and within-bound snapshots stage only tracked modifications plus enumerated regular/symlink untracked files without `git add -A -- .`.
  - **c2:** Over-bound untracked trees never hash oversized build output into `.git/objects/` and follow the exact lane/item-worktree retention, event, and cleanup behavior ruled in [`OQ-EW2`](./tillr-ended-item-saves.md#OQ-EW2).

### Task t8: Align idle ended-item lane and worktree reclamation with the owner's ruling

Update `reclaimEndedItemLanes` and `collectEndedItemDir` in `tools/tillr-drain/drain/ended_item_lane.go` (and `tools/tillr-drain/README.md`) to implement the owner's ruling on [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) — either keeping save-and-reclaim paired with `t4`'s standing `drain-ended-work-saved` alert and `t7`'s pre-add untracked bounds (Option A) or holding dirty idle ended-item checkouts in place with `drain.lane-refused` until inspected (Option B).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t4, t7
- **Verify:** `go -C tools/tillr-drain test . ./drain/... -run 'TestArchitecture|TestEndedItem|TestReclaim'`
- **Waits on questions:**
  - [`docs/design/tillr-ended-item-saves.md#OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3) — reconciles automatic save-and-reclaim on idle ended-item lanes against `D-JL33` hold-in-place
- **Criteria:**
  - **c1:** `reclaimEndedItemLanes` and `collectEndedItemDir` implement the exact reclamation vs hold-in-place policy ruled in [`OQ-EW3`](./tillr-ended-item-saves.md#OQ-EW3), with regression tests and updated `tools/tillr-drain/README.md` prose.
