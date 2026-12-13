---
title: "Headless roadmap-sync and pluggable origin-watch: implementation plan seed"
status: draft
stage: DESIGN
updated: 2026-12-13
tags:
  - tillr
  - plan
  - sync
  - origin
  - bridge
summary: "Pilot sequence for building origin-reconcile, tillr-bridge, the conditional-ETag direct push-event adapter (tillr-origin-watch-gh), and the headless roadmap-sync runner across tillr and yolo-jail."
next: "Complete file-level build detail once headless-roadmap-sync.md OQ-HRS1 and OQ-HRS2 are settled."
depends-on:
  - headless-roadmap-sync.md
  - external-ticket-bridge-plan.md
vantage:
  status-chip: true
---

# Headless roadmap-sync and pluggable origin-watch: implementation plan seed

**Status:** 2026-12-13. Plan seed accompanying [headless-roadmap-sync.md](./headless-roadmap-sync.md). Build tasks stay blocked until [`OQ-HRS1`](./headless-roadmap-sync.md#OQ-HRS1) and [`OQ-HRS2`](./headless-roadmap-sync.md#OQ-HRS2) are settled.

## Pilot sequence

1. **`hrs1` — Origin reconciliation (`D-EOC1`–`D-EOC6`):**
   - Implement `origin_reconcile_cursor`, deterministic commit-to-item matching, `resolved-elsewhere` (`commit:<sha>`) settlement, and `external_ticket_outbox` closeout enqueueing per [external-origin-commit-lifecycles.md](./external-origin-commit-lifecycles.md).
2. **`hrs2` — Ticket bridge (`etb1`–`etb6`):**
   - Implement `tillr-bridge` and `tillr-bridge-flapboard` per [external-ticket-bridge-plan.md](./external-ticket-bridge-plan.md).
3. **`hrs3` — Pluggable `[[origin.watch]]` + `tillr-origin-watch-gh`:**
   - Define the minimal CLI/NDJSON `origin.pushed` adapter contract and ship `tillr-origin-watch-gh` using conditional `If-None-Match` (ETag) polling via `gh api` (`interval = "5m"`, zero quota on `304 Not Modified`).
4. **`hrs4` — Headless `roadmap-sync` runner & `tillr` pilot:**
   - Implement `roadmapsync.Plan` + `roadmapsync.Runner` (isolated clean worktree, `check_cmd` gate, bounded rebase retry, zero foreground whale) and pilot on `tillr` (`docs/tillr/roadmap.md`, `uvx vantage-check`).
5. **`hrs5` — `yolo-jail` pilot & optional Flapboard pass-through adapter:**
   - Enable `roadmap_sync` in `yolo-jail` (`docs/plans/roadmap.md`, `uvx vantage-check check --strict`) and later add `tillr-origin-watch-flapboard` as an optional zero-poll SSE `[[origin.watch]]` adapter.
