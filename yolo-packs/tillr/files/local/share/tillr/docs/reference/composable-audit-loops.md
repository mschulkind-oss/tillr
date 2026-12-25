---
title: "Composable audit and meta-loops - pluggable configs, prose + mechanical checkpoints, and built-in loops"
status: in-review
stage: CURRENT
updated: 2026-12-05
depends-on:
  - tillr-principles.md
  - authority-not-approval.md
  - operating-rulings.md
  - drain-transitions.md
  - statemap.md
  - ../design/tillr-core-and-git-landing.md
tags:
  - tillr
  - design
  - meta-loops
  - audit
  - checkpoints
  - charters
summary: "Specifies a pluggable config/tillr/loops/*.json format that attaches composable meta-loops to any tillr charter, defines the two-layer Prose + Mechanical Enforcement contract enforced across Pi, Claude Code, and CLI harnesses, and extracts four concrete built-in loops (bug-class-audit with Owner Brainstorm Briefs, watch-alert-response, periodic-checkin, and deep-dive-audit) backed by five sequential build tasks (cal1–cal5)."
---

# Composable audit and meta-loops

> **Delivered copy.** This is `docs/reference/composable-audit-loops.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/composable-audit-loops.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Reads with:** [tillr principles](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-principles.md) (five loop primitives, Two-Loop Rule, and Prose + Mechanical Enforcement Principle), [Authority, not approval](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) (owner questions with real options), [Operating rulings](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md) (whale optionality and alert/check-in rulings), [`statemap`](statemap.md) (declarative transition-graph verification), [Core and `git-landing`](../design/tillr-core-and-git-landing.md) (pluggable charters), and [Whale playbooks](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/SKILL.md).
**Status:** Built across `cal1`–`cal5` (loop config schema and `tillr-audit` verifier, `bug-class-audit` clusterer and Owner Brainstorm Brief emitter, `periodic-checkin` and `watch-alert-response` configs with Pi/Claude Code hook adapters, `deep-dive-audit` runner, and `tillr-view audits` / Observatory Audit Loops panel + `tillr-watch` rules `loop-cycle-unverified` and `loop-brief-ready`). Decisions [`D-CAL1`](#D-CAL1) through [`D-CAL6`](#D-CAL6) remain designer decisions open to owner overturn.

---

## 1. Problem and motivation

Today, `tillr`'s supervisory meta-loops live inside prose skills for one operator session ([`yolo-packs/tillr/skills/whale/SKILL.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/SKILL.md), [`checkin-playbook.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/checkin-playbook.md), and [`alert-playbook.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/alert-playbook.md)). That leaves three structural gaps:

1. **No mechanical refusal on skipped steps.** A coordinating session can forget to spawn a fresh check-in subagent, omit stratified load-invariant CPU readings, leave a fired `alert_id` unsettled, or fail to re-arm the next monitor - and nothing refuses to close the turn.
2. **No cross-incident bug-class clustering.** Instance loops patch one defect at a time. When four routing self-loops or three `pi-*` subprocess environment leaks happen in the same week, nothing automatically clusters them by failure shape or brings a structural-impossibility Brainstorm Brief to the owner.
3. **Not composable across charters or repos.** Supervisory loops are hardcoded in whale prose rather than declared as data configs that attach to `git-landing` or any non-software charter.

This design operationalizes Primitive 5 (**Composable Meta-Loops**), the **Two-Loop Rule**, and the **Prose + Mechanical Enforcement Principle** from [tillr principles](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-principles.md).

---

## 2. Pluggable loop configuration (`config/tillr/loops/*.json`)

