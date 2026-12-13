---
title: "Whale-judged roadmap coordination and pluggable origin-watch"
status: accepted
stage: DESIGN
updated: 2026-12-13
tags:
  - tillr
  - design
  - sync
  - origin
  - adapters
  - bridge
summary: "Specifies distributed development with centralized external coordination: whale-judged inbound roadmap edits (never blind external-ticket auto-insertion) paired with pluggable origin-push watchers (starting with zero-quota-on-304 conditional-ETag gh api polling in tillr-bridge origin-watch) to pull, reconcile, and advance external ticket and GitHub issue lifecycles."
next: "Complete origin-reconcile -> external lifecycle advancement glue and pilot origin-watch in yolo-jail."
depends-on:
  - external-ticket-bridge.md
  - external-origin-commit-lifecycles.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Whale-judged roadmap coordination and pluggable origin-watch

**Status:** 2026-12-13. Settled architecture for `tillr` and `yolo-jail` coordination. Builds on [External ticket bridge](./external-ticket-bridge.md), [External origin-commit lifecycles](./external-origin-commit-lifecycles.md), and [Operating rulings §3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents).

> **In short.** **Inbound (untrusted external tickets → public roadmap)** requires whale judgment: `flapboard watch` wakes the whale, which reviews external tickets/issues and edits the repository roadmap directly (never via blind mechanical insertion). **Reverse (`origin/main` → local + external coordination)** uses pluggable `[[origin.watch]]` adapters (`tillr-bridge origin-watch`, starting with conditional-ETag `gh api` polling where `304 Not Modified` costs zero quota) so commits landing from any machine trigger `git pull`, `resolved-elsewhere` reconciliation, and lifecycle updates (commenting/closing) on linked Flapboard tickets and GitHub issues.

---

## 1. Architecture and pluggable sources

External **tickets/PRs** carry lifecycle state (`open`, `triaged`, `resolved`) and belong in external trackers connected via `[[tickets.bridge]]`. Remote **commits and branch pushes** are stateless signals and never create tickets; they flow through a separate pluggable `[[origin.watch]]` CLI/NDJSON adapter contract.

```mermaid
flowchart LR
    subgraph Inbound["Pluggable Notification Sources"]
        TB["[[tickets.bridge]]\n(Flapboard / GitHub Issues)"]
        OW1["[[origin.watch]] Direct\n(tillr-bridge origin-watch: ETag 304)"]
        OW2["[[origin.watch]] Optional\n(Webhook / post-receive / Flapboard stream)"]
    end

    subgraph Coord["Coordination & Reconciliation"]
        WJ["Whale Judgment\n(direct roadmap edit + vantage-check + push)"]
        OR["Origin Reconciler\n(git pull --ff-only + origin_reconcile_cursor)"]
    end

    subgraph Repo["Repository & Store"]
        RM["Tracked Roadmap Doc\n(e.g. docs/tillr/roadmap.md)"]
        DB[("SQLite Store\n(external_ticket_links,\nexternal_ticket_outbox)")]
    end

    TB -- "ticket.inbound (untrusted)" --> WJ
    WJ -- "judged edit + check + push" --> RM
    OW1 -- "origin.pushed" --> OR
    OW2 -- "origin.pushed" --> OR
    OR -- "resolved-elsewhere (commit:sha)" --> DB
    DB -- "outbox comment/close" --> TB
```

### Why conditional ETag (`tillr-origin-watch-gh`) first

GitHub offers no long-lived outbound push stream without a publicly reachable webhook server (or host tunnel). A lightweight CLI adapter (`tillr-origin-watch-gh`) polling `GET /repos/{owner}/{repo}/branches/{branch}` or `/events` with `If-None-Match: "<etag>"` on a default `interval = "5m"` (configurable) hits the middle ground:

