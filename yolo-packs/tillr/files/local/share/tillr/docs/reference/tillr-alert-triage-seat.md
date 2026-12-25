---
title: "Alert triage seat - in-tillr investigation, boundaries, and escalation"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 95833c6ab0cc8e6738f2fcd354dd81fa14f3df70
covers:
  - tools/tillr-drain/drain/alert_triage.go
  - tools/tillr/watch/triage.go
  - tools/tillr/watch/receiver.go
  - tools/tillr/watch/delivery.go
  - tools/tillr/watch/status.go
  - tools/tillr/watch/lint_rules.go
  - tools/tillr/watch/lint_workflow.go
  - tools/tillr-watch/triage.go
  - tools/tillr-watch/wait.go
  - tools/tillr-watch/status.go
  - tools/tillr-watch/rules/
  - tools/tillr-run/run/triage_guard.go
  - tools/tillr-run/run/triage_guard_linux.go
  - tools/tillr-run/backends/brief-template-triage.md
  - tools/tillr-item/item/seat.go
  - tools/tillr-item/item/request.go
  - tools/tillr-drain/internal/policy/seat_escalation.go
  - tools/tillr-view/alerts.go
  - config/tillr/backend-policy.json
tags: [watch, alerting, triage, tillr, drain, reference]
summary: "How standing tillr-watch episodes route to the read-only triage seat on the scout tier, how tillr-drain claims and dispatches episodes outside build lanes, how tillr-run enforces the no-remedy command and mount boundary, how outcomes settle or escalate to the operating session or owner, and how receiver-lease fallback delivers alerts when no triage receiver is active."
vantage:
  status-chip: true
---

# Alert triage seat - in-tillr investigation, boundaries, and escalation

