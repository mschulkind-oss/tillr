---
title: "Declare named rule thresholds once and print active limits and observed values in watch alerts"
author: "Agent"
date: 2026-11-30
status: in-review
stage: DECIDED
stage-since: 2026-11-30
tags: [tillr, watch, rules, thresholds, overrides, guidance, lint, design]
summary: "Add [rule.thresholds] and [override.thresholds] with threshold.<name> expression operands, expose {{threshold.<name>}} and {{when.threshold*}}/{{when.window}} in guidance text, add watch-lint-repeated-threshold on shipped rules, and update the seven shipped rules that repeat a limit in guidance text so alerts print the active threshold and observed value from one declared number."
next: "Build D-TW-DRT1 through D-TW-DRT4 across tools/tillr/watch and tools/tillr-watch/rules/ (with just pack-sync); the owner may review D-TW-DRT1 through D-TW-DRT4."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#OQ-TW2
  - ../tillr-watch.md#D-TW16
  - ../tillr-watch.md#D-TW43
  - ../tillr-watch.md#D-TW55
  - ../tillr-watch.md#D-TW60
  - ../tillr-watch.md#D-TW73
  - ../tillr-watch.md#D-TW78
  - ../tillr-watch.md#D-TW81
  - ../tillr-watch.md#D-TW83
  - ../tillr-watch.md#D-TW84
  - ../tillr-watch.md#D-TW85
  - ../tillr-watch.md#D-TW88
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
vantage:
  status-chip: true
---

# Declare named rule thresholds once and print active limits and observed values in watch alerts

**Status:** 2026-11-30, verified at `a3f0cb26443a`. Nothing specified in [`D-TW-DRT1`](#D-TW-DRT1) through [`D-TW-DRT4`](#D-TW-DRT4) is built yet (`rg -n 'watch-lint-repeated-threshold|\[rule\.thresholds\]' tools yolo-packs` returns nothing on 2026-11-30, and [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml) still writes `60000` / `90000` in `when` alongside `"60 seconds"` / `"90 seconds"` in `guidance.summary`). Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone decision record answers `conflict-run-item-request-cd8d723323-a1-n2` on `item-request-cd8d723323` and amends [`D-TW16`](../tillr-watch.md#D-TW16), [`D-TW43`](../tillr-watch.md#D-TW43), [`D-TW55`](../tillr-watch.md#D-TW55), [`D-TW60`](../tillr-watch.md#D-TW60), [`D-TW78`](../tillr-watch.md#D-TW78), [`D-TW81`](../tillr-watch.md#D-TW81), and [`D-TW85`](../tillr-watch.md#D-TW85) backward-only with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or existing [`../tillr-watch/`](./decision-record-files.md) records.

> **In short.** When a watch rule writes a numeric limit inside an expression (or `when.threshold_duration`) and repeats that limit as fixed prose in `[rule.guidance]`, a consumer `[[override]]` that raises the limit leaves the alert printing the shipped number, and an alert that omits the observed value hides threshold misfits until an operator opens the rule file. Declaring named thresholds once in `[rule.thresholds]`, referencing `threshold.<name>` in expressions and `{{threshold.<name>}}` (plus `{{when.threshold_duration}}`) in guidance, and refusing repeated literals in shipped rules via `tillr watch lint` keeps every alert's printed limit exact after overrides.

**Why it matters.** On 2026-11-27 at 01:36 ET, a consumer repository with a 7-minute (`420,000 ms`) landing gate fired `fast-gate-run-slow` and `fast-gate-median-slow` on every run and settled four alerts against a check-speed item before reading [`fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml), because the summaries omitted the observed gate time and hardcoded `"60 seconds"` / `"90 seconds"` separately from `event.wall_ms > 60000` / `event.median20_wall_ms > 90000` ([§1](#1-the-2026-11-27-slow-gate-alert-misfit-and-the-definition-conflict)).

**The shape.** Add `[rule.thresholds]` and `[override.thresholds]` (`<name> = <int64>`) with `threshold.<name>` expression operands ([§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1)); extend guidance placeholders with `{{threshold.<name>}}`, `{{when.threshold}}`, `{{when.threshold_commits}}`, `{{when.threshold_duration}}`, and `{{when.window}}` ([§2.2](#22-guidance-placeholders-for-declared-thresholds-and-when-limits-d-tw-drt2)); add `watch-lint-repeated-threshold` on shipped rules ([§2.3](#23-tillr-watch-lint-refusal-watch-lint-repeated-threshold-on-shipped-rules-d-tw-drt3)); and update all seven shipped rules across six files that repeat a limit in guidance text ([§2.4](#24-updating-the-seven-shipped-rules-that-repeat-a-limit-in-guidance-text-d-tw-drt4)).

**Cost.** `Thresholds` parsing, override merging, expression binding, and `definitionHash` / `ruleEqual` support in `tools/tillr/watch`; placeholder expansion and validation in [`bundle.go`](../../../tools/tillr/watch/bundle.go), [`rules.go`](../../../tools/tillr/watch/rules.go), and [`lint_rules.go`](../../../tools/tillr/watch/lint_rules.go); `watch-lint-repeated-threshold` in [`lint.go`](../../../tools/tillr/watch/lint.go) and [`lint_rules.go`](../../../tools/tillr/watch/lint_rules.go); and updates to six `.toml` files under [`tools/tillr-watch/rules/`](../../../tools/tillr-watch/rules/) mirrored by `just pack-sync`.

**Start at** [§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1).

**Needs your ruling:** None. Owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`OQ-TW2`](../tillr-watch.md#OQ-TW2), and [`D-TW73`](../tillr-watch.md#D-TW73) stand unchanged; [`D-TW-DRT1`](#D-TW-DRT1) through [`D-TW-DRT4`](#D-TW-DRT4) in the [Decision Ledger](#5-decision-ledger) are designer decisions answering a 2026-11-27 operator request, not owner rulings, and the owner may overturn any part of them.

**Reads with:** [`../tillr-watch.md`](../tillr-watch.md) ([§4.3](../tillr-watch.md#43-shipped-rules-pack-delivery-and-repository-overrides-d-tw83-to-d-tw87), [§5.1](../tillr-watch.md#51-declarative-rule-schema-d-tw4-oq-tw5), [§5.3](../tillr-watch.md#53-which-rules-belong-to-tillr-and-which-stay-with-a-repository-d-tw83), [§5.5](../tillr-watch.md#55-fast-gate-time-two-rules-and-the-event-they-read-d-tw43), [§7.2](../tillr-watch.md#72-tillr-watch-lint-checking-a-workflows-whole-configuration-before-it-runs-d-tw10)), [`./decision-record-files.md`](./decision-record-files.md) ([`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1)), and [`../tillr-utility-contracts/tillr-watch.md`](../tillr-utility-contracts/tillr-watch.md).

