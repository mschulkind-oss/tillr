---
title: "Proportionate ceremony and drain velocity: implementation plan seed"
status: draft
stage: DESIGN
updated: 2026-12-22
depends-on:
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV3
summary: "Implementation seed for proportionate-ceremony-and-drain-velocity.md: parks file-level seams, CLI/schema hints, and planner checks while OQ-PCV3 remains open."
vantage:
  status-chip: true
---

# Proportionate ceremony and drain velocity: implementation plan seed

**Status:** 2026-12-22. Seeded during design (reconciled at `790a8bf7d38b`); not a hand-off, and incomplete until [`OQ-PCV3`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV3) is ruled and the design is accepted.

**Design:** [`proportionate-ceremony-and-drain-velocity.md`](./proportionate-ceremony-and-drain-velocity.md) (the design wins on all behavior; no design decision is made here).

This file is a **seed**, not a build hand-off. Four engineering defaults ([`D-PCV1`](./proportionate-ceremony-and-drain-velocity.md#D-PCV1), [`D-PCV2`](./proportionate-ceremony-and-drain-velocity.md#D-PCV2), [`D-PCV4`](./proportionate-ceremony-and-drain-velocity.md#D-PCV4), [`D-PCV5`](./proportionate-ceremony-and-drain-velocity.md#D-PCV5)) are settled by the designer (overturnable by the owner). Once [`OQ-PCV3`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV3) is ruled and the design moves to `status: accepted` / `stage: DECIDED`, a planner should survey the live tree at that commit and replace these seed notes with ordered build slices.

---

## 1. Seams surfaced during design

### Ceremony field, CLI flag, and deterministic default

- **Item schema & filing CLI:** SQLite columns live in the leaf package [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), event registration and classification delegation in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), item payload (`itemPayload`) in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), request filing (`RequestFiling`, `normalizeRequest`) in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), and deterministic category inference (`ClassifyCategory`) in [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go). Add `--ceremony fast|standard|design`, store `items.ceremony` in SQLite (with empty/NULL read as `standard` for pre-existing rows), and enforce the static filing guard refusing `--ceremony fast` when `seat == "design"`, `design_doc != ""`, or declared/extracted target paths include configured protected paths.
- **Settled default ([`D-PCV2`](./proportionate-ceremony-and-drain-velocity.md#D-PCV2)):** Because `normalizeRequest` clears `f.Paths = nil` after fence retirement (`7d6b63fd`), do not rely solely on `allowed_paths` for new requests. Extract target paths deterministically from `allowed_paths`, `design_doc`, and concrete repo-relative path tokens in title and request text (matching `singleConcreteFileTarget` in [`tools/tillr-drain/internal/planner/fast_path.go`](../../tools/tillr-drain/internal/planner/fast_path.go)); infer `design` for `seat = design`, infer `fast` for narrow `fix` items (`fixer-main-*`, `defect-*`, `flaky-*`, `trunk_repair = true`, or `category = fix` with single-module extracted paths and zero protected paths), and default everything else to `standard`.

### Worker self-escalation (`OBSTACLE: needs-standard` / `OBSTACLE: needs-design`)

- **Obstacle routing and worker brief:** Check `ObstacleRequired` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) when planning. Keep the pure tier-transition decision in a `tools/tillr-drain/internal/` package (never growing `drain/` with new domain files), route `needs-design` onto `conflict-design` (never emitting retired `conflict-owner` or `obstacle-owner`), route repeated/invalid self-escalations to `whale`, and persist `item.ceremony.escalated` in the settlement transaction.
- **Planner check:** Verify how existing `OBSTACLE: seat` and `OBSTACLE: definition` interact with `single-worker@v1` and the graph executor before wiring `needs-standard` and `needs-design`.

### Mechanical post-gate diff-envelope check

- **Pure Go evaluator & `.tillr.toml` config ([`D-PCV1`](./proportionate-ceremony-and-drain-velocity.md#D-PCV1)):** Add a language-agnostic `[ceremony.fast_envelope]` settings block in `.tillr.toml` (`max_files = 6`, `max_modules = 1`, `require_test_on_program_change = true`, `module_markers`, `protected_paths`, `program_paths`, `test_paths`) and a pure diff-envelope package under `tools/tillr-drain/internal/` (for example `internal/ceremony` or inside `internal/postgatereview`) that takes `[]reviewrules.FileChange` plus envelope config and returns `(inside bool, reasons []string)`, failing closed to `standard` upgrade when `program_paths`/`test_paths` are unconfigured on non-doc edits. Exclude generated pack-mirror paths via `boundary.PackMirrorModule` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) when counting changed files.
- **Drain integration point:** Wire into `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) after `postGateReviewEnabled`, `refuseOutOfFenceCandidate`, and `refuseEmptyCandidateDiff`, and right after `postGateCandidate` before `postgatereview.Classify` / `postGateReaders` (preserving `reusablePostGateReaders` and `skipJudgedLandingReader`). Record `review.ceremony.upgraded` or `review.ceremony.fast-passed` via `recordPostGate` so `postGateHistory` makes restart replay idempotent. Check migration progress on [`declarative-review-loops.md`](./declarative-review-loops.md) when planning so the evaluator plugs cleanly into declarative `[check]` subtrees if PGR has migrated.
- **Blocked on [`OQ-PCV3`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV3):** whether an in-envelope `fast` candidate runs zero LLM readers or one slim diff-review session.

### Companion velocity levers

- **Mechanical `pack-sync` auto-repair ([`D-PCV5`](./proportionate-ceremony-and-drain-velocity.md#D-PCV5)):** Inspect `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go), `StagePackMirror` in [`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go) (`support.tar.gz` staging already landed in `9aa8ff08`), and [`tools/gate/checks/pack-sync.json`](../../tools/gate/checks/pack-sync.json). Cover any remaining `pack-sync`-checked source trees before gating and auto-repair single-cause `pack-sync` gate failures without burning an LLM retry, failing closed to `pack-sync-failed` on regeneration error or non-mirror edits.
- **CPU-governed pre-gate enforcement and wall telemetry:** Inspect [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) (`pre_gate_budget_ms: 120000`, with five heavy packages already deferred in `post_merge_packages` via `8f1ba7f1`, `a7e35c3e`, `da6d233a`, `477902f3`, `18bb7d0f`) and `ResolveDeferredPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go). Keep admission strictly governed by load-invariant CPU time and add observational `gate.pre-gate.budget-breach` telemetry (never a gate refusal, worker timeout, or unowned drain alarm).
- **Disjoint-module admission scheduling ([`D-PCV4`](./proportionate-ceremony-and-drain-velocity.md#D-PCV4)):** Inspect [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and `dispatchorder.Promote` in [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) for ordinary queue ordering and active-lane module/scope inference from `write_paths`, `allowed_paths`/`shared_paths`, and concrete title/request path tokens using configured `module_markers` (same-band soft tie-breaker; never inverting priority bands, weakening same-fork exclusion, or leaving an idle lane empty).
- **Store and worktree scale:** Worktree reclamation (`5ee7a7ee`, `00e78567`, `3dcc9bf6`, `c20a68e6`, `cb1f72bd`, `338de00c`) and principal SQLite lock/contention fixes (`c0aeaa95`, `52213689`, `ba0854e6`, `7d35d9ff`, `7ce7f6e5`, `c178c18e`, `f1097aaf`, `c141c07b`, `6679c29b`) are already landed; coordinate remaining history-scaled slices with [`constant-time-critical-paths.md`](./constant-time-critical-paths.md) and [`tillr-storage.md`](./tillr-storage.md) when planning.

---

## 2. Standing repository traps for the planner

- **`tools/tillr-drain` architecture test:** Every build slice touching `tools/tillr-drain` must keep `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (defined in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)) green: put new domain packages under `tools/tillr-drain/internal/`, keep bridge wrappers short, and stay within `struct Loop` field (`148`) and mutex (`22`) ceilings.
- **Event contract registration:** Any new store event kind (`item.ceremony.escalated`, `review.ceremony.upgraded`, `review.ceremony.fast-passed`, `gate.pre-gate.budget-breach`) must be registered both in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (sorted and unique per provider) and in the corresponding producer's runtime event registration slice.
- **Formatting and pack mirror:** Slices touching `tools/tillr*` or `config/tillr/` must stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.
