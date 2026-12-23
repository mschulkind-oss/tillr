---
title: "In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - design-audit-tracking-for-ephemeral-store.md
summary: "Implementation plan for D-DA1 through D-DA5: retain the shipped audit, sync, CLI, and routing slices as baseline; wire the remaining no-commit/owner-obstacle drain stamping path; then graduate the verified design."
vantage:
  status-chip: true
---

# In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing - implementation plan

**Design:** [`design-audit-tracking-for-ephemeral-store.md`](./design-audit-tracking-for-ephemeral-store.md)

**Design stamped at:** `369e5e52df67f8bdfa93d35e8bd3fd212a400a4a`

**Tree surveyed at:** `9d0d17317aa867ad80abe0e73d077fdbffc82f13`

**Provenance (`[designer]`; the owner may overturn any choice below):** The task cuts, dependency order, verification commands, and acceptance criteria below translate [`D-DA1`](./design-audit-tracking-for-ephemeral-store.md#decision-ledger) through [`D-DA5`](./design-audit-tracking-for-ephemeral-store.md#decision-ledger). The parent design has zero owner open questions, so every task waits on no questions.

## Ground truth on the surveyed tree

Most of the parent design is already present at the surveyed tree. The shipped slices below are regression baseline, not actionable work: do not dispatch them again unless the focused regression checks identify a defect.

1. **DA-B1 is present.** [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go) defines `CanonicalDesignAuditKeys`, `CanonicalDesignAuditSHA256`, `EvaluateDesignAudit`, `StampDesignAudit`, and `ClearDesignAudit`; [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) re-exports the API. [`tools/tillr/docquestions/docquestions_test.go`](../../tools/tillr/docquestions/docquestions_test.go) covers canonicalization, idempotency, malformed stamps, inherited questions, frontmatter-free refusal, and Vantage-compatible YAML.
2. **DA-B2 is present.** `desiredDesignMirrorState` and `planExistingDesignMirrorTransition` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) implement cold audit parking, automatic park/unpark, companion-plan parity, `icebox` precedence, and preservation of unrelated holds. The `stamp-audit` CLI face is in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), with targeted sync and CLI tests.
3. **DA-B3 is present.** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) reads and normalizes `[sync] design_dirs`; [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) and [`sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go) apply the allowlist-or-`stage:` rule, CommonMark `"reference"` titles, excluded reference sections, and `planning-actions: none` suppression. Targeted routing tests cover default, configured, staged-only, and unrouted-row closure behavior.
4. **DA-B4 is only partially present.** [`tools/tillr-drain/internal/designsettle/design_audit.go`](../../tools/tillr-drain/internal/designsettle/design_audit.go) implements pre-gate candidate stamping/clearing, and [`tools/tillr-drain/drain/designsettle_bridge.go`](../../tools/tillr-drain/drain/designsettle_bridge.go) exposes the thin bridge; [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) calls the candidate settlement before gate. On 2026-12-23, `rg -n 'StampDesignAuditFile|ObstacleCitesOpenOQ' tools/tillr-drain/drain` returned no matches, while the same search scoped to `tools/tillr-drain/internal/designsettle` found the helper definitions and tests. The no-change and `OBSTACLE: owner` exit path is therefore unwired even though its helper behavior exists.

The dependency changes named by the item are compatible with this plan: per-step question holds still allow an audited design with independent companion tasks to continue planning, and queue mirroring still treats a current `DECIDED` companion plan as parity evidence. The stricter allowlist-or-`stage:` routing rule remains the common contract used by item sync and the current queue view.

## Shared constraints

1. **Baseline first.** DA-B1 through DA-B3 are retained, shipped context. Their focused tests are regression evidence for `da4`; they are not separate task rows.
2. **One writer.** Only `docquestions.StampDesignAudit` / `ClearDesignAudit` may format the frontmatter key. Drain and CLI code must call the shared implementation; do not duplicate YAML parsing or hand-compute a digest.
3. **Never inject frontmatter.** A frontmatter-free design remains unstamped and may use only companion-plan evidence. Drain stamping failures must leave the candidate unchanged rather than fabricate YAML.
4. **Fail safe.** Missing, malformed, stale, or zero-OQ stamps evaluate as not fresh and must never park an unaudited design.
5. **Preserve unrelated holds.** Automatic park/unpark applies only to `waiting_on.source = "design-audit"` and the specified `icebox` transitions. Manual and conflict holds remain untouched.
6. **Drain architecture.** New domain logic for `da4` stays in `tools/tillr-drain/internal/designsettle/`; `drain/` gets only thin orchestration. `go -C tools/tillr-drain test . -run '^TestArchitecture$'` must pass.
7. **Pack and formatting discipline.** A task touching `tools/tillr*` runs `just format` and `just pack-sync` in the same commit. Targeted tests inject a Vantage index or a `QuestionsCmd`; a test must not invoke real `uvx` implicitly under `go test`.

## Tasks

### Task da4: Finish mechanical audit persistence for no-change and owner-obstacle design exits

Complete the unwired DA-B4 half without changing the sync contract: a successful design audit may end with no tree edit or an owner obstacle, yet must still land a compact audit stamp and then rely on post-landing sync to park the design item.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./docquestions -run 'DesignAudit' && go -C tools/tillr-item test ./item -run 'DesignAudit|DesignMirror|RoutedDesign|PlanningActions' && go -C tools/tillr-item test ./item -run '^TestSyncRoutesOnlyDesignsAndSkipsReferenceLinks$' && go -C tools/tillr-item test . -run '^TestStampAuditCLIFlagsAndRefusals$' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/designsettle ./drain -run 'DesignAudit|NoChange.*Design|Owner.*Design|Obstacle.*OpenOQ' && just pack-sync`
- **Criteria:**
  - **c1:** Pre-gate settlement for `design` and `item-comment-*` candidates continues to clear `design-audit:` when no OQs remain and stamp open-stage frontmatter documents when OQs remain. A structured `plan-ready` handoff reaches `DesignAuditCandidateInput`; `PROVISIONAL` documents and candidates that touch a `DECIDED` companion plan remain `waiting-on-owner`, and any stamp amendment stays in the candidate's single commit.
  - **c2:** A `design`-seat `no_change` exit with live open OQs evaluates the current index and calls `StampDesignAuditFile` in the lane. It creates one normal `docs: record design audit for <doc>` commit, gates and lands that commit, and only then applies post-landing sync. Frontmatter-free documents and zero-OQ states do not manufacture a stamp and retain the established no-change settlement behavior.
  - **c3:** A `design`-seat `OBSTACLE: owner` exit that cites a live open OQ on its mirrored design lands the same audit-only commit before the owner hold is settled. `ObstacleCitesOpenOQ` rejects unrelated owner questions, inherited question keys resolve correctly, and an already-fresh stamp creates no extra commit.
  - **c4:** Focused tests cover cold-store reconstruction after the landed audit, OQ-answer reactivation, unrelated owner obstacles, stale or malformed audit recovery, frontmatter-free no-op behavior, stamp-commit failure, and `TestArchitecture`; `just format` and `just pack-sync` leave no drift. The baseline DA-B1 through DA-B3 behaviors remain pinned by focused regression tests, without duplicating those implementation slices as tasks.

### Task da5: Graduate the design and record delivered evidence

Graduate only after `da4` satisfies the parent design; this documentation task is the completion pass, not a substitute for behavior tests.

- **After:** da4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check check --strict docs/design/design-audit-tracking-for-ephemeral-store.md docs/design/design-audit-tracking-for-ephemeral-store-plan.md && tools/gate/repo-gate design-citations BASE HEAD && tools/gate/repo-gate documents BASE HEAD`
- **Criteria:**
  - **c1:** The parent design and this plan move to `stage: BUILT` with an implemented status after the remaining slice and its focused regressions pass, and the Decision Ledger marks `D-DA1` through `D-DA5` built without rewriting the settled engineering decisions.
  - **c2:** The final observable-evidence section records exact targeted commands, their results, and the date; distinguishes measured behavior from unmeasured scenarios; and replaces stale “nothing built” or “next: plan and build” prose with the landed truth.
  - **c3:** The documents pass targeted docs checks without scratch-path evidence or unlanded-commit evidence, and the commit has no formatting or whitespace drift.
