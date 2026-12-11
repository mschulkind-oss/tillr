---
title: "Empirical Node-Log Analysis: Discovery Tax and Precomputed Context Targets"
status: accepted
tags: [research, context-dag, precomputed-context, telemetry, performance]
summary: "Analysis of 508 historical tillr runs and 323 agy conversation transcripts showing 81.0% non-orchestration discovery overhead and defining concrete zero-config Context DAG tags."
---

# Empirical Node-Log Analysis: Discovery Tax and Precomputed Context Targets

**Analyzed:** 2026-12-10 against `.tillr/state.db` (`N = 508` total runs, `M = 385` `.log` files, `K = 323` readable `agy` `transcript.jsonl` files; `9,499` total tool calls).

This note synthesizes five parallel empirical analyses across all `tillr` seats to ground the [Precomputed Context DAG](../design/precomputed-context-and-incremental-digests.md) ([`OQ-PC1`](../design/precomputed-context-and-incremental-digests.md#OQ-PC1)–[`OQ-PC4`](../design/precomputed-context-and-incremental-digests.md#OQ-PC4)) in observed agent behavior.

## 1. Overall Discovery vs. Action Tax (`K = 323`, `9,499` Tool Calls)

Excluding orchestration (`2,107` calls: `2,077` `manage_task`, `15` `schedule`, `11` `manage_subagents`, `4` `invoke_subagent`), **`81.0%` (`5,988 / 7,392`)** of all model tool calls are pure discovery rather than writing or verifying code:

| Activity Category | Calls | % of All (`9,499`) | % Excl. Orchestration (`7,392`) | Primary Mechanism |
|---|---:|---:|---:|---|
| **Discovery (`read_file` + read-only shell)** | `5,988` | `63.0%` | `81.0%` | `read_file` (`3,162`: `2,364` repo, `373` task logs, `363` `.tillr/` artifacts, `58` skills), `rg -n` (`1,420`), `git status/show/diff/log` (`663`), `ls`/`fd` (`248`) |
| **Tests / Builds / Gates** | `722` | `7.6%` | `9.8%` | `go test/vet/build` (`515`), `just fast-checks` (`105`), `uvx vantage-check` (`53`) |
| **Writes / Edits / Commits** | `557` | `5.9%` | `7.5%` | `write_file` (`195`), `edit_file` (`186`), mutating shell (`176`) |
| **Orchestration** | `2,107` | `22.2%` | — | `manage_task` (`2,077`), `schedule` (`15`), subagent management (`15`) |
| **Other shell** | `125` | `1.3%` | `1.7%` | progress output, `python3`, `go run`, `strace` |

Across those `3,162` `read_file` calls, `2,578` were chunked reads and `894` were repeat reads of the same file within a single run. Additionally, because only `.justfile` exists at the repository root, agents burned **`45` wasted `ENOENT` `read_file` probes** guessing `justfile` (`25`) and `Justfile` (`20`) across `K = 323` runs (`90` combined reads across `35` distinct items in `build` alone).

## 2. Per-Seat Breakdown

| Cohort | Matched (`N` / `K`) | Key Discovery Overhead Finding |
|---|---:|---|
| **`build`** | `219` / `212` | **`83.3%`** of the first 10 tool calls (`1,705 / 2,048`) are discovery; **`97.2%` (`206 / 212`)** make zero edits in their first 10 calls (median 1st edit = call `#32`, median 1st test = call `#7`). `timed-out` runs (`K = 68`) execute `+50%` more discovery and `2.0x` median cached tokens (`3.22M` vs `1.61M`) than `exited` runs (`K = 141`), with **`77.9%` (`53 / 68`)** ending inside `manage_task` (`47.1%`) or `test_build` (`30.9%`). |
| **`review` & `compliance`** | `67` / `62` | **`70.2%` (`342 / 487`)** of planner turns and **`76.7%`** of uncached input tokens are spent reading/searching beyond `candidate.diff` (`93.5%` of `read_file` calls are non-diff); `25.9%` are verdict/final turns and `3.9%` are post-verdict `jq`/`git status` checks. |
| **`scout`, `design`, `plan`** | `137` / `90` | Across `25` paired items with both `scout` and `design`/`plan` transcripts, **`design`/`plan` re-reads `62.6%` (`67 / 107`)** of all non-boilerplate files `scout` already read (`24 / 25` items overlap). `config/tillr/request-flaws.json` was read in `86.7%` (`78 / 90`) of runs and `deny-list.json` in `55.6%` (`50 / 90`). |
| **`classify` & `triage`** | `84` / `56` | `classify` (`K = 55`) averages `10.31` turns, `12.80` tool calls, `113.15s`, and `387K` input+cache tokens (`230` `rg` calls). **`35.8%` (`19 / 53`)** of `SUCCESS` `classify` runs are 100% tool-free with structural context alone, rising to **`~55–58%`** once a per-file symbol/flag/rule index is added for flat Go packages (`drain/` has `201` non-test `.go` files). |

## 3. Most-Read Files and Commands Across All Seats (`K = 323`)

- **Top repeated files:** `config/tillr/request-flaws.json` (`72` runs), `tools/tillr-run/run/exec.go` (`69` calls / `29` runs), `tools/tillr-drain/drain/loop.go` (`67` / `30`), `tools/tillr-drain/internal/planner/plan.go` (`65` / `18`), `tools/tillr-item/item/sync_design.go` (`50` / `20`), `config/tillr/deny-list.json` (`44` / `44`), `tools/tillr-view/waiting.go` (`43` / `10`), `tools/tillr-item/item/split.go` (`37` / `15`), `tools/tillr-drain/internal/boundary/plain.go` (`34` / `19`), `.justfile` (`31` / `19`), `docs/tillr/roadmap.md` (`23` / `13`), and `docs/reference/operating-rulings.md` (`15` / `15`, plus `44` `run_command` touches in `review`/`compliance`).
- **Top repeated shell/search commands:** `rg -n` (`1,420` calls across `82.4%` of runs), `go test` (`515`), `git status` (`270`), `git show` (`177`), `ls -la` (`144`), `git diff` (`114`), `just fast-checks` (`105`), `git log` (`102`), `just format` (`67`), `fd` (`65`), `uvx vantage-check` (`53`), `just --list` (`25`), `git config` (`24`).
- **Top subsystems:** `tools/tillr-drain` (`839` reads / `45.2%` of runs), `tools/tillr-run` (`365` / `23.8%`), `tools/tillr-item` (`212` / `17.3%`), `config/tillr` (`130` / `23.8%`), `tools/tillr` (`123` / `12.7%`), `tools/tillr-view` (`116` / `6.8%`), `tools/gate` (`107` / `10.8%`), `docs/design` (`90` / `13.6%`).

## 4. Concrete Zero-Config Context DAG Targets ([`OQ-PC1`](../design/precomputed-context-and-incremental-digests.md#OQ-PC1))

Empirical co-read clustering (`17` clusters with support `>= 4` and Jaccard `>= 0.30`) yields seven immediate, convention-over-configuration context leaves and workflow fixes:

| Context Tag / Fix | Empirical Trigger & Contents | Eliminated Overhead |
|---|---|---|
| **`repo:build-contract`** | Auto-detect root task runner (`.justfile` recipes `format`, `fast-checks`, `pack-sync`), `git config user.name/email` status, `GOCACHE`/`GOMODCACHE`/`TMPDIR`, and `tools/gate/` summary. | `45` ENOENT `justfile`/`Justfile` probes, `25` `just --list` calls, `49` `build` items / `160` `rg` recipe lookups, `24` `git config` calls. |
| **`seat:intake-rules`** | Auto-bundle `config/tillr/request-flaws.json` and `config/tillr/deny-list.json` for `scout`, `design`, `plan`, and `conflict-answer`. | `116` `read_file` calls (`86.7%` of `scout`, `100%` of `plan`/`conflict-answer`, `69%` of `design`). |
| **`docs:design-pair:<slug>` & `docs:rulings-roadmap`** | Auto-pair `docs/design/<slug>.md` with `docs/design/<slug>-plan.md` (`23` empirical co-reads) and inject a compact `docs/reference/operating-rulings.md` + `docs/tillr/roadmap.md` TOC/digest for `review` and `design`. | `docs/reference/operating-rulings.md` `#1` access in `review`/`compliance` (`37.1%` of runs), `rg -n "^##"` doc scans, and multi-chunk `roadmap.md` paging. |
| **`run:gate-and-diff` + `fact_check_report.json`** | Inline `candidate.diff`, enclosing functions/tests, `pack-mirror --check` parity, and deterministic citation preflight (path existence, symbol resolution, `git merge-base --is-ancestor`, `uvx vantage-check`) for `review`/`compliance`. | Cuts `70.2%` read/search turns in `review`/`compliance` (`93.5%` non-diff reads, `158` `rg` calls, `12` `vantage-check` calls, `10` parity checks) toward 1–2 turns. |
| **`pkg:<module>/<subpkg>` + `repo:symbol-index`** | Per-package exported/key symbols, CLI flags, `*_test.go` test names (`rg "^func Test"`), and `statemap` `.sm` transition graphs updated incrementally per commit. | Bulk of `1,420` `rg -n` discovery calls; lifts tool-free `classify` from `35.8%` to `~55–58%` (with `"no-decision"` bail-out for cross-package blasts). |
| **Memoized `scout` -> `design`/`plan` slice** | Persist `scout`'s verified file/symbol/line-span findings anchored to `base_sha` as structured handoff context. | Eliminates **`62.6%` (`67 / 107`)** re-read overlap on paired items. |
| **Reactive wakeup over polling (`build` brief/harness)** | Enforce `WaitMsBeforeAsync: 10000` + `NotificationTimeoutSeconds` + end-turn reactive wakeup instead of `manage_task(status)` polling loops. | `manage_task` accounts for **`31–32%` (`3,856` calls)** of `build` tool calls and `24.3%` (`853` calls) of `read_file` task-log reads. |