---

## 1. The 2026-11-27 slow-gate alert misfit and the definition conflict

### 1.1 Verbatim operator request (`item-request-cd8d723323`)

> Observed on 2026-11-27 at 01:36 ET in a consumer repository whose landing gate is a 7-minute check: the shipped `fast-gate-run-slow` and `fast-gate-median-slow` rules match `event.wall_ms > 60000`, so they fired on every run. The operator settled these alerts four times against a check-speed item before reading the rule file, because the alert text gave the count but not the threshold, so the misfit was not visible from the alert.
>
> A repository can already change the threshold with an `[[override]]` in its `config/tillr/watch` directory. But in tools/tillr-watch/rules/fast-gate-slow.toml the limit is written twice: inside the `match` expression and again as fixed words in `[rule.guidance] summary`. An override that changes `match` leaves the summary stating the shipped limit, which is worse than not printing it.
>
> Wanted: a rule can declare a named threshold once and use it in both its expression and its guidance text, so the summary always prints the limit in force after overrides. The shipped slow-gate rules print the observed value beside it (for example the run's `wall_ms` or `median20_wall_ms`). `tillr watch lint` refuses a shipped rule whose summary states a number that its expression also states as a literal. Apply the same change to the other shipped rules that repeat a limit in their text, such as `drain-base-replay-slow` ("limit 50m") and `gate-verdict-overdue`.

### 1.2 Why `run-item-request-cd8d723323-a1-n2` stopped on `OBSTACLE: definition`

Inspecting `tools/tillr/watch` and all `49` `.toml` files (`53` rules) in [`tools/tillr-watch/rules/`](../../../tools/tillr-watch/rules/) at `a3f0cb26443a` confirms four closed contracts in [`../tillr-watch.md`](../tillr-watch.md) that the build worker could not invent silently (`conflict-run-item-request-cd8d723323-a1-n2`):

1. **Closed `[[rule]]` and `[[override]]` key sets ([`D-TW16`](../tillr-watch.md#D-TW16), [`D-TW85`](../tillr-watch.md#D-TW85)).** `(c *ruleCheck).load` in [`tools/tillr/watch/rules.go`](../../../tools/tillr/watch/rules.go) calls `root.only("id", "enabled", "scope", "severity", "variables", "source", "reads", "when", "guidance", "delivery")`, and `applyOverrideTable` restricts `[[override]]` to `id`, `enabled`, `scope`, `severity`, `reads`, `when`, `guidance`, and `delivery`. Neither accepts a threshold declaration table.
2. **Closed expression operand grammar ([§5.1](../tillr-watch.md#51-declarative-rule-schema-d-tw4-oq-tw5)).** `(p *parser).value` in [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go) marks any dotted identifier outside `event.*`, `item.*`, `charter.*`, `process.alive`, `process.pid`, `git.ref(...)`, `item.fixer_proved(...)`, `age(...)`, and `empty(...)` as `unsupported = true` (which never matches).
3. **Closed guidance placeholder set ([`D-TW16`](../tillr-watch.md#D-TW16)).** `validGuidancePlaceholder` in [`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go) and `bundle` in [`tools/tillr/watch/bundle.go`](../../../tools/tillr/watch/bundle.go) accept only `{{subject}}`, `{{rule_id}}`, `{{alert_id}}`, `{{count}}`, `{{elapsed}}`, `{{leader}}`, `{{follower}}`, `{{leader_short}}`, `{{follower_short}}`, `{{pair_a}}`, `{{pair_b}}`, `{{distinct_values}}`, `{{var.<name>}}`, and `{{event.<name>}}`. Neither expression-declared thresholds nor `[rule.when]` scalar limits (`threshold_duration`, `threshold`, `threshold_commits`, `window`) can be interpolated into `[rule.guidance]`.
4. **Closed `watch-lint-*` finding table ([§7.2](../tillr-watch.md#72-tillr-watch-lint-checking-a-workflows-whole-configuration-before-it-runs-d-tw10), [`D-TW55`](../tillr-watch.md#D-TW55), [`D-TW60`](../tillr-watch.md#D-TW60)).** [`tools/tillr/watch/lint.go`](../../../tools/tillr/watch/lint.go) defines thirteen `watch-lint-*` constants and no code or matching rule for a shipped rule whose summary repeats a literal limit from its expression or `when` block.

### 1.3 Standing owner rulings preserved

- **[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) (`2026-11-25`, `"ok, so save that"`):** every new `tillr-watch` decision record lives in its own standalone file under `docs/design/tillr-watch/`, with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or existing `docs/design/tillr-watch/*.md` files.
- **[`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (`2026-11-16`, `"Explicitly, we NEVER want fallbacks anywhere in this project."`):** undeclared or unused `[rule.thresholds]` entries and unsupported `{{threshold.*}}` / `{{when.*}}` placeholders fail rule loading and lint rather than falling back to literal text or leaving mistyped `[override.thresholds]` keys silently ignored.
- **[`OQ-TW2`](../tillr-watch.md#OQ-TW2) and [`D-TW73`](../tillr-watch.md#D-TW73):** alerts attach no automatic remedies and no alert text calls a firing condition `"expected"`.

---

## 2. Design (`D-TW-DRT1`–`D-TW-DRT4`)

*Every decision in this section (`D-TW-DRT1` through `D-TW-DRT4`) is a designer decision answering the 2026-11-27 operator request (`item-request-cd8d723323`); none is an owner ruling, and the owner may overturn any part of them.*

### 2.1 Rule schema, override merging, and expression operands (`D-TW-DRT1`)

1. **`[rule.thresholds]` table on `[[rule]]` (amending [`D-TW16`](../tillr-watch.md#D-TW16)).**
   - Add `Thresholds map[string]int64` to `Rule` in [`tools/tillr/watch/rules.go`](../../../tools/tillr/watch/rules.go), and add `"thresholds"` to the allowed top-level `[[rule]]` keys in `(c *ruleCheck).load` (`rules.go`) and `lintRuleMap` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)).
   - When `thresholds` is present on `[[rule]]`, it must be a non-empty TOML table (`map[string]any` with `len > 0`). Each key `<name>` must be an ASCII identifier matching `^[A-Za-z_][A-Za-z0-9_]*$` (`validVarIdent`), and each value must be a signed 64-bit TOML integer (`int64`). Non-tables, empty tables, invalid identifiers, and non-integer values (strings, floats, booleans, arrays, or sub-tables) are refused by `LoadRules` / `LoadRuleLayers` and emit `watch-lint-rule-schema` in `tillr watch lint`.
   - Every numeric operand in the watch expression language (`event.<field>` integers, `age(...)` seconds, and integer literals in [`expression.go`](../../../tools/tillr/watch/expression.go)) is `int64`, so `[rule.thresholds]` holds `int64` numbers only; pattern-level duration limits (`when.threshold_duration`, `when.window`) remain in `[rule.when]` where `[override.when]` already patches them ([§2.2](#22-guidance-placeholders-for-declared-thresholds-and-when-limits-d-tw-drt2)).
2. **`[override.thresholds]` table on `[[override]]` (amending [`D-TW85`](../tillr-watch.md#D-TW85)).**
   - Add `"thresholds"` to the allowed `[[override]]` keys in `applyOverrideTable` (`rules.go`) and `lintRepoRuleFile` (`lint_rules.go`), alongside `reads`, `when`, `guidance`, and `delivery`.
   - When `thresholds` is present on `[[override]]`, it must be a non-empty TOML table of `<ident> = <int64>` entries (validated in `lintRepoRuleFile` with `watch-lint-rule-schema` and in `applyOverrideTable` / `(c *ruleCheck).load`). `applyOverrideTable` shallow-merges `[override.thresholds]` key-by-key onto a clone of the shipped rule's `thresholds` sub-table before `(c *ruleCheck).load` validates the merged rule.
3. **`threshold.<name>` operand in expressions (amending [§5.1](../tillr-watch.md#51-declarative-rule-schema-d-tw4-oq-tw5)).**
   - In `(p *parser).value` ([`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go)), before the `p.unsupported = true` branch, recognize `name == "threshold" || strings.HasPrefix(name, "threshold.")` (without trailing `(...)` call syntax):
     - Extract `key, ok := strings.CutPrefix(name, "threshold.")`. If `!ok || !validVarIdent(key)` (rejecting bare `threshold`, `threshold.`, `threshold.a.b`, and hyphenated `threshold.bad-name`), call `p.fail("threshold reference %q requires threshold.<ident> ([A-Za-z_][A-Za-z0-9_]*)", name)`.
     - Record `key` on `p.thresholds` (`Expression.thresholds []string`) and return an operand closure that reads `v.thresholds[key]` as `int64` (`nil` if unbound), with `termMeta{kind: "threshold"}` (`usesEvent` remains unchanged; `threshold.<name>` is valid on both sides of `==`, `!=`, `<`, `<=`, `>`, `>=` and on the left side of `in [...]`, including projection-only `predicate_match` rules).
   - Add `thresholds map[string]int64` to `expressionValues` and `boundThresholds map[string]int64` to `Expression`, bound at rule-load time (`bindThresholds(r.Thresholds)` on each non-`nil` expression in `r.When.{Match, Reset, ClearWhen, After, ReopenWhen}`):
     - `(e *Expression).Supported()` returns `!e.unsupported && !e.usesAge && len(e.projections) == 0 && (len(e.thresholds) == 0 || e.boundThresholds != nil)`.
     - `(e *Expression).Eval(lookup)` passes `expressionValues{event: lookup, thresholds: e.boundThresholds}`, and `(e *Expression).eval(values)` populates `values.thresholds = e.boundThresholds` whenever `values.thresholds == nil`, so both engine evaluation (`pattern.go`, `projections.go`) and direct `rule.When.Match.Eval(...)` callers evaluate bound thresholds identically.
4. **Bijective cross-check between `[rule.thresholds]` and `[rule.when]` expressions ([`R-TW-DR2`](./decision-record-files.md#R-TW-DR2)).**
   - Every `threshold.<name>` referenced across `r.When.{Match, Reset, ClearWhen, After, ReopenWhen}` must exist in `r.Thresholds`; an undeclared reference is refused on `when.<expr_key>` by `(c *ruleCheck).load` and emits `watch-lint-rule-schema` in `tillr watch lint`.
   - Every `<name>` declared in `r.Thresholds` must be referenced by at least one expression in `r.When.{Match, Reset, ClearWhen, After, ReopenWhen}`; an unreferenced key is refused on `thresholds.<name>` by `(c *ruleCheck).load` and emits `watch-lint-rule-schema` in `tillr watch lint`. A mistyped key in a consumer's `[override.thresholds]` (for example `wall_msec = 480000` on `fast-gate-run-slow`) therefore fails immediately instead of silently leaving `wall_ms = 60000` active.
5. **Live `rule tune`, `definitionHash`, and `evalCache` invalidation.**
   - `RuleStore.Tune` (`setRuleKey` and `EncodeRules` in [`tools/tillr/watch/rule_store.go`](../../../tools/tillr/watch/rule_store.go)) already splits dotted paths and re-encodes nested tables, so `tillr watch rule tune <id> --set thresholds.<name>=<int> --by <who>` updates `[rule.thresholds]` and re-validates through `LoadRuleDocument`.
   - Add `Thresholds map[string]int64 \`json:"thresholds,omitempty"\`` to `ruleDefinitionDigestInput` in `definitionHash` ([`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go)) so changing a threshold value updates `definition_hash` / `eval_definition_hash` while rules without `[rule.thresholds]` retain their existing `definition_hash` unchanged.
   - Extend `ruleEqual` in [`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go) with `maps.Equal(a.Thresholds, b.Thresholds)`, `a.When.ThresholdCommits == b.When.ThresholdCommits`, `a.When.ThresholdDuration == b.When.ThresholdDuration`, `a.Guidance.Summary == b.Guidance.Summary`, `slices.Equal(a.Guidance.Check, b.Guidance.Check)`, and `slices.Equal(a.Guidance.Do, b.Guidance.Do)` so `evalCache` never serves stale subject conditions when thresholds, duration limits, or guidance text change in memory.

### 2.2 Guidance placeholders for declared thresholds and `when` limits (`D-TW-DRT2`)

Amend [`D-TW16`](../tillr-watch.md#D-TW16) backward-only so `[rule.guidance]` (`summary`, `reopen_summary`, `check`, and `do`) accepts five additional placeholder forms, expanded in `bundle` ([`tools/tillr/watch/bundle.go`](../../../tools/tillr/watch/bundle.go)) and validated in both `validGuidancePlaceholder` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go), emitting `watch-lint-empty-guidance`) and `(c *ruleCheck).load` ([`tools/tillr/watch/rules.go`](../../../tools/tillr/watch/rules.go)):

| Placeholder | Valid on a rule iff | Rendered string in `bundle` |
| --- | --- | --- |
| `{{threshold.<name>}}` | `<name>` matches `validVarIdent` and exists in `r.Thresholds` | `strconv.FormatInt(r.Thresholds[name], 10)` |
| `{{when.threshold}}` | `r.When.Threshold > 0` (`count_in_window`, `consecutive_count`, `alternating_pair`) | `strconv.FormatInt(r.When.Threshold, 10)` |
| `{{when.threshold_commits}}` | `r.When.ThresholdCommits > 0` (`lag_behind`) | `strconv.FormatInt(r.When.ThresholdCommits, 10)` |
| `{{when.threshold_duration}}` | `r.When.ThresholdDuration > 0` (`duration_without_event`, `lag_behind`) | `formatRuleDuration(r.When.ThresholdDuration)` |
| `{{when.window}}` | `r.When.Window > 0` | `formatRuleDuration(r.When.Window)` |

- **Exact duration formatting (`formatRuleDuration`).** `parseWindow` in [`tools/tillr/watch/rules.go`](../../../tools/tillr/watch/rules.go) accepts positive whole-number durations in `s`, `m`, or `h`, whereas Go's `time.Duration.String()` formats `50 * time.Minute` as `"50m0s"` and `3650 * time.Second` as `"1h0m50s"`. `formatRuleDuration(d time.Duration) string` formats `d` in the largest exact whole unit in `{h, m, s}`: `strconv.FormatInt(int64(d/time.Hour), 10) + "h"` when `d%time.Hour == 0`, else `strconv.FormatInt(int64(d/time.Minute), 10) + "m"` when `d%time.Minute == 0`, else `strconv.FormatInt(int64(d/time.Second), 10) + "s"` (producing `"50m"` for `50m`, `"3650s"` for `3650s`, and `"24h"` for `24h` as a pure function of `time.Duration`).
- **Why `when.threshold_duration` uses `{{when.threshold_duration}}` rather than duplicating into `[rule.thresholds]`.** On `duration_without_event` rules such as `drain-base-replay-slow` and `gate-verdict-overdue`, `when.threshold_duration` is already the single declared threshold on the rule, and [`D-TW83`](../tillr-watch.md#D-TW83) / [`D-TW85`](../tillr-watch.md#D-TW85) already instruct consumers to override it via `[override.when] threshold_duration = "..."`. Reading `r.When.ThresholdDuration` directly via `{{when.threshold_duration}}` keeps `[override.when] threshold_duration = "..."` and `tillr watch rule tune <id> --set when.threshold_duration="..."` updating both rule evaluation and alert guidance from one declared value.
- **Load-time refusal on `threshold.*` and `when.*` tokens.** In `(c *ruleCheck).load` (`rules.go`), inspect extracted placeholders on `summary`, `reopen_summary`, `check[i]`, and `do[i]`: any token starting with `"threshold."` or `"when."` (or equal to `"threshold"` / `"when"`) that fails the table above calls `g.reject(key, ...)` at load time, while leaving non-`threshold.*` / non-`when.*` behavior of `AgentWatchSpec.Rule` ([`tools/tillr/watch/agent_watch.go`](../../../tools/tillr/watch/agent_watch.go)) unchanged.

### 2.3 `tillr watch lint` refusal `watch-lint-repeated-threshold` on shipped rules (`D-TW-DRT3`)

Amend [`D-TW55`](../tillr-watch.md#D-TW55) and [`D-TW60`](../tillr-watch.md#D-TW60) backward-only:

1. **Finding code.** Add `CodeWatchLintRepeatedThreshold = "watch-lint-repeated-threshold"` to [`tools/tillr/watch/lint.go`](../../../tools/tillr/watch/lint.go).
2. **Scope.** Evaluate `checkShippedRuleRepeatedThresholds` inside `lintShippedRuleData` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)) on every rule loaded from `ShippedFS` (`source = "shipped:<file>"`), before repository `[[override]]` files are merged (skipped when `--no-shipped-rules` is passed). Repository-local `[[rule]]` definitions in `config/tillr/watch/` are not downstream-overridden shipped rules and are not checked for `watch-lint-repeated-threshold`.
3. **AST integer-literal extraction.** In `(p *parser).value` ([`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go)), append each parsed `case "integer":` `int64` literal `n` to `p.integerLiterals` (`Expression.integerLiterals []int64`). Regex strings (`matches "^run-.+-a(5|...)"`), event field names (`median20_wall_ms`), and `threshold.<name>` references are not integer literals and are never added.
4. **Deterministic prose matching.**
   - **Rule A — `guidance.summary` (and `guidance.reopen_summary` when present) versus expression and count limits:**
     1. Collect `limitInts`: every `int64` in `e.integerLiterals` across `r.When.{Match, Reset, ClearWhen, After, ReopenWhen}`, plus `r.When.Threshold` (when `> 0`) and `r.When.ThresholdCommits` (when `> 0`).
     2. Strip every `{{...}}` placeholder span from `summary` (and `reopen_summary`).
     3. Scan the stripped prose for numeric tokens not preceded by an ASCII identifier byte `[A-Za-z0-9_]`: an optional leading `-` (only when not preceded by `[A-Za-z0-9_-]`) followed by `[0-9]+(?:,[0-9]{3})*`, optionally followed by horizontal spaces/tabs and a standalone case-insensitive time unit (`ms`, `millisecond`, `milliseconds`, `s`, `sec`, `secs`, `second`, `seconds`, `m`, `min`, `mins`, `minute`, `minutes`, `h`, `hr`, `hrs`, `hour`, `hours`, not followed by `[A-Za-z0-9_]`).
     4. Remove `,` separators and parse `n` via `strconv.ParseInt(..., 10, 64)`. Build candidate integers `{n}`; if a time unit matched with millisecond factor `multMS` (`1`, `1_000`, `60_000`, `3_600_000`) and `n * multMS` does not overflow `int64`, also add `n * multMS` (milliseconds, catching `"60 seconds"` against `60000`) and, when `(n*multMS)%1000 == 0`, `(n * multMS) / 1000` (seconds, catching `"60m"` against `age(...) > 3600`).
     5. If any candidate integer is in `limitInts`, emit `CodeWatchLintRepeatedThreshold` on `source` naming the rule `id`, guidance field, and matched limit.
   - **Rule B — `guidance.{summary, reopen_summary, check, do}` versus `when.threshold_duration`:**
     1. When `r.When.ThresholdDuration > 0` (`tdMS := r.When.ThresholdDuration.Milliseconds()`), strip `{{...}}` from `summary`, `reopen_summary`, each `check[i]`, and each `do[i]`, and scan for numeric tokens that carry a time unit suffix (`ms`/`s`/`m`/`h` and full words above).
     2. Whenever `n * multMS == tdMS` (catching both `"limit 50m"` / `"exceeded 50m"` against `threshold_duration = "50m"` and `"3,650 s"` against `threshold_duration = "3650s"`, while ignoring unrelated window mentions such as `window = "24h"`), emit `CodeWatchLintRepeatedThreshold` on `source` naming the rule `id`, guidance field, and `when.threshold_duration`.

### 2.4 Updating the seven shipped rules that repeat a limit in guidance text (`D-TW-DRT4`)

Across all `49` files (`53` rules) in [`tools/tillr-watch/rules/`](../../../tools/tillr-watch/rules/), seven rules across six files repeat a threshold limit in `[rule.guidance]` (amending [`D-TW43`](../tillr-watch.md#D-TW43), [`D-TW78`](../tillr-watch.md#D-TW78), and [`D-TW81`](../tillr-watch.md#D-TW81) backward-only). Update those six files and mirror them to `yolo-packs/tillr/rules/` with `just pack-sync` ([`D-TW84`](../tillr-watch.md#D-TW84), [`D-TW88`](../tillr-watch.md#D-TW88)):

1. **`fast-gate-run-slow`** ([`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml)):
   - Add `[rule.thresholds]` with `wall_ms = 60000`.
   - Set `when.match = 'event.wall_ms > threshold.wall_ms'`.
   - Set `guidance.summary = "The fast gate took longer than {{threshold.wall_ms}} ms in {{count}} runs in the last hour; the slowest check was {{subject}} (latest {{event.wall_ms}} ms)."` (printing both the active threshold and observed `wall_ms`).
2. **`fast-gate-median-slow`** ([`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml)):
   - Add `[rule.thresholds]` with `median20_wall_ms = 90000`.
   - Set `when.match = 'event.median20_wall_ms > threshold.median20_wall_ms'` and `when.clear_when = 'event.median20_wall_ms <= threshold.median20_wall_ms'` (binding both predicates to the single declared number).
   - Set `guidance.summary = "The median fast-gate time over the last twenty runs ({{event.median20_wall_ms}} ms) exceeded {{threshold.median20_wall_ms}} ms."` (printing both observed `median20_wall_ms` and the active threshold).
3. **`drain-pass-step-slow`** ([`tools/tillr-watch/rules/drain-pass-step-slow.toml`](../../../tools/tillr-watch/rules/drain-pass-step-slow.toml)):
   - Add `[rule.thresholds]` with `wall_ms = 120000`.
   - Set `when.match = 'event.wall_ms > threshold.wall_ms'`.
   - Set `guidance.summary = "{{count}} loop passes in the last hour took over {{threshold.wall_ms}} ms; the pass step that took the time was {{subject}} (latest pass {{event.wall_ms}} ms, that step {{event.slowest_step_ms}} ms)."`
4. **`drain-ended-work-large`** ([`tools/tillr-watch/rules/drain-ended-work-large.toml`](../../../tools/tillr-watch/rules/drain-ended-work-large.toml)):
   - Add `[rule.thresholds]` with `kept_bytes = 1048576`.
   - Set `when.match = 'event.kept_bytes > threshold.kept_bytes'`.
   - Set `guidance.summary = "Ended-item save {{subject}} kept {{event.kept_files}} files ({{event.kept_bytes}} bytes), over the {{threshold.kept_bytes}}-byte limit (item {{event.item_id}} on {{event.lane_id}})."`
5. **`drain-process-cpu-high`** ([`tools/tillr-watch/rules/drain-process-cpu-high.toml`](../../../tools/tillr-watch/rules/drain-process-cpu-high.toml)):
   - Add `[rule.thresholds]` with `cpu_percent = 50`.
   - Set `when.match = 'event.role in ["tillr-watch-wait", "tillr-view-serve"] and event.cpu_percent > threshold.cpu_percent'`.
   - Set `guidance.summary = "Process {{event.role}} (PID {{event.pid}}, {{subject}}) used over {{threshold.cpu_percent}}% CPU for {{count}} consecutive 1-minute samples (latest {{event.cpu_percent}}%)."`
6. **`drain-base-replay-slow`** ([`tools/tillr-watch/rules/drain-base-replay.toml`](../../../tools/tillr-watch/rules/drain-base-replay.toml)):
   - Keep `when.threshold_duration = "50m"`.
   - Set `guidance.summary = "Base replay {{subject}} (item {{event.item_id}}, checks: {{event.checks}}) has been running for {{elapsed}} without finishing (limit {{when.threshold_duration}})."`
   - Set `guidance.do = ["Diagnose why base replay {{subject}} on {{event.base_sha}} has exceeded {{when.threshold_duration}} — whether a check is hung or repeated replays are saturating the machine — and fix or track the underlying fault."]`
7. **`gate-verdict-overdue`** ([`tools/tillr-watch/rules/gate-verdict-overdue.toml`](../../../tools/tillr-watch/rules/gate-verdict-overdue.toml)):
   - Keep `when.threshold_duration = "3650s"`.
   - Set `guidance.summary = "Landing gate for {{subject}} ({{event.item_id}} on {{event.lane_id}}) has run for {{elapsed}} with no gate.verdict (limit {{when.threshold_duration}})."` (printing both `{{elapsed}}` and active `limit {{when.threshold_duration}}`).
   - Set `guidance.do = ["Establish why the gate for {{subject}} has produced no gate.verdict past {{when.threshold_duration}} and address the hung check or blocker; this alert attaches no automatic remedy."]`

*(The remaining shipped rules with integer literals in expressions — `drain-base-replay-overlap`, `drain-checkpoint-not-restarted`, `run-model-timeout`, `operator-hand-action-fault`, and `operator-hand-action-item` — interpolate observed `{{event.*}}` values in `summary` without stating the literal threshold, and `drain-item-fifth-attempt` uses a string regex rather than an integer literal.)*

---

## 3. Answering `conflict-run-item-request-cd8d723323-a1-n2` and observable verification

All four questions raised by `conflict-run-item-request-cd8d723323-a1-n2` are answered above (`[rule.thresholds]` / `[override.thresholds]` in [§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1), `threshold.<name>` in [§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1), `{{threshold.<name>}}` and `{{when.*}}` in [§2.2](#22-guidance-placeholders-for-declared-thresholds-and-when-limits-d-tw-drt2), and `watch-lint-repeated-threshold` plus the seven updated rules in [§2.3](#23-tillr-watch-lint-refusal-watch-lint-repeated-threshold-on-shipped-rules-d-tw-drt3)–[§2.4](#24-updating-the-seven-shipped-rules-that-repeat-a-limit-in-guidance-text-d-tw-drt4)). Build verification covers:

1. **Schema, expression, override, and live-tune tests (`tools/tillr/watch`):** loading `[rule.thresholds]`, evaluating `threshold.<name>` on both sides of comparisons, merging `[override.thresholds]`, refusing non-integer/empty/invalid/undeclared/unused thresholds (including mistyped `[override.thresholds]` keys) and invalid `{{threshold.*}}` / `{{when.*}}` placeholders in both `LoadRuleLayers` and `Lint`, updating `definitionHash` and invalidating `evalCache` on threshold changes while keeping `definitionHash` unchanged on rules without `[rule.thresholds]`, and tuning `thresholds.<name>` via `RuleStore.Tune`.
2. **`watch-lint-repeated-threshold` tests (`tools/tillr/watch` and `tools/tillr-watch`):** `Lint` with a `ShippedFS` rule whose `summary` repeats an expression literal directly (`60000`, `1048576`, `50`) or scaled by a time unit (`"60 seconds"` against `60000`), or whose `guidance` repeats `when.threshold_duration` (`"50m"`, `"3,650 s"`), emits `watch-lint-repeated-threshold` and exits `1`; a repository-local `[[rule]]` with the same literal does not emit `watch-lint-repeated-threshold`; and `tillr watch lint` passes (`0` findings) on the repository root and `examples/recorded-verdict`.
3. **Shipped-rule and override integration tests (`tools/tillr-watch`):** `fast-gate-run-slow` and `fast-gate-median-slow` summaries include both observed `wall_ms` / `median20_wall_ms` and active `threshold.wall_ms` / `threshold.median20_wall_ms`, and overriding `[override.thresholds]` (on `fast-gate-run-slow` / `fast-gate-median-slow`) or `[override.when] threshold_duration` (on `drain-base-replay-slow` / `gate-verdict-overdue`) changes both firing thresholds and rendered alert summaries without touching `[override.guidance]`.

---

## 4. Rejected alternatives

*Each disposition below is the designer's evaluation under [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (the owner may overturn any designer disposition).*

| Alternative | Why it fails | Disposition |
| --- | --- | --- |
| **Move `duration_without_event` limits out of `when.threshold_duration` into `[rule.thresholds]`** | A consumer repository that already overrides `[override.when] threshold_duration = "7200s"` under [`D-TW85`](../tillr-watch.md#D-TW85) would overwrite `when.threshold_duration` while leaving `[rule.thresholds]` at the shipped default, causing `summary` to print the wrong limit again. | Rejected ([§2.2](#22-guidance-placeholders-for-declared-thresholds-and-when-limits-d-tw-drt2)). |
| **Compare only exact unscaled integers in `watch-lint-repeated-threshold`** | Misses `"60 seconds"` against `event.wall_ms > 60000` and `"90 seconds"` against `event.median20_wall_ms > 90000` — the exact shipped rules in [`fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml) that motivated `item-request-cd8d723323`. | Rejected ([§2.3](#23-tillr-watch-lint-refusal-watch-lint-repeated-threshold-on-shipped-rules-d-tw-drt3)). |
| **Allow unused keys in `[rule.thresholds]` / `[override.thresholds]`** | A mistyped key in a consumer's `[override.thresholds]` would merge silently without changing any expression, violating the no-silent-fallback discipline of [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2). | Rejected ([§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1)). |
| **Edit `docs/design/tillr-watch.md` inline to add new `D-TW*` anchors** | Violates owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) (`"ok, so save that"`) and the `documents` gate check in [`tools/gate/change_common.go`](../../../tools/gate/change_common.go). | Rejected. |

---

## 5. Decision ledger

Rows below are designer decisions answering the 2026-11-27 operator request (`item-request-cd8d723323`) and `conflict-run-item-request-cd8d723323-a1-n2` within settled owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`OQ-TW2`](../tillr-watch.md#OQ-TW2), and [`D-TW73`](../tillr-watch.md#D-TW73); none is an owner ruling, and the owner may overturn any of them. `Built` is verified against `a3f0cb26443a`.

| ID | Decision | Date | Where | Built |
| --- | --- | --- | --- | --- |
| <a id="D-TW-DRT1"></a>**[D-TW-DRT1](#D-TW-DRT1)** | **Designer's decision from a 2026-11-27 operator request (not an owner ruling; the owner may overturn it).** Amend [`D-TW16`](../tillr-watch.md#D-TW16), [`D-TW85`](../tillr-watch.md#D-TW85), and [§5.1](../tillr-watch.md#51-declarative-rule-schema-d-tw4-oq-tw5) backward-only: add optional non-empty `[rule.thresholds]` and `[override.thresholds]` (`<ident> = <int64>`) to `[[rule]]` and `[[override]]`, support `threshold.<name>` operands in `[rule.when]` expressions, refuse undeclared or unreferenced thresholds in both rule loading and `watch-lint-rule-schema`, include `Thresholds` (`omitempty`) in `definitionHash`, and compare thresholds, `when` limits, and `guidance` in `ruleEqual`. | 2026-11-30, designer | [§2.1](#21-rule-schema-override-merging-and-expression-operands-d-tw-drt1) | No |
| <a id="D-TW-DRT2"></a>**[D-TW-DRT2](#D-TW-DRT2)** | **Designer's decision from a 2026-11-27 operator request (not an owner ruling; the owner may overturn it).** Amend [`D-TW16`](../tillr-watch.md#D-TW16) backward-only: expand and validate `{{threshold.<name>}}` (`strconv.FormatInt`) and `{{when.threshold}}`, `{{when.threshold_commits}}`, `{{when.threshold_duration}}`, and `{{when.window}}` (using exact `{h, m, s}` formatting in `formatRuleDuration`) across `guidance.{summary, reopen_summary, check, do}`, refusing undeclared or unset tokens in both `LoadRules`/`LoadRuleLayers` and `watch-lint-empty-guidance`. | 2026-11-30, designer | [§2.2](#22-guidance-placeholders-for-declared-thresholds-and-when-limits-d-tw-drt2) | No |
| <a id="D-TW-DRT3"></a>**[D-TW-DRT3](#D-TW-DRT3)** | **Designer's decision from a 2026-11-27 operator request (not an owner ruling; the owner may overturn it).** Amend [`D-TW55`](../tillr-watch.md#D-TW55) and [`D-TW60`](../tillr-watch.md#D-TW60) backward-only: add `watch-lint-repeated-threshold` to `tillr watch lint` on `ShippedFS` rules when `guidance.summary` (or `reopen_summary`) states an integer (including `,`-grouped or time-unit-scaled millisecond/second equivalents) matching an expression integer literal or `when.threshold`/`when.threshold_commits`, or when `guidance.{summary, reopen_summary, check, do}` states a duration matching `when.threshold_duration`. | 2026-11-30, designer | [§2.3](#23-tillr-watch-lint-refusal-watch-lint-repeated-threshold-on-shipped-rules-d-tw-drt3) | No |
| <a id="D-TW-DRT4"></a>**[D-TW-DRT4](#D-TW-DRT4)** | **Designer's decision from a 2026-11-27 operator request (not an owner ruling; the owner may overturn it).** Amend [`D-TW43`](../tillr-watch.md#D-TW43), [`D-TW78`](../tillr-watch.md#D-TW78), and [`D-TW81`](../tillr-watch.md#D-TW81) backward-only: migrate `fast-gate-run-slow`, `fast-gate-median-slow`, `drain-pass-step-slow`, `drain-ended-work-large`, and `drain-process-cpu-high` to `[rule.thresholds]` / `threshold.<name>` / `{{threshold.<name>}}` (printing observed `wall_ms` / `median20_wall_ms` beside the active threshold on both slow-gate rules), migrate `drain-base-replay-slow` and `gate-verdict-overdue` to `{{when.threshold_duration}}` (printing `limit {{when.threshold_duration}}` beside `{{elapsed}}` on `gate-verdict-overdue`), and run `just pack-sync`. | 2026-11-30, designer | [§2.4](#24-updating-the-seven-shipped-rules-that-repeat-a-limit-in-guidance-text-d-tw-drt4), [§3](#3-answering-conflict-run-item-request-cd8d723323-a1-n2-and-observable-verification) | No |
