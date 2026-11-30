---
title: "Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-trunk-history-rewrite.md
summary: "Stamps tillr-trunk-history-rewrite.md into two immediate foundation tasks (t1 and t2) for GreenProof tree-OID binding, commit-map resolution, candidate three-way plumbing replay, orphaned citation scanning, and drain.candidate-carried folding, plus three tasks (t3 to t5) held on OQ-HR1 to OQ-HR3."
---

# Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite — implementation plan

**Design:** [`tillr-trunk-history-rewrite.md`](./tillr-trunk-history-rewrite.md)
**Design stamped at:** `01600167565d8b151a15b2a268d968dfdf73818c`
**Tree surveyed at:** `e83b81e33832` (2026-11-30)

## Ground truth on `HEAD` (`e83b81e33832`)

1. **Proved-pointer receipts and detached proof settlement (`tools/tillr-drain/heavy/status.go`, `heavyrun/heavy.go`, `drain/heavy_loop.go`, `tools/tillr/watch/git.go`):**
   - `heavy.GreenProof` (`tools/tillr-drain/heavy/status.go`) carries only `Commit`, `ProvedAt`, and `Passed`; neither `TreeSHA` nor `CarriedFrom` exists yet.
   - Two settlement paths write `<git-common-dir>/tillr-gate/green-<tip>.json` via `PublishHeavyJSON`: in-process `HeavyRunner` (`tools/tillr-drain/heavyrun/heavy.go`) and detached `--tillr-heavy-proof` survivor settlement (`settleDetachedHeavyAttempt` in `tools/tillr-drain/drain/heavy_loop.go`, landed in `745c6cba`, which holds `<git-common-dir>/tillr-gate/heavy-running.lock` across loop restarts).
   - `fixer.ReadGreenProofFile` (`tools/tillr-drain/fixer/fixer.go`) and `parseGreenProofFile` (`tools/tillr/watch/git.go`) parse `green-<oid>.json` and fallback `green.json` without `tree_sha` or `carried_from`.
2. **Existing rewrite and candidate-folding machinery (`tools/tillr-drain/drain/trunk_history.go`, `trunk_rewrite.go`, `pass.go`, `pending_cache.go`, `fixer/trunk_rewrite_accept.go`):**
   - `observeTrunkLocked` and `proveRewrite` handle patch-identical / metadata-only rewrites and pin `refs/tillr/trunk-history/accepted/<lost>`; `AcceptRewrite` (`fixer/trunk_rewrite_accept.go`) requires `<lost>` to exist in `.git/objects/` and equal commit counts on `git rev-list --left-right --count lost...current` (`sides[0] == sides[1]`).
   - `pendingHistoryKinds` (`tools/tillr-drain/drain/pass.go`, guarded by `TestEveryFoldReadsTheKindsItSelects` in `whole_log_test.go`) folds candidate events (`candidateReadyKind` = `"drain.candidate"`, appended with `object_type = "run"`, `object_id = <run_id>`) through both `readPendingHistoryStateCached` (`pending_cache.go`) and `readPendingHistoryForItems` (`EventsForObjects` in `pass.go`). No `drain.candidate-carried` or `drain.trunk-history-rewritten` kind exists in `tools/tillr/eventcontract/contract.json`.
   - `decide` (`tools/tillr-land/land/landing.go`) refuses any `<runDir>/gate.verdict.json` whose `(BaseSHA, TreeSHA)` does not match `(req.BaseSHA, head^{tree})` (`ReasonVerdictMismatch`).
3. **Live Git ref namespaces and worktree layout (`tools/tillr-drain/drain/stage.go`, `internal/drainmodel/run_pin.go`, `preserved/record.go`, `internal/endeddispose/endeddispose.go`):**
   - Worktree branches use `LaneBranch(laneRoot, lane)` (`refs/heads/tillr/<scope>/<lane-or-item>` in `drain/stage.go`), staging item-owned `<lane-root>/<item-id>/worktree` (plus workflow `nodes/*/worktree` and `base_sha` / `item_base_sha` files alongside `.tillr/runs/<run-id>/base_sha`) as well as any pool `<lane-root>/lane-*/worktree` checkouts.
   - Pin and custody refs span `refs/tillr/runs/*`, `refs/tillr/runs-long/*`, `refs/tillr/items/*`, `refs/tillr/items-long/*`, `refs/tillr/item-nodes/*`, `refs/tillr/item-nodes-long/*`, `refs/tillr/landed/*`, `refs/tillr/published/*`, `refs/tillr/preserved/*`, `refs/tillr/ended/*`, `refs/tillr/held/*`, `refs/tillr/recovery/*`, `refs/heads/recovery/*`, and `refs/tillr/owner-recovery/*`.
   - Pre-add untracked enumeration (`preserved.InventoryUntracked`) and 64-entry SQLite file-list capping (`MaxEventFiles = 64`) are live in `tools/tillr-drain/preserved/record.go` and `drain/preserved.go` (`ae928631`).
