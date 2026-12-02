---
title: "Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite"
status: accepted
stage: CURRENT
verified: 2026-12-02
verified_commit: 572a8d186a4da555ffb276822a1563c6a55cbc0b
covers:
  - tools/tillr-drain/rewrite_history_face.go
  - tools/tillr-drain/internal/rewritehistory/
  - tools/tillr-drain/heavy/status.go
  - tools/tillr-drain/heavyrun/heavy.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/pass.go
  - tools/tillr-drain/drain/pending_cache.go
  - tools/tillr-drain/internal/runhistory/pending.go
  - tools/tillr-drain/fixer/fixer.go
  - tools/tillr/watch/git.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-item/export.go
  - tools/tillr-item/item/export.go
tags: [tillr, drain, item, gate, store, git, reference]
summary: "How tillr carries .tillr/state.db, waiting candidates, worktrees, refs/tillr/*, and refs/tillr/green across a pre-publish trunk history rewrite via tillr drain rewrite-history --commit-map, and how tillr item export and import serialize and restore store-owned queue state."
vantage:
  status-chip: true
---

# Carrying the store, unlanded candidates, and the proved pointer across a trunk history rewrite

**Status:** Verified 2026-12-02 against `572a8d186a4da555ffb276822a1563c6a55cbc0b`. All five implementation slices landed (`94fb5569`, `013d37ce`, `4db05e40`, `c9c82638`, `4fa4471c`). Governing owner rulings live in the referenced documents below; [`OQ-HR1`](#OQ-HR1)–[`OQ-HR3`](#OQ-HR3) (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) in `650205b2`) and [`D-HR1`](#D-HR1)–[`D-HR5`](#D-HR5) in [Why it's this way](#why-its-this-way) are designer's decisions that the owner may overturn.

When a pre-publish history rewrite (such as `git filter-repo`) rewrites commits on the **trunk** — altering interior patches, pruning empty commits, or rewriting the root commit — `tillr drain rewrite-history --commit-map` carries `.tillr/state.db`, waiting candidates, worktrees, `refs/tillr/*`, and `refs/tillr/green` onto the rewritten history in one atomic pass without mutating append-only `events` or keeping scrubbed blobs pinned. Alongside in-place carry-over, `tillr item export` and `tillr item import` provide a supported, versioned JSON snapshot for deliberate store resets without scraping private SQLite tables.

| Component | Lives in |
| :--- | :--- |
| `tillr drain rewrite-history` CLI face | [`tools/tillr-drain/rewrite_history_face.go`](../../tools/tillr-drain/rewrite_history_face.go) (`rewriteHistoryFace`) |
| Commit-map parser, candidate replay, citation scanner, and rewrite orchestrator | [`tools/tillr-drain/internal/rewritehistory`](../../tools/tillr-drain/internal/rewritehistory/) (`ParseCommitMap`, `ReplayCandidate`, `ScanOrphanedDocCitations`, `RewriteHistory`) |
| `drain.candidate-carried`, `drain.candidate-rewrite-conflict`, and `drain.trunk-history-rewritten` event folding | [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), [`tools/tillr-drain/internal/runhistory/pending.go`](../../tools/tillr-drain/internal/runhistory/pending.go), [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), [`tools/tillr-drain/drain/pending_cache.go`](../../tools/tillr-drain/drain/pending_cache.go) |
| Root-tree-bound `GreenProof` receipts (`tree_sha`, `carried_from`) | [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go) (`GreenProof`), [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-drain/fixer/fixer.go`](../../tools/tillr-drain/fixer/fixer.go), [`tools/tillr/watch/git.go`](../../tools/tillr/watch/git.go) |
| `tillr item export` and `tillr item import` queue snapshot commands | [`tools/tillr-item/export.go`](../../tools/tillr-item/export.go) (`exportFace`, `importFace`), [`tools/tillr-item/item/export.go`](../../tools/tillr-item/item/export.go) (`Export`, `Import`, `QueueExportKind`, `QueueImportKind`) |

**Reads with:** [the gate reference](./gate.md#remembered-passes), [queue persistence](./tillr-queue-persistence.md#what-lives-in-git-vs-the-store), [authority, not approval](./authority-not-approval.md#what-owner-only-is-for), [landing principles](../design/landing-principles.md), [the `tillr-drain` README](../../tools/tillr-drain/README.md), [the `tillr-item` README](../../tools/tillr-item/README.md#exporting-and-importing-queue-snapshots), and [the `tillr-operating` skill](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md#trunk-history-rewrites).

---

## 1. Proof transfer rules when `old_tip^{tree} == new_tip^{tree}`

Let `G_old` be a proved trunk commit (`refs/tillr/green == G_old`) and `G_new` be its replacement on the rewritten trunk with an identical root Git tree OID (`G_old^{tree} == G_new^{tree}`). Because a Git tree OID recursively binds every tracked path, file mode, symlink target, and blob OID, tree equality sets an exact boundary between what `G_old`'s proof still establishes and what it does not:

| Surface | Gate / reader scope | Worth of `G_old`'s proof when `G_old^{tree} == G_new^{tree}` | Built handling |
| :--- | :--- | :--- | :--- |
| **Deterministic tree checks** (`go-build`, `format`, `pack-sync`, `scratch`, `design-citations`, `tillr-docs`, `observatory-web`, and `go-test-*` suites) | `"scope": "tree"` ([gate reference](./gate.md#change-checks-and-tree-checks)) | **Full proof value** (when declared `tools` versions and `needs` refs match) | Every tree check evaluates a detached tree checkout; `tillr-gate`'s `treeMemory` ([`D-GR8`](./gate.md#D-GR8)) already caches passes by content fingerprint, independent of commit SHA. |
| **Commit authorship and committer metadata** (`commit-identity`) | `"scope": "change"` | **Zero proof value** | `rewrite-history` re-runs fast `commit-identity` verification over the rewritten commits reachable from `G_new` before carrying `refs/tillr/green`. |
| **Commit-SHA citations in tracked Markdown** (`citations`) | `"scope": "change"` (added lines) | **Zero proof value** | `ScanOrphanedDocCitations` scans tracked Markdown files at `T_new` for rewritten `old_sha` citations that are no longer ancestors of `T_new` and reports them in `orphaned_doc_citations`. |
| **Interior commits and lagged `refs/tillr/green`** | History bisection and interior `green` | **Zero proof value where trees differ** | Whenever `old_tree != G_new^{tree}`, `rewrite-history` refuses to carry `refs/tillr/green` and rewinds or clears it instead. |
| **OID-keyed proof receipts** (`<git-common-dir>/tillr-gate/green-<oid>.json`) | `fixer.ReadGreenProofFile`, `tools/tillr/watch/git.go` | **Unusable until re-bound to `G_new`** | `rewrite-history` writes `green-<G_new>.json` carrying `TreeSHA: G_new^{tree}` and `CarriedFrom: G_old` before moving `refs/tillr/green`. |

### Tree-bound `GreenProof` receipts (`D-HR3`)

`heavy.GreenProof` in [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go) records `TreeSHA` (`json:"tree_sha,omitempty"`) and `CarriedFrom` (`json:"carried_from,omitempty"`). Both proof publication sites — in-process `HeavyRunner` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)) and detached survivor settlement (`settleDetachedHeavyAttempt` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) — resolve `<tip>^{tree}` and write `tree_sha` into `<git-common-dir>/tillr-gate/green-<tip>.json` before updating `refs/tillr/green`. `fixer.ReadGreenProofFile` and `parseGreenProofFile` ([`tools/tillr/watch/git.go`](../../tools/tillr/watch/git.go)) read both fields while remaining backward-compatible with older proof files that omit them. Recording `tree_sha` lets `rewrite-history` verify `old_tree == G_new^{tree}` even after `git filter-repo` has pruned `G_old` from `.git/objects/`.

---

## 2. In-place store, candidate, and worktree carry-over (`tillr drain rewrite-history`)

### Preconditions, locking, and commit-map contract (`D-HR1`)

`tillr drain rewrite-history --root <repo> --commit-map <path>` (`tools/tillr-drain/rewrite_history_face.go`, `RewriteHistory` in [`tools/tillr-drain/internal/rewritehistory/rewrite.go`](../../tools/tillr-drain/internal/rewritehistory/rewrite.go)) runs only against a quiescent drain:

1. **Quiescence and lock order:** Refuses with exit `1` before touching Git refs or SQLite if any live `tillr-drain` session (`drain_sessions`), active worker lease (`dispatches`), or detached heavy proof (`<git-common-dir>/tillr-gate/heavy-running.lock`) is active. Acquires `land.lock` and performs all Git object creation and ref inspection before opening `s.WriteTx`.
2. **Commit-map format (`ParseCommitMap`):** Reads whitespace-separated `<old-sha> <new-sha>` pairs (skipping blank lines and the optional `old new` header emitted in `.git/filter-repo/commit-map`).
   - **Root rewrites:** Requires no `git merge-base` between `T_old` and `T_new`.
   - **Pruned empty commits:** Maps all-zero target OIDs (`0000...`, produced by `git filter-repo --prune-empty=always`) onto their nearest surviving first-parent replacement on `T_new` with `evidence = "rewrite-history:pruned-to-ancestor"` (`EvidencePruned`), or `EvidenceRootless` when pruned before the first surviving root.
   - **Pre-pruned repositories:** Does not require `old_sha` to remain in `.git/objects/` when `new_sha` is supplied by `--commit-map` (or `--keep-refs`).
3. **Store state without mutating `events`:** Inside `s.WriteTx`, `events` stays strictly append-only. Existing `trunk_rewrites` targets are updated transitively before inserting the new `(old_sha, new_sha)` pairs, `trunk_rewrite_unmatched` is cleared, `trunk_history` and `refs/tillr/trunk-history/observed` move to `T_new`, `refs/tillr/trunk-history/lost` is deleted, `rolling_state.watermark_sha` and `last_tip_sha` are translated when tree-identical (or rewound/cleared otherwise), and one `drain.trunk-history-rewritten` event is appended (`object_type = "trunk"`, `object_id = &T_new`).

### Carrying waiting candidates and worktrees (`D-HR2`)

1. **Waiting candidates (`work.Candidate != nil`):**
   - Resolves `B_new` on `T_new` from `work.Candidate.BaseSHA`.
   - Computes `H_new` by adopting a commit already present in `--commit-map` or `--keep-refs <prefix>`, or else replaying `B_old..H_old` onto `B_new` in memory via `git merge-tree --write-tree --merge-base=<B_old> <B_new> <H_old>` and `git commit-tree` preserving message, author, author date, and committer (`ReplayCandidate`, replaying `WorkerHeadSHA` first and re-applying `RetirementTreeSHA` when paired).
   - Appends `drain.candidate-carried` (`object_type = "run"`, `object_id = &run_id`, registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) and folded in `internal/runhistory/pending.go`, `drain/pass.go`, and `drain/pending_cache.go`), re-binding `(BaseSHA, HeadSHA, WorkerHeadSHA, ObservedTrunk)` with `Gated = false`, `Examining = false`, and `Examiner = nil`, and renaming any pre-rewrite `<runDir>/gate.verdict.json` to `gate.verdict.pre-rewrite.json`.
   - Updates `refs/tillr/runs/*`, `runs-long/*`, `items/*`, `items-long/*`, `item-nodes/*`, `item-nodes-long/*`, `.tillr/runs/<run-id>/base_sha`, `item_base_sha`, and the candidate's item or pool worktree and `refs/heads/tillr/*` branch to `H_new`. When the loop restarts, carried candidates enter `launchExamination` (the fast gate) with zero LLM worker runs, hitting warm `treeMemory` for unchanged tree checks and stamping a fresh verdict bound to `(B_new, H_new^{tree})`.
   - On a three-way merge conflict, `rewrite-history` appends `drain.candidate-rewrite-conflict` (`reason = "rewrite-merge-conflict"`) and resets only that item to `T_new` for a fresh worker run.
2. **Interrupted dirty worktrees:** Snapshots uncommitted or committed worktree edits above `B_old` (bounded by `preserved.InventoryUntracked` and `MaxEventFiles = 64`), replays the tree onto `B_new`, writes `refs/tillr/preserved/<run_id>`, and resets the worktree and its `refs/heads/tillr/*` branch to `T_new`.
3. **Idle item and pool worktrees:** Resets idle `<lane-root>/<item-id>/worktree` (including `nodes/*/worktree` and `base_sha` / `item_base_sha` files), pool `<lane-root>/lane-*/worktree` checkouts, and `refs/heads/tillr/*` branches cleanly to `T_new`.

---

## 3. Carrying `refs/tillr/green` and scrub-safe ref hygiene

### Proved-pointer carry-over (`D-HR3`, [`OQ-HR2`](#OQ-HR2))

When `refs/tillr/green` (`G_old`) maps to `G_new` on `T_new`:

- **When `old_tree != G_new^{tree}` or fast `commit-identity` fails** over the rewritten commits reachable from `G_new`: `rewrite-history` never carries `refs/tillr/green`. It rewinds `refs/tillr/green` to the newest unrewritten ancestor of `T_new` that still has a valid `green-<oid>.json`, or deletes `refs/tillr/green` on a root rewrite.
- **When `old_tree == G_new^{tree}`** (from `G_old^{tree}` or `GreenProof.TreeSHA` in `green-<G_old>.json` if `G_old` was pruned) **and fast `commit-identity` passes:** `rewrite-history` scans tracked Markdown for orphaned rewritten commit SHAs (`orphaned_doc_citations`), writes `<git-common-dir>/tillr-gate/green-<G_new>.json` (`Commit: G_new`, `TreeSHA: G_new^{tree}`, `ProvedAt: green_old.ProvedAt`, `Passed: green_old.Passed`, `CarriedFrom: G_old`), and moves `refs/tillr/green` to `G_new`.

### Scrub-safe ref hygiene (`D-HR4`, [`OQ-HR3`](#OQ-HR3))

By default, `rewrite-history` leaves zero unintended pre-rewrite commits reachable from `refs/tillr/*` so `git gc --prune=now` can purge scrubbed blobs:

1. Deletes `refs/tillr/trunk-history/accepted/*` and `refs/tillr/trunk-history/lost`.
2. Moves `refs/tillr/landed/*` and `refs/tillr/published/*` to their mapped commits on `T_new` (or deletes them if a commit pruned completely).
3. Deletes settled pre-rewrite `refs/tillr/{runs,runs-long,items,items-long,item-nodes,item-nodes-long}/*` and finished `refs/tillr/preserved/*` pins; moves active pins, `refs/heads/tillr/*`, and active `preserved/*` refs onto rewritten commits.
4. For surviving custody/recovery refs (`refs/tillr/ended/*`, `refs/tillr/held/*`, `refs/tillr/recovery/*`, `refs/heads/recovery/*`, `refs/tillr/owner-recovery/*`) that still reach pre-rewrite commits, attempts to replay `S^1..S` onto `map(S^1)` and **refuses** (unless `--allow-old-refs` is passed) if any ref still reaches an unmapped pre-rewrite commit, listing the exact ref names.
5. Prints a notice when gitignored `.tillr/loop/*/diff.patch` files exist on disk without deleting local run logs silently.

---

## 4. Queue snapshot export and import (`tillr item export` and `import`) (`D-HR5`)

`tillr item export` and `tillr item import` ([`tools/tillr-item/export.go`](../../tools/tillr-item/export.go), [`tools/tillr-item/item/export.go`](../../tools/tillr-item/item/export.go)) serialize and restore store-owned queue state through an untracked, versioned JSON file (`kind = "item.queue-export"`, `record_version = 1`), keeping hand-dragged queue order out of Git ([`OQ-PR13`](../tillr/decision-provenance-review.md#decision-ledger), [`D-RS5`](./tillr-queue-persistence.md#what-stays-private-d-rs5)):

- **`tillr item export --store <path> [--out <path>] [--include-finished] [--now <RFC3339>]`:** Opens `.tillr/state.db` read-only and writes a deterministic `item.queue-export` envelope to `--out` (or stdout). Covers active items (plus finished items with `--include-finished`) in exact `items.rank` order, `design_without_item`, `item_criteria` (`claim_class`, `live_check`), `item_edges` (`kind`), `item_requests`, `request_words`, `request_rewrite_calls`, `request_amendments`, `request_criterion_replacements`, `request_left_undone`, `request_amendment_deferrals`, `request_amendment_gaps`, `request_deferred_releases`, `idea_intake` with inline `<store-dir>/intake/<id>.txt` bytes, `item_splits`, `item_split_gaps`, `split_calls`, `comment_batches`, `comment_taken`, `comment_intake`, `comment_intake_documents`, `item_followups`, `document_dependencies`, `document_change_notices`, `item_question_waits`, `item_question_overrides`, `holds`, `item_sync_residue`, `decisions`, `mail_deliveries`, and conditional `workflow_selections`.
- **`tillr item import --store <path> [--input <path>] [--now <RFC3339>]`:** Reads the `item.queue-export` envelope from `--input` (or stdin), validates envelope metadata, SHA-256 word hashes, and foreign keys, and restores store-declared and synced items idempotently inside one `s.WriteTx` (emitting `item.add`, `item.update`, `decision.record`, `mail.send`, and `mail.ack` events, resetting `leased` items to `in-queue`, stripping unmapped pre-rewrite commit pins, writing inline `<store-dir>/intake/<id>.txt` files, and returning an `item.queue-import` report).

---

## 5. Failure and edge cases

| Case | Behavior |
| :--- | :--- |
| `git filter-repo` already pruned old objects before `rewrite-history` ran | Succeeds for the store, `refs/tillr/green` (via `GreenProof.TreeSHA`), and candidates present in `--commit-map` or `--keep-refs`. Unmapped candidates whose `H_old` object is missing cause a refusal before mutating the store unless `--drop-missing-candidates` is passed (which resets only those items to `in-queue` on `T_new`). |
| Content-only commit on `main` became empty and was pruned | Mapped to its nearest surviving first-parent commit on `T_new` in `trunk_rewrites` (`rewrite-history:pruned-to-ancestor`) so lane bases and historical `landings` lookups remain valid. |
| Root commit rewritten (no `git merge-base` between `T_old` and `T_new`) | `--commit-map` supplies explicit pairs without calling `git merge-base`. |
| Waiting candidate edited lines removed by the scrub | `git merge-tree --write-tree` reports conflict; `drain.candidate-rewrite-conflict` returns only that item to a worker on `T_new` while clean sibling candidates enter the fast gate. |
| Multiple consecutive rewrites | Each run updates existing `trunk_rewrites.new_sha` values transitively before inserting new pairs, keeping `RewriteResolve` single-hop while `RewriteAliases` retains intermediate SHAs. |
| Live loop, worker lease, or detached heavy proof is active | Refuses with exit `1` before touching Git refs or SQLite, naming the active session, run, or `heavy-running.lock` holder. |
| Rewritten commits violate `allowed-commit-identities.json` | Fast `commit-identity` fails; `refs/tillr/green` is not carried to `G_new` and offending commit SHAs are reported. |
| Tracked Markdown cites a rewritten commit SHA | `ScanOrphanedDocCitations` lists each `path:line: cited -> old` in stdout and `orphaned_doc_citations`. |

---

## What this does not do

- Does not run `git filter-repo` or rewrite Git commits itself; the operator runs the rewrite tool and passes its commit map.
- Does not mutate or delete historical rows in `events`.
- Does not let `Land` bypass `ReasonVerdictMismatch`; carried candidates re-run the fast gate (hitting warm `treeMemory`) to obtain a verdict bound to `(B_new, H_new^{tree})`.
- Does not run `git gc --prune=now` automatically; dropping pre-rewrite refs makes scrubbed blobs eligible for the operator's own `git gc`.
- Does not provide cross-store `export-candidates` / `import-candidates` commands (Option C was not selected).

---

## Why it's this way

Every row below is a **designer's decision** (from the 2026-11-25 command-line request and the 2026-12-02 open-question gate pruning in `650205b2`) that the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

| ID | Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="OQ-HR1"></a>[`OQ-HR1`](#OQ-HR1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Ship both in-place commit-map carry-over (`tillr drain rewrite-history --commit-map`) and supported queue export/import (`tillr item export` / `import`; Option A). | 2026-12-02, designer | Preserves `events`, spend, `landings`, and alert history across pre-publish rewrites while giving deliberate store resets a supported surface instead of SQLite table scraping. |
| <a id="OQ-HR2"></a>[`OQ-HR2`](#OQ-HR2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Carry `refs/tillr/green` immediately on `old_tree == G_new^{tree}` once fast `commit-identity` passes over the rewritten range (Option A). | 2026-12-02, designer | Tree equality preserves all tree-scoped check proof (`D-GR8`), while fast `commit-identity` and `orphaned_doc_citations` cover the history-scoped checks tree equality does not prove. |
| <a id="OQ-HR3"></a>[`OQ-HR3`](#OQ-HR3) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Drop pre-rewrite pins by default on `rewrite-history` and refuse (unless `--allow-old-refs`) if surviving `ended/`, `held/`, or `recovery/` refs still reach unmapped pre-rewrite commits (Option A). | 2026-12-02, designer | Ensures content-scrubbing rewrites leave no hidden `refs/tillr/*` pins blocking `git gc --prune=now`. |
| <a id="D-HR1"></a>`D-HR1` | **Designer's decision; owner may overturn.** Quiescent `tillr drain rewrite-history --commit-map` under `land.lock` before `s.WriteTx`, transitive `trunk_rewrites` upserts, root/pruned-ancestor resolution, and append-only `events` (`drain.trunk-history-rewritten`). | 2026-11-30, designer | Rejected relaxing `accept-rewrite` to ignore commit counts (leaves no interior map and pins `accepted/*`) and rejected mutating historical `events` rows in SQLite. |
| <a id="D-HR2"></a>`D-HR2` | **Designer's decision; owner may overturn.** Carry waiting candidates onto `B_new` via `--commit-map` / `--keep-refs` or `git merge-tree --write-tree` + `git commit-tree`, fold `drain.candidate-carried` with `Gated = false` and pre-rewrite `gate.verdict.json` moved aside, snapshot dirty stopped worktrees under `refs/tillr/preserved/<run_id>`, and reset `refs/heads/tillr/*`. | 2026-11-30, designer | Rejected bypassing `ReasonVerdictMismatch` in `Land`; re-running the fast gate against warm `treeMemory` takes seconds and keeps change-scope checks intact. |
| <a id="D-HR3"></a>`D-HR3` | **Designer's decision; owner may overturn.** Record `tree_sha` and `carried_from` on `heavy.GreenProof` at both in-process and detached settlement sites; carry `refs/tillr/green` only on tree equality plus fast `commit-identity`, and report orphaned Markdown SHA citations. | 2026-11-30, designer | Keeps tree equality verifiable after `git filter-repo` prunes `G_old` and surfaces silent Markdown SHA rot immediately. |
| <a id="D-HR4"></a>`D-HR4` | **Designer's decision; owner may overturn.** Delete `accepted/*`, `lost`, and settled pre-rewrite pins, move `landed/*`, `published/*`, `refs/heads/tillr/*`, and active pins/`preserved/*`, refuse on unmapped custody refs unless `--allow-old-refs`, and print a notice for `.tillr/loop/*/diff.patch`. | 2026-11-30, designer | Prevents scrubbed blobs from remaining reachable in Git refs while never silently deleting local run logs or operator custody refs. |
| <a id="D-HR5"></a>`D-HR5` | **Designer's decision; owner may overturn.** Versioned untracked `item.queue-export` JSON envelope covering `tillr-item`'s live schema (including inline `<store-dir>/intake/<id>.txt` bytes and `items.rank`) restored idempotently through `tillr-item` events/materializers. | 2026-11-30, designer | Rejected committing queue exports to Git (would violate [`OQ-PR13`](../tillr/decision-provenance-review.md#decision-ledger) and [`D-RS5`](./tillr-queue-persistence.md#what-stays-private-d-rs5)). |
