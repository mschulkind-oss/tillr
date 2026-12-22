---
title: "Implementation plan: one compliance officer for policy checks at commit points"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-design-document-check.md
summary: "Three remaining companion-plan tasks complete the design's explicit compliance graph node, operator-visible compliance records and daily counts, and final design/document reconciliation after the separately owned companion-plan rulebook lands."
---

# Implementation plan: the compliance officer

**Design:** [`tillr-design-document-check.md`](./tillr-design-document-check.md)
**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee`

The owner rulings are `D-DP1`, `D-DP2`, `D-DP13`, and [`OQ-DP1`](./tillr-design-document-check.md#decision-ledger) through [`OQ-DP5`](./tillr-design-document-check.md#decision-ledger), recorded in the design's [Decision Ledger](./tillr-design-document-check.md#decision-ledger). The graph shape, record shape, task boundaries, seats, file placement, and verification in this plan are designer decisions that the owner may overturn. Every task waits on no unsettled question.

## Ground truth on HEAD

1. **Core policy checking is built.** Layered rulebooks, `design-document-style` and repository-owned policy loading, the `compliance` seat, multi-policy briefs, quote-checked verdicts, concurrent post-gate readers, repair routing, advisory handling for already-landed build-phase prose, and identical-repeat owner stops are all represented in the [design's built status](./tillr-design-document-check.md#decision-ledger) and in [the review-rules plan](./tillr-review-rules-plan.md). This plan does not recreate tasks `rj1` through `rj5`.
2. **One adjacent policy remains separately owned.** [`Task rj6`](./tillr-review-rules-plan.md#task-rj6-register-the-companion-plan-compliance-rulebook-in-its-chosen-home) registers `implementation-plan-style`. This plan depends on that task only for final completion and does not duplicate its files or criteria.
3. **Post-gate execution is present, but not as the designed graph node.** `postgatereview.RunReaders` runs compliance and other triggered readers, and `IsEarlyCutOrDesignStage` already routes real early cuts through `postGateReview`. A search of `tools/tillr/graphstore/`, `tools/tillr-drain/internal/graphpolicy/`, and `tools/tillr-drain/internal/graphwire/` finds no compliance-officer node transformation or wire. The existing graph kind `judge` is the kind to reuse; the officer is not a new graph-store kind.
4. **The records have not reached the operator surfaces.** `review.reader.verdict` records exist, but the item page, `tillr drain why`, and `tillr view status` do not expose compliance policy/file findings as the design requires. Live compliance spend is not summarized in the design's [cost section](./tillr-design-document-check.md#11-cost).
5. **The owed design amendments remain.** [Section 14](./tillr-design-document-check.md#14-amendments-owed) names the vocabulary, graph, early-design-landing, and landing-review documents that must describe the officer after the mechanism is real.

## Map and traps

- Preserve the one-officer rule: one identifiable `compliance`-seat node of kind `judge` bundles every matched policy and covered file at a commit point. Do not add a new node kind, and do not add one node per policy or file.
- The graph policy must remain pure and total. Candidate classification stays outside the graph transformation; the policy receives a closed, replayable fact saying a compliance node is required, while rulebook content and candidate files remain dispatch inputs rather than graph-policy facts ([OQ-DP4](./tillr-design-document-check.md#decision-ledger)).
- Keep concurrent readers. A compliance graph node may own the compliance session, but it must still run alongside any independently triggered `review` reader before landing. The existing `postgatereview` validation, worktree-hygiene, advisory, repeat-key, and repair-routing behavior is the behavior to retain, not to reimplement as view logic.
- Record full findings, not summaries alone: policy id, file, rule heading, exact rule quote, exact offending-line quote, new/standing classification, outcome, commit point, and candidate. The item page may format the record but must not infer or reconstruct the verdict.
- Any task changing `tools/tillr*` runs `just pack-sync` in the same commit. A `tools/tillr-drain/drain/` change must respect `TestArchitecture`; do not add ordinary source files there when an existing allowlisted file or internal package is the right home.
- The final documentation task owns design-document edits under the owner ruling [`D-DP2`](./tillr-design-document-check.md#decision-ledger). Build tasks must not “clean up” live design prose as part of implementation.

---

## Tasks

### Task ddc1: Represent the compliance officer in graphpolicy and graphwire

Replace the early-cut and final-merge compliance side effect with an explicit, recorded compliance-officer graph node while preserving the built `postgatereview` behavior. Candidate classification still decides whether a policy matches; the graph policy adds one identifiable judge node after the passed gate and before the land attempt for each applicable commit point, and graph wiring dispatches that node on the `compliance` seat with the existing bundled brief and verdict validator.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore -run 'Test.*Compliance' && go -C tools/tillr-drain test ./internal/graphpolicy ./internal/graphwire -run 'Test.*Compliance' && go -C tools/tillr-drain test ./drain -run 'Test.*Compliance.*(Early|Final|Graph)|Test.*PostGate.*Compliance' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/graphpolicy` has a named rule that adds exactly one explicitly identifiable compliance-officer node with `graphstore.KindJudge` and `SeatCompliance` after a passed gate when a closed candidate fact says a registered policy matched, at either an early cut or a final merge; `tools/tillr/graphstore` reuses the existing `judge` kind rather than adding a `compliance-officer` or other graph-store kind, and the node precedes landing, is idempotent, and admits no policy-content hash, clock, trunk-tip, or run-count fact.
  - **c2:** `tools/tillr-drain/internal/graphwire` dispatches the judge-kind compliance-officer node read-only on `SeatCompliance` with the existing multi-policy `reviewcheck.ComplianceBrief`, records its commit point, head candidate, policy ids, covered files, run and spend receipt, and routes validated pass/object/unreadable outcomes through the existing post-gate routing without invoking a second compliance officer through the landing-stage fallback.
  - **c3:** Final merge compliance and any triggered `review` reader still execute concurrently, and early-cut objections still return through `handleEarlyCutGateRefusal`; tests prove a matched candidate cannot land over a compliance objection, an unmatched candidate gains no node, and applying the rule twice adds no duplicate node.
  - **c4:** Existing rulebook quotation validation, whole-file-plus-diff input, worktree-hygiene retry, designer-first repair, advisory prose handling, and identical-repeat owner stop behavior remain covered by targeted tests; `TestArchitecture` passes and `just pack-sync` leaves `yolo-packs/tillr/` clean.

