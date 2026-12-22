---
title: "Head off landing conflicts as early as possible, and repair each at the lowest cost"
author: "Agent"
date: 2026-11-25
updated: 2026-12-22
status: accepted
stage: CURRENT
stage-since: 2026-12-22
verified: 2026-12-22
verified_commit: 3537bed9b836829a43a22f16795490721fc858ee
tags:
  - tillr
  - drain
  - gate
  - land
  - conflict
  - repair
  - design
summary: "The 2026-11-25 audit recorded 22 squash-conflict landings and 1,225.4 lane-and-gate minutes of conflict cost. The current mechanism starts lanes at tip, cancels doomed gates, mechanically rebases clean overlaps, resumes real conflicts with warm sessions, reuses same-item Go verdicts, reduces the hot utility-contract document's shared surface, and delivers path-filtered trunk-overlap.json rebase notices at turn gaps. Tasks s1-s5 are built on main; s6 is cancelled. Pre-dispatch shared-path serialization was removed in f2217ef5, so the current design relies on layout changes, overlap notices, and path-filtered pre-gate repair rather than lane holds."
depends-on:
  - landing-principles.md
  - landing-principles.md#2-re-application-preserves-the-change-not-the-patch
  - landing-principles.md#3-gate-what-will-be-the-tip-once
  - landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work
  - landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act
  - landing-principles.md#15-land-the-smallest-functional-change
  - ../reference/gate-test-capacity.md
  - ../reference/gate-test-capacity.md#OQ-GTC4
  - ../reference/gate-test-caching.md
  - ../reference/tillr-green-trunk-worker-rebase.md
  - ../reference/tillr-shared-path-serialization.md
  - tillr-utility-contracts.md
related:
  - tillr-conflict-avoidance-and-repair-plan.md
  - ../reference/tillr-trunk-conflict-cost.md
  - ../research/gate-batching.md
  - tillr-core-and-git-landing.md
  - tillr-change-scoped-checks.md
vantage:
  status-chip: true
---

# Head off landing conflicts as early as possible, and repair each at the lowest cost

