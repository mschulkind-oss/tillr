---
title: "Implementation plan: fast-path landing and batch code-audit"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
planning-actions: none
tags:
  - tillr
  - drain
  - landing
  - scheduling
  - audit
  - generated-files
  - plan
summary: "Five file-disjoint build tasks for strict regenerator config, soft touch-set dispatch preference, the routine single-worker path, detached ten-commit code-audit, and post-rebase generation before the final gate."
depends-on:
  - fast-path-landing-and-batch-code-audit.md
  - landing-principles.md
  - tillr-conflict-avoidance-and-repair.md
  - periodic-run-efficiency-and-bug-cluster-audits.md
vantage:
  status-chip: true
---

# Implementation plan: fast-path landing and batch code-audit

**Status:** 2026-12-24. All five tasks have landed, but fp-5 needs two corrections, so the stage stays `DECIDED`. See [Build state](#build-state). Written against `360b88870e46f4caebefe7ffd7d4639769c66262`.

**Design:** [`fast-path-landing-and-batch-code-audit.md`](./fast-path-landing-and-batch-code-audit.md).

Precedence: the design wins on behavior; the current tree wins on facts; this plan is the first thing to correct if the tree has moved. Never twist production code to match a stale plan. Stop and report when a named symbol or path is gone, a predicted red test is not red, a fix escapes the task fence, or an unrelated gate fails.

> **In short.** Five independent commits establish the trusted config contract, consume it for soft anti-collision dispatch, make routine build work single-worker, add one detached audit every 10 landed commits, and regenerate declared derived files before the exact final tree is gated and published.

## Build state

Checked on 2026-12-24 against `3ec47104c17ce148742dab3c4fcf482b759f0990`; fp-5 was checked again at `6a338865c2c6a0988f758325150ae6beba81547e`.

| Task | Landed in | State |
| :--- | :--- | :--- |
| fp-1, regenerator settings | `d6c261c8` | Built. |
| fp-2, soft disjoint dispatch | `c3281bb4` | Built. `Loop.derivedPathInputs` now gives the planner the running settings' derived paths, and `Loop.trunkLandRevision` reads the revision the lander will use from the trunk commit. The paths are excluded only when the two revisions match. `TestPassIgnoresDerivedPathsTheTrunkDeclares` and `TestLandedRegeneratorReachesTheRunningPlanner` cover it. |
| fp-3, single-worker default | `263d8aac` | Built. |
| fp-4, ten-commit code-audit | `5469d26f` | Built. `Loop.Run` starts the actor and each landing wakes it. |
| fp-5, regeneration before the gate | `9e79645f`, `b2f77c2b` | Built and connected, with two corrections owed below. The first commit is the `tillr-land` half. The second makes `ProcessSteps.Land` gate the regenerated commit and land again with that verdict, and declares `pack-sync` in `.tillr.toml`. `TestLandRegatesExactCommitBeforeRetry` covers the exchange. |

Three pieces of fp-5 remain, and one commit can carry them all:

1. **Declare everything `pack-sync` writes.** Set `derived_paths` in `.tillr.toml` to the four `pack-sync` entries in [Section 6.1 of the design](./fast-path-landing-and-batch-code-audit.md#61-strict-repository-declaration). `TestRepositorySettingsLoadPackSyncRegenerator` in `tools/tillr-drain/drain/derived_paths_test.go` pins the old single value, so change the test first and watch it fail. Check with `settings.MatchAnyScopePath` that:
   - the entry covers a path under `packmirror.MirrorRoot`, a path under `packmirror.StatemapMirrorRoot`, `packmirror.TillrStatemapSkillDst`, `packmirror.SupportRevisionRelPath` and `packmirror.SupportArchiveRelPath`; and
   - it does not cover `packmirror.StatemapSkillSrc` or `tools/tillr/buildstamp/support.go`.
2. **Kill the process group through the helper.** In `regenCheckout.run` in `tools/tillr-land/land/regenerators.go`, replace both `syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)` calls with `procgroup.Kill(cmd.Process.Pid)`. `Setpgid` makes the process ID the group ID, so the target does not change. `TestNoDirectGroupKillOutsideHelper` in `tools/tillr/procgroup/procgroup_test.go` is already the failing test. Run the regenerator tests in `tools/tillr-land/land/` as well. If a trunk repair has already replaced the calls, skip this piece.
3. **Close out the documents.** Once pieces 1 and 2 are in the tree, set this plan and the design to `stage: BUILT` and update the `fp-5` entry in `docs/roadmap.md`.

Run `just pack-sync` after the Go edits and commit the mirrors it changes.

**If the gate is red for another reason.** These three pieces are all the work left here. A check that fails the same way on the base, in files this work does not touch, belongs to its trunk repair. Report a `trunk` obstacle and leave the candidate as it is: it needs a new gate run after the repair, not a design change. `TestNoDirectGroupKillOutsideHelper` is the exception while the lander still has raw kills, because piece 2 fixes them.

## Current map and tree correction

| Package or path | Current role | Work in this plan |
| :--- | :--- | :--- |
| `tools/tillr/settings/` | The strict `.tillr.toml` reader | Add `[[land.regenerators]]` and expose a shared settings revision plus normalized derived paths. |
| `tools/tillr-drain/internal/pathclaims/` | Exact committed, declared, document, split, and candidate path claims | Exclude configured derived paths and expose the planner's touch-set comparison API. |
| `tools/tillr-drain/internal/planner/` | Deterministic dispatch planning and the narrow existing single-worker fast path | Add soft disjoint selection and broaden the routine build collapse without making the preference a hold. |
| `tools/tillr-drain/drain/` | Loop effects, workflow loading, lane coordination, and post-landing actors | Preserve judged-seat defaults, wire the audit actor, and keep detached audits outside lane capacity. |
| `tools/tillr-drain/internal/auditsched/` | Landing-count and timer scheduling for the deterministic bug-class audit | Add a separate frozen-range reservation for the paid code-audit without launching it in the existing audit runner. |
| `tools/tillr-land/` | Post-gate rebase/squash, tree preparation, build check, and publication | Regenerate into an isolated post-rebase tree, refuse forbidden output, and publish only the exact gated result. |
| `.tillr.toml` | This repository's trusted settings | Declare the current pack-mirror regenerator and generated path while leaving the design's empty-list default intact for other repositories. |

The requested package name `tools/tillr/config/` is not present at the surveyed commit. This tree calls that role `tools/tillr/settings/`. Creating a second parser would violate the single-source config rule and is explicitly out of scope.

## Reuse before writing

- Reuse `pathclaims.CandidatePaths`, `pathclaims.DeclaredPaths`, `pathclaims.StaticDocPaths`, `pathclaims.SplitPartPaths`, `pathclaims.Union`, and `boundary.ClaimCompanionPaths`. They already canonicalize mirror companions and exact path claims.
- Reuse the `LivePaths` holder model and planner queue-order metadata. The missing behavior is a soft selection pass; do not replace the planner's rank, express, exclusive, dependency, or capacity rules.
- Reuse `fastPathSingleWorkerWorkflow` and the existing `evaluateBuildFastPath` exclusion checks. Broaden eligibility with a new predicate; do not duplicate workflow graph construction.
- Reuse `settings.Read`'s strict top-level-table allowlist and value-refusal style. There is one TOML parser, shared by startup and validation-only callers.
- Reuse `auditsched.EvaluateTrigger` only for threshold arithmetic. The code-audit is a new paid scheduler/reservation path, not a new `RunBugClassAudit` mode.
- Reuse the composable audit cycle and evidence receipts under `tools/tillr/loops/`; the auditor must use `tillr-item` and `tillr-audit`, never open SQLite directly.
- Reuse `tillr-land/land`'s temporary commit/tree machinery and isolated owner reconciliation. Do not run regeneration in the main checkout or in a worker lane.
- Canonical `tools/` and `config/` edits require matching `yolo-packs/tillr/files/local/share/tillr/...` updates through the repository's pack-sync path in the same task.

## Build invariants

1. No task may introduce `shared-path-held` as an anti-collision decision, a global gate queue, or any ordinary-lane capacity charge for the code-audit.
2. A planner path claim is advisory until a candidate is committed. A malformed or broad declaration may affect preference; it cannot become a worker fence escape verdict or a reason to discard an otherwise valid candidate.
3. Derived-path exclusion and regeneration are enabled by the same normalized, trusted settings revision. If the lander does not own a path, the planner does not filter it.
4. The final gate and the landed `tree_sha` are identical. Regeneration may create a new tree, but it may not mutate the gated tree after verification.
5. The audit process is repo-read-only. Store effects go through `tillr-item` and `tillr-audit` only.
6. Every task keeps `go -C tools/tillr-drain test . -run '^TestArchitecture$'` green when it touches `tools/tillr-drain` domain code: no new domain `.go` file in `drain/`, bridge files remain thin, and no architecture ceiling is relaxed.

## Tasks

### Task fp-1: Define strict land regenerator settings and derived path contract

**Independently shippable:** Yes. This task adds a validated, default-empty config surface without changing landing behavior.

**After:** none.

**Seat:** build.

**Workflow:** `single-worker@v1` unless the task's own criteria explicitly require review.

**Settled behavior (do not re-open):** [`D-FP8`](./fast-path-landing-and-batch-code-audit.md#decision-ledger), [`D-FP11`](./fast-path-landing-and-batch-code-audit.md#decision-ledger). Regenerators are ordered, strict argv entries; the empty list is the default; normalized `derived_paths` are shared by planner and lander.

**Tests first:** Add table tests in `tools/tillr/settings/regenerators_test.go` for:

1. an absent `[land]` table returning no regenerators;
2. two ordered entries with argv, derived path patterns, and positive duration;
3. duplicate IDs, empty argv, shell-string commands, empty/absolute/escaping derived paths, unknown keys, and zero duration refusing with `.tillr.toml` plus the exact setting named; and
4. two semantically identical inputs producing the same normalized patterns and stable settings revision.

Run the focused test package and capture the expected compile/red failure because the symbols do not yet exist:

```sh
go -C tools/tillr test ./settings -run 'Regenerator'
```

**Change:**

- `tools/tillr/settings/settings.go`: add the `Land` settings value to `Settings`, admit the `land` table in the sole parser, preserve a stable normalized settings revision for consumers, and parse through one helper rather than adding a second TOML reader.
- `tools/tillr/settings/regenerators.go` (new): define one regenerator entry, duration parsing, path normalization, duplicate and overlap validation, and `DerivedPaths()` for planner use.
- `tools/tillr/settings/regenerators_test.go` (new): cover valid, invalid, unknown, absent, and normalized-equivalent cases.
- Matching packed source through `just pack-sync` if this repository's pack includes `tools/tillr/settings/`.

**Gates:**

```sh
go -C tools/tillr test ./settings -run 'Regenerator'
go -C tools/tillr test ./settings
```

Then the repository's targeted document/config gate for the changed files. Do not run whole-repository suites as a task criterion.

**Fence:** Do not edit planner, land, audit, or `.tillr.toml` in this task. No command is executed here and no path is filtered here; this task only proves config and normalization.

**Commit:** `feat(tillr): define land regenerator settings`.

**Report:** Red and green commands, parser cases added, exact packed files changed, and any tree drift from the planned names.

### Task fp-2: Add soft file-disjoint dispatch selection using conflict sets

**Independently shippable:** Yes after fp-1; it changes one dispatch decision pass and leaves fallback dispatch semantics intact.

**After:** fp-1.

**Seat:** build.

**Settled behavior (do not re-open):** [`D-FP1`](./fast-path-landing-and-batch-code-audit.md#decision-ledger) through [`D-FP3`](./fast-path-landing-and-batch-code-audit.md#decision-ledger), plus [`D-FP11`](./fast-path-landing-and-batch-code-audit.md#decision-ledger).

**Tests first:** Add focused tests in `tools/tillr-drain/internal/planner/` and `tools/tillr-drain/internal/pathclaims/` that start red on current behavior:

- three ready items in one priority class, where rank 1 overlaps a running exact file, rank 2 is disjoint, and rank 3 is next in order: rank 2 dispatches first;
- no disjoint peer: the queue-first overlapping item still dispatches;
- two newly dispatched items in one planner pass do not receive overlapping conflict sets;
- an unknown touch-set remains eligible and is not called disjoint;
- a configured derived path is removed from both a declared claim and a committed-diff claim, while its source path remains;
- hard express, trunk-repair, dependency, exclusive, and `ReasonPathHeld` behavior is unchanged; and
- a settings revision mismatch makes derived filtering unavailable rather than silently diverging.

Run:

```sh
go -C tools/tillr-drain test ./internal/pathclaims ./internal/planner -run 'TouchSet|Disjoint|Derived'
```

**Change:**

- `tools/tillr-drain/internal/pathclaims/derived.go` (new): normalize and remove configured derived patterns from a touch-set, retaining canonical mirror handling for non-derived paths.
- `tools/tillr-drain/internal/pathclaims/` existing files only where needed to return a named claim result with `Paths`, `Source`, and `Confidence` rather than leaking heuristic details into `plan.go`.
- `tools/tillr-drain/internal/planner/types.go`: carry the trusted settings revision and normalized derived patterns in planner inputs.
- `tools/tillr-drain/internal/planner/plan.go`: seed running and planned claims, choose the first disjoint ready item within the current priority class, preserve queue-first fallback, and expose observable skipped/contended detail without changing the item state to held.
- `tools/tillr-drain/drain/planner_bridge.go` if needed: pass the same trusted settings snapshot used by landing; do not parse `.tillr.toml` in the planner package.
- Matching packed source through `just pack-sync`.

**Pure/effectful split:** `pathclaims` decides claims and overlap; `plan.go` records the selected dispatch. The planner must not inspect or mutate worktrees outside the path-claim helpers it already uses.

**Gates:**

```sh
go -C tools/tillr-drain test ./internal/pathclaims ./internal/planner -run 'TouchSet|Disjoint|Derived'
go -C tools/tillr-drain test . -run '^TestArchitecture$'
```

**Fence:** Do not edit `fast_path.go`, workflow defaults, audit scheduling, `settings`, or `tillr-land`. Do not restore `ReasonPathHeld` as the dispatch mechanism. A `shared-path-held` production decision is a blocker, not a successful implementation.

**Commit:** `feat(drain): prefer disjoint ready items`.

**Report:** The red selector, green selectors, the exact claim precedence exercised, the planner fallback case, and the observed decision fields.

### Task fp-3: Default routine build work to `single-worker@v1`

**Independently shippable:** Yes. This task changes workflow selection only and leaves the gate mandatory.

**After:** none, or fp-2 if the owner wants the throughput switches to land together. No file dependency exists.

**Seat:** build.

**Settled behavior (do not re-open):** [`D-FP4`](./fast-path-landing-and-batch-code-audit.md#decision-ledger). The current repo's generic `work-then-judge@v1` build default and implicit `single-worker@v1` remain distinguishable by source and seat.

**Tests first:** Extend `tools/tillr-drain/internal/planner/fast_path_test.go` and `tools/tillr-drain/drain/workflow_defaults_test.go` so these cases are red before the change:

- a routine anchored build item selected from a default `work-then-judge@v1` graph collapses to one build node;
- an unanchored item that still needs delivery classification does not falsely receive a direct-write claim and keeps that classification; and
- explicit block-level `work-then-judge@v1`, `tricky`, `design`, `docs`, and `plan` keep the judged graph.

Run:

```sh
go -C tools/tillr-drain test ./internal/planner ./drain -run 'FastPath|WorkflowDefault|WorkThenJudge'
```

**Change:**

- `tools/tillr-drain/internal/planner/fast_path.go`: name a `routineAnchoredBuild` predicate, reuse existing ambiguity exclusions, and collapse a default judged workflow to the existing `single-worker` graph. Keep explicit block workflows and non-build seats out of the collapse.
- `tools/tillr-drain/internal/planner/fast_path_test.go`: pin routine, unanchored, explicit, dependency, conflict, split, rewrite, and judge-seat cases.
- `tools/tillr-drain/drain/workflow_defaults.go`: preserve the selected workflow's source semantics so a repo default can be fast-pathed without changing explicit selections or frozen in-progress graphs.
- `tools/tillr-drain/drain/workflow_defaults_test.go`: pin the source behavior and restart compatibility.
- Matching packed source through `just pack-sync`.

The regression-test expectation and green fast gate remain item/gate criteria. This task does not infer test quality from prose and does not let a worker self-certify a pass.

**Gates:**

```sh
go -C tools/tillr-drain test ./internal/planner ./drain -run 'FastPath|WorkflowDefault|WorkThenJudge'
go -C tools/tillr-drain test . -run '^TestArchitecture$'
```

**Fence:** Do not alter touch-set selection, audit scheduling, settings, or land. Do not change `work-then-judge@v1` itself. An in-progress frozen graph remains frozen.

**Commit:** `feat(drain): default routine build to single worker`.

**Report:** The selected/source cases, the one-worker graph proof, the explicit-judge preservation proof, and the architecture gate result.

### Task fp-4: Reserve and run one detached code-audit every 10 landed commits

**Independently shippable:** Yes. It introduces a new loop and detached actor without changing item lane capacity or the existing bug-class audit.

**After:** none. It can land before fp-2 or fp-3.

**Seat:** build.

**Settled behavior (do not re-open):** [`D-FP5`](./fast-path-landing-and-batch-code-audit.md#decision-ledger) through [`D-FP7`](./fast-path-landing-and-batch-code-audit.md#decision-ledger).

**Tests first:** Add a strict config fixture and focused scheduler tests that fail until the code-audit exists:

- a new store initializes `last_audited_sha` to current trunk HEAD and does not replay history;
- 9 landings do not reserve; the 10th freezes one target;
- a second `Step` during an active cycle returns `cycle-already-open` or an idle reservation result and launches no second model;
- commits after the frozen target remain for the next interval;
- only verified close advances `last_audited_sha`; timeout/malformed close leaves it unchanged;
- a completed cycle can file at most 5 new findings and retains overflow as audit evidence;
- a duplicate is not filed twice; and
- the detached run consumes neither an ordinary nor express lane.

Run:

```sh
go -C tools/tillr-drain test ./internal/auditsched ./drain -run 'CodeAudit|EveryTen|DetachedAudit'
```

**Change:**

- `config/tillr/loops/code-audit.json` (new): schedule type `threshold`, `every_landings: 10`, a tracked playbook, read-only context, no-change evidence, routing evidence, and a 5-item filing cap.
- `config/tillr/playbooks/code-audit.md` (new): exact immutable-range instructions, bug-only bar, dedupe, `tillr-item` filing, `tillr-audit` close, fresh-session/no-resume rule, and “no lane blocking” constraint.
- `tools/tillr-drain/internal/auditsched/code_audit.go` (new): reserve one audit cycle, snapshot `last_audited_sha` and `target_sha`, count first-parent trunk commits, and distinguish reservation from completion without invoking `RunBugClassAudit`.
- `tools/tillr-drain/internal/auditsched/code_audit_test.go` (new): threshold, concurrency, immutable range, anchor, and failure tests.
- `tools/tillr-drain/drain/post_landing.go`: start the detached audit actor with the existing audit scheduler actor lifecycle, but with a dedicated process/seat adapter that is not included in ordinary or express capacity. Feed landing wakeups to it and log non-blocking errors.
- `tools/tillr-drain/drain/auditsched_test.go`: pin no lane claim, one active actor, non-blocking landing behavior, and fresh-session launch arguments.
- Matching pack/config sources through `just pack-sync`.

The implementation must launch the paid auditor only after the range is durably reserved. The child receives its reserved cycle ID; it never calls audit `start` a second time. A timeout preserves the open/failed cycle according to the existing audit verifier and never advances the anchor.

**Gates:**

```sh
go -C tools/tillr-drain test ./internal/auditsched ./drain -run 'CodeAudit|EveryTen|DetachedAudit'
go -C tools/tillr-drain test . -run '^TestArchitecture$'
uvx vantage-check config/tillr/playbooks/code-audit.md
```

**Fence:** Do not modify `bug-class-audit`, run-efficiency windows, queue lane counts, planner dispatch, or workflow selection. No item is emitted for the audit itself. The auditor files only its findings.

**Commit:** `feat(drain): audit landed code in ten-commit batches`.

**Report:** The 9/10 boundary, concurrent launch proof, range freezing proof, failed-close anchor proof, no-lane-capacity proof, and generated pack files.

### Task fp-5: Regenerate derived files into the gated post-rebase tree

**Independently shippable:** Yes after fp-1 and the planner-independent config contract. It is the only task that executes commands or moves a regenerated landing tree.

**After:** fp-1. It should land after fp-2 when derived-path exclusion is expected to be active; the lander may safely work before fp-2, while the planner simply retains those paths as worker-owned until then.

**Seat:** build; this task is a landing protocol change and may be promoted to `tricky` if the worker finds a semantic hole.

**Settled behavior (do not re-open):** [`D-FP8`](./fast-path-landing-and-batch-code-audit.md#decision-ledger) through [`D-FP12`](./fast-path-landing-and-batch-code-audit.md#decision-ledger).

**Tests first:** Add focused tests under `tools/tillr-land/land/` that use isolated temp repositories and scripts:

- no configured regenerator leaves the existing squash tree byte-for-byte unchanged;
- successful `pack-sync` style generation changes only one configured mirror pattern and the returned tree includes it;
- `statemap gen` style generation is idempotent on the second run;
- a command changing an undeclared source path refuses and publishes nothing;
- timeout and non-zero exit return `regenerator-failed` with no trunk move;
- missing executable is classified as a tooling fault rather than a source conflict;
- a generated output changes the gate-bound `tree_sha`; stale verdict/tree binding refuses publication; and
- retry after a crash either reuses a verified regenerated tree or regenerates deterministically, but never emits two landings.

Run the focused suite and show red:

```sh
go -C tools/tillr-land test ./land -run 'Regenerat|GatedTree'
```

**Change:**

- `tools/tillr-land/land/regenerators.go` (new): load the trusted settings revision, materialize the post-rebase tree in an isolated temporary checkout, run ordered argv commands, enforce timeout, inspect changed paths after each command, refuse source or external writes, run the idempotence check, and return a candidate commit/tree.
- `tools/tillr-land/land/landing.go`: insert regeneration after a clean squash/rebase and before build/final-gate binding. Propagate generated paths and the settings revision in preparation state and invalidate/rebind candidate gate evidence when the tree changes.
- `tools/tillr-land/land/landing_machine.go` or the existing candidate/publication handoff only as required to require `gated_tree == prepared_regenerated_tree` at publication. No new parallel state machine for the hook.
- `tools/tillr-land/land/regenerators_test.go` and `landing_test.go`: cover success, failure, forbidden output, idempotence, retry, and exact-tree publication.
- `.tillr.toml`: add one `[[land.regenerators]]` entry for `just pack-sync` with the four `pack-sync` entries in [Section 6.1 of the design](./fast-path-landing-and-batch-code-audit.md#61-strict-repository-declaration). Add no `statemap` entry until every target command and output pattern is verified in this repository.
- Matching packed `tillr-land` sources through `just pack-sync`.

The command environment is deterministic and non-interactive. It contains the normal repository-local tool path but does not expand shell syntax or receive a worker-controlled `.tillr.toml`; config comes from the trusted trunk checkout settings snapshot. The isolated checkout is disposable and never becomes the main checkout.

**Gates:**

```sh
go -C tools/tillr-land test ./land -run 'Regenerat|GatedTree'
go -C tools/tillr-land test ./land
just pack-sync-check
```

If a focused test proves that the existing `Land` API cannot re-gate a changed tree, stop and report rather than landing generated content under the old verdict. The required API handoff belongs to this task and must preserve exact tree binding.

**Fence:** Do not edit planner files, path claims, workflow selection, audits, or `tools/tillr/settings/`. Do not hand-edit pack mirror output. Do not run regenerators in a worker lane or the owner checkout. A dirty external path is not cleaned or ignored.

**Commit:** `feat(land): regenerate derived files before final gate`.

**Report:** The exact regenerator command, forbidden-output test, idempotence proof, old-verdict invalidation proof, crash/retry proof, pack-sync check, and resulting tracked files.

## Build order and parallelism

- `fp-1` is the only prerequisite for `fp-2` and `fp-5` because all derived-path consumers share its normalized contract.
- `fp-3` and `fp-4` are file-disjoint and may ship in parallel with the chain above.
- `fp-2` is the owner-prioritized scheduling win and should land immediately after `fp-1`.
- `fp-5` may publish regeneration support before `fp-2`; until fp-2 lands, the planner is simply conservative about generated mirrors. After fp-5, the same exact config enables exclusion in fp-2.
- No task changes another task's files. Generated pack mirrors are the corresponding outputs of each task's canonical source, so one task must not hand-merge another task's mirror.

## Ships with

- **Tests:** exact overlap preference and fallback, unknown claims, derived path filtering, workflow default collapse/preservation, 9/10 landing trigger, single-active-cycle reservation, stale-audit anchor, detached lane independence, forbidden generated output, generation idempotence, and gated-tree equality.
- **Config:** strict `[[land.regenerators]]` parsing and this repository's `just pack-sync` declaration; `config/tillr/loops/code-audit.json`; tracked code-audit playbook.
- **Observability:** planner claim source/confidence and skipped path; audit anchor/target/finding receipt; regenerator ID/output/failure details.
- **Architecture:** no `drain/` domain growth, no second config parser, no direct SQLite access from the auditor, no generated tree published outside an exact final-gate binding.
- **Docs:** the design and this plan are the only documents added by the wave. Future consumer reference updates are part of the implementation tasks that expose behavior.

## Don't

- Do not implement a hard `shared-path-held` queue or reinterpret the old `ReasonPathHeld` helper as the requested preference.
- Do not dispatch an audit through the ordinary or express lanes, resume its failed model session, or block landing while it runs.
- Do not collapse explicit `work-then-judge@v1`, `tricky`, `design`, `docs`, or `plan` workflows.
- Do not trust candidate `.tillr.toml` for regenerators or filtered paths.
- Do not run a shell command from a TOML string, write generated output outside declared paths, or accept a generated tree under a pre-regeneration verdict.
- Do not create `tools/tillr/config/`; this tree's strict settings boundary is `tools/tillr/settings/`.

## Stop conditions shared by all tasks

Stop without committing and report if:

- a named path or symbol has moved into a different architectural boundary;
- the task's expected red test is already green for a different reason, or remains green after mutation;
- another task's file is dirty or already contains conflicting work;
- a task needs a gate/config/API outside its file fence;
- a full final gate binds to a different tree than the candidate the lander is preparing; or
- the reviewer discovers that a “soft preference” has become a hold or that a code-audit consumes lane capacity.
