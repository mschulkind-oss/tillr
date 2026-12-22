---
title: "Add the configured heavy-proof cadence interval to the trunk-proof-lag threshold"
author: "Agent"
date: 2026-12-18
status: accepted
stage: DECIDED
stage-since: 2026-12-18
tags: [tillr, watch, drain, proof, alert, cadence, design]
summary: "Proposed, not built: when a repository's config/tillr/gate-policy.json sets heavy_cadence.interval_minutes, trunk-proof-lag is to fire at that interval plus its own measured threshold_duration (95m), so a 120m cadence warns at 215m; with no interval it keeps firing at threshold_duration as today, an unreadable gate policy is an unreadable projection, and a local rule tune can switch the derivation off."
next: "Build D-TW-TPC1 through D-TW-TPC3 in one commit across tools/tillr/watch, tools/tillr-watch/rules/trunk-proof-lag.toml and its tests, with just pack-sync; the owner may review any of them."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW54
  - ../tillr-watch.md#D-TW73
  - ../tillr-watch.md#D-TW83
  - ../tillr-watch.md#D-TW85
  - ./trunk-proof-lag-threshold.md#D-TW-TPL1
  - ./declared-rule-thresholds.md#D-TW-DRT2
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
related:
  - ../../../config/tillr/gate-policy.json
  - ../../../tools/tillr-watch/rules/trunk-proof-lag.toml
vantage:
  status-chip: true
---

# Add the configured heavy-proof cadence interval to the `trunk-proof-lag` threshold

