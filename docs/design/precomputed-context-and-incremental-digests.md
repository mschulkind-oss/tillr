---
title: "Precomputed context DAG, topic-routed preloading, and incremental git-delta compaction"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-22
tags:
  - tillr
  - context
  - efficiency
  - classify
  - triage
  - drain
  - design
summary: "Specifies topic- and epic-routed context preloading backed by a parameterized question DAG, git-commit delta pass-through, incremental compaction, and strict turn caps for decision seats (classify, triage, review, compliance)."
depends-on:
  - ../reference/operating-rulings.md
  - proportionate-ceremony-and-drain-velocity.md
vantage:
  status-chip: true
---

# Precomputed context DAG, topic-routed preloading, and incremental git-delta compaction

**Status:** 2026-12-22. Accepted / `DECIDED` (see the [ordering basis](../roadmap.md#ordering-basis)). A 2026-12-22 [completion audit](./precomputed-context-and-incremental-digests-plan.md#completion-audit-2026-12-22) verified tasks `pc1` through `pc16` on trunk (`DefaultMaxDeltaCommits`, `SeatBundle`, `QueryNodeBundle`, `BuildAlertEvidenceBundle`, `Store.Status`, `Store.Show`, `NormalizeTopics`, `attachEvalAnchors`, `EvalProvenance.CompactionMode`, and `TestEvalMinePC16CoverageReportsFailuresDuplicatesAndMissingSeats`). Four tasks remain unbuilt before advancing to `stage: BUILT`: [`pc17`](./precomputed-context-and-incremental-digests-plan.md#task-pc17-inherit-epic-and-milestone-slugs-on-synced-items) (epic and milestone slug inheritance: `documentTopics` in `tools/tillr-item/item/topics.go` reads only frontmatter `tags`), [`pc18`](./precomputed-context-and-incremental-digests-plan.md#task-pc18-add-explicit-no-decision-bail-out-outcome-for-triage) (explicit triage `"no-decision"` bail-out: `rg -n 'no-decision|needs-more-context' tools/tillr/watch/triage.go tools/tillr-watch/triage.go tools/tillr-drain/drain/alert_triage.go tools/tillr-run/backends/brief-template-triage.md` returned 0 matches on 2026-12-22), [`pc19`](./precomputed-context-and-incremental-digests-plan.md#task-pc19-wire-live-upstream-dephashes-staleness-and-maxbytes-propagation) (live upstream staleness: `rg -n 'StalenessOptions' tools/tillr-drain -g '*.go' -g '!*_test.go'` on 2026-12-22 shows `resolvePlannedBundle` and `Store.Show` passing only `StorePath` with an empty `Upstream` map), and [`pc20`](./precomputed-context-and-incremental-digests-plan.md#task-pc20-wire-production-topic-overview-scout-compaction-and-queue-draining) (production compaction: `rg -n 'NewTopicOverviewCompactor|ScoutRunner|compaction-requests' tools/tillr-drain -g '*.go' -g '!*_test.go'` on 2026-12-22 returns only the definitions in `topic_digest.go` and the writer in `observability.go`).

> **In short.** Decision seats (`classify`, `triage`, `review`, `compliance`) currently start cold on every run and spend 3x more turns running read-only `rg`/`bash` archaeology than `build` spends writing code. Instead of rediscovering the repository on every item, `tillr` should maintain a DAG of parameterized, concrete context questions keyed by topic/epic/tag, serve cached digests plus exact git-commit deltas (`base_sha..head_sha`) on demand, compact deltas incrementally when they cross a threshold, and enforce strict turn caps on decision seats.

**Why it matters.** A 24-hour audit of `.tillr/state.db` `run.finish` events on 2026-12-10 measured:

| Seat | Runs (24h) | Med Wall | P90 Wall | 24h Spend | Med Turns | P90 Turns | Avg Search/Bash | Avg Reads |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `classify` | 269 | 102s | 238s | $73.18 | 40 | 47 | 25.4 | 9.1 |
| `triage` | 157 | 264s | 554s | $74.75 | 43 | 88 | 40.1 | 4.7 |
| `review` | 202 | 105s | 224s | $84.38 | 10 | 20 | 6.3 | 4.1 |
| `compliance` | 113 | 47s | 158s | $32.54 | 3 | 29 | 4.4 | 0.7 |
| `build` | 455 | 189s | 709s | $168.49 | 14 | 55 | 13.9 | 7.8 |

Together, `classify` and `triage` alone burned **$147.93/24h** (~28% of total spend) and **40 to 88 turns per run** re-reading the same module map, design docs, roadmap headings, and event logs over and over.

**Settled decisions:** All four open questions ([`OQ-PC1`](#OQ-PC1), [`OQ-PC2`](#OQ-PC2), [`OQ-PC3`](#OQ-PC3), and [`OQ-PC4`](#OQ-PC4)) were settled as designer decisions on 2026-12-10 (the owner may overturn them; no verbatim owner quote is recorded in this document). Because this repository ships tool-specific binaries rather than an umbrella `tillr` binary, the live CLI surface uses `tillr-drain context <status|show|query|compact>`, rejecting a new umbrella `tillr` wrapper binary (which would duplicate dispatch across existing tool binaries) and rejecting `tillr-view context` (because `tillr-view` is read-only and does not own the drain's cache writer or compaction queue) (designer's decision, 2026-12-16; the owner may overturn it). The 2026-12-22 completion audit keeps `stage: DECIDED` and tracks the remaining implementation work in `pc17`, `pc18`, `pc19`, and `pc20`, rejecting premature promotion to `stage: BUILT` while epic and milestone topic inheritance, triage `"no-decision"`, upstream staleness, and production compaction remain unbuilt and rejecting reopening already-landed tasks `pc1` through `pc16` (designer's decision, 2026-12-22; the owner may overturn it).

---

## 1. Terms

- **Topic tag** (coined here): a short stable label on an item, ticket, roadmap section, or design doc (such as `statemap`, `gate`, `warm-pool`, `goldfish`, or an epic ID) that identifies which subsystem context applies to that work.
- **Context node** (coined here): one named, cacheable context unit that answers a single concrete, parameterized question about the repository or store, stamped with the `base_sha` and `base_event_seq` at which it was computed.
- **Context DAG** (coined here): the directed acyclic graph of context nodes, where higher-level summaries depend on lower-level deterministic projections and narrower topic nodes so staleness propagates mechanically.
- **Delta window** (coined here): the exact set of git commits (`base_sha..head_sha` filtered to a node's watched path globs) and store events (`seq > base_event_seq`) that occurred after a node's last snapshot.
- **Incremental compaction** (coined here): a bounded update pass that loads `(cached_digest + delta_window)` and folds the delta into a fresh snapshot stamped at `head_sha`, without re-scanning the entire repository.
- **Evidence bundle** (coined here): a deterministic, zero-LLM Go assembly of live per-subject facts (recent events, failing log tail, candidate diff, open defects) attached alongside cached context nodes when a seat launches.

---

## 2. Topics, tags, and epics for context preloading

Today an item enters `classify` or `build` with only its title, body, and optional path hints, so the agent must grep the repository to figure out which subsystem, design docs, and invariants apply.

Under this design, every item carries an ordered list of **topic tags** (empty allowed):

1. **Deterministic inheritance (zero LLM cost):**
   - Items synced from `docs/roadmap.md` or a design/plan doc automatically inherit the frontmatter `tags` and epic/milestone slug of their source document.
   - Items filed from `tillr-item request` or `tillr-item idea` accept optional `--topic <tag>` (repeatable) and also match deterministic path-prefix rules (for example, mentions of `tools/statemap` map to topic `statemap`).
   - Watch alerts inherit the topic tags of their subject item, plus the alert rule family (for example, `gate-timing`, `trunk-red`, `retry-loop`).
2. **Preload resolution:** Before launching a seat, the drain resolves the item's topic tags against the **Context DAG** to select the exact set of context nodes to attach (always including the tiny repo-wide Repo Digest, plus matched topic digests up to a hard byte budget, default `24 KiB` total).
3. **Degenerate case (no topic tags):** An untagged item receives only the repo-wide Repo Digest (2-4 KiB); `classify` emits inferred topic tags in its structured output so every downstream seat (`plan`, `build`, `review`, `triage`) gets the right topic digests automatically.

---

## 3. Parameterized concrete questions as a Context DAG

Instead of maintaining vague monolithic summaries that rot invisibly, every context artifact is a **context node** answering one concrete, parameterized question with explicit invalidation inputs:

```text
node_id:          "topic-overview"
params:           { topic = "statemap" }
question:         "What packages, .sm specs, active design docs, and settled decisions govern {topic}, and what are the non-negotiable invariants?"
kind:             "llm-digest"          # or "deterministic" (zero-LLM Go projection)
depends_on:       ["repo-map", "design-index:{topic}"]
watch_paths:      ["tools/statemap/**", "docs/design/*statemap*.md"]
max_bytes:        4096
```

### Two node kinds

1. **Deterministic leaf nodes (`kind: "deterministic"`, zero LLM cost, sub-second):**
   - `repo-map`: Go module and package directory tree with 1-line package doc comments and binary entry points.
   - `design-index`: active `docs/design/` frontmatter index (`title`, `status`, `stage`, `tags`, `summary`, open `OQ-*` count), filterable by `{topic}`.
   - `roadmap-index`: `docs/roadmap.md` milestone headings and priority order.
   - `open-defects`: active `in-queue`/`blocked` defects and recent trunk proof status from `.tillr/state.db`.
2. **Synthesized digest nodes (`kind: "llm-digest"`, incrementally maintained):**
   - Answer higher-order architectural questions ("what invariants govern `{topic}`?", "what are the known test traps in `{module}`?", "what is the current state of epic `{epic}`?") by reading their `depends_on` leaf nodes and `watch_paths`.
   - Every node has a hard byte ceiling (`max_bytes`, default `4096` bytes) so preloaded context stays compact and prompt-cache friendly.

### Staleness and DAG propagation

Each computed snapshot records:
- `base_sha`: the trunk commit SHA at computation time.
- `base_event_seq`: the store event sequence (for store-backed nodes).
- `dep_hashes`: content hashes of every upstream `depends_on` node snapshot.
- `body`: the rendered Markdown/JSON answer.

A node is **fresh** at `(head_sha, head_seq)` if and only if:
1. All upstream `depends_on` hashes match, AND
2. `git diff --name-only base_sha..head_sha` matches zero files under `watch_paths`, AND
3. No relevant store event occurred after `base_event_seq`.

---

## 4. Git-commit deltas and incremental compaction

Recomputing a digest from scratch on every trunk landing defeats the entire purpose. Because `base_sha` is recorded on every snapshot, `tillr` knows the exact **delta window** between when the digest was computed and `head_sha`:

1. **Compute the scoped delta (pure git, milliseconds):**
   - Run `git log --oneline --stat base_sha..head_sha -- <watch_paths>` and (if small) a bounded patch summary.
   - If `base_sha` is not an ancestor of `head_sha` (history rewrite), mark the node for cold rebuild.
2. **Fast pass-through (small delta, zero wait):**
   - When the delta is within the pass-through window (proposed default: `<= 15` matching commits, `<= 400` changed lines, and snapshot age `<= 24h`), `tillr` does **not** block the caller to compact.
   - Instead, `tillr` injects two blocks into the seat prompt:
     1. The cached digest (`as of <base_sha>`).
     2. The compact `Delta since <base_sha> (N commits)` block.
   - The agent receives 100% up-to-date facts immediately, and the cached prefix stays identical across parallel lanes (maximizing prompt-cache hits).
3. **Incremental compaction (when delta exceeds threshold):**
   - When the delta crosses the compaction threshold (or on an explicit `tillr-drain context compact` command), a single cheap compaction run loads **only** `(cached_digest + delta_window + updated upstream leaf nodes)` and rewrites the digest stamped at `head_sha`.
   - It never re-scans unchanged files in the repository.
   - **Concurrency and one-writer rule:** Compaction is serialized per `(node_id, params_hash)` via a single-writer lease. Concurrent seats never block waiting on an in-flight compaction: they read the last committed snapshot plus the live git delta until the compacted snapshot commits atomically.
   - **Failure path:** If a compaction run fails or exceeds its byte budget, the previous committed snapshot remains valid and callers continue using pass-through mode (`previous_snapshot + delta`), recording a metric and warning without blocking the drain.

---

## 5. Seat-specific preloading and strict turn caps

Precomputed context only saves spend and latency if decision seats actually rely on it instead of reflexively grepping the repository:

| Seat | Preloaded Payload | Turn / Tool Policy | Target (vs. 2026-12-10 Baseline) |
| :--- | :--- | :--- | :--- |
| **`classify`** | `repo-map` + `design-index` + `roadmap-index` + matched `topic-overview` digests + item text | Tool-free single-shot JSON first; targeted context-DAG expansion when needed, plus explicit `"no-decision"` bail-out | 40 med turns / 102s -> 1-3 turns / 5-10s |
| **`triage`** | Deterministic Go **Alert Evidence Bundle** (last 5 subject events, failing log tail, attempt count, recent 5 trunk commits, matching open defects) + matched topic digest | Targeted context/evidence tools (narrow MCP/CLI surface) + explicit `"no-decision"` bail-out (no 88-turn shell archaeology) | 43 med (88 p90) turns / 264s -> 1-3 turns / 10-15s |
| **`review` / `compliance`** | Bounded inline candidate `git diff` (up to `32 KiB`), touched file list, gate summary, and linked design/topic digest | Targeted context expansion only when diff/digest is insufficient; 0 tool calls expected for routine diffs | 10-29 turns -> 1-2 turns |

**Forbidden behavior:**
- A decision seat must never trigger a cold full-repo scan synchronously in the critical path of lane dispatch.
- Total preloaded context injected into a seat prompt must never exceed its configured byte ceiling (`default: 24 KiB` for `classify`/`triage`, `48 KiB` for `review` including inline diff); overflow truncates lowest-priority topic digests first and logs the truncation.

---

## 6. Observability (what done looks like)

An operator can verify the system without reading source code via:
- `tillr-drain context status [--json]`: lists each context node, its `base_sha`, delta commits/lines behind `HEAD`, byte size, last compaction time, and hit/pass-through/compaction counts.
- `tillr-drain context show <node_id> [--param k=v]`: prints the exact cached digest plus live delta that a seat would receive.
- `tillr-drain context query <node_id> [--param k=v]`: seat-facing targeted expansion query returning the same cached digest plus live delta (or naming valid node IDs on refusal).
- `tillr-view running --json` / `run.finish` usage metrics: records `context_bytes_injected`, `context_delta_commits`, and per-seat median turns so the drop from 40+ turns to 1-3 turns is directly visible.

---

## 7. Reproducible before/after evaluation harness (`pc7`, 2026-12-11 owner direction)

Precomputed context, briefing changes, and skill edits must prove positive impact against real repository work rather than relying on intuition or synthetic microbenchmarks. Because running full agent sessions is expensive, this evaluation harness is **operator-invoked** (never a slow CI gate check), built directly as slice `pc7` of this campaign:

1. **Task corpus mined from real history:** A command (`eval-mine`) selects a curated, replayable set of past completed runs from `.tillr/state.db` (covering `build`, `classify`, `triage`, and `review` seats, each anchored to its original `base_sha`, item prompt/criteria, and known landed diff/outcome).
2. **Controlled before-vs-after replay:** A runner (`eval-run`) replays the corpus in isolated worktrees under two or more named configurations (for example, **baseline** without Context DAG vs. **candidate** with Context DAG, or comparing briefing/skill revisions) and emits a side-by-side summary of turns, search/bash discovery calls, wall time, token usage, cost, and gate/review outcome.
3. **Full reproducibility provenance:** Every evaluation run writes a structured manifest capturing all variables needed to distinguish real improvements from drift:
   - exact git commit SHA of the repository and `tillr` binary build hash,
   - model provider, model ID, thinking/effort level, and backend policy SHA-256,
   - active briefing files (`AGENTS.md`, brief template) and loaded skill snapshot hashes,
   - Context DAG snapshot SHA (or `disabled` for baseline) and compaction mode,
   - test-environment snapshot (Go version, OS/container image, CPU/memory limits, and cache state).
4. **Comparison and storage:** Manifests and per-task summaries live under Tier-2 local scratch (never polluting `.tillr/state.db` or tracked repo files unless the operator explicitly exports a report) and support `eval-diff <run-a> <run-b>` for crisp before/after deltas.

---

## 8. Open questions

1. <a id="OQ-PC1"></a>✅ **Where should Context DAG node definitions live?**

   - **Option A (repo-tracked `config/tillr/context/*.toml` + built-in deterministic defaults):** Repositories ship their own topic questions and `watch_paths` alongside `config/tillr/gate-policy.json`, while `tillr` provides built-in `repo-map`, `design-index`, `roadmap-index`, and `open-defects` leaves out of the box.
   - **Option B (embedded directly in `.tillr.toml`):** Keeps all configuration in one file, at the cost of making `.tillr.toml` verbose for large monorepos with many topics.

   **Answer:**
   > **Settled by the designer (2026-12-10; the owner may overturn it):** Convention over configuration first (`tillr` is optional and must not require committed config that steps on other contributors). Built-in deterministic leaves and emergent topic derivation from existing repo structure, tags, and item declarations must work out of the box with zero repo config; optional shared overrides may live in `config/tillr/context/*.toml`, per-user/operator overrides in local untracked config, and items/agents can dynamically declare or request context topics to expand into.

2. <a id="OQ-PC2"></a>✅ **Where should computed context snapshots be stored?**

   - **Option A (Tier-2 local cache directory, content-addressed JSON/Markdown files):** Keeps `.tillr/state.db` small and avoids WAL write amplification on large snapshots; trivially rebuildable.
   - **Option B (SQLite table in `.tillr/state.db`):** Transactional with event sequence numbers and queryable alongside items/runs, at the cost of slightly larger DB size (bounded by per-node `max_bytes`).
   - **Option C (git-tracked snapshots in the repo, e.g., `docs/context/`):** Shared across clones and agents immediately, at the cost of noisy automated commits on trunk.

   **Answer:**
   > **Settled by the designer (2026-12-10; the owner may overturn it):** **Option A**: store computed context snapshots in a Tier-2 local cache directory (content-addressed JSON/Markdown files). Keep snapshot blobs out of `.tillr/state.db` so SQLite/WAL performance is never degraded.

3. <a id="OQ-PC3"></a>✅ **Should `classify` run strictly tool-free by default, or allow a small read-only turn cap?**

   - **Option A (tool-free single-shot JSON by default, with explicit `"needs_inspection": true` escalation):** Fastest and cheapest (1 turn, ~5s); if the digest genuinely lacks a detail, `classify` returns `needs_inspection` and a second bounded read-only pass (max 5 turns) runs.
   - **Option B (always allow up to 4 read-only turns):** Simpler single-stage implementation, but models still tend to spend 2-4 turns double-checking files they already have in the digest.

   **Answer:**
   > **Settled by the designer (2026-12-10; the owner may overturn it):** **Tool-free single-shot first** wherever preloaded context suffices; when more context is needed, expose an intelligent targeted context-expansion surface (narrow structured tools / MCP or CLI context queries) rather than a blind 5-turn read-only cap, and always support an explicit `"no-decision"` / `"needs-more-context"` outcome so a seat is never railroaded into guessing under missing context.

4. <a id="OQ-PC4"></a>✅ **What should the default compaction thresholds and trigger mode be?**

   - **Option A (async background compaction when delta > 15 matching commits OR > 400 changed lines OR age > 24h):** Callers never wait for compaction; they always get immediate pass-through (`cached_digest + delta`) while compaction updates the snapshot in the background.
   - **Option B (synchronous compaction on threshold crossing):** Guarantees no caller ever sees a delta larger than the threshold, at the cost of occasional latency spikes on the first seat after a big merge wave.

   **Answer:**
   > **Settled by the designer (2026-12-10; the owner may overturn it):** **Option A** as initial instrumented defaults (async background compaction at `> 15` matching commits OR `> 400` changed lines OR age `> 24h`; immediate pass-through `cached_digest + delta`; `--stat`-only truncation above `50` commits), treated explicitly as starting numbers to observe and tune from live system telemetry.
