---
title: "External origin-commit lifecycles and cross-machine landing reconciliation"
status: draft
stage: DESIGN
stage-since: 2026-12-11
updated: 2026-12-11
tags:
  - tillr
  - drain
  - sync
  - origin
  - hooks
  - lifecycle
  - design
summary: "Specifies how tillr detects commits pulled from origin/main that were landed by another machine, human, or sibling drain, reconciles matching open roadmap/design/ticket items, runs post-land lifecycle hooks (such as external ticket closeout notifications), and advances trunk proof watermarks without missing external landings."
depends-on:
  - ../reference/operating-rulings.md
  - local-sync-overlay-and-no-sync-intake.md
vantage:
  status-chip: true
---

# External origin-commit lifecycles and cross-machine landing reconciliation

**Status:** 2026-12-11. Design draft (routed on [`docs/tillr/roadmap.md`](../tillr/roadmap.md#current-priority-sequence-2026-12-10-owner-direction)). Tree surveyed at `28b8f0ed`.

> **In short.** Today `tillr` runs its full post-landing lifecycle (marking items landed, updating parent/roadmap state, rolling binaries, firing post-land hooks, and notifying external trackers like Flapboard) only for commits landed by the local `tillr-land` process. When another machine, a human, or a sibling drain pushes a commit to `origin/main` and this workspace fast-forwards or pulls it, `tillr` sees the trunk move but skips item settlement and post-land lifecycle hooks, leaving open items stale and external tickets unnotified.

**Why it matters.** As work is shared across multiple machines and workspaces reading the same roadmap and design documents, an agent on machine B may implement and land a roadmap task or consumer ticket while machine A runs in interrupt-driven mode watching Flapboard. Without an **external origin-commit lifecycle**, machine A misses the landing, leaves its local queue item open or queued for duplicate work, and never closes or comments back on the originating external ticket.

**Needs your ruling:** 3 open questions ([`OQ-EOC1`](#OQ-EOC1), [`OQ-EOC2`](#OQ-EOC2), [`OQ-EOC3`](#OQ-EOC3)).

---

## 1. Terms

- **External origin commit** (coined here): any commit observed on the tracked trunk branch (`origin/main` after `git fetch` / fast-forward) that has no matching local `landings` row in `.tillr/state.db`.
- **Origin reconciliation pass** (coined here): the deterministic post-fetch step in `tillr-drain` that inspects newly arrived external origin commits (`last_observed_trunk_sha..HEAD`), matches them against open items and tracked documents, settles completed items, and emits post-land lifecycle events.
- **External ticket link** (coined here): an explicit structured reference (for example `TILLR-39` or `external_ticket = "TILLR-137"`) recorded on an item, roadmap entry, or design doc so post-land hooks can report completion back to the originating tracker.

---

## 2. Trigger and detection

1. **Trigger:** On every `tillr-drain` pass where `HEAD` advances past the store's `last_observed_trunk_sha` (including after `git fetch`/`git pull`, startup after relaunch, or a manual commit on `main`), compute `git rev-list --first-parent last_observed_trunk_sha..HEAD`.
2. **Filter out local landings:** Exclude any commit SHA already recorded in the `landings` table (`landed_sha`). Every remaining commit in first-parent order is an **external origin commit**.
3. **Degenerate cases:**
   - Empty range (`last_observed_trunk_sha == HEAD`): no-op, zero git/store work.
   - Non-ancestor `last_observed_trunk_sha` (history rewrite): record a `trunk.rewritten` event, advance the cursor to `HEAD`, and run full document sync (`tillr-item sync`) without attempting per-commit diff matching.
   - Very large pull (> 50 external commits): run document sync + commit-message matching only (skip per-commit LLM verification) and log a bounded summary.

---

## 3. Matching external commits to open items and tickets

For each external origin commit `C`, run deterministic matching first (zero LLM cost):

1. **Explicit metadata match:**
   - Commit trailers or subject/body references matching an open item ID (`item-...`), plan task ID (for example `so1`, `etr1`), or external ticket ID (`TILLR-137`, `YOLO-JAIL-47`) linked to an open item.
2. **Document-sync state match:**
   - Re-run `tillr-item sync` at `HEAD`. Any open item whose design/plan doc moved to `stage: BUILT`, whose plan task was checked off (`[x]`), or whose roadmap entry was graduated/retired in commit `C` is deterministically matched to `C`.
3. **Path + title overlap (ambiguous match, never auto-closed blindly):**
   - If `C` modifies the exact files named by an open item without an explicit ID or doc transition, emit a `drain.external-commit-candidate` event (and optionally run one bounded verification check; see [`OQ-EOC2`](#OQ-EOC2)) rather than blindly closing unrelated items.

---

## 4. Lifecycle transitions and post-land hooks

When an external origin commit `C` is matched to an open item `I`:

1. **Item settlement:** Transition `I` to `landed` (or `resolved-elsewhere` with `resolved_by_sha = C`; see [`OQ-EOC1`](#OQ-EOC1)), cancel any in-flight or queued duplicate runs for `I`, and release any dependent items waiting on `I`.
2. **External ticket feedback hook:** Emit a `land.external-observed` event carrying `(commit_sha, item_id, external_tickets, subject, changed_paths)`. Configured post-land hooks (such as a Flapboard notifier or whale watch bell) subscribe to `land.external-observed` so the originating tracker receives the landed SHA and summary automatically.
3. **Binary roll & heavy-proof watermark:** If `C` touches `[roll].paths`, trigger the same post-land roll check (`[roll].command`) as a local landing; advance `landings_since` for heavy-proof cadence so externally landed commits are still proved by the trunk proof runner.
4. **One-writer & idempotency:** `tillr-drain loop` is the sole writer of `last_observed_trunk_sha` and `land.external-observed` events, keyed idempotently by `(commit_sha, item_id)` so restarts never fire duplicate notifications.

---

## 5. Observability (what done looks like)

- `tillr-view events --kind land.external-observed`: lists every external origin commit matched to local items and external ticket IDs.
- `tillr-view status`: shows `origin_cursor` and any unnotified external landings.
- `tillr-watch` rule `external-ticket-landed`: wakes the whale (or triggers a configured hook) whenever an external origin commit resolves an item carrying an `external_ticket` tag so Flapboard tickets are updated and closed promptly.

---

## 6. Open questions

1. <a id="OQ-EOC1"></a>💬 **Should externally landed items transition to `landed` (with `origin = "external"`) or a distinct terminal state `resolved-elsewhere`?**

   - **Option A (`landed` with `origin = "external"` and `landed_sha = C`):** Dependent items, parent completion checks, and roadmap graduation work identically whether landed locally or on another machine.
   - **Option B (distinct `resolved-elsewhere` state):** Separates local drain throughput metrics from external landings, but requires every downstream check to treat both states as satisfied.

   <!-- vantage: question id=OQ-EOC1 leaning="Option A: use landed with origin=external metadata so dependencies and parent completion work uniformly while metrics can still filter by origin." -->

   _Leaning:_ Option A (`landed` with `origin = "external"` metadata) so dependencies and parent completion work uniformly while throughput metrics still distinguish local vs. external landings.

   **Answer:**
   > _(empty, fill in when decided)_

2. <a id="OQ-EOC2"></a>💬 **When an external commit touches the same files as an open item without naming its ID or checking off its plan task, should `tillr` run a cheap 1-turn LLM check or only surface an alert?**

   - **Option A (surface a `tillr-watch` alert / candidate event only; zero automatic LLM spend):** Safe and predictable; explicit commit tags (`TILLR-NN`, task IDs, `[x]` plan checkboxes) handle the 95% case deterministically.
   - **Option B (run one cheap tool-free check over `commit diff + item title/criteria`):** Catches unlabeled commits automatically, at a small token cost per ambiguous commit.

   <!-- vantage: question id=OQ-EOC2 leaning="Option A first (deterministic matching plus watch alert on ambiguous overlap), adding optional 1-turn verification later if unlabeled external landings are common." -->

   _Leaning:_ Option A first (deterministic matching plus watch alert on ambiguous overlap).

   **Answer:**
   > _(empty, fill in when decided)_

3. <a id="OQ-EOC3"></a>💬 **Should external ticket notifications (such as Flapboard comments/status updates) run via a generic `[hooks]` command in `.tillr.toml` or via a `tillr-watch` alert handled by the whale?**

   - **Option A (both: emit `land.external-observed` for `tillr-watch` AND allow an optional `[hooks] on_external_land` command):** Keeps `tillr` core free of Flapboard coupling while letting unattended drains notify trackers automatically and attended drains let the whale craft a tailored reply.
   - **Option B (`tillr-watch` alert to the whale only):** Simpler, but requires an active whale session to close external tickets.

   <!-- vantage: question id=OQ-EOC3 leaning="Option A: emit land.external-observed for both tillr-watch and optional [hooks] commands while keeping tillr core tracker-agnostic." -->

   _Leaning:_ Option A (emit `land.external-observed` for both `tillr-watch` and optional `[hooks]` commands while keeping `tillr` core tracker-agnostic).

   **Answer:**
   > _(empty, fill in when decided)_