> **Delivered copy.** This is `docs/reference/tillr-alert-triage-seat.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-alert-triage-seat.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-03 against `95833c6ab0cc8e6738f2fcd354dd81fa14f3df70`.

Standing `tillr-watch` episodes with `receiver = "triage"` route to a dedicated, read-only `triage` seat (`SeatTriage`) mapped to the `scout` tier and dispatched by `tillr-drain` outside ordinary and express build lanes. Each triage run investigates one unsettled episode instance, reads event evidence and logs, and records one of three structured outcomes (`filed`, `linked`, or `escalated`) through `tillr watch record-triage`. Clear single-instance causes settle inside `tillr` against a deduplicated `fix-fault` or `fix-rule` item without waking the operating session; uncertainty, repeat floods, live blockages, failed triage runs, and owner-reserved decisions escalate upward. Loop-liveness rules route directly to `operator-session`, and whenever no live `triage` receiver lease is held, `tillr-watch` falls back to delivering `triage`-routed alerts directly to waiting watchers.

| Component | Lives in |
| :--- | :--- |
| Triage dispatch, concurrency pool, receiver lease sync, stale claim recovery, and failure/repeat-flood escalation | [`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go) (`dispatchAlertTriage`, `syncTriageReceiver`, `recoverStaleTriageClaims`, `stageTriageBrief`, `finishAlertTriage`) |
| Atomic episode claim, structured triage outcome recording, and failure escalation | [`tools/tillr/watch/triage.go`](../../tillr/watch/triage.go) (`ClaimTriage`, `RecordTriage`, `RecordTriageFailure`, `ReadEligibleTriageEpisodes`, `ReadActiveTriageClaims`) |
| Kernel-released receiver lease, fallback rule matching, and `NextTaker` attribution | [`tools/tillr/watch/receiver.go`](../../tillr/watch/receiver.go) (`AcquireReceiverLease`, `IsReceiverLeaseHeld`, `TriageReceiverAccepting`, `rulesForOwnerWithFallback`, `markNextTaker`) |
| Per-owner delivery and escalation routing | [`tools/tillr/watch/delivery.go`](../../tillr/watch/delivery.go) (`receiverMatchesOwner`, `Pending`, `UnsettledReminders`), [`tools/tillr-watch/wait.go`](../../tillr-watch/wait.go) (`printTriageHeader`) |
| Liveness-receiver and triage policy lint checks | [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) (`CodeWatchLintLivenessReceiver`), [`tools/tillr/watch/lint_workflow.go`](../../tillr/watch/lint_workflow.go), [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tillr-drain/internal/policy/seat_escalation.go) |
| CLI triage verbs and status rendering | [`tools/tillr-watch/triage.go`](../../tillr-watch/triage.go) (`claim-triage`, `record-triage`), [`tools/tillr-watch/status.go`](../../tillr-watch/status.go) (`next_taker`, triage roll-up) |
| Seat declaration, triage provenance, and `dedup_key` idempotence | [`tools/tillr-item/item/seat.go`](../../tillr-item/item/seat.go) (`SeatTriage`), [`tools/tillr-item/item/request.go`](../../tillr-item/item/request.go) (`FileRequest`, `findOpenByDedupKey`), [`tools/tillr-item/item/show.go`](../../tillr-item/item/show.go) and [`tools/tillr-drain/drain/why.go`](../../tillr-drain/drain/why.go) (`linked_alerts`) |
| Mechanical read-only command shim and Linux mount confinement | [`tools/tillr-run/run/triage_guard.go`](../../tillr-run/run/triage_guard.go) (`InstallTriageGuard`), [`tools/tillr-run/run/triage_guard_linux.go`](../../tillr-run/run/triage_guard_linux.go), [`tools/tillr-run/backends/brief-template-triage.md`](../../tillr-run/backends/brief-template-triage.md) |
| Shipped watch rules and example backend policy | [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/), [`config/tillr/backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json) |
| Observatory alert panels and item links | [`tools/tillr-view/alerts.go`](../../tillr-view/alerts.go), [`tools/tillr-view/web/src/components/AlertsPage.tsx`](../../tillr-view/web/src/components/AlertsPage.tsx) |

**Reads with:** [landing principles](../design/landing-principles.md) (one runtime source of truth, trunk-activity-independent cost, acting on evidence, and naming failures honestly), [authority, not approval](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) (what stays reserved for the owner), [the alert investigation and outcome workflow](tillr-watch-alert-workflow.md) (shared investigation records, closed outcomes, and item-linked silences), [the tillr-watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md) (episode state machine and `TimelineBundle`), and [the general agent watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md) (domain-neutral engine and per-owner delivery cursors).

**Terms.** **Item**, **criterion**, **candidate**, **lane**, **seat**, and **verdict** follow [the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#5-the-words). **Episode**, **subject key**, **condition fingerprint**, and **`TimelineBundle`** follow [the tillr-watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#61-one-record-per-condition-never-per-pass-the-alert-episode-state-machine-d-tw5). **The operating session** is the foreground agent session that watches the drain and acts for the owner. **Alert triage** is the remedy-free investigation of one newly opened, reopened, or unsettled auto-resolved alert instance inside `tillr`. **Triage settlement** records that `tillr` accounted for the observed instance by filing or linking an item without waking the operating session. **Upward escalation** hands an episode that triage cannot or should not settle alone to `operator-session` or `owner` with the triage finding attached.

---

## 1. Architecture and engine boundary

Alert triage sits strictly above the domain-neutral watch engine in [`tools/tillr/watch`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/watch/) (`D-GW9`, [`D-AT1`](#D-AT1)). `tools/tillr/watch` and `tools/tillr-watch` carry zero imports from `tillr-drain`, `tillr-item`, `tillr-run`, or policy packages (enforced by `TestBoundaries` in [`tools/tillr-watch/boundaries_test.go`](../../tillr-watch/boundaries_test.go)).

```mermaid
flowchart TB
    subgraph Engine["Watch engine (tools/tillr/watch)"]
        Src["TillrStoreSource"] --> Eval["Rule & episode evaluator"]
        Eval --> Ep["alert_episodes + per-owner delivery cursors"]
    end

    subgraph Drain["tillr-drain alert triage consumer"]
        Ep -->|"receiver = triage (lease held)"| Claim["ClaimTriage\n(active_triage_run_id)"]
        Claim --> Seat["Read-only SeatTriage\n(triage_guard + scout tier)"]
        Seat -->|"dedup_key request"| Item["tillr-item"]
        Seat -->|"record-triage"| Settle{"Settled inside tillr?"}
    end

    Settle -->|"filed or linked"| Quiet["Instance settled; visible in status,\nitem show, drain why, Observatory"]
    Settle -->|"escalated / failed / repeat flood"| OpSession["operator-session"]
    Settle -->|"owner-reserved question"| Owner["owner"]
    Ep -->|"receiver = operator-session\n(loop liveness) or no triage lease"| OpSession
```

---

## 2. Rule receivers and liveness routing

Shipped watch rules in [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/) hold 62 rules across 56 TOML files (counted via `rg -c '^id *=' tools/tillr-watch/rules/`), each declaring a binary `delivery.remediation` (`auto-item` or `escalate`) whose effective receiver is resolved via `Delivery.EffectiveReceiver()`:

- **`receiver = "triage"` (`remediation = "auto-item"`, 26 rules):** Anomalies and faults whose root cause can be investigated inside `tillr` (for example `fast-gate-run-slow`, `fast-gate-median-slow`, `gate-fail-then-pass`, `land-squash-conflict`, `land-repeated-squash-conflicts`, `drain-item-fault`, `drain-heavy-fault`, `drain-ended-work-saved`, `drain-ended-work-large`, `drain-obstacle-hold`, `drain-operator-hold`, `operator-hand-action-fault`, and `operator-hand-action-item`).
- **`receiver = "operator-session"` (`remediation = "escalate"`, 36 rules):** Rules delivered out-of-band directly to the operating session, including loop-liveness rules (`drain-loop-no-pass` and `drain-loop-fault`) that fire when `tillr-drain` is stopped or faulted, so an in-drain seat cannot run to triage them ([`OQ-AT3`](#OQ-AT3), [`D-AT5`](#D-AT5)), as well as backend-closure, store-availability, and trunk-proof stall rules.

`tillr watch lint` enforces `CodeWatchLintLivenessReceiver` (`"watch-lint-liveness-receiver"` in [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go)): any rule watching the absence of `drain.loop-pass`, or `drain.loop-ended`, with `receiver = "triage"` is rejected. No timer promotes an untriaged episode to `operator-session` ([`OQ-AT3`](#OQ-AT3)).

---

## 3. Seat declaration, isolation, and dispatch

### 3.1 Seat declaration and policy validation

- [`tools/tillr-item/item/seat.go`](../../tillr-item/item/seat.go) defines `SeatTriage = "triage"`.
- [`config/tillr/backend-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/backend-policy.json) maps `"triage"` in `seats` to `"pi-scout"`, includes `"triage"` in `read_only_seats`, defines `seat_purposes["triage"]`, and sets `"escalate": { "triage": [] }`.
- Both [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tillr-drain/internal/policy/seat_escalation.go) and [`tools/tillr/watch/lint_workflow.go`](../../tillr/watch/lint_workflow.go) refuse any policy that sets a non-empty `escalate["triage"]` or declares `"triage"` in `seats` without listing it in `read_only_seats`. Triage never retries on a higher model tier ([`R-AT5`](#R-AT5), [`D-AT11`](#D-AT11)).

### 3.2 Concurrency pool, staging, and brief template

- **Dedicated slots outside build lanes:** `Loop.allocateTriageSlot` in [`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go) allocates slots `triage-1` through `triage-<N>`, capped by `Loop.maxConcurrentTriage()` (`defaultMaxConcurrentTriage = 2`, overridden by `cfg.MaxConcurrentTriage`). Triage runs do not consume ordinary or express build lane slots and create no Git worktree (`req.WorkingDir = "work"`).
- **Brief template:** `Loop.stageTriageBrief` renders [`tools/tillr-run/backends/brief-template-triage.md`](../../tillr-run/backends/brief-template-triage.md) (carrying all ten `preflight.sh` headings: `Header`, `Task`, `Scope and boundaries`, `Seats`, `Settled decisions`, `Facts carried`, `Method`, `Verification commands`, `Report shape`, and `Stop conditions`) into `<lane_root>/<slot>/brief.md` with episode metadata, `TimelineBundle`, and correlation context (`watch.ReadTriageCorrelationContext`), and archives a copy under `RunDir(root, runID)`.

### 3.3 Transition-driven claim and dispatch

- **Eligible episodes:** `watch.ReadEligibleTriageEpisodes` ([`tools/tillr/watch/triage.go`](../../tillr/watch/triage.go)) selects episodes matching active `triage` rule IDs where `triage_state = 'untriaged'`, `active_triage_run_id` is empty/null, and the episode is either `open` or `resolved` with `settlement_state = 'uninvestigated'`.
- **Atomic claim:** `Evaluator.ClaimTriage` claims an episode inside a single write transaction, setting `active_triage_run_id` and `triage_state = 'triaging'` only while the episode remains unclaimed and eligible (returning `ErrTriageAlreadyClaimed` or `ErrTriageNotEligible` otherwise), and appends `watch.alert.triage-started`.
- **Dispatch points:** `Loop.Run` calls `syncTriageReceiver` and `recoverStaleTriageClaims` on startup ([`tools/tillr-drain/drain/loop.go`](../../tillr-drain/drain/loop.go)); `dispatchAlertTriage` runs during scheduling passes ([`tools/tillr-drain/drain/pass.go`](../../tillr-drain/drain/pass.go)), trigger notifications ([`tools/tillr-drain/drain/trigger.go`](../../tillr-drain/drain/trigger.go)), and worktree collection ([`tools/tillr-drain/drain/worktree_collect.go`](../../tillr-drain/drain/worktree_collect.go)). `ExitWhenDrained` in [`tools/tillr-drain/drain/idle.go`](../../tillr-drain/drain/idle.go) waits while `activeTriageCount() > 0` or `hasTriageSeat() && hasEligibleTriageEpisodes(ctx)`.
- **Closed-backend fast escalation:** Before claiming a slot, `dispatchAlertTriage` checks `readQuotaShutBackends` (which includes `readInfrastructureClosedFrom` in [`tools/tillr-drain/drain/quota_probe.go`](../../tillr-drain/drain/quota_probe.go)). When the `triage` backend is closed, `dispatchAlertTriage` escalates the episode immediately via `Evaluator.RecordTriageFailure` (`triage_outcome = "triage-failed"`) without consuming a slot or retrying.

---

## 4. Mechanical boundary and structured outcomes

### 4.1 Hard command and mount boundary (`triage_guard`)

When `Request.Seat == "triage"`, `tillr-run` enforces the no-remedy rule ([`R-AT2`](#R-AT2), [`D-AT6`](#D-AT6)) mechanically with no bypass variable:

1. **Allowlist `PATH` and `BASH_ENV` shim (`InstallTriageGuard` in [`tools/tillr-run/run/triage_guard.go`](../../tillr-run/run/triage_guard.go)):**
   - Prepends `<durable_dir>/triage-bin` to `PATH`, clears Git repository override environment keys, and installs `<durable_dir>/triage-bash-env.sh` overriding the `bash` `kill` builtin (returning exit `2`).
   - Wraps `tillr` and every `tillr-*` binary (`triageAlwaysWrappedTillr` plus any discovered on `PATH`), `git`, forbidden host/process/DB tools (`just`, `sqlite3`, `kill`, `pkill`, `killall`, `systemctl`, `service`), and file-mutating utilities (`rm`, `mv`, `cp`, `chmod`, `chown`, `ln`, `touch`, `truncate`, `tee`) targeting paths outside `<durable_dir>` or `TMPDIR`.
   - Permits only read-only inspection faces, `tillr item request` carrying `--filed-by tillr-triage`, `--alert`, and `--dedup-key`, `tillr item dep --add` (never `--remove`), and `tillr watch record-triage`. Every forbidden invocation prints a refusal naming the `triage` boundary to stderr and exits `2` (`record.ExitUsage`).
2. **Read-only mount namespace (`PrepareReadOnlyMountCmd` in [`tools/tillr-run/run/triage_guard_linux.go`](../../tillr-run/run/triage_guard_linux.go)):** On Linux when `CLONE_NEWNS` is permitted, `tillr-run` runs the triage command in a private mount namespace with the repository checkout bind-mounted read-only (`MS_RDONLY`) and only the run's scratch and mediated directories writable. When `CLONE_NEWNS` is unavailable, `InstallTriageGuard` enforces the command boundary over a read-only view.

### 4.2 Triage item filing and deduplication

`item.FileRequest` in [`tools/tillr-item/item/request.go`](../../tillr-item/item/request.go) validates `--dedup-key <rule_id>:<cause_key>` and checks `findOpenByDedupKey` inside the write transaction. When an open item already carries that `dedup_key`, `FileRequest` links the new alert ID to the existing item and returns it instead of creating a duplicate. `tillr item show` ([`tools/tillr-item/item/show.go`](../../tillr-item/item/show.go)) and `tillr drain why` ([`tools/tillr-drain/drain/why.go`](../../tillr-drain/drain/why.go)) expose `linked_alerts` via `watchlinks.LinkedAlertsForItem`.

### 4.3 Structured outcomes (`tillr watch record-triage`)

`Evaluator.RecordTriage` (`validateRecordTriageOptions` in [`tools/tillr/watch/triage.go`](../../tillr/watch/triage.go)) accepts exactly three outcomes and refuses `"expected"` with `ErrInvalidTriageOutcome` ([`OQ-AT2`](#OQ-AT2), [`D-AT7`](#D-AT7)):

| Outcome | Required fields | Episode effect | Wakes `operator-session`? |
| :--- | :--- | :--- | :--- |
| **`filed`** | `--run`, `--item`, `--outcome-kind` (`fix-fault` or `fix-rule`), `--finding` | Sets `triage_state = 'settled'`, links `tracking_item_id`, releases `active_triage_run_id`, appends `watch.alert.triaged`. | No |
| **`linked`** | `--run`, `--item`, `--outcome-kind` (`fix-fault` or `fix-rule`), `--finding` | Same as `filed`. | No, unless repeat flood triggers escalation |
| **`escalated`** | `--run`, `--escalate-to` (`operator-session` or `owner`), `--finding`, plus `--action-needed` (for `operator-session`) or `--question` and at least one `--option` (for `owner` without an existing item); optional `--item` + `--outcome-kind` together | Sets `triage_state = 'escalated'` and `escalated_to`, settles if an item is attached, releases `active_triage_run_id`, appends `watch.alert.escalated`. | Yes |

---

## 5. Escalation, failure handling, and receiver-lease fallback

### 5.1 Upward escalation and failure backstops

- **Escalated delivery wire:** `receiverMatchesOwner` and `ownerAcceptsEscalations` ([`tools/tillr/watch/delivery.go`](../../tillr/watch/delivery.go)) deliver `watch.alert.escalated` notices to non-triage watchers (`operator-session` and default `foreground`). `printTriageHeader` ([`tools/tillr-watch/wait.go`](../../tillr-watch/wait.go)) renders the `triage:` summary ahead of raw event lines so 8 KiB truncation preserves the triage conclusion.
- **Brief-staging failure:** If `stageTriageBrief` fails after `ClaimTriage`, `dispatchAlertTriage` files one deduplicated `fix-fault` request (`dedup_key = "triage-stage-failed:<rule_id>"`) and calls `RecordTriageFailure` so the claim is cleared and escalated immediately.
- **Run failure or missing outcome:** In `finishAlertTriage` ([`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go)), any run error, timeout, non-zero exit, or exit `0` without a recorded `settled`/`escalated` outcome calls `RecordTriageFailure` (`triage_outcome = "triage-failed"`, `escalated_to = "operator-session"`). Run errors, timeouts, and non-zero exits also file a deduplicated `fix-fault` item (`dedup_key = "triage-run-failed:<rule_id>"`) whose words and recorded finding carry the run's end cause, signal, and stderr tail.
- **Stale claim recovery:** `recoverStaleTriageClaims` checks every non-empty `active_triage_run_id` at loop startup and during worktree collection; if the run is missing from `runs`, terminal, or lacks a live lane lease, it files a deduplicated `fix-fault` item (`dedup_key = "triage-stale-claim:<rule_id>"`) and escalates via `RecordTriageFailure`.
- **Repeat-flood backstop:** If a triage run records `linked` on an episode whose open tracking item has `reopen_count_for_item >= 3` with no active silence (`watch.HasActiveSilenceForItem`), `finishAlertTriage` escalates the episode to `operator-session` with the exact `tillr watch silence` command ([`D-AT11`](#D-AT11)).

### 5.2 Receiver-lease availability and watcher fallback

To avoid stranding `triage`-routed alerts when no drain loop can take them, [`tools/tillr/watch/receiver.go`](../../tillr/watch/receiver.go) implements a kernel-released BSD whole-file lock (`syscall.Flock`):

- **Lease acquisition and release:** `AcquireReceiverLease(storePath, "triage")` takes a shared non-blocking lock (`LOCK_SH|LOCK_NB`) on `<store>.watch-receivers/<sha256("triage")>.lock`. `Loop.syncTriageReceiver` ([`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go)) holds the lease whenever `hasRunnableTriageSeat()` is true (the active policy maps `seats["triage"]` to a declared backend) and releases it via `releaseTriageReceiver()` when the policy drops the seat or `Loop.Run` exits. Because `flock` binds to the kernel open file description, an abrupt crash or `SIGKILL` releases the lease immediately without any SQLite write.
- **Availability probe:** `IsReceiverLeaseHeld` serializes probes on a sibling `.probe` lock file and tests `LOCK_EX|LOCK_NB`; `TriageReceiverAccepting(storePath)` returns whether a live `"triage"` lease is held. Store-free callers (`Evaluator.Source != nil`, `Store == nil`) set availability via `(*Evaluator).SetReceiverAccepting`.
- **Fallback delivery:** When `triageAccepting()` is `false`, `rulesForOwnerWithFallback` includes `receiver = "triage"` rules for non-triage owners (`operator-session` and default `foreground`), so waiting watchers receive unhandled `triage` alerts directly. The `wait` loop in [`tools/tillr-watch/wait.go`](../../tillr-watch/wait.go) tracks `TriageReceiverAccepting(e.Store.Path())` across passes so a lease drop without a store write triggers an immediate re-evaluation pass.
- **`NextTaker` attribution:** `Status.markNextTaker` ([`tools/tillr/watch/receiver.go`](../../tillr/watch/receiver.go)) populates `AlertStatus.NextTaker` (`json:"next_taker,omitempty"`, rendered as `next_taker=<taker>` by [`tools/tillr-watch/status.go`](../../tillr-watch/status.go)) for every unsettled episode: `escalated_to` when escalated, `"triage"` when actively triaging or untriaged/uninvestigated with an active triage lease, `"operator-session"` when a `triage` episode has no live triage lease or is already acknowledged/investigated, and the rule's receiver (`"foreground"` when empty) otherwise.

---

## 6. Visibility surfaces

- **`tillr watch status`:** Reports a one-line `triage untriaged=... triaging=... settled=... escalated=...` roll-up, per-alert `triage` metadata (`state`, `outcome`, `outcome_kind`, `run_id`, `item_id`, `finding`), `next_taker` on unsettled episodes, and `--recent <window>` for recently settled episodes ([`tools/tillr/watch/status.go`](../../tillr/watch/status.go), [`tools/tillr-watch/status.go`](../../tillr-watch/status.go)).
- **Events:** `watch.alert.triage-started`, `watch.alert.triaged`, and `watch.alert.escalated` record every claim, settlement, failure, and escalation.
- **Item views:** `tillr item show` and `tillr drain why` display `linked_alerts`.
- **Observatory:** [`tools/tillr-view/alerts.go`](../../tillr-view/alerts.go) and [`tools/tillr-view/web/src/components/AlertsPage.tsx`](../../tillr-view/web/src/components/AlertsPage.tsx) surface unsettled and escalated alerts, triage settlements, active silences, transition histories, and linked-item references.

---

## 7. Current values

Verified at `95833c6ab0cc8e6738f2fcd354dd81fa14f3df70`.

| Parameter or path | Value | Defined in | Purpose |
| :--- | :--- | :--- | :--- |
| `SeatTriage` | `"triage"` | [`tools/tillr-item/item/seat.go`](../../tillr-item/item/seat.go) | Read-only alert triage seat identifier |
| `defaultMaxConcurrentTriage` | `2` | [`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go) | Default concurrent triage run cap outside build lanes |
| Receiver lease path | `<store>.watch-receivers/<sha256(receiver)>.lock` | [`tools/tillr/watch/receiver.go`](../../tillr/watch/receiver.go) (`receiverLeasePath`) | Kernel-released `syscall.Flock` lease for live receiver availability |
| Repeat-flood escalation threshold | `reopen_count_for_item >= 3` (open item, no active silence) | [`tools/tillr-drain/drain/alert_triage.go`](../../tillr-drain/drain/alert_triage.go) (`finishAlertTriage`) | Escalates repeat linked alerts with a `tillr watch silence` command |
| `CodeWatchLintLivenessReceiver` | `"watch-lint-liveness-receiver"` | [`tools/tillr/watch/lint.go`](../../tillr/watch/lint.go) | Lint check forbidding loop-liveness rules from routing to `triage` |
| Triage guard exit code | `2` (`record.ExitUsage`) | [`tools/tillr-run/run/triage_guard.go`](../../tillr-run/run/triage_guard.go) | Exit status for any command or path refused by the triage boundary |
| Shipped watch rules | `62` rules in `56` files (`26` `triage` / `auto-item`, `36` `operator-session` / `escalate`) | [`tools/tillr-watch/rules/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/) | Verified via `rg -c '^id *=' tools/tillr-watch/rules/` and `rg -o --no-filename 'receiver *= *"[^"]+"' tools/tillr-watch/rules/` |

---

## Why it's this way

Owner rulings (`R-AT1`–`R-AT7`, [`OQ-AT1`](#OQ-AT1)–[`OQ-AT3`](#OQ-AT3)) and designer decisions (`D-AT1`–`D-AT15`, which the owner may overturn) carried from the graduated design document:

| ID | Ruling / Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="R-AT1"></a>**R-AT1** | **Owner ruling.** A problem the operating session could settle without the owner escalates to a similarly responsible agent, process, or ticket inside `tillr`, not to the operating session. | 2026-11-21 | Keeps mechanical alert investigation out of foreground operating-session context. |
| <a id="R-AT2"></a>**R-AT2** | **Owner ruling ([`OQ-TW2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#OQ-TW2)).** Watch rules and watch triage apply no remedies: watching finds issues so they are fixed, it does not cover them. | 2026-11-21 | Enforced mechanically by `triage_guard` ([§4.1](#41-hard-command-and-mount-boundary-triage_guard)). |
| <a id="R-AT3"></a>**R-AT3** | **Owner ruling ([`OQ-TW4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#OQ-TW4)).** Routing alerts to a seat inside `tillr` is designed from the record of foreground triage. | 2026-11-21 | Grounded the rule receiver split in observed foreground alert handling ([§2](#2-rule-receivers-and-liveness-routing)). |
| <a id="R-AT4"></a>**R-AT4** | **Owner ruling ([`D-TW48`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW48)).** Leftover work holding a lane out of rotation is an alert for manual preservation and cleanup plus a filed root cause, never an automatic sweeper. | 2026-11-21 | Triage files or links the root cause and escalates manual cleanup rather than sweeping lanes. |
| <a id="R-AT5"></a>**R-AT5** | **Owner ruling.** No silent fallbacks ([`tillr-judge-and-lifecycle.md`](tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)), and alerts never cap, bench, or fail work ([`D-TW2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW2), [momentum principle](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/momentum-principle.md)). | 2026-11-20, 2026-11-21 | `escalate["triage"]` must be empty; failed or closed-backend triage escalates immediately. |
| <a id="R-AT6"></a>**R-AT6** | **Owner ruling ([`R-AW1`](tillr-watch-alert-workflow.md#R-AW1)).** Every alert gets an investigation and settles through a parameterized silence, `fix-rule`, or `fix-fault`; there is no "known about, not filed" disposition (operator settlement was later amended on 2026-12-07 in [`R-AW1`](tillr-watch-alert-workflow.md#R-AW1) to add `--outcome no-change`, while `record-triage` remains restricted to `filed`, `linked`, and `escalated`). | 2026-11-22 | Every triage outcome requires a finding and either an item link or an upward escalation. |
| <a id="R-AT7"></a>**R-AT7** | **Owner ruling ([`R-AW4`](tillr-watch-alert-workflow.md#R-AW4), [`R-AW5`](tillr-watch-alert-workflow.md#R-AW5)).** Acknowledging covers one instance and never ignores later ones; continuing suppression is parameterized, linked to an open item, and lifted automatically once that item is in. | 2026-11-23 | New instances reopen as `untriaged`; triage never creates silences and escalates repeat floods at three reopens. |
| <a id="OQ-AT1"></a>[`OQ-AT1`](#OQ-AT1) | **Owner ruling.** A dedicated `triage` seat on the `scout` tier, dispatched by `tillr-drain` outside the build lanes, with conservative upward escalation. | 2026-11-23 | Prevents triage from queuing behind long worker runs while keeping cost low ([§3](#3-seat-declaration-isolation-and-dispatch)). |
| <a id="OQ-AT2"></a>[`OQ-AT2`](#OQ-AT2) | **Owner ruling.** No `expected` or evidence-only settlement: a benign event that fires an alert is settled by filing or linking a `fix-rule` item, or escalated when a silence is needed. | 2026-11-23 | `validateRecordTriageOptions` rejects `outcome == "expected"` ([§4.3](#43-structured-outcomes-tillr-watch-record-triage)). |
| <a id="OQ-AT3"></a>[`OQ-AT3`](#OQ-AT3) | **Owner ruling.** Loop-liveness rules route explicitly to `operator-session`; no timer promotes untriaged alerts. | 2026-11-23 | Enforced by `CodeWatchLintLivenessReceiver` and kernel-lease fallback without arbitrary timers ([§2](#2-rule-receivers-and-liveness-routing), [§5.2](#52-receiver-lease-availability-and-watcher-fallback)). |
| <a id="D-AT1"></a>**D-AT1** | Build triage above the general watch engine as a `tillr`-side consumer with no `tillr` imports in the engine. | 2026-11-22, designer | Preserves `D-GW9` and `TestBoundaries` ([§1](#1-architecture-and-engine-boundary)). |
| <a id="D-AT2"></a>**D-AT2** | Split receivers into `triage` and `operator-session` (with uncutover rules keeping `foreground`). | 2026-11-23, designer | Allows incremental rule cutover without a flag day ([§2](#2-rule-receivers-and-liveness-routing)). |
| <a id="D-AT3"></a>**D-AT3** | Declare `SeatTriage = "triage"` in `item/seat.go` and backend policy (`"pi-scout"`, `read_only_seats`, `escalate["triage"] = []`), running in `work` with no Git worktree and concurrency cap `2`. | 2026-11-26, designer | Keeps triage isolated from build lanes and charter lifecycle files ([§3.1](#31-seat-declaration-and-policy-validation), [§3.2](#32-concurrency-pool-staging-and-brief-template)). |
| <a id="D-AT4"></a>**D-AT4** | Use `active_triage_run_id` as an atomic claim on unsettled `triage` episodes, open or auto-resolved, at most once per observed instance. | 2026-11-23, designer | Prevents duplicate concurrent triage runs without polling ([§3.3](#33-transition-driven-claim-and-dispatch)). |
| <a id="D-AT5"></a>**D-AT5** | Enforce `watch-lint-liveness-receiver` so loop-liveness rules cannot route to the in-drain seat. | 2026-11-23, designer | Prevents deadlocking liveness alerts on a stopped drain loop ([§2](#2-rule-receivers-and-liveness-routing)). |
| <a id="D-AT6"></a>**D-AT6** | Enforce the triage boundary in `tools/tillr-run/run/` via a self-contained `PATH`/`BASH_ENV` allowlist shim (exit `2`, no bypass) paired with a Linux `CLONE_NEWNS` read-only mount namespace. | 2026-11-26, designer | Makes the no-remedy rule mechanical rather than prompt advice ([§4.1](#41-hard-command-and-mount-boundary-triage_guard)). |
| <a id="D-AT7"></a>**D-AT7** | Require one of three structured outcomes per run (`filed`, `linked`, `escalated`); `filed` and `linked` settle the observed instance without a wake. | 2026-11-23, designer | Shares investigation and `tracking_item_id` schema with the alert workflow ([§4.3](#43-structured-outcomes-tillr-watch-record-triage)). |
| <a id="D-AT8"></a>**D-AT8** | Escalate only to `operator-session` or `owner`, delivered over `tillr watch wait` with the `triage:` summary leading the bundle; any failed triage run escalates. | 2026-11-23, designer | Reuses the `wait`/`seen` cursor protocol and preserves triage findings under 8 KiB truncation ([§5.1](#51-upward-escalation-and-failure-backstops)). |
| <a id="D-AT9"></a>**D-AT9** | Surface every settled and escalated outcome in `tillr watch status`, triage events, item cross-references (`linked_alerts`), and the Observatory. | 2026-11-23, designer | Removes foreground wakeups without hiding auditability ([§6](#6-visibility-surfaces)). |
| <a id="D-AT10"></a>**D-AT10** | Deliver triage in incremental slices layered above the alert-workflow schema. | 2026-11-23, designer | Historical build sequencing; all runtime components are now live. |
| <a id="D-AT11"></a>**D-AT11** | Conservative escalation: no model-tier retry for `triage`; escalate on ambiguity, silence decisions, third reopen of an open tracking item without a silence, and any failed triage attempt. | 2026-11-23, designer | Prevents silent tier-hopping or repeated noisy triage loops ([§3.1](#31-seat-declaration-and-policy-validation), [§5.1](#51-upward-escalation-and-failure-backstops)). |
| <a id="D-AT12"></a>**D-AT12** | Ship `tools/tillr-run/backends/brief-template-triage.md` (pack-synced) with all ten `preflight.sh` headings and episode, timeline-bundle, and correlation placeholders. | 2026-11-26, designer | Passes standard adapter preflight without enabling lane-worktree hooks ([§3.2](#32-concurrency-pool-staging-and-brief-template)). |
| <a id="D-AT13"></a>**D-AT13** | Track live `"triage"` receiver availability via a kernel-released `syscall.Flock` lease (`<store>.watch-receivers/<sha256("triage")>.lock`) synchronized by `tillr-drain` (`syncTriageReceiver` / `releaseTriageReceiver`) rather than parsing `backend-policy.json` in `tillr-watch` or relying on an unleased database flag. | 2026-11-29, designer | Keeps `tools/tillr/watch` free of policy/drain imports and guarantees immediate lease release on `SIGKILL` ([§5.2](#52-receiver-lease-availability-and-watcher-fallback)). |
| <a id="D-AT14"></a>**D-AT14** | Fall back to delivering `receiver = "triage"` alerts to non-triage watchers (`operator-session` and `foreground`) whenever `TriageReceiverAccepting` is `false`, detect lease drops in `wait` without a store write, and report `AlertStatus.NextTaker` (`next_taker`) in `tillr watch status`. | 2026-11-29, designer | Ensures open alerts are never stranded when no triage receiver is active ([§5.2](#52-receiver-lease-availability-and-watcher-fallback)). |
| <a id="D-AT15"></a>**D-AT15** | Close no-taker paths when `seats["triage"]` is declared: escalate immediately via `RecordTriageFailure` when the backend is closed (quota-shut or infrastructure-closed), when brief staging fails, when a run fails/times out/records no outcome, or when a claim is stale, and hold `ExitWhenDrained` until active and eligible triage work finishes. | 2026-11-29, designer | Every configured-seat failure path changes state and names why without timer promotion ([§3.3](#33-transition-driven-claim-and-dispatch), [§5.1](#51-upward-escalation-and-failure-backstops)). |
