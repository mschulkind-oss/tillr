---
title: "External ticket bridge: a tracker-agnostic CLI/JSON adapter contract with Flapboard as first reference adapter"
status: accepted
stage: DECIDED
updated: 2026-12-23
tags:
  - tillr
  - design
  - bridge
  - intake
  - adapters
  - flapboard
summary: "Defines a tracker-agnostic external ticket and issue-tracker bridge configured in `.tillr.toml` via a minimal CLI/JSON stdin/stdout adapter contract (`ticket.adapter.*`, `record_version: 1`), specifies the closed-loop inbound/outbound lifecycle (deduplication, routing into `tillr item request` vs. `tillr item idea`, durable outbox sync for `triaged`/`in_progress`/`needs_info`/`resolved`+commit SHA/`wontfix`, outbound internal-ID exclusion under `D-ETB14`, generic `external_ticket_links` lineage in `tillr-item` and Observatory, and outbound upstream ticket filing), and specifies the `flapboard` reference adapter end-to-end with zero tracker-specific code in tillr core."
next: "Build remaining companion-plan slice `etb5` and the 2026-12-16 `D-ETB4` subprocess `TriageRunner` amendment in `external-ticket-bridge-plan.md`, plus the `D-ETB14` outbound internal-ID exclusion / Flapboard guard and `D-ETB11` Part 1 `--external-ref` manual-linking items."
depends-on:
  - tillr-intake-paths.md
  - tillr-utility-contracts.md
  - tillr-outside-condition-holds.md
  - escalation-ladder.md
vantage:
  status-chip: true
---

# External ticket bridge: a tracker-agnostic CLI/JSON adapter contract with Flapboard as first reference adapter

