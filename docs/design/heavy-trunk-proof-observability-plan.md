---
title: "Heavy trunk proof observability: companion implementation plan seed"
status: draft
stage: DESIGN
owner: mschulkind
created: 2026-12-22
updated: 2026-12-26
next: "Plan seat converts the five slices into file-fenced build tasks; the design is settled"
depends_on:
  - docs/design/heavy-trunk-proof-observability.md
  - docs/design/drain-efficiency-metrics-plan.md
---

# Heavy trunk proof observability: companion implementation plan seed

Companion plan seed for [Heavy trunk proof observability](./heavy-trunk-proof-observability.md) (`item-idea-31c93e33e1`). The design wins on all behavior. It has no open question, so no slice waits on a ruling. This is still a seed: the `plan` seat replaces it with concrete tasks before anyone builds from it.

## 1. Planned Five-Slice Dependency Order

| Slice | Title | Primary write fence | Depends on |
| :--- | :--- | :--- | :--- |
| **S1 (`hpo1`)** | Producer metadata (`proof_id`, `trigger_reason`, `heavy_policy_mode`, `planned_checks`, per-check duration/failure count/`log_name`, jail-CPU snapshots read at the jail accounting root), liveness-checked `heavy-queued.json`, and a `drain.trunk-failure-linked` event when an open `heavy-repair-*` item already covers a failing check | `tools/tillr-drain/heavyrun/`, `tools/tillr-drain/drain/heavy_loop.go`, `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/internal/heavycadence/repairs.go` | None |
| **S2 (`hpo2`)** | Bounded constant-time heavy-proof projection (`GET /api/v1/trunk/heavy-proofs`, `tillr-view heavy-proof --json`), symlink-safe byte-cursor log-tail API/CLI (`.../log`), and `heavy-proof` WS invalidation, starting from the landed `heavy_proof_summary` row | `tools/tillr-view/` (Go only, excluding `web/`) | `hpo1` (graceful on legacy stores) |
| **S3 (`hpo3`)** | Observatory `/trunk` Live Heavy Trunk Proof panel, Pulse summary card upgrade, and pre-built ANSI scrolling log viewer (`@melloware/react-logviewer`, fallback `@xterm/xterm`) | `tools/tillr-view/web/` | `hpo2` |
| **S4 (`hpo4`)** | `tillr-view statusline` check-progress segment (`proof <sha> <done>/<total> <age>`, `(<n> red)`) and Pi TUI overlay opened with `/tillr-proof` (`ctx.ui.custom(..., { overlay: true })`), wired to `tillr-view heavy-proof` and `TillrPiStatusHost` | `tools/tillr-view/statusline.go`, `yolo-packs/tillr/files/extensions/` | `hpo2` |
| **S5 (`hpo5`)** | `TTFR` (wall + load-invariant `jail_cpu_sec`, separating `resolution_outcome` from `repair_provenance`, with a recorded repair link required for `code_repaired`), disjoint red-trunk CPU/wall drag, and blocking-vs-rolling observed differences with no claim of cause ([`OQ-HPO3`](./heavy-trunk-proof-observability.md#OQ-HPO3)), added to the landed engine (`tillr-view efficiency`, then `GET /api/v1/efficiency` and Observatory `/performance` + `/trunk`) | `tools/tillr-view/efficiency*.go`, a new `tools/tillr-view/red_trunk.go`, `tools/tillr-view/web/` | `hpo1`, `hpo2`, `hpo3`, [`ef1b`, `ef2`, `ef3`](./drain-efficiency-metrics-plan.md) |

## 2. Seams and Repository Traps for the Planner

- **Berth isolation caveat:** Unlike pure `tools/tillr-view/` work on the Tier 0.5 orthogonal `+1` berth, **S1 (`hpo1`) edits `tools/tillr-drain/`** and therefore contends with ordinary drain work; S2–S5 stay outside `tools/tillr-drain/`.
- **Constant-time SQL guard:** The full-history scan in `projectControlRoomTrunkSQL` is already gone. S2 reads `heavy_proof_summary` through `tools/tillr-view/heavy_summary.go`, keeps its 200-row fallback, and must not bring back an unbounded read of `drain.heavy-progress`. That table has no checks, trigger or queued tip, so per-check rows come from a backward read that stops at the active `started` event. Add a scale-invariance or query-plan test.
- **Symlink-safe log confinement:** S2's log-tail handler must validate `proof_id` and `check_id`, resolve `<lane-root>/.rolling/logs/<40-hex-tip>/` via `filepath.EvalSymlinks`, strip non-SGR control bytes while preserving ANSI SGR, and handle log truncation (`size < after` -> `reset: true`).
- **React 19 + `tillr-roll` web dist parity:** S3 must verify `npm run typecheck`, `npm test`, and `npm run build` inside `tools/tillr-view/web/` (and confirm `ensureWebDist` in `tools/tillr-roll/roll/web.go` stays green). If `@melloware/react-logviewer` hits an unresolvable React 19 peer/runtime failure, switch cleanly to `@xterm/xterm` + `@xterm/addon-fit` + `@xterm/addon-search`.
- **Zero-direct-SQLite boundary in Pi extension:** S4's Pi popup must shell out exclusively to `tillr-view heavy-proof` and `tillr-view heavy-proof log`, preserve exported `fetchStatusline`, `parseStatuslineOutput`, and `formatStatuslineWidget` signatures in `yolo-packs/tillr/files/extensions/tillr-status.ts`, and degrade cleanly when `ctx.ui.custom` is absent.
- **Extend the landed efficiency engine:** S5 adds `red_trunk` to `computeEfficiency` in `tools/tillr-view/efficiency.go`. There is no `internal/efficiency` package, and S5 creates neither one nor a separate `tillr-view ttfr` command. It follows the Observatory HTML no-dollar-price rule ([`OQ-OR1`](../reference/observatory-redesign.md#usage-without-dollar-prices)).
- **CPU evidence:** `drain.lane-cpu` is the only stream S5 adds up. Counter differences are never interpolated, and the evidence states are those of the [cgroup telemetry design](./cgroup-aimd-and-efficiency-telemetry.md#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3). S1 and that design both need the jail accounting root lookup; whichever lands first adds it, and the other reuses it.
- **Repair-provenance regression cases:** S5 must include a test for each case below. Only the last may change `ttfr_code_repaired`; every closed episode appears in the headline `ttfr`, and every one that closes on a green proof also appears in `ttfr_time_to_green`.
  - (a) A passing rerun on the same `red_tip_sha`: `rerun_cleared`.
  - (b) A green proof after disabling or quarantining a failing check or selector: `quarantined_then_green`.
  - (c) A flaky check fails, an unrelated ordinary change lands, and the check passes on the next proof: `unattributed_green`, counted in `ttfr` and `ttfr_time_to_green` and in no narrower series. Repeat it with the unrelated change touching a file the check reads.
  - (d) Two checks fail and only one has a linked repair: `unattributed_green`.
  - (e) A linked repair lands, the next proof still fails the check, then an unrelated change lands and it passes: `unattributed_green`.
  - (f) A fixer closes through `drain.fixer-proved` with no landing of its own: never `code_repaired`.
  - (g) A linked repair lands and the check runs enabled and passes: `code_repaired`, once for each kind of link record in [Section 6.1](./heavy-trunk-proof-observability.md#61-red-trunk-episode-model-repair-provenance-and-ttfr-accounting-d-hpo6).
- **Headline and comparison output:** S5 also tests that:
  - every surface printing `ttfr` prints the `ttfr_code_repaired` median and the class counts beside it;
  - a series with no episodes reports `null` times, not `0`;
  - an episode spanning a mode change joins neither regime;
  - `low_sample` appears below `3` completed episodes or `6` observed hours.
- **Dogfood verification on `tillr`:** Verify S2–S5 end-to-end against a real `tillr` heavy proof run (active check progress, live ANSI log tailing, Pi overlay open/scroll/close without transcript pollution, and `tillr-view efficiency --json` `red_trunk` episode output with truthful provenance).
