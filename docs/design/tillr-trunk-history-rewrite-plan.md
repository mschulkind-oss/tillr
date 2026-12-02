---
title: "Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-trunk-history-rewrite.md
summary: "Five-task implementation plan (t1–t5) for tillr-trunk-history-rewrite.md: all five tasks have landed on HEAD under Option A of OQ-HR1 to OQ-HR3 — t1 (94fb5569), t2 (013d37ce), t3 (4db05e40), t4 (c9c82638), and t5 (4fa4471c)."
---

# Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite — implementation plan

**Design:** [`tillr-trunk-history-rewrite.md`](./tillr-trunk-history-rewrite.md)
**Design stamped at:** `74728e4f775090fe0bb571a9b20ddb08aa0ddb80`
**Tree surveyed at:** `43cfaa680f9e` (2026-12-02)

## Ground truth on `HEAD` (`43cfaa680f9e`)

1. **Proved-pointer receipts and detached proof settlement (`t1` built in `94fb5569`, `t5` built in `4fa4471c`):**
   - `heavy.GreenProof` (`tools/tillr-drain/heavy/status.go`) carries `Commit`, `TreeSHA`, `ProvedAt`, `Passed`, and `CarriedFrom`; both `HeavyRunner` (`tools/tillr-drain/heavyrun/heavy.go`) and detached `--tillr-heavy-proof` survivor settlement (`settleDetachedHeavyAttempt` in `tools/tillr-drain/drain/heavy_loop.go`, holding `<git-common-dir>/tillr-gate/heavy-running.lock`) populate `TreeSHA` when writing `<git-common-dir>/tillr-gate/green-<tip>.json`.
   - `fixer.ReadGreenProofFile` (`tools/tillr-drain/fixer/fixer.go`) and `parseGreenProofFile` (`tools/tillr/watch/git.go`) surface `tree_sha` and `carried_from` while accepting legacy proof files that omit both fields.
   - `tools/tillr-drain/internal/rewritehistory/rewrite.go` (`4fa4471c`) carries `refs/tillr/green` and writes `green-<G_new>.json` (`carried_from: G_old`) on `old_tree == G_new^{tree}` after fast `commit-identity` verification and `orphaned_doc_citations` reporting, rewinding or clearing `refs/tillr/green` whenever `old_tree != G_new^{tree}` or `commit-identity` fails, and `yolo-packs/tillr/skills/tillr-operating/SKILL.md` documents the operator workflow.
2. **Rewrite, candidate-folding, and scrub-safe ref migration machinery (`t2` built in `013d37ce`, `t4` built in `c9c82638`):**
   - `tools/tillr-drain/internal/rewritehistory` (`commitmap.go`, `replay.go`, `citations.go`, `git.go`, `rewrite.go`, `doc.go`) implements `ParseCommitMap`, `ReplayCandidate`, `ScanOrphanedDocCitations`, and full store/candidate/worktree/ref migration wired to `tillr drain rewrite-history --commit-map` (`tools/tillr-drain/rewrite_history_face.go`, `tools/tillr-drain/main.go`, `tools/tillr-drain/README.md`).
   - `drain.candidate-carried`, `drain.candidate-rewrite-conflict`, and `drain.trunk-history-rewritten` (`internal/runhistory/pending.go`, bridged in `drain/runhistory_bridge.go`) are registered in `tools/tillr/eventcontract/contract.json` and folded in `drain/pass.go` and `drain/pending_cache.go` (covered by `drain/candidate_carried_test.go` and `drain/rewrite_history_integration_test.go`).
   - `observeTrunkLocked` and `proveRewrite` handle patch-identical / metadata-only rewrites and pin `refs/tillr/trunk-history/accepted/<lost>`; `AcceptRewrite` (`fixer/trunk_rewrite_accept.go`) requires `<lost>` to exist in `.git/objects/` and equal commit counts on `git rev-list --left-right --count lost...current` (`sides[0] == sides[1]`).
   - `decide` (`tools/tillr-land/land/landing.go`) refuses any `<runDir>/gate.verdict.json` whose `(BaseSHA, TreeSHA)` does not match `(req.BaseSHA, head^{tree})` (`ReasonVerdictMismatch`).
