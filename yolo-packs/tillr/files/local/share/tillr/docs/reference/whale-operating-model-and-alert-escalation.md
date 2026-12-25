---
title: "Whale operating model, binary alert remediation, and unified operator briefing"
status: accepted
stage: CURRENT
verified: 2026-12-11
verified_commit: 62b78f638716872899c7ced2f876f712c66125f1
covers:
  - tools/tillr-cli/operator.go
  - tools/tillr-cli/operator_brief.go
  - tools/tillr-cli/operator_brief_store.go
  - tools/tillr/watch/rules.go
  - tools/tillr/watch/lint_rules.go
  - tools/tillr/watch/escalation.go
  - tools/tillr/watch/triage.go
  - tools/tillr/notify/owner.go
  - tools/tillr-drain/internal/alertroute/auto_item.go
  - tools/tillr-drain/internal/policy/closed_backend_escalation.go
  - tools/tillr-run/run/stall.go
  - tools/tillr-watch/rules/
tags:
  - tillr
  - whale
  - operator
  - watch
  - alerting
  - escalation
  - reference
summary: "How tillr exposes a versioned, repo-agnostic whale operating contract (tillr operator contract), enforces mandatory binary watch remediation (auto-item vs. escalate) with liveness lint and deduplicated item filing, routes meta-alarms through a three-rung out-of-band escalation ladder, serves a single read-only briefing snapshot (tillr operator brief) with exit-2 degraded mode, and detects repeated-tool-call worker stalls natively."
vantage:
  status-chip: true
---

# Whale operating model, binary alert remediation, and unified operator briefing

> **Delivered copy.** This is `docs/reference/whale-operating-model-and-alert-escalation.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/whale-operating-model-and-alert-escalation.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-11 against `62b78f638716872899c7ced2f876f712c66125f1`. Built across `1f329dfe` (`tillr operator contract`), `f8a45056` and `4ab491a9` (binary `delivery.remediation` and liveness lint), `7bf81cd8` (`auto-item` deduplicated filing), `8b63764c` (three-rung escalation ladder), `4f08cc4c` / `c033b009` / `585d4c62` (`tillr operator brief`), and `0ad00dc6` (native repeated-tool-call stall detection), with the changed-output rule built as [Section 6.1](#61-changed-output-clears-the-count-built). Owner rulings [`OQ-WO1`](#OQ-WO1)–[`OQ-WO3`](#OQ-WO3) and designer's decisions [`D-WO1`](#D-WO1)–[`D-WO6`](#D-WO6) (open to owner overturn) are preserved in [Why it's this way](#9-why-its-this-way). Designer's decision [`D-WO7`](#D-WO7) is built ([Section 6.1](#61-changed-output-clears-the-count-built)).

`tillr` ships its whale operating model inside the binary so any coordinating session or harness handoff operates without external polling checklists or wrapper scripts. Four cooperating surfaces compose the model: a versioned, repo-agnostic operating contract (`tillr operator contract`), mandatory binary watch remediation (`auto-item` vs. `escalate`) wired to [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) and [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6), a three-rung out-of-band escalation ladder for queue- and trunk-impairing meta-alarms, and one read-only machine-readable briefing command (`tillr operator brief`) backed by native repeated-tool-call stall detection.

| Component | Lives in |
| :--- | :--- |
| Versioned whale operating contract (`tillr operator contract`) | [`tools/tillr-cli/operator.go`](../../tillr-cli/operator.go) (`runOperator`, `runOperatorContract`, `buildOperatorContract`, `operatorContract`) |
| Unified read-only operator briefing (`tillr operator brief`) | [`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go), [`tools/tillr-cli/operator_brief_store.go`](../../tillr-cli/operator_brief_store.go) (`runOperatorBrief`, `buildOperatorBrief`, `operatorBrief`) |
| Mandatory binary `delivery.remediation` schema, receiver derivation, and liveness lint | [`tools/tillr/watch/rules.go`](../../tillr/watch/rules.go) (`Delivery`, `Delivery.EffectiveReceiver`, `AutoItemTemplate`), [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) (`isLivenessRule`), [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/) |
| Deduplicated `auto-item` filer and non-settling alert link | [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tillr-drain/internal/alertroute/auto_item.go) (`RouteAutoItems`, `AutoItemDedupKey`), [`tools/tillr/watch/triage.go`](../../tillr/watch/triage.go) (`Evaluator.LinkAutoItem`), [`tools/tillr-drain/internal/policy/closed_backend_escalation.go`](../../tillr-drain/internal/policy/closed_backend_escalation.go) (`SelfRepairBlockedSeats`, `FailedProbePacket`) |
| Three-rung out-of-band escalation ladder and owner notification guard | [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) (`Evaluator.planEscalations`, `Evaluator.applyEscalationsTx`, `EscalateItemToOwner`, `resetEscalationOnReopen`), [`tools/tillr/notify/owner.go`](../../tillr/notify/owner.go) (`OwnerEscalationNotice`, `ValidateOwnerEscalationNotice`, `DispatchOwnerEscalation`) |
| Native repeated-tool-call stall detector | [`tools/tillr-run/run/stall.go`](../../tillr-run/run/stall.go) (`toolCallStallDetector`, `DefaultToolCallStallThreshold`) |

