---
title: "Every alert gets an investigation and one recorded outcome, and silences bind a rule, variable, item, and bound"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: f4459250caf921c8e2955786fcc020d98ee36533
covers:
  - tools/tillr/watch/
  - tools/tillr-watch/
  - tools/tillr-item/internal/cli/request.go
  - tools/tillr-item/item/request.go
  - tools/tillr-drain/alarms/unsettled_watch_alerts.go
  - tools/tillr-view/alerts.go
  - tools/tillr-view/web/src/components/AlertsPage.tsx
tags: [watch, alerting, triage, observatory, view, tillr, drain, reference]
summary: "How tillr-watch separates alert condition state from mandatory investigation and settlement (silence, fix-rule, fix-fault, external-fix, or no-change), scopes durable silences to rule variables, open items, and explicit bounds, links alerts and items bidirectionally, and surfaces every episode, transition, and link across CLI, drain alarms, and the Observatory."
vantage:
  status-chip: true
---

# Every alert gets an investigation and one recorded outcome, and silences bind a rule, variable, item, and bound

> **Delivered copy.** This is `docs/reference/tillr-watch-alert-workflow.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch-alert-workflow.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-03 against `f4459250caf921c8e2955786fcc020d98ee36533`, except the `no-change` outcome ([Section 1.6](#16-no-change-settlement) and the statements about it elsewhere on this page), which was verified 2026-12-25 against `1861e3b62deff668478cd9bfd846892c952f9b11`. Owner rulings [`R-AW1`](#R-AW1) (amended 2026-12-07 to permit `--outcome no-change`) through [`R-AW6`](#R-AW6) and [`OQ-AW1`](#OQ-AW1)–[`OQ-AW3`](#OQ-AW3) govern the policy; designer decisions [`D-AW1`](#D-AW1)–[`D-AW18`](#D-AW18) and [`D-WSNC1`](#D-WSNC1)–[`D-WSNC5`](#D-WSNC5) govern the mechanism and may be overturned by the owner.

An alert episode tracks two independent facts: whether its condition is firing (**condition state**, `state`) and whether someone has established why it fired and recorded what settles it (**settlement**, `settlement_state`). Acknowledging (`ack`) covers one observed instance and never ignores a later one; only a recorded investigation plus a bounded variable-scoped `silence`, an item-linked `fix-rule` or `fix-fault` settlement, an `external-fix` settlement (when the fix landed outside the local store or closing a local item ended the condition), or a `no-change` settlement (when investigation establishes a known cause that requires neither a rule edit nor a code fix) settles an episode.

| Component | Lives in |
| :--- | :--- |
| Episode evaluation, single-instance watermarks, landing settlement, and rule-edit reconciliation | [`tools/tillr/watch/eval.go`](../../tillr/watch/eval.go), [`tools/tillr/watch/baseline.go`](../../tillr/watch/baseline.go), [`tools/tillr/watch/source.go`](../../tillr/watch/source.go) |
| Investigation, `ack`, `settle` (`fix-rule`, `fix-fault`, `external-fix`, `no-change`), episode transition guards, and item verification seam | [`tools/tillr/watch/lifecycle.go`](../../tillr/watch/lifecycle.go), [`tools/tillr/watch/episode_machine.go`](../../tillr/watch/episode_machine.go), [`tools/tillr/watch/tillr_source.go`](../../tillr/watch/tillr_source.go) |
| Rule variable derivation (`group_by` and `[rule.variables]`) and lint checks | [`tools/tillr/watch/variables.go`](../../tillr/watch/variables.go), [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) |
| Durable variable-scoped `watch_silences` and automatic/manual lifting | [`tools/tillr/watch/silences.go`](../../tillr/watch/silences.go) |
| Bidirectional `alert_item_links`, backfill, and transition history readers | [`tools/tillr/watch/links.go`](../../tillr/watch/links.go) |
| Unsettled reminders (`Pending`, `UnsettledReminders`) and status summaries | [`tools/tillr/watch/delivery.go`](../../tillr/watch/delivery.go), [`tools/tillr/watch/status.go`](../../tillr/watch/status.go) |
| Watch CLI (`investigate`, `settle`, `silence`, `ack`, `status`, `wait`, `lint`, help text) | [`tools/tillr-watch/lifecycle.go`](../../tillr-watch/lifecycle.go), [`tools/tillr-watch/main.go`](../../tillr-watch/main.go), [`tools/tillr-watch/silence.go`](../../tillr-watch/silence.go), [`tools/tillr-watch/status.go`](../../tillr-watch/status.go), [`tools/tillr-watch/wait.go`](../../tillr-watch/wait.go) |
| Filing items linked to alerts (`tillr item request --alert`) | [`tools/tillr-item/internal/cli/request.go`](../../tillr-item/internal/cli/request.go) |
| Standing `unsettled-watch-alerts` drain alarm | [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../tillr-drain/alarms/unsettled_watch_alerts.go) |
| Read-only `tillr-view alerts`, HTTP routes, and Observatory alert pages | [`tools/tillr-view/alerts.go`](../../tillr-view/alerts.go), [`tools/tillr-view/serve.go`](../../tillr-view/serve.go), [`tools/tillr-view/web/src/components/AlertsPage.tsx`](../../tillr-view/web/src/components/AlertsPage.tsx) |

**Reads with:** [Observatory pages and read faces](observatory-redesign.md) (the read-only principles every `tillr-view` alert surface follows), [item states](tillr-item-states.md) (the charter item states checked on settle and silence), [the alert triage seat](tillr-alert-triage-seat.md) (which shares the investigation record, outcome set, and `tracking_item_id`, and may not silence), [the tillr-watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md) ([Section 6.8](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#68-alert-investigation-mandatory-outcomes-tracking-item-links-and-variable-scoped-silences-d-tw64-d-tw65)), [settled-fingerprint reopen](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/settled-fingerprint-reopen.md), [windowed-ack reopen](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/windowed-ack-reopen.md), [general agent watch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md), and the contracts for [`tillr-watch`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-watch.md), [`tillr-view`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-view.md), and [`tillr-item`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-item.md).

---

## 1. Condition state, investigation, and settlement

### 1.1 Separating condition state from settlement

Each row in `alert_episodes` (`tools/tillr/watch/eval.go`) carries two independent state fields ([`D-AW1`](#D-AW1), [`D-AW11`](#D-AW11)):

1. **Condition state (`state`):** `open` (firing, current instance unacknowledged), `acknowledged` (firing, current instance seen), `silenced` (firing under an active `watch_silences` row), or `resolved` (the condition ended via `condition-cleared`, `rule-changed` when a rule edit leaves the episode's events non-matching per [`D-AW16`](#D-AW16), or the subject item reaching a terminal state per [D-TW63](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW63)).
2. **Settlement (`settlement_state`):** `uninvestigated`, `investigating`, `investigated`, or `settled` with an `outcome` of `silence`, `fix-rule`, `fix-fault`, `external-fix` ([`D-AW14`](#D-AW14)), or `no-change` ([`D-WSNC1`](#D-WSNC1)).

Auto-resolution never settles an episode: an unsettled episode whose condition clears stays unsettled until it is investigated and given an outcome ([`OQ-AW2`](#OQ-AW2)).

```mermaid
stateDiagram-v2
    [*] --> Uninvestigated: opened / reopened
    Uninvestigated --> Investigating: ack (one instance) or triage claim
    Investigating --> Uninvestigated: new instance arrives
    Uninvestigated --> Investigated: investigate
    Investigating --> Investigated: investigate
    Investigated --> Settled: silence, or settle fix-rule / fix-fault / external-fix / no-change
    Uninvestigated --> Settled: silence or settle with inline cause and evidence
    Settled --> Uninvestigated: non-landed silence lift while firing, or new post-settlement / post-landing instance