3. **Live Git ref namespaces and worktree layout (`tools/tillr-drain/drain/stage.go`, `internal/drainmodel/run_pin.go`, `preserved/record.go`, `internal/endeddispose/endeddispose.go`):**
   - Worktree branches use `LaneBranch(laneRoot, lane)` (`refs/heads/tillr/<scope>/<lane-or-item>` in `drain/stage.go`), staging item-owned `<lane-root>/<item-id>/worktree` (plus workflow `nodes/*/worktree` and `base_sha` / `item_base_sha` files alongside `.tillr/runs/<run-id>/base_sha`) as well as any pool `<lane-root>/lane-*/worktree` checkouts.
   - Pin and custody refs span `refs/tillr/runs/*`, `refs/tillr/runs-long/*`, `refs/tillr/items/*`, `refs/tillr/items-long/*`, `refs/tillr/item-nodes/*`, `refs/tillr/item-nodes-long/*`, `refs/tillr/landed/*`, `refs/tillr/published/*`, `refs/tillr/preserved/*`, `refs/tillr/ended/*`, `refs/tillr/held/*`, `refs/tillr/recovery/*`, `refs/heads/recovery/*`, and `refs/tillr/owner-recovery/*`.
   - Pre-add untracked enumeration (`preserved.InventoryUntracked`) and 64-entry SQLite file-list capping (`MaxEventFiles = 64`) are live in `tools/tillr-drain/preserved/record.go` and `drain/preserved.go` (`ae928631`).
4. **Queue store schema and export/import (`t3` built in `4db05e40`):**
   - `tools/tillr-item/main.go`, `tools/tillr-item/export.go`, and `tools/tillr-item/item/export.go` implement `tillr item export` and `tillr item import` (`item.queue-export`, `record_version = 1`), documented in `tools/tillr-item/README.md` and `docs/reference/tillr-queue-persistence.md`.
   - `tillr-item` registers `items` (`rank`, `seat`, `task`, `generation`, `exclusive`, `intake_source`, `due_at`, `recur_interval_ms`, etc.), `design_without_item`, `item_criteria` (including `claim_class` and `live_check`), `item_edges` (`kind`), `item_requests`, `decisions`, `mail_deliveries`, `document_dependencies`, and `document_change_notices` (`schema.go`); `request_words` (`request.go`); `request_rewrite_calls`, `request_amendments`, and `request_criterion_replacements` (`amendment.go`); `request_left_undone` (`amendment_left_undone.go`); `request_amendment_deferrals`, `request_amendment_gaps`, and `request_deferred_releases` (`amendment_deferral.go`); `idea_intake` (`idea.go`, plus `<store-dir>/intake/<id>.txt`); `item_splits`, `item_split_gaps`, and `split_calls` (`split.go`); `comment_batches`, `comment_taken`, `comment_intake`, and `comment_intake_documents` (`comments.go`); `item_followups` (`followups.go`); `item_question_waits` and `item_question_overrides` (`question_waits.go`, `bc481231`); and `item_sync_residue` (`sync_residue.go`). `workflow_selections` is registered by `tools/tillr-drain/internal/storelog/dispatches.go`.

## Map and traps

1. **Drain `TestArchitecture` standing structure rules (`tools/tillr-drain/architecture_test.go`):**
   - `checkDrainFiles` freezes the exact non-test `.go` filenames allowed in `tools/tillr-drain/drain/` — **no new domain `.go` file may be added to `drain/`**.
   - Place new domain logic in `tools/tillr-drain/internal/rewritehistory` with a `doc.go` declaring `// tillr-arch: layer=<N> imports=<csv>` (no package outside root `tillr-drain` and `drain` may import `drain`), and put CLI flag parsing in root `tools/tillr-drain/*_face.go` (`package main`, following `dispose_ended_face.go`).
   - Any `*_bridge.go` or `*_aliases.go` file in `drain/` may contain only type aliases, const/var re-exports, and forwarding wrappers of at most `10` lines (`maxWrapperLines = 10`).
   - `struct Loop` (`tools/tillr-drain/drain/loop.go`) must stay at or below `maxLoopFields` (`159`) and `maxLoopMutexes` (`26`).
