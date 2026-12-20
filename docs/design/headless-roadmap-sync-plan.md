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
summary: "Pilot sequence for building origin-reconcile, tillr-bridge, and the conditional-ETag direct push-event adapter (tillr-bridge origin-watch) for distributed coordination across tillr and yolo-jail."
next: "Complete origin-reconcile -> external lifecycle advancement glue and pilot origin-watch in yolo-jail."
depends-on:
  - headless-roadmap-sync.md
  - external-ticket-bridge-plan.md
vantage:
  status-chip: true
---

# Headless roadmap-sync and pluggable origin-watch: implementation plan seed

**Status:** 2026-12-13. Plan seed accompanying [headless-roadmap-sync.md](./headless-roadmap-sync.md). Inbound roadmap edits are whale-judged directly; blind mechanical `roadmap-sync` was rejected.

## Pilot sequence

1. **`hrs1` - Origin reconciliation (`D-EOC1`–`D-EOC6`):**
   - Implement `origin_reconcile_cursor`, deterministic commit-to-item matching, `resolved-elsewhere` (`commit:<sha>`) settlement, and `external_ticket_outbox` closeout enqueueing per [external-origin-commit-lifecycles.md](./external-origin-commit-lifecycles.md).
2. **`hrs2` - Ticket bridge (`etb1`–`etb6`):**
   - Implement `tillr-bridge` and `tillr-bridge-flapboard` per [external-ticket-bridge-plan.md](./external-ticket-bridge-plan.md).
3. **`hrs3` - Pluggable `[[origin.watch]]` + `tillr-bridge origin-watch` (built):**
   - Shipped `tillr-bridge origin-watch` with conditional `If-None-Match` (ETag) polling via `gh api` (`interval = "5m"`, zero quota on `304 Not Modified`, `--since-sha`, `--wait`, `--once`) and NDJSON `AdapterWatcher`.
4. **`hrs4` - Distributed coordination loop on `tillr`:**
   - Wire `origin-watch` `origin.pushed` wakes to pull `origin/main`, advance external ticket / GitHub issue lifecycles (commenting/closing with the landed commit), and flag or apply any missing roadmap updates under whale judgment.
5. **`hrs5` - `yolo-jail` pilot & optional Flapboard pass-through adapter:**
   - Enable `origin-watch` coordination in `yolo-jail` and later add `tillr-origin-watch-flapboard` as an optional zero-poll SSE `[[origin.watch]]` adapter.
6. **`hrs6` - Hook-enforced check-ins and coordination steps:**
   - Integrate check-in checklists, `origin.pushed` handling, and watcher re-arming into harness hooks / enforcement gates so agents cannot silently skip required coordination steps.
