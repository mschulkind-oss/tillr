---
title: "First-class whale operating model, binary alert remediation, and unified operator briefing"
author: "Agent"
date: 2026-12-01
updated: 2026-12-08
status: accepted
stage: BUILT
stage-since: 2026-12-08
tags: [tillr, whale, operator, watch, alerting, escalation, design]
summary: "Replaces the external attended-drain stopgap with a versioned, repo-agnostic whale operating contract surfaced by tillr, splits all watch rules into binary remediation modes (auto-item vs. escalate) integrated with D-TW-AF1–D-TW-AF5 and D-TB6, defines a three-rung out-of-band escalation ladder for meta-failures, and specifies one machine-readable whale briefing command. Built across WO-B1 through WO-B6 and verified against 571eea12bc08 on 2026-12-08."
depends-on:
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF3
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF4
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/tillr-watch-alert-workflow.md#R-AW1
  - ../reference/tillr-watch-alert-workflow.md#R-AW2
  - ./operator-decisions-inside-tillr.md
related:
  - ../reference/authority-not-approval.md
  - ./landing-principles.md
  - ./unattended-drain.md
  - ./trunk-fixer-scoping-pre-dispatch-and-briefing.md
vantage:
  status-chip: true
---

# First-class whale operating model, binary alert remediation, and unified operator briefing

