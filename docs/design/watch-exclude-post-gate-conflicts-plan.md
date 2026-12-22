---
title: "Exclude post-gate review objections from drain-repeated-item-conflicts - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - watch-exclude-post-gate-conflicts.md
summary: "Completed in f2fff9d5: wpg1 excludes routine post-gate review objections routed to design from drain-repeated-item-conflicts, adds regression coverage, and synchronizes the yolo-packs/tillr/ mirror; no implementation work remains."
---

# Exclude post-gate review objections from `drain-repeated-item-conflicts` - implementation plan

**Design:** [`watch-exclude-post-gate-conflicts.md`](./watch-exclude-post-gate-conflicts.md)
**Tree surveyed at:** `8d715a30c7de` (2026-12-09)

All decisions ([`D-WPG1`](./watch-exclude-post-gate-conflicts.md#D-WPG1)–[`D-WPG3`](./watch-exclude-post-gate-conflicts.md#D-WPG3)) are designer's decisions (synthesized from the filed operator request and existing `tools/tillr-watch` / `tools/tillr-drain` contracts), which the owner may overturn. Task `wpg1` landed in `f2fff9d5` and waits on zero open questions; the plan has no remaining work.

## Ground truth on HEAD (`8d715a30c7de`)

- **`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`** defines `id = "drain-repeated-item-conflicts"` with `pattern = "count_in_window"`, `distinct_by = "conflict_id"`, `threshold = 2`, `window = "24h"`, and `match = 'event.status == "raised" and item.state != charter.closed and item.state not in charter.finished'`.
- **`tools/tillr-drain/drain/judge_landing.go` (`stagePostGateDesignerRepair`)** raises `item.Conflict` with `ConflictID: "post-gate-" + c.RunID + "-" + shortSHA(c.HeadSHA)`, `WaitingOn: "design"`, and `Status: "raised"`.
- **`tools/tillr/watch/expression.go`** already supports `not (...)`, `and`, `==`, and RE2 `matches`.
- **`tools/tillr-watch/repeated_item_conflicts_rule_test.go` (`TestDrainRepeatedItemConflictsRule`)** loads the shipped `drain-repeated-item-conflicts` rule from `rules/` and tests open/closed/finished items, status transitions, window expiry, and `recorded-verdict` charters via `conflictIn` (which currently hardcodes `"waiting_on": "design"`).

## Map and traps

- **Do not exclude non-`design` `post-gate-*` conflicts:** Keep both clauses inside `not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design")` so `post-gate-*` escalations targeting another actor (such as `"owner"` or `"whale"`) are still counted.
- **Do not edit `tools/tillr-drain` or `docs/design/tillr-watch.md`:** `stagePostGateDesignerRepair` must keep recording `item.conflict` events truthfully (`D-WPG2`), and `D-WPG1` amends `D-TW51` backward-only.
- **Formatting and pack mirror:** Because this slice modifies files under `tools/tillr-watch/`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task wpg1: Exclude `post-gate-*` design conflicts in `drain-repeated-item-conflicts.toml` and add unit tests

**Built:** `f2fff9d5` (2026-12-15). The canonical rule and its mirrored copy carry the post-gate/design exclusion, and the dedicated regression test covers both excluded and still-counted cases.

Update `[rule.when].match` (and the header comment) in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) to `event.status == "raised" and not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design") and item.state != charter.closed and item.state not in charter.finished` ([Section 2](./watch-exclude-post-gate-conflicts.md#2-rule-predicate-exclusion-and-scope-d-wpg1-d-wpg2), [`D-WPG1`](./watch-exclude-post-gate-conflicts.md#D-WPG1), [`D-WPG2`](./watch-exclude-post-gate-conflicts.md#D-WPG2)). Add unit tests in [`tools/tillr-watch/repeated_item_conflicts_rule_test.go`](../../tools/tillr-watch/repeated_item_conflicts_rule_test.go) verifying that one worker obstacle plus one `post-gate-*` `waiting_on == "design"` conflict stays quiet, two `post-gate-*` `waiting_on == "design"` conflicts stay quiet, a `post-gate-*` conflict with `waiting_on != "design"` combined with a worker obstacle fires an alert, and two non-post-gate worker obstacles continue to fire ([Section 3](./watch-exclude-post-gate-conflicts.md#3-verification-invariants-and-rollout-d-wpg3), [`D-WPG3`](./watch-exclude-post-gate-conflicts.md#D-WPG3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test -timeout 60s . -run '^TestDrainRepeatedItemConflictsRule' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` excludes `item.conflict` events matching `event.conflict_id matches "^post-gate-" and event.waiting_on == "design"` while leaving all other rule fields (`id`, `scope`, `severity`, `reads`, `group_by`, `pattern`, `distinct_by`, `threshold`, `window`, `guidance`, `delivery`) unchanged.
  - **c2:** Unit tests in `tools/tillr-watch/repeated_item_conflicts_rule_test.go` verify that one worker obstacle plus a `post-gate-*` conflict with `waiting_on == "design"` stays quiet, two `post-gate-*` conflicts with `waiting_on == "design"` stay quiet, a `post-gate-*` conflict with `waiting_on != "design"` still counts toward the threshold, and two distinct non-post-gate worker obstacles still open the alert.
  - **c3:** `go -C tools/tillr-watch test -timeout 60s . -run '^TestDrainRepeatedItemConflictsRule'`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass with the `yolo-packs/tillr/` mirror committed in the same commit.
