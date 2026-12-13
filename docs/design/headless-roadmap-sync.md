---
title: "Headless event-driven roadmap-sync mode and pluggable push-event sources"
status: draft
stage: DESIGN
updated: 2026-12-13
tags:
  - tillr
  - design
  - sync
  - origin
  - adapters
  - bridge
summary: "Specifies a generic, headless roadmap-sync mode across repositories using pluggable ticket bridges, pluggable origin-push watchers (starting with a zero-quota-on-304 conditional-ETag GitHub adapter and adding Flapboard's stateless pass-through stream later), deterministic origin reconciliation, and validated roadmap commits with no foreground whale."
next: "Settle OQ-HRS1 and OQ-HRS2, collect pilot review on yolo-jail, and complete implementation plan from headless-roadmap-sync-plan.md."
depends-on:
  - external-ticket-bridge.md
  - external-origin-commit-lifecycles.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Headless event-driven roadmap-sync mode and pluggable push-event sources

**Status:** 2026-12-13. Draft for owner review and `yolo-jail` pilot feedback. Builds on [External ticket bridge](./external-ticket-bridge.md) and [External origin-commit lifecycles](./external-origin-commit-lifecycles.md).

> **In short.** A repository can run in **roadmap-sync mode** without a foreground whale session and with `tillr-drain` either paused or active: pluggable `[[tickets.bridge]]` adapters ingest external lifecycle tickets into the repo's roadmap doc (validated and pushed to `origin/main`), while pluggable `[[origin.watch]]` adapters watch for remote trunk advances (starting with a conditional-ETag GitHub adapter whose `304 Not Modified` polls cost zero API quota) to pull, reconcile landed commits, and close out upstream tickets.