**Status:** Current on 2026-12-22, verified at `3537bed9b836829a43a22f16795490721fc858ee` (2026-11-25 audit recorded at `7a09eeb863d7`). The baseline and all non-cancelled companion tasks are built: lanes start at trunk tip (`43455fc4dd`), doomed gates stop on merge-tree failure (`2c1adc45`), clean conflict repair is mechanical (`5a25a56e`), real conflicts reuse warm sessions (`1b85946c`), same-item Go verdicts are reused (`d41e0ecc`), and the hot utility-contract ledger was split (`339795ff`). The final `s5` producer and adapter work landed in `06859792` and `5e1f9e5e`, with orphaned-target settlement hardening in `8214d549` and a `refs/tillr/green` target ceiling in `6a45c66f`. `s6` remains cancelled under [`OQ-CAR2`](#OQ-CAR2). Pre-dispatch `ReasonPathHeld` serialization was deliberately removed in `f2217ef5`; the retained path machinery powers exact-path candidate inspection, first-write base refresh, path-filtered pre-gate rebase, and overlap notices rather than queue-wide holds. The decisions below are designer decisions from operator request `item-request-8972f1b9b7`; the owner may overturn them.

> **In short.** The landed package attacks cost in layers: tip-based lane staging and immediate doomed-gate cancellation remove stale-base work; mechanical rebase and warm-session conflict turns repair candidates at the lowest cost; same-item package verdict reuse avoids redundant post-repair tests; layout splitting removes a hot shared document surface; and path-filtered `<lane>/trunk-overlap.json` notices let active workers reconcile only when a sibling landing actually touches their files. Pairwise gate holds are omitted and global gate serialization is forbidden. The former pre-dispatch path-hold design is not current: `f2217ef5` removed those holds in favor of parallel dispatch plus exact-path pre-gate rebase and turn-gap notices.

**Why it matters.** On 2026-11-25 (`05:30`–`13:30 EST`), `22` `squash-conflict` landings burned `630.2` last-span gate-minutes (`793.8` all-span gate-minutes), `181.9` `-cfix` agent-minutes (`$11.51`, `27.7M` tokens, with `15` of `21` repair runs throwing away warm sessions), and `413.3` post-repair re-gate minutes - `1,225.4` lane and gate minutes in eight hours ([§1](#1-the-2026-11-25-conflict-record-measured)).

**The shape.** Make every unavoidable conflict near-free first (`Option 2` + `Option 5`), permanently reduce avoidable shared-file churn (`Option 4`'s document split), notify only active lanes whose touched paths intersect a landed change (`Option 1`), and mechanically rebase an ungated candidate before verification only when its paths overlap. Never re-introduce pre-dispatch path serialization or a global gate queue ([§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4](#4-weighing-the-six-options), [§5](#5-ranking-and-recommended-package)).

**Cost.** The mechanism requires no SQLite DDL change and no new event kind. `land.landing` carries an additive `changed_paths` list when the lander can provide it; `tillr-drain` writes a monotonic lane-local `<lane>/trunk-overlap.json` only for a real path intersection, and the existing worker rebase hooks acknowledge it once per target. `s1`–`s5` are built in the companion plan; `s6` is cancelled ([§7](#7-standalone-build-items)).

**Start at** [§1](#1-the-2026-11-25-conflict-record-measured) for the 22-conflict audit, [§4](#4-weighing-the-six-options) for the per-option trigger/carrier/cost/savings analysis, and [§5](#5-ranking-and-recommended-package) for the ranked table.

---

## 1. The 2026-11-25 Conflict Record, Measured

### 1.1 Query scope and accounting method

Querying `.tillr/state.db` (`events`, `runs`) and Git commit trees on `2026-11-25` across `05:30:00`–`13:30:00 EST` (`10:30:00`–`18:30:00 UTC`, `events.seq` `7632..14437`) for `kind = 'land.landing'` with `json_extract(payload, '$.result') = 'squash-conflict'` yields **22 conflict landings**:

- **Pre-conflict gate wall time:** Measuring each conflicted run from its latest preceding `gate.started` to `land.landing` totals **`630.2` gate-minutes**; measuring from the earliest `gate.started` of that `run_id` (capturing restarted gates on `#12`, `#13`, and `#19`) totals **`793.8` gate-minutes** (summarized in `item-request-347d54ef07` as `"about 650 gate-minutes in all"`). Unless noted, per-option gate savings below use the conservative **`630.2`-minute** last-span figure so restarted gate spans are never double-counted.
- **Follow-on `-cfix` repair runs:** Those 22 conflicts staged **`21` `-cfix` runs** (`#6`, `5fcba81a2a-a6`, stepped into a fresh attempt rather than `-cfix`). Inside the audit window, `18` completed (`3` conflicts at `13:29 EST` - `#20`, `#21`, `#22` - ran their repairs immediately after `13:30 EST`), consuming **`181.9` agent-minutes**, **`$11.51`**, and **`27,672,430` tokens**. Only **`1` of `21`** (`#12`, `run-item-request-b4a09d22e8-a2-cfix`, `2.80m`, `$0.69`) resumed its warm worker session (`resumed-worker`); **`15`** discarded warm sessions because `conflictFix` forced `reason = "trunk-conflict"` (`fix.SessionTurn = false`), **`4`** hit `session-missing`, and **`1`** hit `lane-unavailable`.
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

1. **False conflict after manual worker rebase (`#12`, `run-item-request-b4a09d22e8-a2`, `59.7m` gate):** The worker saw `main` ahead of `95d7043eb6` and manually rebased its candidate commit (`c8a00bf2` [unlanded]) onto `f17d0c36` (`HEAD^ == f17d0c36`), while `<lane>/base_sha` and `TILLR_GOAL_BASE` stayed `95d7043eb6`. At `11:26:40 EST`, `tillr-land` ran `git merge-tree --merge-base=95d7043eb6` instead of `f17d0c36`, replaying `20` intermediate `main` commits against themselves and failing on `15` paths - whereas `git merge-tree --write-tree --merge-base=f17d0c36` against the `11:26:40 EST` trunk tip (`19f56bb8`) **exits `0` with zero conflicts**.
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
| 6 | 8536 | 08:03 | `run-item-request-5fcba81a2a-a6` | build -> build | 0.1 | - (next `-a7`) | - | `docs/design/tillr-utility-contracts.md` |
| 7 | 9231 | 09:01 | `run-item-request-5f7f79fac4-a1-n7-...` | pre-start -> **none** | 19.1 | 5.5 (cold) | 34.4 | `tools/tillr/watch/{eval,lint_rules,lint_test,pattern,rules,source}.go` |
| 8 | 9321 | 09:07 | `run-item-request-4435f97b69-a1` | pre-start -> **none** | 11.4 | 12.4 (cold) | 65.4 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `go-affected.json`, `go-test-edges.json`, ... |
| 9 | 10687 | 10:22 | `run-item-request-947bbd0a3b-a2-n1` | pre-start -> **none** | 29.2 | 11.1 (cold) | 34.0 | `tools/tillr/watch/{lint_rules,pattern,rules}.go` |
| 10 | 10724 | 10:24 | `run-item-request-9da553ae27-a1` | pre-start -> **none** | 29.8 | 10.6 (cold) | 29.8 | `tools/tillr/watch/{git,git_eval_test}.go` |
| 11 | 10742 | 10:24 | `run-item-request-56ef86bc43-a2-n1` | pre-start -> gate (vs #9) | 31.5 | 12.4 (cold) | 50.2 (conflict #14) | `tools/tillr/watch/{lint_rules,pattern,rules,tillr_source}.go` |
| 12 | 11887 | 11:26 | `run-item-request-b4a09d22e8-a2` | pre-start -> build* | 59.7 | 2.8 (**warm**) | 29.8 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `watch/*`, `go-affected.json` (*clean on `HEAD^`!) |
| 13 | 11892 | 11:26 | `run-item-request-7913681e82-a1` | pre-start -> gate | 59.7 | 27.6 (missing) | - (next `-a2`) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `watch/*`, `go-test-edges.json` (`38` paths) |
| 14 | 11938 | 11:28 | `run-item-request-56ef86bc43-a2-n1-cfix` | gate -> gate | 50.2 | 12.3 (cold) | 39.7 | `tools/tillr/watch/{lint_rules,pattern,rules}.go` |
| 15 | 12095 | 11:38 | `run-item-request-6321447ce5-a1` | pre-start -> **none** | 10.2 | 3.5 (cold) | 27.8 | `tools/tillr-view/launcher_observatory_test.go` |
| 16 | 12554 | 12:02 | `run-item-request-4d1ca1e121-a3` | pre-start -> **none** | 33.2 | 4.9 (missing) | 25.0 | [`tillr-utility-contracts/tillr-run.md`](./tillr-utility-contracts/tillr-run.md), `tools/tillr-run/main.go` |
| 17 | 12611 | 12:04 | `run-item-request-d570a35de8-a2-n3` | pre-start -> **none** | 21.3 | 7.1 (cold) | 12.0 | `tools/tillr-drain/drain/heavy_loop.go` |
| 18 | 13264 | 12:39 | `run-item-request-8721e56757-a2` | pre-start -> gate | 26.6 | 9.5 (cold) | 38.2 | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), [`gate-test-capacity.md`](../reference/gate-test-capacity.md), [`docs/reference/gate.md`](../reference/gate.md) |
| 19 | 14415 | 13:29 | `run-item-request-26f0d1b1d4-a2-n1` | pre-start -> gate | 37.3 | 5.2 (unavail) | - (post-13:30) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `pack-sync.test.py`, `tools/gate/checks/*` |
| 20 | 14424 | 13:29 | `run-item-request-8fdabc44ba-a4-n3` | pre-start -> gate | 38.4 | - (post-13:30) | - (post-13:30) | `tools/tillr/watch/{lint_rules,pattern,variables_test}.go` |
| 21 | 14434 | 13:29 | `run-item-request-eab5370855-a2-n3` | pre-start -> gate | 38.4 | - (post-13:30) | 4.0 (conflict) | [`docs/reference/gate.md`](../reference/gate.md) |
| 22 | 14437 | 13:29 | `run-item-request-7913681e82-a3` | pre-start -> gate | 38.4 | - (post-13:30) | - (post-13:30) | [`tillr-utility-contracts.md`](./tillr-utility-contracts.md), `tillr-docs.test.py` (ported in `874381de`) |

### 1.4 Authority boundary: standing owner rulings, designer decisions, and open questions

- **Standing owner rulings obeyed without change:**
  - [`landing-principles.md`](./landing-principles.md) ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict)–[§17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)) and its trunk-activity test (*"a mechanism whose cost rises with trunk activity is pointed the wrong way"*).
  - [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4) (`2026-11-24`, implemented in `606b43306d`): gates are **never** batched or held in an arrival-order gate queue (`Schedule A`: start every ready gate immediately).
  - [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger): repository/document layout and workflow policy choices belong to the owner ([`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3)), never guessed as settled rulings.
- **Designer recommendations (`2026-11-25`, not owner rulings; the owner may overturn any of them):** [`D-CAR1`](#D-CAR1)–[`D-CAR8`](#D-CAR8).

---

## 2. Assumed Baseline (`eab5370855`, `347d54ef07`) and Ordering After `35c954f928`

### 2.1 What `eab5370855` and `347d54ef07` already remove - and what they leave behind

1. **`item-request-eab5370855` (`lane_base: "tip"` + unproved-base worker briefing, built in `43455fc4dd` / [`D-GR55`](../reference/gate.md#D-GR55)):**
   - Eliminates **`8` of the `22` conflicts outright** (`#2, #7, #8, #9, #10, #15, #16, #17`, saving `154.3m` pre-conflict gate, `66.1m` `-cfix`, and `228.5m` post-repair re-gate). Note that `#9` (`947bbd0a3b`) and `#11` (`56ef86bc43`) built side-by-side at `09:48`–`09:53 EST` on `tools/tillr/watch/{pattern,rules}.go`: under `lane_base: "tip"`, `#9` lands cleanly at `10:22 EST` while `#11` (`31.5m` gate) becomes an in-flight collision against `#9`.
2. **`item-request-347d54ef07` (skip pre-gate or stop live gate via `git merge-tree --write-tree`, built in `2c1adc45` / [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)):**
   - Standalone (even without `eab5370855`), skips `20` of `22` gates before `gate.started` and aborts `#4` and `#14` mid-gate when their colliding winner lands, saving **`572.6` of `630.2` pre-conflict gate-minutes** (leaving `57.6m` spent prior to abort: `15.5m` in `#4` and `42.1m` in `#14`), while saving **`0` `-cfix` runs** and **`0` post-repair re-gate minutes**.
3. **Combined baseline (`eab5370855` + `347d54ef07`) - the exact residual problem Options 1–6 compete to solve:**
   - **`14` conflicts still happen:** `5` during build (`#1, #3, #5, #6, #12` - skipped at `0m` gate by `347d54ef07`, saving `125.6m` pre-conflict gate) and `9` during/before gate (`#4, #11, #13, #14, #18, #19, #20, #21, #22` - where `347d54ef07` saves `138.8m` after the colliding landing arrives, but **`~211.6m` of gate work already ran before abort**).
   - **`~115.8m` (`$7.60`) of cold-session `-cfix` repair runs** and **`~214.6m` of post-repair Go re-gates** still execute across those `14` episodes (note: `5e728e5a58` / [`D-GR53`](../reference/gate.md#D-GR53) since deferred `tillr-drain/drain` integration tests to after-merge proof, while keeping all 38 other Go test packages - including `tools/tillr/watch`, `tools/gate`, `tools/tillr-gate`, `tools/tillr-run`, `tools/tillr-loop`, and `tools/tillr-view` - inside pre-merge `go-affected`).

### 2.2 Ordering `Option 1` after `item-request-35c954f928` ([`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md))

The request directs this design to *"absorb or order after"* `item-request-35c954f928` (*"tell a running worker when the trunk goes green and let it rebase"*). Because `35c954f928` has now landed its full specification in [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md) (`7a09eeb863`, [`D-WR1`](../reference/tillr-green-trunk-worker-rebase.md#D-WR1)–[`D-WR8`](../reference/tillr-green-trunk-worker-rebase.md#D-WR8) and [`OQ-WR1`](../reference/tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](../reference/tillr-green-trunk-worker-rebase.md#OQ-WR3)), **ordering Option 1 (`CAR-B5`) directly after [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md) Slices 1–2** avoids duplicating the worker-rebase machinery and reuses four pieces unchanged ([`D-CAR4`](#D-CAR4)):

1. **Green and check-repair notices stay governed by [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md) (`<lane>/trunk-green.json`, [`OQ-WR1`](../reference/tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](../reference/tillr-green-trunk-worker-rebase.md#OQ-WR3)):** Workers on an already-green base hear nothing when unrelated commits prove; workers on an unproved or red base receive `<lane>/trunk-green.json` (`green-advanced` or `check-repaired-on-tip`).
2. **Safe mid-run rebase and `<lane>/base_sha` advancement reuse `tillr-run lane-rebase` and `rebased-base.json` ([`D-WR4`](../reference/tillr-green-trunk-worker-rebase.md#D-WR4), [`D-WR5`](../reference/tillr-green-trunk-worker-rebase.md#D-WR5)):** [`tillr-green-trunk-worker-rebase.md` Section 3.1](../reference/tillr-green-trunk-worker-rebase.md#31-why-raw-git-rebase-by-a-worker-is-refused) diagnoses the exact `TILLR_GOAL_BASE` vs. `HEAD` drift that caused false conflict `#12` (`b4a09d22e8-a2`) and solves it via `tillr-run lane-rebase` (`rebase_trunk` tool on `pi` and `claude`) writing an authorized `rebased-base.json` receipt read by [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`claude/landing.go`](../../tools/tillr-run/claude/landing.go), and `settleBase`.
3. **`Option 1` (`CAR-B5`) adds only path-overlap detection (`<lane>/trunk-overlap.json`) on top of that channel ([§4.1](#41-option-1-ordered-after-35c954f928-turn-gap-notices-to-a-running-worker)):** When `land.landing` (`result == "landed"`) modifies paths intersecting an active writing lane's modified or untracked files, `tillr-drain` writes `<lane>/trunk-overlap.json` (`target_sha`, `overlapping_paths`) outside `<lane>/worktree`, authorizing `tillr-run lane-rebase` (`--reconcile` when overlapping hunks conflict per [`D-WR8`](../reference/tillr-green-trunk-worker-rebase.md#D-WR8)) to advance `effective_base_sha` to `target_sha` even when the lane's prior base was already green.
4. **Advisory vs. mandatory rebase on `path-overlap` ([`OQ-CAR3`](#OQ-CAR3)):** Both [`OQ-WR2`](../reference/tillr-green-trunk-worker-rebase.md#OQ-WR2) and [`OQ-CAR3`](#OQ-CAR3) settled on Option A on 2026-12-02 (designer's decisions pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn): `<lane>/trunk-overlap.json` stays advisory with an opt-in `rebase_trunk` tool and automatic mechanical/warm loop rebase fallback (`CAR-B1`) rather than blocking `land`.

---

## 3. Checked Against the Landing Principles and Gate-Batching Ruling

Every option is tested against [`landing-principles.md`](./landing-principles.md) - specifically **the trunk-activity rule** (*"a mechanism whose cost rises with trunk activity is pointed the wrong way"*), [§2 (*Re-application preserves the change, not the patch*)](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§9 (*Fix the machinery; never hand-carry the work*)](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work), [§13 (*A held state names a mover that can still act*)](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [§14 (*Convict a run on what it did, not on what happened while it ran*)](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) - plus owner ruling [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4) (`606b43306d`: no gate batching and no arrival-order gate lock):

| Option | Trunk-activity cost test | [`landing-principles.md`](./landing-principles.md) & [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4) check | Ruling constraint |
| :--- | :--- | :--- | :--- |
| **Option 1** (ordered after `35c954f928`) - Turn-gap notice to running worker | **Fails if broadcast; passes when path-filtered.** Unfiltered notices wake $L$ agents on every landing ($O(L)$ LLM turns per trunk move). Path-filtering (`changed_paths ∩ lane_touched != ∅`) costs `< 5 ms` of local Git plumbing in `tillr-drain` and `0` LLM turns on disjoint landings. | Preserves [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) and touches no gate queue ([`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4)). | Must filter strictly by touched paths (`Option 1`) alongside [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md)'s unproved/red-base filter (`35c954f928`), and read at turn gaps only (`0` mid-tool interrupts). |
| **Option 2** - Mechanical repair first + warm-session `-cfix` | **Passes ($O(0)$ per trunk move).** Runs `git merge-tree` / `commit-tree` once when a candidate prepares to gate or conflicts - independent of how many unrelated commits landed meanwhile. | Enforces [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work); stops convicting clean rebases with paid LLM turns ([§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)). | Must verify the rebased tree (`Option 5` reuses unchanged check digests rather than skipping verification). |
| **Option 3** - Pairwise in-flight `merge-tree` | **Fails on building worktrees; marginal at gate entry.** Polling $B$ dirty worktrees costs $O(B(B+G))$ per edit/landing and holds finished candidates behind uncommitted workers. Gate-entry check against $G$ gating candidates costs $O(G)$ (`< 30 ms`). | Holding behind a gating candidate names an active mover ([§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)), **but** trades guaranteed wait latency when the ahead gate fails to avoid bounded conflict waste ([`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4), [`gate-batching.md` §2](../research/gate-batching.md#2-why-batching-was-rejected)). | Never test uncommitted building worktrees; if enabled ([`OQ-CAR2`](#OQ-CAR2)), test only at gate entry against `l.verifying` and release immediately on ahead gate failure. |
| **Option 4** - Exact-path claims + hot-file split | **Passes when non-serializing.** Splitting a hot document reduces future conflict surface at $O(0)$ runtime cost; exact-path claims are used for candidate inspection and path-filtered pre-gate rebase. Pre-dispatch `ReasonPathHeld` serialization was removed in `f2217ef5`. | Leaves lanes and gates parallel, matching throughput-over-latency and [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4). The retained model is documented in [`tillr-shared-path-serialization.md`](../reference/tillr-shared-path-serialization.md). | Exact file paths only; use layout changes or later overlap repair, not queue holds. |
| **Option 5** - Post-repair check / Go package verdict reuse | **Passes ($O(0)$ per trunk move).** Digest computation runs once per candidate gate over declared package inputs; trunk moves on untouched packages leave digests identical (`100%` hit). | Directly enforces [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once) on the rebased candidate tree while skipping redundant package runs whose exact declared inputs already passed. | Must hash inputs at the **post-rebase candidate tree** (`head_sha^{tree}`), never carrying over a verdict whose package files or reverse-edge dependencies changed. |
| **Option 6** - Front-of-gate-order after repair | **Rejected as a global queue.** Commit `606b43306d` removed `test_slots.go`; every ready gate starts at once. | The retained lawful mitigation is conflict-return dispatch priority plus path-filtered rebase/repair; it creates no cross-item gate lock. | Reject any cross-item gate lock or path hold; preserve independent landing and repair throughput. |

---

## 4. Weighing the Six Options

For each option below, **Standalone 2026-11-25 savings** measures the option alone against the raw `22`-conflict record (`630.2m` pre-conflict gate, `181.9m` `-cfix`, `413.3m` post-repair re-gate), and **Incremental savings net of `eab5370855` + `347d54ef07`** measures what it saves on the `14` remaining conflicts (`211.6m` pre-abort gate, `115.8m` `-cfix`, `214.6m` post-repair re-gate).

### 4.1 Option 1 (ordered after `35c954f928`): Turn-gap notices to a running worker

- **Recorded fact that triggers it:**
  - Existing `land.landing` event (`result == "landed"`, `trunk_before`, `trunk_after`). `tillr-drain` computes `changed_paths = git diff-tree -r --no-commit-id --name-only <trunk_before> <trunk_after>` (canonicalizing `yolo-packs/tillr/` mirrors) and intersects it against each active writing lane's touched paths (`git diff --name-only <effective_base>` union untracked files from `git status --porcelain`). A `path-overlap` notice fires iff the intersection is non-empty. (Green/repair notices on unproved bases are handled by [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md)'s `<lane>/trunk-green.json`, [§2.2](#22-ordering-option-1-after-item-request-35c954f928-tillr-green-trunk-worker-rebasemd).)
- **Message or event that carries it (built in `s5`):**
  - **No new SQLite event kind:** `land.landing` carries additive `changed_paths` when available; the drain falls back to `git diff-tree` for older rows.
  - **Monotonic lane file:** `tillr-drain` atomically writes `<lane>/trunk-overlap.json` outside the worktree with `seq`, `target_sha`, `overlapping_paths`, and `updated_at`. Disjoint lanes receive no write. Targets are capped to `refs/tillr/green` when that ref exists on trunk (`6a45c66f`), and orphaned targets are pruned during settlement (`8214d549`).
  - **Turn-gap delivery:** Pi, Claude, and native read the notice at the next tool/turn gap, acknowledge it once through `trunk-overlap-ack.json`, and offer the same authorized `lane-rebase --reconcile` path used by `trunk-green.json`. `06859792` landed the producer and `5e1f9e5e` landed the worker delivery and rebase support.
- **Cost per trunk move:**
  - `tillr-drain`: `1` `git diff-tree` (`~2 ms`) + `1` `git status`/`diff` per active writing lane (`~3 ms` x `2–4` lanes = `< 15 ms`).
  - Agent LLM cost: **`0` tokens on disjoint landings**; `1` warm turn-gap rebase (`~1–3m`) only when an active worker actually edited the landed file or benefits from a clean `green` advance.
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Catches the **`4` build-window conflicts** (`#1, #3, #5, #6`), avoiding **`65.8m` pre-conflict gate**, **`3` `-cfix` runs (`45.1m` cold -> `~8m` warm in-session, saving `~37m`)**, and **`58.6m` post-repair re-gate** (including preventing repeat conflict `#5`). Cannot help `#4` or `#14` (worker already exited before winner landed) or the `16` pre-start conflicts.
  - *Net of `eab5370855` + `347d54ef07`:* Catches **`5` build-window conflicts** (`#1, #3, #5, #6, #12`), saving **`0m` gate before conflict** (already `0m` under `347d54ef07`), **`4` `-cfix` runs (`~35m` net agent time)**, and **`~88m` post-repair re-gate** (before Option 5). With pre-dispatch path holds removed, these notices are the main early-warning channel for undeclared in-flight overlaps.

### 4.2 Option 2: Mechanical repair first, and warm-session resume on real conflicts

- **Recorded fact that triggers it:**
  1. *Pre-gate / post-conflict mechanical rebase:* Existing candidate commit (`drain.candidate` / `candidate.prepared`: `base_sha`, `head_sha`) when `base_sha` lags the configured trunk tip (`l.trunkBranch()`, `refs/heads/main` by default), or existing `land.landing` (`result == "squash-conflict"`). First compute `effective_base`: if `head_sha^ != base_sha` and `is-ancestor(base_sha, head_sha^)` and `is-ancestor(head_sha^, trunk_tip)` (as in `#12`), set `effective_base = head_sha^`; else `effective_base = base_sha`. Run `git merge-tree --write-tree --merge-base=<effective_base> <trunk_tip> <reapply_head>`.
  2. *Warm-session conflict repair (`SessionTurn = true`):* Triggered only when `git merge-tree --write-tree` exits `1` on non-mirror paths (`b0fc3f57` already repairs generated pack-mirror-only conflicts mechanically in `repairMirrorOnlyConflict`).
- **Message or event that carries it (`existing` events only; built in `5a25a56e` and `1b85946c`):**
  - **Zero new event kinds.**
  - When `merge-tree` exits `0` (`tree_oid`) or `moveLaneOntoTip` rebases cleanly (`5a25a56e`, [`tools/tillr-drain/internal/effectivebase/effectivebase.go`](../../tools/tillr-drain/internal/effectivebase/effectivebase.go)): `Loop` creates a single rebased commit `new_head` onto `<trunk_tip>` preserving author/message from `<reapply_head>`, records `RebasedFromHead` for `judgeCandidate`, updates `<lane>/base_sha` and `<lane>/item_base_sha`, appends **existing** `candidate.prepared`, and proceeds straight to `Loop.verify` with **zero LLM runs** (removing the unconditional `fix` agent dispatch on `moved != ""` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go), bounded per pass like `mirrorRepairCount`).
  - When `merge-tree` exits `1`: `8b3db8fb` answers open `call-suspends` landing calls in-session (`answerAsToolResult`), and `1b85946c` extended warm resume to `footer` worker sessions instead of forcing `reason = "trunk-conflict"` (`fix.SessionTurn = false`, which discarded `15` warm sessions on 2026-11-25): when `conflictWorkerReason` validates a same-lane warm session (`resumed-worker`), `conflictFix` keeps `<lane>/worker-session.json` intact, resets `<lane>/worktree` onto `<trunk_tip>` with conflict evidence, and dispatches **existing** `run.allocate` (`-cfix`) with **`fix.SessionTurn = true`** (falling back to a fresh `SessionTurn = false` run only when no warm session is available or a warm `-cfix` turn repeats the conflict). Returning conflict repairs (`ReasonReturned` with `Cause == RefusalConflict`) also rank ahead of fresh unstarted ordinary items in [`tools/tillr-drain/internal/dispatchorder/`](../../tools/tillr-drain/internal/dispatchorder/).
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
  - **Current disposition:** The queue does not implement this gate-entry hold. [`OQ-CAR2`](#OQ-CAR2) selected Option A, and current overlap handling happens through the `trunk-overlap.json` notice and path-filtered pre-gate rebase instead of serializing candidate entry.

### 4.4 Option 4: Exact-path handling and splitting hot files

- **Recorded fact that triggers it:**
  1. *Exact-path half (historically `livePaths`):* `items.allowed_paths`, `write_paths`, `write_scope`, candidate diffs, and static document paths remain normalized by [`tools/tillr-drain/internal/pathclaims/`](../../tools/tillr-drain/internal/pathclaims/). Commit `f2217ef5` removed pre-dispatch `ReasonPathHeld` checks and their queue serialization. The retained machinery now supports exact-path inspection, read-only prefix release, first-write base refresh, overlap notices, and path-filtered `preRebaseRepairedTrunk`; it does not hold a colliding item before lane allocation.
  2. *Layout half (splitting hot files, [`OQ-CAR1`](#OQ-CAR1), **built in `339795ff`**):*
     - **[`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (`9` of `22` conflicts on parent file, `10` with `tillr-run.md`):** Per-utility detail files (`docs/design/tillr-utility-contracts/<utility>.md`) *already existed*, yet every utility build edited the parent file's shared Decision Ledger and reach-in/slice tables. Commit `339795ff` (`s4`) moved per-utility `D-UC*` ledger rows, reach-ins, and slice tables into `docs/design/tillr-utility-contracts/<utility>.md` so individual utility builds leave the parent file untouched.
     - **Gate check declarations (`5` of `22` conflicts):** The check files are already split per check, while `go-test-edges.json` remains a shared file. Under [`OQ-CAR1`](#OQ-CAR1), current exact-path handling catches real overlap at candidate preparation/turn gaps; it does not serialize those edits before dispatch.
     - **`tools/tillr/watch/*.go` (`8` of `22` conflicts):** These cohesive files remain parallel-editable. A landed overlap is delivered to active writers and an ungated candidate with a path overlap is mechanically rebased before its gate.
- **Message or event that carries it:** No new SQLite event kind. The layout split is durable repository structure; overlap detection uses `land.landing`, current worktree paths, and existing lane-local notice files.
- **Cost per trunk move:** Disjoint work costs no worker turn. The document split costs no runtime work; overlap scanning is paid only for active writing lanes, with the `changed_paths` payload avoiding redundant `git diff-tree` work.
- **Savings interpretation:** The original `18/22` prevention estimate assumed active pre-dispatch holds and is now a **counterfactual**, not a current guarantee. The shipped layout split eliminates the utility-contract parent-file class of collision; the remaining exact-path cases are caught by `s5` notices or pre-gate rebase and repaired under Options 1 and 2.

### 4.5 Option 5: Post-repair check and Go package verdict reuse

- **Recorded fact that triggers it:**
  - Fast checks in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) already cache passing results by `treeFingerprint(declaration.Reads)` across candidate runs (`< 15s` total).
  - Heavy Go package tests in [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) (`"remember": false` in [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json)) implement cryptographic per-package input digesting (`ComputePackageVerdictDigest` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go), hashing Go source files, `go.mod`/`go.sum`, transitive internal dependencies, `builds` binary edges, `env` edges, `reads` file edges, and active disabled-test selectors at `head_sha`, hardened to digest v2 in `ae8a995e`), same-item prior-run resolution (`LoadPriorCfixVerdicts` / `LoadPriorRunVerdicts`, `GoPackageVerdictsFile = "gate.go-packages.json"`), and **`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT`**, verified by [`verdicts_test.go`](../../tools/tillr-gate/goaffected/verdicts_test.go) - now wired through [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) in `d41e0ecc` (`s3`).
- **Message or event that carries it (`existing` env / artifact contract, zero new SQLite events; built in `d41e0ecc`):**
  - [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) set `TILLR_GO_VERDICTS_OUT` to `<run-dir>/gate.go-packages.json` on every live gate step, and when `<run-dir>/gate.go-packages.json` already exists (from a mechanical rebase or mid-gate abort on the same `run_id`) or `IsCfixRunID(run_id)` finds prior same-item verdicts via `LoadPriorCfixVerdicts(runDir)`, materialize `<run-dir>/gate.go-packages.in.json` passed via `TILLR_GO_VERDICTS_IN`. Keeping reuse strictly same-item avoids cross-item soundness exposure on packages outside `go-test-edges.json`, leaving cross-item machine-wide test result caching to [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1)–[`OQ-GC5`](../reference/gate-test-caching.md#OQ-GC5)).
  - **Mid-gate abort enhancement (pairing with `2c1adc45`, built in `d41e0ecc`):** `RunSelectedTests` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) flushes passing `(pkg, digest)` entries atomically into `opts.VerdictsOut` incrementally as each package completes rather than only after all selected packages finish. When `checkActiveGatesOnTrunkMove` (`2c1adc45`) aborts a gate 25 minutes in because `main` moved on a Markdown file, every Go package that already passed in those 25 minutes is banked in `<run-dir>/gate.go-packages.json` and skipped on the post-repair gate.
- **Cost per trunk move:**
  - **`0` (`$O(0)$ per trunk move).** Digesting runs once per `tillr-gate go-affected` invocation (`~120 ms` across packages) against the rebased candidate's own Git tree (`head_sha`). If `trunk_before..new_tip` and `-cfix` touched only Markdown or unrelated Go packages, `ComputePackageVerdictDigest` produces the exact same SHA-256 for every unaffected package (`100%` sound under [`landing-principles.md`](./landing-principles.md) [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)).
- **What it would have saved on 2026-11-25:**
  - *Standalone:* Across the `413.3m` of post-repair re-gates:
    - On docs/non-Go or disjoint-Go conflicts (`#8` [`65.4m`], `#18` [`38.2m`], plus post-13:30 re-gates on `#19`, `#21`, `#22`), **100% of Go package digests match**, collapsing `38–65m` Go re-gates to **`< 15s`** (`> 103m` saved on `#8` + `#18` alone).
    - On multi-package candidates where the conflict hit only one package (e.g., `#12` [`29.8m`], `#1` [`33.9m`], `#16` [`25.0m`]), unaffected reverse-dependency packages hit cache, saving another **`~65–90m`** - **`~170–195m` of post-repair gate time saved standalone**.
  - *Net of `eab5370855` + `347d54ef07`:* Saves **`~115–140m` of the `214.6m` post-repair re-gate time** (plus banking partial progress from `347d54ef07`'s `211.6m` aborted gates via incremental verdict flushing!).

### 4.6 Option 6: Keep front-of-gate-order after repair for a candidate whose gate passed before conflicting

- **Recorded fact that triggers it:**
  - Existing `gate.verdict` (`passed == true`) followed immediately by `land.landing` (`result == "squash-conflict"`), setting `Candidate.PriorGatePassed = true` onto the staged `-cfix` continuation.
- **Message or event that carries it (`existing` in-memory planner state, zero new SQLite events):**
  - Because commit `606b43306d` ([`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4)) removed `test_slots.go` so **every ready gate starts immediately with no gate queue**, there is no global gate-order queue to stand at the front of, and adding one is forbidden by [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4).
  - The current lawful mitigation is **priority `-cfix` lane dispatch (`Option 2`) plus fast repair**: a returning conflict continuation ranks ahead of a fresh ordinary start, while independent lanes and ready gates remain parallel. Exact-path overlap notices and pre-gate rebase address the collision itself rather than reserving a global queue position.
- **Cost per trunk move:**
  - **$O(0)$** for unrelated trunk movement. A global gate lock remains rejected because its latency is unbounded by unrelated work.
- **What it would have saved on 2026-11-25:**
  - It has no first-round conflict saving and can only reduce repeat-conflict exposure. Ranked **#6 (last)**; only dispatch priority is retained, with no path-hold or global gate-order queue.

---

## 5. Ranking and Recommended Package

### 5.1 Side-by-side comparison and rank (`D-CAR1`)

| Rank | Option | Trigger (recorded fact) | Carrier (`existing` vs. `new`) | Cost per trunk move | Standalone 2026-11-25 saving | Net saving on top of `eab5370855` + `347d54ef07` | Recommendation |
| ---: | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **1** | **Option 2** - Mechanical repair first + warm-session `-cfix` | `drain.candidate` (`base_sha != trunk`, `head^`), `land.landing` (`squash-conflict`), `merge-tree` exit code | **Existing** `candidate.prepared` & `run.allocate` (`SessionTurn = true`); `0` new events | **$O(0)$** (`< 10 ms` only on candidate gate/conflict) | `#12` eliminated (`59.7m` gate + `29.8m` re-gate); **`~115m` `-cfix` wall time** saved (`15` warm resumes) | `#12` (`32.7m` gate + `29.8m` re-gate) + **`~80m` `-cfix` wall time** (`115.8m -> ~35m`) | **Built (`s1`: `5a25a56e`, `s2`: `1b85946c`)** |
| **2** | **Option 5** - Post-repair check & Go package verdict reuse | `gate.verdict` + `ComputePackageVerdictDigest` in `tillr-gate go-affected` | **Existing** `TILLR_GO_VERDICTS_IN`/`OUT` + `<run-dir>/gate.go-packages.json`; `0` new events | **$O(0)$** (`~120 ms` digesting per gate) | **`~170–195m` post-repair gate** (`38–65m` docs-conflict re-gates -> `< 15s`) | **`~115–140m` post-repair gate** + banks completed packages on `2c1adc45` mid-gate aborts | **Built (`s3`: `d41e0ecc`)** |
| **3** | **Option 4** - Exact-path handling + hot-doc split | Candidate/delivery path claims plus `land.landing` paths | Retained `pathclaims` and pre-gate rebase; document split (`339795ff`); no pre-dispatch hold | **$O(0)$** for the file split; overlap scanning only for active lanes/candidates | Historical `18/22` estimate is counterfactual after `f2217ef5` | Eliminates the shared parent-document collision class and feeds Options 1/2 | **Current (`s4` built; pre-dispatch holds intentionally removed in `f2217ef5`)** |
| **4** | **Option 1** (after `35c954f928`) - Filtered turn-gap overlap notices | `land.landing` (`trunk_before..after` $\cap$ lane edits) | `changed_paths` + monotonic `<lane>/trunk-overlap.json` on existing rebase hooks | **Path-filtered**; `0` worker notices on disjoint moves | Catches **`4` build-window conflicts** (`65.8m` gate, `~37m` `-cfix`, `58.6m` re-gate) | Catches **`5` build-window conflicts** (`~35m` `-cfix`, `~88m` re-gate before Opt 5) | **Built (`s5`: `06859792`, `5e1f9e5e`; hardened in `8214d549`, `6a45c66f`)** |
| **5** | **Option 3** - Gate-entry pairwise `merge-tree` | `drain.candidate` entering `verify` vs. `l.verifying` (`gate.started`) | Would use `ReasonInFlightConflict`; no event kind required | **$O(\|l.\text{verifying}\|)$** plus false-wait latency | Saves **`~390m` pre-conflict gate** only if the hold is accepted | Counterfactual; not current behavior | **Omitted (`s6` cancelled under [`OQ-CAR2`](#OQ-CAR2) Option A)** |
| **6** | **Option 6** - Front-of-gate-order after repair | `gate.verdict` (`passed`) + `land.landing` (`squash-conflict`) | Conflict-return dispatch priority only | **$O(0)$**; global gate lock is forbidden | No first-round saving | No current queue reservation | **Reject gate lock; retain `-cfix` priority from `s2`** |

### 5.2 Combined effect of the recommended package (`CAR-B1` through `CAR-B5`)

Layered onto `eab5370855` + `347d54ef07` across the 2026-11-25 workload:

1. **Prevention (`eab5370855` + `CAR-B4`):** Tip-based staging eliminates the audited stale-base collisions, while splitting [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) permanently removes its shared parent-document collision surface. Pre-dispatch serialization is not part of the current package.
2. **Early detection (`347d54ef07` + `CAR-B5`):** A true overlap during build writes only the affected lane's `trunk-overlap.json`, while a conflict discovered during gate cancels the doomed gate and banks completed Go package verdicts.
3. **Near-free repair (`CAR-B1` + `CAR-B2`):** Clean rebases require zero LLM turns, real textual conflicts resume the warm worker, and unchanged Go package verdicts avoid redundant post-repair work. Exact residual savings depend on current lane overlap, but the package no longer relies on a pre-dispatch hold or a global gate queue.

---

## 6. Decision Ledger

Every row below (`D-CAR1`–`D-CAR8`, plus [`OQ-CAR1`](#OQ-CAR1)–[`OQ-CAR3`](#OQ-CAR3) pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as standard gate/rebase engineering) is a **designer decision made from operator request `item-request-8972f1b9b7`, not an owner ruling; the owner may overturn any of them**. Standing owner rulings ([`landing-principles.md`](./landing-principles.md), [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4), [`D-GR55`](../reference/gate.md#D-GR55), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)) and sibling designer proposals ([`D-WR1`](../reference/tillr-green-trunk-worker-rebase.md#D-WR1)–[`D-WR8`](../reference/tillr-green-trunk-worker-rebase.md#D-WR8)) remain in their home ledgers. `Built` is checked at `3537bed9b836829a43a22f16795490721fc858ee`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-CAR1"></a>[`OQ-CAR1`](#OQ-CAR1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Split the utility contracts document into per-utility files (Option A). Exact-path overlap remains observable, but pre-dispatch serialization was later removed in `f2217ef5`. | 2026-12-02, designer | [§4.4](#44-option-4-exact-path-handling-and-splitting-hot-files) | Built (`339795ff`, `s4`) |
| <a id="OQ-CAR2"></a>[`OQ-CAR2`](#OQ-CAR2) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Omit the gate-entry conflict check; rely on path-filtered notices/rebase, warm repair, and per-package test reuse (Option A). | 2026-12-02, designer | [§4.3](#43-option-3-pairwise-merge-tree-across-in-flight-candidates) | `s6` cancelled |
| <a id="OQ-CAR3"></a>[`OQ-CAR3`](#OQ-CAR3) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Notify the worker between turns with an optional rebase tool, backed by automatic loop rebase (Option A). | 2026-12-02, designer | [§4.1](#41-option-1-ordered-after-35c954f928-turn-gap-notices-to-a-running-worker) | Built (`s5`) |
| <a id="D-CAR1"></a>**[D-CAR1](#D-CAR1)** | **Designer decision:** Rank the six options net of `eab5370855` (`43455fc4dd`) and `347d54ef07` (`2c1adc45`) as: **1. Option 2** (mechanical rebase + warm-session `-cfix`), **2. Option 5** (same-item Go package verdict digest reuse + incremental flush), **3. Option 4** (exact-path handling plus the [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) split; pre-dispatch holds removed by `f2217ef5`), **4. Option 1** (ordered after [`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md) Slices 1–2 for opt-in path-filtered `<lane>/trunk-overlap.json` notices per [`OQ-CAR3`](#OQ-CAR3) Option A), **5. Option 3** (omitted per [`OQ-CAR2`](#OQ-CAR2) Option A), and **6. Option 6** (rejected as a global gate lock under [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4); only conflict-return dispatch priority remains). Rejected alternative: prioritizing mid-run notices or pairwise gate-entry holds ahead of $O(0)$ mechanical repair and verdict reuse. | 2026-11-25, designer | [§4](#4-weighing-the-six-options), [§5](#5-ranking-and-recommended-package) | Built (`s1`–`s5`; `s6` cancelled; pre-dispatch hold removed in `f2217ef5`) |
| <a id="D-CAR2"></a>**[D-CAR2](#D-CAR2)** | **Designer decision:** Before `gate.started` and on `squash-conflict`, compute `effective_base` (`head_sha^` when `is-ancestor(base_sha, head_sha^)` and `is-ancestor(head_sha^, trunk_tip)`, else `base_sha`) and run `git merge-tree --write-tree --merge-base=<effective_base> <trunk_tip> <reapply_head>`. When exit `0`, create the rebased commit onto `<trunk_tip>` and re-enter `verify` with **zero LLM runs**; when exit `1`, preserve `<lane>/worker-session.json`, materialize conflict markers onto `<trunk_tip>`, and resume `-cfix` with `fix.SessionTurn = true` across both `call-suspends` and `footer` sessions while ranking conflict-returning items ahead of fresh ordinary starts. Rejected alternative: cold-resetting `footer` sessions (`reason = "trunk-conflict"`) or running an LLM `-cfix` turn when `moveLaneOntoTip` rebases cleanly. | 2026-11-25, designer | [§4.2](#42-option-2-mechanical-repair-first-and-warm-session-resume-on-real-conflicts), [§7 (`s1`, `s2`)](#7-standalone-build-items) | Built (`5a25a56e`, `1b85946c`; mirror repair `b0fc3f57`, `call-suspends` `8b3db8fb`) |
| <a id="D-CAR3"></a>**[D-CAR3](#D-CAR3)** | **Designer decision:** Wire [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)'s per-package input-digest reuse (`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT`, `<run-dir>/gate.go-packages.json`, and `LoadPriorCfixVerdicts`) through [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), and flush completed `(pkg, digest)` passes incrementally in [`runner.go`](../../tools/tillr-gate/goaffected/runner.go) so mid-gate `2c1adc45` aborts preserve completed package verdicts for the same item's post-repair gate. Rejected alternative: cross-item store-wide verdict reuse before [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1)–[`OQ-GC5`](../reference/gate-test-caching.md#OQ-GC5)) closes undeclared cross-module/child-process read gaps. | 2026-11-30, designer | [§4.5](#45-option-5-post-repair-check-and-go-package-verdict-reuse), [§7 (`s3`)](#7-standalone-build-items) | Built (`d41e0ecc`; digest engine `8231d777`, v2 hardening `ae8a995e`) |
| <a id="D-CAR4"></a>**[D-CAR4](#D-CAR4)** | **Designer decision (ordering `Option 1` after `35c954f928`):** Reuse the guarded worker rebase and turn-gap hooks, adding `<lane>/trunk-overlap.json` only for active-lane path intersections. Rebase targets never exceed `refs/tillr/green`, orphaned targets are pruned, and disjoint landings produce no worker notice. Rejected alternative: broadcasting every trunk move. | 2026-11-25, updated 2026-12-10, designer | [§2.2](#22-ordering-option-1-after-item-request-35c954f928-tillr-green-trunk-worker-rebasemd), [§4.1](#41-option-1-ordered-after-35c954f928-turn-gap-notices-to-a-running-worker), [§7 (`s5`)](#7-standalone-build-items) | Built (`06859792`, `5e1f9e5e`, hardened in `8214d549`, `6a45c66f`) |
| <a id="D-CAR5"></a>**[D-CAR5](#D-CAR5)** | **Designer decision, superseded in part:** Exact-path `livePaths` serialization was built, then pre-dispatch `shared-path-held` holds were intentionally removed in `f2217ef5` because parallel dispatch plus exact-path pre-gate/turn-gap repair is the current throughput policy. Directory- or package-wide locks remain rejected. | 2026-11-25, amended 2026-12-22, designer | [§4.4](#44-option-4-exact-path-handling-and-splitting-hot-files), [§4.6](#46-option-6-keep-front-of-gate-order-after-repair-for-a-candidate-whose-gate-passed-before-conflicting) | Historical mechanism removed (`f2217ef5`); retained `pathclaims` remains current |
| <a id="D-CAR6"></a>**[D-CAR6](#D-CAR6)** | **Designer decision:** Reject pairwise `merge-tree` polling across uncommitted building worktrees (violates the trunk-activity scaling rule and holds finished candidates behind uncommitted workers); gate-entry-only pairwise hold is also omitted under [`OQ-CAR2`](#OQ-CAR2) Option A. | 2026-11-25, designer | [§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4.3](#43-option-3-pairwise-merge-tree-across-in-flight-candidates) | - |
| <a id="D-CAR7"></a>**[D-CAR7](#D-CAR7)** | **Designer decision:** Reject any global front-of-gate-order lock for repaired candidates (`Option 6` literal form) as incompatible with [`OQ-GTC4`](../reference/gate-test-capacity.md#OQ-GTC4) (`606b43306d`). | 2026-11-25, designer | [§3](#3-checked-against-the-landing-principles-and-gate-batching-ruling), [§4.6](#46-option-6-keep-front-of-gate-order-after-repair-for-a-candidate-whose-gate-passed-before-conflicting) | - |
| <a id="D-CAR8"></a>**[D-CAR8](#D-CAR8)** | **Designer decision:** Stage the work as single-responsibility tasks `s1`–`s6`. `s1`–`s5` are built, `s6` is cancelled, and the historical `CAR-B3` pre-dispatch hold was later retired by `f2217ef5` while its exact-path helpers remained useful. | 2026-11-30, updated 2026-12-22, designer | [§7](#7-standalone-build-items), [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) | Built (`s1`–`s5`; `s6` cancelled) |

---

## 7. Standalone Build Items

The companion plan is complete: `s1`–`s5` landed on `main` and `s6` is cancelled. The historical `CAR-B3` pre-dispatch hold is omitted from the active mechanism because `f2217ef5` removed it; retained exact-path helpers support overlap notices and pre-gate repair. All three local open questions settled on Option A, and the prerequisite worker-rebase design is current.

| Plan task | Former sketch ID | Summary & scope | Status |
| :--- | :--- | :--- | :--- |
| **`s1`** | `CAR-B1` (part 1) | Mechanical pre-gate and post-conflict rebase onto the configured trunk tip with `effective_base` (`head_sha^`) detection and zero LLM runs when `merge-tree` / `moveLaneOntoTip` is clean (`tools/tillr-drain`). | Built (`5a25a56e`) |
| **`s2`** | `CAR-B1` (part 2) | Warm-session `-cfix` resume (`SessionTurn = true`) on `footer` worker sessions when `merge-tree` reports real non-mirror conflicts, plus dispatch priority for conflict-returning items (`tools/tillr-drain`, after `s1`). | Built (`1b85946c`) |
| **`s3`** | `CAR-B2` | Wire same-item `<run-dir>/gate.go-packages.json` (`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT` and `LoadPriorCfixVerdicts`) through `tillr-loop` and `tillr-gate change-gate`, with incremental per-package flushing in `goaffected/runner.go` (`tools/tillr-loop`, `tools/tillr-gate`). | Built (`d41e0ecc`) |
| _(retired)_ | `CAR-B3` | Historical pre-lane `livePaths` serialization; pre-dispatch `shared-path-held` holds were removed in `f2217ef5`, while exact-path helpers and path-filtered pre-gate repair remain. | Retired |
| **`s4`** | `CAR-B4` | Split per-utility `D-UC*` ledger rows, reach-ins, and slice tables out of [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) into `docs/design/tillr-utility-contracts/<utility>.md` per [`OQ-CAR1`](#OQ-CAR1) Option A. | Built (`339795ff`) |
| **`s5`** | `CAR-B5` | Path-filtered `<lane>/trunk-overlap.json` turn-gap delivery on the existing rebase hooks, including green-target capping and orphan pruning. | Built (`06859792`, `5e1f9e5e`, `8214d549`, `6a45c66f`) |
| **`s6`** | `CAR-B6` | Gate-entry pairwise `merge-tree` hold against active candidates in `Loop.verify` (`ReasonInFlightConflict`, `tools/tillr-drain`). | Cancelled ([`OQ-CAR2`](#OQ-CAR2) Option A) |
