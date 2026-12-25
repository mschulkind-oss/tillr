---
title: "Monitor /tmp and workspace disk headroom and raise immediate ENOSPC watch alerts - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - disk-headroom-and-enospc-alerts.md
summary: "Four build tasks: headroom telemetry (dh1), ENOSPC classification and the drain half of direct delivery (dh2), watch rules and the waiter half of direct delivery (dh3), and tillr-view display (dh4). Regressions force the state.db append to fail on a full disk and assert that the alert still arrives."
---

# Implementation plan: monitor `/tmp` and workspace disk headroom and raise immediate ENOSPC watch alerts

**Design:** [`disk-headroom-and-enospc-alerts.md`](./disk-headroom-and-enospc-alerts.md)

**Tree surveyed at:** `0842e8647f3571e1ed86273c4e29b1efd82ebd79` (2026-12-25)

## Map and traps

**Telemetry and events**

- Watch rules compare integers only (`compare` in [`expression.go`](../../tools/tillr/watch/expression.go)). A fractional percentage makes every threshold test false.
- `drain.disk-headroom` goes to `telemetry.db`. Register it, then add it to [`contract.json`](../../tools/tillr/eventcontract/contract.json), [`event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), `isTelemetryKind`, `isIdleTelemetryEvent`, and the no-topic list in `topicsForEvent`. Check the telemetry kind lists in [`compact.go`](../../tools/tillr-store/compact.go) and [`disposition.go`](../../tools/tillr-drain/readiness/disposition.go) too.
- `drain.host-no-space` goes to `state.db`. Register it, add it to `contract.json`, `event-kinds.txt` and `isIdleTelemetryEvent`, and give it the topic `host.no-space`. Keep it out of `isTelemetryKind`.
- `tillr-watch` must not import `tillr-drain`. Mirror the kind names in [`wire.go`](../../tools/tillr-watch/internal/wire/wire.go).

**Disk-full behavior**

- SQLite reports a full disk as `SQLITE_FULL`, not ENOSPC. A test can force the real error without filling a disk: set `PRAGMA max_page_count` on the test connection to the current page count, then write.
- `state.db` and `watch.db` share a directory, so assume both fail together.
- `ProcessSteps.Gate` writes its judgment before it returns, and `holdStageFailed` writes the hold. Report the fault before either write.
- A failed store write inside a pass normally stops the loop. Do not rely on a later tick alone to deliver the alert.
- A detached heavy proof returns its error as text. Keep "no space left on device" in the message.

**Relay**

- `Frame`, `wireMsg`, `encodePubLine` and `dispatchPub` in [`notify.go`](../../tools/tillr/notify/notify.go) each copy fields by hand. Add `Detail` to all four.
- `notify.Publish` hides failures and gives up after 5 ms. Direct alerts use `PublishContext`.
- The drain subscribes to `"*"` and wakes on unknown topics ([`trigger.go`](../../tools/tillr-drain/drain/trigger.go)).
- The waiter discards frame content, and `detectStoreChange` ignores changes made only in `telemetry.db`.

**Repository limits**

- [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) allows no unlisted file in `tools/tillr-drain/drain/`, and caps `Loop` at 148 fields and 22 mutexes. Put new code in `internal/telemetry` and `internal/storelog`, and hold state on `processCPUTelemetry`. Each package's `doc.go` declares its allowed internal imports.
- [`triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) pins the shipped rules at 85: 34 `auto-item` and 51 `escalate`. This plan adds two `escalate` rules, making 87 and 53. Recount if another rule lands first.
- The pack keeps a copy of these modules. Run `just pack-sync` in every task and commit the result.

## Tasks

### Task dh1: Sample `/tmp` and workspace headroom