2. **Event-contract, whole-log fold, and incremental pending-cache invariants (`tools/tillr/eventcontract/contract.json`, `drain/whole_log_test.go`, `drain/pending_cache.go`):**
   - Every new `drain.*` or `item.*` event kind must be registered in `tools/tillr/eventcontract/contract.json` (`tillr-drain` or `tillr-item` provider).
   - Every kind added to `pendingHistoryKinds` (`drain/pass.go`) must have an explicit `case` in `foldPendingHistoryWithMeta` (`TestEveryFoldReadsTheKindsItSelects`), use `object_type = "run"` and `object_id = &runID` so `readPendingHistoryForItems` (`EventsForObjects`) sees it alongside `readPendingHistoryStateCached`, and clone mutated `*pendingWork` / `*Candidate` structs before modifying them so `pending_cache.go`'s copy-on-write snapshot sharing never mutates cached entries in place.
3. **CLI `--help` documentation check, formatting, and pack sync (`tillrdocs`, `just format`, `just pack-sync`):**
   - Adding a face to `tools/tillr-item/main.go` (`faceList`) or `tools/tillr-drain/main.go` (`faceList`) requires matching documentation in [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) or [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) (`tillr-docs` check in `tools/tillr/tillrdocs/`).
   - Every commit touching `tools/tillr*` or `config/tillr/workflows/*` must run `just format` and `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` stays byte-identical.
4. **Question-index isolation in Go tests:**
   - `vantage.RunIndexCommand` refuses default `uvx` invocations under `go test`; tests exercising sync or planner paths must pass an explicit `vantage.VantageIndex` or stubbed `QuestionsCmd`.
5. **Question settlement and completion ([`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1)–[`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) settled on Option A in `650205b2`):**
   - All five tasks have landed on `HEAD`: `t1` (`94fb5569`), `t2` (`013d37ce`), `t3` (`4db05e40`), `t4` (`c9c82638`), and `t5` (`4fa4471c`).
   - Remaining tasks: none.

## Tasks

### Task t1: Bind GreenProof receipts to root tree OIDs across in-process and detached heavy settlement