4. **Queue store schema (`tools/tillr-item/item/` and `tools/tillr-drain/internal/storelog/dispatches.go`):**
   - `tools/tillr-item/main.go` has no `export` or `import` face.
   - `tillr-item` registers `items` (`rank`, `seat`, `task`, `generation`, etc.), `design_without_item`, `item_criteria`, `item_edges` (`kind`), `item_requests`, `decisions`, and `mail_deliveries` (`schema.go`); `request_words` (`request.go`); `request_rewrite_calls`, `request_amendments`, and `request_criterion_replacements` (`amendment.go`); `idea_intake` (`idea.go`, plus `<store-dir>/intake/<id>.txt`); `item_splits`, `item_split_gaps`, and `split_calls` (`split.go`); `comment_batches`, `comment_taken`, `comment_intake`, and `comment_intake_documents` (`comments.go`); `item_question_waits` and `item_question_overrides` (`question_waits.go`, `bc481231`); and `item_sync_residue` (`sync_residue.go`). `workflow_selections` is registered by `tools/tillr-drain/internal/storelog/dispatches.go`.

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
5. **Per-step question holds ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`tillr-per-step-question-holds.md`](./tillr-per-step-question-holds.md)):**
   - Tasks `t1` (`GreenProof.TreeSHA` / `CarriedFrom`) and `t2` (`internal/rewritehistory` commit-map/candidate-replay/citation-scan engine and `drain.candidate-carried` pending-history fold) are pure mechanisms (`D-HR1` to `D-HR3`) shared across Options A, B, and C without assuming any answer to [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1), [`OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2), or [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3).
   - Tasks `t3` (`tillr item export` / `import` on [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1)), `t4` (CLI store/candidate/worktree/ref rewrite migration on [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) and [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3)), and `t5` (`refs/tillr/green` carry-over policy on [`OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2)) declare only the open questions their contracts depend on.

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

Implement `export` and `import` faces in `tools/tillr-item` (`main.go` and `item/`) per the owner's ruling on [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) (`D-HR5`; if [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) rules Option B, mark this task cancelled by ruling), serializing and atomically restoring the versioned `item.queue-export` envelope across `tillr-item`'s live schema (`items` including `rank`, `seat`, `task`, `generation`; `design_without_item`; `item_criteria`; `item_edges` including `kind`; `item_requests`, `request_words`, `request_rewrite_calls`, `request_amendments`, `request_criterion_replacements`; `idea_intake` with inline `<store-dir>/intake/<id>.txt` bytes; `item_splits`, `item_split_gaps`, `split_calls`; `comment_batches`, `comment_taken`, `comment_intake`, `comment_intake_documents`; `item_question_waits`, `item_question_overrides`; `item_sync_residue`; conditional `workflow_selections`; `decisions`; and `mail_deliveries`) through `tillr-item` events/materializers, and document both faces in [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md). Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr test ./tillrdocs/...`
- **Waits on questions:**
  - [`docs/design/tillr-trunk-history-rewrite.md#OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) — decides whether tillr ships supported `tillr item export` / `import` (Options A and C) or in-place commit-map carry-over alone (Option B)
- **Criteria:**
  - **c1:** `tillr-item export` writes a deterministic `item.queue-export` (`record_version = 1`) JSON envelope covering active items (and finished items when `--include-finished` is set), inline `<store-dir>/intake/<id>.txt` contents, edges (`kind`), criteria, requests/amendments, splits, comments, question waits/overrides, decisions, mail, conditional `workflow_selections`, and exact `items.rank` ordering without touching Git-tracked files.
  - **c2:** `tillr-item import` validates hashes and foreign keys, restores store-declared and synced items idempotently inside one `s.WriteTx` (resetting `leased` items to `in-queue` and stripping unmapped pre-rewrite commit pins), and round-trips a multi-table store fixture losslessly.
  - **c3:** [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md) document `export` and `import`, `tillrdocs` passes, and `just pack-sync` is clean.

### Task t4: Implement commit-map store, candidate, worktree, and scrub-safe ref migration

