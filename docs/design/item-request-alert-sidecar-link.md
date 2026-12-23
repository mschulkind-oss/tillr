---
title: "Link tillr item request --alert to an alert kept in the sidecar watch.db"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-23
tags:
  - tillr
  - watch
  - item
  - design
summary: "When a sidecar watch.db sits beside state.db, tillr item request --alert looks up the alert in watch.db before any write, files the item in state.db, then writes the filed link in watch.db; a failed link write is repaired by re-running the same command. Without a sidecar the single state.db transaction is unchanged. The TILLR_ITEM_ID default dependency applies only when it names a stored item, so a triage run can file against its alert."
depends-on:
  - ./general-agent-watch.md
  - ../reference/tillr-watch-alert-workflow.md
vantage:
  status-chip: true
---

# Link `tillr item request --alert` to an alert kept in the sidecar `watch.db`

**Status:** 2026-12-23. [`D-IRAS1`](#D-IRAS1) through [`D-IRAS3`](#D-IRAS3) are built (commit `914f0cb4`); [`D-IRAS4`](#D-IRAS4), added 2026-12-23, is decided and not built. All four in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to filed requests, and the owner may overturn any of them. The one owner ruling they rest on is [`OQ-GW3`](./general-agent-watch.md#OQ-GW3), quoted below.

> **In short.** The sidecar `watch.db` (the SQLite file beside `.tillr/state.db` that holds watch episodes and alert-to-item links) is where an alert lives once it exists. `tillr item request --alert` must look there. It checks every named alert in `watch.db` before writing anything, files the item in `state.db`, then writes the `filed` link in `watch.db`. Those are two databases, so the filing and the link are two commits; re-running the same command repairs a missing link. Separately, the dependency that `request` adds by default from `TILLR_ITEM_ID` applies only when that variable names a stored item ([Section 2.4](#24-the-default-dependency-needs-a-stored-item-d-iras4)).

**Why it matters.** A triage run could not file a fix item against a live alert: `tillr item request --alert <id>` answered `alert-not-found`. The lookup reads `alert_episodes` only inside the `state.db` write transaction (`LinkAlertItemInTx` in [`tools/tillr/watchlinks/links.go`](../../tools/tillr/watchlinks/links.go)), while the watcher keeps episodes in `watch.db` once the sidecar exists. Seeding the alert in `watch.db` alone and filing in the store transaction fails, and writing the link row into `state.db` instead fails with `FOREIGN KEY constraint failed`, because `alert_item_links.alert_id` references `alert_episodes(alert_id)` in the same database (`alertItemLinksDDL` in [`tools/tillr/watch/links.go`](../../tools/tillr/watch/links.go)). A build run reported both on 2026-12-18 and stopped because no document said where the link goes.

**Needs your ruling:** None. Where the link lives is already settled by the owner's [`OQ-GW3`](./general-agent-watch.md#OQ-GW3) ruling; what remains is ordering and failure handling, which standard practice settles.

**Reads with:** [Any agent can wait on structured conditions](./general-agent-watch.md) (sidecar ruling and Task `s10`) and [Every alert gets an investigation and one recorded outcome](../reference/tillr-watch-alert-workflow.md) (the `alert_item_links` contract this extends).

---

## 1. Diagnosis

Checked on `4100cb844a81` on 2026-12-18:

1. **The owner moved watch tables out of `state.db`.** [`OQ-GW3`](./general-agent-watch.md#OQ-GW3), dated 2026-12-07, quotes the owner: *"A (a sidecar watch file beside the store) - treating the store as a read-only source matches 'one source among others', removes writer-lock contention with the drain, and leaves one episode store to maintain."* `OpenSidecar` in [`tools/tillr/watch/sidecar.go`](../../tools/tillr/watch/sidecar.go) opens `state.db` with `store.OpenRead` and writes watch rows, `alert_item_links` among them (`legacyWatchTables`), to `watch.db` found by `SidecarPath`.
2. **The request face never reads the sidecar.** `FileRequest` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) calls `watchlinks.LinkAlertItemInTx` with the `state.db` transaction, on both the new-item path (`insertRequest`) and the `--dedup-key` path, and maps `ErrAlertNotFound` to the `alert-not-found` rejection.
3. **`state.db` can still hold stale copies.** The one-time sidecar migration copies legacy rows into `watch.db` and leaves `state.db` untouched, so an older alert can exist in both files. A link written to `state.db` for such an alert is invisible to readers that open the sidecar.
4. **The drain already files then links across the two files.** `fileAutoItemFromTemplate` in [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go) files the item in its own `state.db` write transaction, and the caller then calls `Evaluator.LinkAutoItem` against `watch.db`. `LinkAutoItem` also marks the episode investigated and triage settled, so it is not the writer for a plain `filed` link.

---

## 2. The contract

### 2.1 Which file answers (`D-IRAS1`)

When `watch.HasSidecar(storePath)` is true, `watch.db` is the only source for `--alert`: the lookup and the link both use it, and the face neither reads nor writes `alert_episodes` or `alert_item_links` in `state.db`. When it is false, today's behavior stays: one `state.db` transaction checks the alert and writes the link, and an unknown alert rolls the filing back.

**Rejected:** copying the `alert_episodes` row into `state.db` so the foreign key holds. It writes watch state into the file [`OQ-GW3`](./general-agent-watch.md#OQ-GW3) made read-only for watch, and it creates a second episode store, which the ruling's words reject.

### 2.2 Order of work (`D-IRAS2`)

With a sidecar:

1. **Check every alert first.** Before opening the `state.db` write transaction, read `watch.db` (for example through `watch.ReadSidecarOrStore`) and confirm each `--alert` id has an `alert_episodes` row in any state. A missing id refuses the request as `alert-not-found`, naming the id, with nothing written to either file.
2. **File the item.** Run `FileRequest` in its `state.db` transaction as today, keeping the alert ids in the filing's identity (`requestInputHash`) but skipping the `state.db` link.
3. **Write the link.** After the commit, in one `watch.db` write transaction per request, append `watch.alert.item-linked` and upsert `alert_item_links` with relation `filed` for each alert. This writer lives in [`tools/tillr/watch/`](../../tools/tillr/watch) and reuses `upsertStateAlertItemLink`; like today's link it does not reopen, silence or settle the episode, and it never replaces a `fix-fault` or `fix-rule` relation.

The `--dedup-key` path that answers an existing open item follows the same three steps, linking to the existing item.

### 2.3 When the link write fails (`D-IRAS3`)

The item is committed and the link is not. The face exits with a failure that names the filed item and each unlinked alert, and says to re-run the same command. Re-running is the repair: filing the same words with the same choices answers the first item's place and writes nothing to `state.db` unless that item is closed (the `FileRequest` doc comment), and the link upsert is idempotent, so step 3 completes. A window where the item exists without its link is visible in the failure output, never silent.

**Rejected:** holding a `state.db` write lock open across the `watch.db` write, or attaching `watch.db` to the store connection. SQLite does not commit attached databases atomically in WAL mode, so neither gives one commit, and both put the drain's writer lock back under watch writes, which [`OQ-GW3`](./general-agent-watch.md#OQ-GW3) removed.

### 2.4 The default dependency needs a stored item (`D-IRAS4`)

**The fault.** A triage run's request is refused as `edge-target-missing` even when its alert exists. The `--alert` handling is not the cause. The drain starts a triage run with the alert ID in the run request's item field (`policy.Request(ep.AlertID, …)` in [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)), and `Exec` in [`exec.go`](../../tools/tillr-run/run/exec.go) exports that field as `TILLR_ITEM_ID`. `blockedByWithEnvDefault` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) then adds the value to `--blocked-by`, and no item has that ID.

**The rule.** `TILLR_ITEM_ID` becomes a default `--blocked-by` only when it names an item in the store being written:

| Case | Result |
| :--- | :--- |
| `TILLR_ITEM_ID` names a stored item | Unchanged: the new item is blocked by it, with or without `--alert`. |
| `TILLR_ITEM_ID` names no stored item | The request files without the default dependency, and standard error carries one notice naming the value that was skipped. |
| An explicit `--blocked-by` names no stored item | Unchanged: refused as `edge-target-missing` with nothing written, even when the value equals `TILLR_ITEM_ID`. |
| `--independent`, or `TILLR_ITEM_ID` empty | Unchanged: no default and no notice. |

The existence check runs in the same `state.db` write transaction as the filing, and before `requestInputHash` is computed. A skipped default is therefore absent from the filing's identity, and the re-run in [Section 2.3](#23-when-the-link-write-fails-d-iras3) still finds the first item.

**Why skipping is safe.** The default exists to order follow-up work after the item the lane is building. When there is no such item, there is nothing to wait for. The notice keeps the skip visible, as the [no silent fallbacks](../operating-principles.md) principle requires.

**Rejected:**

- **Skipping the default for every request with `--alert` or `--filed-by tillr-triage`.** A lane building a real item would lose its normal dependency whenever it links an alert.
- **No longer exporting the alert ID as `TILLR_ITEM_ID`.** The variable is documented as always carrying the request's item ID ([`tillr-run` README](../../tools/tillr-run/README.md)), and lane shims and the gate read it. That changes a wider contract than this fault needs.
- **Telling triage seats to pass `--independent`.** The filing would still fail whenever a seat forgot the flag.

---

## 3. Verification and scope

- **Failing test first.** Seed an alert in `watch.db` only, beside a test store; `tillr item request --alert <id>` refuses it as `alert-not-found` on `HEAD` and files and links it after the change.
- **Unchanged cases stay tested.** An alert in `state.db` with no sidecar still files and links in one transaction; an alert in neither file is refused as `alert-not-found` with zero writes.
- **Repair is tested.** A link write that fails after the filing commit reports the item and alert, and a second identical run leaves exactly one item and one `filed` link.
- **The default dependency is tested ([`D-IRAS4`](#D-IRAS4)).** Failing test first: with `TILLR_ITEM_ID` and `--alert` both set to one live alert's ID, `--filed-by tillr-triage` and a `--dedup-key`, `tillr item request` is refused as `edge-target-missing` before the change. After it, the request files, links the alert, has an empty `blocked_by` and prints the notice. A second test keeps an explicit `--blocked-by` naming no item refused with nothing written. The existing case where `TILLR_ITEM_ID` names a stored item keeps passing.
- **Docs follow the build.** When this lands, the "Filing from an alert" bullet in [Section 3.2 of the alert workflow reference](../reference/tillr-watch-alert-workflow.md#32-durable-bidirectional-alert_item_links) gains the sidecar case.
- **Out of scope.** Linking from `settle`, `silence` and triage, which already write through the watch state, and finishing Task `s10`'s other readers.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-IRAS1"></a>`D-IRAS1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** With a sidecar, `tillr item request --alert` reads and links alerts only in `watch.db`; without one, the single `state.db` transaction is unchanged. **Rejected:** mirroring `alert_episodes` into `state.db`. | 2026-12-18, designer | Follows the owner's [`OQ-GW3`](./general-agent-watch.md#OQ-GW3) ruling; a mirrored row would be a second episode store. |
| <a id="D-IRAS2"></a>`D-IRAS2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Check all alerts in `watch.db` before any write, file the item in `state.db`, then write `watch.alert.item-linked` and the `filed` links in one `watch.db` transaction, on the new-item and dedup paths alike. | 2026-12-18, designer | An unknown alert still writes nothing, and the order matches the drain's existing file-then-link path. |
| <a id="D-IRAS3"></a>`D-IRAS3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** A failed link write reports the filed item and unlinked alerts, and re-running the same command completes the link. **Rejected:** a held lock across both files, or an attached database. | 2026-12-18, designer | Two SQLite files cannot share one commit in WAL mode; an identical refile writes nothing and the link upsert is idempotent. |
| <a id="D-IRAS4"></a>`D-IRAS4` | **Designer's decision, from a filed request; the owner may overturn it.** `TILLR_ITEM_ID` becomes a default `--blocked-by` only when it names a stored item, checked in the filing transaction; otherwise the request files without it and prints a notice. Explicit `--blocked-by` values are still refused when missing. **Rejected:** skipping the default for all alert-linked or triage filings, changing what `TILLR_ITEM_ID` carries, or requiring `--independent`. | 2026-12-23, designer | Triage runs carry an alert ID in `TILLR_ITEM_ID`. This fixes every run whose ID is not an item and keeps real lane dependencies. |
