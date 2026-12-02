---
title: "Implementation plan: green-trunk worker notifications and bounded rebase"
status: accepted
stage: DECIDED
planning-actions: none
tags:
  - tillr
  - drain
  - run
  - landing
  - rebase
  - plan
summary: "Decomposes docs/design/tillr-green-trunk-worker-rebase.md into five self-contained build tasks: a preventative lane git-rebase shim (wr1, landed in edea0bec) and four ruling-gated tasks (wr2–wr5) covering trunk-green.json, lane-rebase, adapter turn-gap hooks, and multi-node rebase."
next: "Tasks wr2 through wr5 wait on owner rulings for OQ-WR1 through OQ-WR3 (Task wr1 landed in edea0bec)."
depends-on:
  - tillr-green-trunk-worker-rebase.md
---

# Implementation plan: green-trunk worker notifications and bounded rebase

**Status:** 2026-12-02. Companion implementation plan for [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md). Task [`wr1`](#task-wr1-prevent-raw-worker-git-rebase-onto-trunk-in-lane-shims) landed in `edea0bec`; Tasks [`wr2`](#task-wr2-write-monotonic-trunk-greenjson-and-take-in-green-repairs-before-the-gate) through [`wr5`](#task-wr5-rebase-between-sequential-nodes-map-nodebasesha-and-graduate-the-design) hold on their exact open-question dependencies ([`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1), [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2), and [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)).

**Design stamped at:** `db46cbec6c21ab6b6888344a07c3c4ec07f7aa86`

**Owner rulings vs. designer decisions.** Inherited owner rulings live in [`landing-principles.md`](./landing-principles.md), [`docs/reference/gate.md`](../reference/gate.md) ([`D-GR24`](../reference/gate.md#D-GR24), [`D-GR55`](../reference/gate.md#D-GR55), [`D-FG1`](../reference/gate.md#D-FG1)), and [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) (`R-GP1`, `R-GP2`), while [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) through [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) remain open for the owner. Every concrete mechanism in [`D-WR1`](./tillr-green-trunk-worker-rebase.md#D-WR1) through [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8) and every task boundary (`wr1` through `wr5`), package layout, JSON schema, dependency edge, and criterion in this companion plan is a **designer's decision that the owner may overturn**.

> **In short.** Five sequential-and-layered build tasks turn [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) into shipped code without guessing unruled owner policy: Task `wr1` (landed in `edea0bec`) closed the uncoordinated `git rebase main` hole in [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh), while Tasks `wr2` through `wr5` wait only on the specific owner rulings ([`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)) that govern `<lane>/trunk-green.json` triggers, in-run `lane-rebase` vs. loop-only take-in, and linear rebase vs. merge take-in.

**Why it matters.** Raw worker `git rebase main` inside a landing lane already caused false landing conflict `#12` (`run-item-request-b4a09d22e8-a2`, audited in [`tillr-conflict-avoidance-and-repair.md`](./tillr-conflict-avoidance-and-repair.md#12-when-mergeability-broke-git-merge-tree---write-tree)) before `wr1` (`edea0bec`) blocked it, because `<lane>/base_sha` and `TILLR_GOAL_BASE` stayed at the old base. Separating that question-free preventative shim (`wr1`) from the question-held notification and rebase slices (`wr2`–`wr5`) landed an immediate safety win ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) while keeping [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) cleanly held for the owner.

**The shape.** Five tasks under [`## Tasks`](#tasks):

| Task | Seat | After | Waits on | Deliverable |
| :--- | :--- | :--- | :--- | :--- |
| [`wr1`](#task-wr1-prevent-raw-worker-git-rebase-onto-trunk-in-lane-shims) | `build` | `none` | `none` | *(Landed in `edea0bec`.)* Preventative `git rebase` rule in [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh) refusing uncoordinated rebases onto `main` or outside-lane commits while preserving intra-branch rebases and `$TMPDIR` fixtures ([`D-WR4`](./tillr-green-trunk-worker-rebase.md#D-WR4)). |
| [`wr2`](#task-wr2-write-monotonic-trunk-greenjson-and-take-in-green-repairs-before-the-gate) | `build` | `wr1` | [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1), [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) | Monotonic `<lane>/trunk-green.json` writer in `tillr-drain` and pre-gate green-repair take-in alongside `preRebaseRepairedTrunk` ([`D-WR1`](./tillr-green-trunk-worker-rebase.md#D-WR1), [`D-WR2`](./tillr-green-trunk-worker-rebase.md#D-WR2), [`D-WR7`](./tillr-green-trunk-worker-rebase.md#D-WR7)). |
| [`wr3`](#task-wr3-build-tillr-run-lane-rebase-and-rebased-basejson-settlement) | `build` | `wr1`, `wr2` | [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2), [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) | `tillr-run lane-rebase`, `rebased-base.json` durable receipt, ending-tool `effective_base_sha` resolution across `pi`, `claude`, and `native`, and `drain.base-advanced` settlement ([`D-WR4`](./tillr-green-trunk-worker-rebase.md#D-WR4), [`D-WR5`](./tillr-green-trunk-worker-rebase.md#D-WR5), [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8)). |
| [`wr4`](#task-wr4-wire-turn-gap-notices-rebase_trunk-and-obstacle-trunk-guards-across-adapters) | `build` | `wr2`, `wr3` | [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1), [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) | In-process turn-gap notices (`trunk-green-ack.json`), `rebase_trunk` registration, and immediate `obstacle(kind: "trunk")` guards on `pi`, `claude`, and `native`, plus passive brief guidance for `muse` and `agy` ([`D-WR3`](./tillr-green-trunk-worker-rebase.md#D-WR3)). |
| [`wr5`](#task-wr5-rebase-between-sequential-nodes-map-nodebasesha-and-graduate-the-design) | `build` | `wr2`, `wr3`, `wr4` | [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1), [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2), [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) | Between-node take-in in `stageDispatches`, `NodeBaseSHA` scratch `post-rewrite` mapping, parallel-writer `D-GP16` guard, and `stage: BUILT` graduation ([`D-WR6`](./tillr-green-trunk-worker-rebase.md#D-WR6), [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8)). |

**Cost.** Five focused `build` commits across `tools/tillr-run/`, `tools/tillr-drain/`, and `tools/tillr/eventcontract/`, each verifiable with targeted package tests rather than whole-repo test runs.

**Start at [Shared repository and architecture constraints](#shared-repository-and-architecture-constraints)** for module invariants, then **[Tasks](#tasks)** for the synced item definitions.

**Reads with:** [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (parent design), [`landing-principles.md`](./landing-principles.md), [`tillr-lane-shims.md`](./tillr-lane-shims.md), [`tillr-landing-call.md`](./tillr-landing-call.md), and [`tillr-conflict-avoidance-and-repair.md`](./tillr-conflict-avoidance-and-repair.md) (`CAR-B5` orders path-overlap `<lane>/trunk-overlap.json` notices after `wr3` and `wr4`).

---

## Shared repository and architecture constraints

Every task below that modifies `tools/tillr*` must satisfy four repository-wide invariants:

1. **`tillr-drain` package ceiling (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** `drainAllowlist` freezes the non-test `.go` filenames allowed directly in `tools/tillr-drain/drain/`, and `checkLoopCeiling` bounds `tools/tillr-drain/drain/loop.go` line growth. Place new domain logic for `<lane>/trunk-green.json` transitions and base settlement in a focused internal package (for example `tools/tillr-drain/internal/trunkgreen/` with a `// tillr-arch` header comment on `doc.go`), exposing only thin `*_bridge.go` / `*_aliases.go` wrappers or calls from existing `drainAllowlist` files (`trunk_repair.go`, `landing_call.go`, `stage.go`, `loop.go`).
2. **Store event contract ([`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)).** Any new store event kind appended by `tillr-drain` (specifically `drain.base-advanced`, `Owner: "drain"`) must be registered under the `"tillr-drain"` provider in `tools/tillr/eventcontract/contract.json` in the same commit that emits it.
3. **Formatting and pack mirror (`just format` and `just pack-sync`).** Shell scripts under `tools/tillr-run/shims/` must remain POSIX `sh` (`dash` and `bash` clean). After editing any file under `tools/tillr*`, run `just format` and `just pack-sync` and include the regenerated files under `yolo-packs/tillr/` and `tools/tillr/buildstamp/support-revision` in the same commit.
4. **Companion stamp stability.** Tasks `wr1` through `wr4` must **not** edit [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md), so `**Design stamped at:**` stays valid while remaining tasks sync; Task `wr5` updates both [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) and this plan to `stage: BUILT` (`status: implemented`) once all criteria pass.

---

## Tasks

### Task wr1: Prevent raw worker git rebase onto trunk in lane shims

*(Landed in `edea0bec`.)* Implement the preventative half of [`D-WR4`](./tillr-green-trunk-worker-rebase.md#D-WR4) ([Section 4.1](./tillr-green-trunk-worker-rebase.md#41-why-raw-git-rebase-by-a-worker-is-unsafe-today)) in [`tools/tillr-run/shims/lib/git.sh`](../../tools/tillr-run/shims/lib/git.sh), [`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md), and [`tools/tillr-run/run/lane_shims_rules_test.go`](../../tools/tillr-run/run/lane_shims_rules_test.go).

When `TILLR_GIT_LANDING=1` and the target repository's `--git-common-dir` equals `$TILLR_REPO_COMMON_DIR`:

- Add `rebase` to the intercepted subcommands in `shim_main_git` and `shim__git_judge` (`shim__git_judge_rebase`) in `tools/tillr-run/shims/lib/git.sh` (POSIX `sh`, compatible with `dash` and `bash`).
- Allow control actions (`--abort`, `--continue`, `--skip`, `--quit`, `--edit-todo`, `--show-current-patch`) immediately, and refuse when the checked-out branch itself is protected (`shim__git_current_protected`).
- Resolve the lane's allowed floor commit from `rebased-base.json` (`effective_base_sha` in the run's durable directory when present, falling back to `${TILLR_GOAL_BASE:-}`): allow `git rebase` only when the branch argument (if given, matching the current lane branch or `HEAD`) is not a protected branch and every `--onto <newbase>` and `<upstream>` commit operand satisfies `git merge-base --is-ancestor <floor_base> <operand>` and `git merge-base --is-ancestor <operand> HEAD` (intra-branch history cleanup such as squashing the worker's own commits onto `<floor_base>`). Refuse `--root` and any `<upstream>` or `--onto` target outside `<floor_base>..HEAD` (such as `main`, `refs/heads/main`, `refs/tillr/green`, or a sibling commit ahead of `<floor_base>`) with rule `rebase` and a clear remedy explaining that rebasing onto `main` leaves the recorded base stale and pointing to `rebase_trunk` / `tillr-run lane-rebase` (or `land`, where the loop merges onto `main`).
- Leave `git rebase` inside any repository whose `--git-common-dir` differs from `$TILLR_REPO_COMMON_DIR` (such as `$TMPDIR` `git init` test fixtures) completely unrestricted, and update `tools/tillr-run/shims/README.md` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-run/shims/lib/git.sh` intercepts `git rebase` in the live repository when `TILLR_GIT_LANDING=1`, refusing `git rebase main` (and any `--onto` or `<upstream>` target outside the lane's `<effective_base>..HEAD` range, `--root`, or rebasing a second protected branch operand) with rule `rebase` while allowing `--abort`/`--continue`/`--skip`/`--quit`, intra-branch `git rebase` on `<effective_base>..HEAD`, and unrestricted `git rebase` inside `$TMPDIR` `git init` fixtures under both `dash` and `bash`.
  - **c2:** `tools/tillr-run/run/lane_shims_rules_test.go` covers refused `git rebase main` / `git rebase --onto main`, allowed intra-branch `git rebase <TILLR_GOAL_BASE>`, allowed `git rebase --abort`, allowed `$TMPDIR` fixture rebases, and `effective_base_sha` floor resolution from `rebased-base.json`; `tools/tillr-run/shims/README.md` documents the `rebase` refusal and `just format` + `just pack-sync` leave the pack mirror clean.

### Task wr2: Write monotonic trunk-green.json and take in green repairs before the gate

Implement [`D-WR1`](./tillr-green-trunk-worker-rebase.md#D-WR1), [`D-WR2`](./tillr-green-trunk-worker-rebase.md#D-WR2), and the loop pre-gate half of [`D-WR7`](./tillr-green-trunk-worker-rebase.md#D-WR7) and [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8) in `tools/tillr-drain/` per the owner's rulings on [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) and [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3):

- Add a bounded internal package `tools/tillr-drain/internal/trunkgreen/` (with `// tillr-arch` in `doc.go`, keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green) defining the `<lane>/trunk-green.json` schema (`seq`, `state`, `staged_base_sha`, `target_sha`, `green_sha`, `repaired_checks`, `reason`, `updated_at`), atomic temp-file + `os.Rename` writer outside `<lane>/worktree`, monotonic `target_sha` advancement along `refs/heads/main` ancestry (and recorded `trunk_rewrites`), reset/removal when staging a fresh item on a lane, and exclusions for fork-series lanes, `IsTrunkFixer`, and `IsRemoteSyncItem`.
- Wire `tillr-drain`'s loop tick to evaluate active lanes whose effective base was unproved or carried a red check and emit `<lane>/trunk-green.json` transitions matching the owner's [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) ruling (`base-proved` silent catch-up vs. `green-advanced` vs. `check-repaired-on-tip`), doing zero writes and zero extra git work for lanes whose base was already proved green with no red check (unless Option C of [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) is ruled).
- Extend `preRebaseRepairedTrunk` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) (strictly when `!reattaching`, before `tillr-gate` starts) so candidates whose `<lane>/trunk-green.json` carries an unapplied actionable `target_sha` (`green-advanced`, plus `check-repaired-on-tip` if included by [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)) take in `target_sha` per the owner's [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) ruling (linear rebase advancing `BaseSHAFile`, `ItemBaseSHAFile`, and `Candidate.BaseSHA`, or merge take-in if Option B is ruled), routing conflicts uncounted to the authoring worker session via `abortCandidateRebase` + `preserveWork` + `conflictFix` and settling empty post-take-in diffs via `settleAlreadyOnTrunk`.

- **Seat:** `build`
- **After:** `wr1`
- **Waits on questions:**
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) — settles which trunk transitions (`green-advanced`, `check-repaired-on-tip`, or every `refs/tillr/green` advance) write an actionable `target_sha` to `<lane>/trunk-green.json`
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) — settles whether pre-gate take-in rebases `base..HEAD` onto `target_sha` advancing `base_sha` or merges `target_sha` into the lane branch
- **Criteria:**
  - **c1:** `tillr-drain` atomically writes and monotonically advances `<lane>/trunk-green.json` outside `<lane>/worktree` per the [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) ruling, resets it on fresh item staging, excludes fork, `fixer-main-*`, and remote-sync items, and leaves lanes started on an already-proved healthy base untouched unless [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) Option C is ruled.
  - **c2:** Before `tillr-gate` runs (`!reattaching`), `preRebaseRepairedTrunk` takes in unapplied actionable `<lane>/trunk-green.json` targets per [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) without touching already-gated or in-flight candidates ([`D-WR7`](./tillr-green-trunk-worker-rebase.md#D-WR7)), routes conflicts uncounted via `preserveWork` + `conflictFix`, and settles empty rebased ranges as `already-on-trunk`.
  - **c3:** Unit and drain integration tests cover `base-proved`, `green-advanced`, `check-repaired-on-tip` (per [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)), monotonic coalescing, conflict routing, supersession, and `TestArchitecture` + `just format` + `just pack-sync`.

### Task wr3: Build tillr-run lane-rebase and rebased-base.json settlement

Implement [`D-WR4`](./tillr-green-trunk-worker-rebase.md#D-WR4), [`D-WR5`](./tillr-green-trunk-worker-rebase.md#D-WR5), and the in-run conflict handling of [`D-WR8`](./tillr-green-trunk-worker-rebase.md#D-WR8) per the owner's rulings on [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) and [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) *(if [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) rules Option B loop-only rebase, mark this task `Cancelled by ruling` in a plan revision; if Option C is ruled, implement the loop `TILLR_PAUSE_REQUEST` external rebase and `--resume` path instead)*:

- Add the `tillr-run lane-rebase` subcommand (wired in [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go) and [`tools/tillr-run/README.md`](../../tools/tillr-run/README.md), and explicitly permitted in `shim__cli_judge` in [`tools/tillr-run/shims/lib/store.sh`](../../tools/tillr-run/shims/lib/store.sh) because it opens no SQLite store) that validates `<lane>/trunk-green.json` (`target_sha` non-empty, newer than `effective_base`, ancestor of `refs/heads/main`, no active `.git/rebase-*`, and `NodeBaseSHA == ItemBaseSHA` until `wr5`), resolves the real `git` binary past the lane shim, and runs `git rebase --autostash --onto <target_sha> <effective_base>` (or merge per [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)).
- On clean completion, atomically write `rebased-base.json` (`staged_base_sha`, `previous_base_sha`, `effective_base_sha`, `rebased_from_head`, `rebased_to_head`, `trunk_green_seq`) inside `run.DurableDir`, reporting supersession clearly if `new_head == target_sha`; on conflict without `--reconcile`, capture conflicting paths, run `git rebase --abort`, restore `orig_head` and autostash byte-for-byte without touching `rebased-base.json`, and return structured conflict details; with `--reconcile`, advance `rebased-base.json` to `target_sha`, save `orig_head` in run scratch notes, and materialize conflict markers onto `target_sha`.
- Update [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), `BuildEndingOffer` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) (shared with [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)), and [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go) to read `effective_base_sha` from `rebased-base.json` (falling back to `TILLR_GOAL_BASE`) so `HEAD == effective_base_sha` is refused as empty and `landing-offer.json` records `base: effective_base_sha`.
- Update `validateLandingOffer` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) and `settleBase` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (via internal helper) to verify `rebased-base.json` against `<lane>/trunk-green.json` and `refs/heads/main` ancestry, advance `BaseSHAFile`, `ItemBaseSHAFile`, and `Candidate.BaseSHA`, and append `drain.base-advanced` registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).

- **Seat:** `build`
- **After:** `wr1`, `wr2`
- **Waits on questions:**
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) — settles whether workers get the in-run `tillr-run lane-rebase` helper (Option A), loop-only rebase (Option B), or external pause-and-resume rebase (Option C)
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) — settles whether `lane-rebase` and base settlement perform a linear rebase advancing `base_sha` or a merge take-in
- **Criteria:**
  - **c1:** `tillr-run lane-rebase` (documented in `tools/tillr-run/README.md` so `tillr-docs` face checks pass, and allowed through `tools/tillr-run/shims/lib/store.sh`) validates `<lane>/trunk-green.json`, rebases cleanly with `--autostash` writing `rebased-base.json` in `run.DurableDir`, aborts byte-for-byte cleanly on conflict (and supports `--reconcile`), and rejects forged or non-trunk target SHAs.
  - **c2:** `pi` (`land.ts`, `keep-going.ts`, `no_change.ts`), `claude` (`claude/landing.go`), and `native` (`native/ending.go`, `native/keep_going.go`) resolve `effective_base_sha` from `rebased-base.json`, rejecting `land` when `HEAD == effective_base_sha` and writing `base: effective_base_sha` in `landing-offer.json`.
  - **c3:** `validateLandingOffer` and `settleBase` verify `rebased-base.json` against `<lane>/trunk-green.json` and `refs/heads/main`, update `BaseSHAFile`, `ItemBaseSHAFile`, and `Candidate.BaseSHA` without tripping `CompareRunObserved`, and emit `drain.base-advanced` registered in `tools/tillr/eventcontract/contract.json`, with targeted Go/TS tests and `just format` + `just pack-sync` passing.

### Task wr4: Wire turn-gap notices, rebase_trunk, and obstacle trunk guards across adapters

Implement [`D-WR3`](./tillr-green-trunk-worker-rebase.md#D-WR3) across all five runner adapters (`pi`, `claude`, `native`, `muse`, `agy`) per the owner's rulings on [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) and [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2):

- **`pi` ([`tools/tillr-run/backends/pi/`](../../tools/tillr-run/backends/pi/)):** Add a turn-gap / tool-result hook (loaded by `run-pi` for landing write runs) that reads `<lane>/trunk-green.json`, compares `target_sha` against `effective_base_sha` and `trunk-green-ack.json` in `run.DurableDir`, writes `trunk-green-ack.json`, and injects one concise steering notice per monotonic `target_sha` (offering `rebase_trunk` under [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) Option A, or informational under Option B). Register the `rebase_trunk` tool calling `tillr-run lane-rebase` when [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) rules Option A, and update [`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts) so `obstacle(kind: "trunk")` returns immediately inside the running process when `<lane>/trunk-green.json` already clears the failing check(s) or proves a newer green commit.
- **`claude` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude)):** Add a `PostToolUse` hook entry returning `hookSpecificOutput.additionalContext` once per `target_sha` via `trunk-green-ack.json`, register `mcp__tillr__rebase_trunk` calling `tillr-run lane-rebase` when [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) rules Option A, and answer `PreToolUse` on `mcp__tillr__obstacle` (`kind == "trunk"`) immediately with `"deny"` + repair guidance when `<lane>/trunk-green.json` already clears the check(s).
- **`native` ([`tools/tillr-run/native/`](../../tools/tillr-run/native/)):** Check `<lane>/trunk-green.json` at turn gaps in `native/loop.go` alongside `PauseRequestPath` (recording `trunk-green-ack.json` so each `target_sha` injects at most once), expose `rebase_trunk` in the landing toolset under [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) Option A, and share the immediate `obstacle(kind: "trunk")` guard in `BuildEndingOffer` / `native/ending.go`.
- **`muse` and `agy` ([`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md)):** Never signal `muse` or `agy` mid-run; add a concise note when staged on an unproved or red base pointing to `../trunk-green.json` (and `tillr-run lane-rebase` under [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) Option A).

- **Seat:** `build`
- **After:** `wr2`, `wr3`
- **Waits on questions:**
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) — settles which `<lane>/trunk-green.json` states (`green-advanced`, `check-repaired-on-tip`) trigger a live turn-gap notice and intercept `obstacle` with `kind: "trunk"`
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) — settles whether `pi`, `claude`, and `native` register the `rebase_trunk` tool alongside turn-gap notices or deliver informational notices only
- **Criteria:**
  - **c1:** `pi`, `claude`, and `native` deliver at most one turn-gap notice per monotonic `target_sha` (`trunk-green-ack.json` in `run.DurableDir`) without restarting the harness or killing background tasks, and stay completely silent when `<lane>/trunk-green.json` is absent or `state == "base-proved"`.
  - **c2:** Under [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) Option A, `rebase_trunk` (`pi`, `native`) and `mcp__tillr__rebase_trunk` (`claude`) invoke `tillr-run lane-rebase`; across `pi`, `claude`, and `native`, calling `obstacle` with `kind: "trunk"` when `<lane>/trunk-green.json` already clears the reported check(s) returns immediately in-process instead of parking the run.
  - **c3:** `muse` and `agy` are never signaled mid-run, `brief-template.md` documents `../trunk-green.json` when relevant, and adapter tests across `backends/pi/`, `claude/`, and `native/` plus `just format` + `just pack-sync` pass.

### Task wr5: Rebase between sequential nodes, map NodeBaseSHA, and graduate the design

Implement [`D-WR6`](./tillr-green-trunk-worker-rebase.md#D-WR6) ([Section 5.2](./tillr-green-trunk-worker-rebase.md#52-multi-node-workflows-nodebasesha-and-concurrent-writers-d-wr6)) across sequential multi-node workflows and concurrent writer checkouts, then graduate [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) and this plan to `stage: BUILT`:

- **Between-node take-in in `stageDispatches` ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)):** Before staging sequential writer or evaluator node $k+1$ on the primary item worktree, if `<lane>/trunk-green.json` holds an unapplied actionable `target_sha`, take in `target_sha` across `ItemBaseSHA..HEAD` per [`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3), advance `ItemBaseSHAFile` and `BaseSHAFile` to `target_sha`, stage node $k+1$'s `NodeBaseSHA` as the rewritten `HEAD` (`Ck'`), include the updated `Base sha:` and one-line base-advance note in node $k+1$'s brief, and route any conflict uncounted to the session that authored the conflicting commit via `preserveWork` + `conflictFix` (`restartConflicted` on identical `conflictEndingKey` repeat).
- **Mid-node `NodeBaseSHA` rewrite mapping (when [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) rules Option A):** Extend `tillr-run lane-rebase` to support sequential writer nodes where `ItemBaseSHA < NodeBaseSHA <= HEAD` by running `git -c core.hooksPath=<scratch-hooks> rebase --autostash --onto <target_sha> <ItemBaseSHA>` with a temporary `post-rewrite` hook under `$TILLR_SCRATCH_DIR` (writing zero refs into `.git/refs/`), mapping `NodeBaseSHA` (`Ck -> Ck'`), recording `effective_node_base_sha` in `rebased-base.json`, and advancing both `ItemBaseSHA` and `NodeBaseSHA` at settlement so `fenceViolation` checks only node $k+1$'s diff (`Ck'..HEAD`).
- **Parallel writer fan-out guard ([`D-GP16`](./tillr-graph-is-the-path.md#D-GP16)):** Refuse `tillr-run lane-rebase` inside per-node fan-out checkouts (`<lane-root>/<item-id>/nodes/<node-key>/worktree`) and suppress mid-fan-out between-node take-in until `join` completes on the primary item worktree.
- **Design graduation:** Update [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (`status: implemented`, `stage: BUILT`, Decision Ledger `Built` column set to `Yes` with verified code pointers) and update this plan (`status: implemented`, `stage: BUILT`, refreshed `**Design stamped at:**` matching the graduated design blob SHA).

- **Seat:** `build`
- **After:** `wr2`, `wr3`, `wr4`
- **Waits on questions:**
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1) — settles which `<lane>/trunk-green.json` states trigger between-node take-in
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) — settles whether mid-node `NodeBaseSHA` rewrite mapping in `tillr-run lane-rebase` is active alongside between-node take-in
  - [`docs/design/tillr-green-trunk-worker-rebase.md#OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3) — settles whether multi-node take-in rebases `ItemBaseSHA..HEAD` (rewriting `Ck -> Ck'`) or merges `target_sha`
- **Criteria:**
  - **c1:** `stageDispatches` takes in unapplied actionable `<lane>/trunk-green.json` targets between sequential nodes on the primary item worktree, updates `ItemBaseSHA`, `BaseSHAFile`, `NodeBaseSHA` (`Ck'`), and the next node's brief header, and routes conflicts uncounted via `preserveWork` + `conflictFix`.
  - **c2:** When [`OQ-WR2`](./tillr-green-trunk-worker-rebase.md#OQ-WR2) enables `lane-rebase`, mid-node rebases where `NodeBaseSHA != ItemBaseSHA` map `Ck -> Ck'` via a `$TILLR_SCRATCH_DIR` `post-rewrite` hook without touching `.git/refs/` so per-node `write_scope` `fenceViolation` checks remain exact, while `D-GP16` parallel node checkouts refuse mid-fan-out rebase until `join` finishes.
  - **c3:** Multi-node drain and `tillr-run` tests, `TestArchitecture`, `just format`, `just pack-sync`, and `uvx vantage-check` pass, and both `docs/design/tillr-green-trunk-worker-rebase.md` and `docs/design/tillr-green-trunk-worker-rebase-plan.md` are graduated to `status: implemented`, `stage: BUILT` with a matching `**Design stamped at:**` blob SHA.
