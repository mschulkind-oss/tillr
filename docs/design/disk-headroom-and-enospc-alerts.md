---
title: "Monitor /tmp and workspace disk headroom and raise immediate ENOSPC watch alerts"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-25
tags:
  - tillr
  - drain
  - watch
  - observatory
  - telemetry
  - reliability
  - design
summary: "Samples /tmp and workspace free space in tillr-drain telemetry, shows low headroom in tillr-view, wakes the operator on low /tmp space, and classifies ENOSPC in gate, heavy-proof and staging failures as an infrastructure fault. The alert reaches tillr-watch over the notify relay when the full disk also stops the state.db write."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/workspace-tmpfs-scratch.md
  - tillr-scheduling-and-notifications.md
vantage:
  status-chip: true
---

# Monitor `/tmp` and workspace disk headroom and raise immediate ENOSPC watch alerts

**Status:** 2026-12-25. Nothing built. Code claims checked on `0842e8647f3571e1ed86273c4e29b1efd82ebd79`.

> **In short.** `tillr-drain` will record how much space is left on `/tmp` and on the workspace filesystem. `tillr-watch` will wake the operator when `/tmp` runs low, and again when a gate, heavy proof or lane staging fails because a disk is full. If the full disk also stops the drain from writing `state.db`, the alert travels over the existing in-memory notify relay, which needs no disk write.

**Why it matters.** The operator request behind this design reports a 6-hour red-trunk outage on 2026-12-22: `/tmp` fell to 29 MiB free, gates and proofs failed, and no disk alarm fired.

**The shape.** One free-space sampler, two watch rules, one ENOSPC classifier used at three failure boundaries, and one direct delivery path for the case where the event cannot be stored.

**Cost.** Two new event kinds, two shipped watch rules, one notify topic, one optional notify frame field, and one optional JSON field in each of two `tillr-view` outputs. No schema migration.