**Reads with:** [Alert deduplication and reminder lifecycle](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) (`D-TW-AF1`–`D-TW-AF5`), [Load-invariant test budgets and slowness profiling](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md) (`D-TB6`), [Authority, not approval](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) (owner vs. whale authority boundaries), [Alert triage seat](tillr-alert-triage-seat.md) (`SeatTriage` and receiver-lease fallback), [Alert workflow](tillr-watch-alert-workflow.md) (`R-AW1`, `R-AW2`), [Operating rulings](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md), and [Operator decisions inside tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md) (`D-OD1`, `D-OD8`, `D-OD11`, `D-OD13`).

**Terms:**

- **The whale:** the coordinating AI session that operates `tillr` on the owner's behalf - steering the drain, filing items, clearing faults, and surfacing owner-only decisions - distinct from a lane worker, which builds one item in one lane ([defined in `authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#terms)).
- **Binary watch remediation** *(coined here)*: the mandatory two-value classification on every watch rule's `[delivery]` table - `"auto-item"` for conditions fixable by a queue item, or `"escalate"` for meta-alarms that impair the queue or trunk - replacing the earlier three-way receiver split.
- **Meta-alarm** *(coined here)*: a `remediation = "escalate"` alert reporting a fault in the drain loop, SQLite store, worktree/host capacity, trunk proof, or runner/adapter substrate where filing an ordinary queue item would bury the alarm behind broken machinery.
- **Out-of-band escalation ladder** *(coined here)*: the deterministic three-rung path (`Rung 1` express trunk fixer → `Rung 2` whale wake → `Rung 3` owner escalation) for meta-alarms, distinct from in-queue item conflict routing.

---

## 1. Invariants and negative space

Every surface in this subsystem obeys six non-negotiable invariants:

