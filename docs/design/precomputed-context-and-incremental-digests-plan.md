---
title: "Precomputed context DAG and incremental digests — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-11
planning-actions: none
depends-on:
  - precomputed-context-and-incremental-digests.md
summary: "Six build slices (pc1 through pc6) implementing the Tier-2 local context cache, built-in zero-config leaves, incremental git-delta compaction, convention-over-configuration topic router, and seat prompt injections from precomputed-context-and-incremental-digests.md."
vantage:
  status-chip: true
---

# Precomputed context DAG and incremental digests — implementation plan

**Design:** [`precomputed-context-and-incremental-digests.md`](./precomputed-context-and-incremental-digests.md)
**Empirical baseline:** [`node-log-context-analysis.md`](../research/node-log-context-analysis.md) (`K = 323` transcripts, `81.0%` non-orchestration discovery overhead)

All four owner rulings ([`OQ-PC1`](./precomputed-context-and-incremental-digests.md#OQ-PC1) through [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4)) are settled in [`precomputed-context-and-incremental-digests.md`](./precomputed-context-and-incremental-digests.md). Tasks `pc1` through `pc6` implement the Context DAG substrate and seat integrations with zero open-question waits.

## Map and traps

- **`tools/tillr-drain` architecture test:** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add no new domain `.go` file in `drain/` (put new logic in `tools/tillr-drain/internal/contextdag` or another `internal/` package), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` or `config/tillr/` must stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.
- **Tier-2 cache only:** Per [`OQ-PC2`](./precomputed-context-and-incremental-digests.md#OQ-PC2), context digests and rendered snapshots are stored as atomic local files under `.tillr/context-cache/` (never as blobs in `.tillr/state.db`).

## Tasks

### Task pc1: Add Tier-2 local context cache and snapshot store

Create `tools/tillr-drain/internal/contextdag/` implementing the Tier-2 content-addressed local snapshot store under `.tillr/context-cache/` ([`OQ-PC2`](./precomputed-context-and-incremental-digests.md#OQ-PC2)). Each snapshot records `node_id`, `base_sha`, `watch_paths`, `created_at`, and `content_sha256`, written atomically via temp-file + rename so concurrent readers never observe partial files. Implement deterministic staleness detection using `git diff --name-only <base_sha>..<head_sha>` filtered against `watch_paths` (supporting directory prefixes and exact paths).

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/contextdag -run 'Cache|Snapshot|Stale' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Snapshots write and read atomically under `.tillr/context-cache/` with `node_id`, `base_sha`, `watch_paths`, and `content_sha256` metadata and zero writes to `.tillr/state.db`.
  - **c2:** Staleness check marks a cached node fresh when `git diff --name-only <base_sha>..<head_sha>` touches no `watch_paths`, and stale when any watched path changed.
  - **c3:** Unit tests verify atomic writes, cache hit/miss, and `watch_paths` staleness detection; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc2: Build zero-config deterministic context leaves

Implement built-in, zero-config deterministic context leaf builders in `tools/tillr-drain/internal/contextdag/` ([`OQ-PC1`](./precomputed-context-and-incremental-digests.md#OQ-PC1)) grounded in [`node-log-context-analysis.md`](../research/node-log-context-analysis.md):
- `repo:build-contract`: detects root taskfile (`.justfile` / `justfile` / `Makefile`), lists available recipes (`format`, `fast-checks`, `pack-sync`), reports `git config user.name`/`user.email` status, and summarizes `tools/gate/` / `config/tillr/gate-policy.json`.
- `repo:tree-and-packages`: compact directory tree, Go modules (`go.mod`), and per-package symbol/test-name index (`*_test.go` test names + exported/key symbols).
- `docs:index`: frontmatter (`status`, `stage`), title, H2 anchors, and `OQ-*` ledger IDs across `docs/` (including `docs/reference/operating-rulings.md` TOC and `docs/tillr/roadmap.md` priority summary).
- `seat:intake-rules`: compact digest of `config/tillr/request-flaws.json` and `config/tillr/deny-list.json` when present.
- `ops:open-defects`: bounded list of open `in-queue` / `blocked` items and active alarms from the store.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/contextdag -run 'Leaf|Contract|Index|Intake' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** All five deterministic leaves (`repo:build-contract`, `repo:tree-and-packages`, `docs:index`, `seat:intake-rules`, `ops:open-defects`) generate without any repo-local config file and without invoking an LLM.
  - **c2:** Missing optional repo files (such as `config/tillr/request-flaws.json` in a non-`tillr` consumer repo) degrade gracefully to empty/omitted sections.
  - **c3:** Unit tests cover each leaf builder on synthetic fixtures; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc3: Implement incremental git-delta pass-through and async compaction

Add incremental delta resolution in `tools/tillr-drain/internal/contextdag/` ([`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4)):
- When a cached snapshot at `base_sha` is stale relative to `head_sha`, compute the `watch_paths`-filtered diff stats (`commits`, `files`, `lines`).
- **Pass-through (`<= 20` files, `<= 400` changed lines, `<= 25` commits):** return the cached snapshot paired with the bounded `base_sha..head_sha` delta immediately without blocking on a rebuild.
- **Compaction trigger (`> 20` files, `> 400` lines, or `> 25` commits):** synchronously regenerate deterministic leaves or enqueue a non-blocking async compaction refresh for LLM digests while serving the latest available snapshot + delta notice so dispatches never stall on compaction.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/contextdag -run 'Delta|Compact' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Small deltas (`<= 20` files, `<= 400` lines, `<= 25` commits) pass through alongside the cached snapshot with zero rebuild wait.
  - **c2:** Deltas exceeding thresholds trigger deterministic refresh or non-blocking async compaction without stalling caller dispatch.
  - **c3:** Unit tests verify pass-through thresholds and async compaction scheduling; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc4: Add convention-over-configuration topic router and layered config overrides