Each composable meta-loop is declared as a standalone JSON file under `config/tillr/loops/<loop-id>.json` ([`D-CAL1`](#D-CAL1)). Any repository or team can compose built-in loops, override thresholds, or add domain-specific audit loops without changing `tillr` core binaries.

### Charter attachment

A loop declares `"charters"` naming which active charters it attaches to:
- `["git-landing"]` - attaches only when the store's active charter is `git-landing`.
- `["*"]` - attaches to every charter (charter-agnostic loops such as `bug-class-audit` or `watch-alert-response`).
- `["triage", "compliance"]` - attaches to specific non-software charters.

### Schema overview

```json
{
  "version": 1,
  "id": "periodic-checkin",
  "kind": "meta-loop",
  "charters": ["git-landing"],
  "trigger": {
    "type": "schedule",
    "interval": "30m",
    "timer_name": "attended-drain-checkin-30m"
  },
  "prose": {
    "playbook_file": "yolo-packs/tillr/skills/whale/checkin-playbook.md",
    "summary": "Run the 6-step proactive drain diagnosis and immediate repair pass.",
    "context_inputs": ["lane_target", "policy_path", "priority_queue"]
  },
  "mechanical": {
    "preconditions": [
      { "id": "store-readable", "check": "store.accessible" },
      { "id": "charter-match", "check": "charter.matches" }
    ],
    "evidence_required": [
      { "kind": "subagent_run", "fields": ["run_id", "session_id", "distinct_from_coordinator"] },
      { "kind": "stratified_cpu_metrics", "fields": ["code_p50_ms", "code_p90_ms", "doc_p50_ms", "over_budget_rate", "goodput"] },
      { "kind": "priority_cork_audit", "fields": ["top_items_checked", "corks_found", "actions_taken"] },
      { "kind": "timer_rearmed", "fields": ["timer_name", "next_due_at"] }
    ],
    "postconditions": [
      { "id": "fresh-subagent", "predicate": "evidence.subagent_run.distinct_from_coordinator == true" },
      { "id": "stratified-readings", "predicate": "evidence.stratified_cpu_metrics.present" },
      { "id": "corks-audited", "predicate": "evidence.priority_cork_audit.present" },
      { "id": "next-timer-armed", "predicate": "evidence.timer_rearmed.next_due_at > cycle.started_at" }
    ],
    "on_violation": "refuse-close"
  }
}
```

### Field contract

| Field | Required | Purpose |
| :--- | :--- | :--- |
| `version` | yes | Schema version (`1`). Strict JSON decoding rejects unknown keys. |
| `id` | yes | Unique loop slug matching the filename (`<id>.json`). |
| `kind` | yes | Always `"meta-loop"` (distinguishes supervisory loops from item workflows). |
| `charters` | yes | Non-empty list of charter IDs or `["*"]`. |
| `trigger` | yes | `"schedule"`, `"watch-wake"`, `"threshold"`, or `"manual"` with trigger parameters. |
| `prose` | yes | `playbook_file` (repo-relative Markdown) and/or inline `instructions`, plus `context_inputs`. |
| `mechanical.preconditions` | yes | Typed checks verified by `tillr-audit start` before opening a cycle. |
| `mechanical.evidence_required` | yes | Typed evidence artifact kinds and required fields recorded during the cycle. |
| `mechanical.postconditions` | yes | Deterministic predicates verified by `tillr-audit verify` and `tillr-audit close`. |
| `mechanical.on_violation` | yes | `"refuse-close"` (default) or `"escalate"` when a cycle cannot satisfy postconditions. |

---

## 3. The two-layer loop contract and harness enforcement

Every composable loop separates **what requires judgment** from **what must never be skipped**:

1. **Prose layer:** natural-language guidance telling the executing agent what to inspect, compare, and decide. The agent keeps full reasoning flexibility inside this layer - diagnosing novel faults, reading run reports, deciding whether a failure is a flake, or drafting structural options.
2. **Mechanical enforcement layer:** a deterministic verifier (`tillr-audit`) that manages cycle state (`open -> verified -> closed | escalated`) in `.tillr/state.db` and refuses to close a cycle until every required evidence artifact is recorded and every postcondition evaluates to `true`.

### Shared CLI verifier (`tillr-audit`)

All harnesses delegate to one canonical CLI surface so predicate logic is never duplicated ([`D-CAL2`](#D-CAL2)):

- `tillr-audit start --store .tillr/state.db --loop <id> [--trigger-payload <json>] --json` - validates preconditions, creates a `cycle_id`, and returns the bound prose playbook plus required checkpoints.
- `tillr-audit record --store .tillr/state.db --cycle <id> --kind <evidence_kind> --payload <json>` - validates the artifact schema and appends it to the cycle's evidence packet.
- `tillr-audit verify --store .tillr/state.db --cycle <id> --json` - evaluates all postconditions against recorded evidence and live store state (`items`, `alert_episodes`, `runs`), returning `{"ok": true}` or a deterministic list of missing/failed checkpoint IDs and remediation hints.
- `tillr-audit close --store .tillr/state.db --cycle <id> --by <actor>` - runs `verify`; exits `0` and marks the cycle `closed` only if `ok == true`, otherwise exits non-zero and leaves the cycle `open`.

### Cross-harness adapters

| Harness | Adapter mechanism | How bypass is prevented |
| :--- | :--- | :--- |
| **Pi** | Pi extension (`pi-tillr-audit`) hooking `agent_end` / cycle-close tool calls | Checks for any open `TILLR_AUDIT_CYCLE` bound to the session; runs `tillr-audit verify --json` and blocks turn completion with missing checkpoint diagnostics until `tillr-audit close` succeeds. |
| **Claude Code** | `Stop` and `PostToolUse` hook script configured in `.claude/settings.json` | Invokes `tillr-audit verify --cycle "$TILLR_AUDIT_CYCLE" --json`; exits with a structured block response if any required checkpoint is unsatisfied. |
| **CLI / Cron / CI** | Direct wrapper invoking `tillr-audit start` ... `tillr-audit close` | Non-zero exit from `tillr-audit close` fails the job and emits a `loop.cycle-unverified` event to `tillr-watch`. |
| **`statemap`** | Cycle lifecycle modeled in `.sm` (`open`, `verified`, `closed`, `escalated`) | Statically guarantees no dead-end cycles, no unowned waits without timeout, and terminal immutability once `closed` or `escalated` ([`statemap.md`](statemap.md#31-statemap-check-spec---json)). |

---

## 4. Four built-in composable loops

Four built-in configs ship under `config/tillr/loops/`, pulling concrete operational discipline out of whale prose and into mechanically enforced loops.

### 4.1 `bug-class-audit` → Owner Brainstorm Brief

**Purpose:** Implements the Two-Loop Rule ([tillr principles §3](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-principles.md#3-the-two-loop-rule)). Instead of letting instance loops patch the same structural flaw repeatedly, `bug-class-audit` clusters recent defects, alerts, direct fixes, and handoffs by **structural failure shape** and escalates recurring classes to the owner as a **1-page Brainstorm Brief**.

- **Trigger:** scheduled (default every `24h` or `50` landings) or manual.
- **Charters:** `["*"]`.
- **Threshold ([`D-CAL3`](#D-CAL3)):** a failure-shape cluster crosses the brief threshold when **either** holds in the rolling window (default `7d`):
  1. **`>= 3` distinct incidents** (items, alerts, or direct trunk fix commits) share the same structural failure shape, **or**
  2. the cluster accounts for **`>= 15%` of total drain spend or worker attempts**.
- **Prose layer:** inspect the clustered incidents and write a **1-page Owner Brainstorm Brief**
  conforming to [Authority, not approval](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md#what-the-owner-is-asked):
  - the failure shape and exact incident pointers (commit SHAs, item IDs, alert IDs),
  - **2–3 structural-impossibility options**, each with blast radius, implementation cost, and reversibility,
  - one clear recommendation and what would change it, and
  - a single decision question with real options (never *"please run X"*).
- **Mechanical checkpoints:**
  - `cluster_scan` evidence recorded with window bounds, total spend/attempts, and every detected cluster.
  - For every cluster meeting `>= 3` incidents or `>= 15%` spend, a `brainstorm_brief` artifact is persisted and linked to an `owner`-waiting decision item (unless an open brief already tracks that cluster fingerprint).
  - Each brief mechanically validates required sections: `>= 2` options, non-empty primary evidence pointers, and a single question (no `"please run X"` command requests).

#### Seeded real-world clusters (grounded on `HEAD` `bdb35617`, 2026-12-05)

Running `bug-class-audit` against today's repository immediately surfaces two real clusters above the `>= 3` threshold:

| Seed cluster | Incidents (count) | Structural failure shape | Example Brainstorm Brief options |
| :--- | :--- | :--- | :--- |
| **Cluster 1: Routing self-loops & terminal hijacks** | **4 incidents** (2026-12-05): `sync-design` `prepareOwnerQuestion` loop; `reopenedAfterRun` vs retired `StateInProgress`; reopened design item replaying frozen `design` seat on stale base; `triage-failed` alert settlement hijack ([`drain-transitions.md` Section 8.3](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/drain-transitions.md#83-unguarded--unbounded-self-loops-state-actor-input_digest-unchanged)). | Scattered `if`/`switch` state transitions with no static self-loop witness or terminal immutability check. | **Option A:** Declarative `.sm` transition specs + compile-time Go `Handlers`/`Step()` router ([`statemap`](statemap.md)). **Option B:** Runtime progress-witness wrapper on every `decide()`/`finish*()` call. **Option C:** SQLite trigger guards only. |
| **Cluster 2: `pi-*` subprocess env/PATH leaks** | **3 incidents**: `pi-compact` missing `TILLR_PI_BUILDS_DIR` and harness env (`bdb35617`); triage runs missing `--no-session` and `TILLR_TRACE_DIR` (`73bb1c64`); lane shim `PATH` / sibling-binary resolution leaks (`ca3577fd`, `bdfdf5a6`). | Ad-hoc `cmd.Env` / `PATH` assembly across separate `pi-*` and lane launchers instead of one canonical env constructor. | **Option A:** Single typed `SubprocessEnvSpec` builder mandatory for every `pi-*`/lane `exec.Cmd`, enforced by `TestArchitecture`. **Option B:** Hermetic launcher wrapper binary injecting harness env at exec time. **Option C:** Per-command CI smoke tests only. |

### 4.2 `watch-alert-response`

**Extracted from:** [`yolo-packs/tillr/skills/whale/alert-playbook.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/alert-playbook.md).

- **Trigger:** `watch-wake` (every `tillr-watch wait` completion).
- **Charters:** `["*"]`.
- **Prose layer:** read the full alert payload (`alert_id`, `rule_id`, `subject`, `seq`), inspect the subject item and its last 2–3 run reports, intervene immediately on confirmed spin loops or false holds, and audit whether the watch rule itself is clean or noisy.
- **Mechanical checkpoints:**
  - Precondition records the exact list of fired `alert_ids` and the wake's `seen_through_seq`.
  - Postcondition `all-alerts-dispositioned`: queries `alert_episodes` in `.tillr/state.db` and refuses close if any fired `alert_id` lacks an investigation record **and** a valid disposition (`settled`, `silenced`/`acked`, or linked to an open tracked `item_id`).
  - Postcondition `rule-audit-recorded`: every fired `rule_id` has a recorded `clean` or `noisy` verdict (with a filed/linked rule-fix item when `noisy`).
  - Postcondition `watch-cursor-advanced`: verifies the watch cursor advanced to `>= seen_through_seq` and a new `tillr-watch wait` monitor is armed.

### 4.3 `periodic-checkin`

**Extracted from:** [`yolo-packs/tillr/skills/whale/checkin-playbook.md`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/skills/whale/checkin-playbook.md).

- **Trigger:** `schedule` (`30m`, `attended-drain-checkin-30m`) or manual.
- **Charters:** `["git-landing"]` (parameterized so other charters can supply their own metrics/berth checks).
- **Prose layer:** execute the 6-step diagnostic and repair playbook (trunk & consumer reports, berth utilization & priority order, auto-fix false `waiting_on = "owner"` and dead-end holds, `>= 4`-attempt wheel-spin audit, stratified gate CPU & lane-scaling verdict, concise action-first report).
- **Mechanical checkpoints:**
  - Postcondition `fresh-subagent`: verifies a fresh subagent `run_id` / `session_id` distinct from the coordinating session executed the pass.
  - Postcondition `stratified-cpu-logged`: verifies load-invariant CPU readings (`total_cpu_ms` `p50`, `p90`, over-budget rate) split between code-touching and doc/config-only runs plus spend goodput are recorded in the cycle evidence packet.
  - Postcondition `priority-corks-audited`: verifies top-ranked `in-queue` items and active berths were checked against the lane target, with every idle-berth gap or priority cork accounted for.
  - Postcondition `next-timer-rearmed`: verifies the next check-in timer is armed with `next_due_at > cycle.started_at`.

### 4.4 `deep-dive-audit`

**Purpose:** Proactive code-vs-reference and `statemap` transition audit that surfaces latent structural defects before they fire in production (generalizing the manual 2026-12-05 audit that produced [`docs/reference/drain-transitions.md` Section 8](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/drain-transitions.md#8-four-structural-defects-audit)).

- **Trigger:** `schedule` (default weekly or every `100` landings) or manual pre-release audit.
- **Charters:** `["git-landing"]` (or any charter declaring `.sm` specs and reference docs).
- **Prose layer:** compare live routing/handler code against reference docs and `.sm` transition specs; inspect for dead-ends, unowned waits without timeouts, unguarded self-loops, non-terminal end states, and doc/code drift.
- **Mechanical checkpoints:**
  - Precondition records the target scope (`packages`, `reference_docs`, `sm_specs`).
  - Evidence `statemap_results` attaches command output from `statemap check`, `statemap export --md --check`, and `statemap gen --go --check` (or explicit N/A when a target package has no `.sm` spec yet).
  - Postcondition `findings-tracked`: every surfaced latent defect is mechanically verified to map either to an existing open `item_id` or to a newly filed deduplicated defect/design item before the cycle can close.

---

## 5. Observatory and `tillr-watch` integration

To make meta-loops observable without reading raw logs:

- **`tillr-view` / Observatory:** exposes an **Audit Loops** panel and `tillr-view audits [--json]` showing recent cycles per loop ID, pass/fail checkpoint breakdowns, active Brainstorm Briefs waiting on the owner (with direct approve/choose-option routing), and cluster trend counts.
- **`tillr-watch`:** watches for `loop.cycle-unverified` (a cycle abandoned or exceeding its timeout with unsatisfied checkpoints) and `loop.brief-ready` (a new Brainstorm Brief crossing the `>= 3` incidents or `>= 15%` spend bar), surfacing owner briefs without noisy repeat bells.

---

## 6. Decision ledger

All entries below are **designer's decisions**, which the owner may overturn. Under [Operating rulings Section 2.2a](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions block planning or build.

| ID | Decision | Rationale & rejected alternatives | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-CAL1"></a>`D-CAL1` | **Declarative JSON loop configs at `config/tillr/loops/*.json` with `"charters"` attachment.** | Mirrors existing `config/tillr/workflows/*.json` and `config/tillr/gate-policy.json` conventions, stays strictly zero-dependency in Go stdlib `encoding/json`, and lets any charter compose or override loops without Go code edits. **Rejected:** hardcoding loops inside `tillr-drain` or embedding config inside Markdown frontmatter. | 2026-12-05, designer |
| <a id="D-CAL2"></a>`D-CAL2` | **Single canonical CLI verifier (`tillr-audit`) wrapped by thin Pi and Claude Code adapters.** | Ensures identical postcondition evaluation across Pi, Claude Code, cron, and CI with zero duplicated predicate logic. **Rejected:** re-implementing checkpoint predicates separately in TypeScript (Pi) and shell (Claude Code). | 2026-12-05, designer |
| <a id="D-CAL3"></a>`D-CAL3` | **`bug-class-audit` Brainstorm Brief threshold defaults to `>= 3` incidents or `>= 15%` window spend.** | Catches recurring structural classes early (such as the 4 routing self-loops and 3 `pi-*` env leaks) without spamming the owner on one-off or two-off coincidences; both thresholds remain configurable per loop JSON. **Rejected:** alerting on every 2nd incident (too noisy) or waiting for manual human notice. | 2026-12-05, designer |
| <a id="D-CAL4"></a>`D-CAL4` | **Store audit cycle state and evidence packets in `.tillr/state.db` (`audit_cycles`, `audit_evidence`, `brainstorm_briefs`).** | Keeps all evidence queryable by `tillr-view`, `tillr-watch`, and `tillr-audit verify` inside the existing transactional store with no sidecar files to drift. **Rejected:** ad-hoc JSON files in scratch directories (violates durable evidence rules). | 2026-12-05, designer |
| <a id="D-CAL5"></a>`D-CAL5` | **Keep prose playbooks in tracked Markdown files referenced by `prose.playbook_file`.** | Preserves readable, `vantage-check`-verified playbooks (such as `checkin-playbook.md` and `alert-playbook.md`) while attaching mechanical checkpoints externally via JSON. **Rejected:** stuffing multi-page prose inside JSON string literals. | 2026-12-05, designer |
| <a id="D-CAL6"></a>`D-CAL6` | **Model the audit-cycle state machine itself in `statemap` once `tools/statemap` lands.** | Eats our own cooking: guarantees audit cycles cannot dead-end in `open` without a timeout/escalation edge or mutate after `closed`. **Rejected:** bespoke unverified status strings. | 2026-12-05, designer |

---

## 7. Build order

Implementation landed across five sequential single-commit tasks (`cal1` through `cal5`) with zero open-question waits:

1. **`cal1`:** Loop config schema (`config/tillr/loops/*.json`), store tables, and `tillr-audit` mechanical checkpoint verifier (`start`, `record`, `verify`, `close`).
2. **`cal2`:** `bug-class-audit` failure-shape clusterer and 1-page Owner Brainstorm Brief emitter (seeded with fixtures for the 4 routing self-loops and 3 `pi-*` env/PATH leaks).
3. **`cal3`:** Built-in `periodic-checkin` and `watch-alert-response` loop configs plus Pi extension and Claude Code hook adapters.
4. **`cal4`:** `deep-dive-audit` loop config and runner (code-vs-reference + `statemap` transition audit + deduplicated finding filing).
5. **`cal5`:** Observatory (`tillr-view audits`) and `tillr-watch` integration for cycle health and owner Brainstorm Briefs.

## Open owner decision: cal3 verification-only commit and hook-enforced check-in

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-CAL1"></a>[`OQ-CAL1`](#OQ-CAL1) | **Open owner decision.** Whether the `cal3` check-in hooks block a check-in when `tillr-audit verify` fails (enforced, as the Claude Code and Pi adapters describe above), or only report the result and let the commit proceed (verification-only). | 2026-12-18 | [Cross-harness adapters](#cross-harness-adapters) | No |