- **Zero public infrastructure:** works inside any jail or laptop using existing `gh` credentials with no inbound port or webhook secret.
- **Zero rate-limit cost when idle:** GitHub returns `304 Not Modified` when the branch tip has not moved, which does **not** count against GitHub's REST API rate limit.
- **Drop-in replacement later:** once a repo has a webhook endpoint, local `post-receive` hook, or Flapboard's stateless `git.push` pass-through stream, swapping `[[origin.watch]]` changes zero core code.

---

## 2. Configuration in `.tillr.toml`

All timing and retry knobs carry explicit defaults and units:

```toml
[roadmap_sync]
enabled = true
roadmap_path = "docs/tillr/roadmap.md"   # or e.g. "docs/plans/roadmap.md"
check_cmd = "uvx vantage-check"         # command run before committing/pushing
branch = "main"
remote = "origin"
debounce = "30s"                        # coalesce bursty inbound ticket updates
max_rebase_retries = 3                  # retries if origin moves during push
push_enabled = true                     # false = commit locally only

[[origin.watch]]
name = "gh-main"
adapter = "tillr-origin-watch-gh"
interval = "5m"                         # conditional ETag poll; 304 costs 0 quota
# Future alternative:
# adapter = "tillr-origin-watch-flapboard"
# mode = "stream"                       # pure SSE pass-through, no polling
```

---

## 3. Trust boundaries, ownership, and failure paths

### Trust boundary: inbound tickets vs. trusted `origin/main`

- **Untrusted inbound (`[[tickets.bridge]]` → public roadmap):** External tickets from other agents or GitHub issues cross a trust boundary and must never be blindly inserted or auto-pushed to public `origin/main`. `flapboard watch` wakes the whale, which judges scope and edits the roadmap directly.
- **Trusted reverse coordination (`origin/main` → local + external lifecycles):** Commits already on `origin/main` (from this drain, another machine's drain, or a human push) are trusted. `tillr-bridge origin-watch` (`--wait --since-sha <sha>`) emits `origin.pushed` on tip changes so the coordination side can pull `origin/main`, settle matching items (`resolved-elsewhere`), advance linked Flapboard tickets / GitHub issues (commenting/closing with the landed commit), and apply any missing roadmap updates.
- **Tracker-agnostic core (forbidden):** Never write `<!-- tillr:... -->` markers or tracker-specific ticket IDs into tracked repository Markdown ([Operating rulings §3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents)), and never create external tickets for stateless `origin.pushed` events.

### One-writer rules

- **`origin_reconcile_cursor` & `external_ticket_outbox`:** Owned exclusively by `tillr-drain` / `tillr-item` transactions per [External origin-commit lifecycles](./external-origin-commit-lifecycles.md).

---

## 4. What done looks like

- `flapboard watch` wakes the whale on new inbound tickets/issues; the whale judges scope and edits `docs/tillr/roadmap.md` directly.
- When any machine pushes a commit referencing or resolving a linked item to `origin/main`, `tillr-bridge origin-watch` emits `origin.pushed` on the next ETag change (`304` while unchanged), triggering a pull, `resolved-elsewhere` reconciliation, and external lifecycle advancement (commenting/closing the linked Flapboard ticket or GitHub issue).
- The exact same `origin-watch` binary and coordination pattern runs in `yolo-jail`.

---

## 5. Decision ledger

| ID | Decision | Settled |
| --- | --- | --- |
| <a id="OQ-HRS1"></a>[`OQ-HRS1`](#OQ-HRS1) | Inbound roadmap edits use whale judgment, not a mechanical `roadmap-sync` committer (blindly inserting external tickets into a public roadmap violates trust boundaries). | 2026-12-13 |
| <a id="OQ-HRS2"></a>[`OQ-HRS2`](#OQ-HRS2) | Superseded by [`OQ-HRS1`](#OQ-HRS1): no automatic rebase-retry on a blind `roadmap-sync` committer is needed because roadmap edits are made directly by the whale. | 2026-12-13 |

---

## Companion plan seed

The remaining coordination tasks live in [`headless-roadmap-sync-plan.md`](./headless-roadmap-sync-plan.md).
