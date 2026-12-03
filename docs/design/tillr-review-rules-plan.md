---
title: "Implementation plan: review rules — rulebook layering, project scope, and plan and design checks"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
depends-on:
  - tillr-review-rules.md
summary: "Seven companion-plan tasks (rj1 through rj4, rj5-design, rj5, and rj6) implementing layered compliance rulebooks, .tillr.toml project-scope routing, multi-policy compliance and review-seat briefs and verdict validators, post-gate parallel reader execution, design-seat sibling design and status alignment, build-seat tool README updates, and the OQ-RJ5-held companion-plan rulebook registration."
---

# Implementation plan: review rules

**Design:** [`tillr-review-rules.md`](./tillr-review-rules.md)
**Design stamped at:** `1671e2c6eda45156b97419589cdeff0800416736`
**Tree surveyed at:** `00d712f48ab7`

**Owner rulings vs. designer decisions.** Only [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1) through [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4) (recorded verbatim in `c92f06c1` on 2026-11-20), together with the inherited owner rulings in [`tillr-diff-review.md`](./tillr-diff-review.md#decision-ledger) (`D-DR1`, `D-DR2`, [`OQ-DR1`](./tillr-diff-review.md#OQ-DR1), [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2)) and [`tillr-design-document-check.md`](./tillr-design-document-check.md#decision-ledger) (`D-DP1`, `D-DP2`, `D-DP13`, [`OQ-DP1`](./tillr-design-document-check.md#OQ-DP1) through [`OQ-DP4`](./tillr-design-document-check.md#OQ-DP4)), are owner rulings. Every concrete mechanism in [`D-RJ1`](./tillr-review-rules.md#D-RJ1) through [`D-RJ6`](./tillr-review-rules.md#D-RJ6) and every task boundary (`rj1` through `rj4`, `rj5-design`, `rj5`, and `rj6`), seat assignment, workflow choice, package layout, `.tillr.toml` and TOML rulebook schema, JSON verdict contract, dependency edge, verification command, and criterion in this companion plan is a **designer's decision that the owner may overturn**.

**Per-task question holds.** Under [per-step question holds](../reference/tillr-per-step-question-holds.md) (`1a233b0d`, `c3aa9b2a`), tasks `rj1` through `rj4` have landed (`7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`), tasks `rj5-design` and `rj5` depend only on settled rulings and carry `Waits on questions: none`, and task `rj6` (`implementation-plan-style` rulebook registration) waits on [`docs/design/tillr-review-rules.md#OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) because that open question chooses whether the rulebook ships embedded in tillr or lives in the consuming repository. No new owner-only choice is raised by splitting the fifth slice across `design` and `build`; [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) remains the sole open numbered owner question.

---

## Ground truth on HEAD

1. **Landed state of `rj1` through `rj4` and module READMEs (`00d712f48ab7`, checked 2026-11-30).** Slices `rj1` (`7324c8b2`, `tools/tillr/settings`, `tools/tillr/reviewrules`, `SeatCompliance` in `tools/tillr-item/item/seat.go`, and `tools/tillr-cli/doctor.go`), `rj2` (`6c788339`, `tools/tillr/reviewrules/rules/design-document-style.toml`, `reference-document-style.toml`, `config/tillr/compliance/repo-pack-and-scope-rules.toml`, and `config/tillr/backend-policy.json`), `rj3` (`850ea0dd`, `tools/tillr-drain/internal/reviewcheck`), and `rj4` (`ff8c177d`, `tools/tillr-drain/internal/postgatereview` and post-gate routing in `tools/tillr-drain/drain/`) are all on `HEAD`. [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) already carries [Post-gate review readers](../../tools/tillr-drain/README.md#post-gate-review-readers) naming `[review] compliance_dir`, whereas `[review] in_scope` and `out_of_scope` in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md), `[review]` and compliance-rulebook validation in [`tools/tillr-cli/README.md`](../../tools/tillr-cli/README.md), and the sibling design and status-table updates remain unbuilt.
2. **Standalone `tillr` repository vs. multi-project repositories.** Tillr lives in its own repository (`tools/tillr*`, `tools/gate`, `tools/observatory`, `config/tillr/`, `yolo-packs/tillr/`, `.agents/skills/`, [`AGENTS.md`](../../AGENTS.md), `docs/`) while also running against multi-project repositories such as the owner's dotfiles repository ([`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). Project landing-review scope lives in `.tillr.toml` (`[review] in_scope` and `out_of_scope`, [`D-RJ6`](./tillr-review-rules.md#D-RJ6)), defaulting to in-scope when `in_scope` is omitted so standalone repositories need no boilerplate while multi-project repositories list their in-scope project prefixes.
3. **Conflict-answer checking and per-step question holds.** `51f6fa8a` landed `config/tillr/workflows/conflict-answer@v1.json` and `tools/tillr-drain/internal/conflictcheck/`, which run a post-commit `review`-seat `check` stage on `conflict-design` answers and compute wording-independent repeat keys. `1a233b0d` and `c3aa9b2a` landed companion-plan sync (`tools/tillr-item/item/companion_plan.go`, `companion_sync.go`) for designs with open questions, and `7d6b63fd` retired per-item `allowed_paths` fences across synced items.
4. **Verified builder `definition` obstacle and `conflict-design` `tooling` report on `Task rj5` (`00d712f48ab7`, checked 2026-11-30).** Both reports hold against the tree:
   - **Why `Task rj5` contradicted the worker brief (`D-DP2`):** `DesignDocumentRule` and `carriesDesignDocumentRule` in `tools/tillr-drain/drain/stage.go` (and `plain_stage.go`, landed in `1f5ca881` to enforce owner ruling `D-DP2` in [`tillr-design-document-check.md`](./tillr-design-document-check.md#decision-ledger)) inject *"Only an item's designer changes a design document: when the change needs a design document edited, do not make the edit; end with an obstacle that names the document and the edit needed, so the design seat makes it."* into briefs for seats `build`, `edit`, `docs`, and `test-write` (`carriesDesignDocumentRule("design") == false`). Declaring `Task rj5` with `- **Seat:** build` and `- **Workflow:** planned-build@v1` while requiring edits to live design documents under `docs/design/` contradicted that rule.
   - **Why `conflict-design` could not settle or re-seat `item-tillr-review-rules-rj5` in place:**
     - `designBlockAnswer` (`tools/tillr-drain/drain/design_answer.go`) calls `item.DefinitionBlockExists` (`tools/tillr-item/item/body.go`), which calls `parseItemBlocks` and checks only `tillr: item` HTML directive comments rather than `### Task` headings in companion plans, rejecting a committed companion-plan answer as `designBlockRemoved`.
     - `syncAnswerBlock` (`tools/tillr-drain/drain/blocked.go`) runs `item.Sync` with `Partial: true` and `Roadmaps: nil`, which skips `planCompanionPlans` in `planSync` (`tools/tillr-item/item/sync.go`) and fails with `answerDefinitionError` (`"does not declare item"`).
     - `blockConflictPaths` (`tools/tillr-drain/drain/stage.go`) matches `docs/[A-Za-z0-9._/-]+\.md` in `c.Text`, omitting bare sibling filenames from `FenceFile`.
     - `recordWorkflowSelection` (`tools/tillr-drain/drain/workflow_defaults.go`) pins `(item_id, workflow, source, graph)` in `workflow_selections` on first dispatch (`ON CONFLICT(item_id) DO UPDATE` updates only `judge_graph` and `judge_attempt`), so changing `Seat:` or `Workflow:` on `Task rj5` alone would still run `item-tillr-review-rules-rj5`'s `work` node on seat `build` under `planned-build@v1` and `DesignDocumentRule`.

---

## Map and traps

- **`TestArchitecture` in `tools/tillr-drain/architecture_test.go`:**
  - `drainAllowlist` freezes non-test `.go` filenames in `tools/tillr-drain/drain/`. Put shared rulebook loading and path/frontmatter routing in `tools/tillr/reviewrules` (inside the existing `tools/tillr` module — do **not** add a new `go.mod`, which `tools/gate/go_module_inventory.go` checks), and put pure review brief builders, strict JSON verdict validators, and repeat-key helpers in `tools/tillr-drain/internal/reviewcheck` with a `doc.go` declaring `// tillr-arch: layer=3 imports=...` (integer layer required; check with `go -C tools/tillr-drain test . -run '^TestArchitecture$'`).
  - Only `*_bridge.go` or `*_aliases.go` files of at most 10 lines with zero control-flow tokens may be added to `tools/tillr-drain/drain/`; wire loop integration inside existing allowlisted files (`judge.go`, `judge_landing.go`, `loop.go`, `workflow_exit_record.go`, `settings_reload.go`).
  - Keep `struct Loop` in `tools/tillr-drain/drain/loop.go` within `maxLoopFields = 159` and `maxLoopMutexes = 26`.
- **Hermetic `go test` and `TestMain` cleanup:**
  - `vantage.RunIndexCommand` refuses default `uvx` under `go test`; tests that need question-index state must pass `vantage.ParseIndex` or an injected command.
  - Never combine `defer os.RemoveAll(dir)` with `os.Exit(...)` in the same function (`tests/tillr-testmain_test.go` enforces `unsafeExit`).
- **Design-seat split (`D-DP2`) and companion-plan `BlockConflict` / `workflow_selections` state:**
  - All design-document edits (the sibling designs named in [Section 10 of `tillr-review-rules.md`](./tillr-review-rules.md#10-amendments-owed), [`tillr-review-rules.md`](./tillr-review-rules.md) itself, its blob-stamp refresh in this plan, and [`docs/tillr/design-status.md`](../tillr/design-status.md) whose rows track each design's status paragraph in the same commit) belong to `Task rj5-design` (`item-tillr-review-rules-rj5-design`, `- **Seat:** design`, `- **Workflow:** scouted-design@v1`), which creates a fresh item with no prior `workflow_selections` row or `BlockConflict` hold and omits `DesignDocumentRule`. When `Task rj5-design` updates [`tillr-review-rules.md`](./tillr-review-rules.md), it refreshes `**Design stamped at:**` here to `git hash-object docs/design/tillr-review-rules.md` without modifying `## Tasks` ([`D-RJ5`](./tillr-review-rules.md#D-RJ5)).
  - `Task rj5` (`item-tillr-review-rules-rj5`) keeps `- **Seat:** build` and `- **Workflow:** planned-build@v1` (matching its pinned `workflow_selections` row), adds `After: rj4, rj5-design`, and narrows its criteria to [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md), [`tools/tillr-cli/README.md`](../../tools/tillr-cli/README.md), and `just pack-sync`. Because attempt 1 stopped before any criterion verdict was recorded (`judgedCriterion == ""` in `tools/tillr-item/item/companion_sync.go`), full `tillr item sync` updates its stored criteria and `BlockedBy` edges in place while preserving its stored `blocked` state; releasing its existing `BlockConflict` owner hold requires either `tillr drain retry --item item-tillr-review-rules-rj5` once synced or landing companion-plan `BlockConflict` settlement across `designBlockAnswer`, `syncAnswerBlock`, and `blockConflictPaths`.
- **Documentation, formatting, and pack sync:**
  - `CheckNoFlagTable` in `tools/tillr/tillrdocs/tillrdocs.go` forbids markdown flag tables and indented `- \`--flag\`` lists in `README.md` and `SKILL.md` files; describe CLI flags only via `--help` output or prose sentences, whereas `.tillr.toml` keys and TOML rulebook fields are configuration rather than CLI flags.
  - Stage new files (`git add`) before running `just format` so staged-file formatters see them, and run `just pack-sync` whenever `tools/tillr*` or `config/tillr/workflows/*` changes. Never run whole test suites or `just done`.

---

## Tasks

### Task rj1: Rulebook loader, project-scope settings, and artifact-class router

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./settings ./reviewrules -run 'TestReview'` and `go -C tools/tillr-item test ./item -run 'TestValidSeatName'` and `go -C tools/tillr-cli test . -run 'TestDoctorReview'`
- **Criteria:**
  - **c1:** `tools/tillr/settings` (`settings.go`) parses an optional `[review]` table in `.tillr.toml` with `in_scope` (repo-relative path globs/prefixes; omitted means non-exempt paths default to in-scope, while non-empty restricts landing review to matching trees per [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) and [`D-RJ6`](./tillr-review-rules.md#D-RJ6)), `out_of_scope` (explicit exclusions), and `compliance_dir` (defaulting to `config/tillr/compliance`), rejecting `..` escapes, `.git`, absolute paths, and malformed globs while preserving forward-compatible unknown-key handling where existing callers require it.
  - **c2:** `tools/tillr/reviewrules` defines the TOML `Rulebook` schema (`id`, `summary`, `include`, `exclude`, `stages`, `sources`, `repair_actor`, and `rules`) and `LoadLayered(root, complianceDir)`, combining embedded built-in rulebooks with optional repository-owned `<root>/<complianceDir>/*.toml` files ([`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1), [`D-RJ6`](./tillr-review-rules.md#D-RJ6)), allowing an explicit repository override or new policy while rejecting malformed TOML or missing repository rulebook source paths.
  - **c3:** `reviewrules.ClassifyCandidate` implements the precedence-ordered routing matrix ([`D-RJ1`](./tillr-review-rules.md#D-RJ1), [`D-RJ2`](./tillr-review-rules.md#D-RJ2), [`D-RJ5`](./tillr-review-rules.md#D-RJ5), [`D-RJ6`](./tillr-review-rules.md#D-RJ6), [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1) through [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)) across `early_cut` and `final_merge`: it excludes `docs/design/*-plan.md` and `**/roadmap.md` from `design-document-style`, collects all matched rulebooks for a single compliance run, evaluates project scope for `final_merge` landing review (recording whether program/test paths changed for [`D-RJ3`](./tillr-review-rules.md#D-RJ3)), triggers companion-plan readiness review only when `docs/design/*-plan.md` enters `stage: DECIDED` or changes `## Tasks` at `stage: DECIDED` (skipping `SKETCH` drafts and `**Design stamped at:**`-only refreshes), and triggers the live-design fact audit unless a passing `conflict-answer@v1` `check` artifact is already bound to `head_sha`.
  - **c4:** `tools/tillr-item/item/seat.go` adds `SeatCompliance = "compliance"`, `tools/tillr-cli/doctor.go` validates `[review]` and any `<root>/<complianceDir>/*.toml` rulebooks, `just pack-sync` keeps `yolo-packs/tillr/` synced, and targeted `TestReview*` and `TestDoctorReview*` unit tests pass.

### Task rj2: Shipped design and reference rulebooks plus repository pack-and-scope rulebook

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rj1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./reviewrules -run 'TestShippedAndRepoRulebooks'` and `go -C tools/tillr-cli test . -run 'TestDoctorReview'`
- **Criteria:**
  - **c1:** `tools/tillr/reviewrules/rules/` embeds `design-document-style.toml` (matching live-proposal `docs/**/*.md` while excluding `docs/design/*-plan.md` and `**/roadmap.md` per [`D-RJ1`](./tillr-review-rules.md#D-RJ1), referencing `design-doc`, `vantage-docs`, and `tillr-prose-style` rules with `repair_actor = "designer"`) and `reference-document-style.toml` (matching `docs/reference/**/*.md` and `docs/**/*.md` with `stage: CURRENT` excluding `**/roadmap.md` per [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1), checking current-truth rules without tree search).
  - **c2:** `config/tillr/compliance/repo-pack-and-scope-rules.toml` declares this repository's owned pack-and-scope policy ([`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1)) matching `AGENTS.md`, `.tillr.toml`, `config/tillr/**`, `.agents/skills/**`, and `yolo-packs/**` against `AGENTS.md` file-level rules, and `config/tillr/backend-policy.json` includes `compliance` alongside `review` in its example seat map.
  - **c3:** `tools/tillr/reviewrules/testdata/` carries standing clean and faulted specimens for `design-document-style`, `reference-document-style`, and `repo-pack-and-scope-rules`, and `TestShippedAndRepoRulebooks` verifies rulebook loading against the repository root, companion-plan exclusion from `design-document-style`, and multi-policy bundling on mixed commits; `just pack-sync` leaves `yolo-packs/tillr/` clean.

### Task rj3: Multi-policy compliance and review-seat briefs, verdict validators, and repeat keys

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rj1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/reviewcheck -run 'TestReviewCheck'` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/reviewcheck` (with a valid integer `// tillr-arch:` header in `doc.go` passing `TestArchitecture`) builds a single multi-policy `compliance`-seat prompt bundling all matched `reviewrules.Rulebook` definitions, changed file contents, and `base..head` diffs ([`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1)), validates strict JSON compliance verdicts requiring a word-for-word rule quote and offending line per finding, and computes the deterministic compliance repeat key `(policy, heading, file, place)`.
  - **c2:** `internal/reviewcheck` builds the three `review`-seat prompts and strict JSON verdict validators: in-scope landing review with the explicit [`D-RJ3`](./tillr-review-rules.md#D-RJ3) rule exempting configuration, pack, skill, and prose paths from `missing-test` unless program behavior changed or a criterion requires a test (auto-filtering or rejecting `missing-test` findings on exempt paths when no criterion asks for a test); companion-plan readiness review ([`OQ-RJ3`](./tillr-review-rules.md#OQ-RJ3), [`D-RJ5`](./tillr-review-rules.md#D-RJ5)) checking `stage: DECIDED` tasks against settled `<topic>.md` sections and open `OQ-*` `Waits on questions` holds; and live-design fact-and-ledger audit ([`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4)) restricted to closed falsifiable categories (`missing-path-or-symbol`, `falsified-search-claim`, `stale-built-status`, `unacknowledged-ledger-contradiction`) with subjective critique forbidden.
  - **c3:** `internal/reviewcheck` implements deterministic wording-independent repeat keys across landing review, plan readiness review, and design fact audit, plus the [`D-RJ4`](./tillr-review-rules.md#D-RJ4) combined-return formatter that merges simultaneous compliance and `review`-seat objections sorted by file when one writer repairs both (or separates designer vs. worker repair batches) and detects any identical repeat against prior recorded keys for [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2) owner stop.

### Task rj4: Post-gate parallel reader execution, worktree hygiene, and repeat-stop wiring in tillr-drain

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rj2, rj3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestPostGateReviewRouting'` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** After a passed gate at both early design/cut commits and final merges (`tools/tillr-drain/drain/loop.go`, `judge.go`, `judge_landing.go`, `workflow_exit_record.go`), the loop runs `reviewrules.ClassifyCandidate` deterministically, skipping empty diffs, automatic reverts, and mechanical companion-plan stamp refreshes (`refreshUnchangedCompanionPlanStamps`), and recognizing a passing `conflict-answer@v1` `check` artifact on `head_sha` so `review` does not run twice ([`D-RJ5`](./tillr-review-rules.md#D-RJ5), [`D-RJ6`](./tillr-review-rules.md#D-RJ6)).
  - **c2:** Triggered `compliance`-seat and `review`-seat runs execute concurrently as read-only sessions against the gated candidate `head_sha` ([`D-RJ2`](./tillr-review-rules.md#D-RJ2)); if any reader moves `HEAD` or dirties the worktree, the loop restores the gated `head_sha` cleanly, discards the tainted verdict, retries once in a fresh session, and holds on `ReasonJudgeUnreadable` if a second run is malformed or dirty, recording review events to the store exclusively from the loop.
  - **c3:** Clean verdicts advance to landing; first or changed objections return in one joined warm-session turn per [`D-RJ4`](./tillr-review-rules.md#D-RJ4) (or stage designer repair before worker return when repair actors differ); any identical repeat key stops immediately under owner attention with both the objection and writer response preserved ([`OQ-DR2`](./tillr-diff-review.md#OQ-DR2)); `.tillr.toml` `[review]` and `<root>/config/tillr/compliance/` reload on trunk landings in `settings_reload.go`; `TestArchitecture` (`drainAllowlist`, `maxLoopFields`, `maxLoopMutexes`), `just pack-sync`, and `TestPostGateReviewRouting` pass.

### Task rj5-design: Align sibling design documents, review-rules ledger, and design-status table with settled review rules

- **Seat:** design
- **Workflow:** scouted-design@v1
- **After:** rj4
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/tillr-review-rules.md docs/design/tillr-review-rules-plan.md docs/design/tillr-diff-review.md docs/design/tillr-design-document-check.md docs/design/tillr-queue-mirrors-designs.md docs/reference/tillr-per-step-question-holds.md docs/design/tillr-early-design-landing.md docs/tillr/design-status.md`
- **Criteria:**
  - **c1:** Update [`docs/design/tillr-design-document-check.md`](./tillr-design-document-check.md), [`docs/design/tillr-diff-review.md`](./tillr-diff-review.md), [`docs/design/tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md), [`docs/reference/tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md), and [`docs/design/tillr-early-design-landing.md`](./tillr-early-design-landing.md) per [Section 10 of `tillr-review-rules.md`](./tillr-review-rules.md#10-amendments-owed) (companion-plan exclusion from `design-document-style` under [`D-RJ1`](./tillr-review-rules.md#D-RJ1), multi-rulebook layered compliance runs under [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1) and [`D-RJ6`](./tillr-review-rules.md#D-RJ6) plus repeated-objection alignment with [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), project-scoped landing review under [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) and [`D-RJ6`](./tillr-review-rules.md#D-RJ6), `DECIDED` companion-plan readiness review under [`OQ-RJ3`](./tillr-review-rules.md#OQ-RJ3) and [`D-RJ5`](./tillr-review-rules.md#D-RJ5), and live-design fact-and-ledger audit under [`OQ-RJ4`](./tillr-review-rules.md#OQ-RJ4) and [`D-RJ6`](./tillr-review-rules.md#D-RJ6)), keeping owner rulings strictly distinct from designer decisions.
  - **c2:** Update the prose status and `Built` cells in [`docs/design/tillr-review-rules.md`](./tillr-review-rules.md) and the corresponding status rows in [`docs/tillr/design-status.md`](../tillr/design-status.md) for the landed `rj1` through `rj4` slices while keeping [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) open, and refresh `**Design stamped at:**` in [`docs/design/tillr-review-rules-plan.md`](./tillr-review-rules-plan.md) to match `git hash-object docs/design/tillr-review-rules.md`.

### Task rj5: Document review scope and layered compliance rulebooks in tool READMEs

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rj4, rj5-design
- **Waits on questions:** none
- **Verify:** `uvx vantage-check tools/tillr-drain/README.md tools/tillr-cli/README.md` and `go -C tools/tillr test ./tillrdocs ./packsync -run 'Test'`
- **Criteria:**
  - **c1:** Document `[review]` in `.tillr.toml` (`in_scope`, `out_of_scope` including the in-scope default when `in_scope` is omitted, and `compliance_dir`) alongside layered `<root>/config/tillr/compliance/*.toml` rulebooks in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) (extending [Post-gate review readers](../../tools/tillr-drain/README.md#post-gate-review-readers)) and [`tools/tillr-cli/README.md`](../../tools/tillr-cli/README.md) (extending the `doctor` check description) without introducing Markdown flag tables or indented flag lists (`CheckNoFlagTable` in `tools/tillr/tillrdocs`).
  - **c2:** Run `just pack-sync` so `yolo-packs/tillr/` mirrors the updated [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`tools/tillr-cli/README.md`](../../tools/tillr-cli/README.md) files without drift.

### Task rj6: Register the companion-plan compliance rulebook in its chosen home

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rj2, rj4
- **Creates:** `tools/tillr/reviewrules/rules/implementation-plan-style.toml`, `config/tillr/compliance/implementation-plan-style.toml`
- **Waits on questions:**
  - [`docs/design/tillr-review-rules.md#OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) — decides whether `implementation-plan-style.toml` ships embedded in `tools/tillr/reviewrules/rules/` or lives as a repository-owned rulebook in `config/tillr/compliance/implementation-plan-style.toml`
- **Verify:** `go -C tools/tillr test ./reviewrules -run 'TestImplementationPlanRulebook'` and `uvx vantage-check docs/design/tillr-review-rules.md`
- **Criteria:**
  - **c1:** Place `implementation-plan-style.toml` in `tools/tillr/reviewrules/rules/implementation-plan-style.toml` if [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) selects Option A or in `config/tillr/compliance/implementation-plan-style.toml` if [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) selects Option B, matching `docs/design/*-plan.md` against `implementation-plan`, `tillr-prose-style`, and the `## Tasks` grammar (checking required frontmatter and `**Design stamped at:**` header, task metadata bullets, `Waits on questions` formatting, absence of human `OQ-*` directives, and absence of bare line-number or scratch citations).
  - **c2:** Add standing clean and faulted companion-plan specimens under `tools/tillr/reviewrules/testdata/` and `TestImplementationPlanRulebook` proving `ClassifyCandidate` routes `docs/design/*-plan.md` to `implementation-plan-style` and never to `design-document-style`.
  - **c3:** Update the `Built` status of [`OQ-RJ1`](./tillr-review-rules.md#OQ-RJ1) and [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) in [`docs/design/tillr-review-rules.md`](./tillr-review-rules.md#decision-ledger) (promoting [`tillr-review-rules.md`](./tillr-review-rules.md) to `status: implemented, stage: BUILT` once [`OQ-RJ5`](./tillr-review-rules.md#OQ-RJ5) is settled and `rj1` through `rj6` are built) and run `just pack-sync` if `tools/tillr` changed.