Wire the operator CLI migration surface in `tools/tillr-drain` (`rewrite_history_face.go` + `internal/rewritehistory` + `main.go`) per the owner's rulings on [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) and [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) (`D-HR1`, `D-HR2`, `D-HR4`, `D-HR6`): under Option A or B of [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1), implement `tillr drain rewrite-history --commit-map <path>` verifying no live loop, worker lease, or detached `--tillr-heavy-proof` (`heavy-running.lock`) is active, acquiring `land.lock` before `s.WriteTx`, updating `trunk_rewrites` transitively across chained rewrites, translating `trunk_history` and `rolling_state`, appending `drain.trunk-history-rewritten` and `drain.candidate-rewrite-conflict` (registered in `eventcontract/contract.json`), carrying waiting candidates via `t2` with `gate.verdict.json` renamed to `gate.verdict.pre-rewrite.json`, snapshotting dirty stopped worktrees onto `B_new` under `refs/tillr/preserved/<run_id>`, resetting item-owned `<lane-root>/<item-id>/worktree` (and `nodes/*/worktree`, `base_sha`, `item_base_sha`, `.tillr/runs/<run-id>/base_sha`) plus pool `lane-*/worktree` checkouts and `refs/heads/tillr/*` branches, enforcing [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) ref hygiene across all `refs/tillr/*` and recovery refs, and rewinding/clearing `refs/tillr/green` conservatively until `t5` (or under Option C of [`OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1), implementing `tillr drain export-candidates` / `import-candidates --commit-map` plus [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) ref cleanup).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place domain logic in `tools/tillr-drain/internal/rewritehistory` and CLI wiring in root `tools/tillr-drain/`), keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1, t2
- **Verify:** `go -C tools/tillr-drain test . ./internal/rewritehistory/... ./drain/... -run 'TestArchitecture|TestRewriteHistory|TestCandidateCarried' && go -C tools/tillr test ./eventcontract/... ./tillrdocs/...`
- **Waits on questions:**
  - [`docs/design/tillr-trunk-history-rewrite.md#OQ-HR1`](./tillr-trunk-history-rewrite.md#OQ-HR1) — chooses between in-place `tillr drain rewrite-history --commit-map` (Options A and B) and new-store `export-candidates` / `import-candidates` (Option C)
  - [`docs/design/tillr-trunk-history-rewrite.md#OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) — sets default pre-rewrite `refs/tillr/*` pin deletion vs `--scrub` opt-in and refusal behavior on surviving `ended/` or custody/recovery refs
- **Criteria:**
  - **c1:** Refuses with exit `1` before mutating Git refs or SQLite when a live loop session, active worker run, or detached `heavy-running.lock` holder is present, and otherwise completes Git work under `land.lock` before opening `s.WriteTx`.
  - **c2:** Reproduces the 2026-11-25 scenario in an integration test: across a content-scrubbing rewrite (including chained rewrites and pruned empty commits), five waiting candidates carry onto `B_new`, invalidate pre-rewrite `gate.verdict.json`, and pass through `launchExamination` to `Trunk.Squash` with zero LLM worker runs while conflicted candidates record `drain.candidate-rewrite-conflict` and return only that item to a worker on `T_new`.
  - **c3:** Applies the [`OQ-HR3`](./tillr-trunk-history-rewrite.md#OQ-HR3) ref policy across `accepted/*`, `lost`, `landed/*`, `published/*`, `runs/*`, `runs-long/*`, `items/*`, `items-long/*`, `item-nodes/*`, `item-nodes-long/*`, `preserved/*`, `refs/heads/tillr/*`, and `ended/*` / `held/*` / `recovery/*` / `refs/heads/recovery/*` / `owner-recovery/*` so `git for-each-ref` holds zero unintended pre-rewrite commits blocking `git gc --prune=now`.
  - **c4:** [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) documents the new drain face(s), `TestArchitecture` and `tillrdocs` pass, and `just pack-sync` is clean.

### Task t5: Wire refs/tillr/green and green-<oid>.json carry-over policy across history rewrites

Implement proved-pointer handling across trunk history rewrites in `tools/tillr-drain/internal/rewritehistory` and `tillr drain rewrite-history` per the owner's ruling on [`OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2) (`D-HR3`): always rewind or clear `refs/tillr/green` when `old_tree != G_new^{tree}`, and when `old_tree == G_new^{tree}` (resolved from `G_old^{tree}` or `GreenProof.TreeSHA` in `green-<G_old>.json` when `G_old` was already pruned) either verify fast `commit-identity` over the rewritten commits reachable from `G_new`, report `orphaned_doc_citations`, write `green-<G_new>.json` (`carried_from: G_old`), and move `refs/tillr/green` to `G_new` (Option A), or clear/rewind `refs/tillr/green` so `HeavyRunner` re-proves `T_new` against warm `treeMemory` (Option B), updating [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and operator skill docs (`yolo-packs/tillr/skills/tillr-operating/SKILL.md` + `just pack-sync`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep any `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t1, t4
- **Verify:** `go -C tools/tillr-drain test . ./internal/rewritehistory/... ./drain/... -run 'TestArchitecture|TestRewriteHistory|TestGreenCarry' && go -C tools/tillr test ./watch/... ./tillrdocs/...`
- **Waits on questions:**
  - [`docs/design/tillr-trunk-history-rewrite.md#OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2) — decides whether `refs/tillr/green` carries immediately on `old_tree == G_new^{tree}` plus fast `commit-identity` verification (Option A) or waits for a heavy proof pass (Option B)
- **Criteria:**
  - **c1:** When `old_tree != G_new^{tree}` or fast `commit-identity` fails on rewritten commits, `refs/tillr/green` is never carried to `G_new` (rewinding to the newest unrewritten proved ancestor or clearing `refs/tillr/green` on a root rewrite).
  - **c2:** When `old_tree == G_new^{tree}` (including when `G_old` was pruned and `GreenProof.TreeSHA` is read from `green-<G_old>.json`), `rewrite-history` implements the ruled [`OQ-HR2`](./tillr-trunk-history-rewrite.md#OQ-HR2) behavior (`green-<G_new>.json` with `carried_from` + `readGreenProof` acceptance in `tillr-watch` under Option A, or clean rewind/clear under Option B) and reports orphaned Markdown commit-SHA citations, with updated operator docs and clean `just pack-sync`.
