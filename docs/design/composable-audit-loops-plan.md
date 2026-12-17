---
title: "Composable audit and meta-loops — implementation plan"
status: in-review
stage: BUILT
updated: 2026-12-05
planning-actions: none
depends-on:
  - ../reference/composable-audit-loops.md
  - ../reference/tillr-principles.md
  - ../reference/statemap.md
summary: "Surveyed at commit bdb35617 (2026-12-05): config/tillr/loops/ and tillr-audit do not exist yet, zero open questions block build, and five sequential single-commit tasks (cal1 through cal5) deliver the loop config schema and mechanical checkpoint verifier, bug-class-audit clusterer and Owner Brainstorm Brief emitter, periodic-checkin and watch-alert-response configs with Pi/Claude hook adapters, deep-dive-audit runner, and Observatory/watch integration."
---

# Composable audit and meta-loops — implementation plan

**Design:** [`composable-audit-loops.md`](../reference/composable-audit-loops.md)
**Tree surveyed at:** `bdb35617` (2026-12-05)

All decisions in [`composable-audit-loops.md`](../reference/composable-audit-loops.md#6-decision-ledger) (`D-CAL1`–`D-CAL6`) are designer decisions open to owner overturn. Tasks `cal1` through `cal5` wait on zero open questions and build sequentially.

## Ground truth on HEAD

- **`config/tillr/loops/` does not exist on `bdb35617`:** `ls config/tillr/loops` fails on 2026-12-05, and `rg -n 'bug-class-audit|composable-loop' tools/` returns nothing.
- **Whale playbooks are in place:** [`yolo-packs/tillr/skills/whale/SKILL.md`](../../yolo-packs/tillr/skills/whale/SKILL.md), [`checkin-playbook.md`](../../yolo-packs/tillr/skills/whale/checkin-playbook.md), and [`alert-playbook.md`](../../yolo-packs/tillr/skills/whale/alert-playbook.md) define the current prose procedures to wrap with mechanical checkpoints.
- **Store and CLI surfaces:** [`tools/tillr/store`](../../tools/tillr/store/), [`tools/tillr/definition`](../../tools/tillr/definition/), [`tools/tillr-watch`](../../tools/tillr-watch/), and [`tools/tillr-view`](../../tools/tillr-view/) already hold items, `alert_episodes`, runs, and Observatory views.
- **Existing gate checks to coordinate with:** [`tools/gate/checks/go-module-inventory.json`](../../tools/gate/checks/go-module-inventory.json) tracks Go modules under `tools/`, and [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) enforces drain layer ceilings.

## Map and traps

- **Zero new external Go dependencies (`D-CAL1`):** Parse `config/tillr/loops/*.json` with Go stdlib `encoding/json` using `DisallowUnknownFields()` so malformed loop configs fail loudly.
- **Additive SQLite schema (`D-CAL4`):** Add `audit_cycles`, `audit_evidence`, and `brainstorm_briefs` tables via additive `CREATE TABLE IF NOT EXISTS` migrations so older `.tillr/state.db` files open cleanly without destructive resets.
- **Language-agnostic core ([Operating rulings §2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)):** Keep `tools/tillr/loops` and the verifier charter-agnostic; repository-specific thresholds, playbooks, and target packages live in `config/tillr/loops/*.json`.
- **No scratch-path evidence (`AGENTS.md`):** Evidence packets store primary identifiers (`run_id`, `alert_id`, `item_id`, commit SHAs, store metrics) — never paths under scratch directories.
- **Pack sync and formatting:** Run `just format` on every Go commit and `just pack-sync` whenever `yolo-packs/` files change.

## Tasks

### Task cal1: Build loop config schema, store tables, and mechanical checkpoint verifier

Create `tools/tillr/loops` (strict `version: 1` JSON loader for `config/tillr/loops/*.json`, charter matching, precondition/postcondition evaluator) backed by additive `audit_cycles` and `audit_evidence` tables in `tools/tillr/store`, and expose `tillr-audit start|record|verify|close|list` ([Section 2](../reference/composable-audit-loops.md#2-pluggable-loop-configuration-configtillrloopsjson), [Section 3](../reference/composable-audit-loops.md#3-the-two-layer-loop-contract-and-harness-enforcement), [`D-CAL1`](../reference/composable-audit-loops.md#D-CAL1), [`D-CAL2`](../reference/composable-audit-loops.md#D-CAL2), [`D-CAL4`](../reference/composable-audit-loops.md#D-CAL4)). Update `go-module-inventory` if a new Go module is added and run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./loops/... ./store/...`
- **Criteria:**
  - **c1:** Strict JSON loader parses `config/tillr/loops/*.json`, rejects unknown keys and missing required fields (`version`, `id`, `kind`, `charters`, `trigger`, `prose`, `mechanical`), and resolves charter attachment (`["*"]` or exact charter ID).
  - **c2:** `tillr-audit start`, `record`, `verify --json`, and `close` persist cycle state and typed evidence packets in `.tillr/state.db` with additive schema migrations compatible with existing stores.
  - **c3:** `tillr-audit close` exits non-zero and leaves the cycle `open` whenever any required evidence artifact or postcondition is unsatisfied, returning deterministic missing-checkpoint diagnostics verified by unit tests.

### Task cal2: Build bug-class-audit clusterer and Owner Brainstorm Brief emitter

Implement the `bug-class-audit` loop config (`config/tillr/loops/bug-class-audit.json`), failure-shape clusterer over store `items`, `alert_episodes`, and `runs` spend, and the 1-page Owner Brainstorm Brief emitter persisted in `brainstorm_briefs` ([Section 4.1](../reference/composable-audit-loops.md#41-bug-class-audit--owner-brainstorm-brief), [`D-CAL3`](../reference/composable-audit-loops.md#D-CAL3)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cal1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./loops/... -run 'TestBugClassAudit|TestBrainstormBrief'`
- **Criteria:**
  - **c1:** Clusterer groups defects, alerts, direct fixes, and handoffs by structural failure shape over a configurable rolling window and flags any cluster reaching `>= 3` incidents or `>= 15%` of total window spend/attempts.
  - **c2:** Emitter produces a structured 1-page Brainstorm Brief (primary evidence pointers, 2–3 structural-impossibility options with blast radius/cost/reversibility, recommendation, single owner decision question) and deduplicates against already-open briefs for the same cluster fingerprint.
  - **c3:** Table-driven fixture tests reproducing the two 2026-12-05 seed clusters (4 routing self-loops from [`drain-transitions.md`](../reference/drain-transitions.md#83-unguarded--unbounded-self-loops-state-actor-input_digest-unchanged) and 3 `pi-*` subprocess env/PATH leaks) trigger brief emission and pass `tillr-audit verify` + `close`, while sub-threshold clusters do not emit spurious briefs.

### Task cal3: Ship periodic-checkin and watch-alert-response configs plus Pi and Claude Code hook adapters

Add `config/tillr/loops/periodic-checkin.json` and `config/tillr/loops/watch-alert-response.json` wrapping the existing whale playbooks ([Section 4.2](../reference/composable-audit-loops.md#42-watch-alert-response), [Section 4.3](../reference/composable-audit-loops.md#43-periodic-checkin), [`D-CAL5`](../reference/composable-audit-loops.md#D-CAL5)), implement store-backed predicates for alert disposition, watch-cursor advancement, fresh-subagent identity, stratified CPU readings, priority-cork audits, and timer re-arming, and add thin Pi extension and Claude Code `Stop`/`PostToolUse` hook adapters calling `tillr-audit verify --json`. Run `just format` and `just pack-sync` if pack files change.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cal2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./loops/... -run 'TestPeriodicCheckin|TestWatchAlertResponse'`
- **Criteria:**
  - **c1:** `watch-alert-response` mechanically refuses cycle close when any fired `alert_id` in the wake payload is uninvestigated/unsettled or when the watch cursor (`--seen-through`) has not advanced and re-armed, and passes once all dispositions and cursor advancement are recorded.
  - **c2:** `periodic-checkin` mechanically refuses cycle close when `subagent_run` shares the coordinator's session, when stratified code-vs-doc CPU readings or goodput are missing, when priority corks were not audited, or when the next check-in timer was not re-armed.
  - **c3:** Both the Pi adapter and Claude Code hook adapter invoke `tillr-audit verify --json` and block completion with structured missing-checkpoint diagnostics on non-zero exit, verified by adapter integration tests.

### Task cal4: Build deep-dive-audit loop definition and runner

Add `config/tillr/loops/deep-dive-audit.json` and the `deep-dive-audit` runner that executes declared code-vs-reference and `statemap` (`check`, `export --md --check`, `gen --go --check`) audits against target packages, records structured findings, and mechanically enforces that every surfaced latent defect maps to an existing open item or a newly filed deduplicated item before cycle close ([Section 4.4](../reference/composable-audit-loops.md#44-deep-dive-audit), [`D-CAL6`](../reference/composable-audit-loops.md#D-CAL6)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cal3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./loops/... -run 'TestDeepDiveAudit'`
- **Criteria:**
  - **c1:** `deep-dive-audit` precondition records target scope (`packages`, `reference_docs`, `sm_specs`) and attaches `statemap` check/drift outputs (or explicit N/A when no `.sm` spec exists yet) as typed cycle evidence.
  - **c2:** Postcondition `findings-tracked` refuses cycle close if any surfaced finding lacks either a linked open `item_id` or a newly filed deduplicated item ID in `.tillr/state.db`.
  - **c3:** Unit and fixture tests prove that an unlinked finding blocks `tillr-audit close` and linking or filing it allows clean closure.

### Task cal5: Integrate audit cycles and Brainstorm Briefs into Observatory and tillr-watch

Expose `tillr-view audits [--json]` and an Observatory **Audit Loops** panel showing active/closed cycles, checkpoint pass/fail history, and pending Owner Brainstorm Briefs, and register `loop.cycle-unverified` and `loop.brief-ready` events plus watch rules in `tools/tillr-watch` ([Section 5](../reference/composable-audit-loops.md#5-observatory-and-tillr-watch-integration)). Run `just format`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cal4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test -v ./... -run 'TestAudit' && go -C tools/tillr-watch test -v ./... -run 'TestLoop'`
- **Criteria:**
  - **c1:** `tillr-view audits --json` and the Observatory Audit Loops panel render recent cycles per loop ID, missing/passed checkpoints, and pending Owner Brainstorm Briefs with their option summaries.
  - **c2:** `tillr-watch` emits `loop.cycle-unverified` when an audit cycle is abandoned or violates postconditions and `loop.brief-ready` when a new Brainstorm Brief is created, with deduplicated watch rules verified by unit tests.
  - **c3:** `docs/reference/composable-audit-loops.md` and `docs/design/composable-audit-loops-plan.md` are updated to `stage: BUILT` once `cal5` lands, and `uvx vantage-check` passes with exit `0`.