> **Delivered copy.** This is `docs/design/whale-operating-model-and-alert-escalation.md` from this repository at commit `193e2efd12` (2026-12-08), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/whale-operating-model-and-alert-escalation.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Built on `HEAD` (`571eea12bc08`, completion audit 2026-12-08). All six build slices (`WO-B1`–`WO-B6`) in [`whale-operating-model-and-alert-escalation-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/whale-operating-model-and-alert-escalation-plan.md) are landed on `main`; see [§8](#8-follow-on-build-slices) and the [Decision Ledger](#decision-ledger) for slice SHAs and later adjustments. Every `D-WO` decision below is a designer decision answering the 2026-12-01 request, not an owner ruling; the owner may overturn any of them.

> **In short.** Operating tillr through an external `attended-drain` skill, 15-minute polling checklists, and per-session helper scripts fails across fresh sessions and other repositories. Moving the whale operating contract, binary watch remediation (`auto-item` vs. `escalate`), out-of-band meta-failure escalation, and a single machine-readable briefing surface inside tillr makes whale stewardship versioned, language-agnostic, and zero-polling.

**Why it matters.** Today a fresh coordinating session or harness handoff must reconstruct trunk health, active fixers, queue bottlenecks, and watch alerts from six separate commands plus four external scripts, while 60 watch rules mix meta-failures (such as `drain-backend-closed` and `trunk-proof-lag`) with queue-fixable items on the same `triage` receiver and prematurely settle alerts before their fix items land.

**The shape.** Four cooperating surfaces — a versioned CLI operating contract ([§2](#2-versioned-repo-agnostic-whale-operating-contract-d-wo1)), binary `auto-item` vs. `escalate` watch remediation wired to [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) and [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) ([§3](#3-binary-watch-remediation-modes-auto-item-vs-escalate-d-wo2-d-wo3)), a three-rung out-of-band escalation ladder for broken-queue and broken-trunk meta-alarms ([§4](#4-out-of-band-escalation-ladder-for-meta-alarms-d-wo4)), and one read-only machine-readable briefing command ([§5](#5-unified-machine-readable-whale-briefing-surface-d-wo5)).

**Cost.** One new CLI subcommand surface (`tillr operator contract` and `tillr operator brief`, per [`OQ-WO3`](#OQ-WO3)), one mandatory TOML field (`delivery.remediation`) across all shipped watch rules (82 rules across 73 files at `571eea12bc08`; 62 rules across 56 files when `WO-B2` landed in `f8a45056`), one alert-to-item filer in `tillr-drain`, and six build slices (`WO-B1`–`WO-B6` of [§8](#8-follow-on-build-slices)). Zero language-specific checks in tillr core and zero edits to shared watch history tables outside [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5).

**Start at [§2](#2-versioned-repo-agnostic-whale-operating-contract-d-wo1)** for the built-in whale contract, [§3](#3-binary-watch-remediation-modes-auto-item-vs-escalate-d-wo2-d-wo3) for `auto-item` vs. `escalate`, and [§5](#5-unified-machine-readable-whale-briefing-surface-d-wo5) for the unified briefing schema.

**Needs your ruling:** None — [`OQ-WO1`](#OQ-WO1) through [`OQ-WO3`](#OQ-WO3) are settled.

**Reads with:** [`../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) (deduplication and item-linked quiet period [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)), [`../reference/load-invariant-test-budgets-and-slowness-profiling.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md) (deduplicated drift-maintenance filing [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6)), [`../reference/authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) (owner vs. whale authority boundaries), and [`./operator-decisions-inside-tillr.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md) (three takers [`D-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#4-the-rules), invariant remedies [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), and direct access holds [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13)).

---

## 1. Why `attended-drain` Fails as an External Stopgap

**The whale** (defined in [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#terms)) is the coordinating AI session that operates tillr on the owner's behalf — steering the drain, filing items, clearing faults, and surfacing owner-only decisions — distinct from a lane worker, which builds one item in one lane.

At baseline `2127d3a570d1` (before `WO-B1` landed in `1f329dfe` and `WO-B2` landed in `f8a45056`), whale operation depended on an external `attended-drain` skill and four helper scripts (`run-keeper-pack.sh`, `loop-watch.py`, `sample.py`, `report.py`), surfacing four structural failures:

1. **Unversioned, out-of-tree guidance with language-specific leakage:** No `tillr` binary emitted operating guidance (`tillr operator contract` now addresses this in `1f329dfe`, and stopgap script retirement landed in `WO-B6`, `0ad00dc6`). The external skill embedded Go-specific inspection steps (for example, probing `*.test` binaries in `/proc` and sending `SIGQUIT`) alongside standing repository rules, so consumer projects in other languages could not inherit it cleanly.
2. **Drifted three-way watch receivers instead of binary remediation modes:** Across 54 rule files in `tools/tillr-watch/rules/`, 60 shipped rules were split across `triage` (31), `foreground` (27), and `operator-session` (2). Critical meta-failures — `drain-backend-closed`, `drain-store-busy`, `trunk-proof-lag`, `trunk-proof-stalled`, `run-adapter-fault`, `run-model-timeout` — were routed to `triage`, where `SeatTriage` cannot run if the backend or store is broken. Meanwhile, queue-fixable conditions (`drain-item-fifth-attempt`, `gate-fail-then-pass`, `drain-repeated-refusal`, `land-repeated-squash-conflicts`) sat on `foreground`. (`WO-B2` in `f8a45056` replaced this with mandatory binary `delivery.remediation` across all 62 shipped rules; at `571eea12bc08`, `tools/tillr-watch/rules/` holds 82 rules across 73 files, and `4ab491a9` later returned `drain-backend-closed` to `auto-item` / `triage` with self-repair reachability and failed-probe escalation.)
3. **Premature settlement hides stalled fix items:** Under [`D-AT7`](../reference/tillr-alert-triage-seat.md#D-AT7), when `SeatTriage` files or links an item it marks the alert `settled`, so the alert stays silent if the fix item stalls, blocks, or closes without landing. [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) designs the item-linked quiet period to close that hole, now built and wired to `auto-item` via `WO-B3` (`7bf81cd8`).
4. **Polling and multi-command assembly on every handoff:** Reconstructing current state requires combining `tillr drain why --json`, `tillr drain workers --json`, `tillr view status --json`, `tillr view waiting --json`, `tillr watch status --json`, `git` ref checks, and external Python sampling scripts.

---

## 2. Versioned, Repo-Agnostic Whale Operating Contract ([`D-WO1`](#D-WO1))

*Designer's decision ([`D-WO1`](#D-WO1)) from the 2026-12-01 request; not an owner ruling, and the owner may overturn it.*

### 2.1 Delivery and versioning

**Built (`WO-B1`, `1f329dfe`, in [`tools/tillr-cli/operator.go`](../../tillr-cli/operator.go)).** Tillr ships its whale operating contract inside the binary (synced to the pack mirror via `just pack-sync`) and exposes it through a single read-only command:

- **`tillr operator contract [--json]`** *(per [`OQ-WO3`](#OQ-WO3))*.
- Carries a monotonic integer `contract_version` (starting at `1`), a `tillr_build_sha`, and a deterministic `content_hash`.
- Strictly **repo-agnostic and language-agnostic**: the contract references only tillr nouns (`trunk`, `gate`, `check`, `item`, `run`, `lane`, `watch`, `store`), never Go, Rust, Python, `*.test`, or host-specific paths. Repo-specific rules stay in the target repository's own agent guide.

### 2.2 Normative contents of the contract

Both the human-readable text output and the `--json` document expose six fixed sections so any harness (Pi, Claude Code, or a human) loads the exact same rules on session start:

| Contract section | Normative content | Governing source |
| :--- | :--- | :--- |
| **`authority`** | Three-tier placement: (1) **mechanical** — drain acts on recorded facts, whale does not intervene; (2) **whale-delegated** — reversible, bounded operational actions recorded via CLI with reason and evidence; (3) **owner-only** — irreversible loss, spend/external access, external publication, policy/risk/priority overrides, seat/model changes. Prohibits `"Please run X"` prompts (approval-monkey ban); every owner ask must present primary evidence and real options. | [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#placing-an-operation), [`D-OD11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#6-what-is-the-owners), [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) |
| **`triage_order`** | Six-step priority order when inspecting a briefing or waking on an alert: (1) `escalate` meta-alarms (loop, store, backend, worktree, trunk proof); (2) trunk health and active express fixers; (3) `owner_waits` (surface structured questions, never guess); (4) `whale_actions` (`D-OD8` invariant remedies, re-woken `auto-item` alerts, patch moves); (5) queue bottlenecks and repeated refusals (split diverged items, file defects); (6) lane feeding and capacity scaling. | Replaces `attended-drain` 8-step check-in |
| **`priority_rules`** | Trunk repair (`fixer-main-*`, rank `000`, express) outranks loop/store/tooling defects blocking the drain, which outrank ordinary queue items (in owner-assigned order), which outrank asynchronous drift maintenance (`slow-check-*`, ordinary rank). Lane count scales only by wasted work (refusals, conflicts, red trunk), never idle time, and never drops below an owner-set limit. | [`landing-principles.md`](landing-principles.md), [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) |
| **`direct_vs_file`** | **Act directly** only on runtime/operational actions a queue item cannot build (start/stop/restart/scale loop, execute [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) remedy commands, clear faults once the clearing fact is recorded, retry authorized holds, acknowledge patch moves). **File an item** for every code, test, watch-rule, or design defect — verified against current trunk tip first, scoped to the smallest landable change, never patched directly on trunk. | [`R-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#1-the-ruling), [`D-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#4-the-rules), [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) |
| **`owner_escalation`** | Escalate to the owner only for the owner-only authority classes above or when an out-of-band meta-alarm reaches Rung 3 ([§4](#4-out-of-band-escalation-ladder-for-meta-alarms-d-wo4)). Never report work as "waiting on operator" when the whale can act in the same turn. | [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#what-owner-only-is-for) |
| **`standing_invariants`** | CLI-only store access (never open `.tillr/state.db` directly); no silent fallbacks; no retry/cooldown/timeout band-aids ([Landing Principle 11](landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)); no `"expected"` alert dismissal ([`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1)); never kill processes by name/pattern or signal `tillr-run`; never add or edit `tillr: item` directives; never cite scratch paths in tracked docs. | Standing owner rulings |

### 2.3 Retiring external stopgap scripts

Every external helper currently delivered by `attended-drain` maps to a native tillr surface so zero bespoke scripts remain:

| External stopgap | Replacement inside tillr |
| :--- | :--- |
| `attended-drain/SKILL.md` | `tillr operator contract [--json]` ([§2.1](#21-delivery-and-versioning)) + `tillr operator brief [--json]` ([§5](#5-unified-machine-readable-whale-briefing-surface-d-wo5)) |
| 15-minute polling check-in & hourly deep-dive | Event-driven `tillr watch wait --owner operator-session` (quieted by [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)) + on-demand `tillr operator brief --json` |
| `sample.py` & `report.py` | `wasted_work_1h` and `capacity` fields computed directly from stored `events` in `tillr operator brief --json` ([§5.2](#52-machine-readable-json-schema-schema_version-1)) |
| `loop-watch.py` | Language- and harness-agnostic repeated-tool-call stall detector inside `tillr-run` / `tillr-drain` |
| `run-keeper-pack.sh` | Existing `tillr-roll` / keeper launcher contracted directly by `tillr drain` without an external skill wrapper |

---

## 3. Binary Watch Remediation Modes: `auto-item` vs. `escalate` ([`D-WO2`](#D-WO2), [`D-WO3`](#D-WO3))

*Designer's decisions ([`D-WO2`](#D-WO2), [`D-WO3`](#D-WO3)) from the 2026-12-01 request, governed by owner ruling [`OQ-WO1`](#OQ-WO1). The `D-WO` decisions are not owner rulings; the owner may overturn them.*

### 3.1 Mandatory binary `delivery.remediation` declaration ([`D-WO2`](#D-WO2))

**Built (`WO-B2`, `f8a45056`, across [`tools/tillr/watch/rules.go`](../../tillr/watch/rules.go), [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go), and `tools/tillr-watch/rules/`).** Every watch rule under `tools/tillr-watch/rules/` (and any consumer repo's layered rules) must declare an explicit binary remediation mode on `[delivery]`:

```toml
[delivery]
remediation = "auto-item"   # or "escalate"
```

- **Closed vocabulary:** Only `"auto-item"` and `"escalate"` are valid. `LoadRuleDocument` (`tools/tillr/watch/rules.go`) and `tillr watch lint` refuse missing or unknown values.
- **Liveness lint guard:** Generalizing `CodeWatchLintLivenessReceiver` ([`D-AT5`](../reference/tillr-alert-triage-seat.md#D-AT5)), `tillr watch lint` (`isLivenessRule` in [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go)) refuses any rule that reads loop liveness (`drain.loop-pass`, `drain.loop-ended`), store availability (`drain.store-busy`), or trunk-proof stall (`drain.heavy-progress`) events with `remediation = "auto-item"`. Those rules must be `remediation = "escalate"`. (`WO-B2` in `f8a45056` initially also blocked backend-closure events `drain.backend-outcome` and `drain.backend-probe`; commit `4ab491a9` removed them from `isLivenessRule` so `drain-backend-closed` can route via `auto-item` / `triage` with self-repair reachability and failed-probe escalation.)
- **Receiver derivation:** `remediation` becomes the authoritative routing axis, retiring the drifted `foreground` default:
  - `remediation = "auto-item"` routes to the deduplicated auto-item pipeline ([§3.2](#32-auto-item-filing-and-quiet-re-wake-lifecycle-d-wo3)), falling back to `operator-session` only if no auto-item/triage taker is alive ([`D-AT13`](../reference/tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15)) or when an item re-wakes ([`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2)).
  - `remediation = "escalate"` routes directly out-of-band to `operator-session` (Rung 2) and never enters `SeatTriage` or the ordinary queue.

**Reclassification of the shipped rules (`tools/tillr-watch/rules/*.toml`, landed in `f8a45056` and adjusted in `4ab491a9`):**

When `WO-B2` landed in `f8a45056`, it reclassified all 62 shipped rules across 56 files into 26 `auto-item` and 36 `escalate`. On `HEAD` (`571eea12bc08`, audited 2026-12-08), `tools/tillr-watch/rules/*.toml` holds **82 shipped rules across 73 files** (**35 `auto-item`** and **47 `escalate`**), and commit `4ab491a9` moved `drain-backend-closed` from `escalate` back to `remediation = "auto-item"` (`receiver = "triage"`). The initial 62-rule `WO-B2` split was:

- **26 `auto-item` rules (fixable by the queue):**
  - *Item lifecycle & workflow defects:* `drain-dispatch-declined`, `drain-ended-work-large`, `drain-ended-work-saved`, `drain-fixer-held-new-attempt`, `drain-fork-leftover`, `drain-heavy-fault`, `drain-item-fault`, `drain-item-fifth-attempt`, `drain-judge-unreadable`, `drain-obstacle-hold`, `drain-operator-hold`, `drain-plan-output-unparseable`, `drain-proved-fixer-gated`, `drain-repeated-item-conflicts`, `drain-repeated-refusal`, `drain-repeated-step-dispatches`, `drain-repeated-verifier-refusals`, `drain-resolved-elsewhere-after-run`, `drain-trunk-fixer-proved-queued`.
  - *Landing, gate-flake, & slowness drift:* `fast-gate-run-slow`, `fast-gate-median-slow`, `gate-fail-then-pass`, `land-repeated-squash-conflicts`, `land-squash-conflict`.
  - *Operator hand-action follow-ups:* `operator-hand-action-fault`, `operator-hand-action-item` (plus any future repo-scoped drift/hygiene rules; `drain-backend-closed` joined `auto-item` in `4ab491a9`).
- **36 `escalate` rules at `f8a45056` (35 after `4ab491a9`, plus 12 newer `escalate` rules for 47 at `571eea12bc08`):**
  - *Loop, store, & invariant liveness:* `drain-loop-fault`, `drain-loop-no-pass`, `drain-restart-unanswered`, `drain-roll-failed`, `drain-running-without-run`, `drain-settled-decision-conflict`, `drain-store-busy`, `drain-sync-refused`, `drain-unrequested-start`, `drain-checkpoint-not-restarted`, `drain-pass-step-slow`, `drain-invariant-alert`.
  - *Trunk & revert integrity:* `trunk-proof-lag`, `trunk-proof-stalled`, `trunk-proof-never-green`, `drain-landing-reverted`, `drain-revert-not-possible`, `drain-trunk-core-worktree`, `drain-trunk-fixer-filed`.
  - *Gate, replay, & host capacity:* `gate-drain-stalls`, `gate-repeated-stall`, `gate-verdict-overdue`, `drain-installed-gate-fault`, `drain-base-replay-overlap`, `drain-base-replay-slow`, `drain-lane-kept`, `drain-lane-refused`, `drain-process-cpu-high`, `drain-cgroup-pids-high`, `drain-worktree-budget-overshoot`.
  - *Runner & adapter outages:* `run-adapter-fault`, `run-model-timeout`, `run-reprompted`, `run-ending-call-failed`, `drain-run-committed-not-ended` (`drain-backend-closed` was `escalate` in `f8a45056` and returned to `auto-item` / `triage` in `4ab491a9`).

*(This corrected the `2127d3a570d1` misrouting of `drain-store-busy`, `trunk-proof-lag`, `trunk-proof-stalled`, `run-adapter-fault`, and `run-model-timeout` from `triage` to `escalate`, added `drain-settled-decision-conflict` and `trunk-proof-never-green` as `escalate`, and promoted `drain-item-fifth-attempt`, `gate-fail-then-pass`, `drain-repeated-refusal`, and `land-repeated-squash-conflicts` from `foreground` to `auto-item`; `drain-backend-closed` was moved to `escalate` in `f8a45056` and returned to `auto-item` / `triage` in `4ab491a9`.)*

### 3.2 `auto-item` filing and quiet-re-wake lifecycle ([`D-WO3`](#D-WO3))

Preserving [`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2) (*watch rules apply no automatic remedies*) and [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6)'s one-writer boundary, **`tillr-watch` remains strictly an observer and evaluator**. It never mutates code, clears faults, or creates queue items inside rule evaluation.

Instead, **`tillr-drain` is the sole writer** that turns open, unlinked `auto-item` episodes into deduplicated queue items:

1. **Deduplicated filing:** On each drain pass, for every open `auto-item` episode lacking a linked item in `alert_item_links`, `tillr-drain` checks for an existing non-terminal item matching `dedup_key = "watch:" + rule_id + ":" + subject_key` (or a specialized filer's key such as [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6)'s `slow-check-<slug>`):
   - If an open item already exists, `tillr-drain` links the alert to that item (`LinkAlertItemInTx`) and appends updated evidence without creating a second item.
   - If no open item exists, `tillr-drain` either files one deduplicated item directly using the rule's structured filing template (for deterministic rules, including [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) drift items, per [`OQ-WO1`](#OQ-WO1)) or dispatches `SeatTriage` ([`D-AT3`](../reference/tillr-alert-triage-seat.md#D-AT3)) to investigate and file via `tillr item request --filed-by tillr-triage --alert <id> --dedup-key <key>`.
2. **Consumer-repo safety ([`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)):** If an `auto-item` rule reports a defect in tillr itself while running inside a consumer repository that does not hold tillr source, `tillr-drain` never files an unbuildable code item; it promotes that episode to Rung 2 `escalate` with the concrete [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) remedy command.
3. **Quiet while moving, immediate re-wake on stall/block/close/recurrence ([`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)):**
   - Linking the item **does not settle the alert** (superseding [`D-AT7`](../reference/tillr-alert-triage-seat.md#D-AT7)'s premature settlement on filing).
   - While the governing linked item is actively `in-queue` (live run lease or activity within `fix_stall_after = 2h`), [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) pauses `UnsettledReminders` and `reopenSettledOpenItem`, keeping `tillr watch wait` silent while keeping the episode visible in `tillr watch status`, `tillr operator brief --json`, and Observatory.
   - Repeat clear-and-re-fire cycles reuse the same `alert_id` with `occurrence_count++` ([`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)).
   - The alert immediately re-wakes the whale (`watch.alert.reopened` via `Pending`) if the linked item becomes `blocked` (`linked-item-blocked`), stalls idle past `2h` (`linked-item-stalled`), remains `not-started` past `10m` (`linked-item-not-started`), closes without landing (`linked-item-closed`), disappears (`linked-item-missing`), or lands and the condition recurs (`recurred-after-item-landed`).
   - When the linked item reaches `landed` or `resolved-elsewhere` and the condition clears, [`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) auto-settles the investigated resolved episode; [`D-TW-AF3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF3) keeps resolved history off the live wake channel.

---

## 4. Out-of-Band Escalation Ladder for Meta-Alarms ([`D-WO4`](#D-WO4))

*Designer's decision ([`D-WO4`](#D-WO4)) from the 2026-12-01 request, governed by owner ruling [`OQ-WO2`](#OQ-WO2). `D-WO4` is not an owner ruling; the owner may overturn it.*

When a `remediation = "escalate"` rule fires, the queue or trunk itself is impaired, so filing an ordinary queue item would bury the alarm behind the broken machinery. Instead, meta-alarms follow a deterministic three-rung out-of-band ladder:

```mermaid
flowchart TD
    A["Meta-alarm fires (remediation = escalate)"] --> B{"Trunk-red check failure\nwith healthy loop?"}
    B -- Yes --> R1["Rung 1: Express Trunk Fixer Bypass\n(fixer-main-* rank 000, express slot,\nordinary queue parked on trunk-broken)"]
    B -- No --> R2["Rung 2: Whale Wake\n(immediate operator-session notice +\nstructured evidence & D-OD8 remedy)"]
    R1 -- "Fixer lands & trunk green" --> OK["Cleared (no wake needed)"]
    R1 -- "Start > 10m / stalled > 30m /\nblocked / faulted / proof stalled" --> R2
    R2 -- "Whale resolves & condition clears" --> OK
    R2 -- "Owner-only obstacle OR\nno whale / zero progress\npast bound (OQ-WO2)" --> R3["Rung 3: Owner Escalation\n(escalated_to = owner, tillr notify,\nplain-prose options + evidence)"]
```

### 4.1 Exact rung triggers, writers, and defaults

| Rung | Sole writer | Trigger condition | Default bound | Action and observable output |
| :--- | :--- | :--- | :--- | :--- |
| **Rung 1: Express trunk fixer bypass** | `tillr-drain` | Trunk proof fails on one or more checks (`heavyrun.HeavyStatus` red) while the loop and store are healthy. | Immediate on proof failure | Stages scoped `fixer-main-*` item ([`D-TFS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-fixer-scoping-pre-dispatch-and-briefing.md#21-one-failing-test-or-one-single-package-cause-per-fixer-d-tfs1)–[`D-TFS4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-fixer-scoping-pre-dispatch-and-briefing.md#4-cross-fixer-brief-handoff-and-narrow-reproduction-d-tfs4)) at rank `000` on express capacity (outside ordinary `--max-agents`), parking non-fixer items on `trunk-broken`. Non-trunk meta-alarms skip Rung 1. |
| **Rung 2: Whale wake with structured evidence** | `tillr-watch` evaluator | (a) Any non-trunk `escalate` rule opens; OR (b) Rung 1 fixer has not started within `fixer_start_grace`, is `blocked`/faulted, or has no active lease for `fixer_stall_after`; OR (c) `trunk-proof-lag` / `trunk-proof-stalled` fires. | `fixer_start_grace = 10m`, `fixer_stall_after = 30m` | Immediate `Pending` wake on `operator-session` bypassing `last_reminder_batch_at` ([`D-TW-AF4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF4)). Payload carries `escalation_rung: 2`, `alert_id`, `rule_id`, `trunk_status`, `active_fixers`, `remedy_command` (when [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) applies), and exact `tillr operator brief --json` pointer. |
| **Rung 3: Owner escalation** | `tillr-watch` evaluator (and `tillr-drain` for direct `D-OD13` / `OBSTACLE: owner` holds) | (a) Direct owner-only obstacle ([`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) `obstacle-access`, `OBSTACLE: owner` after `design` emits `NEXT-ACTOR: owner`); OR (b) no whale is attached or state makes zero progress past the Rung 3 wall-clock bound ([`OQ-WO2`](#OQ-WO2)). | `loop_down_owner_bound = 15m`, `whale_escalation_bound = 30m`, `trunk_red_owner_bound = 2h` *(per [`OQ-WO2`](#OQ-WO2))* | Sets `escalated_to = "owner"`, appends `watch.alert.escalated` (`rung: 3`, `reason`), surfaces in `authority_queue.owner_waits` ([§5.2](#52-machine-readable-json-schema-schema_version-1)) and Observatory `#/alerts`, and dispatches out-of-band notification via `tillr notify` with primary evidence and concrete options (never `"Please run X"`). |

- **Idempotency:** Escalation transitions are recorded once per `(alert_id, rung)` inside a single SQLite write transaction. Repeated evaluation passes never emit duplicate Rung 2 or Rung 3 notifications for the same active rung; if the condition clears and recurs, [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1) reopens the episode and resets the ladder cleanly.

---

## 5. Unified Machine-Readable Whale Briefing Surface ([`D-WO5`](#D-WO5))

*Designer's decision ([`D-WO5`](#D-WO5)) from the 2026-12-01 request, governed by owner ruling [`OQ-WO3`](#OQ-WO3). `D-WO5` is not an owner ruling; the owner may overturn it.*

### 5.1 Zero-polling handoff protocol

Any fresh whale session or harness handoff runs two read-only commands — zero shell glue, zero polling loops:

1. `tillr operator contract [--json]` — once on session start (or whenever `contract_version` changes).
2. `tillr operator brief [--json]` — once on arrival to obtain the full operational snapshot, then waits passively on `tillr watch wait --owner operator-session` for live wakes.

`tillr operator brief` opens `.tillr/state.db` in read-only mode (no write locks, target `< 500ms` p95), composes state from `drain`, `watch`, `view`, `item`, and Git refs in one shot, and emits either a concise human-readable summary in exact `triage_order` ([§2.2](#22-normative-contents-of-the-contract)) or the structured JSON document below.

### 5.2 Machine-readable JSON schema (`schema_version: 1`)

```json
{
  "schema_version": 1,
  "contract_version": 1,
  "generated_at": "2026-12-01T14:00:00Z",
  "event_head_seq": 48210,
  "loop": {
    "running": true,
    "pid": 1842,
    "build_sha": "3bd4570484dc",
    "restart_pending": false,
    "last_pass_at": "2026-12-01T13:59:54Z",
    "pass_lag_seconds": 6,
    "store_healthy": true,
    "store_error": ""
  },
  "trunk": {
    "health": "red",
    "tip_sha": "3bd4570484dc",
    "green_sha": "177b2b395fdd",
    "commits_unproved": 2,
    "failing_checks": ["pack-sync"],
    "proof_running": true,
    "proof_stalled_seconds": 0,
    "active_fixers": [
      {
        "item_id": "fixer-main-3bd4570484dc",
        "state": "in-queue",
        "lane": "fixer-main-3bd4570484dc",
        "run_id": "run-...",
        "age_seconds": 180,
        "last_activity_at": "2026-12-01T13:59:40Z",
        "stalled": false
      }
    ]
  },
  "capacity": {
    "ordinary_limit": 2,
    "ordinary_running": 1,
    "express_running": 1,
    "draining_lanes": [],
    "worktree_bytes": 412000000,
    "worktree_budget_bytes": 2147483648
  },
  "workers": [
    {
      "lane": "item-example",
      "item_id": "item-example",
      "run_id": "run-...",
      "seat": "build",
      "pid": 2091,
      "alive": true,
      "elapsed_seconds": 145
    }
  ],
  "queue": {
    "counts": {
      "not_started": 3,
      "in_queue": 5,
      "running": 2,
      "blocked": 1,
      "landed": 45,
      "closed": 4
    },
    "bottlenecks": [
      {
        "item_id": "item-example-2",
        "state": "in-queue",
        "seat": "build",
        "reason": "trunk-broken",
        "mover": "fixer-main-3bd4570484dc",
        "waited_seconds": 180
      }
    ]
  },
  "alerts": {
    "live_unsettled_count": 1,
    "historical_unsettled_count": 4,
    "escalated": [
      {
        "alert_id": "alert-...",
        "rule_id": "drain-trunk-fixer-filed",
        "subject": "fixer-main-3bd4570484dc",
        "rung": 1,
        "escalated_to": "",
        "opened_at": "2026-12-01T13:57:00Z",
        "occurrence_count": 1,
        "remedy_command": ""
      }
    ],
    "auto_items": [
      {
        "alert_id": "alert-...",
        "rule_id": "fast-gate-run-slow",
        "subject": "go-affected",
        "item_id": "slow-check-go-affected",
        "item_state": "in-queue",
        "quiet": true,
        "quiet_wake_cause": "",
        "last_activity_at": "2026-12-01T13:50:00Z"
      }
    ]
  },
  "authority_queue": {
    "owner_waits": [
      {
        "kind": "access",
        "id": "item-...",
        "reason": "missing API token",
        "since": "2026-12-01T13:10:00Z"
      }
    ],
    "whale_actions": [
      {
        "kind": "invariant-remedy",
        "priority_rank": 1,
        "id": "lock-dead-holder",
        "summary": "Stale worktree lock on lane",
        "suggested_command": "git -C . worktree unlock ..."
      }
    ]
  },
  "wasted_work_1h": {
    "gate_minutes_per_landing": 1.8,
    "regate_count": 1,
    "squash_conflicts": 0,
    "trunk_red_minutes": 3.0,
    "idle_with_ready_minutes": 0.0
  }
}
```

### 5.3 Degraded-mode behavior when the store is locked or unreadable

If `.tillr/state.db` cannot be opened or queried within `2s`, `tillr operator brief --json` must **not** hang or emit unstructured stderr alone: it exits with code `2` and emits the same top-level JSON object with `loop.store_healthy = false`, `loop.store_error` populated, and every store-independent field (`trunk.tip_sha`, `trunk.green_sha`, live process table in `workers`) still filled from Git and OS process state so a fresh whale can diagnose a broken store immediately.

---

## 6. Alignment with Existing Designs ([`D-WO6`](#D-WO6))

*Designer's decision ([`D-WO6`](#D-WO6)) from the 2026-12-01 request; not an owner ruling, and the owner may overturn it.*

| Existing design | Integration point | What changes vs. stays untouched |
| :--- | :--- | :--- |
| **[`alert-dedup-and-reminder-lifecycle.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md)** ([`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)) | `auto-item` deduplication, quiet period, re-wake triggers, coalesced reminders, and post-landing auto-settlement. | Reused verbatim with zero duplicate episode state machine; `tillr operator brief --json` surfaces `live_unsettled_count`, `historical_unsettled_count`, `quiet`, and `quiet_wake_cause` directly from `D-TW-AF1`–`D-TW-AF5`. |
| **[`load-invariant-test-budgets-and-slowness-profiling.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md)** ([`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6), [`OQ-TB3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB3), [`OQ-TB4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB4)) | Deduplicated `slow-check-<slug>` drift-maintenance filing in `tillr-drain`. | Canonical first concrete `auto-item` filer: links `fast-gate-run-slow` / `fast-gate-median-slow` episodes to `slow-check-<slug>` via `alert_item_links` so those alerts stay quiet while the drift item moves and re-wake if it stalls or recurs. |
| **[`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md)** & **[`operator-decisions-inside-tillr.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md)** ([`D-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#4-the-rules), [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), [`D-OD11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#6-what-is-the-owners), [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13)) | Authority boundaries, invariant remedy commands, and direct access holds. | Embedded verbatim in `tillr operator contract`; `D-OD8` invariant remedies populate `authority_queue.whale_actions`; `D-OD13` access holds populate `authority_queue.owner_waits` directly at Rung 3. |
| **[`tillr-alert-triage-seat.md`](../reference/tillr-alert-triage-seat.md)** ([`D-AT1`](../reference/tillr-alert-triage-seat.md#D-AT1)–[`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15)) | `SeatTriage` dispatch and receiver-liveness fallback. | `SeatTriage` serves diagnostic `auto-item` rules; [`D-AT13`](../reference/tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15) provide fallback to `operator-session` when triage is down; [`D-AT7`](../reference/tillr-alert-triage-seat.md#D-AT7)'s settlement-on-filing is superseded by [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2)'s quiet-until-landed lifecycle. |

---

## 7. Edge Cases, Concurrency, Failure Modes, and Forbidden Behaviors

| Case | Specified behavior |
| :--- | :--- |
| **Fresh repository with empty store / zero alerts** | `tillr operator brief --json` returns zeroed counts, empty arrays (`[]`, never `null`), `trunk.health = "green"` when `refs/tillr/green == HEAD` (else `"unproved"`), and exit `0`. |
| **Standalone `--state` watch mode (no `items` table)** | `auto-item` filing and item-linked quiet periods never activate (no silent fallback, [`R-TW-DR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/decision-record-files.md#R-TW-DR2)); episodes deliver directly to the configured owner with explicit `watch_silences`. |
| **Auto-item filing fails (store busy or backend closed)** | `tillr-drain` leaves the alert open and unlinked (never marks it quiet or settled); `drain-store-busy` is `remediation = "escalate"` and wakes the whale out of band at Rung 2, while `drain-backend-closed` (`remediation = "auto-item"`, `receiver = "triage"` since `4ab491a9`) escalates via [`tools/tillr-drain/internal/policy/closed_backend_escalation.go`](../../tillr-drain/internal/policy/closed_backend_escalation.go) when no reachable triage backend can self-repair it. |
| **No whale session attached during a Rung 2 meta-alarm** | `tillr-watch` checks `owners` attachment state (`foreground_delivery` / flock lease); once `whale_escalation_bound` (`30m`) or `loop_down_owner_bound` (`15m`) elapses with no progress, promotes the episode to Rung 3 (`escalated_to = "owner"`). |
| **Concurrent `tillr-drain` pass and `tillr-watch` evaluation** | Strict one-writer split: `tillr-watch` owns `alert_episodes` and escalation rung state; `tillr-drain` owns `items`, `alert_item_links` creation for `auto-item`, and Rung 1 fixer staging; `tillr operator brief` is strictly read-only. SQLite serializes writes; `--dedup-key` guarantees at most one item per `(rule_id, subject_key)`. |
| **Pre-existing rules in consumer repos without `delivery.remediation`** | `tillr watch lint` reports a clear error naming the rule and valid values (`"auto-item"` or `"escalate"`); `LoadRuleLayers` refuses unmigrated rules rather than silently guessing a default. |
| **Forbidden behaviors** | Never embed language-specific probes (such as `*.test` or `go test`) in tillr core; never mutate code or file items inside `tillr-watch` evaluation ([`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2)); never route an `escalate` meta-alarm through the ordinary queue; never settle an `auto-item` alert on item filing before the fix lands; never emit `"Please run X"` prompts to the owner. |

---

## 8. Follow-On Build Slices

Per [Landing Principle 15](landing-principles.md#15-land-the-smallest-functional-change), implementation lands in six small, independently testable slices (each with unit/integration tests and `just pack-sync`):

| Slice | Scope | Status / waits on | Observable done criteria |
| :--- | :--- | :--- | :--- |
| **`WO-B1`** | **Versioned operating contract CLI ([`D-WO1`](#D-WO1), [`OQ-WO3`](#OQ-WO3)):** embed `contract_version = 1` content and add `tillr operator contract [--json]` covering all six normative sections. | **Built (`1f329dfe`)** | `tillr operator contract --json` outputs valid JSON with `contract_version: 1`, `content_hash`, and all six sections with zero language-specific tokens; pack mirror stays in sync. |
| **`WO-B2`** | **Binary `delivery.remediation` schema, lint, and rule reclassification ([`D-WO2`](#D-WO2)):** add mandatory `remediation = "auto-item" \| "escalate"` to `watch.Delivery`, enforce liveness-rule lint (`escalate` required), and reclassify all shipped rules under `tools/tillr-watch/rules/`. | **Built (`f8a45056`; adjusted `4ab491a9`)** | `tillr watch lint` rejects missing/invalid `remediation` and rejects any loop/store/trunk-liveness rule marked `auto-item`; all 82 shipped rules across 73 files pass lint at `571eea12bc08` (35 `auto-item`, 47 `escalate`; `4ab491a9` returned `drain-backend-closed` to `auto-item` and removed backend-closure from `isLivenessRule`). |
| **`WO-B3`** | **`auto-item` deduplicated filer wired to [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) ([`D-WO3`](#D-WO3), [`OQ-WO1`](#OQ-WO1)):** add `tillr-drain` auto-item filer allowing deterministic rules with a structured template (including [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) drift items) to file directly via `--dedup-key` while reserving `SeatTriage` for diagnostic rules, enforce [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) consumer-repo guard, and stop settling alerts on filing. | **Built (`7bf81cd8`)** | Integration test shows an `auto-item` alert files one deduplicated item, stays quiet while the item moves in `in-queue`, immediately re-wakes on `blocked`/`stalled`/`closed`/post-landing recurrence, and auto-settles on landing when investigated. |
| **`WO-B4`** | **Three-rung out-of-band escalation ladder ([`D-WO4`](#D-WO4), [`OQ-WO2`](#OQ-WO2)):** wire Rung 1 express fixer correlation, Rung 2 immediate `operator-session` structured wake (including fixer start/stall bounds), and Rung 3 owner escalation + `tillr notify` dispatch on direct owner-only obstacles or when no whale is attached / state makes zero progress past `15m` loop down, `30m` unacknowledged meta-alarm, or `2h` stalled red trunk, with per-rung idempotency. | **Built (`8b63764c`)** | Tests verify trunk-red stages express Rung 1 fixer without waking whale while healthy, wakes whale at Rung 2 on stall/non-trunk meta-alarm, and escalates to Rung 3 `owner` once the ruled bound elapses with zero duplicate notices. |
| **`WO-B5`** | **Unified whale briefing command ([`D-WO5`](#D-WO5), [`OQ-WO3`](#OQ-WO3)):** implement read-only `tillr operator brief [--json]` composing loop, trunk, fixers, capacity, workers, queue bottlenecks, correlated alerts, `authority_queue`, and `wasted_work_1h`, plus exit-`2` degraded mode on locked/unreadable store. | **Built (`4f08cc4c`, `c033b009`, `585d4c62`)** | Single command returns complete schema-validated JSON in `< 500ms` on a populated store and degrades cleanly with exit `2` + Git/process fields when `.tillr/state.db` is unreadable. |
| **`WO-B6`** | **Retire external `attended-drain` stopgap scripts:** move stuck-worker tool-call loop detection into `tillr-run`/`tillr-drain` and remove reliance on `sample.py`, `report.py`, `loop-watch.py`, and `run-keeper-pack.sh`. | **Built (`0ad00dc6`)** | Fresh whale session operates end-to-end using only `tillr operator contract`, `tillr operator brief --json`, and `tillr watch wait` with zero external helper scripts. |

---

## Open Questions

None — all open questions are settled in the [Decision Ledger](#decision-ledger) below.

---

## Decision Ledger

Standing owner rulings [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1), [`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2), [`R-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#1-the-ruling), [`OQ-TB3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB3), [`OQ-TB4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB4), and [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) remain in force, along with owner rulings [`OQ-WO1`](#OQ-WO1) through [`OQ-WO3`](#OQ-WO3) below. Every `D-WO` row below is a designer decision answering the 2026-12-01 request, not an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-WO1"></a>[`OQ-WO1`](#OQ-WO1) | **Owner ruling (Option A; rejected Option B: routing every `auto-item` rule through `SeatTriage` first so an investigation record is written before any item is filed).** Allow deterministic `auto-item` rules with a structured filing template (including [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) drift items) to file directly in `tillr-drain`, reserving `SeatTriage` for diagnostic rules. | 2026-12-01, owner | [§3.2](#32-auto-item-filing-and-quiet-re-wake-lifecycle-d-wo3), [§8](#8-follow-on-build-slices) | Yes (`7bf81cd8`, `WO-B3`) |
| <a id="OQ-WO2"></a>[`OQ-WO2`](#OQ-WO2) | **Owner ruling (Option A; rejected Option B: hard wall-clock ceilings of `30m` loop down / `2h` red trunk that wake the owner at Rung 3 even while an attached whale is actively working).** Escalate to Rung 3 on direct owner-only obstacles or when no whale is attached / state makes zero progress past `15m` loop down, `30m` unacknowledged meta-alarm, or `2h` stalled red trunk. | 2026-12-01, owner | [§4](#4-out-of-band-escalation-ladder-for-meta-alarms-d-wo4), [§8](#8-follow-on-build-slices) | Yes (`8b63764c`, `WO-B4`) |
| <a id="OQ-WO3"></a>[`OQ-WO3`](#OQ-WO3) | **Owner ruling (Option A; rejected Option B: adding `tillr drain status --whale [--json]` and `tillr drain contract [--json]` under `tillr-drain`).** Introduce `tillr operator brief [--json]` and `tillr operator contract [--json]` because the surface composes `drain`, `watch`, `view`, and `item` state across binaries. | 2026-12-01, owner | [§2](#2-versioned-repo-agnostic-whale-operating-contract-d-wo1), [§5](#5-unified-machine-readable-whale-briefing-surface-d-wo5), [§8](#8-follow-on-build-slices) | Yes (`1f329dfe`, `WO-B1`; `4f08cc4c` / `c033b009` / `585d4c62`, `WO-B5`) |
| <a id="D-WO1"></a>**D-WO1** | **Designer's decision from the 2026-12-01 request (not an owner ruling; the owner may overturn it).** Ship a versioned, repo-agnostic, language-agnostic whale operating contract (`contract_version = 1`) inside tillr via `tillr operator contract [--json]`, covering authority boundaries, six-step triage order, priority rules, direct-action vs. item-filing boundaries, owner escalation rules, and standing invariants, retiring the external `attended-drain` skill and its four helper scripts. | 2026-12-01, designer | [§2](#2-versioned-repo-agnostic-whale-operating-contract-d-wo1) | Yes (`1f329dfe`, `WO-B1`; `0ad00dc6`, `WO-B6`) |
| <a id="D-WO2"></a>**D-WO2** | **Designer's decision from the 2026-12-01 request (not an owner ruling; the owner may overturn it).** Require every watch rule to declare binary `delivery.remediation = "auto-item" \| "escalate"`, enforce liveness-rule lint rejecting `auto-item` on loop/store/trunk-proof failures (backend-closure events were initially included in `f8a45056` and removed from `isLivenessRule` in `4ab491a9`), retire the drifted `foreground` default, and classify all shipped rules (62 rules at `f8a45056`; 82 rules across 73 files at `571eea12bc08`: 35 `auto-item` including `drain-backend-closed` since `4ab491a9`, and 47 `escalate`). | 2026-12-01, designer | [§3.1](#31-mandatory-binary-deliveryremediation-declaration-d-wo2) | Yes (`f8a45056`, `WO-B2`; adjusted `4ab491a9`) |
| <a id="D-WO3"></a>**D-WO3** | **Designer's decision from the 2026-12-01 request, governed by owner ruling [`OQ-WO1`](#OQ-WO1) (not an owner ruling; the owner may overturn it).** Keep `tillr-watch` purely observational ([`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2)) and make `tillr-drain` the sole writer filing one deduplicated queue item per `(rule_id, subject_key)` for `auto-item` rules (with [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) consumer-repo safety), entering [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2)'s quiet period while the item moves and re-waking immediately on block, stall, close, or post-landing recurrence instead of settling on filing. | 2026-12-01, designer | [§3.2](#32-auto-item-filing-and-quiet-re-wake-lifecycle-d-wo3) | Yes (`7bf81cd8`, `WO-B3`) |
| <a id="D-WO4"></a>**D-WO4** | **Designer's decision from the 2026-12-01 request, governed by owner ruling [`OQ-WO2`](#OQ-WO2) (not an owner ruling; the owner may overturn it).** Route `remediation = "escalate"` meta-alarms through a three-rung out-of-band ladder: Rung 1 express `fixer-main-*` bypass for trunk-red check failures (rank `000`, ordinary queue parked), Rung 2 immediate `operator-session` whale wake with structured evidence and [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) remedy command (when non-trunk or fixer stalls past `10m` start / `30m` stall), and Rung 3 owner escalation via `tillr notify` on direct owner-only obstacles or breached stall bounds. | 2026-12-01, designer | [§4](#4-out-of-band-escalation-ladder-for-meta-alarms-d-wo4) | Yes (`8b63764c`, `WO-B4`) |
| <a id="D-WO5"></a>**D-WO5** | **Designer's decision from the 2026-12-01 request, governed by owner ruling [`OQ-WO3`](#OQ-WO3) (not an owner ruling; the owner may overturn it).** Expose one read-only, zero-polling briefing command (`tillr operator brief [--json]`, `schema_version = 1`) composing loop, trunk, active fixers, capacity, live workers, queue bottlenecks, correlated `escalated`/`auto_items` alerts, `authority_queue` (`owner_waits` and `whale_actions`), and 1-hour `wasted_work_1h` metrics from stored events, with exit-`2` degraded output when `.tillr/state.db` is locked or unreadable. | 2026-12-01, designer | [§5](#5-unified-machine-readable-whale-briefing-surface-d-wo5) | Yes (`4f08cc4c`, `c033b009`, `585d4c62`, `WO-B5`) |
| <a id="D-WO6"></a>**D-WO6** | **Designer's decision from the 2026-12-01 request (not an owner ruling; the owner may overturn it).** Align the whale operating model directly onto [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) for episode deduplication and quiet/re-wake lifecycle, [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) as the canonical first `auto-item` drift filer, [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) / [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) / [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) for authority and remedy routing, and [`D-AT13`](../reference/tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15) for triage receiver fallback. | 2026-12-01, designer | [§6](#6-alignment-with-existing-designs-d-wo6) | Yes (`7bf81cd8`, `WO-B3`; `8b63764c`, `WO-B4`; `4f08cc4c` / `c033b009`, `WO-B5`) |