**Start at [Section 6](#6-delivery-when-the-event-cannot-be-stored-d-dh6)**, the direct delivery path. The rest follows existing patterns.

**Needs your ruling:** None. Every row in the [decision ledger](#8-decision-ledger) is a designer's decision made from the operator request. The owner may overturn any of them.

**Reads with:** the [build plan](./disk-headroom-and-enospc-alerts-plan.md), [RAM-backed `/tmp` for tillr's workspace](../reference/workspace-tmpfs-scratch.md), [Alert deduplication and reminder lifecycle](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md), and the [roadmap](../roadmap.md).

## Terms

- **ENOSPC**: the operating system error "no space left on device".
- **Headroom**: the space an unprivileged process can still write on a filesystem.
- **Heavy proof**: the full check run on trunk after a landing.
- **Relay**: the local Unix-socket process that passes wake hints between tillr programs ([scheduling and notifications design](./tillr-scheduling-and-notifications.md)).
- **Waiter**: a running `tillr-watch wait`, which exits with a notice to wake the operator session.
- **Whale**: the session that operates the drain.
- **Direct alert** (coined here): a fault sent to the waiter inside a relay frame because it could not be stored.

## 1. Diagnosis

1. **The drain measures use, not headroom.** `SampleTmpUsage` and `tmpStatfsFromRaw` in [`tmp_usage.go`](../../tools/tillr-drain/internal/procguard/tmp_usage.go) use `Bfree`, record no free percentage, and do not sample the workspace. `recordTmpUsageIfDue` takes its first sample only after a one-minute baseline.
2. **The existing `/tmp` rule is slow and goes to triage.** [`drain-tmp-usage-high.toml`](../../tools/tillr-watch/rules/drain-tmp-usage-high.toml) needs 10 consecutive high samples and files an item. It does not wake the whale.
3. **The views show no headroom.** `readLatestSystemCPU` in [`system_cpu.go`](../../tools/tillr-view/system_cpu.go) feeds host CPU to the statusline and Observatory. Nothing equivalent exists for disk space.
4. **ENOSPC is only partly classified.**
   - *Gate:* [`tillr-gate`](../../tools/tillr-gate/run.go) already detects it. `newNoSpaceWriter` in [`enospc.go`](../../tools/tillr-gate/enospc.go) stops the check, and the result carries a `Cause` that starts with `infra-enospc:`. The drain raises no dedicated event or alert from it.
   - *Heavy proof:* `heavyHostNoSpace` in [`heavy_host_space.go`](../../tools/tillr-drain/heavyrun/heavy_host_space.go) has no callers: `rg 'heavyHostNoSpace' tools --glob '*.go'` returns only that file. A run without a verdict becomes "heavy proof ended unknown without a verdict" in [`heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go).
   - *Staging:* `holdStageFailed` in [`item_fault.go`](../../tools/tillr-drain/drain/item_fault.go) records an ordinary per-item hold.
5. **A full workspace silences the watch as well.** `state.db` and the watch's own `watch.db` share a directory (`SidecarPath` in [`sidecar.go`](../../tools/tillr/watch/sidecar.go)). When that filesystem is full, the drain cannot append the fault and the waiter cannot record an episode. The waiter then exits through `waitStoreFailure` in [`wait.go`](../../tools/tillr-watch/wait.go) with a general store error that does not name the disk.

## 2. Headroom telemetry (`D-DH1`)

Add a `drain.disk-headroom` sample beside the host CPU sample. `drain.tmp-usage` keeps its current job of naming the largest writers.

### 2.1 Computing free space

- Use `Bavail`, the blocks an unprivileged process can use. `Bfree` includes blocks reserved for root and would hide a full disk.
- Report the percentage as a whole number, rounded down. `compare` in [`expression.go`](../../tools/tillr/watch/expression.go) compares integers only, so a fractional value would make every threshold test false.
- Use 128-bit intermediate arithmetic from `math/bits`:

  ```go
  // 0 < free < total, so hi < total and Div64 cannot panic.
  hi, lo := bits.Mul64(free, 100)
  pct, _ := bits.Div64(hi, lo, total)
  ```

- Return 0 when `total` or `free` is 0, and 100 when `free >= total`.
- Convert blocks to bytes with `bits.Mul64` and cap the result at `math.MaxInt64`. Compute the percentage from the raw block counts, so capping does not distort it.
- Compare the device IDs of the two paths to fill `same_filesystem`.

### 2.2 The sample

```json
{
  "session_id": "sess-...",
  "tmp_path": "/tmp",
  "tmp_fstype": "tmpfs",
  "tmp_total_bytes": 17179869184,
  "tmp_free_bytes": 12884901888,
  "tmp_free_pct": 75,
  "workspace_path": "/workspace",
  "workspace_fstype": "btrfs",
  "workspace_total_bytes": 107374182400,
  "workspace_free_bytes": 64424509440,
  "workspace_free_pct": 60,
  "same_filesystem": false
}
```

- **Store:** `telemetry.db` only, like `drain.system-cpu`.
- **Cadence:** the first tick, then every 60 seconds, plus one sample whenever the drain classifies an ENOSPC fault.
- **Owner:** one `DiskHeadroomTracker` in `tools/tillr-drain/internal/telemetry/`, held on `processCPUTelemetry` beside `systemCPU` ([`procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go)). This adds no field to `Loop`.
- **One probe fails:** set that mount's three numbers to 0, log it, and store the other mount.
- **Both probes fail:** log it, skip the sample, and try again on the next tick.
- **The append fails:** log it and leave the last-sample time unchanged. If `/tmp` is low, use the direct path in [Section 6](#6-delivery-when-the-event-cannot-be-stored-d-dh6).
- **Tests:** a test binary with no injected probe does not sample the host.

## 3. Low `/tmp` rule (`D-DH2`)

Add `tools/tillr-watch/rules/host-tmp-space-low.toml`:

| Setting | Value |
| :--- | :--- |
| Reads | `drain.disk-headroom` |
| Thresholds | `min_free_bytes = 1073741824` (1 GiB), `min_free_pct = 10` |
| Pattern | `predicate_match`, `group_by = "global"`, so the first low sample fires |
| Fires when | `event.tmp_total_bytes > 0 and (event.tmp_free_bytes < threshold.min_free_bytes or event.tmp_free_pct < threshold.min_free_pct)` |
| Clears when | `event.tmp_total_bytes > 0 and event.tmp_free_bytes >= threshold.min_free_bytes and event.tmp_free_pct >= threshold.min_free_pct` |
| Delivery | `severity = "high"`, `remediation = "escalate"`, `receiver = "operator-session"` |

The `tmp_total_bytes > 0` guard keeps a failed probe from raising a false alarm. The guidance text names the free bytes and percentage, and points to `df -h`, the latest `drain.tmp-usage` writers, and deleted files that are still open (`lsof +L1`).

**A stored low sample must also wake the waiter.** `detectStoreChange` in [`wait.go`](../../tools/tillr-watch/wait.go) compares the `state.db` data version, so a row added only to `telemetry.db` does not count as a change. When a stored sample is below the default floor and the previous one was not, the drain publishes a `host.no-space` frame with no detail. The waiter treats that frame as a change and evaluates its rules at once.

Workspace headroom is sampled and shown, but gets no separate watch rule. The request asks for an alarm on `/tmp` only.

## 4. Showing low headroom in `tillr-view` (`D-DH3`)

- **Reader:** `readLatestDiskHeadroom` follows `readLatestSystemCPU`. It is read-only, returns nothing when there is no sample, and never creates a file. It finds `telemetry.db` the way the watch does (`telemetryDBPath` in [`telemetry_source.go`](../../tools/tillr/watch/telemetry_source.go)), which honors a configured second storage location. The view's current helper checks only beside `state.db`.
- **Low test:** a mount is low when its total is above 0 and it has less than 1 GiB or less than 10% free.
- **`tillr-view statusline --json`:** an optional `disk_headroom` object.
- **`tillr-view statusline` text:** unchanged while healthy. When low, it adds `tmp LOW 29 MiB (0%)`, `disk LOW …`, or both. When both paths share a filesystem, only the `tmp` label appears.
- **Observatory:** `GET /api/v1/snapshot` gains `disk_headroom` beside `system_cpu`, and the header bar gains a small headroom label that is highlighted when low.

The views read stored samples, so on a full workspace they may show the last sample that could be written. The direct alert covers that period.

## 5. Classifying ENOSPC (`D-DH4`, `D-DH5`)

### 5.1 One detector

`DetectHostNoSpace` goes in `tools/tillr-drain/internal/storelog/`, where both `heavyrun` and `drain` can use it. It replaces the uncalled `heavyHostNoSpace`. It checks, in this order:

1. **Structured cause:** a check result whose `Cause` starts with `infra-enospc:`. The gate already made this decision.
2. **Typed error:** `syscall.ENOSPC`, or a store error accepted by a new `store.IsNoSpace` helper. SQLite reports a full disk as `SQLITE_FULL`, with the text "database or disk is full", so matching ENOSPC alone would miss failed `state.db` writes.
3. **Text:** "no space left on device" in any letter case, in the error, the check detail or the check log. Read logs up to 1 MiB whole; for larger ones read the first and last 256 KiB. In the error text only, also match SQLite's "database or disk is full", because some drain errors keep the message and lose the type.

The bare word `ENOSPC` in text does not match, because test names contain it.

A match returns a `HostNoSpaceError` with the source, the check ID and one line of evidence up to 240 bytes. Its message always contains "no space left on device". A detached proof returns its error to the loop as text, so the phrase must survive that step.

### 5.2 The three boundaries

| Boundary | New behavior on a match |
| :--- | :--- |
| **Candidate gate** (`Steps.Gate` error, failed result or errored result) | Report the fault with source `gate`. Record the gate as errored, not failed, and hold the item through the existing `gateFault`. Do not record a gate refusal against the candidate, and do not blame the trunk or the installed gate. |
| **Heavy proof** (`HeavyRunner.RunAttempt`, then `heavy_loop.go`) | Check for a match after `judgeTip` and before the `EventFinishProof` step. Settle no red verdict, file no trunk repair, and return `HostNoSpaceError`. The loop reports source `heavy-proof` in place of `drain.heavy-fault`, and leaves the tip unproved so a later pass retries it. |
| **Lane staging** (`holdStageFailed`) | Report the fault with source `staging`. Keep the existing hold. |

**Report the fault before any other store write at that boundary.** `ProcessSteps.Gate` writes its judgment through `recordGateJudgment` before it returns ([`steps.go`](../../tools/tillr-drain/drain/steps.go)), and `holdStageFailed` writes the hold. On a full disk those writes fail and return early, so a report placed after them would never run.

**The proof supervisor can hit the same full disk.** A detached proof runs in its own process and returns its result through files under the repository's Git directory. If it cannot write its result file for lack of space, it reports the fault itself through [Section 6](#6-delivery-when-the-event-cannot-be-stored-d-dh6). The loop also classifies its own failures to write the proof's start files.

### 5.3 The event and its rule

A match appends `drain.host-no-space` to `state.db`:

```json
{
  "fault_id": "nospace-...",
  "source": "gate | heavy-proof | staging | store",
  "item_id": "item-...",
  "run_id": "run-...",
  "tip_sha": "...",
  "check_id": "go-affected",
  "detail": "write /tmp/tc-...: no space left on device",
  "first_at_ms": 1766620800000,
  "occurrences": 1,
  "tmp_free_bytes": 30408704,
  "tmp_free_pct": 0,
  "workspace_free_bytes": 64424509440,
  "workspace_free_pct": 60
}
```

- **Wake topic:** the event gets its own notify topic, `host.no-space`, in `topicsForEvent` ([`store/notify.go`](../../tools/tillr/store/notify.go)). An unlisted kind falls through to `queue.changed`.
- **No self-wake:** the drain subscribes to every topic (`subscribeWithAutoStart` in [`trigger.go`](../../tools/tillr-drain/drain/trigger.go)), and a topic it does not know wakes it. It must ignore `host.no-space`, or its own retries would start new passes.
- **Idle loop:** add the kind to `isIdleTelemetryEvent` ([`idle.go`](../../tools/tillr-drain/drain/idle.go)) with object type `host`. It reports a fault and changes no plan input, the same reason `drain.heavy-fault` is listed there.
- **Rule:** `tools/tillr-watch/rules/drain-host-no-space.toml` reads the event and fires on the first one, with `group_by = "global"`, `window = "1h"`, `severity = "high"`, `remediation = "escalate"` and `receiver = "operator-session"`. Faults from several lanes join one episode.

## 6. Delivery when the event cannot be stored (`D-DH6`)

A full workspace stops the drain's append and the waiter's own writes. The alert must therefore reach the operator without either one writing to disk. The relay can carry it: publishing to an open socket passes bytes between processes and writes no file.

```mermaid
flowchart TD
  F[Drain classifies ENOSPC] --> A{Append to state.db}
  A -->|stored| E[Relay wakes the waiter; rule opens an episode]
  A -->|disk full| P[Keep the fault in memory and publish it in a frame]
  P --> W[Waiter prints the alert and exits 0]
  P --> R[Retry the append on each tick]
  R -->|space returns| E
```

### 6.1 Drain side

1. **Keep it.** When the append fails and `store.IsNoSpace` accepts the error, hold the fault in memory. Keep one per source. A repeat raises `occurrences` and keeps the first `fault_id` and time. The holder sits beside `DiskHeadroomTracker`, with its own lock.
2. **Send it.** Publish at once with `notify.PublishContext` and a one-second limit. That call waits for the relay's acknowledgement and returns errors. The usual `notify.Publish` gives up after 5 ms and hides failures ([`notify.go`](../../tools/tillr/notify/notify.go)).
3. **Retry it.** On each telemetry tick, try the append again. While it still fails, publish again about once a minute. This reaches a waiter that attaches later, and covers a dropped frame.
4. **Settle it.** When the append succeeds, drop the fault from memory. The stored event opens the normal episode.
5. **Stop.** A store write that fails inside a pass normally stops the loop with a fault (`runPasses` in [`loop.go`](../../tools/tillr-drain/drain/loop.go)), so the retries may never run. Before the loop exits, try each held fault once more: append it, or publish it. If the error that stopped the loop is itself a full disk and no fault is held, publish one with source `store`.

Any other append error keeps its current handling. Log every failed append and failed publish.

**Frame format.** The topic is `host.no-space`. A new optional `Detail` string on `notify.Frame` carries the event kind and its JSON payload. Cap `Detail` at 2 KiB, shortening the evidence line first, so the frame stays under the relay's 4 KiB limit. `Seq` is 0, because no stored event exists. A frame for a stored event has `Seq` above 0 and no `Detail`.

**Low `/tmp` samples use the same path.** If `telemetry.db` rejects a sample for lack of space and `/tmp` is below the default floor, publish that sample as a direct alert. Do not keep it, because the next tick takes a fresh one.

### 6.2 Waiter side

1. **Receive.** Today the waiter uses a frame only as a wake-up and discards its content. Keep the content of a `host.no-space` frame with `Detail` in a small in-memory slot per event kind, so a frame that arrives during a pass is not lost. Skip the cooldown for it.
2. **Match.** Test the payload against the already loaded rule for that event kind, with its thresholds. A disabled rule stays quiet. Only a waiter for `operator-session` prints it.
3. **Print.** Write the normal notice for that rule, marked as not stored, with this advice: free space before re-arming, because the watch cannot save its own state either. Read and write no database.
4. **Exit 0**, the code for a delivered notice. With `--follow`, keep running and print each `fault_id` once.
5. **Keep the result.** The cleanup write (`EndWait`) will probably fail on the same full disk. Extend `endWaitCleanupResult` so that a disk-full cleanup error cannot replace a delivered notice with a store error.

**The waiter's own disk-full error is also an alert.** If any waiter store call fails and `store.IsNoSpace` accepts the error, print the `drain-host-no-space` notice with source `watch-store` and exit 0. If a direct alert is already in the slot, print that one. This covers a waiter that attaches after the disk filled, even if the drain has stopped.

### 6.3 Limits

- **One repeat is expected.** The operator may see the direct alert and, after space returns, the stored episode with the same `fault_id`. A repeat is better than a missed alert.
- **`--no-notify` turns off the relay.** The waiter then relies on its own disk-full error.
- **No waiter attached and the drain stops:** a waiter that attaches while the disk is still full raises the alert from its own failed write. If space returned first, that fault is lost, though the drain's log and its stop remain.
- **No relay and no room to start one:** a new relay needs to create a socket and lock file. The drain and the waiter both start the relay when they attach, normally before a disk fills.
- **The relay stays a hint for everything else.** The scheduling design makes SQLite the only authority for state. A direct alert changes no state. It tells the operator that state cannot be written.

## 7. Ownership, scope and done state

- **Writers:** the drain writes both new kinds. For a detached proof, only the loop appends the event; the supervisor may publish a direct alert. `tillr-watch` and `tillr-view` only read them.
- **Existing stores:** no migration. Without samples, the views omit the field and the rule stays quiet.
- **Never:** blame a candidate or a trunk commit for ENOSPC, report a fractional percentage, or let `tillr-view` create `telemetry.db`.

**Not included:**

- A separate workspace low-space alert.
- ENOSPC classification for base replay.
- A new hold reason, or automatic release of held items when space returns. That would be a new recovery policy, which the request does not ask for.
- Pausing gates while space is low.

**Done looks like this:**

1. The first drain tick records headroom for both filesystems.
2. A `/tmp` sample below 1 GiB or 10% wakes the operator, and a recovered sample clears the alert.
3. The statusline and Observatory show low headroom.
4. ENOSPC in a gate, heavy proof or staging raises `drain-host-no-space` and never counts as a test failure or an unknown verdict.
5. The same alert arrives when neither `state.db` nor `watch.db` can be written. The event is stored once after space returns.
6. Regression tests cover each of these.

## 8. Decision ledger

Each row is a designer's decision from the operator request, not an owner ruling. The owner may overturn any of them.

| ID | Decision | Reason |
| :--- | :--- | :--- |
| <a id="D-DH1"></a>`D-DH1` | Sample both filesystems into `telemetry.db` as `drain.disk-headroom`, on the first tick and every 60 seconds, using `Bavail` and whole-number percentages. | Matches the host CPU pattern. Watch rules compare integers only. |
| <a id="D-DH2"></a>`D-DH2` | Fire `host-tmp-space-low` on the first sample below 1 GiB or 10%, sent to the operator session. No workspace rule. | These are the floors and the scope named in the request. |
| <a id="D-DH3"></a>`D-DH3` | Show headroom in the statusline and Observatory. Statusline text changes only when space is low. | Keeps the healthy statusline as it is. |
| <a id="D-DH4"></a>`D-DH4` | Use one detector: structured cause, then typed error, then text. Record `drain.host-no-space` in `state.db`. | The gate already classifies its own checks. SQLite reports a full disk with a different error. |
| <a id="D-DH5"></a>`D-DH5` | Apply it to the gate, heavy proof and staging. Reuse existing holds. | These are the three boundaries in the request. A new recovery policy is outside it. |
| <a id="D-DH6"></a>`D-DH6` | When the event cannot be stored, send it in a relay frame, keep it in memory, and retry until it is stored. The waiter prints it without using a database, and treats its own disk-full error as the same alert. | The alert must survive the fault it reports. The relay needs no disk write, and both processes already use it. |

**Rejected for `D-DH6`:**

- *A marker file on another filesystem.* `/tmp` is the filesystem most likely to be full.
- *A reserved file deleted to make room.* Other writers can take the freed space before the event is stored.
- *Logging the failure only.* The waiter does not read the drain's log, so the operator would not be woken.
