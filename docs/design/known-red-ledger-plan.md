---
title: "Unified Known-Red ledger and adapter-driven red-first selection: implementation plan seed"
status: draft
stage: DESIGN
planning-actions: none
updated: 2026-12-22
tags:
  - tillr
  - tillr-gate
  - tillr-drain
  - tillr-view
  - gate
  - adapters
  - plan-seed
summary: "Design-phase implementation seed recording code seams, traps, and sequencing notes surfaced while designing the unified Known-Red ledger; not a build hand-off until OQ-KR1 and OQ-KR2 are settled."
next: "Complete against HEAD once known-red-ledger.md reaches status: accepted, stage: DECIDED (after OQ-KR1 and OQ-KR2 are ruled)."
depends-on:
  - ./known-red-ledger.md#OQ-KR1
  - ./known-red-ledger.md#OQ-KR2
  - ./test-runner-adapters.md
vantage:
  status-chip: true
---

# Unified Known-Red ledger and adapter-driven red-first selection: implementation plan seed

**Status:** 2026-12-22 — seeded during design at `b1172a41`; not a hand-off, and incomplete until [`known-red-ledger.md`](./known-red-ledger.md) is accepted. Where this seed and [`known-red-ledger.md`](./known-red-ledger.md) disagree on behavior, the design wins.

---

## 1. Seams surfaced during design (verified at `b1172a41`)

1. **Existing adapter wire contract (partially built `tra1`):**
   - [`tools/tillr-gate/gate/adapter.go`](../../tools/tillr-gate/gate/adapter.go) already defines `AdapterRecordVersion = 1`, `TestID`, `FormatTestKey`, `ParseTestKey`, and the seven `gate.adapter.*` envelope types, with contract fixtures under `tools/tillr-gate/contract/adapter/`.
   - Still unbuilt on `b1172a41`: `"adapter"` declaration parsing in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), the `adapter` / `test-list` / `test-run` CLI faces in [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), built-in `go-test` (`tra2`) and `vitest` (`tra3`) adapters, and check migration (`tra4`). Planner should verify which `tra*` slices have landed on `HEAD` before cutting Known-Red tasks.
2. **Quarantine seams to migrate and retire (blocked on [`OQ-KR1`](./known-red-ledger.md#OQ-KR1)):**
   - Schema & validation: [`tools/tillr/disabledtests/disabledtests.go`](../../tools/tillr/disabledtests/disabledtests.go), [`tools/gate/disabled_tests.go`](../../tools/gate/disabled_tests.go), [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) (50 entries on `b1172a41`, all `source: "trunk-proof"`).
   - Gate exclusion & local CLI: [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), [`tools/tillr-gate/shards/disabled.go`](../../tools/tillr-gate/shards/disabled.go), [`tools/tillr-gate/goaffected/disabled.go`](../../tools/tillr-gate/goaffected/disabled.go) (`LoadDisabledTests` worktree + trunk-tip union), [`tools/tillr-gate/disabled_args.go`](../../tools/tillr-gate/disabled_args.go), [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go), and [`.justfile`](../../.justfile) (`just test`).
   - Drain quarantine & repair backstop: `quarantineJudgedFlakes` in [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go), `landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), `settleRepairGate` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) (and removal check in [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go) — extend to enforce `proveTargets` Phase 1 `head_sha`-bound `test_report_ref` pass evidence for `flake`, `regression`, and `legacy-unclassified` repairs), and `planDisabledRepair` in [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go).
   - Migration classification seam: import existing 50 entries as migration-only `kind: "legacy-unclassified"` (rejecting new `"legacy-unclassified"` writes in schema validation and `ApplyEvent`) and add `tillr-gate known-red classify` for explicit review/reclassification (`flake` with evidence or `regression` for red-first probing).
3. **Base-replay, overlap, and waiter-release seams (blocked on [`OQ-KR2`](./known-red-ledger.md#OQ-KR2)):**
   - `Loop.trunkAlreadyRed`, `Loop.settleTrunkAlreadyRed`, `Loop.activeRedHeavyChecks`, and `Loop.settleGatePassedRedHeavy` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go).
   - Exact-key scope lookup & fallback to `["."]`: `trunkland.IntersectingRedPaths` in [`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go) and `heavy.ScopesOverlap` in [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go).
   - Waiter release & open-repair matching: `Loop.repairedTrunkWaiter` / `Loop.releaseTrunkAcquittals` in [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go), `failingTestsFromLog` / `Loop.findOpenTestFixer` in [`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go), and `heavyCheckTestNames` / `itemCanProgressOnItsOwn` in [`tools/tillr-drain/drain/heavy_link.go`](../../tools/tillr-drain/drain/heavy_link.go).
4. **Visibility seams:**
   - [`tools/tillr-view/disabled_tests.go`](../../tools/tillr-view/disabled_tests.go), [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/sync_residue.go`](../../tools/tillr-view/sync_residue.go).
   - Footer/statusline blind spot: `readStatuslineTrunk` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) currently omits disabled-test counts entirely.
   - Web Observatory: [`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx) and [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx).

---

## 2. Standing repository traps for the future planner

- **Installed `tillr-gate` rollout order ([`D-GR32`](../reference/gate.md#D-GR32)):** `tillr-gate` changes accepting new ledger schema or checkfile fields must land and advance `refs/tillr/green` (and run `just pack-sync`) *before* tracked check declarations or ledger files switch formats.
- **Worktree + trunk-tip union invariant:** Preserve `LoadDisabledTests`'s union of candidate worktree ledger and trunk-tip ledger (subtracting `proveTargets` from exclusions rather than deleting from the union) so a lane cannot silently bypass a newly added Known-Red entry or delete an entry without executing Phase 1 proof and recording `head_sha`-bound `outcome: "pass"`, `cached: false` evidence.
- **No fabricated flake classifications:** Enforce in schema validation and `ApplyEvent` that `"legacy-unclassified"` is accepted only for migrated pre-existing entries and rejected on every new `Add` or `Reclassify` target; keep `"legacy-unclassified"` visible as its own bucket in `tillr-view`, statusline, and Web Observatory until cleared or explicitly classified.
- **Cache digest invalidation:** Fold active `exclude_tests` into `memory.go` and `ComputePackageVerdictDigest` ([`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)) so cached passes recorded under an exclusion are never reused after the entry clears.
- **Read-only `tillr-view` boundary:** `tools/tillr-view` must not import writer packages (`tillr-drain/drain`, `tillr-drain/fixer`, or `tillr-item/item`); place shared Known-Red parsing and pure `PlanCandidate` helpers in a read-only package under `tools/tillr/`.
- **Keep explicit `revert-landing` intact:** Do not remove explicit operator/mechanic-gated `revert-landing` when retiring redundant base-replay acquittal paths.
- **Check `D-TRM4` missing-fixer recovery:** `Loop.repairedTrunkWaiter` in [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go) still returns `("", nil)` on missing fixer rows on `b1172a41`; verify whether that gap is closed before reusing waiter-release tests.