```

### 1.2 Mandatory investigation before settlement

An alert whose cause is unestablished cannot be settled ([`D-AW1`](#D-AW1), [`D-AW2`](#D-AW2)):

```text
tillr watch investigate <alert-id> (--store <path> | --state <path>) --by <actor> --cause <text> --evidence <text>
```

- `Evaluator.Investigate` (`tools/tillr/watch/lifecycle.go`) records `investigated_by`, `investigated_at`, `investigation_cause`, and `investigation_evidence` on the episode, sets `settlement_state = 'investigated'`, and appends `watch.alert.investigated`.
- `--evidence` names the concrete facts inspected (event sequences, timing records, run logs, verdict paths). `--cause` states the mechanism established from them; blank values and `"unknown"` are refused.
- `settle` and `silence` accept `--cause` and `--evidence` inline to record the investigation and outcome in one transaction. Attempting settlement without a prior recorded investigation or inline flags returns `ErrInvestigationRequired` (CLI exit `2`) without modifying the store.

### 1.3 Outcomes: `silence`, `fix-rule`, `fix-fault`, `external-fix`, and `no-change`

Prose-only `resolve` and unbounded `track` are retired; settlement uses only the closed outcome set ([`R-AW1`](#R-AW1), [`D-AW2`](#D-AW2), [`D-AW14`](#D-AW14), [`D-WSNC1`](#D-WSNC1)), enforced in `CanSettleEpisode` (`tools/tillr/watch/episode_machine.go`) and `validateSettleOptions` (`tools/tillr/watch/lifecycle.go`):

| Outcome | Meaning | Command | Preconditions |
| :--- | :--- | :--- | :--- |
| **`silence`** | The rule is useful, and this variable binding is suppressed while an open item is in flight. | `tillr watch silence [<alert-id> \| --rule <id> [--var <k>=<v>...]] --by <actor> --item <item-id> --reason <text> (--until <dur\|time> \| --until-change)` | Recorded or inline investigation; non-empty `--by` and `--reason`; actor is not `tillr-triage`; `<item-id>` is open; variable binding on a parameterized rule; explicit bound. |
| **`fix-rule`** | The rule fired falsely, too eagerly, or with the wrong grouping. | `tillr watch settle <alert-id> --by <actor> --outcome fix-rule --item <item-id> [--link-kind filed\|linked]` | Recorded or inline investigation; non-empty `--by`; `<item-id>` exists and is not `closed`; if finished, it finished after the episode opened. |
| **`fix-fault`** | The episode found a defect in code, tests, configuration, or tooling tracked in this store. | `tillr watch settle <alert-id> --by <actor> --outcome fix-fault --item <item-id> [--link-kind filed\|linked]` | Same as `fix-rule`. |
| **`external-fix`** | The fix landed outside this store (for example, in upstream `tillr` for a consumer repository) or closing a local item without landing ended the condition ([`D-AW14`](#D-AW14), [`D-AW18`](#D-AW18)). | `tillr watch settle <alert-id> --by <actor> --outcome external-fix (--repo <repo> --commit <commit> \| --ref <text>) --reason <text>` | Recorded or inline investigation; non-empty `--by` and `--reason` (not `"unknown"`); either both `--repo` and `--commit` or `--ref` alone (mutually exclusive); `--item` and `--link-kind` omitted. |
| **`no-change`** | Investigation established a known cause (such as transient host load, an expected one-off operator action, or a benign burst) that requires neither a rule edit nor a code fix (2026-12-07 amendment to [`R-AW1`](#R-AW1); [`D-WSNC1`](#D-WSNC1), [`D-WSNC2`](#D-WSNC2)). | `tillr watch settle <alert-id> --by <actor> --outcome no-change --cause <text> --evidence <text>` | Non-empty `--by`, `--cause` (not `"unknown"`), and `--evidence` supplied on every call (even when already `investigated`); `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, and `--reason` omitted. |