### Task ddc2: Surface compliance runs, findings, waits, and daily policy counts

Expose the recorded compliance node in the operator surfaces named by the design: the item's page or item API, the `tillr drain why` response consumed by `tillr view waiting`, and the daily `tillr view status` summary. The view reads persisted review events and run records; it does not infer policy matches or rerun a verdict.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ddc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Test.*Compliance|TestStatusShowsTodaysCompliance|TestWaiting.*Compliance|TestItem.*Compliance' && go -C tools/tillr-drain test ./drain -run 'Test.*Why.*Compliance|Test.*PostGate.*Compliance' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** A store-backed item detail shows every compliance node at the early-cut or final-merge commit point with candidate/head, policy ids, covered files, run state, seat/backend/model and spend when recorded; an objection includes each complete finding (policy, heading, exact rule and line quotations, new/standing classification, and the one-sentence why), while a pass states what each policy covered without manufacturing a finding.
  - **c2:** `tillr drain why` and the waiting view distinguish a running compliance officer, a returned objection assigned to its repair seat/session, an identical-repeat owner stop, an unreadable retry/hold, and a closed compliance backend; the message names the policy and mover without exposing scratch paths or genericizing the state into an unqualified judge failure.
  - **c3:** `tillr view status` reports the current UTC day's compliance totals grouped by policy: pass and objection runs, new and standing findings, objections followed by a file-changing repair, objections followed by no file change, and invalid verdicts. Zero-work policies appear as zero rather than disappearing, and the count reads only persisted records for the day.
  - **c4:** Targeted view and drain tests cover text and JSON item/waiting/status projections, including a mixed-policy run and a missing or legacy store row; the fixture proves counts are UTC-day scoped and no view path opens a policy file or recomputes a verdict. Run `just pack-sync` for changed `tools/tillr*` sources and keep the generated mirror clean.

### Task ddc3: Finish the compliance design's owed amendments and measured status

Once the graph node, operator surfaces, and companion-plan rulebook registration are landed, reconcile the compliance officer design and its sibling vocabulary/graph/lifecycle documents with the implemented mechanism. This is the final status and cost task; it makes no new mechanism decision.

- **Seat:** design
- **Workflow:** scouted-design@v1
- **After:** ddc1, ddc2, item-tillr-review-rules-rj6
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/tillr-design-document-check.md docs/design/tillr-design-document-check-plan.md docs/design/tillr-vocabulary.md docs/design/tillr-graph-is-the-path.md docs/design/tillr-early-design-landing.md docs/design/tillr-diff-review.md docs/tillr/design-status.md && go -C tools/tillr-item run . sync --root ../.. --check-plan docs/design/tillr-design-document-check-plan.md`
- **Criteria:**
  - **c1:** Complete the amendments in [Section 14](./tillr-design-document-check.md#14-amendments-owed): in the vocabulary's checking-and-landing table add **compliance officer**, **compliance policy**, and **commit point**, and amend the existing **Policy** row (the backend/gate policy vocabulary) so compliance policy joins the two-word terms and "policy" remains forbidden bare; amend **Judge** to say both the landing review and the compliance officer are nodes of that kind while "judge" alone names neither; and amend **Node** and **Session** to preserve the node/run/session distinction: the officer has one run at its commit point, while any component sessions produced by that run belong to that node and are described as its component sessions rather than peer nodes or a second officer run. Add the passed-gate compliance transition, registered-policy candidate fact, evidence key, and `compliance` seat to the graph design; add the officer to early-cut and final-merge landing diagrams and their land-only-after-pass tables; and describe the backend-policy seat purpose without changing settled owner rulings.
  - **c2:** Reconcile the parent design's Sections 9, 11, 13, 14, and Decision Ledger with landed paths and concrete run/event names: remove remaining `not built` and `no officer has run` claims, preserve the distinction between policy compliance, gate checks, landing review, and live-design fact audit, and record a real compliance run's model, covered files/policies, elapsed wall time, tokens and cost from persisted evidence (or explicitly mark each unavailable measurement rather than inventing it).
  - **c3:** Promote [`tillr-design-document-check.md`](./tillr-design-document-check.md) to implemented `stage: BUILT` only after `ddc1`, `ddc2`, and `item-tillr-review-rules-rj6` have landed; update [`docs/tillr/design-status.md`](../tillr/design-status.md) to the same status and leave any separately filed extension visibly distinct from this design's completion.
  - **c4:** `uvx vantage-check` passes every amended document and `tillr item sync --check-plan` reports no `plan-task-invalid` finding; all factual path, symbol, and status statements cite or resolve to landed code, and no tracked Markdown cites scratch or an unlanded commit.