**Status:** Re-audited against `HEAD` (`939d1b617030`) on 2026-12-23 and advanced to `stage: DECIDED` (`status: accepted`) with zero open questions after recording [`D-ETB14`](#D-ETB14) (forbidding internal `tillr` IDs in outbound external-tracker comments and idempotency keys, implementing the 2026-12-23 filed request). On 2026-12-21, owner ruling [`D-ETB13`](#D-ETB13) answered the former [`OQ-ETB1`](#OQ-ETB1) and deferred Parts 2–4 of [`D-ETB11`](#D-ETB11) (no blocking hooks). Because this file is a mirrored design document rather than a roadmap item block, it carries no editable `tillr: item` directive block or build criterion: `designCriterionText` in `tools/tillr-item/item/sync_design.go` synthesizes `c1` for the `design`/`plan` seats (synced by `syncAnswerBlockReport` via `isMirroredDesignItem` in `tools/tillr-drain/drain/blocked.go`), so `c1` requires no `build`-seat code change; once all companion-plan slices finish, `designCriterionText` switches `c1` to advancing `stage` to `BUILT`. Of the eight companion-plan slices in [`external-ticket-bridge-plan.md`](./external-ticket-bridge-plan.md), five are completely built on `HEAD` - `etb1` (`63b15cbb`), `etb2` (`7955892c`, `9c4db2e8`, `cb53ee01`, `a044acaf`), `etb6` (`63348f30`, `564c3edb`, `d1d6095e`), and `etb7`/`etb8` (`4f2640d7`, `D-ETB10` machine-local `.tillr/local.toml` activation and `tillr-roll` installation of `tillr-bridge` and `tillr-bridge-flapboard`) - two are partly built (`etb3` in `9139e3b6`, `08fb84c8`, `73fedb15` and `etb4` in `f6809e38`, `ab91e0f4`, `66783b01`), and one (`etb5`) is unbuilt. Remaining unbuilt implementation work executes outside this mirror item via companion-plan tasks and separate `D-ETB11` / `D-ETB14` items (verified on `2946ab608507` and `939d1b617030`):

- **`etb5` ([`D-ETB6`](#D-ETB6) display half and [`D-ETB7`](#D-ETB7)):** `rg -n 'external_links|external_ticket_links' tools/tillr-item/item/show.go tools/tillr-view/serve.go tools/tillr-view/web/src/components/ItemDetailPane.tsx` and `rg -n 'upstream_ticket|allow_outbound_projects' tools/tillr-drain/internal/ticketbridge tools/tillr-drain/internal/outsidework` return 0 matches, and `run` in `tools/tillr-bridge/main.go` has no `"file"` case.
- **2026-12-16 [`D-ETB4`](#D-ETB4) subprocess `TriageRunner` amendment:** `tools/tillr-bridge/intake/intake.go` defines only the `TriageRunner` interface, and `Options` in `tools/tillr-drain/internal/ticketbridge/bridge.go` carries only `Root`, `Store`, `BridgeBin`, `Bridges`, `Report`, and `Backoff` (no `--policy`, `--lane-root`, or `--run-bin` forwarding).
- **Four separately designed parts of [`D-ETB11`](#D-ETB11):** Part 1 (manual linking, starting with `--external-ref` on `tillr-item request` and `tillr-item idea`) is independent; Parts 2–4 are deferred by [`D-ETB13`](#D-ETB13).
- **2026-12-23 [`D-ETB14`](#D-ETB14) outbound internal-ID exclusion and Flapboard guard:** Unbuilt on `939d1b617030`; `(*Engine).ingestTicket` in `tools/tillr-bridge/intake/store_ops.go`, `EnqueueNeedsInfo` in `tools/tillr-drain/internal/ticketbridge/bridge.go`, and the outbox idempotency-key builders in `tools/tillr-bridge/intake/store_ops.go`, `tools/tillr-bridge/intake/triage_store.go`, `tools/tillr-item/item/lifecycle.go`, and `tools/tillr-drain/internal/ticketbridge/bridge.go` still interpolate `itemID` and `linkID` (which itself embeds `itemID`), and `rg -n 'internal_id_forbidden|fixer-main-|rewrite-item-' tools/tillr-bridge/adapters/flapboard/main.go` returns 0 matches.

> **In short.** `tillr` connects to external issue trackers through one minimal CLI/JSON stdin/stdout adapter contract (`ticket.adapter.*`) configured in `.tillr.toml`, keeping `tillr-item`, `tillr-drain`, and `tillr-view` completely tracker-agnostic while automating the full closed loop from inbound ticket intake through trunk landing and outbound upstream bug filing.

**Why it matters.** Today, pulling external tickets (such as Flapboard tickets for `tillr`) into the queue and reporting landed commits or blocker questions back upstream requires manual agent or human check-ins, and hard-coding any single tracker into `tillr` core would violate the standing generic-core ruling and block repositories using GitHub Issues, Linear, or Jira.

**The shape.** One configuration table (`[[tickets.bridge]]` in `.tillr.toml`, or in the untracked `.tillr/local.toml` overlay for machine-local activation, [§2](#2-configuration-in-tillrtoml-d-etb1)); one 6-operation CLI/JSON adapter protocol ([§3](#3-the-clijson-adapter-contract-d-etb2)); one standalone `tillr-bridge` utility plus three generic SQLite tables for links, cursors, and outbox delivery ([§4](#4-closed-loop-lifecycle-and-storage-d-etb3d-etb7)); and one reference adapter for Flapboard ([§5](#5-reference-adapter-flapboard-d-etb8)).

**Cost.** Three additive SQLite tables (`external_ticket_links`, `external_ticket_cursors`, `external_ticket_outbox`), one new Unix utility (`tools/tillr-bridge`), one new `.tillr.toml` table family (`[[tickets.bridge]]`), and one reference adapter executable (`tillr-bridge-flapboard`). No existing item table column or intake door changes semantics.

**Start at [§3](#3-the-clijson-adapter-contract-d-etb2)** - the adapter boundary. Everything else falls out of it.

**Needs your ruling:** None open. The former [`OQ-ETB1`](#OQ-ETB1) was answered by the owner on 2026-12-21 ([`D-ETB13`](#D-ETB13)): no blocking hooks; Parts 2–4 of [`D-ETB11`](#D-ETB11) are deferred (`etb1`–`etb8` and Part 1 are unaffected). Every `D-ETB*` choice below except `D-ETB13` is recorded as a designer's decision under standing rulings and standard engineering practice, and the owner may overturn any of them: `D-ETB1`–`D-ETB9` implement the 2026-12-07 operator request, `D-ETB10` implements the 2026-12-20 filed request for machine-local activation, `D-ETB11`–`D-ETB12` answer the 2026-12-19 filed request on ticket linking and enforcement hooks, `D-ETB13` is the owner's 2026-12-21 ruling that amends them, and `D-ETB14` implements the 2026-12-23 filed request forbidding internal `tillr` IDs in outbound comments and idempotency keys.

**Reads with:** [`external-ticket-bridge-plan.md`](./external-ticket-bridge-plan.md) (concrete build tasks `etb1`–`etb8`), [`ticket-triage-and-whale-duties.md`](./ticket-triage-and-whale-duties.md) (intake authorization, real triage, roadmap placement, and duty scheduling), [`tillr-intake-paths.md`](./tillr-intake-paths.md) (existing `request` and `idea` intake doors), [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) (Unix utility boundaries and exit codes), [`test-runner-adapters.md`](./test-runner-adapters.md) (sibling CLI/JSON adapter pattern), [`escalation-ladder.md`](./escalation-ladder.md) (owner/requester hold paths), and [`tillr-outside-condition-holds.md`](./tillr-outside-condition-holds.md) (holding items on external blockers).

---

## Words this document uses

**Item**, **seat**, **drain**, **hold**, and **charter** keep their meanings from [the vocabulary](./tillr-vocabulary.md). **Door** keeps its meaning from [intake paths](./tillr-intake-paths.md#words-this-document-uses). **Whale** keeps its meaning from [Authority, not approval](../reference/authority-not-approval.md#terms). **Observatory** keeps its meaning from [the observatory reference](../reference/observatory-redesign.md) (the operator's read-only CLI and web UI served by `tillr-view`). **Pack mirror** (or **the pack**) refers to the derived distribution copy of `tools/tillr*` under `yolo-packs/tillr/files/local/share/tillr/` kept in sync by `just pack-sync`. Four terms coined here:

- **Ticket bridge** *(coined here)*: one named `[[tickets.bridge]]` entry in `.tillr.toml` or in the untracked `.tillr/local.toml` overlay ([§2.1](#21-machine-local-activation-in-tillrlocaltoml-d-etb10)) binding a repository to one external tracker instance and project scope through an adapter executable.
- **Tracker adapter** *(coined here)*: an external executable implementing the 6-operation CLI/JSON contract in [§3](#3-the-clijson-adapter-contract-d-etb2) that translates between `tillr`'s canonical ticket envelopes and a specific issue tracker's CLI or API (Flapboard, GitHub Issues, Linear, Jira).
- **External ticket link** *(coined here)*: a generic SQLite row in `external_ticket_links` associating a `tillr` `item_id` with a `(bridge_name, external_id)` pair and direction (`inbound` or `outbound`).
- **Bridge outbox** *(coined here)*: the durable SQLite queue (`external_ticket_outbox`) that decouples `tillr-drain` state transitions from network-bound adapter writes so no upstream update or ticket filing is lost across restarts or outages.

---

## 1. Architectural boundary and standing constraints

Two standing owner rulings and one core request invariant bound this design:

1. **Unix utility boundaries ([`tillr-utility-contracts.md`, Section 1](./tillr-utility-contracts.md#1-the-ruling)):**
   > "Build tillr as a set of Unix utilities with clear, strong boundaries and contracts - CLI flags, exit codes, versioned records, table ownership. Not a monolith. Pin the contracts with contract examples so that when one side changes, tests fail on both sides before landing."
2. **Generic core and Principle Zero ([`operating-rulings.md`, Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)):** Steady-state ticket intake and lifecycle sync must run unattended without waking the whale or requiring manual CLI check-ins, and no tracker-specific types, statuses, CLI flags, or URL templates may appear in `tools/tillr-item`, `tools/tillr-drain`, or `tools/tillr-view`.
3. **No silent fallbacks ([`operating-rulings.md`, Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)):** Transport selection (`watch` vs. `list` polling) is declared explicitly by `capabilities`, and delivery failures retry with bounded backoff and surface alerts rather than silently dropping updates.

```mermaid
flowchart LR
    subgraph External["External Trackers"]
        FB["Flapboard Hub (CLI / SSE)"]
        GH["GitHub / Linear / Jira"]
    end

    subgraph Adapters["Tracker Adapters (CLI/JSON)"]
        AF["tillr-bridge-flapboard"]
        AO["Custom Adapter"]
    end

    subgraph Tillr["tillr Core (Tracker-Agnostic)"]
        TB["tillr-bridge (watch/poll + outbox)"]
        DB[("SQLite Store\n(items, external_ticket_links,\ncursors, outbox)")]
        TD["tillr-drain (lifecycle & filing)"]
        TV["tillr-view (Observatory)"]
    end

    FB <--> AF
    GH <--> AO
    AF <-->|"stdin/stdout JSON\n+ NDJSON watch"| TB
    AO <-->|"stdin/stdout JSON"| TB
    TB <--> DB
    TD <--> DB
    TV --> DB
```

**Component ownership (one writer per piece of state):**

| Component | Owns | Never touches |
| :--- | :--- | :--- |
| **Tracker adapter** (`tillr-bridge-<name>`) | Translating canonical `ticket.adapter.*` JSON envelopes to/from the external tracker's native CLI/API, preserving tracker-specific thread/status mappings, and honoring `idempotency_key`. | SQLite store, `.tillr.toml`, git worktrees, `tillr-item` internals. |
| **`tools/tillr-bridge`** | Spawning and supervising adapters, maintaining `external_ticket_cursors`, deduplicating inbound tickets, invoking `tillr-item` intake doors (`request` / `idea`), draining `external_ticket_outbox` with backoff, and exposing `sync`, `watch`, `file`, and `doctor` CLI faces. | Tracker-specific APIs, status names, or URL formats. |
| **`tools/tillr-drain`** (`internal/ticketbridge`) | Supervising `tillr-bridge` when `[[tickets.bridge]]` is configured, enqueueing outbox intents atomically on item lifecycle transitions (`landed`, `closed`, `blocked` on requester/owner), and settling worker/triage upstream filing requests. | Spawning tracker adapters directly or importing adapter packages. |
| **`tools/tillr-item` & `tools/tillr-view`** | Defining and reading generic `external_ticket_links` rows; displaying bridge name, direction, external ID, status, and URL in `tillr item show` and Observatory's Item page. | Executing adapters, polling trackers, or knowing any tracker name. |

---

## 2. Configuration in `.tillr.toml` (`D-ETB1`)

Under **`D-ETB1`** (*designer's decision from operator request; the owner may overturn this*), external ticket bridges are declared in `.tillr.toml` under `[[tickets.bridge]]` and parsed by [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) using the same strict unknown-field validation as `[[ci.target]]`. When no `[[tickets.bridge]]` table is present (in `.tillr.toml` or, under [§2.1](#21-machine-local-activation-in-tillrlocaltoml-d-etb10), in `.tillr/local.toml`), the bridge subsystem is inert and starts no processes.

```toml
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]
mode = "bidirectional"                 # "inbound" | "outbound" | "bidirectional" (default: "bidirectional")
actor = "project:tillr/agent"          # self-actor identity used for echo suppression and attribution
env_refs = ["FLAPBOARD_URL", "FLAPBOARD_TOKEN"]

poll_interval_seconds = 60             # used when adapter capabilities.watch is false (default: 60, min: 10)
timeout_seconds = 30                   # wall timeout for unary ops (default: 30, min: 5)
watch_heartbeat_seconds = 60           # expected keepalive cadence on watch streams (default: 60)
watch_silence_timeout_seconds = 180    # restart watch stream after this much silence (default: 180)
max_outbox_attempts = 10               # attempts before dead-lettering an outbox entry (default: 10)

default_door = "idea"                  # "idea" | "request" | "triage" for untyped inbound tickets (default: "idea")
sync_in_progress = false               # emit upstream status=in_progress on first dispatch (default: false)
allow_outbound_projects = ["vantage", "flapboard"]  # explicit allowlist for outbound filing; default [] (disabled)

[tickets.bridge.config]
# Opaque JSON object passed verbatim to the adapter on every request; tillr never interprets these keys.
project = "tillr"
inbound_statuses = ["open"]
```

**Configuration invariants:**

- **`name`**: unique lowercase ASCII `[a-z0-9-]+` identifier across all `[[tickets.bridge]]` entries. Duplicate names fail `.tillr.toml` validation at startup.
- **`adapter`**: non-empty argv slice (`adapter[0]` resolved via `PATH` or repo-relative path, matching `tillr-run` backend adapter resolution). Relative paths must not escape the repository root.
- **`env_refs`**: list of environment variable names forwarded from the host environment to the adapter child process. Secrets and bearer tokens are **never** written into `.tillr.toml`, SQLite, or logs; a missing required credential causes the adapter to exit `4` (`ExitExternal`), which `tillr-bridge doctor` surfaces immediately.
- **`[tickets.bridge.config]`**: decoded as a generic `map[string]any` and serialized verbatim inside every `ticket.adapter.*` request payload. Core settings validation checks only that it is a valid TOML table, never inspecting tracker-specific keys.
- **Strict defaults:** Every numeric knob carries a concrete default and unit (seconds or count). `allow_outbound_projects` defaults to `[]` (empty), so workers and triage cannot file external tickets against arbitrary upstream projects unless the repository explicitly opts in (supporting `"*"` only when explicitly configured).

### 2.1 Machine-local activation in `.tillr/local.toml` (`D-ETB10`)

A filed request of 2026-12-20 asks for a second way to turn a bridge on: "Support enabling a ticket bridge either via `.tillr.toml` `[[tickets.bridge]]` or a machine-local / gitignored override (so open-source repos do not need to commit private tracker config if they prefer local activation)". The request names no file, precedence or key rule, so **`D-ETB10`** (*designer's decision implementing that filed request; the owner may overturn it*) settles them by reusing the repository's existing machine-local overlay instead of inventing a new one:

- **File.** `[[tickets.bridge]]` entries may also be declared in `<root>/.tillr/local.toml`, the untracked per-machine overlay that `settings.ReadWithOverlay` in [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go) already reads for `[sync]` and `[scope]` ([`D-LSO2`](./local-sync-overlay-and-no-sync-intake.md#D-LSO2), [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2)). The repository's `.gitignore` already ignores `.tillr/`, so no new ignore entry and no new file name is needed. `[tickets]` becomes the third table the local overlay accepts; every other table stays refused.
- **Keys.** A local entry carries the same key set, defaults and validation as a tracked entry (`parseTicketBridge` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)), including `adapter`, `env_refs`, `allow_outbound_projects` and `[tickets.bridge.config]`. The no-secrets rule applies unchanged: credentials reach the adapter only through `env_refs`, never as values in either file. A local entry's `allow_outbound_projects` governs only that bridge.
- **Merge.** Bridges are additive. The effective list is the tracked entries in file order followed by the local entries in file order. A `name` declared in both files is refused with an error naming the bridge and both files; a local entry never overrides, edits or disables a tracked one.
- **Inert rule.** The bridge subsystem stays inert, and starts no process, when neither file declares a `[[tickets.bridge]]` entry.
- **One view for every reader.** Every reader that decides which bridges exist reads the merged list via `settings.ReadWithOverlay`: the drain loop when it starts the `tillr-bridge watch` supervisor (`ticketbridge.Start`, called from `tools/tillr-drain/drain/loop.go`), `ticketbridge.EnqueueInProgress` when it reads `sync_in_progress`, and `tillr-bridge`'s `watch`, `sync` and `doctor` faces (`resolveBridgeTargets` and `runDoctor`). All five call `settings.ReadWithOverlay` on `HEAD` (`4f2640d7`); note that `ingestTicket` in [`tools/tillr-bridge/intake/store_ops.go`](../../tools/tillr-bridge/intake/store_ops.go) still calls `settings.Read` when reading `cfg.Tickets.Routes` (distinct from `[[tickets.bridge]]`, which arrives via `e.bridge`).
- **When a change takes effect.** As with a tracked entry, the drain reads bridges when a loop starts, so adding or removing a local bridge takes effect at the next loop start.

**Rejected:** a bridge-only local file such as `.tillr/bridges.toml` (a second untracked settings file for the job the existing overlay already does, and the separate bridge file [`D-ETB1`](#D-ETB1) rejects); activation by environment variable (a bridge's adapter, actor and allowlist do not fit in one variable, and an unset variable would silently drop a bridge); letting a local entry override keys of a tracked bridge of the same name (a silent precedence rule nobody asked for, and a machine could quietly widen a tracked `allow_outbound_projects`).

---

## 3. The CLI/JSON adapter contract (`D-ETB2`)

Under **`D-ETB2`** (*designer's decision from operator request; the owner may overturn this*), every tracker adapter is a standalone executable invoked with one operation subcommand, reading one versioned JSON request envelope from `stdin` and writing one versioned JSON result envelope (or NDJSON stream for `watch`) to `stdout`. All envelopes use [`record.Envelope`](../../tools/tillr/record/envelope.go) (`record_version: 1`).

**Rejected alternatives:**
- *Compiled-in Go tracker drivers / Go plugin interfaces:* rejected because importing tracker SDKs into `tillr-bridge` or `tillr-drain` couples core builds to third-party APIs and blocks repositories from writing lightweight adapters in Python, TypeScript, or shell.
- *Long-lived HTTP or gRPC adapter daemons:* rejected because managing local ports, daemon lifecycle, and RPC auth adds operational complexity over the stateless CLI/JSON subprocess boundary already proven by `tillr-run` backend adapters and [`test-runner-adapters.md`](./test-runner-adapters.md).

```text
<adapter-argv...> capabilities   # stdin: ticket.adapter.capabilities-request -> stdout: ticket.adapter.capabilities-result
<adapter-argv...> list           # stdin: ticket.adapter.list-request         -> stdout: ticket.adapter.list-result
<adapter-argv...> watch          # stdin: ticket.adapter.watch-request        -> stdout: NDJSON stream of ticket.adapter.event
<adapter-argv...> get            # stdin: ticket.adapter.get-request          -> stdout: ticket.adapter.get-result
<adapter-argv...> update         # stdin: ticket.adapter.update-request       -> stdout: ticket.adapter.update-result
<adapter-argv...> file           # stdin: ticket.adapter.file-request         -> stdout: ticket.adapter.file-result
```

### 3.1 Canonical data types

All tracker-specific schemas are normalized at the adapter boundary into three minimal JSON shapes:

- **`ExternalTicket`**:
  ```json
  {
    "external_id": "T-42",
    "project": "tillr",
    "title": "Pre-gate fails when worktree path has spaces",
    "body": "Full Markdown description...",
    "kind": "bug",
    "status": "open",
    "priority": "normal",
    "labels": ["gate"],
    "reporter": "project:vantage/agent",
    "assignee": "",
    "url": "http://127.0.0.1:8311/tickets/T-42",
    "created_at": "2026-12-07T06:00:00Z",
    "updated_at": "2026-12-07T06:15:00Z",
    "cursor": "1:409"
  }
  ```
- **`ExternalComment`**:
  ```json
  {
    "comment_id": "c7",
    "parent_comment_id": "c3",
    "thread_root_id": "c1",
    "actor": "project:vantage/agent",
    "body": "Confirmed on Linux with bash 5.2.",
    "created_at": "2026-12-07T06:15:00Z"
  }
  ```
- **Canonical bridge statuses** (the closed set core uses in `update` requests; adapters translate these to/from native tracker states/labels):
  - `triaged` - accepted into `tillr` with a linked `item_id`.
  - `in_progress` - active worker dispatched (only emitted when `sync_in_progress = true`).
  - `needs_info` - blocked waiting on requester/owner clarification.
  - `resolved` - landed on trunk (carries `commit_sha`) or already satisfied.
  - `declined` - closed without landing (`no_change`, `defective`, or duplicate).

### 3.2 Operation payloads

| Operation | Request payload (`stdin`) | Response payload (`stdout`) |
| :--- | :--- | :--- |
| `capabilities` | `{ "config": object, "actor": string }` | `{ "adapter_name": string, "adapter_version": string, "watch": bool, "list": bool, "get": bool, "update": bool, "file": bool, "threads": bool }` |
| `list` | `{ "config": object, "since_cursor"?: string, "updated_since"?: RFC3339, "limit": int }` | `{ "tickets": ExternalTicket[], "next_cursor"?: string }` |
| `watch` | `{ "config": object, "since_cursor"?: string }` | NDJSON stream of `ticket.adapter.event` envelopes: `{ "event_type": "ticket.opened" \| "ticket.updated" \| "comment.added" \| "ticket.closed" \| "heartbeat", "cursor": string, "external_id"?: string, "comment_id"?: string, "parent_comment_id"?: string, "thread_root_id"?: string, "actor"?: string, "timestamp": RFC3339 }` |
| `get` | `{ "config": object, "external_id": string, "include_comments": bool, "thread_id"?: string }` | `{ "ticket": ExternalTicket, "comments": ExternalComment[] }` |
| `update` | `{ "config": object, "actor": string, "external_id": string, "status"?: canonical_status, "comment"?: string, "reply_to_comment_id"?: string, "add_labels"?: string[], "remove_labels"?: string[], "tillr_item_id"?: string, "commit_sha"?: string, "idempotency_key": string }` | `{ "external_id": string, "url"?: string, "comment_id"?: string, "updated_at": RFC3339, "deduplicated": bool }` |
| `file` | `{ "config": object, "actor": string, "target_project"?: string, "title": string, "body": string, "kind"?: string, "priority"?: string, "labels"?: string[], "context"?: map[string]string, "idempotency_key": string }` | `{ "external_id": string, "project"?: string, "url"?: string, "created_at": RFC3339, "deduplicated": bool }` |

### 3.3 Exit codes, process hygiene, and error handling

Exit codes follow [`tools/tillr/record/exit.go`](../../tools/tillr/record/exit.go) verbatim:

| Exit code | Constant | Meaning | Bridge action |
| :--- | :--- | :--- | :--- |
| `0` | `ExitOK` | Operation succeeded; valid JSON envelope written to `stdout`. | Commit cursor or mark outbox entry `sent`. |
| `1` | `ExitNegative` | Domain rejection (ticket not found, invalid transition, cursor expired). Structured error `{ "code": string, "message": string }` on `stdout`. | For `cursor_expired` on `watch`, trigger explicit one-shot `list` catch-up (see [§4.1](#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4)); for permanent 4xx rejections on outbox, dead-letter immediately without burning retries. |
| `2` | `ExitUsage` | Malformed request JSON or invalid adapter config. | Fail fast; surface configuration fault via `tillr-watch` alert (`bridge-config-fault`). |
| `3` | `ExitIncompatible` | Unsupported `record_version` or unsupported operation. | Fail fast; surface compatibility fault. |
| `4` | `ExitExternal` | Transient tracker outage, network error, rate limit, or expired credential. | Retry with bounded exponential backoff (`5s`, `15s`, `45s`, `135s`, capped at `300s`). |
| `5` | `ExitInternal` | Adapter panic or internal bug. | Retry up to `max_outbox_attempts` (or backoff on `watch`/`list`) and emit `bridge-adapter-fault` alert. |

**Process hygiene:** Every adapter process runs in its own process group (`Setpgid: true`) with `stdin` closed immediately after writing the unary request envelope, `stdout` capped at `4 MiB` for unary ops (NDJSON lines capped at `1 MiB` on `watch`), and `stderr` captured only for diagnostic logs (never parsed as contract). On wall timeout (`timeout_seconds`) or `watch` silence timeout (`watch_silence_timeout_seconds`), `tillr-bridge` sends `SIGTERM` to the process group, waits `5s`, then sends `SIGKILL`.

---

## 4. Closed-loop lifecycle and storage (`D-ETB3`–`D-ETB7`)

### 4.1 Inbound intake, deduplication, and door routing (`D-ETB3`, `D-ETB4`)

**Discovery and cursor durability (`D-ETB3`, *designer's decision; owner may overturn*):**

- On startup, `tillr-bridge` calls `capabilities` for each configured bridge with `mode` in `["inbound", "bidirectional"]`.
- If `capabilities.watch` is `true`, `tillr-bridge` runs a supervised `watch` child process passing `since_cursor` from `external_ticket_cursors`. On normal disconnect or `ExitExternal`, `tillr-bridge` reconnects with exponential backoff (`5s`..`300s`) using the last committed cursor. If `watch` exits `1` (`ExitNegative`) with error code `"cursor_expired"`, `tillr-bridge` runs one explicit `list` pass (using `updated_since` from the cursor's timestamp, or full open-ticket scan if none) to reconcile missed events and refreshes the cursor before restarting `watch`.
- If `capabilities.watch` is `false`, `tillr-bridge` polls `list` every `poll_interval_seconds` (default `60s`), advancing `external_ticket_cursors.cursor` after each page is durably processed.
- **Echo suppression:** Any `watch` event or comment whose `actor` matches the bridge's configured `actor` is ignored as self-generated, preventing comment/status ping-pong loops.

**Three-layer deduplication:**

1. **Exact ticket link dedup:** `external_ticket_links` enforces `UNIQUE(bridge_name, external_id, direction, item_id)` and for `direction = "inbound"` a partial unique index `UNIQUE(bridge_name, external_id) WHERE direction = 'inbound' AND active = 1`. Re-receiving an already-linked ticket never creates a duplicate item.
2. **Intake dedup key:** When filing through `tillr item request`, `tillr-bridge` sets `dedup_key = "bridge:<bridge_name>:<external_id>"`, leveraging `request_words.dedup_key` idempotency. When filing through `tillr item idea`, `idea_intake.words_hash` deduplicates identical payloads.
3. **Already-landed / closed handling:** If a new comment arrives on an inbound ticket whose linked `tillr` item is already `landed`, `tillr-bridge` does **not** re-file the same ticket automatically unless the upstream ticket status transitioned back to `open` (reopened); if reopened after `landed`, `tillr-bridge` marks the previous link `active = 0` and files a new follow-up item referencing the prior `item_id` and landed commit SHA in its words.

**Routing into existing intake doors (`D-ETB4`, *designer's decision; owner may overturn*):**

Inbound tickets enter `tillr` strictly through the existing doors defined in [`tillr-intake-paths.md`](./tillr-intake-paths.md#2-the-doors) - never through hidden item comments and never through bare `tillr item apply`:

| Inbound ticket signal | Target door | Resulting `items.intake_source` | First seat |
| :--- | :--- | :--- | :--- |
| Label `tillr:request`, or `kind` in `["bug", "task", "defect", "fix"]` | `tillr item request` | `request` | `build` (or `design` if paths touch `docs/design/` per [`R-IN6`](./tillr-intake-paths.md#R-IN6)) |
| Label `tillr:idea`, or `kind` in `["idea", "rfc", "proposal", "feature", "design"]` | `tillr item idea` | `idea` | `design` |
| Neither signal matches | Configured `default_door` (`"idea"` by default; `"request"` or `"triage"` optional) | `idea` or `request` | `design` / `build` / `triage` |

When `default_door = "triage"`, `tillr-bridge` dispatches a read-only `triage` seat run through the `tillr-run` CLI boundary (`D-ETB4`, *designer's decision; owner may overturn*) rather than importing `tools/tillr-run/run` in-process or coupling to `tools/tillr-drain`'s `Loop`:

- **No new Go module edge:** `tools/tillr-bridge/go.mod` continues to depend only on `tools/tillr` and `tools/tillr-item`. `tillr-bridge` invokes `tillr-run` as a subprocess (`tillr-run request` followed by `tillr-run exec`), preserving the Unix utility boundary ([`tillr-utility-contracts.md`](./tillr-utility-contracts.md#1-the-ruling)) and matching `ProcessSteps.Run` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go).
- **CLI flags, environment fallback, and binary resolution:** `tillr-bridge sync` and `tillr-bridge watch` accept three triage-dispatch flags:
  - `--policy <path>` (fallback env: `TILLR_POLICY`): backend policy JSON file used when an inbound ticket resolves to `door == "triage"`. Optional when no ticket routes to `"triage"`.
  - `--lane-root <dir>` (fallback env: `TILLR_LANE_ROOT`; default `<filepath.Dir(storePath)>/lanes`): lane root passed to `tillr-run exec --lane-root`.
  - `--run-bin <path>` (fallback env: `TILLR_RUN_BIN`; default resolved via `siblings.Resolve` in [`tools/tillr/siblings/siblings.go`](../../tools/tillr/siblings/siblings.go) against `os.Executable()` and `exec.LookPath("tillr-run")`): path or name of the `tillr-run` executable.
  - When `tillr-drain` supervises `tillr-bridge watch` (`etb4`), `ticketbridge.Options` forwards `--policy` (`LoopConfig.PolicyRef`), `--lane-root` (`LoopConfig.LaneRoot`), and `--run-bin` (`ProcessSteps.RunBin` / `TILLR_RUN_BIN`) whenever non-empty.
- **Policy decoding and backend selection:** The policy JSON is read on each triage dispatch so live policy updates take effect without restarting `tillr-bridge watch`. `tillr-bridge` refuses example policies (`"example": true`) and held policies (`"hold"` non-null) loudly (matching `Policy.RefuseDispatch` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go)). It resolves the backend from `seats["triage"]` (accepting a backend string, a list whose head is the first entry, or a `{"backends": ..., "pick": ...}` object), falling back to `default_backend` if `seats["triage"]` is omitted, and verifies the resolved backend exists in `backends`.
- **Slot isolation, concurrency, turns, and wall timeout:**
  - Triage runs are serialized inside `tillr-bridge` on a dedicated slot `bridge-triage-1` (default concurrency `1`), avoiding collisions with `tillr-drain` build lanes and `alert_triage.go`'s `triage-1..triage-N` alert-triage slots.
  - Each dispatch generates a unique run ID `run-bridge-triage-<bridge>-<sanitized-external-id>-<unix-ms>-<seq>` and derives the base `run.request` envelope via `tillr-run request --policy <policy> --backend <backend> --item bridge:<bridge>:<external_id> --lane <slot> --run <run-id> --seat triage --now <RFC3339-UTC>`.
  - `tillr-bridge` decodes the returned `record.Envelope` (`kind == "run.request"`), patches its payload so `working_dir = "work"`, `access = "read_only"`, `max_turns` is capped at `15` (setting `15` when `0` or `> 15`, preserving smaller positive policy bounds), and `timeout_ms` preserves any positive policy timeout or defaults to `300000` (`5m`) when `0`, then writes the envelope atomically to `<lane-root>/.requests/<run-id>.request.json`.
- **Staging and structured decision handoff:** Before calling `tillr-run exec`, `tillr-bridge` creates `<lane-root>/<slot>/work/` and `<lane-root>/<slot>/scratch/<run-id>/`, writes `<scratch>/ticket.json` (`{ "bridge", "ticket", "comments" }`), and writes `<lane-root>/<slot>/brief.md` (the default brief path resolved by `resolveCommandBrief` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) instructing the read-only `triage` seat to inspect the repository (`TILLR_REPO_ROOT`) and existing items read-only, make no repository or item mutations, write one JSON object to `<scratch>/triage-decision.json` (inside the run's scratch directory, permitted for writes by `installTriageGuard` in [`tools/tillr-run/run/triage_guard.go`](../../tools/tillr-run/run/triage_guard.go)), and end with `RESULT: done`:
  ```json
  {
    "action": "request" | "idea" | "duplicate" | "decline",
    "duplicate_of": "<optional item_id or external_id when action=duplicate>",
    "reason": "<non-empty rationale for duplicate/decline>",
    "title": "<optional title override when action=request>",
    "criteria": ["<optional acceptance criteria when action=request>"]
  }
  ```
- **Execution, process hygiene, and fail-loud error handling:** `tillr-bridge` invokes `tillr-run exec --store <store> --lane-root <lane-root> --input <lane-root>/.requests/<run-id>.request.json --now <RFC3339-UTC>` in its own process group (`Setpgid: true`) with `TILLR_REPO_ROOT=<abs-repo-root>` set in the child environment, enforcing the wall timeout and context cancellation via `SIGTERM` to the process group, `5s` grace, then `SIGKILL` (`tools/tillr/procgroup`). After a zero exit (and terminal `run.record` state `"exited"` with `exit_code == 0` when emitted on stdout), `tillr-bridge` strictly decodes `<scratch>/triage-decision.json`, validates `action` is in `{"request", "idea", "duplicate", "decline"}` (and `reason` is non-empty for `"duplicate"`/`"decline"`), and settles that decision deterministically. Missing `--policy`/`TILLR_POLICY` when `door == "triage"`, an example/held/invalid policy, a non-zero `tillr-run` exit or timeout, or a missing/malformed `triage-decision.json` returns an explicit error naming the run ID and cause - never silently falling back to `"idea"` or `"request"`.

**Atomic intake + upstream `triaged` mark:**

In a single SQLite transaction, `tillr-bridge`:
1. Fetches the full ticket and comments via `get`, composing the verbatim request/idea words (header with bridge name, external ID, URL, reporter, plus ticket body and relevant thread context - capped at `256 KiB` to match `tillr item request` / `tillr item idea` limits, truncating oldest non-root comments with an explicit notice if exceeded).
2. Creates the `tillr` item via the chosen door (`FileRequest` or `IdeaWithDenyList`).
3. Inserts the `external_ticket_links` row (`direction = "inbound"`, `active = 1`, recording `thread_id` if rooted at a comment thread).
4. Enqueues an `external_ticket_outbox` row (`operation = "update"`, `status = "triaged"`, `tillr_item_id = <item_id>` for internal envelope lineage only, plain-English `comment = "Triaged into tillr (<door>)."` carrying **no** internal `tillr` ID, and `idempotency_key = "tillr:triage:<digest32>"` where `<digest32> = hex(sha256("triage\x00" + bridge + "\x00" + external_id + "\x00" + link_id))[:32]` per [`D-ETB14`](#D-ETB14)).

### 4.2 Outbound lifecycle sync (`D-ETB5`, `D-ETB14`)

Under **`D-ETB5`** (*designer's decision; owner may overturn*), `tillr-drain` writes `external_ticket_outbox` rows in the same SQLite transaction as the item state change for every active `inbound` link on that item. `tillr-drain` never blocks its scheduling pass on external network calls; `tillr-bridge` drains the outbox asynchronously.

Under **`D-ETB14`** (*designer's decision implementing the 2026-12-23 filed request; the owner may overturn this*), outbound tracker comments and outbound `idempotency_key` strings **must never contain internal `tillr` identifiers** (`(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`). External trackers receive plain-English status and landed commit SHAs (`landings.trunk_after`) only; item-to-ticket lineage lives strictly in `.tillr/state.db` (`external_ticket_links`). Because `link_id` values in `external_ticket_links` already embed `item_id` (for example `lnk-<bridge>-<external_id>-<item_id>` in `(*Engine).ingestTicket` in [`tools/tillr-bridge/intake/store_ops.go`](../../tools/tillr-bridge/intake/store_ops.go)) and admitted `bridge` names (`[a-z0-9-]+`), `external_id` values, comment IDs, `hold_key` values, or close `reason` text may themselves match an internal-ID prefix (for example `item-example`), every outbound `idempotency_key` uses the fixed shape `tillr:<action>:<digest32>`, where `<action>` is a closed literal from `{triage, triage-route, in-progress, needs-info, resolved, wontfix, upstream}` and `<digest32>` is the first 32 lowercase hex characters (`[0-9a-f]{32}`) of `sha256` over the NUL-delimited (`\x00`) canonical input tuple (`""` for `link_id` when unlinked, as in `settleNoItemTriage` in [`tools/tillr-bridge/intake/triage_store.go`](../../tools/tillr-bridge/intake/triage_store.go)). Because `<action>` is from that fixed set and `<digest32>` contains only `[0-9a-f]` with no hyphens, no admitted bridge name, external ID, link ID, or suffix can ever produce a key matching the guard. This keeps keys distinct per link (satisfying [`D-ETB11`](#D-ETB11) for items with multiple active links) and works with existing `external_ticket_links` rows without a store migration. The `tillr_item_id` field on `contract.UpdateRequest` stays internal to the wire envelope and is never forwarded into external tracker comments or CLI arguments.

| `tillr` lifecycle event | Canonical upstream `status` | Payload details | Idempotency key (`<digest32>` = `hex(sha256(NUL-delimited tuple))[:32]`) |
| :--- | :--- | :--- | :--- |
| Item created from inbound ticket (`store_ops.go`) | `triaged` | Plain-English intake door summary comment (`"Triaged into tillr (<door>)."` — no internal `item_id`); `tillr_item_id` stays internal to the envelope | `tillr:triage:<digest32>` over `("triage", bridge, external_id, link_id)` |
| Route-specific triage settlement (`triage_store.go`) | Per `ProjectTransition` | Plain-English route reason/question (omitting internal `tillr` IDs from `canonical_ref` comments) | `tillr:triage-route:<digest32>` over `("triage-route", bridge, external_id, link_id, strconv.Itoa(route_version))` |
| First worker run dispatched (only if `sync_in_progress = true`) | `in_progress` | Status transition only (no comment spam) | `tillr:in-progress:<digest32>` over `("in-progress", bridge, external_id, link_id, "dispatch")` |
| `needs_info` reply resumes work (`store_ops.go`) | `in_progress` | Status transition and `reply_to_comment_id` only (no comment spam) | `tillr:in-progress:<digest32>` over `("in-progress", bridge, external_id, link_id, comment_id_or_ts)` |
| Item enters `StateBlocked` waiting on owner/requester (`ObstacleOwner`, `ObstacleAccess`, or open question on linked design) | `needs_info` | Comment quoting the concrete question and options (`"Needs info:\n\n<cleaned>"`, stripped of internal worktree/scratch paths and internal `tillr` IDs) | `tillr:needs-info:<digest32>` over `("needs-info", bridge, external_id, link_id, hold_key)` |
| Item reaches `StateLanded` (`landWithActions` / `completeItem`) or `resolved-elsewhere` | `resolved` | `commit_sha = landings.trunk_after` (or external origin commit SHA), concise landing summary comment naming only the commit SHA | `tillr:resolved:<digest32>` over `("resolved", bridge, external_id, link_id, commit_sha)` |
| Item closed without landing (`item.Close`: `no_change`, `defective`, duplicate) | `wontfix` (pre-cutover `declined` normalized in `outbox.go`) | Plain-English close reason (stripped of internal `tillr` IDs) | `tillr:wontfix:<digest32>` over `("wontfix", bridge, external_id, link_id, strings.TrimSpace(reason))` |

**Fail-closed outbound guard (`D-ETB14`):**

- **Producer updates:** All five production outbox-enqueueing sites (`(*Engine).ingestTicket` and `(*Engine).ingestNeedsInfoReply` in `tools/tillr-bridge/intake/store_ops.go`, `enqueueTriageUpdate` in `tools/tillr-bridge/intake/triage_store.go`, `enqueueWontfixOnClose` and `enqueueResolvedRows` in `tools/tillr-item/item/lifecycle.go`, and `EnqueueInProgress`, `EnqueueNeedsInfo`, `EnqueueResolved`, `EnqueueWontfix` in `tools/tillr-drain/internal/ticketbridge/bridge.go`) emit `tillr:<action>:<digest32>` idempotency keys and plain-English comments free of internal `tillr` IDs.
- **Projection guard:** `ProjectTransition` in [`tools/tillr-bridge/intake/transitions.go`](../../tools/tillr-bridge/intake/transitions.go) (the only `transitions.go` under `tools/tillr-bridge/`; `ls tools/tillr-bridge/adapters/flapboard/` lists only `main.go` and `flapboard_test.go`) refuses any projected `Comment` matching `(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`.
- **Adapter boundary guard:** `run` in [`tools/tillr-bridge/adapters/flapboard/main.go`](../../tools/tillr-bridge/adapters/flapboard/main.go) validates `r.Comment` and `r.IdempotencyKey` at the start of `case "update":` (before invoking any `flapboard update` or `flapboard comment` CLI command so a rejected comment cannot leave a half-applied status change) and validates `r.Title`, `r.Body`, and `r.IdempotencyKey` at the start of `case "file":`. Any match against `(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)` is rejected fail-closed without invoking `flapboard`, emitting a structured `ticket.adapter.error` (`code: "internal_id_forbidden"`) on `stdout` and exiting `contract.ExitNegative` (`1`) so `(*Drainer).handleFailure` in `tools/tillr-bridge/outbox/outbox.go` dead-letters the row immediately and emits `bridge-outbox-stalled` rather than retrying a permanent violation.

**Rejected alternatives for `D-ETB14`:** *Interpolating raw `link_id`, `bridge`, or `external_id` into `idempotency_key`* (rejected because `link_id` embeds `item_id`, and an admitted `bridge` name or `external_id` such as `item-example` would still match the outbound guard and dead-letter valid tickets); *silently redacting internal IDs inside the Flapboard adapter* (rejected under the no-silent-fallbacks ruling — hiding a producer bug inside the adapter masks leaks instead of failing closed and surfacing the defect); *exiting `ExitExternal` (`4`) on guard rejection* (rejected because `ExitExternal` triggers transient backoff retries on an immutable payload instead of immediate `ExitNegative` dead-lettering).

**Closing the `needs_info` loop:** When a linked item is held in `needs_info` and a non-self comment arrives on the upstream ticket via `watch` or `list`, `tillr-bridge` records the requester's reply as an addendum/context update on the item (using the existing in-place item edit / amendment path), clears the `needs_info` wait, and - if `sync_in_progress = true` - enqueues `status = "in_progress"`.

**Concurrency and ordering:** Outbox delivery is serialized **per `(bridge_name, external_id)`** in `created_at` / `outbox_id` order so a `triaged` update can never overtake a fast `resolved` update for the same ticket. Different tickets deliver concurrently up to a bounded worker pool (default `4`). If an entry reaches `max_outbox_attempts` (default `10`) on `ExitExternal`/`ExitInternal`, it transitions to `state = 'dead'` and emits a `tillr-watch` alert (`bridge-outbox-stalled`) naming the `outbox_id`, `item_id`, and `last_error`.

### 4.3 Generic external-link lineage in `tillr-item` and Observatory (`D-ETB6`)

Under **`D-ETB6`** (*designer's decision; owner may overturn*), three generic tables are registered in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) with zero tracker-specific columns:

```sql
CREATE TABLE IF NOT EXISTS external_ticket_links (
  link_id           TEXT PRIMARY KEY,
  item_id           TEXT NOT NULL REFERENCES items(item_id),
  bridge_name       TEXT NOT NULL,
  direction         TEXT NOT NULL, -- 'inbound' | 'outbound'
  external_id       TEXT NOT NULL,
  external_url      TEXT NOT NULL DEFAULT '',
  external_project  TEXT NOT NULL DEFAULT '',
  external_status   TEXT NOT NULL DEFAULT '',
  thread_id         TEXT NOT NULL DEFAULT '',
  reply_to_id       TEXT NOT NULL DEFAULT '',
  active            INTEGER NOT NULL DEFAULT 1,
  last_seen_cursor  TEXT NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS external_ticket_links_item ON external_ticket_links (item_id);
CREATE UNIQUE INDEX IF NOT EXISTS external_ticket_links_inbound_active
  ON external_ticket_links (bridge_name, external_id)
  WHERE direction = 'inbound' AND active = 1;

CREATE TABLE IF NOT EXISTS external_ticket_cursors (
  bridge_name           TEXT PRIMARY KEY,
  cursor                TEXT NOT NULL DEFAULT '',
  updated_at            INTEGER NOT NULL,
  last_error            TEXT NOT NULL DEFAULT '',
  consecutive_failures  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS external_ticket_outbox (
  outbox_id        INTEGER PRIMARY KEY AUTOINCREMENT,
  link_id          TEXT NOT NULL DEFAULT '',
  item_id          TEXT NOT NULL DEFAULT '',
  bridge_name      TEXT NOT NULL,
  external_id      TEXT NOT NULL DEFAULT '',
  operation        TEXT NOT NULL, -- 'update' | 'file'
  payload_json     TEXT NOT NULL,
  idempotency_key  TEXT NOT NULL UNIQUE,
  state            TEXT NOT NULL DEFAULT 'pending', -- 'pending' | 'sent' | 'dead'
  attempts         INTEGER NOT NULL DEFAULT 0,
  next_attempt_at  INTEGER NOT NULL DEFAULT 0,
  last_error       TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  sent_at          INTEGER
);
CREATE INDEX IF NOT EXISTS external_ticket_outbox_ready
  ON external_ticket_outbox (state, next_attempt_at, outbox_id);
```

**Visibility across CLI and [Observatory](../reference/observatory-redesign.md) (`tillr-view`'s read-only operator UI):**

- **`tillr item show <id>`** ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) includes `external_links` in its structured JSON output and prints one readable line per link (`<direction> <bridge_name> <external_id> [<external_status>] <external_url>`).
- **Observatory API** (`GET /api/v1/items/{id}` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go)) projects `external_links` alongside `linked_alerts` and `amendments`.
- **Observatory UI** ([`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx)) renders an **External tickets** section displaying direction (`inbound` / `outbound`), bridge name, external ID, last known external status, and a clickable `target="_blank"` link whenever `external_url` has an `http://` or `https://` scheme (ignoring unsafe schemes).
- **Existing rows:** Stores existing on the day this ships have zero rows in the three new tables and require no backfill.

### 4.4 Outbound upstream ticket filing (`D-ETB7`)

Under **`D-ETB7`** (*designer's decision; owner may overturn*), `tillr-watch`, the `triage` seat, and lane workers can file tickets against *other* projects (for example, `tillr` filing a bug against `vantage` or `flapboard` when a tool defect blocks work) through the same adapter contract - without ever running tracker CLIs directly from a lane or mutating SQLite from a worker:

1. **Worker / `triage` declaration:** Workers and the `triage` seat emit an optional `upstream_ticket` block inside [`surface_work`](../reference/tillr-worker-outside-work.md#12-transport-across-suspending-tools-and-footer-harnesses) (the mid-run suspending worker tool for surfacing outside work, with `mode: "continue"` or `mode: "block"`) or [`outside_work`](../reference/tillr-worker-outside-work.md#11-structured-entry-shape-outsideworkentry) (the run-end outside-work list on `land` and `no_change`):
   ```json
   {
     "bridge": "flapboard",
     "target_project": "vantage",
     "title": "vantage-check panics on empty depends-on list",
     "body": "Repro command and stderr excerpt...",
     "kind": "bug",
     "priority": "normal",
     "cause_key": "vantage-empty-depends-on"
   }
   ```
2. **Drain validation and deduplication:** `tillr-drain` checks that `bridge` exists in the merged bridge list (`.tillr.toml` followed by `.tillr/local.toml`, [§2.1](#21-machine-local-activation-in-tillrlocaltoml-d-etb10)) with `mode` in `["outbound", "bidirectional"]` and that `target_project` is listed in `allow_outbound_projects` (or `"*"`). If disallowed, `tillr-drain` rejects the filing request and records a structured refusal rather than silently dropping it. Otherwise `tillr-drain` computes `idempotency_key = "tillr:upstream:<digest32>"` (where `<digest32> = hex(sha256("upstream\x00" + bridge + "\x00" + target_project + "\x00" + (cause_key || title)))[:32]`, per [`D-ETB14`](#D-ETB14)) and inserts an `external_ticket_outbox` row (`operation = "file"`). Because `idempotency_key` is `UNIQUE`, repeated hits on the same upstream bug across lanes deduplicate cleanly.
3. **Delivery and lineage:** When `tillr-bridge` executes `file` and receives `{ external_id, url }`, it inserts an `external_ticket_links` row (`direction = "outbound"`) attached to the originating `item_id`. If the worker requested `mode: "block"`, `tillr-drain` holds the originating item on an outside condition ([`tillr-outside-condition-holds.md`](./tillr-outside-condition-holds.md)) referencing `<bridge>:<external_id>` so the item stays visibly parked until the upstream ticket resolves.
4. **CLI face for watch/operator use:** `tillr-bridge file --bridge <name> --project <slug> --title ... [--item <id>] [--cause-key <k>]` uses the exact same outbox/dedup path.

### 4.5 Manual ticket linking and harness enforcement are four separate parts (`D-ETB11`)

A request the owner filed on 2026-12-19 begins:

> Owner ruling (2026-12-19): an agent must never close a tillr item linked to an external ticket (such as a Flapboard ticket) and then ask the user "Do you want me to also resolve the ticket?". Just like the whale check-in and active-steering hooks, external ticket linking and lifecycle transitions must be enforced mechanically.

It then asks for two things that can each ship without the other: a way to link manually filed items to external tickets (`--external-ref <bridge>:<id>` or detection of configured ticket IDs on `tillr-item request`, `tillr-item idea` and `tillr-item link`), and harness hooks in `yolo-packs/tillr` for Pi and Claude Code that stop an agent ending its turn while a linked ticket is unlinked or not yet moved to the item's new state.

Under **`D-ETB11`** (*designer's decision; the owner may overturn it*), that request is divided into four parts, each designed and built as its own item:

1. **Manual linking.** Add repeatable `--external-ref <bridge>:<id>` to `tillr-item request` and `tillr-item idea`, add a `tillr-item link` face, and add opt-in detection of configured ticket IDs in an item's title and body, so manually filed items get active `inbound` rows in `external_ticket_links` and the existing enqueue paths send `resolved` (with the landed commit SHA) and `declined` updates for them, plus `in_progress` updates on bridges with `sync_in_progress = true`. Every enqueue path's idempotency key must identify the link, so no link's update is dropped (see the key facts below).
2. **A harness-neutral check (deferred by [`D-ETB13`](#D-ETB13)).** One `tillr-bridge` command that inspects `external_ticket_links`, `external_ticket_outbox` and ticket IDs in recently closed items, links or flushes where it can, and exits non-zero naming whatever is still unlinked or not yet transitioned. It must cover all three triggers the request names: an item the agent closed or landed, an item the agent moved to another lifecycle state (including `in-progress`, which is not a closed item), and ticket IDs referenced in the agent's finished work, whatever the state or age of the item they belong to. The check accepts those references and the turn's touched items as input; it does not find them in a harness transcript itself. It follows part 1.
3. **The Claude Code hook (deferred by [`D-ETB13`](#D-ETB13)).** A `PostToolUse` and `Stop` hook shipped persistently through `yolo-packs/tillr` that runs the check and refuses to let the turn end while the check reports a violation. The hook owns collecting the ticket references in the turn's finished work and the items the agent closed or transitioned during the turn, from what Claude Code gives it, and passing both to the check. It follows part 2.
4. **The Pi hook (deferred by [`D-ETB13`](#D-ETB13)).** A Pi extension, also shipped through `yolo-packs/tillr`, that runs the check and keeps the turn from ending while the check reports a violation. The extension owns collecting the ticket references in the turn's finished work and the items the agent closed or transitioned during the turn, from what Pi gives it, and passing both to the check. It follows part 2.

The request leaves two choices to the builder: "link it or block turn completion until linked", and "either flush the bridge outbox automatically or block the agent from ending its turn". Part 2's designer picks between them and records the pick as a designer's decision. Neither is an owner question, because the request already accepts both.

**Why prose-based blocking was never settled (background to `D-ETB13`).** Structured enforcement cases are clear from [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go): a closed or landed item whose saved fields (`items.title`, `items.close_reason`, `items.lifecycle_reason`, `request_words.words`, or preserved `idea_intake.intake_path`) name an unlinked configured ticket ID, or an active link missing a `state = 'sent'` row in `external_ticket_outbox` for its item's lifecycle transition (`in_progress` when `sync_in_progress = true`, `resolved`, or `declined`). Retained tool output cannot be rewritten by the agent, so an unlinked ticket appearing only in tool output cannot safely be made a hard turn-end block.

One case sits outside structured fields: a configured external ticket ID that has no active row in `external_ticket_links`, does not appear in any closed item's saved fields, and appears **only** in the agent's final assistant message. Consider three concrete turns on a configured `flapboard` bridge with an unlinked ticket `flapboard:X`:

- **Closed item tied to a ticket only in final prose:** The agent closes `item-A` with a generic close reason (no ticket ID in saved item fields) and writes `"Closed item-A for flapboard:X."`
- **Closed internal item plus an unrelated prose mention:** The agent closes internal-only `item-A` (no ticket ID in saved fields) and writes `"Closed item-A. Separately, flapboard:X is an unrelated ticket and has no tillr item."`
- **Finished work naming a ticket without touching any tillr item:** The agent closes no item and writes `"Resolved flapboard:X."`

The first two turns carry the exact same structured tokens (one newly closed item with no saved ticket reference, and one unlinked configured ticket ID in the final message) and differ only in prose semantics. Across multiple design iterations on 2026-12-20, every deterministic rule over free prose (item-set membership, per-item link coverage, same-sentence item-ID co-occurrence, required explicit pairings) either let a wrong turn pass (such as `"Closed item-A. It resolves flapboard:X."`) or blocked a truthful turn. Choosing whether to err toward false blocks, false passes, or a sentence-level heuristic was a product policy call, and the owner has now made it (below).

**Owner ruling, 2026-12-21 (`D-ETB13`; answers the former [`OQ-ETB1`](#OQ-ETB1)).** No hook may reject a tool use or stop a turn from ending over ticket linking. The most the owner would accept is an advisory follow-up prompt (for example, "link this to a ticket if it has one"), and even that may be too much. The intended mechanism is guidelines for linking tickets when tickets or items are created, so that linking mostly just happens, plus Part 1 manual linking. The owner wants to wait and see where linking goes wrong before building enforcement.

Consequences: Parts 2, 3 and 4 above are **deferred**, not scheduled. If they are revisited, start from an advisory form, and treat these risks as the reasons the owner is wary of blocking: a false block costs a regenerated model turn (possibly with a cold prompt cache), a false pass leaves the external ticket open, and a violation the agent cannot clear (for example an outbox that cannot flush because the bridge is down) can loop. Part 1 and companion tasks `etb1`-`etb8` are unaffected.


**Why the umbrella request awaits an operator split.** Checked on `c23300c0062f` (2026-12-20): in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), `settleFiledRequestConflictNoCommit` returns `(laneOutcome{}, false)` on `amendmentSettleSplit` whenever `decision.Workflow.Name == "conflict-answer"`, and `recordBlockAnswerThen` discards `splitRaw` when reading rewrite answer files on a landed conflict-answer commit. A `conflict-answer@v1` design run therefore cannot file `split-statement.json` children itself; splitting the umbrella request into the four `D-ETB11` items requires operator action (such as `tillr-drain split`, or closing the umbrella item and filing the four items) or a separate drain fix.

What the tree holds today, checked on 2026-12-20:

- `tillr-item` has no `link` face. The face switch in `Run` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) has `case "idea":` and `case "request":` but no `link` case.
- The `request` and `idea` faces write no link rows. `rg -l external_ticket_links -g '*.go' -g '!*_test.go' tools` lists five files, none under `tools/tillr-item/internal/cli`: `tools/tillr-bridge/outbox/outbox.go`, `tools/tillr-bridge/intake/store_ops.go`, `tools/tillr-item/schema/schema.go`, `tools/tillr-item/item/lifecycle.go` and `tools/tillr-drain/internal/ticketbridge/bridge.go`.
- Items that already have an active `inbound` link get outbox updates on transitions: `enqueueDeclinedOnClose`, `enqueueResolvedOnLanded` and `enqueueResolvedOnCommit` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), and `EnqueueInProgress` in [`tools/tillr-drain/internal/ticketbridge/bridge.go`](../../tools/tillr-drain/internal/ticketbridge/bridge.go).
- Those keys carry no link identity. `enqueueDeclinedOnClose` builds `fmt.Sprintf("tillr:declined:%s:%d", itemID, nowUnix)` and `enqueueResolvedRows` builds `fmt.Sprintf("tillr:resolved:%s:%s", itemID, idemSuffix)` once per link. `insertTicketOutboxUpdate` inserts with `ON CONFLICT(idempotency_key) DO NOTHING` against the `UNIQUE` `idempotency_key` in `ExternalTicketsDDL`. An item with two active links therefore gets one `declined` or `resolved` row, not two.
- The `in_progress` key has the same gap across bridges. `EnqueueInProgress` enqueues only for links whose bridge sets `sync_in_progress = true`, and builds `fmt.Sprintf("tillr:in-progress:%s:%s", itemID, l.ExternalID)`, with no bridge name. `enqueueOutbox` in the same file inserts with `ON CONFLICT(idempotency_key) DO NOTHING`. One item linked to the same external ID on two bridges that both enable `sync_in_progress` therefore gets one `in_progress` row, not two.
- Part 1 makes several links on one item likely, so every lifecycle key (`triaged`, `triage-route`, `in_progress`, `needs_info`, `resolved`, `wontfix`) must be distinct per link via `tillr:<action>:<digest32>` (32 lowercase hex characters of `sha256` over the NUL-delimited `(action, bridge, external_id, link_id [, suffix])` tuple) without interpolating raw `item_id`, `link_id`, `bridge`, or `external_id` ([`D-ETB14`](#D-ETB14)).
- The `--external-ref <bridge>:<id>` repeatable flag on `tillr-item request` (`tools/tillr-item/internal/cli/request.go`) and `tillr-item idea` (`tools/tillr-item/internal/cli/idea.go`) validates `<bridge>` (`[a-z0-9-]+`) and non-empty `<id>` and inserts an active `inbound` row into `external_ticket_links` inside the same `WriteTx` as `item.FileRequest` / `item.IdeaWithDenyList` (idempotent when replaying the same `(bridge, external_id, item_id)` link, rejecting when an active inbound link for `(bridge, external_id)` already belongs to a different item). `tillr-item link` and opt-in prose ID detection remain separate later slices of Part 1.
- `external_ticket_outbox` has no status column. The upstream status sits in `payload_json`, and the `state` column holds delivery state (`pending`, `sent` or `dead`).

**Why split rather than design it all here.** Between 2026-12-19 and 2026-12-20, ten design rounds tried to specify all four parts in this section. Every round's conflict check found new contradictions with the tree. They spread across the link key scheme, the outbox key scheme, the hook's item window, Pi's turn lifecycle and Claude Code hook registration. A part that ships alone can be designed, checked and built against a smaller surface. None of those rounds' text is kept here; each part's designer starts from the tree.

---

## 5. Reference adapter: Flapboard (`D-ETB8`)

Under **`D-ETB8`** (*designer's decision from operator request; the owner may overturn this*), `tools/tillr-bridge/adapters/flapboard/` implements `tillr-bridge-flapboard` as the first reference adapter, proving every operation of [§3](#3-the-clijson-adapter-contract-d-etb2) against the installed `flapboard` CLI (`flapboard --json`, `flapboard watch --json`, `--as project:<slug>/agent`) with zero Flapboard code in `tillr-item`, `tillr-drain`, or `tillr-view`.

**Rejected alternatives:**
- *Calling Flapboard's HTTP/SSE API directly from Go:* rejected because reimplementing Flapboard's HTTP auth, SSE reconnection, cursor catch-up, and idempotency headers inside `tillr-bridge-flapboard` duplicates logic already maintained in the `flapboard` CLI and risks silent wire drift.
- *Importing Flapboard's internal Go packages into `tillr-bridge`:* rejected because it introduces a cross-repo Go module coupling and violates the standalone-CLI boundary that proves the contract works for any external tool.

### 5.1 Configuration and actor identity

```toml
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]
mode = "bidirectional"
actor = "project:tillr/agent"
env_refs = ["FLAPBOARD_URL", "FLAPBOARD_TOKEN"]
allow_outbound_projects = ["vantage", "flapboard"]

[tickets.bridge.config]
project = "tillr"
inbound_statuses = ["open"]
```

- Every mutating `flapboard` invocation passes `--as <actor>` (e.g. `--as project:tillr/agent`).
- `FLAPBOARD_URL` and `FLAPBOARD_TOKEN` are inherited solely through `env_refs` and never appear on argv or in logs.

### 5.2 Operation mapping onto `flapboard` CLI

| Bridge operation | `flapboard` CLI invocation | Translation details |
| :--- | :--- | :--- |
| `capabilities` | `flapboard version` | Verifies binary availability and returns `{"watch": true, "list": true, "get": true, "update": true, "file": true, "threads": true}`. |
| `list` | `flapboard list --project <project> [--status <s> ...] [--updated-since <ts>] [--limit <n>] --json` | Normalizes ticket JSON array to `ExternalTicket[]`; sets `next_cursor` from the highest ticket cursor/timestamp. |
| `watch` | `flapboard watch --project <project> [--since <cursor>] --json` | Streams live SSE NDJSON events (`<epoch>:<seq>` cursors) directly into `ticket.adapter.event` envelopes. On hub disconnect, exits `4` (`ExitExternal`) so `tillr-bridge` backs off and reconnects with `--since <last_seen_cursor>` for gapless catch-up; if Flapboard rejects the cursor as expired, exits `1` (`ExitNegative`, `code: "cursor_expired"`) to trigger explicit `list` catch-up. |
| `get` | `flapboard show <external_id> --comments [--thread <thread_id>] --json` | Extracts the ticket body and full branching comment tree, mapping each comment's parent link to `parent_comment_id` and root comment to `thread_root_id`. |
| `update` | `flapboard update <external_id> --status <mapped> --as <actor> --json` and (when `comment` is non-empty) `flapboard comment <external_id> --as <actor> --idempotency-key <key> [--reply-to <reply_to_comment_id>] --body-file - --json` | Enforces the fail-closed [`D-ETB14`](#D-ETB14) guard on `comment` and `idempotency_key` before invoking any `flapboard` subprocess (exiting `ExitNegative` / `1` with `code: "internal_id_forbidden"` on match). Maps canonical bridge statuses (`triaged` -> `triaged`, `in_progress` -> `in_progress`, `needs_info` -> `needs_info`, `resolved` -> `resolved`, `wontfix` -> `wontfix`, overridable via `[tickets.bridge.config.status_map]`). Passes comment Markdown on stdin (`--body-file -`) to avoid argv length and quoting bugs. When `reply_to_comment_id` is set, `--reply-to` keeps `tillr`'s status/question/resolution replies attached to the exact branching thread. |
| `file` | `flapboard file --project <target_project> --title <title> [--kind <k>] [--priority <p>] [--label <l> ...] [--context k=v ...] --as <actor> --idempotency-key <key> --body-file - --json` | Enforces the fail-closed [`D-ETB14`](#D-ETB14) guard on `title`, `body`, and `idempotency_key` before invoking `flapboard` (exiting `ExitNegative` / `1` on match). Passes ticket Markdown body via `--body-file -` and forwards `idempotency_key` to Flapboard's `--idempotency-key` header so retries never create duplicate tickets. |

### 5.3 Branching thread reply rule

Flapboard supports branching comment threads (`--reply-to <cid>` and `show --thread <cid>`). When an inbound ticket is triaged or a `needs_info` question is posted, `tillr-bridge` records the root/last comment ID in `external_ticket_links.reply_to_id`:

- Initial `triaged` comment is posted at the top level (no `--reply-to`), and its returned `comment_id` is saved in `reply_to_id` if no prior thread existed.
- When a `needs_info` question is posted, its returned `comment_id` is saved in `reply_to_id`; when the requester replies under that branch, `tillr-bridge` captures the requester's `comment_id` so subsequent follow-ups or the final `resolved` comment reply directly on that branch (`--reply-to <cid>`).
- Trackers whose `capabilities.threads` is `false` (for example, flat GitHub Issues comments) simply ignore `reply_to_comment_id` and post flat comments.

---

## 6. Proof of generality: plugging in GitHub Issues, Linear, or Jira (`D-ETB9`)

Under **`D-ETB9`** (*designer's decision; owner may overturn*), no core code changes are needed to add another tracker. Each tracker implements only the 6-operation CLI/JSON contract:

| Tracker | Transport (`capabilities.watch`) | Status mapping example | Auth via `env_refs` |
| :--- | :--- | :--- | :--- |
| **Flapboard** (reference) | `true` (`flapboard watch --json` SSE + cursor catch-up) | Native statuses (`triaged`, `in_progress`, `needs_info`, `resolved`, `wontfix`) | `FLAPBOARD_URL`, `FLAPBOARD_TOKEN` |
| **GitHub Issues** | `false` (poll `gh issue list --json` every `60s`) | `open` + labels `tillr:triaged` / `needs-info`; `closed` (completed / not planned) | `GH_TOKEN` |
| **Linear** | `false` (GraphQL poll via `updatedAt`) | Configured team workflow state IDs in `[tickets.bridge.config.state_map]` | `LINEAR_API_KEY` |
| **Jira** | `false` (JQL poll via `updated >=`) | Configured Jira transition names in `[tickets.bridge.config.transition_map]` | `JIRA_BASE_URL`, `JIRA_EMAIL`, `JIRA_API_TOKEN` |

**Contract conformance test suite:** `tools/tillr-bridge` ships a reusable contract test harness (`tillr-bridge test-adapter --adapter <cmd>`) plus golden JSON fixtures (`record_version: 1`) covering all 6 operations, idempotency replay, `cursor_expired` recovery, and exit codes `0`–`5`, pinning both sides of the boundary per [`tillr-utility-contracts.md`](./tillr-utility-contracts.md#1-the-ruling).

---

## 7. What done looks like

An operator can verify the built system end-to-end without reading code:

1. `tillr-bridge doctor` reports green connectivity, capabilities, and config validation for every `[[tickets.bridge]]` entry in `.tillr.toml` and `.tillr/local.toml`.
2. Filing an open ticket in Flapboard (`flapboard file --project tillr --kind bug ...`) causes `tillr-bridge` to create one deduplicated `tillr` item (routed to `request` or `idea`), record an `inbound` row in `external_ticket_links`, and mark the Flapboard ticket `triaged` with a plain-English intake summary (never exposing internal `tillr` IDs per [`D-ETB14`](#D-ETB14)) - with zero whale or human intervention.
3. `tillr item show <id>` and the Observatory Item page display the external link (bridge name, direction, external ID, status, clickable URL) with zero Flapboard-specific code in `tools/tillr-item`, `tools/tillr-drain`, or `tools/tillr-view`.
4. When the linked item blocks on a requester question, Flapboard receives a `needs_info` status update and question comment; when a human replies on that thread, the item unblocks.
5. When the linked item lands on trunk, Flapboard automatically transitions to `resolved` with a comment naming the landed commit SHA (`trunk_after`).
6. Calling `tillr-bridge file` (or settling a worker `upstream_ticket` for an allowlisted project) creates one idempotent outbound ticket and records an `outbound` link on the originating item.

---

## 8. How this lands

Work is staged into eight small, testable slices in [`external-ticket-bridge-plan.md`](./external-ticket-bridge-plan.md). Slices `etb1`–`etb6` implement the 2026-12-07 design; `etb7` and `etb8` were added on 2026-12-20 for the filed request behind [`D-ETB10`](#D-ETB10). Build status verified on `HEAD` (`2946ab608507`, 2026-12-21):

1. **`etb1` - Settings and generic SQLite schema *(Built: `63b15cbb`)*:** Add `[[tickets.bridge]]` to `tools/tillr/settings` and the three generic tables (`external_ticket_links`, `external_ticket_cursors`, `external_ticket_outbox`) to `tools/tillr-item/schema`.
2. **`etb2` - Adapter wire contract, `tools/tillr-bridge` core, and conformance harness *(Built: `7955892c`, `9c4db2e8`, `cb53ee01`, `a044acaf`)*:** Implement `ticket.adapter.*` envelopes, subprocess supervisor, fake adapter, and `tillr-bridge doctor` / contract tests.
3. **`etb3` - Inbound intake engine *(Partly built: core intake/routing in `9139e3b6`, `08fb84c8`, `73fedb15`; 2026-12-16 `D-ETB4` subprocess `TriageRunner` remaining)*:** Implement `watch` + `list` cursor loop, echo suppression, 3-layer deduplication, `request` vs. `idea` door routing, atomic link creation, and `triaged` outbox enqueue; the 2026-12-16 [`D-ETB4`](#D-ETB4) subprocess `tillr-run` `TriageRunner` (`--policy`, `--lane-root`, `--run-bin`, slot `bridge-triage-1`, `<scratch>/triage-decision.json`) remains unbuilt.
4. **`etb4` - Outbound lifecycle sync and `tillr-drain` integration *(Partly built: lifecycle sync/supervision in `f6809e38`, `ab91e0f4`, `66783b01`; `D-ETB4` flag forwarding remaining)*:** Wire `internal/ticketbridge` in `tools/tillr-drain` to enqueue `in_progress`, `needs_info`, `resolved` (+ `trunk_after` SHA), and `declined` updates, drain the outbox with backoff/dead-letter alerts, and handle `needs_info` replies; forwarding `--policy`/`--lane-root`/`--run-bin` through `ticketbridge.Options` for the 2026-12-16 [`D-ETB4`](#D-ETB4) amendment remains unbuilt.
5. **`etb5` - Outbound upstream filing and Observatory/`tillr item show` lineage *(Remaining)*:** Surface `external_links` in `tillr item show` (`tools/tillr-item/item/show.go`), `tillr-view` API (`tools/tillr-view/serve.go`), and Observatory `ItemDetailPane.tsx` (`tools/tillr-view/web/src/components/ItemDetailPane.tsx`); add the `tillr-bridge file` subcommand (`tools/tillr-bridge/main.go`); and wire `tillr-drain` settlement of worker/`triage` `upstream_ticket` declarations (`allow_outbound_projects` validation, `outbound` link creation, and outside-condition holds on `mode: "block"`).
6. **`etb6` - Flapboard reference adapter (`tillr-bridge-flapboard`) *(Built: `63348f30`, `564c3edb`, `d1d6095e`)*:** Implement and contract-test the Flapboard adapter (`--json`, `watch --json` SSE/catch-up, `--as project:<slug>/agent`, branching `--reply-to` threads) and mirror it into the tillr pack (`yolo-packs/tillr/files/local/share/tillr/`, synced from `tools/tillr*` via `just pack-sync`).
7. **`etb7` - Rolled installation and automatic outbox flushing *(Built: `4f2640d7`)*:** `CmdPrograms` in `tools/tillr-roll/roll/types.go` builds and installs `tillr-bridge` and `tillr-bridge-flapboard` beside the other rolled programs, and `TestItemTransitionFlushesOutboxUnderRunningLoop` in `tools/tillr-drain/drain/bridge_flush_e2e_test.go` proves a drain loop flushes a pending outbox row to `state = 'sent'` with no manual command.
8. **`etb8` - Machine-local activation *(Built: `4f2640d7`)*:** `overlayLocal` in `tools/tillr/settings/scope.go` accepts `[[tickets.bridge]]` in `.tillr/local.toml`, and `drain/loop.go`, `ticketbridge.EnqueueInProgress`, `resolveBridgeTargets`, and `runDoctor` all read the merged list via `settings.ReadWithOverlay` ([§2.1](#21-machine-local-activation-in-tillrlocaltoml-d-etb10), [`D-ETB10`](#D-ETB10)).

The four parts of [`D-ETB11`](#D-ETB11) (Parts 2–4 deferred by [`D-ETB13`](#D-ETB13)) and the [`D-ETB14`](#D-ETB14) outbound internal-ID exclusion / Flapboard guard work are not tasks in the companion plan. Each executes as its own item ([§4.2](#42-outbound-lifecycle-sync-d-etb5-d-etb14), [§4.5](#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11)).

---

## Decision Ledger

All decisions below except `D-ETB13` are **designer's decisions (`[designer]`)**, implementing the 2026-12-07 operator request (`D-ETB1`–`D-ETB9`), the 2026-12-20 filed request (`D-ETB10`), the 2026-12-19 filed request on ticket linking and enforcement (`D-ETB11`–`D-ETB12`), or the 2026-12-23 filed request on outbound internal-ID exclusion (`D-ETB14`), under standing owner rulings ([`R-OD1`](./operator-decisions-inside-tillr.md#1-the-ruling), [Unix utility contracts](./tillr-utility-contracts.md#1-the-ruling), [generic core](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), and [no silent fallbacks](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)); except `D-ETB13`, none is presented as an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Rejected alternative(s) | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- | :--- |
| <a id="D-ETB1"></a>`D-ETB1` | `[designer]` Configure external ticket bridges in `.tillr.toml` via `[[tickets.bridge]]` with strict defaults, `env_refs` for credentials (no inline secrets), an opaque `[tickets.bridge.config]` map passed verbatim to adapters, and opt-in `allow_outbound_projects` (default `[]`). | Separate bridge config file or inline credentials in `.tillr.toml` (fragments repo config and risks committing secrets); open-by-default outbound filing (lets lanes file against arbitrary projects). | 2026-12-07 | [§2](#2-configuration-in-tillrtoml-d-etb1) | Yes (`63b15cbb`, `etb1`) |
| <a id="D-ETB2"></a>`D-ETB2` | `[designer]` Define a 6-operation CLI/JSON stdin/stdout adapter contract (`capabilities`, `list`, `watch`, `get`, `update`, `file`) using `record.Envelope` (`record_version: 1`) and `tools/tillr/record/exit.go` exit codes (`0`–`5`), with process-group isolation and bounded I/O. | Compiled-in Go tracker drivers (couples core to tracker SDKs and blocks non-Go adapters); long-lived HTTP/gRPC adapter daemons (adds port and lifecycle overhead over the `tillr-run` CLI/JSON pattern). | 2026-12-07 | [§3](#3-the-clijson-adapter-contract-d-etb2) | Yes (`7955892c`, `9c4db2e8`, `a044acaf`, `etb2`) |
| <a id="D-ETB3"></a>`D-ETB3` | `[designer]` Drive inbound discovery from `capabilities.watch` (supervised NDJSON stream with cursor catch-up and explicit `cursor_expired` `list` reconciliation) vs. `list` polling (`poll_interval_seconds`), with self-actor echo suppression and 3-layer deduplication. | Polling-only ingestion (adds latency and load when trackers support live SSE); silent fallback from failed `watch` to `list` without explicit `cursor_expired` reconciliation (hides missed events). | 2026-12-07 | [§4.1](#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4) | Yes (`9139e3b6`, `08fb84c8`, `etb3`) |
| <a id="D-ETB4"></a>`D-ETB4` | `[designer]` Route inbound tickets into existing `tillr item request` vs. `tillr item idea` doors ([`tillr-intake-paths.md`](./tillr-intake-paths.md)) via deterministic kind/label rules with configurable `default_door` (default `"idea"`, optional `"request"` or `"triage"`). When `default_door = "triage"`, dispatch a read-only `triage` seat via subprocess `tillr-run request` + `tillr-run exec` (no new `tools/tillr-run` edge in `tools/tillr-bridge/go.mod`) using `--policy`/`TILLR_POLICY`, `--lane-root`/`TILLR_LANE_ROOT`, `--run-bin`/`TILLR_RUN_BIN`, dedicated slot `bridge-triage-1`, staged `<scratch>/ticket.json` + `<lane>/brief.md`, and strict `<scratch>/triage-decision.json` parsing with fail-loud errors; record `external_ticket_links` and enqueue `triaged` atomically. | A new tracker-specific intake door or direct `tillr item apply` bypass (duplicates existing door invariants); unconditional LLM triage on every ticket (adds latency/cost when kind/label signals already decide); importing `tools/tillr-run/run` in-process or coupling to `tools/tillr-drain`'s `Loop` (adds a new module edge and breaks Unix utility separation). | 2026-12-07 (amended 2026-12-16) | [§4.1](#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4) | Partly (core routing and `TriageRunner` interface in `9139e3b6`/`73fedb15`, `etb3`; 2026-12-16 subprocess `tillr-run` `TriageRunner` and `ticketbridge.Options` flag forwarding remain unbuilt) |
| <a id="D-ETB5"></a>`D-ETB5` | `[designer]` Decouple outbound lifecycle sync (`triaged`, optional `in_progress`, `needs_info`, `resolved` with `trunk_after` commit SHA, `declined`) via durable SQLite `external_ticket_outbox` serialized per `(bridge_name, external_id)` with idempotency keys, exponential backoff (`5s`..`300s`), and dead-letter alerting. | Synchronous adapter calls inside `tillr-drain` transitions (blocks scheduling on network outages); unordered fire-and-forget updates (allows `triaged` to overtake `resolved` or silently drop updates). | 2026-12-07 | [§4.2](#42-outbound-lifecycle-sync-d-etb5-d-etb14) | Yes (`f6809e38`, `ab91e0f4`, `66783b01`, `etb4`) |
| <a id="D-ETB6"></a>`D-ETB6` | `[designer]` Store generic external-link lineage in three additive SQLite tables (`external_ticket_links`, `external_ticket_cursors`, `external_ticket_outbox`) and surface `external_links` in `tillr item show` and Observatory with zero tracker-specific code in `tillr-item`, `tillr-drain`, or `tillr-view`. | Tracker-specific columns or tables in `tillr-item` / `tillr-view` (violates generic core); overloading `items` metadata JSON blobs (prevents indexed uniqueness and outbox queries). | 2026-12-07 | [§4.3](#43-generic-external-link-lineage-in-tillr-item-and-observatory-d-etb6) | Partly (`ExternalTicketsDDL` in `63b15cbb`, `etb1`; `external_links` in `tillr item show`, `tillr-view`, and `ItemDetailPane.tsx` remain in `etb5`) |
| <a id="D-ETB7"></a>`D-ETB7` | `[designer]` Support outbound upstream ticket filing from workers, `triage`, `tillr-watch`, and `tillr-bridge file` via `tillr-drain` allowlist validation, deterministic idempotency keys, `external_ticket_outbox`, and `outbound` lineage links (plus outside-condition holds when blocking). | Letting lane workers invoke tracker CLIs directly (leaks credentials into lanes and bypasses allowlists/dedup); silently dropping disallowed `target_project` requests instead of recording a structured refusal. | 2026-12-07 | [§4.4](#44-outbound-upstream-ticket-filing-d-etb7) | No (`FileRequest`/`FileResult` and `(*Drainer).processFile` in `7955892c`/`ab91e0f4`; `tillr-bridge file` and `tillr-drain` `upstream_ticket` settlement remain in `etb5`) |
| <a id="D-ETB8"></a>`D-ETB8` | `[designer]` Implement `tillr-bridge-flapboard` as the first reference adapter built on `flapboard --json`, `flapboard watch --json` SSE/cursor catch-up, `--as project:<slug>/agent`, and `--reply-to` branching thread replies. | Direct Flapboard HTTP/SSE client reimplementation or importing Flapboard Go internals (duplicates CLI auth/SSE/idempotency logic and couples the adapter to Flapboard internals). | 2026-12-07 | [§5](#5-reference-adapter-flapboard-d-etb8) | Yes (`63348f30`, `564c3edb`, `d1d6095e`, `etb6`) |
| <a id="D-ETB9"></a>`D-ETB9` | `[designer]` Ship a tracker-agnostic contract test harness (`tillr-bridge test-adapter`) and golden JSON fixtures so GitHub Issues, Linear, Jira, and future adapters verify conformance without touching `tillr` core. | Per-tracker ad-hoc integration tests without a shared contract harness (allows drift between core and adapters, violating Unix utility contract pinning). | 2026-12-07 | [§6](#6-proof-of-generality-plugging-in-github-issues-linear-or-jira-d-etb9) | Yes (`cb53ee01`, `a044acaf`, `etb2`) |
| <a id="D-ETB10"></a>`D-ETB10` | `[designer]` (implementing the 2026-12-20 filed request) Allow `[[tickets.bridge]]` entries in the untracked `.tillr/local.toml` overlay with the full tracked key set and validation; append them after tracked entries, refuse a name declared in both files, keep the subsystem inert when neither file declares a bridge, and have the drain supervisor, `EnqueueInProgress`, and `tillr-bridge` `watch`/`sync`/`doctor` all read the merged list. | A bridge-only local file (duplicates the existing overlay); environment-variable activation (cannot carry an entry, and an unset variable silently drops a bridge); per-key override of a tracked bridge by a local entry (silent precedence that could widen `allow_outbound_projects`). | 2026-12-20 | [§2.1](#21-machine-local-activation-in-tillrlocaltoml-d-etb10) | Yes (`4f2640d7`, `etb7`/`etb8`) |
| <a id="D-ETB11"></a>`D-ETB11` | `[designer]` (answering the 2026-12-19 filed request on ticket linking and lifecycle enforcement) Divide the request into four parts, each designed and built as its own item: manual linking (`--external-ref`, a `tillr-item link` face, opt-in ID detection, per-link keys for `declined`, `resolved` and `in_progress` updates), then a harness-neutral `tillr-bridge` check covering closed or landed items, other lifecycle transitions including `in-progress`, and ticket IDs referenced in finished work, then a Claude Code `PostToolUse`/`Stop` hook and a Pi extension that each collect the turn's ticket references and run the check. The check's designer chooses between the request's offered alternatives (link or block, flush or block). | Specifying all four parts in this document at once (ten rounds on 2026-12-19 and 2026-12-20 each drew new conflict-check contradictions); asking the owner to choose between alternatives the request already accepts. | 2026-12-20 | [§4.5](#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11) | No |
| <a id="D-ETB12"></a>`D-ETB12` | `[designer]` (answering the 2026-12-19 filed request on ticket linking and lifecycle enforcement) Superseded by [`D-ETB13`](#D-ETB13) on 2026-12-21: the owner ruled that nothing blocks a turn. Originally: hold the final-message prose blocking rule for Part 2 of [`D-ETB11`](#D-ETB11) (and Parts 3–4 that follow it) on [`OQ-ETB1`](#OQ-ETB1), while keeping Part 1 (manual linking) and companion tasks `etb1`–`etb8` independent of that question. | Picking one of Options A, B, or C without an owner ruling (previous conflict checks contradicted each other on whether prose-only mentions should block); dropping final-message mentions altogether (drops words of the saved request without owner consent). | 2026-12-20 | [§4.5](#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11) | No (superseded by [`D-ETB13`](#D-ETB13)) |
| <a id="D-ETB13"></a><a id="OQ-ETB1"></a>`D-ETB13` | `[owner]` (ruling of 2026-12-21, answering [`OQ-ETB1`](#OQ-ETB1) and amending `D-ETB11`) No harness hook may reject a tool use or stop a turn from ending over ticket linking. The most the harness may do is an advisory follow-up prompt, and even that is not committed to. Ticket linking is delivered first by guidelines (agents link a ticket when they create tickets or items) plus Part 1 manual linking, so it mostly just happens. Parts 2-4 of `D-ETB11` (the check command and the Claude Code and Pi hooks) are deferred until real linking failures are observed; revisit then, starting from an advisory form. | Option A, B and C of [`OQ-ETB1`](#OQ-ETB1) (all assume blocking on final-message prose); a blocking `Stop` hook with a bounded retry count (still risks wasted turns and false blocks). | 2026-12-21 | [§4.5](#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11) | No |
| <a id="D-ETB14"></a>`D-ETB14` | `[designer]` (implementing the 2026-12-23 filed request; the owner may overturn this) Forbid internal `tillr` identifiers (`(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`) in all outbound external-tracker comments and `idempotency_key` strings (and outbound `file` title/body/key); external trackers receive plain-English status and landed commit SHAs only while item-to-ticket lineage lives in `.tillr/state.db` (`external_ticket_links`). Derive every outbound `idempotency_key` as `tillr:<action>:<digest32>` using a closed `<action>` literal (`triage`, `triage-route`, `in-progress`, `needs-info`, `resolved`, `wontfix`, `upstream`) and the first 32 lowercase hex characters (`[0-9a-f]{32}`) of `sha256` over the NUL-delimited (`\x00`) canonical input tuple (`(action, bridge, external_id, link_id [, suffix])`, or `("upstream", bridge, target_project, cause_key || title)` for `file`), keeping `tillr_item_id` internal to `contract.UpdateRequest`. Enforce fail-closed in `ProjectTransition` (`tools/tillr-bridge/intake/transitions.go`) and at the start of `update`/`file` in `tools/tillr-bridge/adapters/flapboard/main.go` before invoking `flapboard`, exiting `contract.ExitNegative` (`1`, `code: "internal_id_forbidden"`) for immediate outbox dead-lettering. | Interpolating raw `link_id`, `bridge`, or `external_id` into `idempotency_key` (`link_id` embeds `item_id`, and an admitted bridge name or external ID such as `item-example` would trip the outbound guard); silently redacting internal IDs inside the Flapboard adapter (masks producer bugs instead of failing closed); exiting `ExitExternal` (`4`) on rejection (burns retries on an immutable payload instead of dead-lettering immediately). | 2026-12-23 | [§4.1](#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4), [§4.2](#42-outbound-lifecycle-sync-d-etb5-d-etb14), [§4.4](#44-outbound-upstream-ticket-filing-d-etb7), [§5.2](#52-operation-mapping-onto-flapboard-cli) | No |