- **Filed vs. linked (`item_link_kind`):** Item-linked `settle` (`fix-rule` or `fix-fault`) rejects `--repo`, `--commit`, `--ref`, and `--reason`. `item_link_kind` is `"filed"` when the investigation created the item or `"linked"` when the item was already open for the same cause.
- **Closed and finished items (`validateStoreSettleItemWithItems` in `tools/tillr/watch/lifecycle.go`, `validateSourceSettleItem` in `tools/tillr/watch/source.go`):** Both item-linked outcomes refuse a `closed` item even when closing it ended the condition ([`D-AW18`](#D-AW18)); the refusal directs the actor to file a new item or run `tillr watch settle <alert-id> --by <actor> --outcome external-fix --ref <item-id> --reason <text>`. For a non-closed finished item (such as `landed`), `settle` compares the episode's `opened_seq` with the item's terminal event sequence: an item that finished after the alert opened settles the episode, while an earlier finished item is refused; that refusal also prints the `external-fix --ref <item-id>` command for a fix that landed outside this store (including a `resolved-elsewhere` item). `silence` always requires an open item.

### 1.4 External-fix settlement

`OutcomeExternalFix` (`"external-fix"`, `tools/tillr/watch/lifecycle.go`) settles an episode without fabricating a local queue item ([`D-AW14`](#D-AW14), [`D-AW18`](#D-AW18)):

- **Columns and migration:** `alert_episodes` carries four nullable `TEXT` columns (`settled_repo`, `settled_commit`, `settled_ref`, `settled_reason`) registered via `store.RegisterColumn` in `tools/tillr/watch/eval.go` (and mirrored on `memEpisode` in `tools/tillr/watch/source.go`). `hasExternalSettleColumns` is checked independently from `hasSettlementColumns` so read-only readers continue working against older stores while `NeedsSettleMigration` requests migration before writing an `external-fix` settlement.
- **Event and CLI output:** `watch.alert.settled` records `alert_id`, `rule_id`, `subject_key`, `severity`, `by`, `outcome: "external-fix"`, `reason`, `settled_seq`, and either `repo` + `commit` or `ref`, omitting `item_id` and `item_link_kind` and writing no row to `alert_item_links`. The CLI prints `alert <id> settled (external-fix -> <repo>@<commit>)` or `alert <id> settled (external-fix -> <ref>)`.
- **Escalation clearing and idempotency:** Every `Evaluator.Settle` transition (`fix-rule`, `fix-fault`, and `external-fix`) sets `settlement_state = 'settled'`, records the single-instance watermarks (`settled_seq`, `settled_fingerprint`, `settled_lag_pair`), clears `escalated_to` and `active_triage_run_id`, and sets `triage_state = 'settled'` when triage columns exist. `Pending` (`tools/tillr/watch/delivery.go`) and `OwnerStatus.readPending` (`tools/tillr/watch/status.go`) skip `watch.alert.escalated` notices once `settlement_state == 'settled'`. Repeating `settle --outcome external-fix` with identical outcome, target, and reason is an idempotent no-op (exit `0`); any mismatch fails (`checkSettleConflict`, exit `1`).

### 1.5 Alignment with the alert triage seat

This workflow and [the alert triage seat](tillr-alert-triage-seat.md) share one schema and one actor-neutral evaluator interface ([D-TW65](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW65), [`D-AW2`](#D-AW2)):

- **Actor distinction:** Operating sessions call `investigate`, `settle`, and `silence` with `--by operator-session` (or their actor id); the triage runner writes `investigate` and `settle` through `Evaluator.RecordTriage` (`tools/tillr/watch/triage.go`) as `tillr-triage`.
- **Shared outcome mapping:** Triage's `filed` and `linked` outcomes write `item_link_kind` alongside `fix-fault` or `fix-rule` and set `tracking_item_id`. Triage's `escalated` outcome records the investigation and leaves the episode unsettled unless an item is attached; when a fix belongs outside the local store or investigation establishes a known one-off cause requiring neither a rule edit nor a code fix, triage escalates to `operator-session` and the operator settles with `--outcome external-fix` or `--outcome no-change`. `validateRecordTriageOptions` (`tools/tillr/watch/triage.go`) accepts only `filed`, `linked`, and `escalated` and never exposes `no-change` directly to the triage seat.
- **Triage never silences:** Both the triage command shim and `Evaluator.Silence` (`tools/tillr/watch/silences.go`) refuse silences by the triage actor ([D-AT6](tillr-alert-triage-seat.md#D-AT6)).
- **No `expected` outcome:** `--outcome expected` and `--outcome silence` on `settle` are refused; a benign trigger is settled either with a `fix-rule` item when the rule should be narrowed ([OQ-AT2](tillr-alert-triage-seat.md#OQ-AT2)) or by an operator with `--outcome no-change` when investigation establishes a known transient or one-off cause requiring neither a rule edit nor a code fix (2026-12-07 amendment to [`R-AW1`](#R-AW1), [`D-WSNC1`](#D-WSNC1), [`D-WSNC2`](#D-WSNC2)).

### 1.6 No-change settlement

`OutcomeNoChange` (`"no-change"`, `tools/tillr/watch/lifecycle.go`; landed in `9bf4e592aabcc96eb55ecb9f43c491936524eefc` and hardened in `282b0a25475690549cbef4210ec5eb22d3e71aff`) settles an investigated episode for one observed instance without filing a queue item or misusing `external-fix` ([`D-WSNC1`](#D-WSNC1)–[`D-WSNC5`](#D-WSNC5)):

- **State machine and flag validation (`D-WSNC1`, `D-WSNC2`):** `CanSettleEpisode` (`tools/tillr/watch/episode_machine.go`) accepts `OutcomeNoChange` alongside `"fix-rule"`, `"fix-fault"`, and `OutcomeExternalFix`. In `validateSettleOptions` (`tools/tillr/watch/lifecycle.go`), `OutcomeNoChange` rejects any non-empty `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, or `--reason`, and always calls `validateInvestigationFields` to require non-empty `--by`, `--cause` (refusing `"unknown"` case-insensitively), and `--evidence` even when `settlement_state` is already `"investigated"`. At the CLI layer, `runEpisode` (`tools/tillr-watch/lifecycle.go`) also rejects any explicitly supplied `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, or `--reason` flag even when empty (`--<flag> is not accepted with --outcome no-change`) and requires `--cause` and `--evidence` together.
- **Persistence and zero schema migration (`D-WSNC3`):** `validateSettleItem` and `validateStoreSettleItem` (`tools/tillr/watch/lifecycle.go`) and `Evaluator.Settle` on the in-memory path skip queue-item lookup for `OutcomeNoChange`. `NeedsSettleMigration` requires only the existing settlement, tracking, and lag-pair columns (`hasSettlementCols && hasTrackingCol && hasLagPairCol`), not the `external-fix` columns. Both SQLite (`Evaluator.Settle` in `tools/tillr/watch/lifecycle.go`) and in-memory (`memoryState.settle` in `tools/tillr/watch/source.go`) persist `settlement_state = "settled"`, `outcome = "no-change"`, `tracking_item_id = NULL`, `item_link_kind = NULL`, investigation metadata (`investigated_by`, `investigated_at`, `investigation_cause`, `investigation_evidence`), and single-instance watermarks (`settled_by`, `settled_at`, `settled_seq`, `settled_fingerprint`, `settled_lag_pair`), append `watch.alert.investigated` and `watch.alert.settled` (omitting `item_id` and external-fix fields), and write no row to `alert_item_links`.
- **Idempotency and conflict detection (`D-WSNC4`):** `readEpisodeAction` (`tools/tillr/watch/lifecycle.go`) and `memoryState.readEpisodeActionLocked` (`tools/tillr/watch/source.go`) load `investigation_cause` and `investigation_evidence` onto `episodeAction`. Repeating `settle --outcome no-change` on an already-settled episode succeeds idempotently (exit `0`, with no duplicate events appended in SQLite or `memoryState.settle`) only when `settled_by`, `outcome`, `investigation_cause`, and `investigation_evidence` all match exactly in `checkSettleConflict`; any mismatch returns `alert <id> is already settled by <actor> (outcome=<outcome>)` (exit `1`).
- **Reopening on count rules (added after the design):** on a `count_in_window` rule (one that fires when enough matching events fall inside a time window), a settled `no-change` episode reopens only once the events recorded after `settled_seq` reach the rule's threshold by themselves. The events already explained by the settlement stop counting toward a reopen, so one more event does not wake anyone. `(episode).reopenCause` (`tools/tillr/watch/eval.go`) applies this before the reopen rules in [Section 3.1](#31-single-instance-watermarks-on-ack-and-settle), for both the SQLite and in-memory paths.
- **CLI help, output, and status rendering (`D-WSNC5`):** `runEpisode` (`tools/tillr-watch/lifecycle.go`) lists `fix-rule, fix-fault, external-fix or no-change` in `--outcome` help and prints `alert <id> settled (no-change)` with no dangling target arrow. `help` (`tools/tillr-watch/main.go`) documents `tillr watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome no-change --cause TEXT --evidence TEXT`. `ReadStatusWithOptions` (`tools/tillr/watch/status.go`) and `memoryState.readStatusInto` (`tools/tillr/watch/source.go`) project `Outcome` and `SettledBy` for settled `no-change` episodes, and `renderStatus` (`tools/tillr-watch/status.go`) formats them with `outcome=no-change settled_by=<jsonString(a.SettledBy)>`.
- **Regression coverage:** [`tools/tillr/watch/settlement_test.go`](../../tillr/watch/settlement_test.go) (`TestSettleNoChange`) covers SQLite and in-memory persistence, missing/invalid fields, incompatible flags, `NULL` item fields, absent `alert_item_links` rows, omitted `item_id` event payloads, idempotent retries, conflict errors, and status projection; [`tools/tillr-watch/external_fix_test.go`](../../tillr-watch/external_fix_test.go) (`TestWatchCLISettleNoChange`) and [`tools/tillr-watch/settlement_test.go`](../../tillr-watch/settlement_test.go) cover CLI help, explicit empty incompatible flags, output formatting, retries, reminders, and text/JSON status rendering; [`tools/tillr-watch/item_fault_rule_test.go`](../../tillr-watch/item_fault_rule_test.go) (`TestDrainRepeatedVerifierRefusalsRule`) covers the fresh threshold on a count rule.

---

## 2. Rule variables and variable-scoped silences

### 2.1 Named rule variables

`resolveVariables` and `extractVariables` (`tools/tillr/watch/variables.go`) attach a canonical JSON map (`variables_json`) to every episode ([`D-AW3`](#D-AW3)):

1. **Derived from `[rule.when].group_by`:** A single non-global path exposes one variable named after its last dot-separated segment (for example, `group_by = "slowest_check"` exposes `slowest_check`). A composite `group_by` ([D-TW50](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW50)) exposes each path's last segment in order. `group_by = "global"` exposes no variables (`{}`).
2. **Declared in `[rule.variables]`:** An optional table maps valid ASCII identifiers (`validVarIdent`) to bare event field paths without an `"event."` prefix (`validVariableEventPath`). A declared name on a `group_by` path aliases the derived variable; a declared name on another path extracts that scalar field from the newest counted event (formatting numeric and boolean scalars and omitting non-scalars or absent fields).

`lintRuleFile` (`tools/tillr/watch/lint_rules.go`) rejects invalid variable identifiers, invalid or `"event."`-prefixed paths, collisions with derived names, duplicate aliases, `[rule.variables]` on `lag_behind` rules, and `{{var.<name>}}` guidance placeholders referencing undeclared variables.

### 2.2 Durable `watch_silences`

Silences live in their own table (`tools/tillr/watch/silences.go`) so suppression survives quiet gaps where an episode resolves and later re-fires ([`D-AW4`](#D-AW4)):

```sql
CREATE TABLE IF NOT EXISTS watch_silences (
    silence_id             TEXT PRIMARY KEY,
    rule_id                TEXT NOT NULL,
    vars_json              TEXT NOT NULL,
    tracking_item_id       TEXT NOT NULL,
    created_by             TEXT NOT NULL,
    created_at             INTEGER NOT NULL,
    reason                 TEXT NOT NULL,
    investigation_cause    TEXT NOT NULL,
    investigation_evidence TEXT NOT NULL,
    source_alert_id        TEXT,
    silence_until_ms       INTEGER,
    silence_on_fingerprint TEXT,
    lifted_at              INTEGER,
    lifted_by              TEXT,
    lifted_reason          TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS watch_silences_active_scope
    ON watch_silences(rule_id, vars_json) WHERE lifted_at IS NULL;
```

- **Binding:** On a parameterized rule, `silence` requires either `<alert-id>` (binding the episode's full `variables_json`) or `--rule <id>` with at least one `--var <name>=<value>`. Unknown variable names or missing bindings on parameterized rules exit `2`. Global rules use the same path with `vars_json = "{}"` ([`OQ-AW3`](#OQ-AW3)).
- **Item and bound:** Every silence names an open item and carries `--until <dur|time>` or `--until-change` ([`R-AW5`](#R-AW5), [`OQ-AW1`](#OQ-AW1)). `--until-change` requires a rule with `when.fingerprint` and an active episode supplying the baseline fingerprint.
- **Matching and quiet gaps:** An un-lifted silence matches an episode of its rule when every key/value in `vars_json` equals the episode's variable of that name, the linked item is still open, and the bound holds. Matching episodes stay `state = 'silenced'` and `settlement_state = 'settled'` (`outcome = 'silence'`), keep counting observations, and open directly as silenced if they re-fire after clearing during the silence. Partial `--var` bindings on composite rules match any value of unnamed variables.
- **Lifting:** A silence lifts automatically when its linked item reaches a terminal state (`lifted_reason = "item-<state>"`, such as `"item-landed"` or `"item-closed"`) or its bound expires (`"silence-expired"` or `"fingerprint-changed"`), or manually via `tillr watch silence lift <silence-id> --by <actor> --reason <text>`. Lifting appends `watch.silence.lifted`. `tillr watch silence list [--all] [--json]` lists active (or all) silences.

### 2.3 Standalone `--state` neutrality

`tools/tillr/watch` imports neither `tillr-item` nor `tillr-drain` (enforced by `TestSourceNeutralCoreFilesHaveZeroTillrImports` in `tools/tillr/watch/source_eval_test.go`, [`D-AW10`](#D-AW10)). Variables, `watch_silences`, `alert_item_links`, investigation, and settlement work identically in standalone `--state <path>` SQLite files (`tools/tillr/watch/state_sqlite.go`). Queue-item existence and state verification for `fix-rule`, `fix-fault`, and `silence` is injected via an optional seam on `TillrStoreSource` (`tools/tillr/watch/tillr_source.go`); outside a `tillr` store, `--item` accepts any non-empty external reference, and `--outcome external-fix` and `--outcome no-change` work identically in both modes.

---

## 3. Watermarks, alert-to-item links, landing, and rule edits

### 3.1 Single-instance watermarks on `ack` and `settle`

`alert_episodes` stores single-instance watermarks (`acked_seq`, `acked_fingerprint`, `acked_lag_pair`, `settled_seq`, `settled_fingerprint`, `settled_lag_pair`) alongside `tracking_item_id`, `item_link_kind`, `silence_id`, `reopen_count_for_item`, `escalated_to`, and `last_reminded_at` (`tools/tillr/watch/eval.go`, [`D-AW5`](#D-AW5), [`D-AW11`](#D-AW11), [`D-AW17`](#D-AW17)):

1. **`ack` covers one observed instance ([`R-AW4`](#R-AW4), [`D-AW11`](#D-AW11)):** `ack` refuses `--item`, moves `settlement_state` from `uninvestigated` to `investigating`, and never blocks `condition-cleared` ([D-TW72](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW72)). A newer instance (a newer matching event, a `reopen_when` match on `lag_behind` per [D-TW75](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW75), a changed fingerprint, or a changed lag pair) with no active silence reopens the episode as `open` and `uninvestigated` (`cause = "new-instance"` or `"reopen-when"`).
2. **`settle` covers one observed instance ([`D-AW5`](#D-AW5), [`D-AW14`](#D-AW14), [`D-AW17`](#D-AW17), [`D-WSNC3`](#D-WSNC3)):** `(episode).reopenCause` (`tools/tillr/watch/eval.go`) distinguishes fingerprinted rules from unfingerprinted rules:
   - When a rule declares `when.fingerprint` (`len(r.When.Fingerprint) > 0`, [D-TW32](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW32)), later matching observations carrying the same concrete scalar `settled_fingerprint` refresh `last_observed_seq`, `observation_count`, and `bundle_json` without reopening; only a changed `settled_fingerprint` (or an observation past `settled_seq` where all fingerprinted fields are absent/`null`) reopens the episode.
   - When a rule declares no `when.fingerprint` ([D-TW20](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW20)), any matching event past `settled_seq` (or changed `settled_lag_pair` / `reopen_when` on `lag_behind`) reopens the episode.
   - On reopen with `tracking_item_id` set and the item still open, `reopen_count_for_item` increments and `tracking_item_id` is retained for context. On reopen after a terminal tracking item, `cause` is `"recurred-after-item-<state>"` (or `"silence-item-<state>"` when `outcome == "silence"`). On reopen of an `external-fix` or `no-change` episode, `settled_*` columns are cleared and `cause` is `"new-instance"` or `"reopen-when"`.
   - A `no-change` episode on a `count_in_window` rule must first collect a full threshold of events after `settled_seq` ([Section 1.6](#16-no-change-settlement)); only then do the rules above apply.
3. **Suppression across instances requires a silence ([`R-AW5`](#R-AW5)).**

### 3.2 Durable bidirectional `alert_item_links`

Scalar `tracking_item_id` tracks the episode's current item pointer, while `alert_item_links` (`tools/tillr/watch/links.go`) preserves every alert-to-item link across recurrences and indexes reverse lookups by item ([`R-AW6`](#R-AW6), [`D-AW12`](#D-AW12)):

```sql
CREATE TABLE IF NOT EXISTS alert_item_links (
    alert_id   TEXT NOT NULL REFERENCES alert_episodes(alert_id),
    item_id    TEXT NOT NULL,
    relation   TEXT NOT NULL,   -- 'filed' | 'silence' | 'fix-fault' | 'fix-rule' | 'tracked'
    linked_at  INTEGER NOT NULL,
    linked_by  TEXT,
    note       TEXT,
    event_seq  INTEGER NOT NULL,
    PRIMARY KEY (alert_id, item_id)
);
CREATE INDEX IF NOT EXISTS alert_item_links_by_item
    ON alert_item_links(item_id, linked_at, alert_id);
```

- **Filing from an alert:** `tillr item request --alert <alert-id>` (repeatable, parsed in `tools/tillr-item/internal/cli/request.go`) links through `LinkAlertItemInTx` in the same SQLite transaction as item creation (`tools/tillr-item/item/request.go`). When alerts live in a separate `watch.db` file, it checks every alert id before filing and links with `watch.LinkRequestAlerts` after the item commits; if that link fails, re-running the same command completes it. An unknown alert id files nothing. Linking works on episodes in any state (including `resolved`), appends `watch.alert.item-linked`, and neither silences repeats nor settles the episode.
- **Settling or silencing:** Item-linked `settle` upserts `fix-fault` or `fix-rule`; `silence` upserts `silence` without overwriting an existing `fix-fault` or `fix-rule` relation. Neither `external-fix` nor `no-change` writes an `alert_item_links` row. Earlier links survive recurrences.
- **Backfill and read-only projection:** Writable migration runs `backfillAlertItemLinks` (`tools/tillr/watch/eval.go`) from `tracking_item_id` and `watch.alert.*` events (using relation `tracked` for legacy `track` events). Read-only callers on unmigrated stores project links from those same sources without writing.

### 3.3 Item landing and rule-definition edits

- **When a linked item lands ([`D-AW15`](#D-AW15)):** `itemTerminalChecker.isLanded` (`tools/tillr/watch/source.go`) treats any non-`closed` charter terminal state (such as `landed`) as finished fix work, while `closed` and missing items are not.
  - When an active silence lifts with `item-<state>` for a non-closed terminal state and no matching observation arrived after `landed_seq = max(last_observed_seq, settled_seq, item.event_seq)`, `settleSilencedOnLanding` / `recordSilenceLandedBeforeResolve` (`tools/tillr/watch/eval.go`) appends `watch.alert.settled` (`by: "evaluator"`, `outcome: "silence"`, `settled_seq: landed_seq`) and keeps `settlement_state = 'settled'` with `tracking_item_id` preserved (`state = 'open'` while pre-landing events remain in window, without waking anyone or listing as unsettled). Only a post-landing matching observation reopens the episode (`cause = "silence-item-<state>"`) or opens a new episode unsilenced.
  - When `tracking_item_id` on a `fix-fault` or `fix-rule` settled episode lands before any post-settlement observation, `settled_seq` advances to `max(settled_seq, item.event_seq)` so pre-landing observations stay covered.
  - When a silence lifts due to `item-closed`, bound expiry, or manual `silence lift`, a still-firing episode reopens immediately as `open` and `uninvestigated`.
- **When an enabled rule's definition changes ([`D-AW16`](#D-AW16)):** `watch_rule_baselines` tracks `eval_definition_hash` alongside `definition_hash` (`tools/tillr/watch/baseline.go`). `RuleStore.Add`, `RuleStore.Tune`, and `RuleStore.Reset` update `definition_hash` while leaving `eval_definition_hash` at the last evaluated hash until `EvaluateRules` reconciles active episodes; file edits are detected whenever `definitionHash(rule)` differs from `eval_definition_hash`.
  - If an active episode's observations no longer satisfy `[rule.when]` (including a `scope` edit putting the rule out of scope), the evaluator sets `state = 'resolved'`, `resolved_reason = 'rule-changed'`, and appends `watch.alert.resolved` (`reason: "rule-changed"`, actor `"evaluator"`), leaving `settlement_state` untouched per [`OQ-AW2`](#OQ-AW2).
  - If an active event-rule episode still fires on a narrower subset of in-window events, the evaluator refreshes `last_observed_seq`, `last_observed_at`, `observation_count`, `condition_fingerprint`, `bundle_json`, and `variables_json`, updating `settled_fingerprint` or `acked_fingerprint` when narrowing drops the newest matched sequence below the prior `last_observed_seq` within `settled_seq`/`acked_seq` so pre-settlement observations do not trigger a false `"new-instance"` reopen.

---

## 4. Surfacing unsettled alerts and Observatory read faces

### 4.1 CLI `status`, `wait` reminders, and the standing drain alarm

Unsettled episodes, including resolved ones, surface in three CLI/drain places ([`D-AW6`](#D-AW6)):

1. **`tillr watch status` (`tools/tillr/watch/status.go`, `tools/tillr-watch/status.go`):** Read-only; leads with counts of unsettled (`uninvestigated`, `investigating`, `investigated`), settled, and active silences. `--unsettled` lists every episode still owing a settlement. In `renderStatus`, `external-fix` settlements print `outcome=external-fix settled_by="<actor>" external="<target>" reason="<reason>"`, and `no-change` settlements print `outcome=no-change settled_by="<actor>"` ([`D-WSNC5`](#D-WSNC5)).
2. **`tillr watch wait` (`tools/tillr/watch/delivery.go`, `tools/tillr-watch/wait.go`):** Advancing `seen_seq` confirms notice delivery without retiring an unsettled episode. Unsettled episodes routed or escalated to the waiting owner are re-emitted with an `UNSETTLED` banner after `unsettled_remind_after` (`DefaultUnsettledRemindAfter = 15m`, overridable via `--unsettled-remind-after`), excluding episodes escalated to `owner`. The notice footer (`printAlertActions`) prints templates for `investigate`, `settle` (both item-linked and `external-fix`), `silence`, and `ack`.
3. **`tillr drain why` (`tools/tillr-drain/alarms/unsettled_watch_alerts.go`):** Raises the standing `unsettled-watch-alerts` alarm with count, oldest unsettled age, and alert ids, excluding episodes under a live triage claim or escalated to `owner`.

### 4.2 Observatory routes, pages, and transition history

All alert read surfaces are strictly read-only and follow [Observatory pages and read faces](observatory-redesign.md) ([`R-AW6`](#R-AW6), [`D-AW13`](#D-AW13)):

| Surface | Address / Face | Role |
| :--- | :--- | :--- |
| **Alerts ledger** | `#/alerts` (`AlertsLedger` in `AlertsPage.tsx`) | Active and resolved episodes (unsettled and active first), filterable by state, rule, severity, settlement, and triage, plus active silences. |
| **Alert page** | `#/alert/<alert-id>` (`AlertPage` in `AlertsPage.tsx`) | Episode metadata, settlement details (including `external-fix` target, actor, and reason), full transition history, linked items with live states, captured bundle, and sibling episodes of the same rule and subject. |
| **Home panel** | `#/` (`HomeAlertsPanel`, `isAlertsPromoted`) | Counts and top active/unsettled alerts; promoted to the top when a high-severity, unsettled, or owner-escalated alert is active. |
| **Item page section** | `#/item/<item-id>` (`ItemLinkedAlerts` in `ItemRunPages.tsx`, `ItemDetailPane.tsx`) | Every linked alert with rule, subject, states, and relation, or an explicit empty statement. |
| **CLI, HTTP, WebSocket** | `tillr-view alerts`, `GET /api/v1/alerts`, `GET /api/v1/alerts/{id}`, `linked_alerts` on `GET /api/v1/items/{id}` and `tillr item show` | Shared Go projections (`tools/tillr-view/alerts.go`, `tools/tillr-view/serve.go`); stores without `alert_episodes` return an explicit `absent: true` empty payload rather than an error. |

`ReadAlertTransitions` (`tools/tillr/watch/links.go`) reconstructs each episode's history from stored `watch.alert.*` and `watch.silence.lifted` events in sequence order:

| State change | Stored event | Actor |
| :--- | :--- | :--- |
| `fired` | `watch.alert.opened` (first episode) | `evaluator` |
| `acknowledged` | `watch.alert.acknowledged` | `--by` value |
| `investigated`, `settled` | `watch.alert.investigated`, `watch.alert.settled`, `watch.alert.item-linked`, `watch.alert.tracked` | `--by` value (or `evaluator` on landing settlement) |
| `silenced`, `silence-lifted` | `watch.alert.silenced`, `watch.silence.lifted` | `--by` value, or `evaluator` on automatic lift |
| `resolved` | `watch.alert.resolved` | `evaluator` (`condition-cleared`, `rule-changed`, or item ending) |
| `re-fired` | `watch.alert.reopened`, or `watch.alert.opened` on a later episode | `evaluator` |

Events without a recorded actor render `"not recorded"` rather than an invented actor. Linked items, silences, structured `external-fix` columns, and transition history are the complete record of action; there is no separate free-text action log ([`R-AW6`](#R-AW6)).

---

## 5. Edge cases, concurrency, and failure modes

| Case | Behavior ([`D-AW7`](#D-AW7)) |
| :--- | :--- |
| **New matching event after `ack`** | Reopens as `open` and `uninvestigated` (`cause = "new-instance"`) and wakes the receiver. |
| **Concurrent `settle` by two actors** | Both run in write transactions; the second exits `0` only if actor, outcome, and target (item, external target + reason, or `no-change` cause + evidence per [`D-WSNC4`](#D-WSNC4)) match, otherwise exits `1` naming the existing settlement. |
| **Silenced and unsilenced bindings fire in one pass** | The silenced binding counts quietly; the unsilenced binding opens and wakes the receiver. |
| **Silenced binding clears, then fires again** | First episode resolves; next opens directly as `silenced` and wakes nobody. |
| **Silence's item lands vs. closes before `--until`** | Non-closed terminal state (`landed`) lifts the silence and records landing settlement on pre-landing observations (`D-AW15`); `item-closed` lifts and reopens a still-firing episode immediately as `open` and `uninvestigated`. |
| **Rule definition changes while an episode is open** | Non-matching episodes resolve with `resolved_reason = "rule-changed"` leaving `settlement_state` unchanged (`D-AW16`); narrower still-firing episodes refresh bundle, count, variables, and watermarks without a false reopen. |
| **Episode resolves before investigation** | Remains unsettled in `status --unsettled`, `wait` reminders, `tillr drain why`, and triage dispatch; `tillr item request --alert` links without reopening. |
| **Invalid ids, closed item on `silence` / item-linked `settle`, `--outcome expected`, or invalid `external-fix` / `no-change` flags** | Refused before any write; closed-item refusals on `fix-rule`/`fix-fault` print the exact `external-fix --ref <item-id>` command ([`D-AW18`](#D-AW18)); `no-change` refuses missing/blank `--by`, `--cause`, or `--evidence`, `--cause unknown`, and any explicit `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, or `--reason` flag ([`D-WSNC2`](#D-WSNC2)). |
| **Multiple items across recurrences** | `tracking_item_id` holds the latest; `alert_item_links` retains every link. |
| **Triage seat attempts `silence`** | Refused by both the triage command shim and `Evaluator.Silence`. |

---

## 6. What this does not do

- Builds no separate free-text action table or extra `no-change` schema columns apart from `alert_item_links`, `watch_silences`, structured `external-fix` columns, and existing `investigation_cause`/`investigation_evidence` columns on `alert_episodes` ([`R-AW6`](#R-AW6), [`D-AW12`](#D-AW12), [`D-AW14`](#D-AW14), [`D-WSNC3`](#D-WSNC3)).
- Opens no writable store handle in `tillr-view`.
- Executes no automatic remedies and never caps, benches, or fails queue work ([`R-AW2`](#R-AW2), [`R-AW3`](#R-AW3)).
- Never allows `ack` to suppress a later instance, a silence without an open item and bound, or automated triage to silence an alert.
- Imports neither `tillr-item` nor `tillr-drain` in `tools/tillr/watch` ([`D-AW10`](#D-AW10)).

---

## 7. Current values

Verified at `f4459250caf921c8e2955786fcc020d98ee36533`; the `OutcomeNoChange` row at `1861e3b62deff668478cd9bfd846892c952f9b11`.

| Parameter or symbol | Value | Defined in |
| :--- | :--- | :--- |
| `DefaultUnsettledRemindAfter` | `15m` | [`tools/tillr/watch/delivery.go`](../../tillr/watch/delivery.go) |
| `OutcomeExternalFix` | `"external-fix"` | [`tools/tillr/watch/lifecycle.go`](../../tillr/watch/lifecycle.go) |
| `OutcomeNoChange` | `"no-change"` | [`tools/tillr/watch/lifecycle.go`](../../tillr/watch/lifecycle.go) |
| `UnsettledWatchAlerts` alarm id | `"unsettled-watch-alerts"` | [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../tillr-drain/alarms/unsettled_watch_alerts.go) |
| `alert_item_links.relation` values | `'filed'`, `'silence'`, `'fix-fault'`, `'fix-rule'`, `'tracked'` | [`tools/tillr/watch/links.go`](../../tillr/watch/links.go) |
| External-fix episode columns | `settled_repo`, `settled_commit`, `settled_ref`, `settled_reason` | [`tools/tillr/watch/eval.go`](../../tillr/watch/eval.go), [`tools/tillr/watch/lifecycle.go`](../../tillr/watch/lifecycle.go) |
| Investigation-missing CLI exit code | `2` (`ErrInvestigationRequired`) | [`tools/tillr/watch/lifecycle.go`](../../tillr/watch/lifecycle.go), [`tools/tillr-watch/exitcodes.go`](../../tillr-watch/exitcodes.go) |
| Observatory alert routes | `GET /api/v1/alerts`, `GET /api/v1/alerts/{id}` | [`tools/tillr-view/serve.go`](../../tillr-view/serve.go) |

---

## Why it's this way

Owner rulings ([`R-AW1`](#R-AW1)–[`R-AW6`](#R-AW6) and [`OQ-AW1`](#OQ-AW1)–[`OQ-AW3`](#OQ-AW3)) set the policy boundaries. Designer decisions ([`D-AW1`](#D-AW1)–[`D-AW18`](#D-AW18) and [`D-WSNC1`](#D-WSNC1)–[`D-WSNC5`](#D-WSNC5)) choose the schema, CLI, and reconciliation mechanisms within those rulings and may be overturned by the owner.

| ID | Ruling / Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="R-AW1"></a>**R-AW1** | **Owner ruling ([D-TW64](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW64), amended 2026-12-07).** Every alert gets an investigation and one recorded outcome: originally `silence` (parameterized by rule variables), `fix-rule`, or `fix-fault` with no "known about, not filed" disposition; amended on 2026-12-07 to permit `--outcome no-change` without `--item` when `--by`, `--cause`, and `--evidence` are all non-empty (requiring a durable investigation trail on every non-filed closure). | 2026-11-22, amended 2026-12-07, owner | Prevents silent dismissal of alerts and over-broad rule-wide mutes while allowing investigated transient or one-off causes to settle without fabricating queue items. |
| <a id="R-AW2"></a>**R-AW2** | **Owner ruling ([OQ-TW2](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#OQ-TW2)).** Watch rules and alert handling apply no automatic remedies. | 2026-11-21, owner | Keeps watching strictly observational and side-effect-free. |
| <a id="R-AW3"></a>**R-AW3** | **Owner ruling ([judge and lifecycle](tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), [D-TW2](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW2)).** No silent fallbacks; alerts never fail, bench, or cap queue work. | 2026-11-20, 2026-11-21, owner | Keeps alerting decoupled from drain dispatch authority. |
| <a id="R-AW4"></a>**R-AW4** | **Owner ruling.** Acknowledging an alert covers one instance only and never ignores later instances. | 2026-11-23, owner | Prevents `ack` from becoming an unbounded mute. |
| <a id="R-AW5"></a>**R-AW5** | **Owner ruling.** Continuing suppression is parameterized by what is ignored, linked to an open queue item, and lifted automatically once that item is in. | 2026-11-23, owner | Ties every continuing mute to active fix work and ends it automatically when the fix lands. |
| <a id="R-AW6"></a>**R-AW6** | **Owner ruling.** Watch alerts are visible in the Observatory with status, fire time, and linked items; the linked queue items are the record of action, with no other action log. | 2026-11-22, owner | Avoids a parallel unguided action tracker alongside the queue. |
| <a id="OQ-AW1"></a>[`OQ-AW1`](#OQ-AW1) | **Owner ruling.** Every silence carries `--until` or `--until-change` in addition to its open item; whichever comes first lifts it. | 2026-11-23, owner | Prevents standing silences behind long-lived or stalled items. |
| <a id="OQ-AW2"></a>[`OQ-AW2`](#OQ-AW2) | **Owner ruling.** An episode that resolves on its own stays unsettled until investigated and given an outcome. | 2026-11-23, owner | Transient faults that self-clear still require root-cause investigation. |
| <a id="OQ-AW3"></a>[`OQ-AW3`](#OQ-AW3) | **Owner ruling.** Global rules with no variables use the same item-linked, bounded silence path (`vars_json = "{}"`). | 2026-11-23, owner | An unsilenceable rule trains operators to ignore alerts. |
| <a id="D-AW1"></a>**D-AW1** | **Designer's decision.** Separate `settlement_state` from `state`, add `tillr watch investigate`, refuse settlement without investigation, and keep auto-resolved episodes unsettled. | 2026-11-23, designer | Enforces [`R-AW1`](#R-AW1) and [`OQ-AW2`](#OQ-AW2) in the episode state machine. |
| <a id="D-AW2"></a>**D-AW2** | **Designer's decision.** Retire prose-only `resolve` and unbounded `track`; enforce the closed outcome set via actor-neutral `silence` and `settle` (amended by [`D-AW14`](#D-AW14) for `external-fix` and [`D-WSNC1`](#D-WSNC1) for `no-change`). | 2026-11-23, amended 2026-11-27, 2026-12-08, designer | Eliminates prose-only dismissal and unbounded mutes while requiring structured investigation on every outcome. |
| <a id="D-AW3"></a>**D-AW3** | **Designer's decision.** Derive named variables from `group_by`, support optional `[rule.variables]`, and persist `variables_json` with lint validation. | 2026-11-23, designer | Parameterizes existing rules without requiring edits to every rule file. |
| <a id="D-AW4"></a>**D-AW4** | **Designer's decision.** Persist silences in `watch_silences` keyed by `(rule_id, vars_json)` with investigation, open item, and bound; preserve across quiet gaps and lift on item completion or bound expiry. | 2026-11-23, designer | Episode-row silences disappear when an episode resolves in a quiet window. |
| <a id="D-AW5"></a>**D-AW5** | **Designer's decision.** Share `tracking_item_id` across item-linked `settle`, silences, and triage (`NULL` on `external-fix` and `no-change`), and bound `settle` to one instance (amended by [`D-AW17`](#D-AW17) for fingerprinted rules and [`D-WSNC2`](#D-WSNC2)/[`D-WSNC3`](#D-WSNC3) for `no-change`). | 2026-11-23, amended 2026-11-27, 2026-11-30, 2026-12-08, designer | Keeps one source of truth for item ownership while preventing `settle` from acting as a mute. |
| <a id="D-AW6"></a>**D-AW6** | **Designer's decision.** Surface unsettled alerts in `tillr watch status`, `tillr watch wait` reminders (`15m` default), the `unsettled-watch-alerts` drain alarm, and the Observatory. | 2026-11-23, designer | Advancing `seen_seq` confirms delivery without silently dropping unsettled alerts. |
| <a id="D-AW7"></a>**D-AW7** | **Designer's decision.** Enforce the concurrency, reopen, auto-lift, rule-change, refusal, and migration behaviors of [§5](#5-edge-cases-concurrency-and-failure-modes). | 2026-11-23, amended 2026-11-27, 2026-11-30, 2026-12-08, designer | Keeps concurrent settlements, lifts, and upgrades deterministic. |
| <a id="D-AW8"></a>**D-AW8** | **Designer's decision.** Staged the original rollout in eight standalone slices ahead of the alert triage seat. | 2026-11-23, designer | Historical build sequencing; all eight slices are landed. |
| <a id="D-AW9"></a>**D-AW9** | **Designer's decision.** Reject `resolve --reason`, `--outcome expected`, unbounded `track`, scalar-only links, episode-column silences, match-rewriting silences, separate triage item columns, and a separate free-text action table (amended by [`D-AW14`](#D-AW14) for structured `external-fix` columns and [`D-WSNC2`](#D-WSNC2) for `no-change`). | 2026-11-23, amended 2026-11-27, 2026-12-08, designer | Preserves single-instance `ack`/`settle`, bounded silences, and structured investigation accountability. |
| <a id="D-AW10"></a>**D-AW10** | **Designer's decision.** Inject local queue-item verification through an optional seam on `TillrStoreSource` rather than importing `tillr-item` or `tillr-drain` in `tools/tillr/watch`. | 2026-11-22, amended 2026-11-27, designer | Preserves domain neutrality for standalone `--state` watch users. |
| <a id="D-AW11"></a>**D-AW11** | **Designer's decision.** Implement single-instance `ack` via `acked_seq`, `acked_fingerprint`, and `acked_lag_pair`, refusing `--item` and preserving `condition-cleared` and `reopen-when`. | 2026-11-24, designer | Realizes [`R-AW4`](#R-AW4) across event and `lag_behind` rules. |
| <a id="D-AW12"></a>**D-AW12** | **Designer's decision.** Persist bidirectional alert-to-item links in `alert_item_links` (written by item-linked `settle`, `silence`, and `tillr item request --alert`; none on `external-fix` or `no-change`), with backfill and read-only projection. | 2026-11-23, amended 2026-11-27, 2026-12-08, designer | Scalar `tracking_item_id` loses history across recurrences and cannot index item-to-alert queries. |
| <a id="D-AW13"></a>**D-AW13** | **Designer's decision.** Expose read-only Observatory alert faces (`tillr-view alerts`, `/api/v1/alerts`, `/api/v1/alerts/{id}`, `linked_alerts`, `#/alerts`, `#/alert/<id>`, Home panel, and item page section). | 2026-11-23, designer | Realizes [`R-AW6`](#R-AW6) while keeping `tillr-view` strictly read-only. |
| <a id="D-AW14"></a>**D-AW14** | **Designer's decision (from a 2026-11-27 consumer-repository request).** Add `--outcome external-fix` (`--repo`+`--commit` or `--ref`, plus `--reason`) to `tillr watch settle` with `settled_repo`/`settled_commit`/`settled_ref`/`settled_reason` on `alert_episodes`, clearing escalation state on settle without fabricating local items. | 2026-11-27, amended 2026-11-30, designer | Consumer repositories need to settle alerts fixed in upstream repositories without inventing fake local queue items. |
| <a id="D-AW15"></a>**D-AW15** | **Designer's decision.** Distinguish non-closed terminal item states (`landed`) from `closed` on silence lift and item-settled episodes: keep pre-landing observations settled at `landed_seq` and reopen only on post-landing matches, while `item-closed` reopens immediately. | 2026-11-30, designer | Prevents false re-alerts from pre-landing events still inside a rolling window after the fix lands. |
| <a id="D-AW16"></a>**D-AW16** | **Designer's decision.** Track `eval_definition_hash` on `watch_rule_baselines` so rule edits resolve non-matching episodes as `rule-changed` (preserving `settlement_state`) and refresh narrower still-firing episodes without false reopens. | 2026-11-30, designer | Distinguishes rule-edit resolution from condition clearing and prevents false `"new-instance"` wakes when a rule narrows. |
| <a id="D-AW17"></a>**D-AW17** | **Designer's decision (from a 2026-11-28 operator request).** On settled episodes whose rule declares `when.fingerprint`, treat matching observations with the same concrete scalar `settled_fingerprint` as the same settled instance, reopening only on fingerprint change or all-absent fields past `settled_seq` ([`settled-fingerprint-reopen.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/settled-fingerprint-reopen.md)). | 2026-11-30, designer | Avoids reopening a settled fingerprinted condition on every repeated observation of the same attempt or scan. |
| <a id="D-AW18"></a>**D-AW18** | **Designer's decision (from a 2026-11-28 consumer-repository request).** Keep refusing `closed` items on `fix-rule` and `fix-fault` and direct actors to file a new item or settle with `--outcome external-fix --ref <item-id> --reason <text>` when closing the item ended the condition. | 2026-12-01, designer | A closed item did not land a fix and must not be linked as fix work in `alert_item_links`. |
| <a id="D-WSNC1"></a>**D-WSNC1** | **Designer's decision (from filed request; owner may overturn).** Define `OutcomeNoChange = "no-change"` in `tools/tillr/watch/lifecycle.go` and accept it in `CanSettleEpisode` (`tools/tillr/watch/episode_machine.go`), amending [`D-AW2`](#D-AW2) under the 2026-12-07 amendment to [`R-AW1`](#R-AW1). Rejected overloading `--outcome external-fix --ref none` or reviving prose-only `resolve --reason`. | 2026-12-08, designer | Gives investigated benign or one-off alerts a first-class single-instance settlement outcome without fabricating queue items or misrepresenting non-fixes as external fixes. |
| <a id="D-WSNC2"></a>**D-WSNC2** | **Designer's decision (from filed request; owner may overturn).** Require non-empty `--by`, `--cause` (not `"unknown"`), and `--evidence` via `validateInvestigationFields` on every `no-change` call even after prior investigation, and reject `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, and `--reason` (including explicitly empty flags at the CLI layer in `runEpisode`). Rejected omitting `--cause`/`--evidence` on already-investigated episodes or accepting `--reason` instead. | 2026-12-08, designer | Enforces a concrete cause and evidence trail on every non-item closure and prevents ambiguous flag combinations. |
| <a id="D-WSNC3"></a>**D-WSNC3** | **Designer's decision (from filed request; owner may overturn).** Skip queue-item lookup and `alert_item_links` writes for `OutcomeNoChange`; reuse existing settlement/investigation columns to persist `outcome = "no-change"`, `tracking_item_id = NULL`, and `item_link_kind = NULL` on `alert_episodes` in both SQLite and in-memory paths with zero schema migration. Rejected adding `no_change_*` columns or inserting synthetic `"none"` link rows. | 2026-12-08, designer | Reuses existing `investigation_cause` and `investigation_evidence` columns and keeps `alert_item_links` strictly for real queue items ([`D-AW12`](#D-AW12)). |
| <a id="D-WSNC4"></a>**D-WSNC4** | **Designer's decision (owner may overturn).** Make `checkSettleConflict` idempotent for `no-change` (with no duplicate events in SQLite or `memoryState.settle`) only when `settled_by`, `outcome`, `investigation_cause`, and `investigation_evidence` all match. Rejected matching only `settled_by` + `outcome` or refusing every repeat call. | 2026-12-08, designer | Preserves idempotent retry parity with `fix-rule`, `fix-fault`, and `external-fix` while refusing conflicting explanations. |
| <a id="D-WSNC5"></a>**D-WSNC5** | **Designer's decision (from filed request; owner may overturn).** Format `no-change` CLI output as `alert <id> settled (no-change)`, document `no-change` in `help` and `--outcome` flag text, and project/render `outcome=no-change settled_by=...` in `tillr watch status`. Rejected leaving a dangling `-> ` arrow or omitting `outcome=no-change` from status output. | 2026-12-08, designer | Keeps CLI output well-formed and makes non-item settlements legible in `status` alongside `external-fix`. |
