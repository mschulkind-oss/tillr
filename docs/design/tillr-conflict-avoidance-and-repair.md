---
title: "Head off landing conflicts as early as possible, and repair each at the lowest cost"
author: "Agent"
date: 2026-11-25
updated: 2026-11-30
status: in-review
stage: DESIGN
stage-since: 2026-11-25
tags:
  - tillr
  - drain
  - gate
  - land
  - conflict
  - repair
  - design
summary: "On 2026-11-25 between 05:30 and 13:30 EST, 22 candidate landings ended in squash-conflict after 630.2 last-span gate-minutes (793.8 all-span gate-minutes), triggering 181.9 minutes of mostly cold-session -cfix repair runs ($11.51) and 413.3 minutes of full post-repair re-gates. Grounded at 0a0b81373aaf — where lane_base = tip (43455fc4dd), pre-gate and mid-gate merge-tree cancellation (2c1adc45), shared-path queue serialization (36b0afd6..55da75f7, D-CAR5), pack-mirror mechanical conflict repair (b0fc3f57), call-suspends landing answers (8b3db8fb), and goaffected's per-package verdict digest engine (8231d777) are now built — this design ranks six conflict-avoidance and low-cost repair options, poses three owner questions (OQ-CAR1 through OQ-CAR3), and decomposes the remaining work in tillr-conflict-avoidance-and-repair-plan.md."
next: "Build unblocked companion-plan tasks s1 (mechanical pre-gate and post-conflict rebase with effective-base detection), s2 (warm-session conflict turns on footer sessions and conflict-return dispatch priority), and s3 (same-item Go package verdict reuse wired through tillr-loop and change-gate with incremental flushing); the owner rules OQ-CAR1 (task s4), OQ-CAR2 (task s6), and OQ-CAR3 (task s5)."
depends-on:
  - landing-principles.md
  - landing-principles.md#2-re-application-preserves-the-change-not-the-patch
  - landing-principles.md#3-gate-what-will-be-the-tip-once
  - landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work
  - landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act
  - landing-principles.md#15-land-the-smallest-functional-change
  - gate-test-capacity.md
  - gate-test-capacity.md#OQ-GTC4
  - gate-test-caching.md
  - tillr-green-trunk-worker-rebase.md
  - tillr-shared-path-serialization.md
  - tillr-utility-contracts.md
related:
  - tillr-conflict-avoidance-and-repair-plan.md
  - ../research/gate-batching.md
  - tillr-core-and-git-landing.md
  - tillr-change-scoped-checks.md
vantage:
  status-chip: true
---

# Head off landing conflicts as early as possible, and repair each at the lowest cost