Implement topic/tag derivation and layered configuration in `tools/tillr-drain/internal/contextdag/` ([`OQ-PC1`](./precomputed-context-and-incremental-digests.md#OQ-PC1)):
- Automatically derive context tags from item title/body, design doc frontmatter (`tags`), and touched file paths (`docs:design-pair:<slug>` pairing `<slug>.md` with `<slug>-plan.md`, `pkg:<module>/<subpkg>`).
- Load optional repo-tracked overrides from `.tillr/context-dag.json` and untracked local overrides from `.tillr/context-dag.local.json` (local overrides repo-tracked; both optional, zero-config works out of the box).
- Enforce a per-seat token/byte budget when assembling the final context bundle so prompts stay compact.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc2, pc3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/contextdag -run 'Router|Config|Budget' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Convention-based tag derivation resolves `docs:design-pair:<slug>` and `pkg:<module>/<subpkg>` automatically with zero config files.
  - **c2:** `.tillr/context-dag.json` and `.tillr/context-dag.local.json` layer cleanly (local > tracked > built-in conventions) and respect per-seat bundle size caps.
  - **c3:** Unit tests verify tag derivation, config layering, and budget truncation; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc5: Inject precomputed bundles into classify and triage seats

Wire `internal/contextdag` into `classify` and `triage` prompt construction in `tools/tillr-drain/drain/` ([`OQ-PC3`](./precomputed-context-and-incremental-digests.md#OQ-PC3)):
- Inject `repo:build-contract`, `repo:tree-and-packages`, `docs:index`, and `seat:intake-rules` into `classify` briefs, instructing `classify` to run tool-free in 1 turn when targets resolve and emit an explicit `"no-decision"` outcome (triggering targeted expansion or `plan` fallback) instead of guessing when cross-package ambiguity remains.
- Inject a deterministic Go Alert Evidence Bundle (`alert_episodes` context, recent `runs`/`events` excerpt, `ops:open-defects`, and `repo:build-contract`) into `triage` prompts in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go).

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./drain -run 'Classify|Triage.*Context|NoDecision' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `classify` prompts include the precomputed Context DAG bundle and explicitly support `"no-decision"` bail-out handling.
  - **c2:** `triage` prompts include the deterministic Alert Evidence Bundle without requiring redundant store/log CLI probing.
  - **c3:** Unit tests verify prompt assembly and `"no-decision"` handling; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc6: Inject precomputed fact-check and memoized scout slices into review, compliance, and design/plan

Wire `internal/contextdag` into `review`, `compliance`, and `scout -> design/plan` handoffs in `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/postgatereview/`:
- Generate a deterministic `fact_check_report` (path existence, `git merge-base --is-ancestor` checks for cited SHAs, `pack-mirror --check` parity, `docs:rulings-roadmap` index, and inline `candidate.diff` when bounded) into `post-gate-*` and `compliance` prompts.
- Persist `scout`'s verified file/symbol/line-span findings anchored to `base_sha` and inject them into downstream `design`/`plan` briefs on the same `item_id` (eliminating the `62.6%` re-read overlap measured in [`node-log-context-analysis.md`](../research/node-log-context-analysis.md)).

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/postgatereview ./drain -run 'FactCheck|Scout.*Slice|ReviewContext' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `post-gate-*` and `compliance` briefs receive deterministic `fact_check_report` preflight data and `docs:rulings-roadmap` digest.
  - **c2:** `design`/`plan` briefs on an item with a prior `scout` run receive the memoized `scout` file/symbol slice anchored to `base_sha`.
  - **c3:** Unit tests verify `fact_check_report` generation and `scout -> design/plan` slice injection; `just format`, `just pack-sync`, and `TestArchitecture` pass.

### Task pc7: Add reproducible before/after evaluation harness and provenance ledger

- **Seat:** build
- **Scope:** Add operator-invoked evaluation commands (`eval-mine`, `eval-run`, `eval-diff`) that mine a replayable task corpus from past completed runs in `.tillr/state.db`, replay selected tasks in isolated worktrees across named configurations (baseline vs. Context DAG, briefing, or skill variants), record a complete reproducibility provenance manifest (repo commit SHA, binary hash, model provider/ID, thinking/effort level, backend policy hash, briefing/skill snapshot hashes, Context DAG snapshot SHA, and test-environment snapshot), and emit side-by-side before/after deltas for turns, discovery calls, wall time, tokens, cost, and outcome quality. Keep the harness strictly manual/operator-invoked (never wired into CI fast/heavy gates) and store run artifacts in Tier-2 local scratch.
- **After:** pc6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-trace test -v ./... -run 'Eval' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `eval-mine` extracts a deterministic replayable task corpus (item ID, seat, `base_sha`, prompt/criteria, baseline metrics) from `.tillr/state.db` without mutating the store.
  - **c2:** `eval-run` replays mined tasks in isolated worktrees under a named configuration and writes a provenance manifest capturing commit SHA, binary hash, model/provider/effort, backend policy hash, briefing/skill hashes, Context DAG snapshot SHA, and environment snapshot.
  - **c3:** `eval-diff` compares two evaluation manifests and prints per-task and aggregate deltas (turns, search/bash calls, wall time, tokens, cost, outcome) alongside any provenance differences; unit tests, `just format`, and `just pack-sync` pass.
