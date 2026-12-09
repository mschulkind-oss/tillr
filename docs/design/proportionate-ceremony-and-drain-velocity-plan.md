---
title: "Proportionate ceremony and drain velocity: implementation plan seed"
status: draft
stage: DESIGN
updated: 2026-12-08
depends-on:
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV1
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV2
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV3
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV4
  - proportionate-ceremony-and-drain-velocity.md#OQ-PCV5
summary: "Implementation seed for proportionate-ceremony-and-drain-velocity.md: parks file-level seams, CLI/schema hints, and planner checks while OQ-PCV1 through OQ-PCV5 remain open."
vantage:
  status-chip: true
---

# Proportionate ceremony and drain velocity: implementation plan seed

**Status:** 2026-12-08. Seeded during design; not a hand-off, and incomplete until the design is accepted.

**Design:** [`proportionate-ceremony-and-drain-velocity.md`](./proportionate-ceremony-and-drain-velocity.md) (the design wins on all behavior; no design decision is made here).

This file is a **seed**, not a build hand-off. Once [`OQ-PCV1`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV1) through [`OQ-PCV5`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV5) are ruled and the design moves to `status: accepted` / `stage: DECIDED`, a planner should survey the live tree at that commit and replace these seed notes with ordered build slices.

---

## 1. Seams surfaced during design

### Ceremony field, CLI flag, and deterministic default

- **Item schema & filing CLI:** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) and [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) hold the item filing payload and validation; [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) (`ClassifyCategory`) holds deterministic attribute classification. Add `--ceremony fast|standard|design`, store `items.ceremony` in SQLite (with empty/NULL read as `standard` for pre-existing rows), and enforce the static filing guard refusing `--ceremony fast` when `seat == "design"` or `allowed_paths` includes `docs/design/`.
- **Blocked on [`OQ-PCV2`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV2):** the deterministic default when `--ceremony` is omitted shapes whether `ClassifyCategory` feeds into `fast` inference for narrow `fix` items.

### Worker self-escalation (`OBSTACLE: needs-standard` / `OBSTACLE: needs-design`)

- **Obstacle routing and worker brief:** Check [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go), and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) when planning. Keep the pure tier-transition decision in a `tools/tillr-drain/internal/` package (never growing `drain/` with new domain files) and persist `item.ceremony.escalated` in the settlement transaction.
- **Planner check:** Verify how existing `OBSTACLE: seat` and `OBSTACLE: definition` interact with `single-worker@v1` and the graph executor before wiring `needs-standard` and `needs-design`.

### Mechanical post-gate diff-envelope check

- **Pure Go evaluator:** Add a pure diff-envelope package under `tools/tillr-drain/internal/` (for example `internal/ceremony` or inside `internal/postgatereview`) that takes `[]reviewrules.FileChange` plus envelope config and returns `(inside bool, reasons []string)`. Exclude generated pack-mirror paths via `boundary.PackMirrorModule` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) when counting changed files.
- **Drain integration point:** Wire into `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) right after `postGateCandidate` and before `postgatereview.Classify` / `postGateReaders`. Record `review.ceremony.upgraded` or `review.ceremony.fast-passed` via `recordPostGate` so `postGateHistory` makes restart replay idempotent.
- **Blocked on [`OQ-PCV1`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV1) and [`OQ-PCV3`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV3):** exact file-count/test-change thresholds and whether `fast` runs zero LLM readers or one slim diff reader.

### Companion velocity levers

- **Mechanical `pack-sync` auto-repair:** Inspect `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go), `StagePackMirror` in [`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go), and [`tools/gate/checks/pack-sync.json`](../../tools/gate/checks/pack-sync.json). Blocked on [`OQ-PCV5`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV5) for whether single-cause post-gate `pack-sync` refusals auto-repair in addition to expanded pre-gate preparation.
- **Sub-60s pre-gate enforcement:** Inspect [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) (`pre_gate_budget_ms: 120000`) and `ResolveDeferredPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go). Add wall-clock target reporting (`gate.pre-gate.budget-breach`) without re-introducing `tools/tillr-drain/drain` into full-package pre-gate runs.
- **Disjoint-module admission scheduling:** Inspect [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) for ordinary queue ordering and active-lane module inference from `allowed_paths`. Blocked on [`OQ-PCV4`](./proportionate-ceremony-and-drain-velocity.md#OQ-PCV4) for same-band vs. cross-band preference.
- **Store and worktree scale:** Worktree reclamation (`TILLR-24`) already landed in `5ee7a7ee`; coordinate the remaining `0001-scale-1` through `0001-scale-3` store-contention and 97-second tick-lag slices with [`tillr-storage.md`](./tillr-storage.md) when planning.

---

## 2. Standing repository traps for the planner

- **`tools/tillr-drain` architecture test:** Every build slice touching `tools/tillr-drain` must keep `go -C tools/tillr-drain test . -run '^TestArchitecture$'` green (put new domain packages under `tools/tillr-drain/internal/`, keep bridge wrappers short, and stay within `struct Loop` field and mutex ceilings).
- **Event contract registration:** Any new store event kind (`item.ceremony.escalated`, `review.ceremony.upgraded`, `review.ceremony.fast-passed`, `gate.pre-gate.budget-breach`) must be registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
- **Formatting and pack mirror:** Slices touching `tools/tillr*` or `config/tillr/` must stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.