**Status:** 2026-11-30, verified at `0a0b81373aaf` (2026-11-25 audit recorded at `7a09eeb863d7`). Both assumed baseline siblings are now built: `item-request-eab5370855` (`43455fc4dd` switched [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) to `"lane_base": "tip"` under [`D-GR55`](../reference/gate.md#D-GR55)) and `item-request-347d54ef07` (`2c1adc45` added `prepareActiveGate` and `checkActiveGatesOnTrunkMove` in [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)). Of the work designed here, [`D-CAR5`](#D-CAR5) is built (`36b0afd6`..`55da75f7` shipped [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) `D-SPS1`–`D-SPS7`, adding `ReasonPathHeld = "shared-path-held"` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) and [`tools/tillr-drain/internal/pathclaims/`](../../tools/tillr-drain/internal/pathclaims/)); [`D-CAR2`](#D-CAR2) is partly built (`b0fc3f57` added zero-LLM `repairMirrorOnlyConflict` and `RebasedFromHead` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) and [`judge.go`](../../tools/tillr-drain/drain/judge.go), and `6079c019` / `c9455679` / `8b3db8fb` added `answerAsToolResult` warm turns for `call-suspends`, while `conflictFix` still runs an agent `fix` turn when `moveLaneOntoTip` cleanly rebases non-mirror changes and still forces `reason = "trunk-conflict"` with `fix.SessionTurn = false` on `footer` sessions); and [`D-CAR3`](#D-CAR3) is partly built (`8231d777` and `ff91d16e` ported `go-affected` and `change-gate` to Go in [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), implementing `GoPackageVerdictsFile = "gate.go-packages.json"` and `LoadPriorCfixVerdicts` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go), while `rg -n 'GoVerdictsInEnv|TILLR_GO_VERDICTS' tools/tillr-loop tools/tillr-gate/change_gate.go` returns nothing and [`runner.go`](../../tools/tillr-gate/goaffected/runner.go) writes `VerdictsOut` only at exit). Sibling [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) and `<lane>/trunk-overlap.json` (`rg -n 'trunk-overlap' tools/tillr-drain tools/tillr-run` returns nothing) remain unbuilt. Decisions [`D-CAR1`](#D-CAR1) through [`D-CAR8`](#D-CAR8) in [§7](#7-decision-ledger) are designer decisions made from operator request `item-request-8972f1b9b7` and may be overturned by the owner.

> **In short.** Once new lanes start from trunk tip (`item-request-eab5370855`, `43455fc4dd`) and unmergeable gates stop immediately (`item-request-347d54ef07`, `2c1adc45`), `8` of the `22` conflicts from 2026-11-25 disappear outright and `572.6` of `630.2` pre-conflict gate-minutes are saved, leaving **`14` conflicts, `~211.6` pre-abort gate-minutes, `~115.8` cold-session `-cfix` agent-minutes, and `~214.6` post-repair re-gate minutes**. Ranked by leverage and trunk-activity cost, the owner should take **Option 2** first (mechanical `merge-tree` rebase with zero LLM turns when clean, plus warm-session `-cfix` resume on real textual conflicts), **Option 5** second (wire `tillr-gate go-affected`'s existing same-item per-package digest verdicts across gates and repairs with incremental flushing), **Option 4** third (pre-lane `livePaths` serialization from [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md), now built, plus splitting [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) per [`OQ-CAR1`](#OQ-CAR1)), and **Option 1** fourth (ordered after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) Slices 1–2 to deliver path-filtered `<lane>/trunk-overlap.json` turn-gap notices per [`OQ-CAR3`](#OQ-CAR3)). **Option 3** (pairwise in-flight `merge-tree`) is omitted or restricted to gate-entry leapfrog holds ([`OQ-CAR2`](#OQ-CAR2)), and **Option 6** as a global gate-order lock is rejected under [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) (`606b43306d`), with its lawful halves folded into Options 2 and 4.

**Why it matters.** On 2026-11-25 (`05:30`–`13:30 EST`), `22` `squash-conflict` landings burned `630.2` last-span gate-minutes (`793.8` all-span gate-minutes), `181.9` `-cfix` agent-minutes (`$11.51`, `27.7M` tokens, with `15` of `21` repair runs throwing away warm sessions), and `413.3` post-repair re-gate minutes — `1,225.4` lane and gate minutes in eight hours ([§1](#1-the-2026-11-25-conflict-record-measured)).

**The shape.** Make every unavoidable conflict near-free first (`Option 2` + `Option 5`, both $O(0)$ per trunk move), prevent known hot-file collisions before lane allocation (`Option 4`, $O(|\text{released paths}|)$ per landing), order path-filtered turn-gap overlap notices (`Option 1`) directly onto [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md)'s `tillr-run lane-rebase` and hook channel, and never re-introduce a global gate queue ([§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4](#4-weighing-the-six-options), [§5](#5-ranking-and-recommended-package)).

**Cost.** Zero SQLite DDL changes and zero new event kinds required (`Option 1` adds one monotonic lane-local notice file `<lane>/trunk-overlap.json` alongside [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md)'s `<lane>/trunk-green.json` and an optional additive `changed_paths` array on `land.landing`). In [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md), three build tasks (`s1`–`s3`) wait on no question (`CAR-B3` is already built on `HEAD`), while three (`s4`–`s6`) wait on [`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3) ([§8](#8-standalone-build-items)).

**Start at** [§1](#1-the-2026-11-25-conflict-record-measured) for the 22-conflict audit, [§4](#4-weighing-the-six-options) for the per-option trigger/carrier/cost/savings analysis, and [§5](#5-ranking-and-recommended-package) for the ranked table.

**Needs your ruling:** [`OQ-CAR1`](#OQ-CAR1), [`OQ-CAR2`](#OQ-CAR2), [`OQ-CAR3`](#OQ-CAR3).

---

## 1. The 2026-11-25 Conflict Record, Measured

### 1.1 Query scope and accounting method

Querying `.tillr/state.db` (`events`, `runs`) and Git commit trees on `2026-11-25` across `05:30:00`–`13:30:00 EST` (`10:30:00`–`18:30:00 UTC`, `events.seq` `7632..14437`) for `kind = 'land.landing'` with `json_extract(payload, '$.result') = 'squash-conflict'` yields **22 conflict landings**:

- **Pre-conflict gate wall time:** Measuring each conflicted run from its latest preceding `gate.started` to `land.landing` totals **`630.2` gate-minutes**; measuring from the earliest `gate.started` of that `run_id` (capturing restarted gates on `#12`, `#13`, and `#19`) totals **`793.8` gate-minutes** (summarized in `item-request-347d54ef07` as `"about 650 gate-minutes in all"`). Unless noted, per-option gate savings below use the conservative **`630.2`-minute** last-span figure so restarted gate spans are never double-counted.
- **Follow-on `-cfix` repair runs:** Those 22 conflicts staged **`21` `-cfix` runs** (`#6`, `5fcba81a2a-a6`, stepped into a fresh attempt rather than `-cfix`). Inside the audit window, `18` completed (`3` conflicts at `13:29 EST` — `#20`, `#21`, `#22` — ran their repairs immediately after `13:30 EST`), consuming **`181.9` agent-minutes**, **`$11.51`**, and **`27,672,430` tokens**. Only **`1` of `21`** (`#12`, `run-item-request-b4a09d22e8-a2-cfix`, `2.80m`, `$0.69`) resumed its warm worker session (`resumed-worker`); **`15`** discarded warm sessions because `conflictFix` forced `reason = "trunk-conflict"` (`fix.SessionTurn = false`), **`4`** hit `session-missing`, and **`1`** hit `lane-unavailable`.
- **Post-repair re-gate cost:** `17` completed `-cfix` candidates entered a full post-repair gate, spending **`413.3` additional gate-minutes**, and **`3` of those `-cfix` runs ended in a second `squash-conflict`**: `#5` (`9664864271-a2-n1-cfix`, `33.9m`), `#14` (`56ef86bc43-a2-n1-cfix`, `50.2m`), and `eab5370855-a2-n3-cfix` (`4.0m` at `13:52 EST`).

### 1.2 When mergeability broke (`git merge-tree --write-tree`)

Replaying `git merge-tree --write-tree --merge-base=<base_sha> <trunk_commit> <head_sha>` against every `land.landing` (`result = "landed"`) in sequence partitions the 22 conflicts by the exact phase in which mergeability first failed:

| Phase where `merge-tree` first failed | Raw count (`lane_base = green`) | Pre-conflict gate (last-span) | `-cfix` agent time | Post-repair re-gate | Fate under `eab5370855` (`lane_base = tip`) |
| :--- | ---: | ---: | ---: | ---: | :--- |
| **Before attempt start** (stale `green` base `95d7043eb6` from `04:39 EST`) | `16` (`#2, #7–#13, #15–#22`) | `484.4m` | `124.0m` | `296.2m` | **`8` vanish completely** (`#2, #7, #8, #9, #10, #15, #16, #17`); **`1` (`#12`)** becomes a build-window collision; **`7` (`#11` vs `#9`, `#13, #18–#22`)** become gate-window collisions |
| **During worker build** (`started_at < winner_landed <= finished_at`) | `4` (`#1, #3, #5, #6`) | `65.8m` | `45.1m` | `58.6m` | Stay build-window collisions (`+ #12` = **`5` total**) |
| **During / waiting for gate** (`finished_at < winner_landed <= conflict_ts`) | `2` (`#4, #14`) | `79.9m` | `12.8m` | `58.5m` | Stay gate-window collisions (`+ #11, #13, #18–#22` = **`9` total**) |
| **Total** | **`22`** | **`630.2m`** | **`181.9m`** | **`413.3m`** | **`8` eliminated, `14` remaining** (`5` build-window, `9` gate-window) |

Two pathological artifacts of `lane_base = green` (`95d7043eb6`) stand out in the Git history of those 16 stale-base runs:

1. **False conflict after manual worker rebase (`#12`, `run-item-request-b4a09d22e8-a2`, `59.7m` gate):** The worker saw `main` ahead of `95d7043eb6` and manually rebased its candidate commit (`c8a00bf2` [unlanded]) onto `f17d0c36` (`HEAD^ == f17d0c36`), while `<lane>/base_sha` and `TILLR_GOAL_BASE` stayed `95d7043eb6`. At `11:26:40 EST`, `tillr-land` ran `git merge-tree --merge-base=95d7043eb6` instead of `f17d0c36`, replaying `20` intermediate `main` commits against themselves and failing on `15` paths — whereas `git merge-tree --write-tree --merge-base=f17d0c36` against the `11:26:40 EST` trunk tip (`19f56bb8`) **exits `0` with zero conflicts**.
2. **Manual `main` snapshot squashed onto stale base (`#13`, `run-item-request-7913681e82-a1`, `59.7m` last-span / `91.6m` all-span gate):** Starting on `95d7043eb6`, the worker merged `main`'s tree into its commit (`1753be75` [unlanded], `292` changed files relative to `95d7043eb6`) while `HEAD^` remained `95d7043eb6`. When two more items landed during its gate, `tillr-land` replayed all `292` files from `95d7043eb6` and collided across `38` paths.

### 1.3 Hot-file concentration and per-episode audit table

Collapsing 1-to-1 `yolo-packs/tillr/files/local/share/tillr/...` pack mirrors onto their canonical `tools/...` and `docs/...` sources, **two file clusters drove `16` of the `22` conflicts (`73%`)**:

- **[`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (`+ sub-docs`):** **`10` of `22` conflicts** (`9` on the parent file `#2, #3, #6, #8, #12, #13, #18, #19, #22`, plus `#16` on `docs/design/tillr-utility-contracts/tillr-run.md`). Independent utility-contract items repeatedly collided on the parent document's shared Decision Ledger and reach-in/slice tables.
- **`tools/tillr/watch/*.go` (`pattern.go`, `rules.go`, `lint_rules.go`, `eval.go`, `git.go`, `variables_test.go`):** **`8` of `22` conflicts** (`#7, #9, #10, #11, #12, #13, #14, #20`; `pattern.go` and `rules.go` in `6` each).
- **`tools/gate/checks/*` and `tools/gate/go-test-edges.json`:** **`5` of `22` conflicts** (`#8, #12, #13, #18, #19`). Individual checks already live in separate `tools/gate/checks/<id>.json` files; collisions hit `tools/gate/go-test-edges.json` (`#8, #12, #13`) and shared check files edited by two items at once (`go-affected.json`, `change-checks-test.json`).
- **[`docs/reference/gate.md`](../reference/gate.md):** **`3` of `22` conflicts** (`#18, #19, #21`).

| # | `seq` | EST | `run_id` | Broke (actual -> `tip`) | Gate (`m`) | `-cfix` (`m` / resume) | Re-gate (`m`) | Canonical conflict paths (abbreviated) |
| ---: | ---: | :--- | :--- | :--- | ---: | :--- | ---: | :--- |
| 1 | 7632 | 06:31 | `run-item-request-9664864271-a2-n1` | build -> build | 31.7 | 12.7 (cold) | 33.9 (conflict #5) | `tools/tillr-drain/why.go` |
| 2 | 7660 | 06:39 | `run-item-request-395fc64870-a5` | pre-start -> **none** | 0.2 | 11.3 (cold) | 0.2 | `docs/design/tillr-utility-contracts.md` |
| 3 | 7864 | 07:00 | `run-item-request-7a32402c34-a3` | build -> build | 0.2 | 13.7 (cold) | 0.1 | `docs/design/tillr-utility-contracts.md` |
| 4 | 7902 | 07:03 | `run-item-request-da2e75c68f-a1-n1` | gate -> gate | 29.7 | 0.5 (cold) | 18.8 | `tools/tillr-drain/drain/schema_roll_test.go` |
| 5 | 8109 | 07:19 | `run-item-request-9664864271-a2-n1-cfix` | build -> build | 33.9 | 18.7 (cold) | 24.6 | `tools/tillr-drain/drain/pass.go` |
| 6 | 8536 | 08:03 | `run-item-request-5fcba81a2a-a6` | build -> build | 0.1 | — (next `-a7`) | — | `docs/design/tillr-utility-contracts.md` |
| 7 | 9231 | 09:01 | `run-item-request-5f7f79fac4-a1-n7-...` | pre-start -> **none** | 19.1 | 5.5 (cold) | 34.4 | `tools/tillr/watch/{eval,lint_rules,lint_test,pattern,rules,source}.go` |
| 8 | 9321 | 09:07 | `run-item-request-4435f97b69-a1` | pre-start -> **none** | 11.4 | 12.4 (cold) | 65.4 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `go-affected.json`, `go-test-edges.json`, ... |
| 9 | 10687 | 10:22 | `run-item-request-947bbd0a3b-a2-n1` | pre-start -> **none** | 29.2 | 11.1 (cold) | 34.0 | `tools/tillr/watch/{lint_rules,pattern,rules}.go` |
| 10 | 10724 | 10:24 | `run-item-request-9da553ae27-a1` | pre-start -> **none** | 29.8 | 10.6 (cold) | 29.8 | `tools/tillr/watch/{git,git_eval_test}.go` |
| 11 | 10742 | 10:24 | `run-item-request-56ef86bc43-a2-n1` | pre-start -> gate (vs #9) | 31.5 | 12.4 (cold) | 50.2 (conflict #14) | `tools/tillr/watch/{lint_rules,pattern,rules,tillr_source}.go` |
| 12 | 11887 | 11:26 | `run-item-request-b4a09d22e8-a2` | pre-start -> build* | 59.7 | 2.8 (**warm**) | 29.8 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `watch/*`, `go-affected.json` (*clean on `HEAD^`!) |
| 13 | 11892 | 11:26 | `run-item-request-7913681e82-a1` | pre-start -> gate | 59.7 | 27.6 (missing) | — (next `-a2`) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `watch/*`, `go-test-edges.json` (`38` paths) |
| 14 | 11938 | 11:28 | `run-item-request-56ef86bc43-a2-n1-cfix` | gate -> gate | 50.2 | 12.3 (cold) | 39.7 | `tools/tillr/watch/{lint_rules,pattern,rules}.go` |
| 15 | 12095 | 11:38 | `run-item-request-6321447ce5-a1` | pre-start -> **none** | 10.2 | 3.5 (cold) | 27.8 | `tools/tillr-view/launcher_observatory_test.go` |
| 16 | 12554 | 12:02 | `run-item-request-4d1ca1e121-a3` | pre-start -> **none** | 33.2 | 4.9 (missing) | 25.0 | [`tillr-utility-contracts/tillr-run.md`](./tillr-utility-contracts/tillr-run.md), `tools/tillr-run/main.go` |
| 17 | 12611 | 12:04 | `run-item-request-d570a35de8-a2-n3` | pre-start -> **none** | 21.3 | 7.1 (cold) | 12.0 | `tools/tillr-drain/drain/heavy_loop.go` |
| 18 | 13264 | 12:39 | `run-item-request-8721e56757-a2` | pre-start -> gate | 26.6 | 9.5 (cold) | 38.2 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), [`gate-test-capacity.md`](./gate-test-capacity.md), [`docs/reference/gate.md`](../reference/gate.md) |
| 19 | 14415 | 13:29 | `run-item-request-26f0d1b1d4-a2-n1` | pre-start -> gate | 37.3 | 5.2 (unavail) | — (post-13:30) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `pack-sync.test.py`, `tools/gate/checks/*` |
| 20 | 14424 | 13:29 | `run-item-request-8fdabc44ba-a4-n3` | pre-start -> gate | 38.4 | — (post-13:30) | — (post-13:30) | `tools/tillr/watch/{lint_rules,pattern,variables_test}.go` |
| 21 | 14434 | 13:29 | `run-item-request-eab5370855-a2-n3` | pre-start -> gate | 38.4 | — (post-13:30) | 4.0 (conflict) | [`docs/reference/gate.md`](../reference/gate.md) |
| 22 | 14437 | 13:29 | `run-item-request-7913681e82-a3` | pre-start -> gate | 38.4 | — (post-13:30) | — (post-13:30) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `tillr-docs.test.py` (ported in `874381de`) |

### 1.4 Authority boundary: standing owner rulings, designer decisions, and open questions

- **Standing owner rulings obeyed without change:**
  - [`landing-principles.md`](./landing-principles.md) ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict)–[§17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)) and its trunk-activity test (*"a mechanism whose cost rises with trunk activity is pointed the wrong way"*).
  - [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) (`2026-11-24`, implemented in `606b43306d`): gates are **never** batched or held in an arrival-order gate queue (`Schedule A`: start every ready gate immediately).
  - [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger): repository/document layout and workflow policy choices belong to the owner ([`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3)), never guessed as settled rulings.
- **Designer recommendations (`2026-11-25`, not owner rulings; the owner may overturn any of them):** [`D-CAR1`](#D-CAR1)–[`D-CAR8`](#D-CAR8).

---

## 2. Assumed Baseline (`eab5370855`, `347d54ef07`) and Ordering After `35c954f928`

### 2.1 What `eab5370855` and `347d54ef07` already remove — and what they leave behind

1. **`item-request-eab5370855` (`lane_base: "tip"` + unproved-base worker briefing, built in `43455fc4dd` / [`D-GR55`](../reference/gate.md#D-GR55)):**
   - Eliminates **`8` of the `22` conflicts outright** (`#2, #7, #8, #9, #10, #15, #16, #17`, saving `154.3m` pre-conflict gate, `66.1m` `-cfix`, and `228.5m` post-repair re-gate). Note that `#9` (`947bbd0a3b`) and `#11` (`56ef86bc43`) built side-by-side at `09:48`–`09:53 EST` on `tools/tillr/watch/{pattern,rules}.go`: under `lane_base: "tip"`, `#9` lands cleanly at `10:22 EST` while `#11` (`31.5m` gate) becomes an in-flight collision against `#9`.
2. **`item-request-347d54ef07` (skip pre-gate or stop live gate via `git merge-tree --write-tree`, built in `2c1adc45` / [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)):**
   - Standalone (even without `eab5370855`), skips `20` of `22` gates before `gate.started` and aborts `#4` and `#14` mid-gate when their colliding winner lands, saving **`572.6` of `630.2` pre-conflict gate-minutes** (leaving `57.6m` spent prior to abort: `15.5m` in `#4` and `42.1m` in `#14`), while saving **`0` `-cfix` runs** and **`0` post-repair re-gate minutes**.
3. **Combined baseline (`eab5370855` + `347d54ef07`) — the exact residual problem Options 1–6 compete to solve:**
   - **`14` conflicts still happen:** `5` during build (`#1, #3, #5, #6, #12` — skipped at `0m` gate by `347d54ef07`, saving `125.6m` pre-conflict gate) and `9` during/before gate (`#4, #11, #13, #14, #18, #19, #20, #21, #22` — where `347d54ef07` saves `138.8m` after the colliding landing arrives, but **`~211.6m` of gate work already ran before abort**).
   - **`~115.8m` (`$7.60`) of cold-session `-cfix` repair runs** and **`~214.6m` of post-repair Go re-gates** still execute across those `14` episodes (note: `5e728e5a58` / [`D-GR53`](../reference/gate.md#D-GR53) since deferred `tillr-drain/drain` integration tests to after-merge proof, while keeping all 38 other Go test packages — including `tools/tillr/watch`, `tools/gate`, `tools/tillr-gate`, `tools/tillr-run`, `tools/tillr-loop`, and `tools/tillr-view` — inside pre-merge `go-affected`).

### 2.2 Ordering `Option 1` after `item-request-35c954f928` ([`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md))

The request directs this design to *"absorb or order after"* `item-request-35c954f928` (*"tell a running worker when the trunk goes green and let it rebase"*). Because `35c954f928` has now landed its full specification in [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (`7a09eeb863`, [`D-WR1`](./tillr-green-trunk-worker-rebase.md#D-WR1)–[`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8) and [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)), **ordering Option 1 (`CAR-B5`) directly after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) Slices 1–2** avoids duplicating the worker-rebase machinery and reuses four pieces unchanged ([`D-CAR4`](#D-CAR4)):

1. **Green and check-repair notices stay governed by [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (`<lane>/trunk-green.json`, [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)):** Workers on an already-green base hear nothing when unrelated commits prove; workers on an unproved or red base receive `<lane>/trunk-green.json` (`green-advanced` or `check-repaired-on-tip`).
2. **Safe mid-run rebase and `<lane>/base_sha` advancement reuse `tillr-run lane-rebase` and `rebased-base.json` ([`D-WR4`](./tillr-green-trunk-worker-rebase.md#D-WR4), [`D-WR5`](./tillr-green-trunk-worker-rebase.md#D-WR5)):** [`tillr-green-trunk-worker-rebase.md` Section 4.1](./tillr-green-trunk-worker-rebase.md#41-why-raw-git-rebase-by-a-worker-is-unsafe-today) diagnoses the exact `TILLR_GOAL_BASE` vs. `HEAD` drift that caused false conflict `#12` (`b4a09d22e8-a2`) and solves it via `tillr-run lane-rebase` (`rebase_trunk` tool on `pi` and `claude`) writing an authorized `rebased-base.json` receipt read by [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`claude/landing.go`](../../tools/tillr-run/claude/landing.go), and `settleBase`.
3. **`Option 1` (`CAR-B5`) adds only path-overlap detection (`<lane>/trunk-overlap.json`) on top of that channel ([§4.1](#41-option-1-ordered-after-35c954f928-turn-gap-notices-to-a-running-worker)):** When `land.landing` (`result == "landed"`) modifies paths intersecting an active writing lane's modified or untracked files, `tillr-drain` writes `<lane>/trunk-overlap.json` (`target_sha`, `overlapping_paths`) outside `<lane>/worktree`, authorizing `tillr-run lane-rebase` (`--reconcile` when overlapping hunks conflict per [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8)) to advance `effective_base_sha` to `target_sha` even when the lane's prior base was already green.
4. **Advisory vs. mandatory rebase on `path-overlap` ([`OQ-CAR3`](#OQ-CAR3)):** While [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) settles opt-in vs. loop-only rebase for `trunk-green.json`, [`OQ-CAR3`](#OQ-CAR3) asks whether a `trunk-overlap.json` notice stays advisory with pre-gate mechanical fallback (`CAR-B1`) or blocks `land` until the worker rebases.

---

## 3. Checked Against the Landing Principles and Gate-Batching Ruling

Every option is tested against [`landing-principles.md`](./landing-principles.md) — specifically **the trunk-activity rule** (*"a mechanism whose cost rises with trunk activity is pointed the wrong way"*), [§2 (*Re-application preserves the change, not the patch*)](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§9 (*Fix the machinery; never hand-carry the work*)](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work), [§13 (*A held state names a mover that can still act*)](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [§14 (*Convict a run on what it did, not on what happened while it ran*)](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) — plus owner ruling [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) (`606b43306d`: no gate batching and no arrival-order gate lock):

| Option | Trunk-activity cost test | [`landing-principles.md`](./landing-principles.md) & [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) check | Ruling constraint |
| :--- | :--- | :--- | :--- |
| **Option 1** (ordered after `35c954f928`) — Turn-gap notice to running worker | **Fails if broadcast; passes when path-filtered.** Unfiltered notices wake $L$ agents on every landing ($O(L)$ LLM turns per trunk move). Path-filtering (`changed_paths ∩ lane_touched != ∅`) costs `< 5 ms` of local Git plumbing in `tillr-drain` and `0` LLM turns on disjoint landings. | Preserves [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) and touches no gate queue ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)). | Must filter strictly by touched paths (`Option 1`) alongside [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md)'s unproved/red-base filter (`35c954f928`), and read at turn gaps only (`0` mid-tool interrupts). |
| **Option 2** — Mechanical repair first + warm-session `-cfix` | **Passes ($O(0)$ per trunk move).** Runs `git merge-tree` / `commit-tree` once when a candidate prepares to gate or conflicts — independent of how many unrelated commits landed meanwhile. | Enforces [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work); stops convicting clean rebases with paid LLM turns ([§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)). | Must verify the rebased tree (`Option 5` reuses unchanged check digests rather than skipping verification). |
| **Option 3** — Pairwise in-flight `merge-tree` | **Fails on building worktrees; marginal at gate entry.** Polling $B$ dirty worktrees costs $O(B(B+G))$ per edit/landing and holds finished candidates behind uncommitted workers. Gate-entry check against $G$ gating candidates costs $O(G)$ (`< 30 ms`). | Holding behind a gating candidate names an active mover ([§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)), **but** trades guaranteed wait latency when the ahead gate fails to avoid bounded conflict waste ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4), [`gate-batching.md` §2](../research/gate-batching.md#2-why-batching-was-rejected)). | Never test uncommitted building worktrees; if enabled ([`OQ-CAR2`](#OQ-CAR2)), test only at gate entry against `l.verifying` and release immediately on ahead gate failure. |
| **Option 4** — Pre-lane hot-file serialization + file split | **Passes ($O(|\text{released paths}|)$ per landing).** Splitting hot docs reduces conflict surface permanently; `livePaths` holds colliding items before lane allocation (`0` wasted worker or gate CPU). | Directly implements [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) (`D-SPS1`–`D-SPS7`), obeys [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) (`DeferredBy` names active holder), and leaves disjoint gates parallel ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)). | Exact file paths only (never directory/package locks); release immediately on `landed` or `parked`. |
| **Option 5** — Post-repair check / Go package verdict reuse | **Passes ($O(0)$ per trunk move).** Digest computation runs once per candidate gate over declared package inputs; trunk moves on untouched packages leave digests identical (`100%` hit). | Directly enforces [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once) on the rebased candidate tree while skipping redundant package runs whose exact declared inputs already passed. | Must hash inputs at the **post-rebase candidate tree** (`head_sha^{tree}`), never carrying over a verdict whose package files or reverse-edge dependencies changed. |
| **Option 6** — Front-of-gate-order after repair | **Fails if built as a global gate lock; passes as per-path hold retention.** Commit `606b43306d` removed `test_slots.go` under [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4); every ready gate starts at once. Blocking unrelated gates behind a repaired candidate violates [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4). | Keeping `livePaths` held across `-cfix` (`D-SPS3`) + dispatching `-cfix` ahead of fresh ordinary starts prevents same-path leapfrogging without blocking a single disjoint gate. | Reject any cross-item gate lock; implement via continuous `livePaths` hold across `-cfix` (`CAR-B3`) + priority `-cfix` lane dispatch (`CAR-B1`). |

---

## 4. Weighing the Six Options

For each option below, **Standalone 2026-11-25 savings** measures the option alone against the raw `22`-conflict record (`630.2m` pre-conflict gate, `181.9m` `-cfix`, `413.3m` post-repair re-gate), and **Incremental savings net of `eab5370855` + `347d54ef07`** measures what it saves on the `14` remaining conflicts (`211.6m` pre-abort gate, `115.8m` `-cfix`, `214.6m` post-repair re-gate).

### 4.1 Option 1 (ordered after `35c954f928`): Turn-gap notices to a running worker

- **Recorded fact that triggers it:**
  - Existing `land.landing` event (`result == "landed"`, `trunk_before`, `trunk_after`). `tillr-drain` computes `changed_paths = git diff-tree -r --no-commit-id --name-only <trunk_before> <trunk_after>` (canonicalizing `yolo-packs/tillr/` mirrors) and intersects it against each active writing lane's touched paths (`git diff --name-only <effective_base>` union untracked files from `git status --porcelain`). A `path-overlap` notice fires iff the intersection is non-empty. (Green/repair notices on unproved bases are handled by [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md)'s `<lane>/trunk-green.json`, [§2.2](#22-ordering-option-1-after-item-request-35c954f928-tillr-green-trunk-worker-rebasemd).)
- **Message or event that carries it (`existing` SQLite events + `new` `<lane>/trunk-overlap.json` notice file reusing `35c954f928` hooks):**
  - **No new SQLite event kind is required** (optionally add `changed_paths []string` to `land.landing` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) so watch/view readers avoid shelling out to `git diff-tree`).
  - **New monotonic lane file `<lane>/trunk-overlap.json`:** `tillr-drain` writes `{"seq", "target_sha", "overlapping_paths", "updated_at"}` atomically outside `<lane>/worktree` alongside `<lane>/trunk-green.json` ([`D-WR2`](./tillr-green-trunk-worker-rebase.md#D-WR2)), with `trunk-overlap-ack.json` in `run.DurableDir` ensuring each `target_sha` surfaces at most once.
  - **Turn-gap reader & rebase helper (reused from [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) Slices 1–2):** The Pi turn-gap extension (`run-pi`) and Claude `PostToolUse` `additionalContext` hook ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)) read `<lane>/trunk-overlap.json` at the next tool/turn boundary and offer `rebase_trunk` (`tillr-run lane-rebase`, updating `rebased-base.json` per [`D-WR5`](./tillr-green-trunk-worker-rebase.md#D-WR5)); `muse` and `agy` (`cannot-resume`) catch up between nodes or via `CAR-B1` pre-gate rebase.
- **Cost per trunk move:**
  - `tillr-drain`: `1` `git diff-tree` (`~2 ms`) + `1` `git status`/`diff` per active writing lane (`~3 ms` x `2–4` lanes = `< 15 ms`).
  - Agent LLM cost: **`0` tokens on disjoint landings**; `1` warm turn-gap rebase (`~1–3m`) only when an active worker actually edited the landed file or benefits from a clean `green` advance.
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Catches the **`4` build-window conflicts** (`#1, #3, #5, #6`), avoiding **`65.8m` pre-conflict gate**, **`3` `-cfix` runs (`45.1m` cold -> `~8m` warm in-session, saving `~37m`)**, and **`58.6m` post-repair re-gate** (including preventing repeat conflict `#5`). Cannot help `#4` or `#14` (worker already exited before winner landed) or the `16` pre-start conflicts.
  - *Net of `eab5370855` + `347d54ef07`:* Catches **`5` build-window conflicts** (`#1, #3, #5, #6, #12`), saving **`0m` gate before conflict** (already `0m` under `347d54ef07`), **`4` `-cfix` runs (`~35m` net agent time)**, and **`~88m` post-repair re-gate** (before Option 5). Net of Option 4 (`livePaths`), its incremental role narrows to undeclared-path build overlaps plus `35c954f928` green-advance notices.

### 4.2 Option 2: Mechanical repair first, and warm-session resume on real conflicts

- **Recorded fact that triggers it:**
  1. *Pre-gate / post-conflict mechanical rebase:* Existing candidate commit (`drain.candidate` / `candidate.prepared`: `base_sha`, `head_sha`) when `base_sha` lags the configured trunk tip (`l.trunkBranch()`, `refs/heads/main` by default), or existing `land.landing` (`result == "squash-conflict"`). First compute `effective_base`: if `head_sha^ != base_sha` and `is-ancestor(base_sha, head_sha^)` and `is-ancestor(head_sha^, trunk_tip)` (as in `#12`), set `effective_base = head_sha^`; else `effective_base = base_sha`. Run `git merge-tree --write-tree --merge-base=<effective_base> <trunk_tip> <reapply_head>`.
  2. *Warm-session conflict repair (`SessionTurn = true`):* Triggered only when `git merge-tree --write-tree` exits `1` on non-mirror paths (`b0fc3f57` already repairs generated pack-mirror-only conflicts mechanically in `repairMirrorOnlyConflict`).
- **Message or event that carries it (`existing` events only):**
  - **Zero new event kinds.**
  - When `merge-tree` exits `0` (`tree_oid`) or `moveLaneOntoTip` rebases cleanly: `Loop` creates a single rebased commit `new_head` onto `<trunk_tip>` preserving author/message from `<reapply_head>`, records `RebasedFromHead` for `judgeCandidate`, updates `<lane>/base_sha` and `<lane>/item_base_sha`, appends **existing** `candidate.prepared`, and proceeds straight to `Loop.verify` with **zero LLM runs** (removing the unconditional `fix` agent dispatch on `moved != ""` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go), bounded per pass like `mirrorRepairCount`).
  - When `merge-tree` exits `1`: `8b3db8fb` already answers open `call-suspends` landing calls in-session (`answerAsToolResult`). Extending warm resume to `footer` worker sessions replaces `reason = "trunk-conflict"` (`fix.SessionTurn = false`, which discarded `15` warm sessions on 2026-11-25): when `conflictWorkerReason` validates a same-lane warm session (`resumed-worker`), `conflictFix` keeps `<lane>/worker-session.json` intact, resets `<lane>/worktree` onto `<trunk_tip>` with conflict markers (`git cherry-pick --no-commit <effective_base>..<reapply_head>` or staged conflict markers plus `candidate.diff`), and dispatches **existing** `run.allocate` (`-cfix`) with **`fix.SessionTurn = true`** (falling back to a fresh `SessionTurn = false` run only when no warm session is available or a warm `-cfix` turn repeats the conflict). Returning conflict repairs (`ReasonReturned` with `Cause == RefusalConflict`) also rank ahead of fresh unstarted ordinary items in [`tools/tillr-drain/internal/dispatchorder/`](../../tools/tillr-drain/internal/dispatchorder/).
- **Cost per trunk move:**
  - **`0` (`$O(0)$ per trunk move).** Nothing runs when `main` advances unless a candidate actually enters `verify` or hits `squash-conflict`; one `git merge-tree` + `commit-tree` takes `< 10 ms`.
- **What it would have saved on 2026-11-25:**
  - *Standalone:*
    1. Resolves **`#12` (`b4a09d22e8-a2`) mechanically with `0` LLM runs**, saving **`59.7m` pre-conflict gate**, **`2.8m` `-cfix`**, and **`29.8m` re-gate**.
    2. Converts all **`15` cold `trunk-conflict` `-cfix` runs** into warm `resumed-worker` turns. On 2026-11-25, the sole warm `-cfix` (`#12`) finished in **`2.80m` (`$0.69`)** versus a **`10.6m` (`$0.64`)** mean across cold `trunk-conflict` runs (`18.7m` on `#5`, `13.7m` on `#3`, `12.7m` on `#1`), saving **`~115m` of `-cfix` wall time** (`~63%` reduction).
  - *Net of `eab5370855` + `347d54ef07`:* Saves **`32.7m` pre-abort gate + `2.8m` `-cfix` + `29.8m` re-gate** on `#12` mechanically, and cuts `-cfix` agent wall time across the remaining `13` conflicts by **`~80m`** (`115.8m` -> `~35m`), with **zero false holds and zero trunk-activity overhead**.

### 4.3 Option 3: Pairwise `merge-tree` across in-flight candidates

- **Recorded fact that triggers it:**
  - When candidate $C_2$ commits (`drain.candidate`) and prepares to enter `Loop.verify`, `Loop` inspects `l.verifying` (candidates $C_1$ that already emitted `gate.started` and have not yet finished `land.landing` or failed `gate.verdict`).
  - Compute synthetic post-$C_1$ trunk tree $T_1 = \text{merge-tree}(\text{base}_1, \text{main}, \text{head}_1)$, then check $\text{merge-tree}(\text{base}_2, T_1, \text{head}_2)$ (approximated in one Git call via `git merge-tree --write-tree <merge_base> <head_1> <head_2>` when both share `<main>`). If non-zero, $C_2$ waits in `ReasonInFlightConflict` (`DeferredBy: C_1.ItemID`) until $C_1$ either lands (triggering Option 2 rebase of $C_2$ before $C_2$'s gate even starts!) or fails its gate (releasing $C_2$ immediately to gate).
  - *Rejected variant:* Running pairwise `merge-tree` against uncommitted *building* worktrees is rejected ([§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling)).
- **Message or event that carries it (`existing` events only):**
  - **Zero new event kinds:** in-memory hold reason `ReasonInFlightConflict` surfaced by `tillr-drain why` (and optional `step = "in-flight-conflict"` on existing `drain.refusal` if logged).
- **Cost per trunk move:**
  - $O(0)$ per unrelated trunk move; $O(|l.\text{verifying}|)$ (`1`–`5` `git merge-tree` calls, `< 25 ms` total) once at gate entry, plus `1` re-check when a held candidate's blocker finishes.
  - **Hidden latency cost:** Whenever $C_1$ fails its gate (`~20–30%` of red gates during active development), holding $C_2$ added up to `35m` of idle wait latency for a conflict that never materialized (`Schedule B` penalty in [`gate-batching.md` §2](../research/gate-batching.md#2-why-batching-was-rejected)).
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Holds later colliding gates in `#2, #3, #4, #8, #9/#11, #12, #13, #14, #18, #19, #20, #21, #22` (including preventing fast newcomers `39fbff3ebe-a1` [`3.0m` gate] and `5fcba81a2a-a10` [`7s` docs gate] from leapfrogging `#20` and `#22`'s `38.4m` Go gates!), saving **`~390m` of pre-conflict gate** (does **not** prevent `-cfix` repairs, because $C_2$ already finished building before gate entry).
  - *Net of `eab5370855` + `347d54ef07`:* Saves up to **`~179m` of pre-abort gate CPU** across the `9` gate-window conflicts (`#4, #11, #13, #14, #18–#22`), **and** prevents leapfrogs `#20` and `#22` (`0` `-cfix` saved unless preventing a leapfrog flips who repairs from a slow Go item to a fast docs item!).
  - *Net of Option 4 (`livePaths`) as well:* Because Option 4 already prevents `#4, #11, #13, #14, #18, #19, #22` before lane dispatch, Option 3's residual incremental gain shrinks to **`~20.2m` of pre-abort gate** (`#20` [`18.6m`] + `#21` [`1.6m`], where undeclared test/doc edits bypassed `allowed_paths`). Hence [`OQ-CAR2`](#OQ-CAR2) leans toward omitting Option 3 initially (`A`) or enabling it strictly at gate entry (`B`).

### 4.4 Option 4: Pre-lane hot-file serialization and splitting hot files

- **Recorded fact that triggers it:**
  1. *Queue half (`livePaths` in `PlanPass`, [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) `D-SPS1`–`D-SPS7`, **built on `HEAD` in `36b0afd6`..`55da75f7`**):* Existing `items.allowed_paths`, `write_paths`, `write_scope`, static doc paths, active `runs`, committed candidate diff paths (`base_sha..head_sha`), and unresolved `conflict_paths` from `land.landing` (`squash-conflict`) in [`tools/tillr-drain/internal/pathclaims/`](../../tools/tillr-drain/internal/pathclaims/). An item retains its `livePaths` claim continuously across build, gate, **and `-cfix` repair** until `landed` or `parked`/`blocked`.
  2. *Layout half (splitting hot files, [`OQ-CAR1`](#OQ-CAR1)):*
     - **[`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (`9` of `22` conflicts on parent file, `10` with `tillr-run.md`):** Per-utility detail files (`docs/design/tillr-utility-contracts/<utility>.md`) *already exist*, yet every utility build edited the parent file's shared Decision Ledger and reach-in/slice tables. Moving per-utility `D-UC*` ledger rows and slice tables into `docs/design/tillr-utility-contracts/<utility>.md` leaves the parent file untouched by individual utility builds.
     - **Gate check declarations (`5` of `22` conflicts):** `tools/gate/checks/<id>.json` is **already** one file per check; the `5` conflicts hit `tools/gate/go-test-edges.json` (`3` conflicts) and identical check files edited concurrently (`go-affected.json`, `change-checks-test.json`). Exact-file `livePaths` serializes edits to `go-test-edges.json` or a shared `<id>.json` without false holds on other checks ([`OQ-CAR1`](#OQ-CAR1) asks whether also to split `go-test-edges.json` per module).
     - **`tools/tillr/watch/*.go` (`8` of `22` conflicts):** `pattern.go`, `rules.go`, and `lint_rules.go` are cohesive Go package files (`6` conflicts each); `livePaths` serializes overlapping `watch` items cleanly at the front of the queue (`ReasonPathHeld`).
- **Message or event that carries it (`existing` events only):**
  - **Zero new SQLite event kinds:** `livePaths` is recomputed in memory on each `PlanPass` (`D-SPS7`) and reported via `ReasonPathHeld` (`DeferredBy`, contended paths) in `tillr-drain why` and `tillr view waiting`.
- **Cost per trunk move:**
  - $O(|\text{paths released by landed item}|)$ map deletions (`< 1 ms`), `0` subprocesses, `0` LLM turns. Splitting [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) has **$O(0)$ runtime cost forever**.
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Prevents **`18` of `22` conflicts** before worker dispatch (all except undeclared incidental edits like `#20` `variables_test.go` and stale-base `#7`/`#15`/`#17` if their prior holder had already landed before `95d7043eb6` stalled), saving **`~530m` pre-conflict gate**, **`~150m` `-cfix`**, and **`~340m` post-repair re-gate**.
  - *Net of `eab5370855` + `347d54ef07`:* Prevents **`11` to `12` of the `14` remaining conflicts** (`#1, #3, #4, #5, #6, #11, #12, #13, #14, #18, #19, #22` — including stopping `5fcba81a2a-a10` from even starting while `#19` and `#22` held [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), or eliminating `#3, #6, #12, #13, #18, #19, #22`'s [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) collisions outright via the file split!), saving **`~191m` of the `211.6m` pre-abort gate**, **`~98m` of `-cfix`**, and **`~185m` of post-repair re-gate**.

### 4.5 Option 5: Post-repair check and Go package verdict reuse

- **Recorded fact that triggers it:**
  - Fast checks in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) already cache passing results by `treeFingerprint(declaration.Reads)` across candidate runs (`< 15s` total).
  - Heavy Go package tests in [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) (`"remember": false` in [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json)) **already implement cryptographic per-package input digesting** (`ComputePackageVerdictDigest` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go), hashing Go source files, `go.mod`/`go.sum`, transitive internal dependencies, `builds` binary edges, `env` edges, `reads` file edges, and active disabled-test selectors at `head_sha`), same-item prior-run resolution (`LoadPriorCfixVerdicts`, `GoPackageVerdictsFile = "gate.go-packages.json"`), and **`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT`**, verified by [`verdicts_test.go`](../../tools/tillr-gate/goaffected/verdicts_test.go) — **but neither [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) nor [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) wires `<run-dir>/gate.go-packages.json` into `TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT` today**!
- **Message or event that carries it (`existing` env / artifact contract, zero new SQLite events):**
  - Wire [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) so every live gate step sets `TILLR_GO_VERDICTS_OUT` to `<run-dir>/gate.go-packages.json`, and when `<run-dir>/gate.go-packages.json` already exists (from a mechanical rebase or mid-gate abort on the same `run_id`) or `IsCfixRunID(run_id)` finds prior same-item verdicts via `LoadPriorCfixVerdicts(runDir)`, merges them into a per-invocation `verdicts-in` file passed via `TILLR_GO_VERDICTS_IN`. Keeping reuse strictly same-item avoids cross-item soundness exposure on packages outside `go-test-edges.json`, leaving cross-item machine-wide test result caching to [`gate-test-caching.md`](./gate-test-caching.md) ([`OQ-GC1`](./gate-test-caching.md#OQ-GC1)–[`OQ-GC5`](./gate-test-caching.md#OQ-GC5)).
  - **Crucial mid-gate abort enhancement (pairing with `2c1adc45`):** Update `RunSelectedTests` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) to flush passing `(pkg, digest)` entries atomically into `opts.VerdictsOut` incrementally as each package completes rather than only after all selected packages finish. When `checkActiveGatesOnTrunkMove` (`2c1adc45`) aborts a gate 25 minutes in because `main` moved on a Markdown file, every Go package that already passed in those 25 minutes is banked in `<run-dir>/gate.go-packages.json` and skipped on the post-repair gate!
- **Cost per trunk move:**
  - **`0` (`$O(0)$ per trunk move).** Digesting runs once per `tillr-gate go-affected` invocation (`~120 ms` across packages) against the rebased candidate's own Git tree (`head_sha`). If `trunk_before..new_tip` and `-cfix` touched only Markdown or unrelated Go packages, `ComputePackageVerdictDigest` produces the exact same SHA-256 for every unaffected package (`100%` sound under [`landing-principles.md`](./landing-principles.md) [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)).
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Across the `413.3m` of post-repair re-gates:
    - On docs/non-Go or disjoint-Go conflicts (`#8` [`65.4m`], `#18` [`38.2m`], plus post-13:30 re-gates on `#19`, `#21`, `#22`), **100% of Go package digests match**, collapsing `38–65m` Go re-gates to **`< 15s`** (`> 103m` saved on `#8` + `#18` alone).
    - On multi-package candidates where the conflict hit only one package (e.g., `#12` [`29.8m`], `#1` [`33.9m`], `#16` [`25.0m`]), unaffected reverse-dependency packages hit cache, saving another **`~65–90m`** — **`~170–195m` of post-repair gate time saved standalone**.
  - *Net of `eab5370855` + `347d54ef07`:* Saves **`~115–140m` of the `214.6m` post-repair re-gate time** (plus banking partial progress from `347d54ef07`'s `211.6m` aborted gates via incremental verdict flushing!).

### 4.6 Option 6: Keep front-of-gate-order after repair for a candidate whose gate passed before conflicting

- **Recorded fact that triggers it:**
  - Existing `gate.verdict` (`passed == true`) followed immediately by `land.landing` (`result == "squash-conflict"`), setting `Candidate.PriorGatePassed = true` onto the staged `-cfix` continuation.
- **Message or event that carries it (`existing` in-memory planner state, zero new SQLite events):**
  - Because commit `606b43306d` ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)) removed `test_slots.go` so **every ready gate starts immediately with no gate queue**, there is no global gate-order queue to stand at the front of, and adding one is forbidden by [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4).
  - Instead, the two lawful halves that prevent a repaired candidate from losing a second race (`#5`, `#14`, `eab5370855-a2-n3-cfix`) are:
    1. **Continuous `livePaths` hold across `-cfix` and re-gate (`Option 4`):** New items touching the conflicted candidate's files remain held in `ReasonPathHeld` until the repaired candidate lands or fails/parks.
    2. **Priority `-cfix` lane dispatch (`Option 2`) + cgroup `repair` / `gate` CPU share ([`OQ-GTC3`](./gate-test-capacity.md#OQ-GTC3)):** Ready `-cfix` continuations with `PriorGatePassed == true` claim the next free lane ahead of fresh unstarted items, and `Option 5` shrinks their re-gate from ~35 minutes to seconds when Go digests match.
- **Cost per trunk move:**
  - **`0` (`$O(0)$`)** under continuous per-path hold + `-cfix` dispatch priority; **unbounded cross-item throughput stall** (rejected) if implemented as a global gate lock.
- **What it would have saved on 2026-11-25:**
  - *Standalone (without Option 4 or Option 5):* **`0m` pre-conflict gate**, **`0m` first-round `-cfix`**, and at most **`1` of `3` repeat conflicts (`#14`, `50.2m`)** only if paired with per-path gate serialization between already-active `-cfix` siblings (`#9-cfix` vs `#11-cfix`). Ranked **#6 (last)** as a standalone mechanism; folded into `CAR-B1` and `CAR-B3`.

---

## 5. Ranking and Recommended Package

### 5.1 Side-by-side comparison and rank (`D-CAR1`)

| Rank | Option | Trigger (recorded fact) | Carrier (`existing` vs. `new`) | Cost per trunk move | Standalone 2026-11-25 saving | Net saving on top of `eab5370855` + `347d54ef07` | Recommendation |
| ---: | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **1** | **Option 2** — Mechanical repair first + warm-session `-cfix` | `drain.candidate` (`base_sha != trunk`, `head^`), `land.landing` (`squash-conflict`), `merge-tree` exit code | **Existing** `candidate.prepared` & `run.allocate` (`SessionTurn = true`); `0` new events | **$O(0)$** (`< 10 ms` only on candidate gate/conflict) | `#12` eliminated (`59.7m` gate + `29.8m` re-gate); **`~115m` `-cfix` wall time** saved (`15` warm resumes) | `#12` (`32.7m` gate + `29.8m` re-gate) + **`~80m` `-cfix` wall time** (`115.8m -> ~35m`) | **Take now (`s1`, `s2`)** — no owner question blocking |
| **2** | **Option 5** — Post-repair check & Go package verdict reuse | `gate.verdict` + `ComputePackageVerdictDigest` in `tillr-gate go-affected` | **Existing** `TILLR_GO_VERDICTS_IN`/`OUT` + `<run-dir>/gate.go-packages.json`; `0` new events | **$O(0)$** (`~120 ms` digesting per gate) | **`~170–195m` post-repair gate** (`38–65m` docs-conflict re-gates -> `< 15s`) | **`~115–140m` post-repair gate** + banks completed packages on `2c1adc45` mid-gate aborts | **Take now (`s3`)** — no owner question blocking |
| **3** | **Option 4** — Pre-lane hot-file serialization + hot-doc split | `items.allowed_paths`, `write_paths`, `runs`, `drain.candidate`, `conflict_paths` | **Existing** events + in-memory `livePaths` (`ReasonPathHeld`, **built**); doc split ([`OQ-CAR1`](#OQ-CAR1)) | **$O(\|\text{released paths}\|)$** (`< 1 ms`); `$O(0)$` for file split | Prevents up to **`18/22` conflicts** (`~530m` gate, `~150m` `-cfix`, `~340m` re-gate) | Prevents **`11–12/14` remaining conflicts** (`~191m` pre-abort gate, `~98m` `-cfix`, `~185m` re-gate) | **`livePaths` built (`36b0afd6`..`55da75f7`); split doc per [`OQ-CAR1`](#OQ-CAR1) (`s4`)** |
| **4** | **Option 1** (after `35c954f928`) — Filtered turn-gap overlap notices | `land.landing` (`trunk_before..after` $\cap$ lane edits) | **Existing** SQLite events + **new** `<lane>/trunk-overlap.json` on `35c954f928` hooks | **`< 15 ms`** Git check in drain; **`0` LLM turns** on disjoint moves | Catches **`4` build-window conflicts** (`65.8m` gate, `~37m` `-cfix`, `58.6m` re-gate) | Catches **`5` build-window conflicts** (`~35m` `-cfix`, `~88m` re-gate before Opt 4/5) | **Order after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) Slices 1–2 per [`OQ-CAR3`](#OQ-CAR3) (`s5`)** |
| **5** | **Option 3** — Gate-entry pairwise `merge-tree` | `drain.candidate` entering `verify` vs. `l.verifying` (`gate.started`) | **Existing** events + `ReasonInFlightConflict`; `0` new events | **$O(\|l.\text{verifying}\|)$** (`< 25 ms` at gate entry); adds wait latency on false alarms | Saves **`~390m` pre-conflict gate**; stops `#20`/`#22` leapfrogs (`0` `-cfix` saved) | **`~179m` pre-abort gate** before Opt 4, shrinking to **`~20.2m`** (`#20, #21`) after Opt 4 | **Omit (`A`) or restrict to gate-entry leapfrog hold (`B`/`C`) per [`OQ-CAR2`](#OQ-CAR2) (`s6`)** |
| **6** | **Option 6** — Front-of-gate-order after repair | `gate.verdict` (`passed`) + `land.landing` (`squash-conflict`) | Folded into `livePaths` retention (`D-CAR5`, built) + conflict-return priority (`s2`) | **$O(0)$** (per-path); **forbidden** as global gate lock ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)) | `0m` pre-conflict gate; at most `1` repeat conflict (`#14`, `50.2m`) | Absorbed by continuous `livePaths` hold + `s1`–`s3` | **Reject global gate lock; fold per-path hold & priority into `D-CAR5` / `s2`** |

### 5.2 Combined effect of the recommended package (`CAR-B1` through `CAR-B5`)

Layered onto `eab5370855` + `347d54ef07` across the 2026-11-25 workload:

1. **Prevention (`eab5370855` + `CAR-B3` + `CAR-B4`):** Eliminates `8` stale-base conflicts (`eab5370855`) and prevents `11`–`12` of the remaining `14` conflicts before a second worker ever allocates a lane (`CAR-B3` `livePaths` + `CAR-B4` [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) split), leaving only **`2`–`3` undeclared incidental-path collisions** (`#20`, `#21`) out of `22`.
2. **Early detection (`347d54ef07` + `CAR-B5`):** Any undeclared collision during build gets a warm turn-gap notice (`CAR-B5`), and any collision during gate aborts immediately (`347d54ef07`) while flushing already-passed Go package digests (`CAR-B2`).
3. **Near-free repair (`CAR-B1` + `CAR-B2`):** Clean rebases (`#12`) finish in `< 10 ms` with `0` LLM turns; real textual conflicts resume the worker's warm session in **`~3m`** instead of `11m` cold (`CAR-B1`); and post-repair re-gates reuse unchanged Go package digests (`CAR-B2`), finishing in **`< 15s`** on docs/config repairs (`#21`) and testing only the single touched package on Go repairs (`#20`). Total conflict tax across the 8-hour window drops from **`1,225.4` gate+agent minutes (`22` conflicts) to `< 35` minutes (`2`–`3` minor repairs)**.

---

## 6. Open Questions

1. 💬 **OQ-CAR1: Should we split the shared utility contracts document and test-edge map, or serialize concurrent edits in the queue?**

   On November 25, the shared utility contracts document appeared in 9 of 22 landing conflicts because every utility task edited the same parent ledger and slice tables, even though separate per-utility contract files already exist. Meanwhile, individual gate checks already live in their own files, while the Go test-edge map appeared in 3 conflicts. Holding overlapping tasks in the queue prevents conflicts on any shared file, but keeping the utility contracts document as one file forces independent Go utilities to wait on each other.

   - **A — Split the utility contracts document and serialize the remaining shared files.** Move each utility's ledger rows, cross-tool boundaries, and build-slice tables into its own per-utility contract file, keeping only cross-utility rules and links in the parent document, while holding concurrent edits to the Go test-edge map and other shared files in the queue.
   - **B — Serialize all shared files in the queue without splitting documents.** Keep both the utility contracts document and the Go test-edge map as single files, holding a second overlapping task in the queue until the first one lands.
   - **C — Split both the utility contracts document and the Go test-edge map.** Move per-utility contract tables into their own files as in A, and also split the Go test-edge map into per-module files so changes to different Go modules never wait on each other in the queue.

   <!-- vantage: question id=OQ-CAR1 leaning="A (Split the utility contracts document and serialize the remaining shared files) — per-utility contract files already exist, so moving their tables out eliminates nearly half of the observed conflicts without changing how the test runner loads edge files." -->

   _Leaning:_ A (Split the utility contracts document and serialize the remaining shared files) — per-utility contract files already exist, so moving their tables out eliminates nearly half of the observed conflicts without changing how the test runner loads edge files.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-CAR2: Should the queue hold a newly finished change at gate entry when it conflicts with a gate already running?**

   When a fast task edits an undeclared file that a slow Go task is already testing in the gate, pre-lane path holds miss the overlap and the fast change can land first and abort the slow gate. Checking for merge conflicts at gate entry against already-running gates catches that overlap and holds the newcomer until the active gate finishes. However, if the active gate fails on its own bug, the newcomer waited for nothing.

   - **A — Omit the gate-entry conflict check for now.** Start every ready gate immediately, and handle the rare undeclared overlap through early gate-abort detection, warm-session conflict repair, and per-package test reuse.
   - **B — Hold any newcomer that conflicts with an active gate.** Check for merge conflicts at gate entry against candidates currently in the gate, and hold overlapping newcomers until the active gate either lands or fails.
   - **C — Hold newcomers only when an active gate has already invested heavy test time.** Enable the gate-entry conflict check only when the running gate has been testing for several minutes and the newcomer's predicted gate is fast.

   <!-- vantage: question id=OQ-CAR2 leaning="A (Omit the gate-entry conflict check for now) — once pre-lane path holds, warm repair, and per-package test reuse are active, only two rare undeclared overlaps remain in the baseline record, which is too small to justify holding ready gates behind ahead gates that might fail." -->

   _Leaning:_ A (Omit the gate-entry conflict check for now) — once pre-lane path holds, warm repair, and per-package test reuse are active, only two rare undeclared overlaps remain in the baseline record, which is too small to justify holding ready gates behind ahead gates that might fail.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-CAR3: When a trunk landing edits files a running worker already changed, how should the worker rebase?**

   When a sibling task lands changes to a file that an active worker has already edited, the loop can notify that worker between turns so it sees the overlap early. Forcing an immediate rebase mid-task can collide with half-edited uncommitted files, whereas offering an optional rebase lets the worker reconcile while its context is warm or leave disjoint merges to the loop after the turn finishes.

   - **A — Notify the worker between turns with an optional rebase tool, backed by automatic loop rebase.** Surface the overlap notice at the next turn boundary so the worker can rebase with warm context if needed, and let the loop mechanically merge or resume the warm session if the worker finishes on its old base.
   - **B — Require the worker to rebase before landing.** Block the worker's landing call whenever an overlapping trunk update has not been applied yet, forcing the worker to rebase in-turn before submitting its candidate.
   - **C — Leave rebasing to the loop after the worker finishes.** Omit mid-run overlap notices, and let the loop mechanically merge onto the latest trunk after the worker completes its task, resuming the warm session only when edits collide.

   <!-- vantage: question id=OQ-CAR3 leaning="A (Notify the worker between turns with an optional rebase tool, backed by automatic loop rebase) — most same-file edits touch separate sections that the loop merges mechanically with zero agent turns, while an optional tool lets a worker adapt immediately when an upstream change affects its work." -->

   _Leaning:_ A (Notify the worker between turns with an optional rebase tool, backed by automatic loop rebase) — most same-file edits touch separate sections that the loop merges mechanically with zero agent turns, while an optional tool lets a worker adapt immediately when an upstream change affects its work.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 7. Decision Ledger

Every row below (`D-CAR1`–`D-CAR8`) is a **designer decision (`2026-11-25`, reconciled `2026-11-30`) made from operator request `item-request-8972f1b9b7`, not an owner ruling; the owner may overturn any of them**. Standing owner rulings ([`landing-principles.md`](./landing-principles.md), [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4), [`D-GR55`](../reference/gate.md#D-GR55), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)) and sibling designer proposals ([`D-WR1`](./tillr-green-trunk-worker-rebase.md#D-WR1)–[`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8)) remain in their home ledgers. `Built` is checked at `0a0b81373aaf`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAR1"></a>**[D-CAR1](#D-CAR1)** | **Designer decision:** Rank the six options net of `eab5370855` (`43455fc4dd`) and `347d54ef07` (`2c1adc45`) as: **1. Option 2** (mechanical rebase + warm-session `-cfix`), **2. Option 5** (same-item Go package verdict digest reuse + incremental flush), **3. Option 4** (`livePaths` pre-lane serialization + [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) split per [`OQ-CAR1`](#OQ-CAR1)), **4. Option 1** (ordered after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) Slices 1–2 for path-filtered `<lane>/trunk-overlap.json` notices per [`OQ-CAR3`](#OQ-CAR3)), **5. Option 3** (omitted or gate-entry-only per [`OQ-CAR2`](#OQ-CAR2)), and **6. Option 6** (rejected as a global gate lock under [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4); folded into continuous `livePaths` hold across `-cfix` and conflict-return dispatch priority). Rejected alternative: prioritizing mid-run notices or pairwise gate-entry holds ahead of $O(0)$ mechanical repair and verdict reuse. | 2026-11-25, designer | [§4](#4-weighing-the-six-options), [§5](#5-ranking-and-recommended-package) | Partial (`D-CAR5` built) |
| <a id="D-CAR2"></a>**[D-CAR2](#D-CAR2)** | **Designer decision:** Before `gate.started` and on `squash-conflict`, compute `effective_base` (`head_sha^` when `is-ancestor(base_sha, head_sha^)` and `is-ancestor(head_sha^, trunk_tip)`, else `base_sha`) and run `git merge-tree --write-tree --merge-base=<effective_base> <trunk_tip> <reapply_head>`. When exit `0`, create the rebased commit onto `<trunk_tip>` and re-enter `verify` with **zero LLM runs**; when exit `1`, preserve `<lane>/worker-session.json`, materialize conflict markers onto `<trunk_tip>`, and resume `-cfix` with `fix.SessionTurn = true` across both `call-suspends` and `footer` sessions while ranking conflict-returning items ahead of fresh ordinary starts. Rejected alternative: cold-resetting `footer` sessions (`reason = "trunk-conflict"`) or running an LLM `-cfix` turn when `moveLaneOntoTip` rebases cleanly. | 2026-11-25, designer | [§4.2](#42-option-2-mechanical-repair-first-and-warm-session-resume-on-real-conflicts), [§8 (`s1`, `s2`)](#8-standalone-build-items) | Partial (`b0fc3f57`, `8b3db8fb`) |
| <a id="D-CAR3"></a>**[D-CAR3](#D-CAR3)** | **Designer decision:** Wire [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)'s per-package input-digest reuse (`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT`, `<run-dir>/gate.go-packages.json`, and `LoadPriorCfixVerdicts`) through [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), and flush completed `(pkg, digest)` passes incrementally in [`runner.go`](../../tools/tillr-gate/goaffected/runner.go) so mid-gate `2c1adc45` aborts preserve completed package verdicts for the same item's post-repair gate. Rejected alternative: cross-item store-wide verdict reuse before [`gate-test-caching.md`](./gate-test-caching.md) ([`OQ-GC1`](./gate-test-caching.md#OQ-GC1)–[`OQ-GC5`](./gate-test-caching.md#OQ-GC5)) closes undeclared cross-module/child-process read gaps. | 2026-11-30, designer | [§4.5](#45-option-5-post-repair-check-and-go-package-verdict-reuse), [§8 (`s3`)](#8-standalone-build-items) | Partial (`8231d777` digest engine) |
| <a id="D-CAR4"></a>**[D-CAR4](#D-CAR4)** | **Designer decision (ordering `Option 1` after `35c954f928`):** Reuse [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md)'s `tillr-run lane-rebase`, `rebased-base.json` durable receipt, and Pi/Claude turn-gap hooks (`D-WR2`–`D-WR5`), adding `<lane>/trunk-overlap.json` written atomically by `tillr-drain` only when `land.landing`'s changed paths intersect an active writing lane's modified or untracked files (`0` new SQLite event kinds; optional additive `changed_paths` on `land.landing`). Rejected alternative: broadcasting unfiltered trunk-move notices to all running lanes ($O(L)$ LLM turns per landing). | 2026-11-25, designer | [§2.2](#22-ordering-option-1-after-item-request-35c954f928-tillr-green-trunk-worker-rebasemd), [§4.1](#41-option-1-ordered-after-35c954f928-turn-gap-notices-to-a-running-worker), [§8 (`s5`)](#8-standalone-build-items) | — |
| <a id="D-CAR5"></a>**[D-CAR5](#D-CAR5)** | **Designer decision:** Build exact-path pre-lane `livePaths` serialization (`D-SPS1`–`D-SPS7` in [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md)) with continuous path retention across `verify` and `-cfix` repair until `landed` or `parked`/`blocked`, satisfying the per-path non-overtaking goal of `Option 6` without introducing a global gate lock. Rejected alternative: directory- or package-wide path locks. | 2026-11-25, designer | [§4.4](#44-option-4-pre-lane-hot-file-serialization-and-splitting-hot-files), [§4.6](#46-option-6-keep-front-of-gate-order-after-repair-for-a-candidate-whose-gate-passed-before-conflicting) | Built (`36b0afd6`..`55da75f7`) |
| <a id="D-CAR6"></a>**[D-CAR6](#D-CAR6)** | **Designer decision:** Reject pairwise `merge-tree` polling across uncommitted building worktrees (violates the trunk-activity scaling rule and holds finished candidates behind uncommitted workers); leave gate-entry-only pairwise hold to [`OQ-CAR2`](#OQ-CAR2). | 2026-11-25, designer | [§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4.3](#43-option-3-pairwise-merge-tree-across-in-flight-candidates) | — |
| <a id="D-CAR7"></a>**[D-CAR7](#D-CAR7)** | **Designer decision:** Reject any global front-of-gate-order lock for repaired candidates (`Option 6` literal form) as incompatible with [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) (`606b43306d`). | 2026-11-25, designer | [§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4.6](#46-option-6-keep-front-of-gate-order-after-repair-for-a-candidate-whose-gate-passed-before-conflicting) | — |
| <a id="D-CAR8"></a>**[D-CAR8](#D-CAR8)** | **Designer decision:** Stage the remaining work in [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) as single-responsibility tasks `s1`–`s6` (`s1`–`s3` unblocked; `s4`–`s6` gated on [`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3), with `CAR-B3` retired as built) obeying [`landing-principles.md`](./landing-principles.md) [§15](./landing-principles.md#15-land-the-smallest-functional-change). Rejected alternative: holding unblocked rebase and verdict-reuse tasks behind [`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3). | 2026-11-30, designer | [§8](#8-standalone-build-items), [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) | — |

---

## 8. Standalone Build Items

Executable task definitions live in the stamped companion plan [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) so `tillr item sync` queues unblocked slices now and holds question-dependent slices per step ([`tillr-per-step-question-holds.md`](./tillr-per-step-question-holds.md)). Former `CAR-B3` (`livePaths` shared-path queue serialization) is already built on `HEAD` (`36b0afd6`..`55da75f7`) and is omitted from the companion plan.

| Plan task | Former sketch ID | Summary & scope | Waits on |
| :--- | :--- | :--- | :--- |
| **`s1`** | `CAR-B1` (part 1) | Mechanical pre-gate and post-conflict rebase onto the configured trunk tip with `effective_base` (`head_sha^`) detection and zero LLM runs when `merge-tree` / `moveLaneOntoTip` is clean (`tools/tillr-drain`). | None |
| **`s2`** | `CAR-B1` (part 2) | Warm-session `-cfix` resume (`SessionTurn = true`) on `footer` worker sessions when `merge-tree` reports real non-mirror conflicts, plus dispatch priority for conflict-returning items (`tools/tillr-drain`, after `s1`). | None |
| **`s3`** | `CAR-B2` | Wire same-item `<run-dir>/gate.go-packages.json` (`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT` and `LoadPriorCfixVerdicts`) through `tillr-loop` and `tillr-gate change-gate`, with incremental per-package flushing in `goaffected/runner.go` (`tools/tillr-loop`, `tools/tillr-gate`). | None |
| _(built)_ | `CAR-B3` | Pre-lane `livePaths` serialization with continuous hold across gate and `-cfix` repair ([`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) `s1`–`s6`, `36b0afd6`..`55da75f7`). | Built |
| **`s4`** | `CAR-B4` | Split per-utility `D-UC*` ledger rows, reach-ins, and slice tables out of [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) into `docs/design/tillr-utility-contracts/<utility>.md` (and `go-test-edges.json` fragments if `C`). | [`OQ-CAR1`](#OQ-CAR1) |
| **`s5`** | `CAR-B5` | Path-filtered `<lane>/trunk-overlap.json` turn-gap delivery on top of [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) `tillr-run lane-rebase` and Pi/Claude turn-gap hooks (`tools/tillr-drain`, `tools/tillr-land`, `tools/tillr-run`, after `s1`). | [`OQ-CAR3`](#OQ-CAR3), [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1), [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) |
| **`s6`** | `CAR-B6` | Conditional gate-entry pairwise `merge-tree` hold against active candidates in `Loop.verify` (`ReasonInFlightConflict`, `tools/tillr-drain`, after `s1`; cancelled if [`OQ-CAR2`](#OQ-CAR2) rules `A`). | [`OQ-CAR2`](#OQ-CAR2) |