1. **Repo- and language-agnostic core:** `tillr operator contract`, `tillr operator brief`, `tillr-watch`, and `tillr-run` reference only `tillr` nouns (`trunk`, `gate`, `check`, `item`, `run`, `lane`, `watch`, `store`). Language-specific probes, binary names, or host paths never appear in `tillr` core; repository-specific guidance stays in the target repository's own agent guide.
2. **`tillr-watch` is strictly observational ([`R-AW2`](tillr-watch-alert-workflow.md#R-AW2)):** Rule evaluation never mutates repository code, clears faults, or creates queue items. `tillr-watch` owns `alert_episodes` and escalation-rung state; `tillr-drain` is the sole writer for `auto-item` queue items, `alert_item_links` creation, and Rung 1 trunk fixer staging; `tillr operator brief` is strictly read-only.
3. **Never settle an `auto-item` alert on item filing:** Linking or filing a fix item marks `settlement_state = 'investigated'` and `triage_state = 'settled'`, leaving `settlement_state` unsettled until the fix lands and the condition clears ([`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2), [`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)). This supersedes [`D-AT7`](tillr-alert-triage-seat.md#D-AT7)'s settlement-on-filing behavior for `auto-item` episodes.
4. **Never route meta-alarms through the ordinary queue:** `tillr watch lint` rejects any loop-liveness, store-availability, or trunk-proof-stall rule declared as `remediation = "auto-item"`.
5. **No approval-monkey prompts:** `ValidateOwnerEscalationNotice` ([`tools/tillr/notify/owner.go`](../../tillr/notify/owner.go)) rejects any Rung 3 owner notice containing `"Please run "` or `"Please execute "`. Every owner escalation requires a non-empty reason, primary evidence, and at least one concrete option.
6. **Zero external stopgap scripts:** Whale sessions operate end-to-end using `tillr operator contract`, `tillr operator brief`, and `tillr watch wait` without external polling checklists or helper scripts (`sample.py`, `report.py`, `loop-watch.py`, `run-keeper-pack.sh`).

> [!WARNING]
> Do not add a default fallback value for a missing `delivery.remediation` field when loading TOML watch rules. Unmigrated rules must fail loudly in `LoadRuleDocument`, `LoadRuleLayers`, and `tillr watch lint` rather than silently defaulting to `foreground` or `auto-item`.

---

## 2. Versioned whale operating contract

`tillr operator contract [--json]` ([`tools/tillr-cli/operator.go`](../../tillr-cli/operator.go)) emits the normative whale operating contract directly from the binary. Both text and JSON outputs carry a monotonic integer `contract_version`, `tillr_build_sha` (read from `buildstamp.Read()`), and a deterministic SHA-256 `content_hash` computed over the canonical JSON encoding of the contract body so callers can detect contract changes without diffing prose.

The contract exposes six fixed sections:

| Contract section | Normative content | Governing source |
| :--- | :--- | :--- |
| **`authority`** | Three-tier placement: `mechanical` (drain acts on recorded facts; whale does not intervene), `whale_delegated` (reversible, bounded CLI actions with reason and evidence), and `owner_only` (irreversible loss, external spend/access, external publication, policy/priority overrides, seat/model changes). Prohibits approval-monkey prompts and requires primary evidence plus concrete options. | [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#placing-an-operation), [`D-OD11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#6-what-is-the-owners), [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) |
| **`triage_order`** | Six-step priority order on arrival or alert wake: (1) `escalate_meta_alarms`, (2) `trunk_and_fixers`, (3) `owner_waits`, (4) `whale_actions`, (5) `queue_bottlenecks`, (6) `capacity_scaling`. | `operatorContract.TriageOrder` |
| **`priority_rules`** | Precedence order: trunk repair (`fixer-main-*`, rank `000`, express capacity) > drain-blocking loop/store/tooling defects > ordinary queue items in owner-assigned rank order > asynchronous drift maintenance (`slow-check-*`, ordinary rank). Lane count scales only by wasted work, never idle time, and never drops below an owner-set limit. | [`landing-principles.md`](../design/landing-principles.md), [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) |
| **`direct_vs_file`** | Act directly only on runtime operations a queue item cannot build (start/stop/restart/scale loop, [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) invariant remedies, clearing faults once the clearing fact is recorded, retrying authorized holds, acknowledging patch moves). File a queue item for every code, test, watch-rule, or design defect - verified against current trunk tip first and scoped to the smallest landable change. | [`R-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#1-the-ruling), [`D-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#4-the-rules), [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) |
| **`owner_escalation`** | Escalate to the owner only for `owner_only` authority classes or when an out-of-band meta-alarm reaches Rung 3. Never report work as waiting on the owner when the whale can act in the same turn. | [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#what-owner-only-is-for) |
| **`standing_invariants`** | Seven durable rules (`cli-only-store`, `no-silent-fallbacks`, `diagnose-not-wait`, `no-expected-dismissal`, `no-pattern-kills`, `no-directive-edits`, `no-scratch-citations`). | Standing owner rulings, [`R-AW1`](tillr-watch-alert-workflow.md#R-AW1), [Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) |

---

## 3. Binary watch remediation modes

### 3.1 Mandatory `delivery.remediation` and liveness lint

Every watch rule under [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/) and any consumer repository's layered rule files must declare `delivery.remediation` with a value from the closed two-element vocabulary:

- **`"auto-item"`:** Conditions fixable by a queue item (item lifecycle and workflow defects, landing/gate flakes, slowness drift, operator hand-action follow-ups, and self-repairable backend closures). `Delivery.EffectiveReceiver` ([`tools/tillr/watch/rules.go`](../../tillr/watch/rules.go)) maps `"auto-item"` to receiver `"triage"` (preserving explicit `"*"`, `"subscribers"`, or custom non-builtin role handles), with receiver-lease fallback to `operator-session` ([`D-AT13`](tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](tillr-alert-triage-seat.md#D-AT15)) when no triage lease is held.
- **`"escalate"`:** Meta-alarms that impair the loop, store, trunk proof, host capacity, or runner/adapter substrate. `Delivery.EffectiveReceiver` maps `"escalate"` directly to `"operator-session"`, bypassing `SeatTriage` and the ordinary queue.

`isLivenessRule` in [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) enforces the liveness guard (generalizing `CodeWatchLintLivenessReceiver`, [`D-AT5`](tillr-alert-triage-seat.md#D-AT5)): `tillr watch lint` refuses `remediation = "auto-item"` on any rule reading loop liveness (`drain.loop-pass`, `drain.loop-ended`), store availability (`drain.store-busy`), or trunk-proof progress (`drain.heavy-progress`). Backend-closure events are intentionally excluded from `isLivenessRule` so `drain-backend-closed` can route through `auto-item` / `triage` when a reachable self-repair path exists and escalate via `SelfRepairBlockedSeats` / `FailedProbePacket` ([`tools/tillr-drain/internal/policy/closed_backend_escalation.go`](../../tillr-drain/internal/policy/closed_backend_escalation.go)) when self-repair seats are blocked or probes fail.

### 3.2 Deduplicated `auto-item` filing and quiet/re-wake lifecycle

On each drain pass, `alertroute.RouteAutoItems` ([`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tillr-drain/internal/alertroute/auto_item.go)) scans open, unlinked `auto-item` episodes and processes each in four deterministic steps:

1. **Consumer-repo safety ([`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)):** When `AutoItemOptions.ConsumerRepo` is true and the rule is a shipped core rule (`isConsumerCoreRule`), `tillr-drain` refuses to file an unbuildable `tillr` source item and calls `Evaluator.PromoteAutoItemConsumerEscalation` to promote the episode to Rung 2 `escalate` with the concrete remedy command. Rules in `consumerItemRuleIDs` are exempt because their subject is the consumer's own work: `drain-item-fifth-attempt` and `drain-repeated-verifier-refusals` instead escalate to the operator session with a pointer to that item's refusal history (`tillr drain why <item-id>`).
2. **Existing-item deduplication:** `findOpenAutoItem` looks for an existing non-terminal item matching `AutoItemDedupKey(rule_id, subject_key)` (or `slow-check-<slug>` for `fast-gate-run-slow` / `fast-gate-median-slow` drift rules per [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6)). When found, `tillr-drain` appends the new alert's evidence to `request_words` (idempotently by `alert_id`) and links the alert via `Evaluator.LinkAutoItem` without creating a second item.
3. **Deterministic template filing vs. `SeatTriage`:** When no open item exists and `Rule.Delivery.Template` is present, `tillr-drain` expands `{{alert_id}}`, `{{rule_id}}`, `{{subject}}`, `{{severity}}`, and `{{summary}}` and files one item directly via `item.FileRequest` (`IntakeSourceAlertTriage`, `--dedup-key`), then links it with `Evaluator.LinkAutoItem` ([`OQ-WO1`](#OQ-WO1)). Diagnostic rules without a template remain open and unlinked for `SeatTriage` dispatch ([`D-AT3`](tillr-alert-triage-seat.md#D-AT3)).
4. **Quiet while moving, re-wake on stall/block/close/recurrence:** `Evaluator.LinkAutoItem` ([`tools/tillr/watch/triage.go`](../../tillr/watch/triage.go)) sets `settlement_state = 'investigated'`, `tracking_item_id`, and `triage_state = 'settled'`, appends `watch.alert.triaged`, and upserts `alert_item_links`. While the governing linked item progresses in `in-queue`, [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) pauses reminders and repeat-instance reopens; if the item blocks, stalls, stays `not-started` past grace, closes without landing, goes missing, or the condition recurs after landing, `tillr-watch` immediately re-wakes the whale; when the item reaches `landed` or `resolved-elsewhere` and the condition clears, [`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) auto-settles the episode.

---

## 4. Three-rung out-of-band escalation ladder

`remediation = "escalate"` meta-alarms advance through a deterministic three-rung ladder evaluated by `Evaluator.planEscalations` and applied atomically by `Evaluator.applyEscalationsTx` ([`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go)):

```mermaid
flowchart TD
    A["Meta-alarm opens (remediation = escalate)"] --> B{"drain-trunk-fixer-filed\nwith healthy loop & proof?"}
    B -- Yes --> R1["Rung 1: Express Trunk Fixer Bypass\n(fixer-main-* rank 000, express capacity,\nordinary queue parked on trunk-broken)"]
    B -- No --> R2["Rung 2: Whale Wake\n(immediate operator-session Pending notice +\nEscalationPayload & D-OD8 remedy)"]
    R1 -- "Fixer lands & trunk green" --> OK["Cleared (no wake needed)"]
    R1 -- "Start grace / stall bound exceeded,\nblocked/faulted, loop unhealthy, or proof alarm" --> R2
    R2 -- "Whale resolves & condition clears" --> OK
    R2 -- "Direct owner-only obstacle OR\nno whale / zero progress past owner bound" --> R3["Rung 3: Owner Escalation\n(escalated_to = owner, watch.alert.escalated,\nnotify.DispatchOwnerEscalation)"]
```

| Rung | Sole writer | Trigger condition | Observable effect |
| :--- | :--- | :--- | :--- |
| **Rung 1: Express trunk fixer bypass** | `tillr-drain` (staging) / `tillr-watch` (correlation) | `drain-trunk-fixer-filed` opens while the loop is healthy (`isLoopHealthyForEscalation`), no proof alarm (`trunk-proof-lag`, `trunk-proof-stalled`) is open, and the matching `fixer-main-*` item is starting within grace or progressing within the stall bound. | Records `(alert_id, 1)` in `alert_escalations` and keeps the whale quiet while the express fixer runs at rank `000` with ordinary work parked on `trunk-broken`. Non-trunk meta-alarms skip Rung 1. |
| **Rung 2: Whale wake** | `tillr-watch` (`applyEscalationsTx`) | Any non-trunk `escalate` rule opens; `trunk-proof-lag` / `trunk-proof-stalled` fires; or a Rung 1 fixer exceeds start grace, exceeds stall bound, becomes `blocked`/faulted, or loses loop/proof health. | Inserts `(alert_id, 2)` in `alert_escalations`, sets `escalated_to = 'operator-session'`, embeds `EscalationPayload` (`escalation_rung: 2`, `alert_id`, `rule_id`, `trunk_status`, `active_fixers`, `remedy_command`, `brief_command`), and appends `watch.alert.escalated` to wake `operator-session` immediately bypassing `last_reminder_batch_at` ([`D-TW-AF4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF4)). |
| **Rung 3: Owner escalation** | `tillr-watch` (`applyEscalationsTx`) and `tillr-drain` (`EscalateItemToOwner`) | Direct owner-only obstacle ([`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) `obstacle-access` or `OBSTACLE: owner` after `NEXT-ACTOR: owner`); OR a Rung 2 episode exceeds its rule-class wall-clock bound ([`OQ-WO2`](#OQ-WO2)) while no whale is attached (`isWhaleAttached` via flock lock or `foreground_delivery`) or with zero progress (`acked_at == 0 && investigated_at == 0`). | Inserts `(alert_id, 3)` in `alert_escalations`, sets `escalated_to = 'owner'`, appends `watch.alert.escalated` (`rung: 3`, `reason`, `evidence`, `options`), surfaces in `authority_queue.owner_waits` and Observatory `#/alerts`, and dispatches `notify.DispatchOwnerEscalation` (topic `alert.escalated`) after `ValidateOwnerEscalationNotice` verifies evidence, concrete options, and zero `"Please run X"` text. |

**Idempotency and reopen reset:** `alert_escalations` enforces `PRIMARY KEY (alert_id, rung)` with `INSERT OR IGNORE` inside a single SQLite write transaction. Repeated evaluation passes never emit duplicate Rung 2 or Rung 3 notices for an active rung. When a cleared episode recurs and reopens in place ([`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)), `resetEscalationOnReopen` clears `alert_escalations` rows and resets `escalation_rung = 0` so the ladder runs fresh.

---

## 5. Unified read-only operator briefing

### 5.1 Zero-polling handoff protocol

A fresh whale session or harness handoff reconstructs full operational state in two read-only commands and then waits passively on the event channel:

1. `tillr operator contract [--json]` - once on session start (or whenever `contract_version` changes).
2. `tillr operator brief [--json]` - once on arrival to obtain the full operational snapshot, then waits passively on `tillr watch wait --owner operator-session`.

`buildOperatorBrief` ([`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go)) opens `.tillr/state.db` with `store.OpenRead` (strictly read-only, taking no write locks and running no migrations) while inspecting Git refs and worktree disk usage concurrently so neither can stall the store deadline. Text output renders sections in exact `triage_order`.

### 5.2 JSON output shape (`schema_version: 1`)

`operatorBrief` ([`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go)) emits a single JSON object with non-null arrays (`[]`, never `null`):

| Top-level key | Contents |
| :--- | :--- |
| `schema_version`, `contract_version`, `generated_at`, `event_head_seq` | Schema and contract versions (`1`), UTC RFC 3339 timestamp, and latest `events.seq`. |
| `loop` | `running`, `pid`, `build_sha`, `restart_pending`, `last_pass_at`, `pass_lag_seconds`, `store_healthy`, `store_error`. |
| `trunk` | `health` (`"green"`, `"red"`, or `"unproved"`), `tip_sha`, `green_sha`, `commits_unproved`, `failing_checks`, `proof_running`, `proof_stalled_seconds`, `active_fixers`. |
| `capacity` | `ordinary_limit`, `ordinary_running`, `express_running`, `draining_lanes`, `worktree_bytes`, `worktree_budget_bytes`. |
| `workers` | Active worker processes (`lane`, `item_id`, `run_id`, `seat`, `pid`, `alive`, `elapsed_seconds`). |
| `queue` | `counts` (`not_started`, `in_queue`, `running`, `blocked`, `landed`, `closed`) and `bottlenecks` (`item_id`, `state`, `seat`, `reason`, `mover`, `waited_seconds`). |
| `alerts` | `live_unsettled_count`, `historical_unsettled_count`, `escalated` (with `rung`, `escalated_to`, `occurrence_count`, `remedy_command`), and `auto_items` (with `item_id`, `item_state`, `quiet`, `quiet_wake_cause`, `last_activity_at`). |
| `authority_queue` | `owner_waits` (direct `D-OD13` / `OBSTACLE: owner` / Rung 3 waits) and `whale_actions` (`D-OD8` invariant remedies and re-woken `auto-item` actions with `suggested_command`). |
| `wasted_work_1h` | 1-hour rollups computed directly from stored `events`: `gate_minutes_per_landing`, `regate_count`, `squash_conflicts`, `trunk_red_minutes`, `idle_with_ready_minutes`. |

### 5.3 Degraded mode on locked or unreadable store

If `.tillr/state.db` cannot be opened or queried within the store timeout, `tillr operator brief` never hangs and never emits bare stderr alone: it returns exit code `2` (`record.ExitUsage`) and still emits the full `operatorBrief` JSON (or text) with `loop.store_healthy = false`, `loop.store_error` populated, and every store-independent field (`trunk.tip_sha`, `trunk.green_sha`, `capacity.worktree_bytes`, and OS process `workers` from `populateWorkersFromOS`) filled from Git and OS state.

---

## 6. Native repeated-tool-call stall detection

`toolCallStallDetector` in [`tools/tillr-run/run/stall.go`](../../tillr-run/run/stall.go) replaces the external `loop-watch.py` script with language- and harness-agnostic stall detection inside `tillr-run`. It parses normalized JSONL tool-call stream events (`tool_execution_start`, `tool_call`, `tool_call_start`, and assistant tool-use messages), deduplicates by call ID, canonicalizes tool name and argument digest, and terminates the stuck run cleanly (without pattern-killing unrelated processes) on two shapes:

- **Consecutive identical tool calls:** streak reaching `DefaultToolCallStallThreshold` (`Shape: "identical"`).
- **Short repeating non-progressing cycles:** period-2 or period-3 alternating patterns with distinct signatures repeating across at least three cycles (`Shape: "cycle"`).

The threshold sits above Pi's built-in in-session recovery so harness-level recovery runs first before `tillr-run` ends the run.

A bash call that runs for at least one minute between its `tool_execution_start` and `tool_execution_end` events clears the counted history (`noteToolExecution`). Claude's stream has no such events: it reports a finished call as a `tool_result` block in a `user` line, which the detector does not read. Changed output clears that count (Section 6.1), so a Claude worker polling a long job with one repeated command is not ended while each poll returns new output.

### 6.1 Changed output clears the count (built)

This is the designer's decision [`D-WO7`](#D-WO7), made from an operator request; the owner may overturn it. The detector does this.

**Rule.** When a call finishes, the detector compares its result with the last result seen for the same signature (tool name plus canonical argument digest). If the two differ, it clears the counted history, as a one-minute bash call does today. Both shapes read that history, so the one rule covers identical streaks and short cycles.

- **What is compared.** A digest of the result's content and its error flag, and nothing else: call IDs, timestamps and other fields around the result are left out. The content is compacted JSON, so whitespace between JSON tokens is not a change; any other difference in the content counts as a change. There is no normalization, size threshold or per-tool list, because in a job poll the only thing that moves may be an elapsed-time number. This matches `repeatTracker.Observe` in [`tools/tillr-run/native/keep_going.go`](../../tillr-run/native/keep_going.go), which already restarts its streak on a changed result.
- **Duration does not matter.** A changed result clears the history however quickly the call returned. The one-minute bash rule stays as it is, beside this one.
- **Which results are read.** Results pair with counted calls by call ID: Claude's `tool_result` blocks by `tool_use_id`, and `tool_execution_end` by `toolCallId` where that event carries output. A result whose ID was never counted, such as a subagent's, is ignored.
- **No result seen.** A first result, or a call whose stream carries no output, clears nothing. That call counts as it does today.
- **After a change.** The last result for each signature is kept when the history is cleared. A job that stops advancing is therefore caught once the threshold's worth of further calls is made with unchanged output.

**Accepted limits.** A stuck loop whose output differs on every call, for example by a printed duration, is no longer ended here; the run's time limit still ends it. The same holds when a harness replaces very large output with a notice naming a new file for each call, which Claude Code did for a 29.5KB result on 2026-12-25.

---

## 7. Failure modes and concurrency

| Case | Implemented behavior |
| :--- | :--- |
| **Fresh repository with empty store** | `tillr operator brief --json` exits `0` with zeroed counts, empty `[]` arrays (never `null`), and `trunk.health = "green"` when `refs/tillr/green == HEAD` (else `"unproved"`). |
| **Standalone `--state` watch mode (no `items` table)** | `auto-item` filing and item-linked quiet periods never activate ([`R-TW-DR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/decision-record-files.md#R-TW-DR2)); episodes deliver directly to the configured owner with explicit `watch_silences`. |
| **Auto-item filing fails (busy store or closed backend)** | `RouteAutoItems` leaves the episode open and unlinked (never quiet or settled). `drain-store-busy` is `escalate` and wakes Rung 2 directly; `drain-backend-closed` (`auto-item` / `triage`) escalates via [`closed_backend_escalation.go`](../../tillr-drain/internal/policy/closed_backend_escalation.go) when no reachable triage backend can self-repair it. |
| **No whale attached during a Rung 2 meta-alarm** | `Evaluator.isWhaleAttached` checks both the owner flock lock (`.watch-attached/<sha256>.lock`) and `foreground_delivery.waiting_since`; once the rule's owner bound elapses with no whale or zero progress, `applyEscalationsTx` promotes to Rung 3 (`escalated_to = "owner"`). |
| **Concurrent `tillr-drain` pass and `tillr-watch` evaluation** | Strict one-writer split serialized by SQLite transactions: `tillr-watch` owns `alert_episodes` and `alert_escalations`; `tillr-drain` owns `items`, `alert_item_links` creation, and Rung 1 fixer staging; `tillr operator brief` is read-only. `--dedup-key` guarantees at most one open item per `(rule_id, subject_key)`. |
| **Unmigrated consumer rule without `delivery.remediation`** | `LoadRuleDocument`, `LoadRuleLayers`, and `tillr watch lint` refuse the rule with a diagnostic naming the rule and the two valid values (`"auto-item"` or `"escalate"`). |

---

## 8. Current values

Verified at `62b78f638716872899c7ced2f876f712c66125f1`. The prose above explains what each setting is for; this table is the only place the exact tunable values are stated.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Whale operating contract version | `1` | `whaleContractVersion` in [`tools/tillr-cli/operator.go`](../../tillr-cli/operator.go) |
| Operator brief JSON schema version | `1` | `briefSchemaVersion` in [`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go) |
| Operator brief store read timeout | `2s` (exit code `2` on breach) | `briefStoreTimeout` in [`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go) |
| Operator brief fixer stall age | `30m` | `briefFixerStallAge` in [`tools/tillr-cli/operator_brief.go`](../../tillr-cli/operator_brief.go) |
| Rung 1 fixer start grace before Rung 2 | `10m` | `DefaultFixerStartGrace` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Rung 1 fixer stall bound before Rung 2 | `30m` | `DefaultFixerStallAfter` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Loop-down owner bound (Rung 3) | `15m` | `DefaultLoopDownOwnerBound` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Unacknowledged meta-alarm owner bound (Rung 3) | `30m` | `DefaultWhaleEscalationBound` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Stalled red-trunk owner bound (Rung 3) | `2h` | `DefaultTrunkRedOwnerBound` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Rung 2 brief pointer command | `"tillr operator brief --json"` | `BriefPointerCommand` in [`tools/tillr/watch/escalation.go`](../../tillr/watch/escalation.go) |
| Owner escalation notify topic | `"alert.escalated"` | `TopicAlertEscalated` in [`tools/tillr/notify/owner.go`](../../tillr/notify/owner.go) |
| Auto-item dedup key format | `"watch:" + ruleID + ":" + subjectKey` | `AutoItemDedupKey` in [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tillr-drain/internal/alertroute/auto_item.go) |
| Repeated-tool-call stall threshold | `8` consecutive calls (or ≥ 3 cycles of period 2–3) | `DefaultToolCallStallThreshold` in [`tools/tillr-run/run/stall.go`](../../tillr-run/run/stall.go) |
| Shipped watch rules directory | `tools/tillr-watch/rules/` | [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/) |

---

## 9. Why it's this way

**Provenance.** Standing owner rulings [`R-AW1`](tillr-watch-alert-workflow.md#R-AW1), [`R-AW2`](tillr-watch-alert-workflow.md#R-AW2), [`R-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#1-the-ruling), [`OQ-TB3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB3), [`OQ-TB4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB4), and [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) remain in force, along with owner rulings [`OQ-WO1`](#OQ-WO1)–[`OQ-WO3`](#OQ-WO3) below. Every `D-WO` row is a designer decision, not an owner ruling, and the owner may overturn any of them. [`D-WO1`](#D-WO1)–[`D-WO6`](#D-WO6) answer the 2026-12-01 request; [`D-WO7`](#D-WO7) answers a later request about job polls ended as repeating calls.

| ID | Ruling / Decision | Date | Where |
| :--- | :--- | :--- | :--- |
| <a id="OQ-WO1"></a>[`OQ-WO1`](#OQ-WO1) | **Owner ruling (Option A; rejected routing every `auto-item` rule through `SeatTriage` first).** Deterministic `auto-item` rules with a structured filing template (including [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) drift items) file directly in `tillr-drain`, reserving `SeatTriage` for diagnostic rules. | 2026-12-01, owner | [Section 3.2](#32-deduplicated-auto-item-filing-and-quietre-wake-lifecycle) |
| <a id="OQ-WO2"></a>[`OQ-WO2`](#OQ-WO2) | **Owner ruling (Option A; rejected hard wall-clock ceilings that wake the owner while an attached whale is actively working).** Escalate to Rung 3 on direct owner-only obstacles or when no whale is attached or state makes zero progress past the loop-down, meta-alarm, or red-trunk owner bounds. | 2026-12-01, owner | [Section 4](#4-three-rung-out-of-band-escalation-ladder) |
| <a id="OQ-WO3"></a>[`OQ-WO3`](#OQ-WO3) | **Owner ruling (Option A; rejected placing these faces under `tillr drain`).** Expose `tillr operator brief [--json]` and `tillr operator contract [--json]` as a top-level `operator` noun because the surface composes `drain`, `watch`, `view`, and `item` state across binaries. | 2026-12-01, owner | [Section 2](#2-versioned-whale-operating-contract), [Section 5](#5-unified-read-only-operator-briefing) |
| <a id="D-WO1"></a>**D-WO1** | **Designer's decision (owner may overturn).** Ship the versioned, repo- and language-agnostic whale operating contract inside `tillr` via `tillr operator contract [--json]` and retire the external `attended-drain` skill and its four helper scripts. | 2026-12-01, designer | [Section 2](#2-versioned-whale-operating-contract), [Section 6](#6-native-repeated-tool-call-stall-detection) |
| <a id="D-WO2"></a>**D-WO2** | **Designer's decision (owner may overturn).** Require mandatory binary `delivery.remediation = "auto-item" \| "escalate"` on every watch rule, enforce `isLivenessRule` lint rejecting `auto-item` on loop/store/trunk-proof events (with `drain-backend-closed` permitted on `auto-item` / `triage` since `4ab491a9`), and retire the drifted `foreground` default. | 2026-12-01, designer | [Section 3.1](#31-mandatory-deliveryremediation-and-liveness-lint) |
| <a id="D-WO3"></a>**D-WO3** | **Designer's decision, governed by [`OQ-WO1`](#OQ-WO1) (owner may overturn).** Keep `tillr-watch` purely observational ([`R-AW2`](tillr-watch-alert-workflow.md#R-AW2)) and make `tillr-drain` the sole writer filing one deduplicated item per `(rule_id, subject_key)` (with [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) consumer-repo promotion), entering [`D-TW-AF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2)'s quiet period instead of settling on filing. | 2026-12-01, designer | [Section 3.2](#32-deduplicated-auto-item-filing-and-quietre-wake-lifecycle) |
| <a id="D-WO4"></a>**D-WO4** | **Designer's decision, governed by [`OQ-WO2`](#OQ-WO2) (owner may overturn).** Route `remediation = "escalate"` meta-alarms through the three-rung out-of-band ladder (Rung 1 express fixer bypass, Rung 2 immediate `operator-session` wake with structured evidence and remedy command, Rung 3 owner escalation via `tillr notify`). | 2026-12-01, designer | [Section 4](#4-three-rung-out-of-band-escalation-ladder) |
| <a id="D-WO5"></a>**D-WO5** | **Designer's decision, governed by [`OQ-WO3`](#OQ-WO3) (owner may overturn).** Expose one read-only, zero-polling briefing command (`tillr operator brief [--json]`) with `schema_version: 1`, 1-hour `wasted_work_1h` metrics from stored events, and exit-`2` degraded output when `.tillr/state.db` is locked or unreadable. | 2026-12-01, designer | [Section 5](#5-unified-read-only-operator-briefing) |
| <a id="D-WO6"></a>**D-WO6** | **Designer's decision (owner may overturn).** Reuse [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) for episode deduplication and quiet/re-wake lifecycle, [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) as the canonical first `auto-item` drift filer, [`authority-not-approval.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) / [`D-OD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) / [`D-OD13`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) for authority and remedy routing, and [`D-AT13`](tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](tillr-alert-triage-seat.md#D-AT15) for triage receiver fallback. | 2026-12-01, designer | [Section 3](#3-binary-watch-remediation-modes), [Section 4](#4-three-rung-out-of-band-escalation-ladder), [Section 5](#5-unified-read-only-operator-briefing) |
| <a id="D-WO7"></a>**D-WO7** | **Designer's decision, from an operator request (owner may overturn). Built.** Clear the repeated-call history when a call's result differs from the last result for the same tool and arguments, comparing the compacted content and the error flag. Rejected: ignoring numbers or small differences (a poll's elapsed time may be all that moves), a per-tool list (not generic), and only extending the one-minute bash rule to Claude (a fast poll with new output would still be ended). | 2026-12-25, designer | [Section 6.1](#61-changed-output-clears-the-count-built) |
