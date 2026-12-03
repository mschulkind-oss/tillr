---
title: "In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing — companion build plan"
status: accepted
stage: DECIDED
created: 2026-12-03
updated: 2026-12-03
tags:
  - tillr
  - item
  - drain
  - sync
  - design
  - vantage
  - ephemeral-store
  - plan
depends-on:
  - design-audit-tracking-for-ephemeral-store.md
planning-actions: none
summary: "Four single-commit build tasks (da1 through da4) implementing the canonical design-audit frontmatter reader/writer, sync state machine and tillr item stamp-audit CLI, strict allowlist-or-stage non-design folder routing, and mechanical tillr-drain stamping."
vantage:
  status-chip: true
---

# In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing — companion build plan

**Design:** [`design-audit-tracking-for-ephemeral-store.md`](./design-audit-tracking-for-ephemeral-store.md) | **Design stamped at:** `69b85e1437f1b42fb6e369959f529628ede7b16e`

[`R-DA1`](./design-audit-tracking-for-ephemeral-store.md#11-the-owners-ruling-r-da1) records the owner's 2026-12-02 ruling; [`D-DA1`](./design-audit-tracking-for-ephemeral-store.md#2-the-in-doc-design-audit-stamp-d-da1) through [`D-DA5`](./design-audit-tracking-for-ephemeral-store.md#5-tightening-non-design-folder-routing-in-collectrouteddesigns-d-da5) and the task boundaries below are the designer's decisions, which the owner may overturn. There are zero open questions blocking `da1` through `da4`.

## Standing build rules

- **Drain architecture (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Tasks touching `tools/tillr-drain` (`da4`) must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Add no new domain `.go` file to `tools/tillr-drain/drain/`; place new drain domain logic in [`tools/tillr-drain/internal/designsettle/`](../../tools/tillr-drain/internal/designsettle/), keep any forwarding wrappers in [`tools/tillr-drain/drain/designsettle_bridge.go`](../../tools/tillr-drain/drain/designsettle_bridge.go) to at most 10 lines, and add zero new fields or mutexes to `struct Loop`.
- **Format and pack mirror:** Stage new files, run `just format`, and whenever touching `tools/tillr*` run `just pack-sync` and commit the `yolo-packs/tillr/` mirror in the same commit.
- **Documentation checks:** When adding `tillr item stamp-audit`, update [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) (without adding flag tables or indented `--flag` option lists) and verify with `go -C tools/tillr test ./tillrdocs && go -C tools/tillr run ./cmd/tillr-docs-check`.
- **Hermetic tests:** Never invoke real `uvx` inside `go test`; inject `vantage.Preloaded` / `vantage.ParseIndex` or stub `QuestionsCmd`.

## Tasks

### Task da1: Canonical design-audit reader, evaluator, and writer

Implement the pure `design-audit` frontmatter canonicalizer, evaluator, and writer in [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go) (and re-export via [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) where needed) per [`D-DA1`](./design-audit-tracking-for-ephemeral-store.md#2-the-in-doc-design-audit-stamp-d-da1) and [`D-DA4`](./design-audit-tracking-for-ephemeral-store.md#4-one-writer-mechanical-stamping-and-backfill-d-da4) ([§2.2](./design-audit-tracking-for-ephemeral-store.md#22-frontmatter-schema-and-canonical-digest), [§2.3](./design-audit-tracking-for-ephemeral-store.md#23-pure-verification-function-evaluatedesignaudit)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./docquestions/... ./vantage/...`
- **Criteria:**
  - **c1:** `CanonicalDesignAuditSHA256`, `EvaluateDesignAudit` (`AuditEval`), `StampDesignAudit`, and `ClearDesignAudit` are implemented in [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go): CRLF is normalized to LF, the top-level `design-audit:` mapping (and its indented child lines) is stripped before SHA-256 hashing so stamping/reformatting is a fixed point, `design-audit:` is never placed under `vantage:`, and frontmatter-free documents return `Present: false, Fresh: false` from `EvaluateDesignAudit` and an explicit error from `StampDesignAudit`.
  - **c2:** `Index.DesignUnansweredQuestions` preserves each question's source document path (`SourceDoc`) so own unanswered OQs canonicalize as `<OQ-ID>` and inherited `depends-on` OQs canonicalize as `<repo-relative-target>#<OQ-ID>`, deduplicated and sorted before comparison in `EvaluateDesignAudit` and writing in `StampDesignAudit`; live zero-OQ state always returns `Fresh: false, Reason: "no-open-oqs"`.
  - **c3:** Top-level `planning-actions` frontmatter is parsed into `docquestions.DocumentInfo` / `Index`, and unit tests cover CRLF normalization, fixed-point idempotency, malformed/empty stamps, upstream `depends-on` OQ key canonicalization, frontmatter-free refusal, `planning-actions: none` parsing, and `vantage-check check --strict` compatibility; `just format` and `just pack-sync` leave zero drift.

### Task da2: Sync state machine and tillr item stamp-audit CLI

Wire the shared pure helper `desiredDesignMirrorState` into `planDesignMirror` and `SyncDesignLanding` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), and add `tillr item stamp-audit` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) per [`D-DA2`](./design-audit-tracking-for-ephemeral-store.md#3-sync-state-machine-re-activation-and-per-step-holds-d-da2), [`D-DA3`](./design-audit-tracking-for-ephemeral-store.md#33-why-codebase-commits-do-not-auto-re-activate-oq-blocked-designs-d-da3), and [`D-DA4`](./design-audit-tracking-for-ephemeral-store.md#4-one-writer-mechanical-stamping-and-backfill-d-da4) ([§3.1](./design-audit-tracking-for-ephemeral-store.md#31-pure-state-decision-in-plandesignmirror-and-syncdesignlanding), [§3.2](./design-audit-tracking-for-ephemeral-store.md#32-interaction-with-companion-plans-and-per-step-question-holds)). Update [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md), then run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** da1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -timeout 60s ./item -run 'TestDesignAudit|TestDesignMirror|TestSyncDesignLanding' && go -C tools/tillr test -timeout 60s ./tillrdocs && go -C tools/tillr run ./cmd/tillr-docs-check`
- **Criteria:**
  - **c1:** `desiredDesignMirrorState` implements the 8-row precedence table in `planDesignMirror` and `SyncDesignLanding`: cold sync creates fresh-audit open-OQ items directly in `blocked` with `WaitingOn{Waiter: "owner", Reason: "open-questions: ...", Source: "design-audit"}` and `rank = ""`; existing `in-queue` rows auto-park when `design-audit:` lands; existing `blocked` rows auto-unpark to `in-queue` only when `waiting_on.source == "design-audit"` on content edit, OQ-set change (including upstream `depends-on` OQs), or zero OQs; unrelated manual `blocked` holds are never unparked; `icebox` takes precedence; current `DECIDED` companion plans keep unheld slice planning on `seat: plan` while all-OQ-held companion plans park in `blocked`; and `PROVISIONAL` documents never take `plan-ready`.
  - **c2:** `tillr item stamp-audit` supports `<doc>...`, `--all-open-oqs`, `--clear`, and `--dry-run` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go), refusing zero-OQ or frontmatter-free documents with a clear error message, and [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) plus [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) document the subcommand without flag tables (`tillrdocs` and `tillr-docs-check` pass).
  - **c3:** Targeted tests pin cold sync on an empty store (zero `in-queue` / `seat: design` rows for audited open-OQ docs), partial OQ answer unpark, full OQ answer unpark to `plan`, upstream `depends-on` OQ answer unpark, substantive doc edit unpark, preservation of unrelated manual `blocked` holds, and `stamp-audit` CLI flags; `just format` and `just pack-sync` leave zero drift.

### Task da3: Strict non-design folder routing

Implement the generic allowlist-or-`stage:` routing rule of [`D-DA5`](./design-audit-tracking-for-ephemeral-store.md#5-tightening-non-design-folder-routing-in-collectrouteddesigns-d-da5) across [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go), and [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** da2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings/... && go -C tools/tillr-item test -timeout 60s ./item -run 'TestCollectRoutedDesigns|TestGraduationCandidates|TestRoadmapSections|TestSyncOverThisRepositorysDocuments'`
- **Criteria:**
  - **c1:** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) parses `[sync] design_dirs` (defaulting to `["docs/design/"]` when unset, preserving explicit empty `[]` as staged-only, and normalizing trailing slashes) and passes `DesignDirs` into `item.SyncInput`.
  - **c2:** `collectRoutedDesigns`, `roadmapSections` (`## Reference` / `## References` and CommonMark `"reference"` link titles), and `graduationCandidates` (`planning-actions: none`) enforce the generic allowlist-or-`stage:` rule without hardcoding repository-specific folder denylists, and `planDesignMirror` closes any previously created unrouted `item-design-*` rows cleanly on sync.
  - **c3:** Targeted tests pin unstaged `docs/research/`, `docs/examples/`, `docs/plans/`, and `docs/reference/` skipped, unstaged `docs/design/` and configured `design_dirs` routed, explicit `design_dirs = []` staged-only, staged opt-in routed, `"reference"` link titles / `## Reference` / `planning-actions: none` skipped, and previously created unrouted rows closed on sync; `just format` and `just pack-sync` leave zero drift.

### Task da4: Mechanical design-audit stamping in tillr-drain

Implement the `tillr-drain` runtime writer of [`D-DA4`](./design-audit-tracking-for-ephemeral-store.md#4-one-writer-mechanical-stamping-and-backfill-d-da4) across [`tools/tillr-drain/internal/designsettle/`](../../tools/tillr-drain/internal/designsettle/), [`tools/tillr-drain/drain/designsettle_bridge.go`](../../tools/tillr-drain/drain/designsettle_bridge.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), and [`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go), and pass `[sync] design_dirs` into drain sync calls. Obey `TestArchitecture`, then run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** da3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/designsettle/... ./drain -run 'TestDesignAudit|TestStampMirroredDesign'`
- **Criteria:**
  - **c1:** On `design`-seat and `item-comment-*` candidates touching frontmatter-bearing `<doc>` before gate/landing, [`tools/tillr-drain/internal/designsettle/`](../../tools/tillr-drain/internal/designsettle/) mechanically calls `ClearDesignAudit` at zero live unanswered OQs and `StampDesignAudit` at >0 live unanswered OQs on `open`-role docs (amending the lane's single commit before gate, omitting default `waiting-on-owner`, and writing `status: "plan-ready"` only when eligible and explicitly requested).
  - **c2:** On `design`-seat `item-design-*` runs ending `no_change` or `OBSTACLE: owner` citing an open OQ in `<doc>`, `tillr-drain` mirrors `stampMirroredDesignBuiltOnNoChange` to stamp `design-audit:` in the lane worktree, commit `docs: record design audit for <doc>`, and land via the fast-tier `documents` path so `syncPostLanding` moves `item-design-<slug>` to `blocked` (`waiting_on: owner`, `source: "design-audit"`), and `[sync] design_dirs` is wired into drain sync calls.
  - **c3:** Targeted drain tests verify that a cold store rebuild after a landed `design` audit dispatches zero `design` runs and answering an OQ wakes the item; `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes, `just format` and `just pack-sync` leave zero drift.
