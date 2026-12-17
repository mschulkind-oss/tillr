---
title: "Suppress drain-resolved-elsewhere-after-run false alerts on post-run resolving commits"
author: "Agent"
date: 2026-12-09
status: accepted
stage: DECIDED
stage-since: 2026-12-09
tags: [tillr, watch, alerting, resolved-elsewhere, design]
summary: "Adds after.ts on ordered predicate_match and a pre-transaction resolving_commits Git projection (item.resolving_commit_ts) in tools/tillr/watch, and scopes drain-resolved-elsewhere-after-run to charter:git-landing so post-run direct fixes stay quiet while pre-dispatch resolving commits still alert."
next: "Build the watch-engine changes in tools/tillr/watch/, update tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml and tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go, run just format and just pack-sync, and commit the synced yolo-packs/tillr/ mirror."
depends-on:
  - ../tillr-watch.md
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
  - ../../reference/watch-exempt-sync-design-resolved-elsewhere.md#D-RESD2
vantage:
  status-chip: true
---

# Suppress `drain-resolved-elsewhere-after-run` false alerts on post-run resolving commits

**Status:** 2026-12-09, verified at `d4eee750860a`. Decided; implementation has not started (`rg -n 'resolving_commits|resolving_commit_ts|after\.ts' tools/tillr/watch` returns nothing). Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone record lives under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md). Mechanism decision [`D-TW-RECT1`](#D-TW-RECT1) in the [Decision Ledger](#4-decision-ledger) is a **designer's decision** (synthesized from the filed operator request), not an owner ruling; the owner may overturn any part of it.

> **In short.** Add `after.ts` to ordered `predicate_match` rules and a pre-transaction `resolving_commits` Git projection exposing `item.resolving_commit_ts` in `tools/tillr/watch/`, then scope `drain-resolved-elsewhere-after-run` to `charter:git-landing` with `not (item.resolving_commit_ts > after.ts)` so direct fixes landed after worker runs stay quiet while runs dispatched after a resolving commit still alert.

**Why it matters.** When an item fails to converge after worker attempts, an operator or coordinating session may land a direct fix on trunk and mark the item `resolved-elsewhere` with `--resolves-via commit:<sha>`. Because `drain-resolved-elsewhere-after-run` currently checks only whether any `run.allocate` preceded `item.update` (`state == "resolved-elsewhere"`) within 24 hours, every legitimate post-run direct fix opens a false-positive warning and auto-filed triage item even though no worker run was dispatched after the fix landed.

**The shape.** Track `armedAt` (`after.ts`) on `condition` in [`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go) and [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go), resolve candidate `commit:<sha>` committer timestamps (`%ct * 1000`) outside `Store.ReadTx` via `gitCache` in [`tools/tillr/watch/git.go`](../../../tools/tillr/watch/git.go) and [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) (following the existing `readFixerCandidateSHAs` / `readFixerAncestors` pattern), expose `item.resolving_commit_ts` in [`tools/tillr/watch/tillr_source.go`](../../../tools/tillr/watch/tillr_source.go), and update [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) to `scope = "charter:git-landing"` with `reads.projections = ["items", "resolving_commits"]` ([Section 2](#2-watch-engine-and-rule-contract-d-tw-rect1)).

**Cost.** Zero SQLite schema migrations, zero changes to `tools/tillr-item/`, and zero new imports in source-neutral `tools/tillr/watch/` files (`TestSourceNeutralCoreFilesHaveZeroTillrImports` stays green).

**Start at [Section 2](#2-watch-engine-and-rule-contract-d-tw-rect1)** for the watch-engine contract, rule predicate, and edge cases, and [Section 4](#4-decision-ledger) for the provenance of [`D-TW-RECT1`](#D-TW-RECT1).

---

## 1. Context on HEAD and Authority Boundary

Verified at `d4eee750860a` on 2026-12-09:

1. **Where watch evaluation lives.** Rule evaluation, expression parsing, pattern matching, Git projections, and rule schema/lint live in `tools/tillr/watch/` (`eval.go`, `expression.go`, `pattern.go`, `git.go`, `tillr_source.go`, `rules.go`, `rule_schema.go`, `lint_rules.go`, `source.go`); `tools/tillr-watch/` holds the shipped TOML rules, CLI entrypoint, and rule tests.
2. **Existing pre-transaction Git projection seam.** `Evaluator` in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) already reads candidate SHAs from SQLite before `Store.ReadTx` (`needsFixerCandidates`, `readFixerCandidateSHAs`) and resolves them against `e.Root` via `gitCache` in [`tools/tillr/watch/git.go`](../../../tools/tillr/watch/git.go) (`readGit`, `readFixerAncestors`) while respecting `e.gitCheckIO()`, so no Git subprocess ever runs inside a SQLite transaction. Rules using Git-landing projections declare `scope = "charter:git-landing"` (matching [`tools/tillr-watch/rules/drain-trunk-fixer-proved-queued.toml`](../../../tools/tillr-watch/rules/drain-trunk-fixer-proved-queued.toml)), and `lintRulesWithContext` in [`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go) rejects those projections on non-landing charters (`completes != "landing"`).
3. **`resolved-elsewhere` is a `git-landing` state.** [`tools/tillr/definition/landing.json`](../../../tools/tillr/definition/landing.json) defines `resolved-elsewhere`; `tillr-item state --resolves-via commit:<sha>` ([`tools/tillr-item/item/finished_receipt.go`](../../../tools/tillr-item/item/finished_receipt.go)) validates hex SHA syntax without touching Git.
4. **Relationship to [`D-RESD2`](../../reference/watch-exempt-sync-design-resolved-elsewhere.md#D-RESD2).** [`D-RESD2`](../../reference/watch-exempt-sync-design-resolved-elsewhere.md#D-RESD2) (a designer's decision for `TILLR-10`) exempts `sync-design` parents resolved by `tillr-item/sync` with `doc:<path>` pointers, which carry no commit SHA. That exemption stays intact and composes orthogonally with [`D-TW-RECT1`](#D-TW-RECT1) (which governs `commit:<sha>` pointers).

This record obeys standing owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) (standalone file under `docs/design/tillr-watch/`), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (no silent fallbacks), [`OQ-TW2`](../tillr-watch.md#OQ-TW2) (no automatic remedy), and [`D-TW73`](../tillr-watch.md#D-TW73) (no alerts for expected conditions). Zero open questions remain under the [open-question gate](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); [`D-TW-RECT1`](#D-TW-RECT1) is a designer's decision that the owner may overturn.

---

## 2. Watch-Engine and Rule Contract (`D-TW-RECT1`)

*Non-owner decision (designer's decision synthesized from the filed operator request; the owner may overturn any part of this section).*

### 2.1 `after.ts` on ordered `predicate_match`

- **Expression parsing (`tools/tillr/watch/expression.go`):**
  - Add `usesAfter bool` to `Expression` and `afterTS int64` / `hasAfterTS bool` to `expressionValues`.
  - In `(*parser).value()`, recognize bare `after.ts`: set `p.usesAfter = true` and return an operand yielding `v.afterTS` (`int64`, Unix milliseconds) when `v.hasAfterTS` is true, else `nil`.
  - Require `!e.usesAfter` in `(*Expression).Supported()` (the event-only `Eval` helper has no prior `after` event).
- **Schema and lint validation (`tools/tillr/watch/rules.go`, `tools/tillr/watch/lint_rules.go`):**
  - Allow `after.ts` only inside `when.match` when `pattern == "predicate_match"` and `when.after` is set.
  - Refuse `after.ts` in `when.after`, `when.reset`, `when.clear_when`, `when.reopen_when`, or on any rule that is not `predicate_match` with `when.after`.
- **Per-subject evaluation (`tools/tillr/watch/pattern.go`):**
  - Add `armedAt int64` to `condition`, clearing `c.armedAt = 0` wherever `c.armed = false` is set (`clear_when`, `reset`, composite prefix clear, and after `r.Match` records a match).
  - When `r.Pattern == PredicateMatch && r.After != nil`:
    - When `r.After.eval(values)` matches: set `c.armed = true` and `c.armedAt = e.TS` (so repeated `run.allocate` events advance `c.armedAt` to the latest dispatch timestamp).
    - When `c.armed && r.Match != nil`: evaluate `r.Match` with `values.afterTS = c.armedAt` and `values.hasAfterTS = true`.

### 2.2 Pre-transaction `resolving_commits` projection (`item.resolving_commit_ts`)

- **Projection allowlists (`tools/tillr/watch/rules.go`, `tools/tillr/watch/rule_schema.go`, `tools/tillr/watch/lint_rules.go`, `tools/tillr/watch/source.go`):**
  - Accept `"resolving_commits"` in `reads.projections` alongside `"fixer_checks"`.
  - In `lintRulesWithContext`, classify `"resolving_commits"` as a Git-landing-only projection (incompatible with non-landing charters where `charter.def.Completes != "landing"`).
  - In `source.go`, refuse `"resolving_commits"` on non-`TillrStoreSource` sources (`"not evaluated: projection \"resolving_commits\" requires a tillr store source"`), matching `"fixer_checks"`.
  - Allow bare projection operand `item.resolving_commit_ts` in `checkProjectionOperands` (`rule_schema.go`) and `lintRuleExpr` (`lint_rules.go`) when `group_by != "global"` and `"resolving_commits"` is listed in `reads.projections`.
- **Pre-transaction Git lookup (`tools/tillr/watch/git.go`, `tools/tillr/watch/eval.go`):**
  - Add `commitTimeFact` (`tsMillis int64`, `known bool`) and cache `commitTimes map[string]projectionFact[commitTimeFact]` on `gitCache` (reset in `(*gitCache).reset`).
  - Carry `resolvingCommitTimes map[string]projectionFact[commitTimeFact]`, `resolvingCommitErr error`, and `resolvingCommitsLoaded bool` on `gitSnapshot`, and check `resolvingCommitsLoaded` in `gitSnapshot.covers(rules)` whenever `needsResolvingCommits(rules)` is true.
  - Add `needsResolvingCommits(rules []Rule) bool` and `readResolvingCommitSHAs(rd *store.Reader, rules []Rule, now time.Time) ([]string, error)` in `eval.go`, collecting distinct `<sha>` suffixes from `json_extract(payload, '$.resolves_via')` on `item.update` events within the max window of enabled `resolving_commits` rules (`LIKE 'commit:%'`). Call `readResolvingCommitSHAs` inside the same pre-Git `ReadTx` as `readFixerCandidateSHAs` across `evaluateRules`, `readEvaluation`, and `readSourceGit`.
  - Outside `Store.ReadTx`, verify `root` is a valid Git repository via `gitOutputWith` (recording `resolvingCommitErr = unreadableProjection{"resolving_commits", err}` when `root` is empty or not a Git repo — no silent fallback), then resolve each candidate `<sha>` via `git show -s --format=%ct --end-of-options <sha>^{commit}` (respecting `checkIO` and `onExec`, cached in `gitCache.commitTimes`).
    - **Committer timestamp (`%ct`):** Use `%ct * 1000` (Unix milliseconds of the committer date), not `%at` (author date), because squash and cherry-pick landings preserve `GIT_AUTHOR_DATE` while stamping committer date at trunk landing time.
    - **Unknown SHA inside a valid Git repo:** If `git show` exits non-zero for an unknown or pruned SHA inside a valid Git repo, cache `commitTimeFact{known: false}` (not a repo-level unreadable error) so that item evaluates `item.resolving_commit_ts` as `nil` without silencing alerts for other items.
- **Observation lookup (`tools/tillr/watch/tillr_source.go`):**
  - In `tillrRuleFacts.forObservation`, when evaluating `item.resolving_commit_ts`:
    - Read `eventLookup("resolves_via")` as a `string`. If it starts with `"commit:"` with a non-empty `<sha>`:
      - Look up `<sha>` in `p.git.resolvingCommitTimes`; if absent (for example, a concurrent `item.update` committed between the pre-Git read and `ApplyPlan`), return `errNewGitFact` so `ApplyPlan` retries with the new SHA (matching `evalFixerProved`).
      - If the entry has an error, return `unreadableProjection{"resolving_commits", fact.err}`; if `fact.value.known`, return `fact.value.tsMillis` (`int64`).
    - Otherwise (non-`commit:` pointer, empty `resolves_via`, or unknown SHA in a valid Git repo), return `nil`.

### 2.3 Updated rule: `tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`

- Set `scope = "charter:git-landing"`.
- Set `reads.projections = ["items", "resolving_commits"]`.
- Update `when.match` to:

```toml
match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere" and not (item.resolving_commit_ts > after.ts)'
```

- Keep `reads.events = ["run.allocate", "item.update"]`, `group_by = "item_id"`, `pattern = "predicate_match"`, `after = 'event.kind == "run.allocate"'`, `window = "24h"`, and `keep_on_terminal_item = true` unchanged.
- **Boundary behavior (`compare(">", a, b)` returns `false` whenever either operand is `nil`):**
  - **Post-run direct fix (quiet):** Every `run.allocate` for the item occurred before the resolving commit's committer timestamp (`item.resolving_commit_ts > after.ts` is `true`, so `not (...)` is `false`).
  - **Pre-dispatch resolving commit (alerts):** At least one `run.allocate` occurred at or after the resolving commit's committer timestamp (`item.resolving_commit_ts > after.ts` is `false`, so `not (...)` is `true`), including mixed histories where a run was dispatched before the commit and another run was dispatched after it.
  - **Non-commit `resolves_via` (`doc:`, `item:`, empty) or unresolvable `commit:<sha>` (fail-closed, alerts):** `item.resolving_commit_ts` is `nil`, so `not (nil > after.ts)` evaluates to `true`, preserving existing alert coverage (and composing orthogonally with [`D-RESD2`](../../reference/watch-exempt-sync-design-resolved-elsewhere.md#D-RESD2)'s `sync-design` `doc:` exemption).

---

## 3. Verification and Pack Mirror

- **`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`:**
  - Assert `scope == "charter:git-landing"` and `reads.projections == ["items", "resolving_commits"]`.
  - Initialize a real temporary Git repository as `e.Root` with commits at controlled `GIT_COMMITTER_DATE` values, covering:
    1. Pre-dispatch resolving commit (`commit_ts < after.ts`) opening, staying open on re-evaluation, and clearing on reopen.
    2. Post-run resolving commit (`commit_ts > after.ts`) staying quiet (zero alerts).
    3. Mixed runs (one run before commit, commit lands, second run after commit) alerting.
    4. Unresolvable `commit:<sha>` and non-commit `resolves_via` failing closed (alerting).
    5. Existing quiet cases (no prior run, normal `landed`/`closed`, cross-item `run.allocate`, reverse order) and `tillr watch lint`.
- **`tools/tillr/watch/`:** Targeted tests for `after.ts` parsing/validation/`armedAt` evaluation, `resolving_commits` / `gitCache.commitTime` / `errNewGitFact` / non-Git root unreadable handling, non-landing charter lint refusal, and `TestSourceNeutralCoreFilesHaveZeroTillrImports`.
- **Formatting and pack mirror:** Because `tools/tillr/watch/` and `tools/tillr-watch/` change, stage new files, run `just format` and `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../../yolo-packs/tillr/) mirror in the same commit.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (2026-12-09, synthesized from the filed operator request), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-RECT1"></a>`D-TW-RECT1` | **Add `after.ts` on ordered `predicate_match` and a pre-transaction `resolving_commits` Git projection (`item.resolving_commit_ts`, committer date `%ct * 1000`) in `tools/tillr/watch/`, scope `drain-resolved-elsewhere-after-run.toml` to `charter:git-landing`, and guard `when.match` with `not (item.resolving_commit_ts > after.ts)`.** | Designer (from filed operator request), 2026-12-09 | Uses the existing pre-transaction Git projection seam (`readGit` / `readFixerAncestors`) and `charter:git-landing` scope without touching `tools/tillr-item/` or SQLite schema, keeps source-neutral core files free of `tillr/*` imports, fails closed on unknown SHAs or non-commit pointers, and composes orthogonally with [`D-RESD2`](../../reference/watch-exempt-sync-design-resolved-elsewhere.md#D-RESD2). | Comparing author date `%at` (cherry-picks preserve original author date rather than trunk landing time); resolving Git inside `tillr-item state` (breaks pure-SQLite `tillr-item` CLI and misses direct `item.update` payloads); marking the whole rule unreadable on a single unknown SHA (would silence alerts for other items); keeping `scope = "core"` with a Git projection (refused by `lintRulesWithContext` on non-landing charters). |
