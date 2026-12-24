---
title: "Set up the Flapboard ticket bridge"
status: accepted
stage: CURRENT
tags: [tillr, flapboard, tickets, guide]
summary: "Install the Flapboard adapter, configure a bridge, verify its health, and understand inbound linking and outbound lifecycle updates."
---

# Set up the Flapboard ticket bridge

The Flapboard bridge turns selected Flapboard tickets into tillr requests or ideas and records the link in the tillr store. It also sends tillr lifecycle updates back to the linked ticket. Configure the bridge once, then run the drain normally; the drain supervises `tillr-bridge watch` while the bridge is active.

See [External ticket bridge](../design/external-ticket-bridge.md) for the contract and design decisions.

## 1. Install the programs

A current tillr installation provides two separate programs:

- `tillr-bridge` runs intake, the outbox, and bridge health checks.
- `tillr-bridge-flapboard` translates the generic bridge protocol to `flapboard` CLI calls.

`just tillr-roll` installs both programs beside the rolled tillr binaries. The tillr yolo pack and `just install` also provide both names. The Flapboard CLI must already be on `PATH` because the adapter does not embed it.

Check the installed entrypoints:

```console
$ tillr-bridge --help
$ tillr-bridge-flapboard --help
$ command -v flapboard
```

## 2. Configure one bridge

Declare a bridge in `.tillr/local.toml` when activation is machine-local, or in `.tillr.toml` when the repository should enable it for every operator. The full configuration belongs in either file; local entries do not override tracked entries with the same name.

```toml
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]
mode = "bidirectional"
actor = "project:<project>/agent"
default_door = "request"
sync_in_progress = true
allow_outbound_projects = ["<project>"]

[tickets.bridge.config]
project = "<project>"
inbound_statuses = ["open", "reopened"]
```

Replace `<project>` with the Flapboard project slug. If the Flapboard CLI needs environment variables, list their names in `env_refs`; tillr forwards only the named values to the adapter.

Use the bridge's `config` table for adapter-specific settings. The Flapboard adapter reads `project`, `inbound_statuses`, and the optional `status_map`. Status map keys are canonical tillr statuses such as `triaged`, `in_progress`, `needs_info`, `resolved`, and `declined`.

## 3. Verify bridge health

Run the bridge doctor before enabling a long-running drain:

```console
$ tillr-bridge doctor --repo .
$ tillr-bridge doctor --repo . --json
$ tillr-bridge test-adapter --adapter tillr-bridge-flapboard --config '{"project":"<project>"}'
```

`doctor` reports the adapter path, missing `env_refs`, and advertised capabilities. `tillr doctor` also includes a `tickets-bridge` check when the repository configures at least one bridge.

## 4. Start intake and outbound delivery

The drain starts the configured bridge automatically. For a one-shot check or a manual sync, run:

```console
$ tillr-bridge sync --repo . --bridge flapboard
$ tillr-bridge watch --repo . --bridge flapboard
```

Inbound intake creates a request or idea, inserts an `external_ticket_links` row, and queues a `triaged` update in the same store transaction. Outbound item transitions queue `in_progress`, `needs_info`, `resolved`, `declined`, or other configured updates. The outbox retries transient failures and records permanent failures as bridge alarms.

When a bridge first sees a ticket whose ID is `PROJ-42`, intake first looks for one open request title that is exactly `[PROJ-42]` or starts with `[PROJ-42] `. If it finds one, intake links that item instead of creating a second item. Ambiguous matches fail closed and report the matching item IDs, so an operator can resolve the collision.

View the stored link from the item:

```console
$ tillr item show --store .tillr/state.db --item <item-id>
```

## 5. Troubleshoot a failed setup

| Symptom | Check |
| :--- | :--- |
| Adapter is not on `PATH` | Update or reinstall tillr, then check `command -v tillr-bridge-flapboard`. |
| `flapboard` is not on `PATH` | Install the Flapboard CLI in the environment where the adapter runs. |
| A required environment name is missing | Add its name to `env_refs` and provide it to the drain. |
| The project is not read or updated | Check `tickets.bridge.config.project`, `allow_outbound_projects`, and the Flapboard actor. |
| A ticket creates no item | Confirm the bridge mode permits inbound traffic and the ticket status is accepted. |
| A bracketed ID reports ambiguity | Keep one active `[PROJ-N]` request for that external ID or resolve the duplicates before syncing again. |