**Status:** 2026-12-18; reconciled 2026-12-22 at `b1172a41f2ab`. Nothing here is built: [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml) still sets only `threshold_duration = "95m"`, and `rg -n 'heavy_cadence|threshold_from_heavy_cadence|testbudgets' tools/tillr/watch tools/tillr-watch` returns nothing. [`OQ-TPL1`](#OQ-TPL1) was pruned on 2026-12-22 under the [open-question gate](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) (see [§5](#5-decision-ledger)), leaving [`D-TW-TPC1`](#D-TW-TPC1) through [`D-TW-TPC3`](#D-TW-TPC3) as the sole settled designer decisions (which the owner may overturn). Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), this standalone record amends [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) backward-only and edits no existing watch document.

> **In short.** In a repository that sets `heavy_cadence.interval_minutes`, a new tip can wait up to that many minutes after the last proof finished before the drain treats it as due for a heavy proof. It is due sooner in some cases: no proof recorded yet, or `commit_threshold` commits landed ([§1](#1-why-the-cadence-interval-belongs-in-the-threshold) lists them). So an unproved trunk can be normal for longer than the `95m` that [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) set from recorded waits taken before any cadence was configured. This record specifies, and does not yet build, that `trunk-proof-lag` add that interval to its own `threshold_duration`. A 120-minute cadence would then warn at 215 minutes, and a repository without an interval would keep warning at 95 minutes. Today both shipped copies of the rule still set the literal `95m`.

**Why it matters.** This repository's [`config/tillr/gate-policy.json`](../../../config/tillr/gate-policy.json) sets `heavy_cadence.interval_minutes` to `120`. A filed operator request (2026-12-18) reports that healthy drains here raise false `trunk-proof-lag` warnings between 95 and 120 minutes, before the next heavy proof is even due. The owner decision [`D-TW73`](../tillr-watch.md#D-TW73) records that no rule or alert text calls a firing alarm "expected", and [§5.3 of the watch design](../tillr-watch.md#53-which-rules-belong-to-tillr-and-which-stay-with-a-repository-d-tw83) treats an alert that is expected as a rule to fix. A warning that fires on a healthy drain is such a rule.

**The shape.** A new `heavy_cadence` projection reads the gate policy, and a new `lag_behind` key, `threshold_from_heavy_cadence`, adds the interval to `threshold_duration` ([§2](#2-the-derived-threshold-d-tw-tpc1)). A malformed gate policy stops the rule with an unreadable-projection error. It never falls back to `95m`. A local `rule tune` that sets the key to `false` turns the derivation off ([§3](#3-what-a-missing-or-broken-policy-and-a-local-override-do-d-tw-tpc2)).

**Cost.** One build commit: the projection and key in `tools/tillr/watch`, the shipped rule and its header comment, the tests named in [§4](#4-build-scope-and-tests-d-tw-tpc3), and `just pack-sync`. Nothing changes in the heavy runner, the cadence policy, or `trunk-proof-stalled`.

**Needs your ruling:** None. [`D-TW-TPC1`](#D-TW-TPC1) through [`D-TW-TPC3`](#D-TW-TPC3) (`3` designer decisions) are the designer's decisions on a filed operator request, not owner rulings, and [`OQ-TPL1`](#OQ-TPL1) is pruned as a designer's decision under the [open-question gate](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn any of them. They follow standing owner rulings [`D-TW73`](../tillr-watch.md#D-TW73), [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), and [`OQ-PR21`](../../tillr/decision-provenance-review.md#OQ-PR21), which this record leaves unchanged.

---

## 1. Why the cadence interval belongs in the threshold

**Terms.**

- **Heavy proof:** the post-merge run of the full check suite that advances `refs/tillr/green` once it passes.
- **Heavy cadence:** the `heavy_cadence` object in [`config/tillr/gate-policy.json`](../../../config/tillr/gate-policy.json). It holds `interval_minutes` and `commit_threshold`, and `testbudgets.ParseHeavyCadenceRaw` in [`tools/tillr/testbudgets/heavy_cadence.go`](../../../tools/tillr/testbudgets/heavy_cadence.go) parses it.
- **Lag:** the age of the oldest commit on `refs/heads/main` that `refs/tillr/green` does not contain. `gitLagWith` in [`tools/tillr/watch/git.go`](../../../tools/tillr/watch/git.go) computes it.
- **Proof-wait allowance** (a term coined here): the `95m` `threshold_duration` that [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) set. It is a historical figure, not a proof duration. It is the longest recorded wait from a landing to the green proof that covered it on a working runner with no cadence configured (`5442.2s`, `90.7m`), rounded up. That measurement dates from 2026-11-26; `heavy_cadence` first appeared in `ff31eff6` (2026-12-03), per `git log -S'heavy_cadence' -- config/tillr/gate-policy.json`.

`ShouldRun` in [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../../tools/tillr-drain/internal/heavycadence/cadence.go) answers `"interval-elapsed"` once `now.Sub(st.LastRunAt) >= interval`. `recordHeavyCadenceRun` in [`tools/tillr-drain/drain/heavycadence_bridge.go`](../../../tools/tillr-drain/drain/heavycadence_bridge.go) writes `LastRunAt` through `heavycadence.RecordRun` when a proof finishes. So the interval counts from the end of one proof. `ShouldRun` only reports whether a proof is due when the drain asks; it does not start a proof or enforce a maximum gap between proofs. It can also answer not due before it looks at the interval, for example `"already-judged-tip"` or `"trunk-proof-disable-commit"`. It can answer due without waiting on the interval: `"interval-elapsed"` is returned at once when `LastRunAt` is zero (no proof recorded yet). When `commit_threshold` is also set, as in this repository (`30`), `ShouldRun` returns `"commit-threshold"` once that many commits have landed, even if the interval has not elapsed, and `"commit-count-unavailable"` when it cannot count them. The answers that make a tip due early only shorten its wait, so the threshold below does not depend on the two cadence triggers being the only ways a tip becomes due. The interval bounds the cadence delay the model below allows for a distinct, eligible tip. It does not bound the actual time until the next proof starts.

**Scheduling model (reasoning from the code, not a measurement).** Take a commit that lands while proof `P1` is running. `P1` does not cover it. The commit waits for the rest of `P1`, then up to the whole interval, then for all of the next proof `P2`. Without a cadence the middle term is zero, and that wait (rest of `P1` plus `P2`, plus any gap before `P2` starts) is what [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) recorded. For a distinct, eligible tip, the cadence adds a modeled delay of at most `interval_minutes` to it. The design therefore adds the interval to the proof-wait allowance.

**What the history does and does not show.** The `33.7m`–`90.7m` waits in [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) run from landing to the covering green proof. They are not sums of two proof durations. They bound nothing beyond the drains recorded on 2026-11-24 and 2026-11-25. So `threshold_duration + interval_minutes` (`215m` for a `120m` cadence) is a historical allowance plus the scheduled delay, not a measured upper bound on healthy lag under a cadence. Once cadence drains have run, the allowance can be re-measured with the [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) command and retuned through `threshold_duration`.

The request's example grace of `+30m` (warning at `150m`) leaves 30 minutes for the part of the wait that is not the interval. Every working-runner wait [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) recorded (`33.7m`–`90.7m`) was already longer than that with no interval at all. Under the scheduling model, a commit that waited that long and then also waited a full interval would trip a `+30m` grace on a healthy drain, which [`D-TW73`](../tillr-watch.md#D-TW73) forbids. The grace is therefore the existing proof-wait allowance, not a new number.

[`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1)'s [out-of-scope list](./trunk-proof-lag-threshold.md#32-out-of-scope-surfaces-and-candidate-note) kept the rule language out of scope only for the request it answered. Its rejected alternatives replace `lag_behind` or move the measured `95m`; this record does neither. It keeps `95m` as the proof-wait allowance and adds the cadence interval, which did not exist in that measurement's regime.

---

## 2. The derived threshold ([`D-TW-TPC1`](#D-TW-TPC1))

*Designer decision on a filed operator request; the owner may overturn it.*

1. **New projection `heavy_cadence`.** A rule may list `heavy_cadence` in `[rule.reads].projections`. The projection reads `<root>/config/tillr/gate-policy.json`, where `<root>` is the root the watch already passes to `gitLagWith`. It parses the file with the existing `testbudgets.ReadHeavyCadenceRepo`, so the engine and the drain read the same policy through one parser.
2. **New `lag_behind` key `threshold_from_heavy_cadence` (boolean, default `false`).** The rule loader refuses the key on any other pattern, on a rule without `threshold_duration`, and on a rule whose reads omit the `heavy_cadence` projection.
3. **Effective threshold.** The condition consults the `heavy_cadence` projection only when the key is `true`, and the result has three cases:
   - The key is `true`, the policy is read successfully, and it reports `interval_minutes > 0`: the duration limit is `threshold_duration + interval_minutes` minutes.
   - The key is `false`, or the key is `true` and the policy is read successfully without a positive interval (no file, no `heavy_cadence` object, `interval_minutes` absent or `0`): the duration limit is `threshold_duration`.
   - The key is `true` and the read fails (`testbudgets.ReadHeavyCadenceRepo` returns an error): there is no duration limit. The rule reports an unreadable projection, as the [§3](#3-what-a-missing-or-broken-policy-and-a-local-override-do-d-tw-tpc2) table says, and never uses `threshold_duration` in its place.

   `threshold_commits` and `mode` keep their meaning, and `lagCondition.fires` compares the lag with the effective duration.
4. **Alert text.** Wherever guidance prints `{{when.threshold_duration}}` (the placeholder from [`D-TW-DRT2`](./declared-rule-thresholds.md#D-TW-DRT2)), it prints the effective duration, so an alert never states a limit that is not in force.
5. **Shipped rule.** `trunk-proof-lag` in [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml) keeps `threshold_duration = "95m"` and gains `threshold_from_heavy_cadence = true` and the `heavy_cadence` projection. Its header comment says that the 95m is the proof-wait allowance measured before cadence was configured and that the configured cadence interval is added to it. With this repository's `120`, the rule warns at `215m`.

---

## 3. What a missing or broken policy and a local override do ([`D-TW-TPC2`](#D-TW-TPC2))

*Designer decision on a filed operator request; the owner may overturn it.*

| Gate policy state | Effective threshold | Why it is not a fallback under [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) |
| :--- | :--- | :--- |
| No `config/tillr/gate-policy.json`, no `heavy_cadence` object, or `interval_minutes` absent or `0` | `threshold_duration` (`95m`) | `ShouldRun` returns `"every-landing"` with no cadence, or never waits on time. The proof-wait allowance was measured in that configuration, so it is the threshold for it, not a substitute for a value that could not be read. |
| File present but unreadable, not a JSON object, or carrying an invalid `heavy_cadence` (the errors `testbudgets.ParseHeavyCadenceRaw` already returns) | None: the rule reports an unreadable `heavy_cadence` projection through the engine's existing `unreadableProjection` path, the same path `check_watermarks` uses | A broken policy is reported, never silently replaced by `95m`. |
| `interval_minutes > 0` | `threshold_duration + interval_minutes` | The derivation itself. |

**Local override.** `tillr watch rule tune trunk-proof-lag --store <store> --by <actor> --set when.threshold_from_heavy_cadence=false` turns the derivation off. The command names its backend with `--store <store>` (the tillr state database) or `--state <file>` (a standalone watch state file), as the `rule tune` usage in [`tools/tillr-watch/main.go`](../../../tools/tillr-watch/main.go) requires; `bindTarget` in [`tools/tillr-watch/state_cli.go`](../../../tools/tillr-watch/state_cli.go) defaults both to empty, and a write with neither is refused. The rule then fires at its `threshold_duration` as written, and that value can be tuned in the same command. A tune that changes only `when.threshold_duration` changes the allowance that the interval is added to. A repository `[[override]]` under [`D-TW85`](../tillr-watch.md#D-TW85) works the same way. `tillr watch rule reset trunk-proof-lag --store <store> --by <actor>` restores the shipped derivation. `RuleStore.Tune` already stores whole rule tables, so no new override storage is needed.

**Commit-only cadence (out of scope, recorded as a candidate).** A policy with `commit_threshold > 0` and no `interval_minutes` delays proofs by commit count, not by time, so no duration can be derived from it. This record leaves that case at `threshold_duration`. A repository using commit-only cadence that sees false lag warnings needs a separate item.

---

## 4. Build scope and tests ([`D-TW-TPC3`](#D-TW-TPC3))

*Designer decision on a filed operator request; the owner may overturn it.*

One commit, with every test using `t.TempDir()` stores and repositories only:

1. **`tools/tillr/watch`:** add the `heavy_cadence` projection (accepted by the projection check in `rules.go` and prepared across `source.go` / `git.go` using `unreadableProjection` on read failure), the `threshold_from_heavy_cadence` key with its load refusals, the effective-duration comparison in `lagCondition.fires`, and effective-duration rendering for `{{when.threshold_duration}}` in `encodeConditionBundle` (`bundle.go`). Add unit tests for each row of the [§3](#3-what-a-missing-or-broken-policy-and-a-local-override-do-d-tw-tpc2) table and for each load refusal.
2. **[`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml):** make the [§2](#2-the-derived-threshold-d-tw-tpc1) item 5 changes, then run `just pack-sync` to update `yolo-packs/tillr/files/local/share/tillr/tillr-watch/rules/trunk-proof-lag.toml`.
3. **Regression test in [`tools/tillr-watch/trunk_proof_rule_test.go`](../../../tools/tillr-watch/trunk_proof_rule_test.go):** with a fixture gate policy of `heavy_cadence.interval_minutes = 120`, an unproved trunk stays quiet at `100m`, `155m` and `214m` and fires at `215m`. With the key tuned to `false`, it fires at `95m`.
4. **Existing tests:** `TestTrunkProofLagFiresAtNinetyFiveMinutesUnprovedAge` and `TestTrunkProofLagStaysQuietAcrossTwoWorkingProofs` (in [`tools/tillr-watch/trunk_proof_rule_test.go`](../../../tools/tillr-watch/trunk_proof_rule_test.go)) and `TestTrunkProofLagRule` (in [`tools/tillr-watch/item_fault_rule_test.go`](../../../tools/tillr-watch/item_fault_rule_test.go)) run without a `heavy_cadence` interval in their fixtures, so their `95m` expectations still hold.

---

## 5. Decision Ledger

Every row is a designer decision on the filed operator request of 2026-12-18 (or the 2026-12-22 open-question-gate pruning of [`OQ-TPL1`](#OQ-TPL1)), not an owner ruling; the owner may overturn any of them. `Built` is checked against `b1172a41f2ab`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-TPC1"></a>**[D-TW-TPC1](#D-TW-TPC1)** | **Designer decision (owner may overturn):** amend [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#D-TW-TPL1) backward-only. A new `heavy_cadence` projection reads `config/tillr/gate-policy.json` through `testbudgets.ReadHeavyCadenceRepo`, and a new `lag_behind` key, `threshold_from_heavy_cadence`, sets the duration limit to `threshold_duration + interval_minutes` when the policy is read and the interval is positive; a failed read is an unreadable projection, not `threshold_duration`. The shipped `trunk-proof-lag` keeps `95m` as the proof-wait allowance (a historical landing-to-green wait, not a proof duration), so a 120m cadence warns at 215m. Alert text prints the effective limit. | 2026-12-18 | [§1](#1-why-the-cadence-interval-belongs-in-the-threshold), [§2](#2-the-derived-threshold-d-tw-tpc1) | no |
| <a id="D-TW-TPC2"></a>**[D-TW-TPC2](#D-TW-TPC2)** | **Designer decision (owner may overturn):** with no policy file, no `heavy_cadence` object or no positive interval, the limit is `threshold_duration`. An unreadable or invalid policy is an unreadable projection, never `95m`. A local `rule tune` or `[[override]]` setting `when.threshold_from_heavy_cadence = false` turns the derivation off. Commit-only cadence stays at `threshold_duration` and is left to a separate item. | 2026-12-18 | [§3](#3-what-a-missing-or-broken-policy-and-a-local-override-do-d-tw-tpc2) | no |
| <a id="D-TW-TPC3"></a>**[D-TW-TPC3](#D-TW-TPC3)** | **Designer decision (owner may overturn):** build in one commit. The engine change and its unit tests go in `tools/tillr/watch`; the shipped rule and `just pack-sync` mirror are updated. The regression test uses a 120m cadence and checks quiet at 100m, 155m and 214m, firing at 215m, and firing at 95m with the derivation tuned off. | 2026-12-18 | [§4](#4-build-scope-and-tests-d-tw-tpc3) | no |
| <a id="OQ-TPL1"></a>[`OQ-TPL1`](#OQ-TPL1) | **Designer's decision (pruned under the [open-question gate](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Both alternatives added when `42dac85d` promoted [`OQ-TPL1`](#OQ-TPL1) violate standing ruling [`D-TW73`](../tillr-watch.md#D-TW73) (`"I never want alerts for expected conditions."`, 2026-11-22) under a `120m` `heavy_cadence`: Option B (keep fixed `95m` and document the mismatch) guarantees false alarms between `95m` and `120m`, and Option A (`interval_minutes + 30m` = `150m`) still false-fires on healthy drains because every uninterrupted working-runner wait measured in [`D-TW-TPL1`](./trunk-proof-lag-threshold.md#21-covering-proof-definition-read-only-measurement-command-and-2026-11-26-result) (`working=10`, `33.7m`–`90.7m`) exceeded `30m` even without a cadence ([Landing Principle 12](../landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it)). [`D-TW-TPC1`](#D-TW-TPC1)–[`D-TW-TPC3`](#D-TW-TPC3) (`threshold_duration + interval_minutes`, `215m` for a `120m` cadence) stand as the designer's engineering decision and may be built on under [`OQ-PR21`](../../tillr/decision-provenance-review.md#OQ-PR21). | 2026-12-22, designer | [§1](#1-why-the-cadence-interval-belongs-in-the-threshold), [§2](#2-the-derived-threshold-d-tw-tpc1) | no |
