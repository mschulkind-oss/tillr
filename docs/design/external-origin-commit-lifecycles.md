---
title: "External origin-commit lifecycles and cross-machine landing reconciliation"
status: accepted
stage: DECIDED
stage-since: 2026-12-11
updated: 2026-12-22
tags:
  - tillr
  - drain
  - sync
  - origin
  - hooks
  - lifecycle
  - design
summary: "Specifies how tillr detects commits pulled from origin/main (or committed outside tillr-land), reconciles matching open items to resolved-elsewhere with commit:<sha>, cancels duplicate local runs, enqueues external ticket bridge outbox updates, runs optional [hooks] on_external_land and [roll] actions, and exposes origin cursor observability."
next: "Build companion-plan tasks eoc2 through eoc6; task eoc1 landed in f2a8f4ac."
depends-on:
  - ../reference/operating-rulings.md
  - local-sync-overlay-and-no-sync-intake.md
  - external-ticket-bridge.md
vantage:
  status-chip: true
---

# External origin-commit lifecycles and cross-machine landing reconciliation

**Status:** 2026-12-22. Decided and re-audited against `HEAD` (`bd06d2c9`); the accepted [companion plan](./external-origin-commit-lifecycles-plan.md) has tasks `eoc1` through `eoc6`. Task `eoc1` landed in `f2a8f4ac` (with later waiter-proof reconciliation in `3eb4e12d`), so `resolved-elsewhere` commit closeout and dependency release already exist. The origin cursor, deterministic matcher, drain pass, external-land hooks, and operator views remain unbuilt. All entries in the [Decision Ledger](#decision-ledger) ([`OQ-EOC1`](#decision-ledger)–[`OQ-EOC3`](#decision-ledger) and `D-EOC1`–`D-EOC6`) are **designer's decisions** (grounded in existing `tillr-item`, `tillr-bridge`, and `tillr-drain` invariants and standing rulings), not owner rulings; the owner may overturn any of them.

> **In short.** Today `tillr` runs its full post-landing lifecycle only for commits landed by the local `tillr-land` process. Adding a deterministic **origin reconciliation pass** in `tillr-drain` - backed by a durable `origin_reconcile_cursor`, `resolved-elsewhere` (`commit:<sha>`) settlement, atomic `external_ticket_outbox` enqueueing in `tillr-item`, optional `[hooks] on_external_land`, and `[roll]` / `.tillr.toml` reload on external trunk advances - closes the cross-machine gap with zero automatic LLM spend and zero whale dependency.

**Why it matters.** When another machine, a human, or a sibling drain pushes a commit to `origin/main` and this workspace fast-forwards or pulls it, `tillr` sees `HEAD` advance (`trunk_history`) and syncs documents, but skips item settlement, run cancellation, external ticket closeout (`external_ticket_outbox`), `[hooks]`, and `[roll]` binary rebuilds - leaving open items queued for duplicate work, rolled binaries stale, and external trackers unnotified.

**The shape.** One durable cursor (`origin_reconcile_cursor`) owned by `tillr-drain` ([§2](#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2)); pure deterministic matching in `tools/tillr-drain/internal/originreconcile` ([§3](#3-deterministic-matching-and-ambiguous-overlap-d-eoc3)); `resolved-elsewhere` (`commit:<sha>`) settlement with run cancellation, atomic `external_ticket_outbox` enqueueing, optional `[hooks] on_external_land`, and trunk `[roll]` / `.tillr.toml` reload ([§4](#4-lifecycle-transitions-post-land-hooks-and-trunk-actions-d-eoc1-d-eoc4)); and `tillr-view` observability ([§6](#6-observability-what-done-looks-like-d-eoc6)).

**Cost.** One additive SQLite table (`origin_reconcile_cursor`), one new optional `[hooks] on_external_land` setting key, one new `tools/tillr-drain/internal/originreconcile` package (zero new domain `.go` files in `drain/` and zero new fields or mutexes on `struct Loop`), and the two small `tools/tillr-item` extensions (`resolved-elsewhere` `commit:<sha>` outbox enqueueing and proven blocker wait release), which already landed in task `eoc1`. Zero new binaries and zero changes to `landed` receipt invariants.

**Start at [§2](#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2)** - the durable cursor and detection loop. Matching, settlement, and hooks fall out of it.

**Needs your ruling:** None. Former open questions [`OQ-EOC1`](#decision-ledger)–[`OQ-EOC3`](#decision-ledger) are withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing rulings [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [§2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), and existing `git-landing` terminal-evidence invariants, and superseded by six designer's decisions (`D-EOC1`–`D-EOC6`, which the owner may overturn).

**Reads with:** [Operating rulings](../reference/operating-rulings.md) (standing rulings on whale optionality, hand-made trunk commits, and generic core), [External ticket bridge](./external-ticket-bridge.md) (`external_ticket_links` and `external_ticket_outbox` outbox delivery), and [Local sync overlay](./local-sync-overlay-and-no-sync-intake.md) (multi-drain `[sync]` scoping).

---

## 1. Terms and current-tree diagnosis

**Item**, **drain**, **hold**, **charter**, and **lane** keep their meanings from [the vocabulary](./tillr-vocabulary.md). **Whale** keeps its meaning from [Authority, not approval](../reference/authority-not-approval.md#terms). **External ticket link** and **bridge outbox** keep their meanings from [External ticket bridge](./external-ticket-bridge.md#words-this-document-uses). Two terms coined here:

- **External origin commit** *(coined here)*: any first-parent commit observed on the configured trunk branch (`origin_reconcile_cursor.cursor_sha..HEAD`) that has no matching local `landings` row (`landings.trunk_after` with `result = 'landed'`) in `.tillr/state.db`.
- **Origin reconciliation pass** *(coined here)*: the deterministic pass in `tillr-drain` that inspects newly arrived external origin commits, matches them against open items and tracked documents, settles matched items, cancels duplicate runs, emits `land.external-observed`, and runs trunk-level reload and `[roll]` checks.

**Diagnosis originally verified against `0c756bc22ab2` (2026-12-11), re-audited on 2026-12-22:**

1. **`resolved-elsewhere` already exists and is enforced by `checkTerminalEvidence`.** In [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go), transitioning to `landed` strictly requires a local `landings` row (or `drain.graph-completed`) and all non-live-run criteria `done`; transitioning to `resolved-elsewhere` requires `--resolves-via` (such as `commit:<sha>` or `doc:<path>`) and refuses items that already have a local landing receipt. Downstream `blocked_by` checks (`unmetBlocker` in `tools/tillr-view` and `tools/tillr-drain` planning) already treat both `landed` and `resolved-elsewhere` as satisfied.
2. **External ticket closeout and waiter release now honor `resolved-elsewhere` (`commit:<sha>`).** Task `eoc1` landed in `f2a8f4ac`: [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go) enqueues one `resolved` outbox update per active inbound link from the commit receipt, and [`tools/tillr-item/item/wait_release.go`](../../tools/tillr-item/item/wait_release.go) recognizes proven deliverable terminal outcomes. Later `3eb4e12d` generalized proof following for valid `item:` chains and `doc:` resolutions; that broader behavior is compatible with this design's required `commit:` case and remains the invariant for the reconciler. The missing piece is invoking this transition from the external-origin pass.
3. **Post-landing trunk actions skip external advances.** `afterLandingCandidate` in [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) runs `reloadSettingsOnLanding`, `runLifecycleHooks`, and `rollChanged` only after a local `tillr-land` commit. When `HEAD` advances via `git pull`, upstream merge, or human commit, `observeTrunk` updates `trunk_history.observed_tip` and `refreshDocuments` runs `tillr-item sync`, but `.tillr.toml` reload, `[roll]`, and item-level commit matching do not run.
4. **Heavy-proof cadence already counts external commits.** `heavycadence.ShouldRun` in [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go) computes `git rev-list --first-parent --count <since>..<tip>` against `heavy-cadence.json` (`LastTipSHA`) and `greenSHA`, so external first-parent commits already advance the commit-threshold cadence automatically without a separate `landings_since` counter.

---

## 2. Durable cursor, trigger, and degenerate cases (`D-EOC2`)

### 2.1 Dedicated cursor table

Add a singleton table `origin_reconcile_cursor` to [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go) (additive `CREATE TABLE IF NOT EXISTS`):

```sql
CREATE TABLE IF NOT EXISTS origin_reconcile_cursor (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    cursor_sha TEXT    NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0
);
```

- **Why separate from `trunk_history.observed_tip`:** `observeTrunk` ([`tools/tillr-drain/drain/trunk_history.go`](../../tools/tillr-drain/drain/trunk_history.go)) and `tillr-land` advance `trunk_history.observed_tip` immediately on every trunk observation. Keeping `origin_reconcile_cursor` separate guarantees that a crash or restart between `observeTrunk` and origin reconciliation never silently skips external commits.
- **Bootstrap on existing and fresh stores:** On the first pass where `origin_reconcile_cursor` has no row (or `cursor_sha == ""`), initialize `cursor_sha` to the current trunk `HEAD` without retroactively scanning historical git history, and append one `drain.origin-cursor-initialized` event carrying `(cursor_sha)`.

### 2.2 Trigger and exclusion

- **Trigger:** `tillr-drain loop` runs the origin reconciliation pass on startup (after `observeTrunk`), on every pass when `HEAD` of `l.trunkRef()` differs from `origin_reconcile_cursor.cursor_sha` (alongside `refreshDocuments`, before planning), and on wake after idle `trunkMovedSinceSync`. Non-landing definitions (`l.nonLanding == true`) skip origin reconciliation completely.
- **Range & local-landing filter:**
  1. Resolve `tip := rev-parse(l.trunkRef())`. If `tip == cursor_sha`, return immediately (no-op, zero extra git or store writes).
  2. Check ancestry: `git merge-base --is-ancestor <cursor_sha> <tip>`.
  3. When `cursor_sha` is an ancestor of `tip`, list first-parent commits in chronological order: `git rev-list --first-parent --reverse <cursor_sha>..<tip>`.
  4. Query `SELECT trunk_after FROM landings WHERE result = 'landed' AND trunk_after != ''` and exclude every commit SHA already present in `landings.trunk_after`. Every remaining SHA in chronological order is an **external origin commit**.
  5. If every commit in `cursor_sha..tip` is a local landing (zero external origin commits), advance `origin_reconcile_cursor.cursor_sha` to `tip` and return.

### 2.3 Degenerate inputs and failure paths

| Case | Behavior |
| :--- | :--- |
| Empty range (`cursor_sha == tip`) | No-op; zero extra git calls and zero store writes. |
| Non-landing charter (`l.nonLanding`) | Skip origin reconciliation entirely. |
| Non-ancestor `cursor_sha` (history rewrite / force-push / reset) | Emit `drain.origin-cursor-rewritten` carrying `(old_cursor, new_head)`, advance `origin_reconcile_cursor` to `tip`, run `tillr-item sync` + `.tillr.toml` reload + `[roll]` check at `tip`, and skip per-commit diff/trailer matching. |
| Large pull (`> 50` external commits; default `MaxExternalCommitsPerPass = 50`) | Run Tier-1 batched commit-message/trailer matching (`git log --first-parent --reverse`), `tillr-item sync` (Tier 2), `.tillr.toml` reload, and one aggregate `[roll]` diff check over `cursor_sha..tip`. Skip per-commit Tier-3 path-overlap scanning and emit `drain.origin-reconcile-truncated` carrying `(cursor_sha, tip, external_count, limit)`. |
| Orphan / root commit (no parent) | Use `git diff-tree --root --no-commit-id --name-only --no-renames -r <sha>` so parentless commits never fail diff inspection. |
| Transient git or SQLite error | Log a warning, **do not** advance `origin_reconcile_cursor`, and retry idempotently on the next pass. Never crash the drain loop. |

---

## 3. Deterministic matching and ambiguous overlap (`D-EOC3`)

Pure matching lives in a new `tools/tillr-drain/internal/originreconcile` package (no store writes, no subprocesses), taking the snapshot of open items, active inbound `external_ticket_links`, and parsed external commit metadata, and returning deterministic match and candidate decisions.

For each external origin commit `C` (in chronological first-parent order):

1. **Tier 1 - Explicit metadata match (auto-settle, zero LLM cost):**
   Parse `C`'s subject, body, and trailers from one batched `git log --first-parent --reverse` invocation over `cursor_sha..tip`:
   - **Open item ID:** exact token match against an open item's `item_id` (bounded by word/delimiter boundaries; already-terminal items are ignored).
   - **Active external ticket ID:** exact token match against an active inbound link's `external_id` in `external_ticket_links` (`direction = 'inbound' AND active = 1`), or against an open item whose title carries the bracketed external ticket prefix `[<external_id>]` (such as `[]`). If one external ticket ID matches multiple unlinked open items, downgrade to Tier 3 rather than guessing.
   - **Plan task ID:** exact match against an open `sync-plan` item's task ID (such as `so1` or `etb6`) **only** when written in explicit task-context syntax (`task <id>`, `(<id>)`, `[<id>]`, or trailer `Tillr-Task: <id>`) and uniquely identifying one open `sync-plan` item in the store. If ambiguous across two or more open items, downgrade to Tier 3.
   - A single commit `C` referencing multiple distinct open items (for example a squash commit or multi-ticket fix) settles each explicitly matched open item independently.

2. **Tier 2 - Document-sync state match (auto-settle via `tillr-item sync`, zero LLM cost):**
   `refreshDocuments` runs `tillr-item sync` at `tip`. Any open item that `tillr-item sync` transitions to `resolved-elsewhere` during this pass (design doc reaching `stage: BUILT`/`DONE`, plan task checked off `[x]`, or roadmap entry graduated/retired) is deterministically attributed to the latest external commit `C` in `cursor_sha..tip` that modified that item's `design_doc` / `plan_doc` / roadmap path (falling back to `tip` if none directly touched it), and emits `land.external-observed` with `match_kind = "doc-sync"`.

3. **Tier 3 - Path overlap without explicit ID or doc transition (candidate event only; never auto-close, zero LLM spend):**
   When the external batch has `<= 50` commits and `C` modifies paths overlapping an open item's declared `fence` / `paths` without matching Tier 1 or Tier 2, **do not** transition the item and **do not** invoke an LLM. Emit one idempotent `drain.external-commit-candidate` event keyed by `(commit_sha, item_id)` carrying `(commit_sha, item_id, subject, overlapping_paths)`.

**Rejected alternative (compacting [`OQ-EOC2`](#decision-ledger)):** Running a 1-turn LLM verification automatically on every path-overlapping external commit. On active multi-lane repositories, unrelated items routinely share files (`loop.go`, `settings.go`, `roadmap.md`), so automatic LLM checks burn tokens on every pull and risk false-positive auto-closure of unfinished work.

---

## 4. Lifecycle transitions, post-land hooks, and trunk actions (`D-EOC1`, `D-EOC4`)

### 4.1 Item settlement and run cancellation (`D-EOC1`)

For each open item `I` matched by Tier 1 to external origin commit `C`:

1. **Terminal state (`resolved-elsewhere`):** Transition `I` via `item.SetStateWithReceipt` to `resolved-elsewhere` with:
   - `ResolvesVia: "commit:" + C` (full 40-character SHA)
   - `By: "tillr-drain/origin-reconcile"`
   - `Reason: "external origin commit " + shortSHA(C) + ": " + subject`
   Never transition `I` to `landed` and never insert a synthetic `landings` row.
2. **Active landing-claim guard:** If `I` currently holds an active local landing claim (`refuseClaimedLanding`), skip settling `I` on this pass so the in-flight local landing completes without racing.
3. **Run cancellation:** Inside the settlement transaction, call `endItemUnfinishedRunsInTx` to end queued/orphaned runs for `I`, and signal cancellation to any live local worker process currently running `I` so the lane is released cleanly instead of burning tokens on work already on trunk.
4. **Blocker wait release:** [`LandedBlocker`](../../tools/tillr-item/item/wait_release.go) and `releaseWaitersForBlocker` already release items waiting on `item:<I>` when `I` transitions to `resolved-elsewhere` with a proven `commit:` receipt. The current implementation also accepts a valid `doc:` resolution or fulfilled transitive `item:` chain; retain that broader dependency-proof behavior, while the reconciler relies on its `commit:` form.
5. **Watch-rule interaction:** Keep [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) active for genuine wasted runs where `C` predates `run.allocate`; pre-transaction commit-timestamp comparison ([`D-TW-RECT1`](./tillr-watch/resolved-elsewhere-commit-timestamp.md#4-decision-ledger)) naturally distinguishes normal cross-machine races (commit authored after `run.allocate`) from stale-queue dispatches.

### 4.2 External ticket closeout and `[hooks] on_external_land` (`D-EOC4`)

1. **Automated tracker-agnostic outbox (`[[tickets.bridge]]`):** Task `eoc1` extends the transition path in [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go) and [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) so `resolved-elsewhere` with `resolves_via = commit:<sha>` atomically enqueues a `resolved` update for every active inbound `external_ticket_links` row, carrying `commit_sha = <sha>`, `comment = "Landed on trunk in commit \`<sha>\` (external origin commit)."`, and idempotency key `tillr:resolved:<bridge_name>:<link_id>:<item_id>:<external_id>:<sha>`. Including the link identity keeps two links for the same item independently drainable instead of colliding, while the `ON CONFLICT` key makes repeat transitions idempotent. `tillr-bridge watch` drains the outbox with existing bounded backoff (`max_outbox_attempts`, default `10`) - completely tracker-agnostic and requiring no whale session (honoring standing rulings [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [§2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)).
2. **Optional `[hooks] on_external_land`:** Extend `settings.Hooks` ([`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)) with optional `on_external_land` (string or list of strings, default empty `[]`) alongside `on_land`, `on_close`, `on_blocked`, and `timeout_seconds` (default `30` seconds). When an external origin commit settles item `I`, run `hooks.OnExternalLand` via the existing `runLifecycleHooks` runner ([`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go)) with:
   - `TILLR_HOOK_EVENT=external_land`
   - `TILLR_LAND_ORIGIN=external`
   - `TILLR_ITEM_ID`, `TILLR_ITEM_TITLE`, `TILLR_ITEM_STATE=resolved-elsewhere`, `TILLR_COMMIT_SHA=<C>`
   - `TILLR_EXTERNAL_TICKETS` (comma-separated active inbound `external_id` values for `I`, empty when none)
   - `TILLR_STORE_PATH`, `TILLR_ROOT`
   Hook failures and timeouts log a warning (truncated to 500 bytes, matching existing `runLifecycleHooks`) and never revert the transition or block cursor advancement.
   Keeping `on_external_land` separate from `on_land` ensures existing local `on_land` scripts are never surprised by external pulls.
3. **Structured event (`land.external-observed`):** Append one `land.external-observed` event per settled `(commit_sha, item_id)` carrying `commit_sha`, `item_id`, `match_kind` (`"explicit-id"` | `"external-ticket"` | `"plan-task"` | `"doc-sync"`), `external_tickets`, `subject`, and `changed_paths`. Routine external landings handled by `[[tickets.bridge]]` or `[hooks]` stay quiet and do not wake the whale; repositories without `[[tickets.bridge]]` may optionally subscribe a repo-level `tillr-watch` rule to `land.external-observed`.

### 4.3 Trunk-level post-land actions per external batch

Once per external batch `cursor_sha..tip` (when at least one external origin commit is present):

1. **Settings reload:** If `git diff-tree --no-commit-id --name-only --no-renames -r <cursor_sha> <tip> -- .tillr.toml` is non-empty, call `reloadSettingsOnLanding(ctx, tip)` (preserving any local `[sync]` overlay per [Local sync overlay](./local-sync-overlay-and-no-sync-intake.md)).
2. **Binary roll (`[roll]`):** If `[roll].command` is configured, compute `changed := git diff-tree --no-commit-id --name-only --no-renames -r -z <cursor_sha> <tip> --` and invoke `l.rollChanged(ctx, r, changed, tip)` when `matchesRollPaths(changed, r.Paths)` is true - keeping rolled binaries automatically up to date after `git pull` or upstream merges.
3. **Heavy-proof cadence:** No new state is required; `heavycadence.ShouldRun` already counts first-parent commits via `git rev-list --first-parent --count <since>..<tip>` and triggers `maybeRolling` when `commit_threshold` or `interval_minutes` is reached.
4. **Forbidden action - never push on external pull:** Observing an external origin commit must **never** trigger `submitTipPush`.

---

## 5. One-writer ownership, concurrency, and idempotency (`D-EOC5`)

| State / artifact | Sole writer | Concurrency & idempotency contract |
| :--- | :--- | :--- |
| `origin_reconcile_cursor` | `tillr-drain loop` | Serialized under `l.trunkState.Observe`; advanced to `tip` only after settlement and event writes succeed. |
| `land.external-observed` & `drain.external-commit-candidate` | `tillr-drain loop` | Deduplicated by `(commit_sha, item_id)` check before append; restarts never emit duplicate events or re-run `on_external_land` for already-observed pairs. |
| `items.state` (`resolved-elsewhere`) & `external_ticket_outbox` | `tools/tillr-item` (via `SetStateWithReceipt`) | `SetStateWithReceipt` is idempotent on repeated `resolved-elsewhere`; `external_ticket_outbox` enforces `ON CONFLICT(idempotency_key) DO NOTHING` on `tillr:resolved:<item_id>:<commit_sha>`; `refuseClaimedLanding` prevents racing an in-flight local landing. |
| External tracker delivery | `tools/tillr-bridge` | Existing single-writer outbox drainer with bounded backoff and `bridge-outbox-stalled` alerting. |
| Status & event queries | `tools/tillr-view` (read-only) | Graceful degradation when `origin_reconcile_cursor` table is absent on older stores. |

**Architecture compliance (`TestArchitecture`):** All new origin-reconciliation domain logic lives in `tools/tillr-drain/internal/originreconcile` (zero new domain `.go` files in `tools/tillr-drain/drain/` and zero new fields or mutexes on `struct Loop`).

---

## 6. Observability (what done looks like) (`D-EOC6`)

An operator can verify the behavior without reading source code via:

- **`tillr-view events --store .tillr/state.db --kind land.external-observed`:** Add optional repeatable `--kind <event-kind>` filtering to `tillr-view events` ([`tools/tillr-view/main.go`](../../tools/tillr-view/main.go)) so operators can list every external origin commit matched to local items and external ticket IDs, or `--kind drain.external-commit-candidate` to inspect ambiguous path-overlap candidates.
- **`tillr-view status --store .tillr/state.db`:** Expose `origin_cursor` (`cursor_sha` and `updated_at`, omitted when the table is absent) and `external_landings_recent` (count of `land.external-observed` events) in `view.status` JSON and text output.
- **`tillr item show --store .tillr/state.db --item <id>`:** Shows `state: resolved-elsewhere`, `resolves_via: commit:<sha>`, `lifecycle_by: tillr-drain/origin-reconcile`, and the external commit subject.
- **End-to-end verification outcomes:**
  1. Fast-forwarding `main` with a commit mentioning `()` or an open `item_id` settles that item to `resolved-elsewhere` (`commit:<sha>`), cancels any active duplicate run, releases waiting dependents, enqueues a `resolved` row with `commit_sha` in `external_ticket_outbox`, runs `[hooks] on_external_land` if configured, and emits `land.external-observed`.
  2. Fast-forwarding `main` with a commit touching `[roll].paths` triggers `[roll].command` automatically without a local `tillr-land`.
  3. Fast-forwarding `main` with a commit touching an open item's fence paths without naming an ID or changing a design/plan doc leaves the item open and emits `drain.external-commit-candidate` with zero LLM calls.
  4. Restarting `tillr-drain` after reconciliation is a no-op with zero duplicate events, hooks, or outbox rows.

---

## Decision Ledger

All entries below are **designer's decisions** (settled on 2026-12-11 from code inspection at `0c756bc22ab2` and standing rulings), not owner rulings. The owner may overturn any entry.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `OQ-EOC1` | **Withdrawn under the open-question gate; superseded by designer's decision `D-EOC1` (owner may overturn).** Settle externally landed items to existing `resolved-elsewhere` with `resolves_via = "commit:<sha>"`, `lifecycle_by = "tillr-drain/origin-reconcile"`, and extend `tools/tillr-item` to enqueue `external_ticket_outbox` `resolved` updates and release `item:<id>` waits on `commit:<sha>` resolutions. **Rejected:** transitioning to `landed` without a `landings` row or fabricating synthetic `landings` rows (violates `checkTerminalEvidence`). | 2026-12-11 | [§4.1](#41-item-settlement-and-run-cancellation-d-eoc1) | No |
| `OQ-EOC2` | **Withdrawn under the open-question gate; superseded by designer's decision `D-EOC3` (owner may overturn).** Use deterministic Tier-1 (explicit IDs/ticket refs/plan task IDs) and Tier-2 (`tillr-item sync` doc/plan transitions) matching; on Tier-3 path overlap without explicit ID or doc transition, emit `drain.external-commit-candidate` only and never auto-close or invoke an LLM. **Rejected:** automatic 1-turn LLM verification on ambiguous path overlap. | 2026-12-11 | [§3](#3-deterministic-matching-and-ambiguous-overlap-d-eoc3) | No |
| `OQ-EOC3` | **Withdrawn under the open-question gate; superseded by designer's decision `D-EOC4` (owner may overturn).** Close external tickets unattended via `[[tickets.bridge]]` (`external_ticket_outbox` enqueued atomically in `tillr-item`), add optional `[hooks] on_external_land` in `.tillr.toml`, and emit `land.external-observed` without waking the whale by default. **Rejected:** whale-only `tillr-watch` closeout (violates standing ruling [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)). | 2026-12-11 | [§4.2](#42-external-ticket-closeout-and-hooks-on_external_land-d-eoc4) | No |
| `D-EOC1` | **Designer's decision (owner may overturn).** External origin commits settle matched items as `resolved-elsewhere` (`commit:<sha>`), cancel active/queued duplicate runs, skip items with active local landing claims, and release waiting dependents (`blocked_by` and `waiting_on` `item:<id>`). | 2026-12-11 | [§4.1](#41-item-settlement-and-run-cancellation-d-eoc1) | Partial (`f2a8f4ac` and `3eb4e12d`: commit closeout and proven wait release; drain settlement remains) |
| `D-EOC2` | **Designer's decision (owner may overturn).** Persist a dedicated `origin_reconcile_cursor` singleton table owned by `tillr-drain` (bootstrapped to `HEAD` on existing stores without historical backfill), exclude `landings.trunk_after`, handle non-ancestor rewrites via `drain.origin-cursor-rewritten`, and bound per-commit path-overlap scans at `MaxExternalCommitsPerPass = 50`. | 2026-12-11 | [§2](#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2) | No |
| `D-EOC3` | **Designer's decision (owner may overturn).** Separate pure deterministic matching (`tools/tillr-drain/internal/originreconcile`) from effectful settlement across Tier-1 explicit metadata, Tier-2 `tillr-item sync` attribution, and Tier-3 non-closing `drain.external-commit-candidate` events. | 2026-12-11 | [§3](#3-deterministic-matching-and-ambiguous-overlap-d-eoc3) | No |
| `D-EOC4` | **Designer's decision (owner may overturn).** Extend `tillr-item` `resolved-elsewhere (commit:<sha>)` to enqueue `external_ticket_outbox` `resolved` updates, add optional `[hooks] on_external_land` with `TILLR_LAND_ORIGIN=external` and `TILLR_EXTERNAL_TICKETS`, trigger `.tillr.toml` reload and `[roll]` checks on external batches, rely on existing `heavycadence.ShouldRun` commit counting, and never push on external observation. | 2026-12-11 | [§4.2](#42-external-ticket-closeout-and-hooks-on_external_land-d-eoc4), [§4.3](#43-trunk-level-post-land-actions-per-external-batch) | Partial (`f2a8f4ac`: outbox enqueueing; hooks and trunk actions remain) |
| `D-EOC5` | **Designer's decision (owner may overturn).** Enforce `tillr-drain loop` single-writer ownership over `origin_reconcile_cursor` and `land.external-observed`, idempotency by `(commit_sha, item_id)` across restarts, and `TestArchitecture` compliance (new `internal/originreconcile` package, zero new `drain/` domain files or `struct Loop` fields/mutexes). | 2026-12-11 | [§5](#5-one-writer-ownership-concurrency-and-idempotency-d-eoc5) | No |
| `D-EOC6` | **Designer's decision (owner may overturn).** Add optional `--kind` filtering to `tillr-view events` and surface `origin_cursor` and `external_landings_recent` in `tillr-view status`. | 2026-12-11 | [§6](#6-observability-what-done-looks-like-d-eoc6) | No |
