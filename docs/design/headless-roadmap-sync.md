---
title: "Whale-judged roadmap coordination and pluggable origin-watch"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - design
  - sync
  - origin
  - adapters
  - bridge
summary: "Inbound external tickets never reach the public roadmap by blind automation; they enter through the ticket bridge's intake doors and a judged edit. Outbound, configured [[origin.watch]] entries run tillr-bridge origin-watch under the drain; each origin.pushed event wakes an idle drain to fetch and fast-forward trunk (with drain-owned retry on transient failure), handing off to document sync today and origin reconciliation once it lands."
next: "Complete the implementation plan and build hrs4 ([[origin.watch]] settings) and hrs5 (drain supervision, wake, fast-forward and retry), then pilot in yolo-jail."
depends-on:
  - external-ticket-bridge.md
  - external-origin-commit-lifecycles.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Whale-judged roadmap coordination and pluggable origin-watch

**Status:** Decided 2026-12-22 with zero open questions. Every decision in the [Decision Ledger](#5-decision-ledger) is the designer's, made under standing rulings, and the owner may overturn any of them. Partly built, verified on `bd06d2c90664` (2026-12-22): `tillr-bridge origin-watch` exists (`runOriginWatch` in [`tools/tillr-bridge/origin_watch_cmd.go`](../../tools/tillr-bridge/origin_watch_cmd.go) and [`tools/tillr-bridge/originwatch/originwatch.go`](../../tools/tillr-bridge/originwatch/originwatch.go), added in `7482cf1e` and trimmed in `ceb97849`), the `[[tickets.bridge]]` core, Flapboard adapter and drain supervisor exist, and `enqueueResolvedOnCommit` exists in [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go) and [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go). Not built on `bd06d2c90664`: `rg -n 'origin\.watch|origin_watch|OriginWatch' --type go -l tools` lists only files under `tools/tillr-bridge/`, so neither `[[origin.watch]]` settings nor drain supervision/fast-forward exists; `read` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) refuses `[origin]` as an unknown table; and `rg -n 'origin_reconcile_cursor|originreconcile' --type go -l tools` prints nothing, so the origin reconciliation pass (`eoc3`–`eoc6` of [External origin-commit lifecycles](./external-origin-commit-lifecycles.md)) that this design hands off to is not yet built.

**Needs your ruling:** None.

> **In short.** Untrusted external tickets never reach the public roadmap by blind automation: they enter tillr through the ticket bridge's intake doors, and the roadmap changes only through a judged edit. In the reverse direction, each configured `[[origin.watch]]` entry runs `tillr-bridge origin-watch` under the drain; receiving `origin.pushed` immediately wakes an idle drain to fetch and fast-forward trunk (with drain-owned backoff retries on transient fetch or fast-forward failures), keeping trunk and synced documents current today and handing off to origin reconciliation once it lands.

**Reads with:** [`headless-roadmap-sync-plan.md`](./headless-roadmap-sync-plan.md) (companion implementation plan seed), [External ticket bridge](./external-ticket-bridge.md) (`[[tickets.bridge]]` intake doors, `.tillr/local.toml` overlay, and outbox delivery), and [External origin-commit lifecycles](./external-origin-commit-lifecycles.md) (the `DECIDED`, not-yet-built origin reconciliation pass that settles items and closes tickets after trunk advances).

---

## Words this document uses

- **Whale:** the coordinating AI session that operates tillr for the owner ([defined in the authority reference](../reference/authority-not-approval.md#terms)).
- **Remote tip:** the commit the remote branch that trunk pushes to currently points at. The remote and branch are the ones `pushDestination` in [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) resolves: `[push] remote` and `ref`, each defaulting to the trunk branch's configured upstream.
- **`origin.pushed` event:** one JSON line on the watcher's standard output saying the remote tip moved. Its fields are the `Event` struct in [`tools/tillr-bridge/originwatch/originwatch.go`](../../tools/tillr-bridge/originwatch/originwatch.go): `kind`, `repo`, `ref`, `sha`, `etag`, `source` and `timestamp`.
- **Conditional poll:** an HTTP request carrying `If-None-Match` with the last response's ETag (a version tag the server returns). GitHub answers `304 Not Modified` when nothing changed, and a `304` does not count against its REST rate limit.
- **Fast-forward:** moving a branch to a later commit that already contains it, with no merge commit (`git merge --ff-only`).
- **Origin reconciliation:** the `DECIDED` (not yet built) drain pass that settles items fixed by commits landed outside this drain, defined in [External origin-commit lifecycles](./external-origin-commit-lifecycles.md).

---

## 1. Architecture and trust boundary (`D-HRS1`)

Two directions, two trust levels.

```mermaid
flowchart LR
    subgraph In["Inbound: untrusted"]
        TB["[[tickets.bridge]] adapter"]
    end
    subgraph Out["Outbound signal: trusted"]
        OW["[[origin.watch]]\ntillr-bridge origin-watch"]
    end
    TB -- "ticket" --> DOOR["Intake doors\n(request / idea / triage)"]
    DOOR -- "item, then judged edit" --> RM["Tracked roadmap"]
    OW -- "origin.pushed\n(wakes idle drain)" --> FF["Drain: fetch +\nfast-forward trunk\n(drain retries failures)"]
    FF --> SYNC["observeTrunk +\nrefreshDocuments (built)"]
    FF -. "once built" .-> OR["Origin reconciliation\n(external-origin-commit-lifecycles)"]
    OR -. "outbox close / comment" .-> TB
```

**Inbound: external tickets are untrusted.** A ticket from another agent or a GitHub issue crosses a trust boundary. It enters tillr only through the bridge's intake doors ([External ticket bridge, inbound intake](./external-ticket-bridge.md#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4)), which file a request or idea item or run a read-only triage seat. It reaches the tracked roadmap only through a judged edit: the whale editing the roadmap directly, as [Operating rulings 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents) records, or an item's own seat whose change lands through the gate. Because steady-state work must not need the whale ([Operating rulings 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)), the second path is the ordinary one; the whale's direct edit is for exceptions. Nothing writes ticket text into a roadmap mechanically, and no tillr marker or tracker ID is ever written into tracked Markdown (ruling 3.9).

**Outbound signal: commits on the remote are trusted.** A commit already on the remote branch was landed by this drain, another machine's drain, or a person with push rights. It needs no judgment to pull; it only needs noticing. A commit is a stateless signal, so it never creates a ticket.

**Rejected alternatives.**

- A mechanical `roadmap-sync` committer that inserted external tickets under a roadmap heading and pushed. Built in `7482cf1e` as `tools/tillr-bridge/roadmapsync` with a `[roadmap_sync]` settings table, and removed in `ceb97849` ("drop blind roadmap-sync and focus on origin-watch coordination"). It put untrusted text into a public document with no judgment.
- An isolated-worktree rebase-and-retry loop for that committer. Not needed once the committer is gone.
- A headless LLM run that edits and pushes the roadmap for each inbound ticket. It is the blind committer with a model in the middle; the intake doors already route a ticket to a seat whose change goes through the gate.

## 2. Configuration (`D-HRS3`)

`[[origin.watch]]` is an array of tables under a new top-level `[origin]` table. Each entry maps one-to-one onto the existing `tillr-bridge origin-watch` flags, so the drain adds no watcher behavior of its own.

```toml
[[origin.watch]]
name = "gh-main"         # required; unique; lowercase letters, digits and '-'
mode = "gh-poll"         # required: "gh-poll" or "adapter"
owner = "mschulkind-oss" # gh-poll: required (--owner)
repo = "tillr"           # gh-poll: required (--repo)
branch = "main"          # optional (--branch); default: the branch pushDestination resolves
interval = "5m"          # gh-poll only (--interval); default 5m; at least 30s

[[origin.watch]]
name = "fb-stream"
mode = "adapter"
adapter = ["bin/tillr-origin-watch-flapboard", "--stream"]  # adapter: required (--adapter-cmd, then --adapter-arg each)
```

- **Validation.** The settings reader refuses: a missing or duplicate `name`; a `mode` other than `"gh-poll"` or `"adapter"`; `owner` or `repo` missing in `gh-poll` mode; `owner` or `repo` set in `adapter` mode; `adapter` missing, empty, or set in `gh-poll` mode; `interval` set in `adapter` mode, unparseable, or under `30s`; any other key. `adapter` paths follow the same rule as a ticket bridge's `adapter` (`parseTicketBridge` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)): a bare command name or a repository-relative path that stays inside the repository. Today `read` in that file refuses the whole `[origin]` table because `origin` is not in its known-table list.
- **Machine-local activation.** `[[origin.watch]]` may also be declared in the untracked `.tillr/local.toml` overlay, with the same keys, validation and merge rule a ticket bridge uses there ([External ticket bridge, machine-local activation](./external-ticket-bridge.md#21-machine-local-activation-in-tillrlocaltoml-d-etb10)): tracked entries first, then local ones; a `name` declared in both files is refused naming the watcher and both files; a local entry never edits or disables a tracked one. `overlayLocal` in [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go) gains `origin` as its fourth accepted table.
- **Inert rule.** With no `[[origin.watch]]` entry in either file, the drain starts no watcher and behaves identically to today.
- **Startup line.** `StartupLine` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) names the configured watchers (`origin.watchers=[...]`), matching `tickets.bridges`.
- **Credentials.** `gh-poll` uses the `gh` login already on the machine. Neither settings file holds a credential.

## 3. Drain supervision, wake, fast-forward and retry (`D-HRS2`, `D-HRS4`, `D-HRS5`)

**The watcher command (`D-HRS2`).** `tillr-bridge origin-watch` polls `repos/{owner}/{repo}/commits/{branch}` through `gh api -i` with a conditional poll (`GHPoller.Poll`), or reads NDJSON events from an external adapter (`AdapterWatcher.Stream`). It emits an `origin.pushed` line only when the branch's commit differs from the last one seen, and `--since-sha` seeds that comparison. Because `GHPoller.Poll` records the new SHA and ETag as soon as it emits the line, and an external push-stream adapter emits each push once, **the watcher is strictly stateless with respect to local git**: it will not re-emit the same SHA while the remote tip stays unchanged. It needs no public endpoint or webhook secret, so it runs in a jail or on a laptop, and a webhook, `post-receive` hook or Flapboard push stream can later replace polling as an `adapter` entry with no core change.

**Supervision (`D-HRS4`).** When `tillr-drain loop` starts and at least one `[[origin.watch]]` entry is configured:

- If the definition is non-landing (`l.nonLanding`) or `pushDestination` cannot resolve the remote and branch, the loop refuses to start with an error naming the first entry: a watcher with no trunk or nowhere to fetch from would otherwise do nothing silently.
- The drain starts one `tillr-bridge origin-watch` child per entry, each in its own process group through `tools/tillr/procgroup`, passing `--since-sha` set to the current local trunk tip `T`. Seeding from local trunk `T` (rather than `refs/remotes/<remote>/<branch>`) ensures that a restart after an interrupted fast-forward or dirty checkout still notices a remote tip ahead of `T`, works even when no remote-tracking ref exists yet, emits nothing when `T` equals the remote tip, and causes at most one no-op `already-contained` fetch when `T` is ahead of the remote.
- On child exit or stream error, the drain appends a `drain.origin-watch-exited` event carrying `(entry, exit_code, stderr_tail)` (the last `2 KiB` of standard error) and restarts the child with exponential backoff from `5s` doubling to a `300s` cap (`5s`, `10s`, `20s`, `40s`, `80s`, `160s`, `300s`), re-seeding `--since-sha` from the current local trunk `T`. Stopping the loop terminates every child's process group.
- **No alarm for a failing watcher or failing fetch.** Every alarm must name its responder ([Operating rulings 3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm)), and a down watcher loses nothing: the next after-land push that finds the remote moved is refused as non-fast-forward (`classifyPushFailure` in [`tools/tillr-drain/drain/push_state.go`](../../tools/tillr-drain/drain/push_state.go)), and the drain's existing remote-sync repair handles it (`fileOrUpdateRemoteSyncItem` in [`tools/tillr-drain/drain/remote_sync_filing.go`](../../tools/tillr-drain/drain/remote_sync_filing.go)). The watcher only makes that discovery earlier and lets an idle drain catch up.

**Pure decision vs. effectful shell and one-writer rules.**

- **Pure decision:** (1) classifying fetched tip `F` against local trunk `T` into `already-contained`, `fast-forward` or `diverged`; and (2) the in-memory pending origin-sync state machine holding `(requestedGen, entry, sha, attempt, nextRetryAt)` with exponential backoff (`5s` doubling to `300s`).
- **Effectful shell and one-writer ownership:** Watcher stdout reader goroutines only decode lines, update the pending-sync state under lock, and signal the loop wake; they never run `git`. All `git fetch` and `git merge --ff-only` calls execute sequentially inside the drain pass before planning and before `observeTrunk` / `refreshDocuments`, never concurrently with an active local landing. `origin_reconcile_cursor` and `external_ticket_outbox` are never written by this design.

**Receiving an event and waking an idle drain (`D-HRS5`).** The drain reads each child's standard output one line at a time:

- A line that does not decode as JSON, or whose `kind` is not `origin.pushed`, appends `drain.origin-watch-line-skipped` carrying `(entry, prefix)` (the first `512 bytes`), is ignored, and **never** arms pending sync or wakes an idle loop.
- Receiving a valid `origin.pushed` line immediately:
  1. updates the pending origin-sync state: increments `requestedGen`, records the triggering `entry` and `sha`, clears any active retry backoff (`attempt = 0`, `nextRetryAt = zero`) so the sync is due immediately; and
  2. schedules a pass and wakes an idle loop out of its trigger wait (`waitForTrigger` in [`tools/tillr-drain/drain/trigger.go`](../../tools/tillr-drain/drain/trigger.go)) without waiting for the fallback poll timer, and makes the idle-unchanged check (`idleUnchanged` in [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go)) report changed while a pending origin-sync is due so the idle fast-path enters the pass instead of returning to sleep.
- Valid events from several entries or bursts before the pass begins coalesce into one fetch-and-fast-forward attempt.

**Running the fetch and fast-forward, and retrying transient failures (`D-HRS5`).** On a pass where a pending origin-sync is due (`now >= nextRetryAt`), before planning and before `observeTrunk` / `refreshDocuments` (where origin reconciliation's trigger also runs once built, per [External origin-commit lifecycles, trigger and exclusion](./external-origin-commit-lifecycles.md#22-trigger-and-exclusion)), the drain snapshots `seenGen = requestedGen` and:

1. runs `git fetch <remote> <branch>` in the main checkout, and resolves `F = FETCH_HEAD` and local trunk `T`;
2. compares `F` with `T`:
   - **`already-contained`** (`F == T`, or `F` is an ancestor of `T`, including the drain's own pushes coming back): changes nothing and clears pending sync when `requestedGen == seenGen`;
   - **`fast-forward`** (`T` is a strict ancestor of `F`): runs `git merge --ff-only F` in the main checkout, appends `drain.origin-fast-forwarded` with `(from: T, to: F, entry)`, clears pending sync when `requestedGen == seenGen`, and lets the rest of the pass observe the moved trunk (`observeTrunk`, `refreshDocuments`, and normal trunk-moved wakes to background actors);
   - **`diverged`** (neither `T` nor `F` is an ancestor of the other): changes nothing, appends `drain.origin-diverged` with `(from: T, remote: F, entry)`, and clears pending sync when `requestedGen == seenGen` — retrying `--ff-only` against a diverged trunk cannot succeed, and the next after-land push takes the existing non-fast-forward repair path above.
3. If another valid `origin.pushed` arrived while this attempt was running (`requestedGen != seenGen`), pending sync stays armed with zero backoff so one coalesced follow-up pass runs immediately.

**Who retries transient failures.** Because `GHPoller` records the new SHA on emit and push-stream adapters emit each push once, **the drain owns retrying failed fetches and refused fast-forwards**:

- If `git fetch` fails or `git merge --ff-only F` is refused (for example a transient network error, a temporary git lock, or a dirty main checkout), the drain leaves trunk untouched, appends `drain.origin-fetch-failed` carrying `(entry, sha, error, attempt, next_retry_at)`, and **keeps the pending origin-sync armed**.
- The drain advances `attempt` and sets `nextRetryAt = now + backoff(attempt)` with exponential backoff from `5s` doubling to a `300s` cap (`5s`, `10s`, `20s`, `40s`, `80s`, `160s`, `300s`).
- `nextRetryAt` is included in the idle loop's wake deadline (`nextExpiry` in `waitForTrigger`), so an idle drain wakes and retries automatically when `nextRetryAt` arrives — recovering from a transient fetch error or a cleaned checkout **without a second remote push**.
- While `now < nextRetryAt`, passes triggered by unrelated work do not re-run the failing fetch prematurely; a fresh valid `origin.pushed` event clears the backoff and wakes the loop immediately.
- Retrying stops as soon as an attempt reaches `already-contained`, `fast-forwarded`, or `diverged`, or the loop stops.
- Diagnostic events (`drain.origin-watch-exited`, `drain.origin-watch-line-skipped`, `drain.origin-fetch-failed`) are treated as idle-telemetry events (`isIdleTelemetryEvent` in [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go)) so recording a failure never wakes an idle loop prematurely or hot-loops during the backoff window.
- **Forbidden:** this path never runs a non-fast-forward merge, rebase, reset, or `git push`.

**Handoff to document sync (built) and origin reconciliation (not yet built).** Moving trunk is the entire handoff, and what happens after trunk fast-forwards depends cleanly on what is built on the tree:

- **On the candidate tree today (`bd06d2c90664`):** once trunk fast-forwards, the drain's existing `observeTrunk` updates `trunk_history.observed_tip` and `refreshDocuments` runs `tillr-item sync`, keeping local trunk and tracked roadmaps/design documents synchronized. In `tools/tillr-item`, `enqueueResolvedOnCommit` already exists to enqueue `external_ticket_outbox` rows on `resolved-elsewhere` (`commit:<sha>`), and `tillr-bridge` already drains that outbox — only the origin reconciliation pass connecting a trunk advance to `resolved-elsewhere` settlement is not yet built.
- **Once [External origin-commit lifecycles](./external-origin-commit-lifecycles.md) (`D-EOC1`–`D-EOC6`, currently `stage: DECIDED`, not yet built) lands:** its origin reconciliation pass triggers whenever trunk `HEAD` differs from `origin_reconcile_cursor.cursor_sha` ([trigger and exclusion](./external-origin-commit-lifecycles.md#22-trigger-and-exclusion)), matches external commits against open items, settles them `resolved-elsewhere` with `commit:<sha>`, and invokes `enqueueResolvedOnCommit` so `tillr-bridge` comments on or closes the linked external tickets ([lifecycle transitions](./external-origin-commit-lifecycles.md#4-lifecycle-transitions-post-land-hooks-and-trunk-actions-d-eoc1-d-eoc4)). This design owns none of those steps or their tables, and requires no change when origin reconciliation lands.

**Without a drain.** A whale or a person can run the same command as a persistent watcher, `tillr-bridge origin-watch --owner <o> --repo <r> --wait --since-sha "$(git rev-parse HEAD)"`, and run `git pull --ff-only` when it exits. That is the `yolo-jail` pilot's shape.

## 4. What done looks like

Two milestones are distinct: standalone fast-forward ships with this design alone; end-to-end item settlement and external ticket closeout activate automatically once [External origin-commit lifecycles](./external-origin-commit-lifecycles.md) lands.

**Milestone 1 — Standalone origin-watch and fast-forward (owned by this design):**

- A repository with no `[[origin.watch]]` entry in `.tillr.toml` or `.tillr/local.toml` runs identically to today, with no extra process.
- With a configured `gh-poll` or `adapter` entry, an **idle** drain wakes on `origin.pushed` without waiting for a fallback poll, fetches the remote, fast-forwards trunk, records `drain.origin-fast-forwarded`, and runs `observeTrunk` and `refreshDocuments` at the new tip; an unchanged remote under `gh-poll` costs `304` responses only.
- After a transient fetch failure or refused fast-forward (such as a temporarily dirty main checkout), the drain records `drain.origin-fetch-failed` and retries on its own `5s`–`300s` backoff schedule, fast-forwarding an idle drain once the fault clears **without a second remote push**.
- A diverged trunk is never merged, rebased, or pushed by this path; `drain.origin-diverged` is recorded, retries stop, and existing push repair owns reconciling diverged history.
- `yolo-jail` runs the same `tillr-bridge origin-watch` command, with or without a drain.

**Milestone 2 — End-to-end item settlement and external ticket closeout (depends on [External origin-commit lifecycles](./external-origin-commit-lifecycles.md) `eoc2`–`eoc6`):**

- After Milestone 1 fast-forwards trunk on an external push, origin reconciliation settles any matched open item to `resolved-elsewhere` (`commit:<sha>`), `enqueueResolvedOnCommit` enqueues `external_ticket_outbox`, and `tillr-bridge` comments on or closes the linked external ticket with zero whale involvement and zero extra code in this design.

## 5. Decision ledger

Every row is a designer's decision; the owner may overturn any of them. None is an owner ruling.

| ID | Decision | Rejected | Decided | Section | Built |
| --- | --- | --- | --- | --- | --- |
| <a id="OQ-HRS1"></a>[`OQ-HRS1`](#OQ-HRS1) | Settled by the designer on 2026-12-13 under [Operating rulings 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents): inbound roadmap edits are judged edits, never a mechanical `roadmap-sync` committer. | Heading-targeted auto-insertion; headless LLM auto-push of external tickets. | 2026-12-13, designer | [Section 1](#1-architecture-and-trust-boundary-d-hrs1) | Yes: `ceb97849` removed the committer |
| <a id="OQ-HRS2"></a>[`OQ-HRS2`](#OQ-HRS2) | Settled by the designer on 2026-12-13 as superseded by [`OQ-HRS1`](#OQ-HRS1): with no blind committer, no rebase-retry loop is needed. | Isolated-worktree rebase-and-retry committer. | 2026-12-13, designer | [Section 1](#1-architecture-and-trust-boundary-d-hrs1) | Yes: nothing to build |
| <a id="D-HRS1"></a>`D-HRS1` | External tickets reach the roadmap only through the bridge's intake doors and a judged edit (the whale's direct edit for exceptions, otherwise a seat's landed change); no `[roadmap_sync]` table exists; no tillr marker or tracker ID in tracked Markdown. | A `[roadmap_sync]` table; whale-only roadmap edits for every ticket (contradicts ruling 1.1). | 2026-12-22, designer | [Section 1](#1-architecture-and-trust-boundary-d-hrs1) | Yes (verified 2026-12-22 on `bd06d2c90664`): `.tillr.toml` has no `[roadmap_sync]` table and names its roadmap under `[sync] roadmaps`, `read` in `tools/tillr/settings/settings.go` refuses `[roadmap_sync]` as an unknown table, and `ls tools/tillr-bridge` shows no `roadmapsync` directory |
| <a id="D-HRS2"></a>`D-HRS2` | Remote commits are noticed by stateless `tillr-bridge origin-watch`: conditional `gh api` polling or an NDJSON adapter, emitting `origin.pushed` only on a changed commit. | A webhook server or host tunnel as the first source (needs public infrastructure); stateful ack protocol in the watcher. | 2026-12-13, designer | [Section 3](#3-drain-supervision-wake-fast-forward-and-retry-d-hrs2-d-hrs4-d-hrs5) | Yes: `7482cf1e`, trimmed in `ceb97849` |
| <a id="D-HRS3"></a>`D-HRS3` | `[[origin.watch]]` entries (`name`, `mode`, `owner`, `repo`, `branch`, `interval`, `adapter`) map onto the command's flags; accepted in `.tillr.toml` and the `.tillr/local.toml` overlay under the ticket bridge's merge rule; inert when absent. | A separate watcher config file; environment-variable activation. | 2026-12-22, designer | [Section 2](#2-configuration-d-hrs3) | No |
| <a id="D-HRS4"></a>`D-HRS4` | The drain supervises one watcher child per entry in its own process group, seeds `--since-sha` from local trunk `T`, restarts it with `5s`–`300s` backoff, records each exit, and refuses to start on a non-landing definition or unresolvable fetch target. No alarm for a failing watcher or fetch. | An alarm with no responder; running the watcher in-process; seeding `--since-sha` from `refs/remotes/<remote>/<branch>` (misses an unapplied fast-forward across restart). | 2026-12-22, designer | [Section 3](#3-drain-supervision-wake-fast-forward-and-retry-d-hrs2-d-hrs4-d-hrs5) | No |
| <a id="D-HRS5"></a>`D-HRS5` | A valid `origin.pushed` arms pending sync immediately and wakes an idle drain; the next pass fetches once and fast-forwards trunk only, clearing on `already-contained`, `fast-forwarded`, or `diverged`. Failed fetches or refused fast-forwards stay armed in the drain and retry with `5s`–`300s` backoff wired into the idle wake deadline (no second push needed). Moving trunk hands off to document sync today and to [External origin-commit lifecycles](./external-origin-commit-lifecycles.md) once built. | Waking only after fetch; waiting for a second watcher event after a transient failure (strands an idle drain); merging/rebasing on the event; duplicating reconciliation here. | 2026-12-22, designer | [Section 3](#3-drain-supervision-wake-fast-forward-and-retry-d-hrs2-d-hrs4-d-hrs5) | No |

---

## Companion plan seed

The build order and milestone split live in [`headless-roadmap-sync-plan.md`](./headless-roadmap-sync-plan.md).
