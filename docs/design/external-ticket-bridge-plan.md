---
title: "External ticket bridge - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
depends-on:
  - external-ticket-bridge.md
summary: "Eight-task implementation plan (etb1–etb8) for docs/design/external-ticket-bridge.md: settings and generic SQLite schema, adapter wire contract and tillr-bridge core, inbound intake engine, outbound lifecycle sync in tillr-drain, Observatory/CLI lineage and outbound upstream filing, and the Flapboard reference adapter, then rolled installation with automatic outbox flushing and machine-local activation through .tillr/local.toml."
vantage:
  status-chip: true
---

# External ticket bridge - implementation plan

**Design:** [`external-ticket-bridge.md`](./external-ticket-bridge.md)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`etb1` through `etb8`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-ETB1`](./external-ticket-bridge.md#D-ETB1)–[`D-ETB10`](./external-ticket-bridge.md#D-ETB10)) translating [§8 of the parent design](./external-ticket-bridge.md#8-how-this-lands); `etb7` and `etb8` translate the 2026-12-20 filed request and [§2.1](./external-ticket-bridge.md#21-machine-local-activation-in-tillrlocaltoml-d-etb10). Zero open questions block any task (`Waits on questions: none`).

The four parts of [`D-ETB11`](./external-ticket-bridge.md#D-ETB11) (manual ticket linking; Parts 2–4 deferred by owner ruling [`D-ETB13`](./external-ticket-bridge.md#D-ETB13)) and the [`D-ETB14`](./external-ticket-bridge.md#D-ETB14) outbound internal-ID exclusion / Flapboard guard work are not tasks here. Each executes as its own item ([§4.2](./external-ticket-bridge.md#42-outbound-lifecycle-sync-d-etb5-d-etb14) and [§4.5 of the parent design](./external-ticket-bridge.md#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11)).

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `etb4` and `etb5` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (place bridge supervision, outbox enqueueing, and upstream-filing settlement in `tools/tillr-drain/internal/ticketbridge` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Zero tracker-specific code in `tillr` core.** `tools/tillr-item`, `tools/tillr-drain`, and `tools/tillr-view` must never reference `flapboard`, `github`, `linear`, or `jira` types, statuses, CLI flags, or URL templates (`rg -i 'flapboard' tools/tillr-item tools/tillr-drain tools/tillr-view` must return nothing).
3. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created Go files first, run `just format`, and run `just pack-sync` so the pack mirror matches `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **Contract-pinned boundaries.** Golden JSON fixtures in `tools/tillr-bridge` pin `record_version: 1` envelopes for both core and adapter implementations.

## Tasks

