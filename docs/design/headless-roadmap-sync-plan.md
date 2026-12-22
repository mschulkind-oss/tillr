---
title: "Headless roadmap-sync and pluggable origin-watch: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
tags:
  - tillr
  - plan
  - sync
  - origin
  - bridge
depends-on:
  - headless-roadmap-sync.md
summary: "Companion implementation plan for [[origin.watch]] settings, drain supervision with idle wake and transient-failure retry, and the yolo-jail pilot, distinguishing the standalone fast-forward milestone from end-to-end ticket closeout."
next: "Build hrs4 ([[origin.watch]] settings) and hrs5 (drain supervision, wake, fast-forward and retry), then run the hrs6 pilot."
vantage:
  status-chip: true
---

# Headless roadmap-sync and pluggable origin-watch: implementation plan

**Design:** [`headless-roadmap-sync.md`](./headless-roadmap-sync.md)

Every design choice is settled in the parent's [Decision Ledger](./headless-roadmap-sync.md#5-decision-ledger). No task below waits on an owner question. This plan separates the standalone origin-watch fast-forward milestone from the later end-to-end settlement and external ticket closeout milestone.

## Milestone map

- **Milestone 1 — Standalone origin-watch and fast-forward (`hrs3`–`hrs6`):** Ships without waiting for origin reconciliation (`hrs3` is already built on trunk in `7482cf1e` and `ceb97849` and retired from active dispatch under [`D-HRS2`](./headless-roadmap-sync.md#D-HRS2); `hrs4`–`hrs6` remain owed). A valid `origin.pushed` event wakes an idle drain, fetches once, and fast-forwards trunk. Transient fetch or fast-forward failures remain pending and retry on the drain's backoff schedule without requiring another push. The moved trunk is then observed by the existing document-sync path.
- **Milestone 2 — End-to-end item settlement and external ticket closeout (`hrs1` + `hrs2` + Milestone 1):** Requires the remaining origin reconciliation tasks (`eoc2`–`eoc6`) in [external-origin-commit-lifecycles-plan.md](./external-origin-commit-lifecycles-plan.md). Milestone 1's trunk move is the only handoff; this plan adds no reconciliation or outbox implementation.

## Tasks

### Task hrs1: Track the external origin reconciliation dependency
- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Keep origin reconciliation owned by [external-origin-commit-lifecycles-plan.md](./external-origin-commit-lifecycles-plan.md), with `eoc2`–`eoc6` unambiguously identified as the remaining prerequisite for automatic item settlement and external ticket closeout.
  - **c2:** Do not restate origin reconciliation as already running. On the current candidate tree, `enqueueResolvedOnCommit` exists but the `origin_reconcile_cursor` and drain reconciliation pass do not; the standalone `hrs4`–`hrs5` milestone therefore does not depend on completion of this task.

### Task hrs2: Track the ticket bridge dependency

This plan reuses the built `[[tickets.bridge]]` stack (`tools/tillr-bridge/`, `tools/tillr-drain/internal/ticketbridge`, and outbound `external_ticket_outbox` delivery specified in [`external-ticket-bridge.md`](./external-ticket-bridge.md)) with no duplicate bridge machinery in this plan. Automatic external ticket closeout happens only after the external origin reconciliation pass tracked by `hrs1` (`eoc2`–`eoc6` in [`external-origin-commit-lifecycles-plan.md`](./external-origin-commit-lifecycles-plan.md)) settles a matching item to `resolved-elsewhere` with `commit:<sha>` and invokes `enqueueResolvedOnCommit` (`tools/tillr-item/item/state.go`, `tools/tillr-item/item/lifecycle.go`); the built ticket bridge and outbox delivery alone do not claim that origin reconciliation is built. Because this dependency is already satisfied on trunk and the statements above are recorded here by the design seat, the `build` seat makes no code or `docs/design/` edit and closes this task via `no_change` once verified against `HEAD`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Verify against `HEAD` that the built `[[tickets.bridge]]` stack (`tools/tillr-bridge/`, `tools/tillr-drain/internal/ticketbridge`) and outbound `external_ticket_outbox` delivery ([`external-ticket-bridge.md`](./external-ticket-bridge.md)) are already in place and that no duplicate bridge machinery is added by this plan (no code or design-document edit required; close with `no_change`).
  - **c2:** Verify that this task block records that external ticket closeout runs only after the origin reconciliation pass tracked by `hrs1` (`eoc2`–`eoc6` in [`external-origin-commit-lifecycles-plan.md`](./external-origin-commit-lifecycles-plan.md)) settles a matching item to `resolved-elsewhere` with `commit:<sha>` (`enqueueResolvedOnCommit`), and that built ticket bridge delivery alone does not claim origin reconciliation is built (no code or design-document edit required; close with `no_change`).

### Task hrs3: Preserve the origin-watch command milestone

Already landed on trunk in `7482cf1e` and trimmed in `ceb97849`, implementing [`D-HRS2`](./headless-roadmap-sync.md#D-HRS2). Retired from active dispatch via designer reconciliation in response to `conflict-run-item-headless-roadmap-sync-hrs3-a2-n1` so `tillr item sync` closes this task instead of dispatching a no-op build; the heading stays unchanged to preserve the task's identity and `body_ref` anchor.

- **After:** none
- **Seat:** build
- **Cancelled by ruling:** `docs/design/headless-roadmap-sync.md#D-HRS2` - designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): both criteria (`c1`–`c2`) already landed on trunk in `7482cf1e` (trimmed in `ceb97849`) under [`D-HRS2`](./headless-roadmap-sync.md#D-HRS2), leaving no remaining repository diff for this task and answering `conflict-run-item-headless-roadmap-sync-hrs3-a2-n1`.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-bridge test ./originwatch -run 'GHPoller|AdapterWatcher' -count=1`
- **Criteria:**
  - **c1:** Satisfied on trunk (`7482cf1e`, trimmed in `ceb97849`): `run` in [`tools/tillr-bridge/main.go`](../../tools/tillr-bridge/main.go) dispatches `origin-watch` to `runOriginWatch` in [`tools/tillr-bridge/origin_watch_cmd.go`](../../tools/tillr-bridge/origin_watch_cmd.go), supporting `--mode` (`gh-poll` and `adapter`), `--owner`, `--repo`, `--branch`, `--interval`, `--since-sha`, `--once`, `--wait`, `--adapter-cmd`, and `--adapter-arg`, backed by `GHPoller` (`NewGHPoller`, `Poll` using conditional `If-None-Match` ETag polling) and `AdapterWatcher` (`Stream`, `scanEvents` for NDJSON streaming) in [`tools/tillr-bridge/originwatch/originwatch.go`](../../tools/tillr-bridge/originwatch/originwatch.go), with unit tests `TestGHPollerConditionalETagFlow`, `TestGHPollerSetLastSHASkipsInitialUnchangedTip`, `TestGHPollerErrorsOnUnexpectedStatus`, and `TestAdapterWatcherStream` in [`tools/tillr-bridge/originwatch/originwatch_test.go`](../../tools/tillr-bridge/originwatch/originwatch_test.go).
  - **c2:** Satisfied on trunk (`7482cf1e`, trimmed in `ceb97849`): the watcher is stateless with respect to local Git — `runOriginWatch` seeds `poller.SetLastSHA(*sinceSHA)` when `--since-sha` is supplied, `GHPoller.Poll` emits `KindOriginPushed` (`origin.pushed`) `Event` records only when the remote commit SHA changes and suppresses unchanged `304 Not Modified` or same-SHA polls, and `hrs5` owns drain-side retries of local fetch and fast-forward work.

### Task hrs4: Add `[[origin.watch]]` settings
- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./settings -run 'OriginWatch|Settings' -timeout 60s`
- **Criteria:**
  - **c1:** In `tools/tillr/settings`, accept tracked and `.tillr/local.toml` `[[origin.watch]]` entries, parse the keys and mode-specific defaults in [Section 2](./headless-roadmap-sync.md#2-configuration-d-hrs3), and reuse the ticket bridge's safe adapter-path rule.
  - **c2:** Refuse invalid, duplicate, cross-file-duplicate, or unknown entries with errors identifying the watcher and source as applicable; accept no entry as an inert no-op that starts no watcher.
  - **c3:** Report configured watcher names in `StartupLine` and cover tracked `gh-poll`, tracked `adapter`, local-only, cross-file duplicate, every validation refusal, and startup-line output in focused settings tests.
  - **c4:** Run `just format` and `just pack-sync`; commit the `yolo-packs/tillr/` mirror with the implementation.

### Task hrs5: Supervise origin watchers and fast-forward trunk
- **After:** hrs4
- **Seat:** tricky
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/originwatch ./drain -run 'OriginWatch|OriginSync' -timeout 60s && go -C tools/tillr-drain test . -run '^TestArchitecture$' -timeout 60s`
- **Criteria:**
  - **c1:** Follow `tools/tillr-drain/internal/ticketbridge` and satisfy `TestArchitecture`: keep watcher supervision and the pure pending-sync/classification state machine in an `internal/originwatch`-style package, wire them through existing `drain/` files, add no domain file or `Loop` field/mutex, and never widen an architecture ceiling.
  - **c2:** Start one process-group-isolated `tillr-bridge origin-watch` child per entry, seed `--since-sha` from current local trunk, restart failed children with `5s`–`300s` backoff, terminate every child group on loop stop, and refuse watcher startup for a non-landing definition or an unresolvable fetch target.
  - **c3:** A valid `origin.pushed` line immediately arms pending sync and wakes an idle loop. The wake reaches `waitForTrigger` and makes `idleUnchanged` enter a pass; malformed or wrong-kind lines only emit idle telemetry and do not wake the loop. Bursts and multiple entries coalesce to at most one fetch per pass.
  - **c4:** On a due pass, fetch exactly once and classify `FETCH_HEAD` against local trunk as `already-contained`, `fast-forward`, or `diverged`. Only a fast-forward runs `git merge --ff-only`; never merge, rebase, reset, or push in this path. Clear pending sync for all three terminal classifications, and run the existing observation/document refresh path after a successful trunk move.
  - **c5:** A failed fetch or refused fast-forward keeps pending origin sync armed, records failure telemetry, and retries with `5s`–`300s` exponential backoff through the idle wake deadline. Recovery must occur without a second remote push; unrelated passes before the deadline do not retry early, while a fresh valid event clears the backoff and wakes immediately.
  - **c6:** Focused fake-watcher and bare-remote tests prove: idle wake without fallback polling; recovery from one event after a temporary fetch or fast-forward failure; classification and coalescing; a follow-up event during an in-flight fetch; malformed-line non-wake; child restart and process-group teardown; startup refusal; and no second push required for retry recovery.
  - **c7:** Run `just format` and `just pack-sync`; commit the `yolo-packs/tillr/` mirror with the implementation.

### Task hrs6: Pilot in `yolo-jail`
- **After:** hrs5
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Run `tillr-bridge origin-watch` in `yolo-jail` under the drain and as a standalone persistent `--wait` watcher followed by `git pull --ff-only`.
  - **c2:** Verify a normal external push fast-forwards trunk in the pilot and that a transient retry recovers without repushing. A Flapboard push-stream adapter remains a later `mode = "adapter"` configuration, with no core change required.

The earlier seed's hook-enforced check-in step is outside this design: [External ticket bridge `D-ETB11`](./external-ticket-bridge.md#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11) owns harness enforcement, and its blocking turn-end hooks were deferred by `D-ETB13`.
