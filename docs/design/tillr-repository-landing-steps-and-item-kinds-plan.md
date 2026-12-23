---
title: "How a Git-landing repository declares its own landing steps and item kinds - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-repository-landing-steps-and-item-kinds.md
summary: "Three-task plan for OQ-RL1 Option E: declare build, idea, and design in the tracked repository charter; finish the one-time legacy-kind migration and remove active prefix policy from typed rows; then verify and graduate the design. The plan deliberately does not implement the deferred D-RL2/D-RL3 custom landing-step protocol."
vantage:
  status-chip: true
---

# How a Git-landing repository declares its own landing steps and item kinds - implementation plan

**Design:** [`tillr-repository-landing-steps-and-item-kinds.md`](./tillr-repository-landing-steps-and-item-kinds.md)
**Design stamped at:** `44b73f55960b8056bc7e06fd0e11a88d0f8db4c1`

**Provenance:** [`OQ-RL1`](./tillr-repository-landing-steps-and-item-kinds.md#OQ-RL1) settled Option E on 2026-12-02: declare repository item kinds in optional `config/tillr/charter.json` and delete repository-specific fork behavior, without adopting the speculative custom landing-step protocol in [`D-RL2`](./tillr-repository-landing-steps-and-item-kinds.md#D-RL2) and [`D-RL3`](./tillr-repository-landing-steps-and-item-kinds.md#D-RL3). The current tree already contains `items.kind`, the shared per-kind charter shape, trunk-only charter sync with `charter-sync-failed`, kind-derived dispatch and candidate-check execution, and the dead legacy fork production paths are absent. This plan therefore completes the repository declaration, the durable legacy-row boundary, and graduation rather than rebuilding landed foundations.

All tasks have `Waits on questions: none`. `rl1 -> rl2 -> rl3` is sequential: the repository must first land a valid declaration and checker, then existing rows can be classified against that declaration, and only then can the end-to-end Option E boundary be verified and the design graduate.

## Shared repository and architecture constraints

1. **Trunk-only authority (`D-RL1`).** `tillr item sync` and the drain may consume `config/tillr/charter.json` only from the configured committed trunk ref. A worktree copy is not executable policy before its change lands. A malformed or occupied-state-incompatible declaration preserves the prior stored definition and exposes `charter-sync-failed` rather than dispatching under stale rules. The plan preserves the current configured-ref support; it does not add an assumption that the ref must be named `main`.
2. **Option E scope.** No task adds `landing_steps`, `prepare`, `step-plan`, `ref_updates`, `companion_files`, `after-land`, or a secondary staging-target hook. Historical event fields may remain inert compatibility data, but no active fork, pin, cache, or secondary-target implementation is restored.
3. **Compatibility and migration authority.** A fresh store with no tracked charter keeps the embedded `git-lean` behavior and its untyped rows. Once a valid tracked charter declaring kinds is active, the first successful item sync is the write boundary for classifying legacy `kind == ''` rows: persist a compatibility classification once, atomically with that sync's charter-acceptance transaction, and never infer a kind for a non-empty value. A malformed or occupied-state-incompatible charter leaves both the stored definition and all legacy kinds unchanged. If the configured trunk ref has no tracked charter at that sync, the migration writes nothing. Until the write boundary runs, read-side fallbacks may preserve legacy behavior only for `kind == ''`.
4. **Drain architecture.** A task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$' -timeout 60s`; keep new helpers below `tools/tillr-drain/internal/`, add no domain `.go` file directly in `drain/`, and add no field or mutex to `struct Loop`.
5. **Mirrors and focused checks.** Every task that changes `tools/tillr*` runs `just format` and `just pack-sync` in the same commit. Verification uses named package tests with `-run` and explicit `-timeout`; whole-module and whole-gate suites remain for the landing gate.

## Tasks

### Task rl1: Ship the tracked Git-lean kind declaration and pre-merge charter check

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition ./watch -run 'Kind|Charter|Definition|Lint' -timeout 60s && go -C tools/tillr-item test ./item -run 'SyncCharter|Kind|Idea' -timeout 60s && go -C tools/tillr-drain test . -run '^TestArchitecture$' -timeout 60s && go -C tools/tillr-drain test ./drain -run 'CharterKind|CharterSync|CandidateCheck|IdeaCandidate' -timeout 60s && tools/gate/repo-gate charter && just format && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `config/tillr/charter.json` is a strict `version: 1` declaration derived from the shipped `config/tillr/charters/git-lean/definition.json`, with `default_kind: "build"` and declared `build`, `idea`, and `design` kinds. `idea` selects the design seat, express eligibility, a declared `candidate_check` argv, and `allows_resolved_elsewhere: true`; `design` selects the design seat and `scouted-design@v1`; `build` inherits ordinary Git-lean trunk behavior. The declaration keeps the current Git-lean lifecycle, prerequisites, hooks, and retention compatible with occupied items in this repository.
  - **c2:** The repository-owned idea `candidate_check` face behind the declaration preserves the existing saved-words byte check and "new item block carries `from=<idea>`" outcome check. Against the pinned base/head trees it returns exit `0` for a permitted candidate, exit `1` with the existing named refusal (`words-missing`, `words-altered`, or `idea-no-outcome`), and exit `2+` for a machinery fault. The hardcoded validation remains only as a compatibility path for stores whose active definition declares no kinds; it is not called when the tracked declaration supplies `idea.candidate_check`.
  - **c3:** A fast `charter` gate declaration and validator check candidate `config/tillr/charter.json` content and every referenced program/workflow before merge. It rejects malformed JSON, unknown keys, invalid kind names, bad or escaping `candidate_check` argv, an unknown `default_kind`, an unknown workflow, occupied-state-incompatible fixtures, and a declaration that cannot coexist with the shipped Git-lean lifecycle; its reads include the charter, definition and validation code, and the referenced workflow declarations.
  - **c4:** Focused tests prove that an uncommitted worktree declaration is ignored, a committed valid declaration syncs into `store.definition`, a malformed or occupied-state-incompatible declaration preserves the old digest and exposes `charter-sync-failed`, and the tracked declaration yields the expected `build` / `idea` / `design` dispatch defaults from a configured trunk ref. `just format` and `just pack-sync` leave no generated drift.

### Task rl2: Persist legacy kinds and make declared kinds authoritative

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rl1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Apply|Kind|SyncCharter|SyncDesign|Idea|Lifecycle' -timeout 60s && go -C tools/tillr-drain test . -run '^TestArchitecture$' -timeout 60s && go -C tools/tillr-drain test ./drain ./internal/planner -run 'CharterKind|CandidateCheck|Idea|MissingCandidate|WorkflowDefault|Express|DesignItem' -timeout 60s && just format && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Every intake that creates a first-class item stamps a kind from the active declaration: saved ideas use `idea`, mirrored design rows use `design`, and ordinary document-block, filed-request, repair, split, and direct-apply creation use `default_kind` (`build` in this repository). When `default_kind` is absent or the active definition declares no kinds, existing compatibility behavior remains unchanged; intake never invents an undeclared kind.
  - **c2:** On the first successful `tillr item sync` after a valid multi-kind tracked charter becomes active, the same transaction that accepts the declaration and satisfies all occupied-state checks classifies only legacy rows whose `kind == ''`: canonical saved-idea intake and design-mirror intake retain their behavior as `idea` and `design`, and every other untyped row receives the declaration's `default_kind`. A rejected charter rolls back the definition update and every tentative legacy classification. When the configured trunk ref has no tracked charter at that sync, the migration writes nothing. A non-empty kind is immutable and is never inferred again from ID prefix, intake table, filename, or default. A repeat-sync test changes the inference inputs and proves the persisted kind is unchanged, and a failed-charter test proves no legacy row changed.
  - **c3:** Production scheduling and candidate settlement use `items.kind` for lifecycle, seat/workflow defaults, express eligibility, candidate checks, and `allows_resolved_elsewhere`. Prefix and intake-source checks remain only to generate conventional IDs or to classify the `kind == ''` migration boundary; a deliberately misleading `item-idea-*` row with non-empty `build` and an `item-design-*` row with non-empty `idea` prove names do not override policy.
  - **c4:** A no-commit candidate reaches `resolved-elsewhere` only for a declared kind whose lifecycle allows it and whose declared candidate check passes. `build`, undeclared kinds, and missing/failed checks keep the existing hold or refusal behavior. The candidate-check argv is taken from the stored definition synchronized from the configured trunk ref, never from the candidate worktree, and tests cover typed rows, legacy untyped rows, explicit seat/workflow/express overrides, and repeat sync; architecture, formatting, and pack sync pass.

### Task rl3: Verify Option E and graduate the design

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rl2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition ./watch -run 'Kind|Definition|Charter|Lint' -timeout 60s && go -C tools/tillr-item test ./item -run 'SyncCharter|Kind|Idea' -timeout 60s && go -C tools/tillr-drain test . -run '^TestArchitecture$' -timeout 60s && go -C tools/tillr-drain test ./drain -run 'CharterKind|CandidateCheck|IdeaCandidate|MissingCandidate' -timeout 60s && tools/gate/repo-gate charter && uvx vantage-check docs/design/tillr-repository-landing-steps-and-item-kinds.md docs/design/tillr-repository-landing-steps-and-item-kinds-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** A clean fixture repository with `config/tillr/charter.json` committed on its configured trunk ref syncs the charter once, classifies existing legacy idea/design/build rows at the sync boundary, dispatches one idea and one ordinary build with the declared defaults, and leaves the gate and ordinary landing path unchanged. The same assertions pass with a configured trunk branch whose name is not `main`, and repeat sync does not re-infer a persisted kind.
  - **c2:** Production `tools/` contains no active `fork_rebase`, `fork_pin`, `fork_cache`, `forkgate`, `held_fork`, `PatchRef`, `ForkPinCommit`, `pi-forks`, or `fork-pins` dependency. Remaining fixture or historical-event strings, if any, are explicitly read-only compatibility coverage and are not called by staging, gate, or landing paths.
  - **c3:** Documentation reports what Option E built: repository kinds live in the optional tracked charter, sync reads only the configured committed trunk ref, persisted kinds are authoritative, and custom landing-step and secondary-target protocols remain intentionally unbuilt. [`tillr-repository-landing-steps-and-item-kinds.md`](./tillr-repository-landing-steps-and-item-kinds.md) and this plan become `status: implemented`, `stage: BUILT`; the design's stale "companion plan is absent" text, relocated-roadmap links, and links to deleted fork implementation files are reconciled for the built state. `**Design stamped at:**` is refreshed to the final pre-graduation design commit without claiming D-RL2/D-RL3 were built.
  - **c4:** The targeted commands above pass, Vantage reports both documents clean, and pack sync reports no drift. This task uses the existing `planned-build@v1` workflow for the write-and-verification cycle; no new `planned-verify` workflow is presumed.
