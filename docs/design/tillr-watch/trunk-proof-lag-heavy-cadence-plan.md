---
title: "Build plan: Add the configured heavy-proof cadence interval to the trunk-proof-lag threshold"
author: "Agent"
date: 2026-12-22
status: accepted
stage: DECIDED
stage-since: 2026-12-22
planning-actions: none
tags: [tillr, watch, drain, proof, alert, cadence, plan]
summary: "Companion build plan for trunk-proof-lag-heavy-cadence.md: derive the lag duration from the configured heavy cadence, update the shipped rule and pack mirror, and cover policy, loader, threshold, and override behavior."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW83
  - ./trunk-proof-lag-heavy-cadence.md
  - ./trunk-proof-lag-heavy-cadence.md#D-TW-TPC1
  - ./trunk-proof-lag-heavy-cadence.md#D-TW-TPC2
  - ./trunk-proof-lag-heavy-cadence.md#D-TW-TPC3
vantage:
  status-chip: true
---

# Build plan: Add the configured heavy-proof cadence interval to the `trunk-proof-lag` threshold

Companion build plan for [Add the configured heavy-proof cadence interval to the `trunk-proof-lag` threshold](./trunk-proof-lag-heavy-cadence.md) ([`D-TW-TPC1`](./trunk-proof-lag-heavy-cadence.md#D-TW-TPC1) through [`D-TW-TPC3`](./trunk-proof-lag-heavy-cadence.md#D-TW-TPC3)). The plan remains aligned with the shipped-rule placement and pack-delivery contract in [`D-TW83`](../tillr-watch.md#D-TW83): the canonical rule stays under `tools/tillr-watch/rules/` and `just pack-sync` updates its installed mirror. No dependency adjustment is needed.

The work is one coupled build delivery: the projection, rule schema, effective-threshold evaluation, guidance threshold, shipped rule, tests, and generated pack mirror must agree in the same commit. All fixture stores and repositories must use `t.TempDir()`; no test may use a developer store or repository.

---

## Tasks

### Task s1: Build heavy-cadence-derived trunk proof lag

Implement the three decided surfaces from [Sections 2 through 4](./trunk-proof-lag-heavy-cadence.md#2-the-derived-threshold-d-tw-tpc1) in one `build` delivery across `tools/tillr/watch/`, `tools/tillr-watch/`, and the matching `yolo-packs/tillr/` rule mirror:

1. In `tools/tillr/watch`, add the `heavy_cadence` projection to the accepted projection set and source projection path. Read `<root>/config/tillr/gate-policy.json` through `testbudgets.ReadHeavyCadenceRepo`; preserve the distinction between a successfully read policy with no positive interval and a read or parse error. A read error must become `unreadableProjection{"heavy_cadence", ...}` and must not fall back to the rule's literal duration.
2. Add boolean `when.threshold_from_heavy_cadence` to the loaded `lag_behind` model and both loader paths. Default it to false. Refuse it for another pattern, when `threshold_duration` is absent, or when `reads.projections` does not contain `heavy_cadence`; make the live rule loader and `tillr watch lint` report the same constraints.
3. Make `lag_behind` compare against an effective duration only when that derivation is enabled: add a positive `interval_minutes` to `threshold_duration`; otherwise retain `threshold_duration`. Carry the effective value into every `{{when.threshold_duration}}` guidance expansion, while leaving `threshold_commits` and `mode` behavior unchanged.
4. Update [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml) to retain `threshold_duration = "95m"`, add `threshold_from_heavy_cadence = true` and the `heavy_cadence` projection, and explain in its header that 95 minutes is the pre-cadence proof-wait allowance to which a configured interval is added. Run `just pack-sync` so the installed copy under `yolo-packs/tillr/files/local/share/tillr/tillr-watch/rules/` is updated.
5. Add unit coverage in `tools/tillr/watch` for all policy states in [Section 3](./trunk-proof-lag-heavy-cadence.md#3-what-a-missing-or-broken-policy-and-a-local-override-do-d-tw-tpc2), each schema refusal, the effective guidance duration, and a tune that disables the derivation. Add the regression in [`tools/tillr-watch/trunk_proof_rule_test.go`](../../../tools/tillr-watch/trunk_proof_rule_test.go): a 120-minute interval is quiet at 100, 155, and 214 minutes, fires at 215 minutes, and fires at 95 minutes after the key is tuned to false.
6. Keep the existing no-cadence behavior covered by `TestTrunkProofLagFiresAtNinetyFiveMinutesUnprovedAge`, `TestTrunkProofLagStaysQuietAcrossTwoWorkingProofs`, and `TestTrunkProofLagRule`; do not weaken their 95-minute assertions.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `just format && just pack-sync && go -C tools/tillr test -timeout 60s ./watch -run 'HeavyCadence|ThresholdFromHeavyCadence|WatchDurationAndProjectionSchema' && go -C tools/tillr-watch test -timeout 60s . -run '^(TestTrunkProofLagFiresAtNinetyFiveMinutesUnprovedAge|TestTrunkProofLagStaysQuietAcrossTwoWorkingProofs|TestTrunkProofLagRule|TestTrunkProofLag.*HeavyCadence)$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** A `heavy_cadence` projection reads the existing gate policy parser and returns no added interval for a missing file, absent or zero interval, while unreadable, non-object, or invalid policy input becomes an unreadable `heavy_cadence` projection and never a 95-minute fallback.
  - **c2:** `when.threshold_from_heavy_cadence` defaults to false and is accepted only on `lag_behind` with `threshold_duration` and the `heavy_cadence` projection; live loading and lint refuse each other use.
  - **c3:** With the key enabled, `lag_behind` and `{{when.threshold_duration}}` use `threshold_duration + interval_minutes`; without the key or a positive interval they use `threshold_duration`, and tuning the key false restores the literal threshold without changing the duration or commit semantics.
  - **c4:** The canonical shipped rule keeps 95 minutes as the proof-wait allowance, declares the projection and derivation, documents the addition, and `just pack-sync` updates the pack mirror identically.
  - **c5:** Temporary-fixture tests cover every policy-state row and load refusal, the 120-minute boundary at 215 minutes, the tuned-off boundary at 95 minutes, and the named existing 95-minute regressions; the targeted verification command passes.