Implement [`D-DH1`](./disk-headroom-and-enospc-alerts.md#D-DH1). Add `disk_headroom.go` to `tools/tillr-drain/internal/telemetry/` with the arithmetic, the filesystem probe and `DiskHeadroomTracker`. Run the tracker from the same tick as `recordSystemCPUIfDue` in `procguard_bridge.go`. Register `drain.disk-headroom` everywhere listed above.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 120s ./eventcontract ./store ./watch && go -C tools/tillr-drain test -timeout 120s . ./internal/telemetry && go -C tools/tillr-drain test -timeout 120s ./drain -run 'TestDiskHeadroom|TestTelemetrySplit' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Percentages are exact whole numbers from 0 to 100, rounded down. Tests cover zero and negative input, `free >= total`, 9.9% (gives 9), 10.0% (gives 10), values near `math.MaxInt64` and `math.MaxUint64`, and a block-to-byte product that would overflow.
  - **c2:** The first tick stores a sample, later samples follow every 60 seconds, and an on-demand call stores one at once. If one probe fails, the other mount is still stored. If the append fails, the drain continues and the next tick retries.
  - **c3:** The sample goes only to `telemetry.db`, does not wake an idle loop, and leaves `drain.tmp-usage` unchanged.
  - **c4:** `TestArchitecture`, the event contract tests and `pack-sync-check` pass.

### Task dh2: Classify ENOSPC and deliver the fault from the drain

Implement [`D-DH4`](./disk-headroom-and-enospc-alerts.md#D-DH4), [`D-DH5`](./disk-headroom-and-enospc-alerts.md#D-DH5) and [Section 6.1](./disk-headroom-and-enospc-alerts.md#61-drain-side).

1. In `tools/tillr`: add `store.IsNoSpace`, the topic `host.no-space`, and the `Detail` frame field. Map `drain.host-no-space` to the topic. Define the direct-alert payload and its encoding once in `notify`, because `tillr-watch` cannot import `tillr-drain`.
2. In `tools/tillr-drain/internal/storelog/`: add `DetectHostNoSpace` and `HostNoSpaceError`. Remove the uncalled `heavyHostNoSpace`.
3. In `tools/tillr-drain/internal/telemetry/`: add the reporter that appends the event, or keeps, publishes and retries it.
4. Call the detector and reporter at the gate, heavy-proof and staging boundaries, in the detached proof supervisor, and before the loop exits.
5. Make the drain's own subscription ignore `host.no-space`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** dh1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 120s ./eventcontract ./notify ./store && go -C tools/tillr-drain test -timeout 120s . ./heavyrun ./internal/storelog ./internal/telemetry && go -C tools/tillr-drain test -timeout 120s ./drain -run 'TestHostNoSpace' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** The detector accepts an `infra-enospc:` cause, `syscall.ENOSPC`, a real `SQLITE_FULL` error, and both text forms where the design allows them. It rejects a test name that contains `ENOSPC`.
  - **c2:** Gate: the fault is reported with source `gate`, the gate is recorded as errored, and the item is held through `gateFault`. No gate refusal is recorded, and neither the trunk nor the installed gate is blamed.
  - **c3:** Heavy proof: the fault is reported with source `heavy-proof`. No red verdict, trunk repair, `drain.heavy-fault` or "unknown without a verdict" error is recorded, and the tip stays unproved. Staging: the fault is reported with source `staging` and the existing hold remains.
  - **c4:** **Forced append failure.** For each of the three sources, a test makes the `state.db` append fail with a disk-full error while a real relay runs. A subscriber receives one `host.no-space` frame with `Seq` 0 and the correct `fault_id`, source and evidence. In the gate and staging cases the frame arrives although the later judgment or hold write also fails.
  - **c5:** **Recovery and exit.** Once writes work again, the held fault is stored exactly once with its original `fault_id`. If the loop stops first, it publishes the fault before it exits. A proof supervisor that cannot write its result file publishes the fault itself.
  - **c6:** `Detail` survives the relay round trip, and a payload with an oversized evidence line still fits in one frame. A `host.no-space` frame starts no drain pass, and storing the event publishes no `queue.changed`.
  - **c7:** `TestArchitecture`, the event contract tests and `pack-sync-check` pass.

### Task dh3: Alert on low `/tmp` and ENOSPC, including on a full disk

Implement [`D-DH2`](./disk-headroom-and-enospc-alerts.md#D-DH2), the rule from [`D-DH5`](./disk-headroom-and-enospc-alerts.md#D-DH5), and the waiter half of [`D-DH6`](./disk-headroom-and-enospc-alerts.md#D-DH6).

1. Add `host-tmp-space-low.toml` and `drain-host-no-space.toml` to `tools/tillr-watch/rules/`, and update the rule counts.
2. In the drain's headroom tracker, publish a `host.no-space` frame with no detail when a stored sample first falls below the default floor. Publish the sample as a direct alert when it is low and cannot be stored.
3. In `wake.go` and `wait.go`, keep the content of a direct alert, match it against the loaded rule, print the notice without using a database, and exit 0. Treat a `host.no-space` frame without detail as a change that forces an evaluation.
4. Treat a disk-full error from any waiter store call as the `drain-host-no-space` alert. Stop a disk-full cleanup error from replacing a delivered notice.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** dh2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test -timeout 120s ./... -run 'TestHostTmpSpaceLow|TestDrainHostNoSpace|TestDirectAlert|TestShipped|TestWatchDepsExcludeUtilityModules' && go -C tools/tillr-drain test -timeout 120s ./internal/telemetry && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `host-tmp-space-low` fires on the first sample below 1 GiB or 10%, clears on the first recovered sample, ignores a failed probe, and honors threshold overrides. A running waiter reports a stored low sample without waiting for an unrelated `state.db` change.
  - **c2:** `drain-host-no-space` fires on the first event from each source, and faults from several lanes share one episode.
  - **c3:** **Alert on a full disk.** With writes to both `state.db` and `watch.db` failing as disk-full, a direct alert sent through a real relay makes `tillr-watch wait` print the `drain-host-no-space` notice, with its source and evidence, and exit 0. The failed cleanup write does not change that result.
  - **c4:** **Late waiter.** A waiter that starts when its store writes already fail as disk-full prints the same alert and exits 0. Any other store error keeps its current message and exit code.
  - **c5:** With `--follow`, one `fault_id` prints once. A disabled rule prints nothing, and a waiter for another receiver ignores the alert. A direct low-`/tmp` sample prints the `host-tmp-space-low` notice.
  - **c6:** The shipped-rule tests pass at 87 rules (34 `auto-item`, 53 `escalate`), `drain-tmp-usage-high` is unchanged, and `pack-sync-check` passes.

### Task dh4: Show headroom in the statusline and Observatory

Implement [`D-DH3`](./disk-headroom-and-enospc-alerts.md#D-DH3). Add `disk_headroom.go` to `tools/tillr-view/`, following `readLatestSystemCPU`. Use its result in `statusline.go`, in `serve.go` beside `wire["system_cpu"]`, and in `ObservatoryHeaderBar.tsx` beside `SystemCPUPill`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** dh1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test -timeout 120s . -run 'TestDiskHeadroom|TestStatusline' && npm --prefix tools/tillr-view/web test -- --run tests/observatory.test.tsx && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** The reader returns the newest sample, finds `telemetry.db` in a configured second storage location as the watch does, and returns nothing without creating a file when no sample exists.
  - **c2:** `statusline --json` includes `disk_headroom` when a sample exists. The text is unchanged while healthy, shows the low mounts when low, and shows one label when both paths share a filesystem.
  - **c3:** `GET /api/v1/snapshot` includes `disk_headroom`, and the header bar highlights it when low and omits it when absent.
  - **c4:** The Go and web tests and `pack-sync-check` pass, with the web build regenerated.