Add `TreeSHA string` (`json:"tree_sha,omitempty"`) and `CarriedFrom string` (`json:"carried_from,omitempty"`) to `heavy.GreenProof` in `tools/tillr-drain/heavy/status.go`, resolve `<tip>^{tree}` via `heavy.GitOutput` and populate `TreeSHA` at both `green-<tip>.json` publication sites (`HeavyRunner` in `tools/tillr-drain/heavyrun/heavy.go` and `settleDetachedHeavyAttempt` in `tools/tillr-drain/drain/heavy_loop.go`), and surface optional `tree_sha` and `carried_from` through `fixer.ReadGreenProofFile` and `parseGreenProofFile` in `tools/tillr/watch/git.go` while keeping legacy `green-<oid>.json` files without `tree_sha` valid (`D-HR3`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-drain test . ./heavy/... ./heavyrun/... ./fixer/... ./drain/... -run 'TestArchitecture|TestHeavy|TestGreenProof|TestDetachedHeavy' && go -C tools/tillr test ./watch/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `heavy.GreenProof` includes `tree_sha,omitempty` and `carried_from,omitempty`, and both `heavyrun/heavy.go` and `settleDetachedHeavyAttempt` (`drain/heavy_loop.go`) write `<tip>^{tree}` into `green-<tip>.json` before updating `refs/tillr/green`.
  - **c2:** `fixer.ReadGreenProofFile` and `tools/tillr/watch/git.go` (`parseGreenProofFile`) read `tree_sha` and `carried_from` when present and remain backward-compatible with existing proof files that omit both fields.
  - **c3:** `TestArchitecture` passes and `just pack-sync` leaves the tracked tree clean.

### Task t2: Add internal/rewritehistory plumbing and fold drain.candidate-carried into fast examination

Create `tools/tillr-drain/internal/rewritehistory` (with `doc.go` declaring `// tillr-arch:`) implementing `ParseCommitMap` (whitespace `<old-sha> <new-sha>` pairs including optional `old new` headers, root rewrites with no `merge-base`, and `0000...` / pruned empty commits mapped to their nearest surviving first-parent ancestor on `T_new`), `ReplayCandidate` (adopting mapped / `--keep-refs` commits or replaying `B_old..H_old` onto `B_new` via `git merge-tree --write-tree --merge-base=<B_old> <B_new> <H_old>` and `git commit-tree` preserving author/committer/message, re-applying retirement tree changes when `WorkerHeadSHA != HeadSHA`, and reporting structured conflict diagnostics without mutating refs), and `ScanOrphanedDocCitations` (finding rewritten `old_sha` citations in tracked Markdown no longer reachable from `T_new`), and register/fold `drain.candidate-carried` (`object_type = "run"`, `object_id = &run_id`) in `tools/tillr/eventcontract/contract.json`, `drain/pass.go` (`pendingHistoryKinds`), and `drain/pending_cache.go` so carried candidates enter `launchExamination` with `work.Gated = false` and zero LLM worker runs (`D-HR1`, `D-HR2`, `D-HR3`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place domain code in `tools/tillr-drain/internal/rewritehistory`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-drain test . ./internal/rewritehistory/... ./drain/... -run 'TestArchitecture|TestEveryFoldReadsTheKindsItSelects|TestAPlanApplicationReadsNoWholeLogUnderTheWriteLock|TestRewriteHistory|TestCandidateCarried' && go -C tools/tillr test ./eventcontract/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/rewritehistory` parses `git filter-repo` commit maps (including root rewrites and pruned empty commits), replays clean single-commit and retirement-paired candidates onto `B_new` via `git merge-tree --write-tree` + `git commit-tree` while reporting conflicts deterministically, and scans tracked Markdown for orphaned rewritten SHAs.
  - **c2:** `drain.candidate-carried` is registered in `tools/tillr/eventcontract/contract.json` (`object_type = "run"`) and folded in `drain/pass.go` (`pendingHistoryKinds`) and `drain/pending_cache.go` (copy-on-write safe), re-binding `(BaseSHA, HeadSHA, WorkerHeadSHA, ObservedTrunk)` with `Gated = false` and `Examining = false` so the planner schedules `launchExamination` directly without dispatching a worker run.
  - **c3:** `TestEveryFoldReadsTheKindsItSelects`, `TestAPlanApplicationReadsNoWholeLogUnderTheWriteLock`, and `TestArchitecture` pass, and `just pack-sync` is clean.

### Task t3: Add tillr item export and tillr item import queue snapshot commands

Implementing Option A of [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) (`D-HR5`; pruned under the open-question gate as a designer's decision, owner may overturn), add `export` and `import` faces in `tools/tillr-item` (`main.go` and `item/`), serializing and atomically restoring the versioned `item.queue-export` envelope across `tillr-item`'s live schema (`items` including `rank`, `seat`, `task`, `generation`, `exclusive`, `intake_source`, `due_at`, `recur_interval_ms`; `design_without_item`; `item_criteria` including `claim_class` and `live_check`; `item_edges` including `kind`; `item_requests`, `request_words`, `request_rewrite_calls`, `request_amendments`, `request_criterion_replacements`, `request_left_undone`, `request_amendment_deferrals`, `request_amendment_gaps`, `request_deferred_releases`; `idea_intake` with inline `<store-dir>/intake/<id>.txt` bytes; `item_splits`, `item_split_gaps`, `split_calls`; `comment_batches`, `comment_taken`, `comment_intake`, `comment_intake_documents`; `item_followups`; `document_dependencies`, `document_change_notices`; `item_question_waits`, `item_question_overrides`; `item_sync_residue`; conditional `workflow_selections`; `decisions`; and `mail_deliveries`) through `tillr-item` events/materializers, and document both faces in [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md). Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr test ./tillrdocs/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr-item export` writes a deterministic `item.queue-export` (`record_version = 1`) JSON envelope covering active items (and finished items when `--include-finished` is set), inline `<store-dir>/intake/<id>.txt` contents, edges (`kind`), criteria (`claim_class`, `live_check`), requests/amendments/deferrals/left-undone, splits, comments, followups, document dependencies/notices, question waits/overrides, decisions, mail, conditional `workflow_selections`, and exact `items.rank` ordering without touching Git-tracked files.
  - **c2:** `tillr-item import` validates hashes and foreign keys, restores store-declared and synced items idempotently inside one `s.WriteTx` (resetting `leased` items to `in-queue` and stripping unmapped pre-rewrite commit pins), and round-trips a multi-table store fixture losslessly.
  - **c3:** [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md) document `export` and `import`, `tillrdocs` passes, and `just pack-sync` is clean.

### Task t4: Implement commit-map store, candidate, worktree, and scrub-safe ref migration

Implementing Option A of [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) and Option A of [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) (`D-HR1`, `D-HR2`, `D-HR4`; pruned under the open-question gate as designer's decisions, owner may overturn), wire `tillr drain rewrite-history --commit-map <path>` in `tools/tillr-drain` (`rewrite_history_face.go` + `internal/rewritehistory` + `main.go`): verify no live loop, worker lease, or detached `--tillr-heavy-proof` (`heavy-running.lock`) is active, acquire `land.lock` before `s.WriteTx`, update `trunk_rewrites` transitively across chained rewrites, translate `trunk_history` and `rolling_state`, append `drain.trunk-history-rewritten` and `drain.candidate-rewrite-conflict` (registered in `eventcontract/contract.json`), carry waiting candidates via `t2` with `gate.verdict.json` renamed to `gate.verdict.pre-rewrite.json`, snapshot dirty stopped worktrees onto `B_new` under `refs/tillr/preserved/<run_id>`, reset item-owned `<lane-root>/<item-id>/worktree` (and `nodes/*/worktree`, `base_sha`, `item_base_sha`, `.tillr/runs/<run-id>/base_sha`) plus pool `lane-*/worktree` checkouts and `refs/heads/tillr/*` branches, drop pre-rewrite pins by default and refuse (unless `--allow-old-refs`) if any surviving `ended/*`, `held/*`, `recovery/*`, `refs/heads/recovery/*`, or `owner-recovery/*` ref still reaches pre-rewrite history, and rewind/clear `refs/tillr/green` conservatively until `t5`.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place domain logic in `tools/tillr-drain/internal/rewritehistory` and CLI wiring in root `tools/tillr-drain/`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1, t2
- **Verify:** `go -C tools/tillr-drain test . ./internal/rewritehistory/... ./drain/... -run 'TestArchitecture|TestRewriteHistory|TestCandidateCarried' && go -C tools/tillr test ./eventcontract/... ./tillrdocs/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Refuses with exit `1` before mutating Git refs or SQLite when a live loop session, active worker run, or detached `heavy-running.lock` holder is present, and otherwise completes Git work under `land.lock` before opening `s.WriteTx`.
  - **c2:** Reproduces the 2026-11-25 scenario in an integration test: across a content-scrubbing rewrite (including chained rewrites and pruned empty commits), five waiting candidates carry onto `B_new`, invalidate pre-rewrite `gate.verdict.json`, and pass through `launchExamination` to `Trunk.Squash` with zero LLM worker runs while conflicted candidates record `drain.candidate-rewrite-conflict` and return only that item to a worker on `T_new`.
  - **c3:** Applies Option A of [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) by default: deletes `accepted/*`, `lost`, and settled pre-rewrite `runs/*`, `runs-long/*`, `items/*`, `items-long/*`, `item-nodes/*`, `item-nodes-long/*`, and `preserved/*` pins, moves `landed/*`, `published/*`, `refs/heads/tillr/*`, and active pins/`preserved/*` onto rewritten commits, and refuses (unless `--allow-old-refs`) if any `ended/*`, `held/*`, `recovery/*`, `refs/heads/recovery/*`, or `owner-recovery/*` ref still reaches unmapped pre-rewrite commits so `git for-each-ref` holds zero unintended pre-rewrite commits blocking `git gc --prune=now`.
  - **c4:** [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) documents `rewrite-history`, `TestArchitecture` and `tillrdocs` pass, and `just pack-sync` is clean.

### Task t5: Wire refs/tillr/green and green-<oid>.json carry-over policy across history rewrites

Implementing Option A of [`OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2) (`D-HR3`; pruned under the open-question gate as a designer's decision, owner may overturn), wire proved-pointer carry-over in `tools/tillr-drain/internal/rewritehistory` and `tillr drain rewrite-history`: always rewind or clear `refs/tillr/green` when `old_tree != G_new^{tree}` or fast `commit-identity` fails on the rewritten range, and when `old_tree == G_new^{tree}` (resolved from `G_old^{tree}` or `GreenProof.TreeSHA` in `green-<G_old>.json` when `G_old` was already pruned) and fast `commit-identity` passes over the rewritten commits reachable from `G_new`, report `orphaned_doc_citations`, write `green-<G_new>.json` (`carried_from: G_old`), and move `refs/tillr/green` to `G_new`, updating [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and operator skill docs (`yolo-packs/tillr/skills/tillr-operating/SKILL.md` + `just pack-sync`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1, t4
- **Verify:** `go -C tools/tillr-drain test . ./internal/rewritehistory/... ./drain/... -run 'TestArchitecture|TestRewriteHistory|TestGreenCarry' && go -C tools/tillr test ./watch/... ./tillrdocs/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** When `old_tree != G_new^{tree}` or fast `commit-identity` fails on rewritten commits, `refs/tillr/green` is never carried to `G_new` (rewinding to the newest unrewritten proved ancestor or clearing `refs/tillr/green` on a root rewrite).
  - **c2:** When `old_tree == G_new^{tree}` (including when `G_old` was pruned and `GreenProof.TreeSHA` is read from `green-<G_old>.json`) and fast `commit-identity` passes over the rewritten range, `rewrite-history` writes `green-<G_new>.json` with `carried_from: G_old`, moves `refs/tillr/green` to `G_new` (accepted by `readGreenProof` in `tillr-watch`), and reports orphaned Markdown commit-SHA citations, with updated operator docs and clean `just pack-sync`.

---

## Reconciliation record

- **2026-12-02 ([`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1)–[`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) Option A, `650205b2`):** All three open questions were pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) on Option A (designer's decisions; owner may overturn). Auditing `HEAD` (`e4b46ae82386`) confirmed foundation tasks `t1` (`94fb5569`) and `t2` (`013d37ce`) are built and match Option A with zero rework required, while `t3` (`tillr item export`/`import`), `t4` (`tillr drain rewrite-history --commit-map`), and `t5` (`refs/tillr/green` carry-over) remain unbuilt. Narrowed `t3`–`t5` to Option A, updated `t3` for live `tillr-item` schema additions on `HEAD`, cleared all question waits (`Waits on questions: none`), refreshed the parent design's status and ledger, and restamped the plan to `216763b73447378718a1e9403119000e0bcf96ca`.
- **2026-12-02 (stage `BUILT` settlement, `43cfaa680f9e`):** Verified all five tasks landed on `HEAD` — `t1` (`94fb5569`), `t2` (`013d37ce`), `t3` (`4db05e40`), `t4` (`c9c82638`), and `t5` (`4fa4471c`). Advanced both [`tillr-trunk-history-rewrite.md`](./tillr-trunk-history-rewrite.md) and this companion plan to `stage: BUILT`, updated the slice table and Decision Ledger `Built` column, and restamped the plan to `74728e4f775090fe0bb571a9b20ddb08aa0ddb80`.