### Task etb1: Add `[[tickets.bridge]]` settings in `.tillr.toml` and generic SQLite schema in `tools/tillr-item`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./settings -run 'Tickets|Bridge|Settings' && go -C tools/tillr-item test ./schema ./item -run 'ExternalTicket|Schema' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) parses `[[tickets.bridge]]` with strict unknown-field validation (`name`, `adapter`, `mode`, `actor`, `env_refs`, `poll_interval_seconds`, `timeout_seconds`, `watch_heartbeat_seconds`, `watch_silence_timeout_seconds`, `max_outbox_attempts`, `default_door`, `sync_in_progress`, `allow_outbound_projects`, and opaque `[tickets.bridge.config]`), enforcing defaults, units, unique bridge names, and non-escaping relative adapter paths ([`D-ETB1`](./external-ticket-bridge.md#D-ETB1)).
  - **c2:** [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) registers `external_ticket_links`, `external_ticket_cursors`, and `external_ticket_outbox` with the exact indexes and uniqueness constraints specified in [§4.3](./external-ticket-bridge.md#43-generic-external-link-lineage-in-tillr-item-and-observatory-d-etb6) (`D-ETB6`), with zero tracker-specific columns.
  - **c3:** Unit tests cover valid/invalid `.tillr.toml` bridge tables, default values, duplicate bridge name rejection, and schema initialization/uniqueness constraints; `just format` and `just pack-sync` pass.

### Task etb2: Implement `ticket.adapter.*` wire contract, `tools/tillr-bridge` subprocess runner, and contract test harness

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb1
- **Waits on questions:** none
- **Creates:** `tools/tillr-bridge`
- **Verify:** `go -C tools/tillr-bridge test ./... -timeout 60s && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Create `tools/tillr-bridge` defining `record_version: 1` `ticket.adapter.*` request/result/event envelopes (`capabilities`, `list`, `watch`, `get`, `update`, `file`), canonical bridge status constants (`triaged`, `in_progress`, `needs_info`, `resolved`, `declined`), and exit-code mapping (`0`–`5` per `tools/tillr/record/exit.go`) ([`D-ETB2`](./external-ticket-bridge.md#D-ETB2)).
  - **c2:** Implement the subprocess supervisor enforcing `Setpgid: true` process-group isolation, `env_refs`-only credential forwarding, `4 MiB` unary stdout / `1 MiB` watch-line caps, unary `timeout_seconds`, and `watch_silence_timeout_seconds` termination (`SIGTERM` then `5s` `SIGKILL`).
  - **c3:** Implement `tillr-bridge doctor` and `tillr-bridge test-adapter` with golden JSON fixtures and an in-memory fake adapter exercising all 6 operations, idempotency replay, `cursor_expired` recovery, and exit codes `0`–`5` ([`D-ETB9`](./external-ticket-bridge.md#D-ETB9)); `just format` and `just pack-sync` pass.

### Task etb3: Implement inbound intake engine (`watch`/`list`, echo suppression, deduplication, and `request`/`idea` routing)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-bridge test ./... -timeout 60s && go -C tools/tillr-item test ./item -run 'Request|Idea|External' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Implement `tillr-bridge watch` and `tillr-bridge sync` driving `watch` when `capabilities.watch == true` (with exponential backoff `5s`..`300s` on `ExitExternal` and explicit one-shot `list` reconciliation on `cursor_expired`) and `list` polling at `poll_interval_seconds` otherwise, persisting cursors in `external_ticket_cursors` ([`D-ETB3`](./external-ticket-bridge.md#D-ETB3)).
  - **c2:** Implement self-actor echo suppression, 3-layer deduplication (active inbound link uniqueness, `dedup_key = "bridge:<bridge>:<external_id>"` / `words_hash`, and reopened-after-landed follow-up handling), deterministic routing into `tillr item request` vs. `tillr item idea`, and a concrete production `TriageRunner` in `tools/tillr-bridge` for `default_door = "triage"` wired into `tillr-bridge sync` and `tillr-bridge watch` (`tools/tillr-bridge/intake_cmd.go`) with `--policy` (`TILLR_POLICY`), `--lane-root` (`TILLR_LANE_ROOT`, default `<store-dir>/lanes`), and `--run-bin` (`TILLR_RUN_BIN`, fallback `siblings.Resolve` from `tools/tillr/siblings`). The runner dispatches read-only `triage` runs via subprocess `tillr-run request` + `tillr-run exec` (no new `tools/tillr-run` edge in `tools/tillr-bridge/go.mod`), rejects `"example": true` and `"hold"` policies, resolves `seats["triage"]` (or `default_backend`), serializes on slot `bridge-triage-1`, stages `<lane-root>/bridge-triage-1/{work,brief.md,scratch/<run-id>/ticket.json}` and `.requests/<run-id>.request.json` (`working_dir = "work"`, `access = "read_only"`, `max_turns <= 15`, default `timeout_ms = 300000`), strictly decodes `<scratch>/triage-decision.json`, and fails loudly on missing policy, invalid/example/held policy, runner error/timeout, or missing/malformed decision JSON ([`D-ETB4`](./external-ticket-bridge.md#D-ETB4)).
  - **c3:** In one SQLite transaction per new ticket, create the item, insert the `external_ticket_links` row (`direction = "inbound"`), and enqueue the `triaged` `external_ticket_outbox` entry with `tillr_item_id` and deterministic `idempotency_key`; unit tests against the fake adapter cover all routing paths (including `default_door = "triage"` settling `"request"` with `title`/`criteria` overrides, `"idea"`, and `"duplicate"`/`"decline"`), the wired subprocess `TriageRunner` in `tillr-bridge sync`/`watch` using a fake `tillr-run` binary via `--run-bin` (staging, `triage-decision.json` parsing, and missing-policy / example-policy / non-zero-exit / invalid-JSON failures), dedup, echo-suppression, and `cursor_expired`; `just format` and `just pack-sync` pass.

### Task etb4: Implement outbound lifecycle sync, `needs_info` reply loop, and `tillr-drain` supervision

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb3
- **Waits on questions:** none
- **Creates:** `tools/tillr-drain/internal/ticketbridge`
- **Verify:** `go -C tools/tillr-bridge test ./... -timeout 60s && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/ticketbridge ./drain -run 'TicketBridge|Outbox|NeedsInfo|Land' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Add `tools/tillr-drain/internal/ticketbridge` (with `doc.go` `// tillr-arch:` header) to supervise `tillr-bridge` when `[[tickets.bridge]]` is configured - forwarding `--policy` (from `LoopConfig.PolicyRef`), `--lane-root` (from `LoopConfig.LaneRoot`), and `--run-bin` (from `ProcessSteps.RunBin` / `TILLR_RUN_BIN`) when non-empty to `tillr-bridge watch` - and atomically enqueue `external_ticket_outbox` updates on item lifecycle transitions: optional `in_progress` (`sync_in_progress`), `needs_info` (on `ObstacleOwner`, `ObstacleAccess`, or blocking open question), `resolved` (with `landings.trunk_after` commit SHA), and `declined` (on `item.Close`) ([`D-ETB5`](./external-ticket-bridge.md#D-ETB5), [`D-ETB4`](./external-ticket-bridge.md#D-ETB4)).
  - **c2:** Implement per-`(bridge_name, external_id)` serialized outbox draining in `tillr-bridge` with exponential backoff (`5s`..`300s`), permanent-4xx immediate dead-lettering, `max_outbox_attempts` dead-lettering emitting a `bridge-outbox-stalled` watch alert, and inbound `needs_info` reply ingestion that appends requester context and unblocks the item.
  - **c3:** Tests verify ordering serialization, `trunk_after` SHA propagation, `needs_info` round-trip unblocking, dead-letter alerting, `ticketbridge` `--policy`/`--lane-root`/`--run-bin` forwarding, and `TestArchitecture`; `just format` and `just pack-sync` pass.

### Task etb5: Surface generic `external_links` in `tillr item show` and Observatory, and wire outbound upstream ticket filing

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-bridge test ./... -timeout 60s && go -C tools/tillr-item test ./item . -run 'Show|ExternalLink' && go -C tools/tillr-view test . -run 'Item|ExternalLink' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/ticketbridge ./internal/outsidework -run 'Upstream|File' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Expose `external_links` in `tillr item show` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) and `GET /api/v1/items/{id}` ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go)), and render an **External tickets** section in [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) showing direction, bridge name, external ID, status, and safe `http://`/`https://` links ([`D-ETB6`](./external-ticket-bridge.md#D-ETB6)).
  - **c2:** Implement `tillr-bridge file` and `tillr-drain` settlement of worker/`triage` `upstream_ticket` declarations (`surface_work` / `outside_work`), validating `allow_outbound_projects`, computing deterministic `idempotency_key`, recording `direction = "outbound"` lineage on delivery, and creating an outside-condition hold when `mode = "block"` ([`D-ETB7`](./external-ticket-bridge.md#D-ETB7)).
  - **c3:** Go and Vitest tests cover CLI/API/UI link rendering, allowlist refusal, idempotent upstream filing, and zero tracker-specific strings in `tools/tillr-item`, `tools/tillr-drain`, and `tools/tillr-view`; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task etb6: Implement and contract-test the Flapboard reference adapter (`tillr-bridge-flapboard`)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb5
- **Waits on questions:** none
- **Creates:** `tools/tillr-bridge/adapters/flapboard`
- **Verify:** `go -C tools/tillr-bridge test ./adapters/flapboard/... -timeout 60s && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Implement `tools/tillr-bridge/adapters/flapboard` (`tillr-bridge-flapboard`) implementing all 6 contract operations over `flapboard --json`, `flapboard watch --json` (SSE + `--since <cursor>` catch-up + `cursor_expired` mapping), `--as project:<slug>/agent`, `--body-file -`, `--idempotency-key`, and branching thread replies (`--reply-to` / `show --thread`) ([`D-ETB8`](./external-ticket-bridge.md#D-ETB8)).
  - **c2:** Pass `tillr-bridge test-adapter` conformance suite against a stubbed `flapboard` CLI verifying every operation, branching thread reply propagation, status mapping overrides, `env_refs` secret isolation, and error exit codes `1`–`5`.
  - **c3:** Mirror `tillr-bridge` and `tillr-bridge-flapboard` into the pack via `just pack-sync` with zero Flapboard code in `tools/tillr-item`, `tools/tillr-drain`, or `tools/tillr-view`; `just format` and `just pack-sync` pass.

### Task etb7: Install `tillr-bridge` and `tillr-bridge-flapboard` with `tillr-roll`, and prove the drain flushes the outbox

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-roll test ./roll/... && go -C tools/tillr-drain test ./internal/ticketbridge/... && go -C tools/tillr run ./cmd/pack-sync-check`
- **Why:** `ticketbridge.Start` finds `tillr-bridge` beside the running drain binary or on `PATH` (`resolveBridgeBin`), but `tillr-roll` builds only the programs in `Modules` and `CmdPrograms` in [`tools/tillr-roll/roll/types.go`](../../tools/tillr-roll/roll/types.go), neither of which names `tillr-bridge` or `tillr-bridge-flapboard`. So a rolled drain with a configured bridge finds `tillr-bridge` only when some other install has put it on `PATH`; when neither place has it, `ticketbridge.Start` returns "tillr-bridge binary not found", the loop reports it, and nothing flushes the outbox.
- **Criteria:**
  - **c1:** `tillr-roll` builds `tillr-bridge` from `tools/tillr-bridge` and installs it into the rolled binary directory beside the other rolled `tillr-*` programs, proved by a test in `tools/tillr-roll/roll`.
  - **c2:** `tillr-roll` builds `tillr-bridge-flapboard` from `tools/tillr-bridge/adapters/flapboard` and installs it into the same directory, proved by a test in `tools/tillr-roll/roll`.
  - **c3:** A test shows that a drain loop whose `.tillr.toml` declares a `[[tickets.bridge]]` entry backed by a fake adapter built on `tools/tillr-bridge/fakeadapter` moves a pending `external_ticket_outbox` row to `state = 'sent'` without any manual `tillr-bridge` command.

### Task etb8: Activate bridges from the untracked `.tillr/local.toml` overlay

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** etb7
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./settings/... && go -C tools/tillr-bridge test . && go -C tools/tillr-drain test ./internal/ticketbridge/... && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** The `.tillr/local.toml` overlay accepts `[[tickets.bridge]]` entries with the same keys, defaults and validation as `.tillr.toml`, and still refuses every table other than `[sync]`, `[scope]` and `[tickets]` ([`D-ETB10`](./external-ticket-bridge.md#D-ETB10)).
  - **c2:** The merged bridge list is the tracked entries followed by the local entries, each in file order.
  - **c3:** A bridge name declared in both `.tillr.toml` and `.tillr/local.toml` is refused with an error naming the bridge and both files.
  - **c4:** The drain loop's supervisor start, `ticketbridge.EnqueueInProgress`, and `tillr-bridge` `watch`, `sync` and `doctor` all read the merged list, proved by a test in which a bridge declared only in `.tillr/local.toml` moves a pending `external_ticket_outbox` row to `state = 'sent'`.
