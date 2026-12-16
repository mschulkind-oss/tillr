---
title: "Precomputed context DAG and incremental digests — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-16
planning-actions: none
depends-on:
  - precomputed-context-and-incremental-digests.md
summary: "Tasks pc1 through pc6 landed (Tier-2 cache, zero-config leaves, git-delta compaction, topic router, seat injections), and pc7's base evaluation harness landed in 1bdc8900; a completion audit added pc8 through pc16, and 2026-12-16 reconciliations aligned pc3 with OQ-PC4, fixed pc9/pc13 After ordering and pc12 verify temp-dir hygiene, added pc17 (epic/milestone slug inheritance) and pc18 (triage no-decision bail-out), and narrowed pc7 to the remaining base Section 7 corpus-metadata, provenance, and tillr-trace documentation gaps."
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

## Completion audit (2026-12-12)

Tasks `pc1` through `pc7` have landed, but an audit of the tree against [`precomputed-context-and-incremental-digests.md`](./precomputed-context-and-incremental-digests.md) found gaps, so the design is not yet built. Tasks `pc8` through `pc15` close them; `pc1` through `pc7` are not reopened. Run the [evaluation coverage task](#task-pc16-test-context-evaluation-coverage) before changing the cache so the comparison has a baseline.

- **Seat launches bypass the cache and delta resolver.** `ClassifyContextSection` and `BuildLeafBundle` in `tools/tillr-drain/internal/contextdag/seat_inject.go` call `BuildDeterministicLeaf` directly. Command `rg -n 'NewResolver|PlanNodes' tools/tillr-drain -g '*.go' -g '!*_test.go'` (2026-12-12) finds the contextdag definitions only; the other `NewResolver` hits belong to `internal/depgraph`. Preload resolution through the DAG and the cached-digest-plus-delta pass-through are not live.
- **Delta thresholds contradict the [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4) ruling.** `rg -n 'DefaultMaxDelta' tools/tillr-drain/internal/contextdag/delta.go` shows `DefaultMaxDeltaCommits = 25` and `DefaultMaxDeltaFiles = 20`; the ruling settles more than 15 matching commits, more than 400 changed lines, or snapshot age over 24 hours.
- **No topic tags on items.** `rg -n -- '--topic' tools/tillr-item` returns nothing; classify output carries no inferred topics and alerts do not inherit tags.
- **No digest producer.** `CompactionFunc` in `delta.go` is pluggable but no production code supplies one, so planned `topic-overview` nodes are never generated or compacted.
- **No observability surface.** `rg -n 'context_bytes_injected|context_delta_commits' tools` returns nothing, and `tools/tillr-drain/main.go` has no `context` subcommand.
- **No store-event or upstream-hash staleness.** `rg -n 'DepHashes|EventSeq' tools/tillr-drain/internal/contextdag -g '!*_test.go'` (2026-12-12) finds only the `DepHashes` field in `store.go`; nothing compares it and `base_event_seq` does not exist, so a store-backed leaf or a digest whose upstream leaf changed would be served as fresh.
- **No seat-facing context-expansion surface.** The [`OQ-PC3`](./precomputed-context-and-incremental-digests.md#OQ-PC3) ruling requires a targeted expansion surface when preloaded context is not enough; `pc5` only adds the `no-decision` bail-out and no task builds the surface.
- **Triage evidence is incomplete.** `BuildAlertEvidenceBundle` lacks the failing log tail, attempt count, five most recent trunk commits and matched topic digest.

**Reconciliation addendum (2026-12-16):** `pc3` has been aligned to the settled [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4) thresholds (`> 15` matching commits, `> 400` changed lines, snapshot age `> 24h`, changed-file count as a non-trigger, `--stat`-only above `50` commits; already encoded in [`delta.go`](../../tools/tillr-drain/internal/contextdag/delta.go) by `a02dc26c` and `5c24b0af`). Two remaining coverage gaps against [`precomputed-context-and-incremental-digests.md`](./precomputed-context-and-incremental-digests.md) are tracked in [`pc17`](#task-pc17-inherit-epic-and-milestone-slugs-on-synced-items) (epic/milestone slug inheritance for synced items) and [`pc18`](#task-pc18-add-explicit-no-decision-bail-out-outcome-for-triage) (explicit `"no-decision"` bail-out for `triage`). In addition, a 2026-12-16 audit of [`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go) against [Section 7](./precomputed-context-and-incremental-digests.md#7-reproducible-beforeafter-evaluation-harness-pc7-2026-12-11-owner-direction) confirmed that while the initial `eval-mine`, `eval-run`, and `eval-diff` harness landed in `1bdc8900`, four base Section 7 requirements remain unbuilt on `HEAD`: item criteria and landed-commit/outcome anchors in `mineEval`, `compaction_mode` plus default brief-template hashing and CPU/memory limits in `EvalProvenance`, `compaction_mode` reporting in `provenanceFields`, and `eval-*` documentation in [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md) (`rg -n 'eval-mine|eval-run|eval-diff' tools/tillr-trace/README.md` returned nothing on 2026-12-16). Updating the 2026-12-12 audit note above, [`pc7`](#task-pc7-add-reproducible-beforeafter-evaluation-harness-and-provenance-ledger) is narrowed below to close those remaining base Section 7 gaps on top of `1bdc8900`, independent of downstream [`pc16`](#task-pc16-test-context-evaluation-coverage) answer-key scoring.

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

Add incremental delta resolution in `tools/tillr-drain/internal/contextdag/` matching the settled [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4) ruling (the initial implementation landed in `a02dc26c` and `pc8` aligned its thresholds to [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4) in `5c24b0af` in [`delta.go`](../../tools/tillr-drain/internal/contextdag/delta.go) and [`delta_test.go`](../../tools/tillr-drain/internal/contextdag/delta_test.go); do not reintroduce the superseded 20-file / 25-commit thresholds):
- When a cached snapshot at `base_sha` is stale relative to `head_sha`, compute the `watch_paths`-filtered diff stats (`commits`, `files`, `lines`). Changed-file count (`DeltaStats.Files`) is recorded for reporting only and is not a compaction trigger; summaries switch to `--stat`-only mode above `50` commits (`DefaultStatOnlyCommits = 50`).
- **Pass-through (`<= 15` `watch_paths`-matching commits, `<= 400` changed lines, and snapshot age `<= 24h`, with `base_sha` an ancestor of `head_sha`):** return the cached snapshot paired with the bounded `base_sha..head_sha` delta immediately without blocking on a rebuild (`DefaultMaxDeltaCommits = 15`, `DefaultMaxDeltaLines = 400`, `DefaultMaxSnapshotAge = 24 * time.Hour`, `DeltaThresholds.Exceeds`).
- **Compaction trigger (`> 15` matching commits, `> 400` changed lines, snapshot age `> 24h`, or a history rewrite where `base_sha` is not an ancestor of `head_sha`):** synchronously regenerate deterministic leaves or enqueue a non-blocking async compaction refresh for LLM digests while serving the latest available snapshot + delta notice so dispatches never stall on compaction.

- **Seat:** `build`
- **Workflow:** `single-worker@v1`
- **After:** pc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -v ./internal/contextdag -run 'Delta|Compact' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Small deltas (`<= 15` `watch_paths`-matching commits, `<= 400` changed lines, snapshot age `<= 24h`, with `base_sha` an ancestor of `head_sha`) pass through alongside the cached snapshot with zero rebuild wait, regardless of changed-file count.
  - **c2:** Deltas exceeding those thresholds (`> 15` matching commits, `> 400` changed lines, snapshot age `> 24h`, or non-ancestor `base_sha`) trigger deterministic refresh or non-blocking async compaction without stalling caller dispatch, and deltas above `50` commits use `--stat`-only summary mode.
  - **c3:** Unit tests verify the [`OQ-PC4`](./precomputed-context-and-incremental-digests.md#OQ-PC4) pass-through boundaries (including changed-file count as a non-trigger), `--stat`-only mode, history-rewrite handling, and async compaction scheduling; `just format`, `just pack-sync`, and `TestArchitecture` pass.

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

The initial operator-invoked `eval-mine`, `eval-run`, and `eval-diff` harness in [`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go) and [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go) landed in `1bdc8900`. Close the remaining base [Section 7](./precomputed-context-and-incremental-digests.md#7-reproducible-beforeafter-evaluation-harness-pc7-2026-12-11-owner-direction) corpus-metadata, provenance-ledger, and `tillr-trace` documentation gaps on top of `1bdc8900` without weakening existing `TestEval*` coverage or wiring the harness into CI gates.

**Designer's mechanism (2026-12-16; the owner may overturn it).**
- **Corpus criteria and landed anchor in `mineEval` ([`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go)):** Add optional `Criteria []EvalCriterion` (`json:"criteria,omitempty"`, carrying `criterion_id` and `text`) and `Landed *EvalLanded` (`json:"landed,omitempty"`, carrying `result`, `trunk_before`, `trunk_after`, and `landed_tree`) to `EvalTask`. Before querying optional tables, check `sqlite_master` (`SELECT 1 FROM sqlite_master WHERE type='table' AND name=?`) so minimal `runs`-only fixture stores (such as `evalFixtureStore` in [`tools/tillr-trace/eval_test.go`](../../tools/tillr-trace/eval_test.go)) continue to pass unchanged:
  - When `item_criteria` exists (`ItemDDL` in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go): `item_id`, `criterion_id`, `text`), attach each task's criteria ordered by `criterion_id ASC`.
  - When `landings` exists (`LandDDL` in [`tools/tillr-land/schema/ddl/ddl.go`](../../tools/tillr-land/schema/ddl/ddl.go): `item_id`, `run_id`, `result`, `trunk_before`, `trunk_after`, `landed_tree`, `event_seq`, `landing_id`), attach the landing row matching `(item_id, run_id)` (falling back to the latest `result = 'landed'` row for `item_id` ordered by `event_seq DESC, landing_id DESC` when no run-matched row exists) so replayed tasks preserve their known landed outcome and `trunk_before..trunk_after` diff anchor while keeping the store strictly read-only.
- **Provenance completeness in `collectProvenance` / `eval-run` ([`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go), [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go)):**
  - Add `CompactionMode string` (`json:"compaction_mode,omitempty"`) to `EvalProvenance`, a `--compaction-mode` flag to `eval-run` (`runEvalCommand` and `subHelp`), and `EVAL_COMPACTION_MODE` to `replayTask`'s command environment. Resolve the mode via a shared helper: when `--compaction-mode` is omitted, default to `"disabled"` when `ContextDAG` is empty or `"disabled"`, and `"unspecified"` otherwise; record the resolved value in `EvalProvenance.CompactionMode` and pass it in `EVAL_COMPACTION_MODE`.
  - In `collectProvenance`, alongside `AGENTS.md` and repeatable `--briefing` paths, hash [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) into `BriefingHashes` whenever that file exists under `--repo` (and add an explicit `--brief-template` flag on `eval-run` that overrides the default path and records `hashFile(path)` in `BriefingHashes` when passed) so active briefing files (`AGENTS.md` and the brief template) are captured by default.
  - In `collectProvenance`'s `Environment` map, add `cpu_limit` and `memory_limit` alongside `go_version`, `os`, `arch`, `cpus`, `cache_state`, and `image` via testable Linux cgroup v2 reader helpers (`/sys/fs/cgroup/cpu.max` and `/sys/fs/cgroup/memory.max`): for `cpu.max`, normalize a first whitespace-separated field of `"max"` to `"unlimited"` and otherwise preserve the trimmed `<quota> <period>` value; for `memory.max`, normalize `"max"` to `"unlimited"` and otherwise preserve the trimmed byte count; degrade cleanly to `"unknown"` when a file is unreadable, empty, or on non-Linux hosts.
- **Provenance diffing and `tillr-trace` CLI/docs parity ([`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go), [`tools/tillr-trace/discovery.go`](../../tools/tillr-trace/discovery.go), [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md)):**
  - Include `compaction_mode` in `provenanceFields` so `renderEvalDiff` surfaces differences in compaction mode under `PROVENANCE DIFFERENCES`.
  - Update `tillrTraceSchema` in [`tools/tillr-trace/discovery.go`](../../tools/tillr-trace/discovery.go) so `eval-run` usage names `[--compaction-mode MODE]` and `[--brief-template FILE]`.
  - Document `eval-mine`, `eval-run`, and `eval-diff` in [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md) (stating that they are strictly operator-invoked, never wired into CI gates, open `.tillr/state.db` read-only, and write only to the operator-named Tier-2 local scratch `--out` path), and run `just format` and `just pack-sync` to mirror [`tools/tillr-trace/`](../../tools/tillr-trace/) into [`yolo-packs/tillr/files/local/share/tillr/tillr-trace/`](../../yolo-packs/tillr/files/local/share/tillr/tillr-trace/).

- **Seat:** build
- **After:** pc6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-trace test -v ./... -run 'Eval' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `mineEval` (`eval-mine`) populates `EvalTask.Criteria` from `item_criteria` and `EvalTask.Landed` (`result`, `trunk_before`, `trunk_after`, `landed_tree`) from `landings` when those tables exist without mutating `.tillr/state.db`, while continuing to succeed on minimal `runs`-only fixture stores.
  - **c2:** `collectProvenance` / `eval-run` records `compaction_mode` (`--compaction-mode`, defaulting to `"disabled"` when Context DAG is disabled and `"unspecified"` otherwise, and passed as `EVAL_COMPACTION_MODE`), hashes `config/tillr/brief-template.md` when present under `--repo` (or the `--brief-template` override) alongside `AGENTS.md` and `--briefing` paths, and records `cpu_limit` and `memory_limit` in `EvalProvenance.Environment` with deterministic cgroup v2 parsing and `"unknown"` fallback when limit files are absent.
  - **c3:** `provenanceFields` / `eval-diff` surfaces `compaction_mode` differences, [`tools/tillr-trace/discovery.go`](../../tools/tillr-trace/discovery.go) and [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md) document `eval-mine`, `eval-run`, and `eval-diff`, and unit tests (`go -C tools/tillr-trace test -v ./... -run 'Eval'`), `just format`, `just pack-sync`, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc16: Test context evaluation coverage

A sample of successful runs can hide wrong decisions, retries and repeated work on the same item. Establish a baseline without invoking a paid backend. Use the existing evaluation harness in `tools/tillr-trace/`; keep prompts and private run data out of Git.

**Designer’s assessment contract (2026-12-14; the owner may overturn it).** Extend [the evaluation harness](../../tools/tillr-trace/eval.go) to test scoring and accounting offline. The baseline here is a reproducible fixture report, not a measurement of live agent quality. The [operator evaluation](./precomputed-context-and-incremental-digests.md#7-reproducible-beforeafter-evaluation-harness-pc7-2026-12-11-owner-direction) still requires real work.

1. **Freeze the cases before replay.** Use a temporary store and invented evidence. Have `mineEval` count finished nonzero exits for requested seats before filtering successes or applying the sample limit. Among replayable successes, keep the first run per item in ascending run ID order and report discarded duplicates. Apply the limit after deduplication and report missing seats after selection. Neither excluded historical failures nor duplicate rows are replay retries.
2. **Keep the answer key separate.** For each selected task ID the fixture author derives the expected answer from the pinned criterion or rule and records the decisive evidence IDs and revisions. Use a required acceptance check result for build, a destination for classify, a verdict and exact set of required objection IDs for review, and a disposition for triage. For unresolved conflicting evidence require `no-decision` citing both conflicting facts. For a superseded fact require the answer and citation supported by its replacement. Give the key to `eval-diff` as a separate local file. Supply only its SHA-256 digest to `eval-run` for both manifests; never pass the key to the replay command.
3. **Match before scoring.** Verify both digests against the key. Require exactly one result per keyed task on each side, no extra tasks, and identical corpus hash, item ID, base revision, seat, provider/model, effort and tool policy digest. Missing or unequal controls or an invalid pairing make the comparison incomparable. Keep legacy manifests without a key usable for descriptive deltas only.
4. **Score independently in `eval-diff`.** Extend `EVAL_METRICS_FILE` and `EvalTaskResult` to retain ordered attempts, their status and structured answers with evidence references. Have `replayTask` record actual command status separately from the script’s claimed outcome. Require successful execution and a successful last attempt whose answer and evidence set match the key exactly. A missing answer, stale citation, wrong result or omitted objection fails even on exit zero. Print diagnostics and return nonzero for any incomparable pair or wrong result on either side.
5. **Charge all attempts.** The scripted runner supplies per-attempt token usage and an ordered tool log, including failures and retries. Count each invocation once. Within one item and configuration, count each successful read after the first of the same repository-relative path, revision and range (including whole files) as repeated, across retries too. For each side report total tokens across all matched attempts, including wrong cases, divided by the number of correct final answers (at most one per item). Show both counts. Report the ratio as unavailable for a zero denominator or incomplete token data. Report incomplete tool or read logs as unavailable for that metric, not as measured empty logs. Test a failed attempt followed by success and a cheaper wrong answer against the same key.

**Offline verification.** Put the new tests alongside [the existing `TestEval` cases](../../tools/tillr-trace/eval_test.go) with the same name prefix. Isolate `evalGitRepo` and its worktree commands even when tests run outside the command below: clear inherited Git overrides, disable system and global configuration, use private empty template and hooks directories, disable signing and fix commit dates. Test with inherited signing, hooks and template settings that would otherwise break the fixture. Use only local scripts and cached Go dependencies. The command needs a writable home cache directory.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc7
- **Waits on questions:** none
- **Verify:** `(set -eu; d=$(mktemp -d "$HOME/.cache/pc16.XXXXXXXX"); trap 'rm -rf "$d"' EXIT; mkdir "$d/empty"; env -i PATH="$PATH" HOME="$d" TMPDIR="$d" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TEMPLATE_DIR="$d/empty" GIT_AUTHOR_DATE=2000-01-01T00:00:00Z GIT_COMMITTER_DATE=2000-01-01T00:00:00Z GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPROXY=off GOTOOLCHAIN=local "$(go env GOROOT)/bin/go" -C tools/tillr-trace test -count=1 -v . -run '^TestEval')`
- **Criteria:**
  - **c1:** Test a fixed set of distinct items across build, classify, review and triage. Report absent seats, duplicate items, missing metrics and excluded failures separately. Never count missing usage as zero.
  - **c2:** Compare matched cases with identical input revision, seat, model, effort and tool policy. Include ambiguous and stale evidence. A wrong decision, missed objection or stale answer fails the comparison even if tokens drop.
  - **c3:** Report tokens per correct outcome including retry costs, tool calls and repeated reads where measured. Test with scripted outputs and a deliberately wrong answer. Do not infer live savings from fixtures or start paid replays.

### Task pc8: Align delta thresholds with the settled delta ruling

Rework of `pc3` in `tools/tillr-drain/internal/contextdag/delta.go`: compaction triggers are exactly more than 15 `watch_paths`-matching commits, or more than 400 changed lines, or snapshot age over 24 hours. Changed-file count stays in the delta stats but is not a trigger; `--stat`-only above 50 commits stays. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc3, pc16
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/contextdag -run 'Delta|Compact' -timeout 120s` and TestArchitecture
- **Criteria:**
  - **c1:** A 15-commit delta passes through and a 16-commit delta triggers compaction; 400 changed lines passes and 401 triggers; age over 24 hours triggers.
  - **c2:** Changed-file count no longer triggers compaction. Tests are updated; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc9: Serve seat bundles through the cache, delta resolver and topic router

Add one `contextdag` entry point (for example `SeatBundle(ctx, seat, RouteInput, baseSHA, headSHA)`) that runs `PlanNodes` on the item's tags and resolves each node through `Store` and `Resolver`: a cache hit is served as is; stale within threshold is the cached snapshot `as of <base_sha>` plus a `Delta since <base_sha> (N commits)` block; deterministic leaves are rebuilt and stored on a miss; llm-digest nodes absent from the cache are skipped, never built synchronously. Pack with `AssembleBundle` under the seat cap (24 KiB classify/triage, 48 KiB review/compliance), dropping lowest-priority topic digests first and logging truncation. Rewire classify (`node_brief.go`), triage (`alert_triage.go`) and the review/compliance fact-check brief (`judge_landing.go`) to it so review and compliance also receive the linked design/topic digest. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc5, pc8
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/contextdag -run 'SeatBundle|Resolve' -timeout 120s`, `go -C tools/tillr-drain test ./drain -run 'Classify|Triage.*Context|ReviewContext' -timeout 300s` and TestArchitecture
- **Criteria:**
  - **c1:** A second launch at an unchanged base is a cache hit with no leaf rebuild.
  - **c2:** A small watched delta yields the cached body plus a delta block.
  - **c3:** The rendered bundle never exceeds the seat cap and truncation is logged; no seat launch blocks on an LLM digest.
  - **c4:** Classify, triage, review and compliance use the entry point; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc14: Staleness from upstream hashes and store events

Extend the freshness check in `tools/tillr-drain/internal/contextdag/` so a node is fresh only if all upstream `depends_on` snapshot hashes match its recorded `dep_hashes`, no watched path changed, and no relevant store event occurred after `base_event_seq`. Add `base_event_seq` to the snapshot metadata, stamp it for store-backed leaves such as `ops:open-defects`, and read store events read-only. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc9
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/contextdag -run 'DepHash|EventSeq|Stale' -timeout 120s` and TestArchitecture
- **Criteria:**
  - **c1:** A digest whose upstream leaf hash changed is stale; a store-backed leaf is stale after a relevant event past `base_event_seq`.
  - **c2:** Unchanged hashes, paths and events stay fresh; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc10: Topic tags on items, alerts and classify output

Add a repeatable `--topic <tag>` flag to `tillr-item request` and `tillr-item idea`, persisted with the item. Items synced from a roadmap, design or plan document inherit its frontmatter `tags`; triage routing uses the subject item's tags plus the alert rule family; the classify delivery JSON accepts an optional `topics` array that is recorded on the item and fed to later seats' `RouteInput`. Untagged items still get the repo-wide leaves. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc9
- **Waits on questions:** none
- **Verify:** targeted `-run 'Topic'` tests in `tools/tillr-item` and in `tools/tillr-drain` (`./internal/boundary`, `./internal/contextdag`, `./drain`) and TestArchitecture
- **Criteria:**
  - **c1:** `--topic` round-trips through request and idea.
  - **c2:** Document `tags` are inherited by synced items, and alerts inherit their subject item's tags.
  - **c3:** Classify-inferred topics reach a later seat's bundle; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc11: Generate and asynchronously compact topic-overview digests

Supply the drain's `CompactionFunc` with one bounded read-only `scout` run whose brief carries only the cached digest, the scoped delta window and updated upstream leaves; on a cold build it carries the node's question, `depends_on` leaves and `watch_paths`. Output is capped at the node's `max_bytes` (default 4096) and stored atomically at `head_sha`. A single-writer lease per `(node_id, params_hash)` serializes triggers while concurrent seats keep reading the last committed snapshot plus live delta. A failed or over-budget run keeps the previous snapshot and records a metric and warning without blocking dispatch; a history rewrite (base not an ancestor) marks a cold rebuild. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc9, pc10
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/contextdag -run 'Compact|Lease|Digest' -timeout 120s` (fake runner) and TestArchitecture
- **Criteria:**
  - **c1:** The lease serializes two concurrent triggers.
  - **c2:** A failed run keeps the previous snapshot and over-budget output is refused.
  - **c3:** Seats never wait on compaction; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc12: Context observability commands and run metrics

There is no umbrella `tillr` binary, so the design's `tillr context ...` surface is a `tillr-drain context` subcommand group: `status [--json]` (node, params, base_sha, commits and lines behind HEAD, bytes, last compaction, hit, pass-through and compaction counts), `show <node_id> [--param k=v]` (the exact cached body plus live delta a seat would receive) and `compact [<node_id>] [--param k=v]` (enqueue compaction). Record `context_bytes_injected` and `context_delta_commits` on run.finish and surface them, with per-seat median turns, in `tillr-view running --json`. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc11
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run 'ContextCommand|ContextStatus|ContextShow' -timeout 120s && go -C tools/tillr-view test . -run 'Running.*Context' -timeout 120s && (set -eu; d=$(mktemp -d); trap 'rm -rf "$d"' EXIT; go -C tools/tillr-drain build -o "$d/tillr-drain" . && goldfish check "$d/tillr-drain" --level 1) && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `status --json` carries every named field.
  - **c2:** `show` output is byte-identical to what the `pc9` entry point injects.
  - **c3:** run.finish carries both metrics, and `tillr-view running --json` shows them and the per-seat median turns (a fixture with known turn counts yields the expected median); `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc13: Complete the triage Alert Evidence Bundle

Add to `BuildAlertEvidenceBundle` a bounded failing log tail for the episode's subject run, the subject item's attempt count, the five most recent trunk commits and the matched topic digest (via `pc9`). Missing sources degrade to omitted sections and the total stays within the triage cap. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc5, pc9
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/contextdag -run 'AlertEvidence' -timeout 120s`, `go -C tools/tillr-drain test ./drain -run 'Triage.*Context' -timeout 300s` and TestArchitecture
- **Criteria:**
  - **c1:** Each new section appears on a fixture store and repo and is omitted when its source is absent.
  - **c2:** Bundle size stays within the cap; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc15: Targeted context-expansion surface for seats

Build the seat-facing expansion surface the [`OQ-PC3`](./precomputed-context-and-incremental-digests.md#OQ-PC3) ruling requires: a narrow structured query command (for example `tillr-drain context query <node_id> [--param k=v]`) that returns a node's bundle through the `pc9` entry point, and wire classify, triage, review and compliance briefs to name it as the only expansion path when preloaded context is not enough or classify emits `no-decision`. Drain rules: add no new domain `.go` file in `drain/` (put logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc9, pc12
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run 'ContextQuery|ExpansionBrief' -timeout 120s` and TestArchitecture
- **Criteria:**
  - **c1:** The query command returns the same bytes `pc9` would inject for that node and parameters, and a refusal naming valid node ids for an unknown node.
  - **c2:** The four seat briefs name the command as the expansion path; `just format`, `just pack-sync` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc17: Inherit epic and milestone slugs on synced items

Extend document topic inheritance in `tools/tillr-item/item/` (`topics.go`, `sync.go`, `sync_design.go`, `companion_plan.go`) so items synced from `docs/tillr/roadmap.md` (or configured roadmaps), design documents, and companion plans inherit both frontmatter `tags` and the epic/milestone slug of their source document ([Section 2 item 1](./precomputed-context-and-incremental-digests.md#2-topics-tags-and-epics-for-context-preloading)).

**Designer's mechanism (2026-12-16; the owner may overturn it).**
- **Roadmap items** (`parseItemBlocks` / `parseItemBlocksScoped` in `sync.go`): merge frontmatter `tags`, any frontmatter `epic` values (`frontmatterValues(content, "epic")`), and the normalized slug (`headingSlug`) of the enclosing level-2 roadmap heading (`syncBlock.milestone`) when non-empty.
- **Design mirror items** (`planExistingDesignMirrorTransition` / `planDesignMirror` in `sync_design.go`): merge frontmatter `tags`, any frontmatter `epic` values, the document's slug (`companionSlug(target)`), and the normalized slug (`headingSlug`) of its linked roadmap milestone (`routedDesigns.milestoneByTarget[target]`) when non-empty.
- **Companion plan tasks** (`parseCompanionPlan` in `companion_plan.go`): merge the plan's frontmatter `tags` (and the parent design's frontmatter `tags` / `epic` when available), the design/epic slug (`companionSlug(parent)`), and the normalized slug of the parent design's linked roadmap milestone (`routedDesigns.milestoneByTarget[parent]`) when non-empty.
- Validate, deduplicate, and sort all derived tags through `NormalizeTopics` (omitting empty slugs) and persist them exclusively under `TopicSourceDoc` via `ReplaceItemTopics` so `TopicSourceExplicit` and `TopicSourceClassify` rows survive resyncs unchanged.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc10
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -v ./item -run 'Topic|Milestone|Epic' -timeout 120s && go -C tools/tillr-drain test -v ./internal/contextdag -run 'Router|Topic' -timeout 120s && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Items synced from a roadmap inherit frontmatter `tags`, any frontmatter `epic`, and the normalized slug of their enclosing level-2 milestone heading under `TopicSourceDoc`.
  - **c2:** Items synced from a design doc or companion plan inherit frontmatter `tags`, the document's epic/design slug (`companionSlug` / frontmatter `epic`), and any linked roadmap milestone slug under `TopicSourceDoc`.
  - **c3:** Resyncs replace only `TopicSourceDoc` rows while preserving `TopicSourceExplicit` and `TopicSourceClassify` rows; unit tests, `just format`, `just pack-sync`, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.

### Task pc18: Add explicit no-decision bail-out outcome for triage

Add explicit `"no-decision"` bail-out support for the `triage` seat as required by [Section 5 (triage row)](./precomputed-context-and-incremental-digests.md#5-seat-specific-preloading-and-strict-turn-caps) and settled [`OQ-PC3`](./precomputed-context-and-incremental-digests.md#OQ-PC3).

**Designer's mechanism (2026-12-16; the owner may overturn it).**
- Extend `watch.RecordTriageOptions` and `validateRecordTriageOptions` (`tools/tillr/watch/triage.go`) plus `runRecordTriage` (`tools/tillr-watch/triage.go`) to accept `--outcome no-decision` (normalizing `needs-more-context` to `no-decision`, matching `NoDecisionOutcome` in `tools/tillr-drain/internal/contextdag/seat_inject.go` and `IsNoDecision` in `tools/tillr-drain/internal/boundary/delivery.go`) with a required non-empty `--finding` naming the missing context. Keep `expected` strictly refused (`ErrInvalidTriageOutcome`; no evidence-only dismissal).
- Recording `no-decision` persists `triage_outcome = "no-decision"` and `triage_finding` without dismissing or resolving the alert episode. In `tools/tillr-drain/drain/alert_triage.go`, handle a `no-decision` outcome as a bounded bail-out (not a crash and not a silent dismissal): surface the episode and its missing-context finding for `operator-session` attention without filing a speculative item or entering a retry loop.
- Update `BuildAlertEvidenceBundle` (`tools/tillr-drain/internal/contextdag/seat_inject.go`) and [`brief-template-triage.md`](../../tools/tillr-run/backends/brief-template-triage.md) to instruct `triage`: when the Alert Evidence Bundle and targeted `tillr-drain context query <node_id> [--param k=v]` expansion still leave root cause or item match unresolved, do not guess and do not run broad shell archaeology — record `--outcome no-decision --finding "<missing context>"` via `tillr watch record-triage`.
- Drain rules: add no new domain `.go` file in `drain/` (put reusable logic in `internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` to aliases and forwarders of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and never weaken `TestArchitecture`.

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** pc5, pc15
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./watch -run 'Triage.*NoDecision|RecordTriage' -timeout 120s && go -C tools/tillr-watch test -v . -run 'Triage' -timeout 120s && go -C tools/tillr-drain test -v ./internal/contextdag ./drain -run 'Triage.*NoDecision|Triage.*Context|AlertEvidence' -timeout 300s && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `watch.Evaluator.RecordTriage` and `tillr watch record-triage` accept `--outcome no-decision` (and alias `needs-more-context`) with a required non-empty `--finding`, while still refusing `expected` with `ErrInvalidTriageOutcome`.
  - **c2:** `BuildAlertEvidenceBundle` and [`brief-template-triage.md`](../../tools/tillr-run/backends/brief-template-triage.md) document the `"no-decision"` bail-out alongside targeted context expansion, and `alert_triage.go` handles a `no-decision` triage result without speculative filing, silent dismissal, or retry loops.
  - **c3:** Unit tests across `tools/tillr/watch`, `tools/tillr-watch`, `tools/tillr-drain/internal/contextdag`, and `tools/tillr-drain/drain` verify `no-decision` recording, alias normalization, `expected` refusal, prompt assembly, and drain handling; `just format`, `just pack-sync`, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass.
