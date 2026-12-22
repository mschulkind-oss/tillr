---
title: "Headless roadmap-sync and pluggable origin-watch: implementation plan seed"
status: draft
stage: DESIGN
updated: 2026-12-22
tags:
  - tillr
  - plan
  - sync
  - origin
  - bridge
summary: "Companion plan seed for [[origin.watch]] settings, drain supervision with idle wake and transient-failure retry, and the yolo-jail pilot, distinguishing the standalone fast-forward milestone from end-to-end ticket closeout."
next: "Turn hrs4 and hrs5 into an implementation plan once headless-roadmap-sync.md is scheduled for planning."
depends-on:
  - headless-roadmap-sync.md
  - external-ticket-bridge-plan.md
  - external-origin-commit-lifecycles-plan.md
vantage:
  status-chip: true
---

# Headless roadmap-sync and pluggable origin-watch: implementation plan seed

**Status:** 2026-12-22 — seeded during design for [headless-roadmap-sync.md](./headless-roadmap-sync.md) (`D-HRS1` to `D-HRS5`); not a hand-off, and the `plan` seat owns the final task breakdown. The design wins on behavior.

## Milestones and pilot sequence

Two milestones are distinct on `bd06d2c90664` (2026-12-22):

- **Milestone 1 — Standalone origin-watch and fast-forward (`hrs3`–`hrs6`):** Ships on its own without waiting for origin reconciliation. An idle drain wakes on `origin.pushed`, fetches and fast-forwards trunk (retrying transient fetch/fast-forward failures on its own backoff without a second push), and runs the existing `observeTrunk` and `refreshDocuments` (`tillr-item sync`) against the new tip.
- **Milestone 2 — End-to-end item settlement and external ticket closeout (`hrs1` + `hrs2` + Milestone 1):** Requires the remaining origin reconciliation tasks (`eoc2`–`eoc6`) in [external-origin-commit-lifecycles-plan.md](./external-origin-commit-lifecycles-plan.md) to land. Moving trunk in Milestone 1 is the whole handoff; no extra glue is needed here once those tasks land.

1. **`hrs1` - Origin reconciliation (external dependency — not yet built; not this plan's work).** Tracked under [external-origin-commit-lifecycles-plan.md](./external-origin-commit-lifecycles-plan.md) (`eoc1`–`eoc6`). Verified on `bd06d2c90664` (2026-12-22): `enqueueResolvedOnCommit` exists in `tools/tillr-item/item/state.go` and `tools/tillr-item/item/lifecycle.go`, while `origin_reconcile_cursor`, the pure matcher, and the drain reconciliation pass (`eoc3`–`eoc6`) are not yet built (`rg -n 'origin_reconcile_cursor|originreconcile' --type go -l tools` returns nothing). Milestone 1 (`hrs4`–`hrs5`) does not wait on `hrs1`; Milestone 2 (automatic `resolved-elsewhere` item settlement and ticket closeout) activates once `eoc2`–`eoc6` land.
2. **`hrs2` - Ticket bridge (built on trunk; not this plan's work).** Built under [external-ticket-bridge-plan.md](./external-ticket-bridge-plan.md) (`tillr-bridge`, `tillr-bridge-flapboard`, `.tillr/local.toml` overlay, and `tools/tillr-drain/internal/ticketbridge` supervision); its outbox delivers closeout updates once `hrs1` settles items.
3. **`hrs3` - `tillr-bridge origin-watch` (built).** `runOriginWatch` in `tools/tillr-bridge/origin_watch_cmd.go` and `tools/tillr-bridge/originwatch/originwatch.go`, added in `7482cf1e` and trimmed in `ceb97849`.
4. **`hrs4` - `[[origin.watch]]` settings (`D-HRS3`, Milestone 1).** In `tools/tillr/settings`: add `origin` to the known tables in `read`, parse and validate entries as [Section 2](./headless-roadmap-sync.md#2-configuration-d-hrs3) states (reusing the adapter-path rule from `parseTicketBridge`), accept `origin` in `overlayLocal` with the ticket bridge's merge rule, and name the watchers in `StartupLine`. Tests: one valid tracked entry of each mode, each refusal in the validation list, a local-only entry, a name declared in both files, and `StartupLine` output.
5. **`hrs5` - Drain supervision, idle wake, fast-forward and transient-failure retry (`D-HRS4`, `D-HRS5`, Milestone 1).** Follow `tools/tillr-drain/internal/ticketbridge` and respect `tools/tillr-drain` `TestArchitecture` (put watcher supervision and the pure pending-sync/classification state machine in an `internal/` package such as `tools/tillr-drain/internal/originwatch`, with minimal wiring in `drain/` and no new domain file or extra `struct Loop` ceilings). Supervise one `tillr-bridge origin-watch` child per entry in its own process group (`tools/tillr/procgroup`) with `--since-sha` seeded from current local trunk `T` and `5s`–`300s` restart backoff; refuse loop start on a non-landing definition or when `pushDestination` cannot resolve a target while a watcher is configured. On a valid `origin.pushed` line, arm pending sync immediately (clearing any backoff), wake an idle loop (`waitForTrigger` and `idleUnchanged`), fetch once per pass and fast-forward trunk (`git merge --ff-only FETCH_HEAD`) before planning and before `observeTrunk` / `refreshDocuments`, and record the five events (keeping `drain.origin-watch-exited`, `drain.origin-watch-line-skipped`, and `drain.origin-fetch-failed` non-waking in `isIdleTelemetryEvent`). On a failed fetch or refused fast-forward, keep pending sync armed and retry in the drain on `5s`–`300s` exponential backoff wired into `waitForTrigger`'s next-expiry deadline; clear pending sync on `already-contained`, `fast-forwarded`, or `diverged`.
   - **Tests for `hrs5` (fake watcher adapter against a bare-repo remote):**
     - **Idle wake:** emit one `origin.pushed` line while the loop is idle in `waitForTrigger`; verify the loop wakes immediately (without waiting for the fallback poll timer) and fast-forwards trunk.
     - **Transient-failure recovery without a second push:** emit one `origin.pushed` line while `git fetch` or `git merge --ff-only` fails (for example a temporarily dirty main checkout or unreachable remote); clear the fault with no second push and verify the idle drain wakes on its backoff schedule and fast-forwards trunk automatically.
     - **Classification and coalescing:** `already-contained`, `fast-forwarded`, `diverged` (verifying trunk is untouched and retries stop), multiple entries coalescing into one fetch per pass, and a second event arriving while a fetch is in flight triggering one follow-up pass.
     - **Supervision and hygiene:** undecodable or wrong-kind stdout line (`drain.origin-watch-line-skipped`, does not wake an idle loop), child exit and restart with backoff (`drain.origin-watch-exited`), startup refusal on unresolvable `pushDestination` or non-landing definition, and process-group teardown on loop stop.
6. **`hrs6` - `yolo-jail` pilot (Milestone 1).** Run the watcher in `yolo-jail` both under its drain and as a persistent `--wait` watcher followed by `git pull --ff-only`, as [Section 3](./headless-roadmap-sync.md#3-drain-supervision-wake-fast-forward-and-retry-d-hrs2-d-hrs4-d-hrs5) describes. A Flapboard push-stream adapter is a later `mode = "adapter"` entry with no core change.

The earlier seed's step for hook-enforced check-ins is not this design's work: harness enforcement was split under [External ticket bridge, `D-ETB11`](./external-ticket-bridge.md#45-manual-ticket-linking-and-harness-enforcement-are-four-separate-parts-d-etb11) and blocking turn-end hooks were deferred by the owner in `D-ETB13`.