**Needs your ruling:** [`OQ-HRS1`](#OQ-HRS1) and [`OQ-HRS2`](#OQ-HRS2) below.

---

## 1. Architecture and pluggable sources

External **tickets/PRs** carry lifecycle state (`open`, `triaged`, `resolved`) and belong in external trackers connected via `[[tickets.bridge]]`. Remote **commits and branch pushes** are stateless signals and never create tickets; they flow through a separate pluggable `[[origin.watch]]` CLI/NDJSON adapter contract.

```mermaid
flowchart LR
    subgraph Inbound["Pluggable Notification Sources"]
        TB["[[tickets.bridge]]\n(Flapboard / GitHub Issues)"]
        OW1["[[origin.watch]] Direct\n(tillr-origin-watch-gh: ETag 304)"]
        OW2["[[origin.watch]] Optional\n(Webhook / post-receive / Flapboard stream)"]
    end

    subgraph Runner["Headless roadmap-sync Runner (no foreground whale)"]
        RS["Roadmap Syncer\n(debounce, synthesize, check, push)"]
        OR["Origin Reconciler\n(git pull --ff-only + origin_reconcile_cursor)"]
    end

    subgraph Repo["Repository & Store"]
        RM["Tracked Roadmap Doc\n(e.g. docs/tillr/roadmap.md)"]
        DB[("SQLite Store\n(external_ticket_links,\nexternal_ticket_outbox)")]
    end

    TB -- "ticket.inbound" --> RS
    RS -- "vantage-check + commit + push" --> RM
    OW1 -- "origin.pushed" --> OR
    OW2 -- "origin.pushed" --> OR
    OR -- "resolved-elsewhere (commit:sha)" --> DB
    DB -- "outbox closeout" --> TB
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

## 3. Pure vs. effectful split, ownership, and failure paths

### Pure decision vs. effectful shell

- **Pure planner (`roadmapsync.Plan`):** Given current roadmap text, pending inbound `ticket.inbound` envelopes (filtered by trust policy), and `origin_reconcile_cursor`, computes either (a) the exact roadmap patch + commit message, or (b) the list of `resolved-elsewhere` (`commit:<sha>`) settlements and `external_ticket_outbox` entries. Performs no I/O.
- **Effectful shell (`roadmapsync.Runner`):** Owns event-stream reads (`[[tickets.bridge]]`, `[[origin.watch]]`), file writes to `roadmap_path`, running `check_cmd`, `git` (`pull --ff-only`, `add`, `commit`, `push`), and `tillr-item` / `tillr-bridge` invocations.

### One-writer rules

- **`roadmap_path`:** When `roadmap-sync` is enabled, it serializes edits in an isolated temporary worktree (never touching the operator's dirty checkout or uncommitted work-in-progress) and pushes fast-forward commits onto `branch`.
- **`origin_reconcile_cursor` & `external_ticket_outbox`:** Owned exclusively by `tillr-drain` / `tillr-item` transactions per [External origin-commit lifecycles](./external-origin-commit-lifecycles.md).

### Degenerate inputs, failure paths, and forbidden behavior

- **Empty delta / already represented:** If an inbound ticket already maps to an open link or roadmap entry, record `ack` / no-op without creating an empty commit.
- **Dirty working tree in main checkout:** `roadmap-sync` operates in its own clean scratch worktree branched from `origin/<branch>`, so uncommitted user edits in the primary checkout never block or get swept into a sync commit.
- **`check_cmd` fails:** Abort the commit/push, keep the worktree clean, emit a `roadmap-sync.check-failed` alert/event, and do not push broken Markdown.
- **Non-fast-forward `git push`:** Pull/rebase onto `origin/<branch>` and re-run `check_cmd` up to `max_rebase_retries` (`3`); if still rejected (or broker refuses push), raise a `roadmap-sync.push-refused` alert and pause pushing until resolved.
- **Tracker-agnostic core (forbidden):** Never write tracker-specific ticket IDs into tracked repository Markdown, never fall back silently when `check_cmd` or `git push` fails, and never create external tickets for stateless `origin.pushed` events.

---

## 4. What done looks like

- Starting the headless runner in `tillr` (with `tillr-drain` paused or in `request` mode) ingests an inbound Flapboard/GitHub ticket into `docs/tillr/roadmap.md`, passes `uvx vantage-check`, commits, and pushes to `origin/main` with zero foreground whale involvement.
- When another machine pushes a commit referencing or resolving a linked item to `origin/main`, `tillr-origin-watch-gh` emits `origin.pushed` on the next ETag change (`304` while unchanged), `origin-reconcile` pulls `origin/main`, settles the item as `resolved-elsewhere` (`commit:<sha>`), and `tillr-bridge` closes the upstream ticket.
- The exact same binary and `.tillr.toml` surface runs in `yolo-jail` targeting `docs/plans/roadmap.md` with `uvx vantage-check check --strict`.

---

## 5. Open questions

- **💬 OQ-HRS1: How should `roadmap-sync` format new inbound ticket entries into `roadmap_path`?**
  A new ticket arrives via `[[tickets.bridge]]` (say, a bug report from a consumer repo or a triaged GitHub issue). The runner wants to append or update an entry in `docs/tillr/roadmap.md` or `docs/plans/roadmap.md`, run `check_cmd`, and push. Different repos have slightly different table/list layouts in their roadmaps, so an inflexible template could misplace items, while an unconstrained LLM edit could drift or invent tracker IDs.

  <!-- vantage: question id=OQ-HRS1 leaning="A — Deterministic structured insertion under a configured Markdown heading, with optional cheap LLM summarization bounded to title/scope" -->
  _Leaning:_ **A** — Deterministic structured insertion under a configured Markdown heading, with optional cheap LLM summarization bounded to title/scope.

  - **A — Deterministic structured insertion under a configured Markdown heading (recommended).** Target a standard Markdown heading via external config (`target_heading`, e.g., `## Next`) in `roadmap_path` and insert a deterministic row/bullet synthesized from the canonical ticket envelope, verified by `check_cmd`. No `<!-- tillr:... -->` markers or tracker IDs may be embedded in repository documents. Zero LLM spend, deterministic, easy to test.
  - **B — Cheap headless LLM edit pass per batch.** Invoke a configured low-cost seat to place and summarize entries into `roadmap_path`, gated by `check_cmd` and a strict diff check forbidding tracker IDs. More flexible across arbitrary Markdown layouts, at the cost of small per-sync LLM spend and potential formatting churn.

- **💬 OQ-HRS2: How should `roadmap-sync` handle `origin/<branch>` advancing while a sync commit is being prepared?**
  While `roadmap-sync` is running `check_cmd` on a new roadmap edit, another drainer lands a commit on `origin/main`. A naive `git push` is rejected as non-fast-forward.

  <!-- vantage: question id=OQ-HRS2 leaning="A — Rebase in the isolated sync worktree, re-run check_cmd, and retry up to max_rebase_retries (3)" -->
  _Leaning:_ **A** — Rebase in the isolated sync worktree, re-run `check_cmd`, and retry up to `max_rebase_retries` (`3`).

  - **A — Rebase in the isolated sync worktree, re-run `check_cmd`, and retry up to `max_rebase_retries` (`3`) (recommended).** Keeps `origin/main` linear, never stalls on normal concurrent landings, and surfaces an alert if conflicts persist after 3 attempts.
  - **B — Abort immediately and wait for the next `origin.pushed` wake.** Simpler, but drops or delays inbound roadmap updates whenever trunk is busy.

---

## Companion plan seed

A starter task breakdown lives in [`headless-roadmap-sync-plan.md`](./headless-roadmap-sync-plan.md); once [`OQ-HRS1`](#OQ-HRS1) and [`OQ-HRS2`](#OQ-HRS2) are settled, a planner can fill in exact file maps and test targets against the live tree.
