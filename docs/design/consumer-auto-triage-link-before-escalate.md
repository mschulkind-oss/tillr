---
title: "Consumer auto-triage links existing open root-cause items before escalating"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - watch
  - triage
  - consumer-repo
  - design
summary: "In a consumer repository lacking tillr source, RouteAutoItems and Loop.dispatchAlertTriage run deterministic existing-item lookup before the D-OD8 consumer-core escalation guard. An existing open item covering the same root cause (non-terminal exact watch dedup key or slow-check drift ID in Tiers 1-2, or non-terminal, non-closed, non-not-started, non-self recorded blocker or trunk-fault item covering the extracted failing check or test case in Tiers 3-4) is linked via Evaluator.LinkAutoItem without filing a new item; unmatched core rules still escalate under D-OD8 with zero local item filings."
depends-on:
  - landing-principles.md
  - operator-decisions-inside-tillr.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/whale-operating-model-and-alert-escalation.md
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md
  - ../reference/tillr-watch/repeated-refusal-shared-cause.md
vantage:
  status-chip: true
---

# Consumer auto-triage links existing open root-cause items before escalating

**Status:** 2026-12-22. Decided; not built (verified against `3537bed9b836829a43a22f16795490721fc858ee`). [`D-CTL1`](#D-CTL1) through [`D-CTL4`](#D-CTL4) in the [Decision Ledger](#6-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. No new owner ruling is recorded here; standing owner rulings ([`R-OD1`](./operator-decisions-inside-tillr.md#1-the-ruling), [`R-AT1`](../reference/tillr-alert-triage-seat.md#R-AT1), [`R-AT5`](../reference/tillr-alert-triage-seat.md#R-AT5), [`R-AT6`](../reference/tillr-alert-triage-seat.md#R-AT6), and operating rulings [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [§2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), and [the open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) govern the constraints.

> **In short.** When a consumer repository already has an open item fixing the trunk fault behind a `drain-repeated-refusal`, `drain-item-fifth-attempt`, or other `auto-item` watch alert, `tillr-drain` links the alert to that open item instead of escalating it to `operator-session`. `D-OD8` still forbids **filing** an unbuildable local `tillr` item when no open item matches.

**Needs your ruling:** None. Under [the open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing rulings (`R-OD1`, `R-AT1`, `R-AT5`, `R-AT6`, language-agnostic core) and the operator request settle the policy; the deterministic matching rules below are overturnable designer's decisions. The separate question of whether trunk-obstacle refusals should hold dependent items until the trunk-fix item lands is explicitly out of scope here (tracked separately).

**Reads with:** [Operator decisions inside tillr](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) (`D-OD8`), [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md#32-deduplicated-auto-item-filing-and-quietre-wake-lifecycle) (`D-WO3`), [Alert deduplication and reminder lifecycle](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) (`D-TW-AF2`, `D-TW-AF5`), [Repeated refusal shared cause](../reference/tillr-watch/repeated-refusal-shared-cause.md) (`D-TW-RRS1`–`D-TW-RRS5`), and [Alert triage seat](../reference/tillr-alert-triage-seat.md).

---

## 1. Diagnosis on `3537bed9b836829a43a22f16795490721fc858ee`

Two separate consumer-core guards escalate shipped `auto-item` watch alerts before any root-cause item lookup runs, and the only existing lookup cannot match an open trunk-fault item:

1. **`RouteAutoItems` escalates shipped core rules before looking up existing items.** In [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go), step 1 checks `opts.ConsumerRepo && isConsumerCoreRule(r) && !consumerItemRuleIDs[ep.RuleID]` and calls `eval.PromoteAutoItemConsumerEscalation` (`"consumer repository lacks tillr source for core rule %s (%s); refusing to file unbuildable tillr code item (D-OD8)"`) before step 2 calls `findOpenAutoItem`. Because [`tools/tillr-watch/rules/drain-repeated-refusal.toml`](../../tools/tillr-watch/rules/drain-repeated-refusal.toml) declares `scope = "core"` and is absent from `consumerItemRuleIDs` (which holds only `drain-item-fifth-attempt`, `fast-gate-run-slow`, and `fast-gate-median-slow`), `drain-repeated-refusal` escalates immediately without checking for an open item covering its failing check or test.
2. **`Loop.dispatchAlertTriage` escalates deferred consumer-core rules without an existing-item check.** [`tools/tillr-watch/rules/drain-item-fifth-attempt.toml`](../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) is in `consumerItemRuleIDs`, so `RouteAutoItems` skips step 1, misses step 2 when no `watch:drain-item-fifth-attempt:<item_id>` dedup key exists, has no template in step 3, and defers the episode for `SeatTriage`. In [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), `Loop.dispatchAlertTriage` then computes `consumerCore := l.consumerCoreRuleIDs(ctx)` via `alertroute.ConsumerCoreSkipRules` ([`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go)), which calls `isConsumerCoreRule`. Because `isConsumerCoreRule` excludes only `consumerCoreRulePathIDs` (`fast-gate-run-slow`, `fast-gate-median-slow`), `consumerCore["drain-item-fifth-attempt"]` is true, so `dispatchAlertTriage` calls `consumerCoreEscalation` and `eval.RecordTriage` with `Outcome: "escalated"` without checking whether an open trunk-fault item already covers the refused item's failing check or test. (The same gap also hits any resolved-uninvestigated consumer-core episode skipped by `RouteAutoItems`'s `ep.State != "open"` filter.)
3. **`findOpenAutoItem` only checks exact watch dedup keys and slow-check IDs.** In [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go), `findOpenAutoItem` queries `request_words.dedup_key = 'watch:<rule_id>:<subject_key>'` and, for `isSlowCheckDriftRule`, `items.item_id` matching `slow-check-<slug>`. An open trunk-fault item in a consumer repository—whether a generated `fixer-main-*` / `repair-disabled-*` item (whose `item_criteria` row `criterion_id = 'trunk-green'` lists `(red: <check_id>, ...)`), an item filed with `items.trunk_repair = 1` (`tillr item request --trunk-repair`), or a local `item-request-*` fixing the failing check or test—carries no `watch:drain-repeated-refusal:...` or `watch:drain-item-fifth-attempt:...` dedup key, so `findOpenAutoItem` never finds it.

---

## 2. Link-before-escalate ordering (`D-CTL1`)

*Designer's decision (`D-CTL1`, 2026-12-22, from an operator-filed request; not an owner ruling, and the owner may overturn it). Narrowly refines [`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) and [`D-WO3`](../reference/whale-operating-model-and-alert-escalation.md#D-WO3) for existing-item linking.*

`D-OD8` prohibits a consumer repository from **filing** an unbuildable local `tillr`-source item. Linking an alert to an open item that already exists in the consumer repository's own queue does not file a local `tillr`-source item and directly upholds [`R-OD1`](./operator-decisions-inside-tillr.md#1-the-ruling) and [`R-AT1`](../reference/tillr-alert-triage-seat.md#R-AT1).

1. **Swap existing-item lookup ahead of the consumer-repo guard in `RouteAutoItems`.** For every open, unlinked `auto-item` episode in [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go):
   1. Call `FindOpenAutoItem(ctx, s, ep)` ([§3](#3-deterministic-root-cause-matching-d-ctl2)).
   2. If a non-empty `existingID` is returned: append evidence idempotently via `appendAutoItemEvidence` (which already treats `sql.ErrNoRows` on `request_words` as a clean no-op for generated items such as `fixer-main-*`), link via `eval.LinkAutoItem` with `LinkKind: "linked"`, `OutcomeKind: "fix-fault"`, `By: "tillr-drain"`, record `res.Linked`, and `continue`.
   3. Otherwise, apply the `D-OD8` consumer-repo escalation guard (`opts.ConsumerRepo && isConsumerCoreRule(r) && !consumerItemRuleIDs[ep.RuleID]`): call `eval.PromoteAutoItemConsumerEscalation`, record `res.Escalated`, and `continue`.
   4. Otherwise, proceed to deterministic template filing (`r.Delivery.Template != nil`) and `SeatTriage` deferral (`res.Deferred`) unchanged.
2. **Guard the `consumerCore[ep.RuleID]` branch in `Loop.dispatchAlertTriage`.** In [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go):
   - Open episodes linked by `l.routeAutoItems(ctx)` already receive `triage_state = 'settled'` from `Evaluator.LinkAutoItem` ([`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go)), so `watch.ReadEligibleTriageEpisodes` no longer returns them to `dispatchAlertTriage`.
   - For any episode that still reaches `if consumerCore[ep.RuleID]` in `dispatchAlertTriage` (for example, a resolved-uninvestigated episode that `RouteAutoItems` skipped because `ep.State != "open"`), call `alertroute.FindOpenAutoItem(ctx, wStore, ep)` first. If it returns an open item, call `alertroute.AppendAutoItemEvidence` and `eval.LinkAutoItem` (`LinkKind: "linked"`, `OutcomeKind: "fix-fault"`, `By: "tillr-drain"`) and `continue`; only when no open item matches does `dispatchAlertTriage` call `consumerCoreEscalation` and `eval.RecordTriage(..., Outcome: "escalated")`.
3. **Unmatched consumer-core alerts keep `D-OD8` unchanged.** When `FindOpenAutoItem` returns `""`, consumer repositories still escalate without filing any local queue item. In tillr-source repositories (`ConsumerRepo == false`), running `FindOpenAutoItem` ahead of template filing and `SeatTriage` uses the same single code path and avoids duplicate filings when an open trunk-fault item already exists.

---

## 3. Deterministic root-cause matching (`D-CTL2`)

*Designer's decision (`D-CTL2`, 2026-12-22, from an operator-filed request; not an owner ruling, and the owner may overturn it).*

`FindOpenAutoItem(ctx context.Context, s *store.Store, ep watch.EligibleTriageEpisode) (string, error)` reads only SQLite store state in a single `s.ReadTx` (no subprocesses, no Git commands, no worktree reads, no title-only fuzzy matching).

### 3.1 Eligible target items

Every candidate item considered by Tiers 1–4 must exist in `items` and be non-terminal (`!declared.Parsed.IsFinished(state)`, using `definition.ForReader`). In addition, Tiers 3 and 4 exclude:

- closed states (`state == declared.Parsed.Closed` or `state == "closed"`),
- `not-started` items (matching `findOpenTestFixer` in [`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go)), and
- any item in the alert's own refused-subject set (an item-keyed alert such as `drain-item-fifth-attempt` never self-links to its own subject item, and `drain-repeated-refusal` never links to one of the refused items that merely suffered the shared failure).

When checking `items.trunk_repair`, probe `pragma_table_info('items')` for the `trunk_repair` column first (matching `readTrunkRepair` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) so unmigrated stores default `trunk_repair` to `false` without error.

### 3.2 Four-tier lookup precedence

`FindOpenAutoItem` evaluates four tiers in strict order and returns the first match:

| Tier | Applies to | Deterministic match rule |
| :--- | :--- | :--- |
| **Tier 1: Exact watch dedup key** | All rules (existing) | Open item in `request_words` with `dedup_key = AutoItemDedupKey(ep.RuleID, ep.SubjectKey)` (`watch:<rule_id>:<subject_key>`), ordered by `items.updated_at ASC, request_words.item_id ASC`. |
| **Tier 2: Slow-check drift ID** | `isSlowCheckDriftRule(ep.RuleID)` (existing) | Open item in `items` with `item_id = slowCheckBaseID(ep.SubjectKey)` or `item_id GLOB baseID + "-[0-9]*"`, ordered by `item_id ASC`. |
| **Tier 3: Recorded explicit blocker on refused item(s)** | Item-subject refusal alerts (`drain-item-fifth-attempt`, or any episode whose subject resolves to a row in `items`) and `drain-repeated-refusal` | Extract the refused item set `R`: for an item-subject rule, `R = {subjectItemID(ep)}` (`item_id` from `ep.VariablesJSON` when present, otherwise `ep.SubjectKey`); for `drain-repeated-refusal` (where `extractVariables` in [`tools/tillr/watch/variables.go`](../../tools/tillr/watch/variables.go) persists only `{"cause":"<shared-cause>"}` in `ep.VariablesJSON` and `distinct_values` is an interpolation-only rendering variable in [`tools/tillr/watch/bundle.go`](../../tools/tillr/watch/bundle.go)), decode `ep.BundleJSON` into `watch.Bundle`. When `Bundle.Omitted.Events == 0` and `Bundle.Events` contains at least one `kind == "drain.refusal"` entry, collect those `seq` values and join them to `events.seq` to read `json_extract(payload, '$.item_id')`. Whenever `Bundle.Omitted.Events > 0` (partial tail truncation under the 8192-byte bundle budget), `Bundle.Events` holds no `drain.refusal` entries, or `ep.BundleJSON` cannot be decoded, reconstruct the complete set `R` directly from `events` using the rule's own reset and 24-hour window ([`tools/tillr-watch/rules/drain-repeated-refusal.toml`](../../tools/tillr-watch/rules/drain-repeated-refusal.toml)): find `resetSeq` (the latest `land.landing` with `json_extract(payload, '$.result') = 'landed'` at `seq < ep.OpenedSeq`, or `0` if none), set `upperSeq` to the newest `Bundle.Events` `seq` when present (or, when `Bundle.Events` is empty, strictly before the first landed `land.landing` at `seq > ep.OpenedSeq`, or unbounded if none), read `anchorTS` from `events.ts` (Unix milliseconds) at `upperSeq` (or the latest matching `drain.refusal` / `ep.OpenedSeq`), and query `drain.refusal` rows with `seq > resetSeq` (and `seq <= upperSeq` when bounded, and `ts >= anchorTS - 24h` in milliseconds when `anchorTS > 0`) whose `payload.refusal_causes` JSON array contains a `storelog.RefusalCause` object whose `cause` string equals `ep.SubjectKey`, reading each row's `json_extract(payload, '$.item_id')`. For each `sid` in `R`, check in order: (a) `item.ReadWaitingOn(rd, sid)` where `wait.Waiter` has prefix `"item:"` and names an eligible Tier 3–4 target `dep`; (b) the latest `drain.refusal` event for `sid` (`WHERE kind = 'drain.refusal' AND json_extract(payload, '$.item_id') = ? ORDER BY seq DESC LIMIT 1`) where `payload.fixer_item` or `payload.defect_item` names an eligible Tier 3–4 target; (c) `item_edges` (`WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), 'blocked_by') IN ('blocked_by', 'after') ORDER BY blocked_by ASC`) pointing to an eligible Tier 3–4 target that is a trunk-repair item (`items.trunk_repair = 1`, `fixer-main-*`, or `repair-disabled-*`). When `|R| > 1`, require all refused items that record a blocker to agree on one target (or intersect to a single common blocker; break ties by queue priority below, never linking to an item in `R`). |
| **Tier 4: Open trunk-fault item covering the extracted failing check(s) or test case(s)** | Alerts yielding at least one failing check ID or failing test/case name | Extract `(failingChecks, failingCases)` per [§3.3](#33-extracting-failing-checks-and-test-cases) and match open eligible items across sub-tiers **4a → 4b → 4c** per [§3.4](#34-tier-4-root-cause-sub-tiers-and-tie-breaking). |

### 3.3 Extracting failing checks and test cases

Extraction uses only store fields already recorded by `tillr-drain` and `tillr-watch`:

1. **Gate cause in `ep.SubjectKey` (covers `drain-repeated-refusal`):** When `strings.HasPrefix(ep.SubjectKey, "gate:")` and `ep.SubjectKey != "gate:no-verdict"`, strip `"gate:"` and split on `":"`. The first non-empty segment is a failing check ID (`GateRefusalCauses` in [`tools/tillr-drain/internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go), [`D-TW-RRS5`](../reference/tillr-watch/repeated-refusal-shared-cause.md#D-TW-RRS5)); if a second non-empty segment is present, it is a failing test/case name. Non-`gate:` causes (`staging:...`, `verify-not-done:...`, `land`, `no-op`) yield no gate check or case from `SubjectKey` alone (they may still match via Tier 1 or Tier 3).
2. **Latest `drain.refusal` on an item subject (covers `drain-item-fifth-attempt`):** When the episode's subject item exists in `items`, read its latest `drain.refusal` event (`WHERE kind = 'drain.refusal' AND json_extract(payload, '$.item_id') = ? ORDER BY seq DESC LIMIT 1`; note `RefusalPayload` in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go) carries `failing_checks`, `checks`, and `refusal_causes`—where `refusal_causes` is a JSON array of `storelog.RefusalCause` objects `{"cause": "<string>"}` from [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go), not bare strings—while the run ID is `events.object_id`). Collect:
   - check IDs from `payload.failing_checks`, `payload.checks[].failing[].id`, `payload.checks[].check_id` (skipping bare `"gate:"` wrapper entries when `failing` is empty), and the first segment after `"gate:"` in each decoded `payload.refusal_causes[].cause` string starting with `"gate:"` (excluding `"gate:no-verdict"`);
   - case names from `payload.checks[].failing[].cases[].name` and the second segment of each decoded `payload.refusal_causes[].cause` string of the form `gate:<check_id>:<case_name>...`.
3. **Active trunk `drain.obstacle-hold` on an item subject:** If the subject item has a `drain.obstacle-hold` event (`WHERE kind = 'drain.obstacle-hold' AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.kind') = 'trunk' ORDER BY seq DESC LIMIT 1`, matching `obstacles.Hold` in [`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go)) with no higher-`seq` `drain.obstacle-hold-cleared` event for the same item, also collect `payload.checks`.

Deduplicate and sort `failingChecks` and `failingCases`. If both sets are empty, Tier 4 returns `""` (no speculative match).

### 3.4 Tier 4 root-cause sub-tiers and tie-breaking

Evaluate eligible open items in three strict sub-tiers (a match in an earlier sub-tier always beats a later sub-tier):

- **Sub-tier 4a — Generated trunk fixer (`fixer-main-*` or `repair-disabled-*`):** Read `item_criteria.text` where `criterion_id = 'trunk-green'` and parse the `(red: <check_id>, ...)` check list (the same format parsed by `fixer.FixerChecks` in [`tools/tillr-drain/fixer/fixer_wait.go`](../../tools/tillr-drain/fixer/fixer_wait.go)). A fixer matches when `failingChecks` is non-empty and every extracted check in `failingChecks` appears in the fixer's red-check list.
- **Sub-tier 4b — Explicit trunk-repair item (`items.trunk_repair = 1`):** Read the item's `title`, `prose`, `item_criteria.text`, `request_words.words`, and `request_words.dedup_key`. The item matches when at least one extracted `caseName` or `checkID` appears as a token-bounded identifier (bounded on both sides by start/end of text or a non-identifier character, excluding ASCII letters, digits, `_`, `-`, and `.` for check IDs and excluding ASCII letters, digits, and `_` for test case names) in any of those fields.
- **Sub-tier 4c — Open request/item naming the failing test case or check with explicit fix/trunk-obstacle intent:** Read `title`, `prose`, `item_criteria.text`, `request_words.words`, and `request_words.dedup_key`.
  - Match immediately if `request_words.dedup_key` contains an exact token-bounded `caseName` or `checkID` (for example, an operator-filed `trunk-obstacle:<check_id>` dedup key).
  - Otherwise, require **both**: (1) a token-bounded occurrence of an extracted `caseName` (checked first across all candidates so case-specific fixes beat broader check-level items) or an extracted `checkID`, **and** (2) explicit fix, repair, or trunk-obstacle intent (such as `fix`, `repair`, `unbreak`, `deflake`, `quarantine`, `resolve`, `broken on trunk`, `trunk-obstacle`, `trunk obstacle`, `trunk fault`, `red on trunk`) in `title`, a matching `item_criteria.text`, or the matching line/sentence of `prose` or `request_words.words`. This mirrors the strict fix-intent rule of `itemFixesTest` in [`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go) so an ordinary feature item that merely mentions a gate check in its verification text is never falsely linked.

**Deterministic tie-breaking within a sub-tier:** Prefer `state == 'in-progress'` over `state == 'in-queue'` over other eligible open states, then `items.rank ASC`, then `items.item_id ASC`.

---

## 4. Preserved invariants and boundaries (`D-CTL3`, `D-CTL4`)

### 4.1 Lifecycle and consumer safety invariants (`D-CTL3`)

*Designer's decision (`D-CTL3`, 2026-12-22, from an operator-filed request; not an owner ruling, and the owner may overturn it).*

1. **No local item filing for shipped core rules in consumer repos.** `RouteAutoItems` template filing, `RouteWithOptions` resolved-alert filing ([`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go)), and `Loop.fileTriageDefectForRule` ([`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) keep their `D-OD8` refusal unchanged.
2. **Linking never settles an episode.** Both `RouteAutoItems` and `dispatchAlertTriage` link through `Evaluator.LinkAutoItem` ([`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go)), writing `settlement_state = 'investigated'`, `triage_state = 'settled'`, `tracking_item_id`, and an `alert_item_links` row (`relation = 'fix-fault'`). Existing [`D-TW-AF2`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) and [`D-TW-AF5`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) rules keep reminders quiet while the linked item progresses, re-wake `operator-session` immediately if the linked item stalls, blocks, closes without landing, or recurs after landing, and auto-settle once the linked item lands and the alert clears.
3. **Language-agnostic core.** Matching relies solely on `tillr` store nouns (`check_id`, `case.name`, `refusal_causes`, `trunk-green`, `trunk_repair`, `waiting_on`, `item_edges`, `request_words`), with zero language- or runner-specific branches ([operating rulings §2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)).
4. **Out-of-scope question untouched.** Whether trunk-obstacle refusals should hold dependent items until the trunk-fix item lands is tracked separately and is not altered by this change.

### 4.2 Architecture and pack-sync boundaries (`D-CTL4`)

*Designer's decision (`D-CTL4`, 2026-12-22, from an operator-filed request; not an owner ruling, and the owner may overturn it).*

- **`tools/tillr-drain/internal/alertroute` stays a layer-0 leaf.** [`tools/tillr-drain/internal/alertroute/doc.go`](../../tools/tillr-drain/internal/alertroute/doc.go) declares `// tillr-arch: layer=0` with no internal imports, enforced by `TestArchitecture` (`checkArchDAG`) in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go). All root-cause lookup helpers live inside `tools/tillr-drain/internal/alertroute/` (editing `auto_item.go` and optionally adding a focused helper file in `internal/alertroute/`) and use only already-allowed packages (`store`, `definition`, `item`, `watch`, and Go standard library), with zero imports of `tools/tillr-drain/drain` (`D-GR47`) or other `tools/tillr-drain/internal/*` packages.
- **No new production `.go` file in `tools/tillr-drain/drain/`.** `checkDrainFiles` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) enforces a fixed `drainAllowlist`; edits in `drain/` modify only the existing [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go).
- **Pack mirror synced.** Run `just pack-sync` in the build commit so `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` stays identical to `tools/tillr-drain/`.

### 4.3 Rejected alternatives

- **Add `drain-repeated-refusal` to `consumerItemRuleIDs` or `consumerCoreRulePathIDs` so `SeatTriage` runs in consumer repos.** `drain-repeated-refusal` can also fire on `tillr`-internal causes (`staging:...`, `land`, `no-op`, verifier faults) that a consumer repo cannot build a local fix for, and spawning an LLM `SeatTriage` run for every known trunk fault burns tokens on a deterministic store join (`R-OD1`, [operating rulings §0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing)).
- **Link to the sole open `trunk_repair = 1` item without matching a check or test name.** Produces false links whenever a feature item fails on an unrelated check while an unrelated trunk repair happens to be open (`R-AT5`).
- **Match open items by free-text title similarity or unguarded substring match.** Violates the existing triage rule against title-similarity matching and risks linking alerts to ordinary feature items that mention a check name in passing.

---

## 5. Verification requirements for the build

The build commit must include failing-first unit and integration tests covering:

1. **Consumer `drain-repeated-refusal` links before escalating (`RouteAutoItems`):** With `ConsumerRepo: true`, an open `drain-repeated-refusal` alert with `subject_key = "gate:<check_id>"` or `"gate:<check_id>:<case_name>:<assertion>"` links to:
   - an open generated `fixer-main-*` item whose `trunk-green` criterion lists `(red: <check_id>)` (4a);
   - an open `item-request-*` with `trunk_repair = 1` naming `<check_id>` or `<case_name>` (4b);
   - an open `item-request-*` (with `trunk_repair = 0`) naming `<check_id>` or `<case_name>` with fix/trunk-obstacle intent (4c);
   and in each case sets `tracking_item_id`, `triage_state = 'settled'`, `settlement_state = 'investigated'`, writes `alert_item_links`, appends evidence to `request_words` when present, creates zero new items, and performs zero Rung 2 escalations.
2. **Consumer `drain-item-fifth-attempt` links before escalating (`RouteAutoItems` and `Loop.dispatchAlertTriage`):** With `ConsumerRepo: true`, an open or resolved-uninvestigated `drain-item-fifth-attempt` alert on `item-A` links to an existing open trunk-fault item (via Tier 3 explicit `waiting_on` / `fixer_item` / `item_edges`, or via Tier 4 from `item-A`'s latest `drain.refusal` / active `kind = "trunk"` `drain.obstacle-hold`) instead of escalating via `consumerCoreEscalation`, and never self-links to `item-A`.
3. **Negative / non-match safety:**
   - An ordinary feature item mentioning `<check_id>` without fix/trunk-obstacle intent is NOT matched.
   - A `closed`, `landed`, or `not-started` trunk-fault item is NOT matched.
   - When no open item matches, `ConsumerRepo: true` preserves `D-OD8` escalation (`PromoteAutoItemConsumerEscalation` for `drain-repeated-refusal` and `consumerCoreEscalation` for `drain-item-fifth-attempt`) with zero local items filed.
4. **Architecture and pack parity:** `TestArchitecture` in `tools/tillr-drain` passes, targeted tests in `tools/tillr-drain/internal/alertroute` and `tools/tillr-drain/drain` pass, and `just pack-sync` leaves the mirror clean.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (synthesized from an operator-filed request and standing owner rulings on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-CTL1"></a>**D-CTL1** | **Designer's decision, from an operator-filed request; the owner may overturn it.** Run `FindOpenAutoItem` ahead of the `D-OD8` consumer-repo escalation guard in `RouteAutoItems` (`tools/tillr-drain/internal/alertroute/auto_item.go`) and ahead of `consumerCoreEscalation` in `Loop.dispatchAlertTriage` (`tools/tillr-drain/drain/alert_triage.go`). When an open item matches, link via `Evaluator.LinkAutoItem` and append evidence idempotently without escalating or filing; when none matches, preserve `D-OD8` escalation unchanged. | 2026-12-22, designer (operator request; refines `D-OD8`, `D-WO3`) | Stops consumer auto-triage from waking the operator session for alerts whose root cause already has an open local fix item, while keeping `D-OD8`'s ban on filing unbuildable `tillr` items intact. |
| <a id="D-CTL2"></a>**D-CTL2** | **Designer's decision, from an operator-filed request; the owner may overturn it.** Match existing open items in strict four-tier order—preserving existing non-terminal (`!declared.Parsed.IsFinished(state)`) eligibility for Tiers 1–2, and additionally excluding closed (`state == declared.Parsed.Closed` or `"closed"`), `not-started`, and refused-subject self targets for Tiers 3–4: (1) exact `watch:<rule_id>:<subject_key>` dedup key, (2) `slow-check-<slug>` drift ID, (3) recorded explicit blocker (`waiting_on = item:<id>`, latest `drain.refusal` `fixer_item`/`defect_item`, or trunk-repair `item_edges`) on the refused subject item(s) resolved via `ep.VariablesJSON`/`ep.SubjectKey` for item-subject rules or, for `drain-repeated-refusal`, via `Bundle.Events` sequences joined to `events` when `Bundle.Omitted.Events == 0` and otherwise reconstructed from `events` across the active landing-reset/24-hour window by decoding `storelog.RefusalCause` objects in `payload.refusal_causes` and comparing each object's `cause` string, and (4) extracted failing check ID(s) or test case name(s) (decoding `storelog.RefusalCause` objects in `payload.refusal_causes` and reading each object's `cause` string) matched across sub-tiers 4a (generated `fixer-main-*` / `repair-disabled-*` `trunk-green` red checks), 4b (`items.trunk_repair = 1` naming the check or case), and 4c (open item naming the check or case in `dedup_key` or with explicit fix/trunk-obstacle intent), with deterministic queue-priority tie-breaking. | 2026-12-22, designer (operator request) | Deterministically connects `drain-repeated-refusal` and `drain-item-fifth-attempt` to both generated trunk fixers and consumer-filed `item-request-*` trunk-obstacle items using only store state and without title-similarity false positives. |
| <a id="D-CTL3"></a>**D-CTL3** | **Designer's decision, from an operator-filed request; the owner may overturn it.** Keep `D-OD8`'s ban on filing local queue items for shipped core rules in consumer repos, keep `LinkAutoItem` non-settling under `D-TW-AF2`/`D-TW-AF5`, keep matching strictly language-agnostic, and leave dependent-item holding on trunk-obstacle refusals out of scope (tracked separately). | 2026-12-22, designer (operator request; upholds `R-OD1`, `R-AT5`, `R-AT6`, [§2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)) | Preserves alert quiet/re-wake and auto-settlement semantics, avoids silent fallbacks, and keeps this change cleanly bounded. |
| <a id="D-CTL4"></a>**D-CTL4** | **Designer's decision, from an operator-filed request; the owner may overturn it.** Keep `tools/tillr-drain/internal/alertroute` at `layer=0` with no `drain` or `internal/*` imports, modify only allowlisted `tools/tillr-drain/drain/alert_triage.go` inside `drain/`, and sync the packaged mirror under `yolo-packs/tillr/files/local/share/tillr/` via `just pack-sync`. | 2026-12-22, designer (operator request; upholds `TestArchitecture`) | Respects `D-GR47`, `checkArchDAG`, `checkDrainFiles`, and packaged consumer binary parity. |
