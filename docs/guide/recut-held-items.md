---
title: "Unblock, split or replace a held item"
status: accepted
stage: CURRENT
tags: [tillr, guide, operations, queue]
summary: "Which command to use when a retry circuit breaker or a no-split answer holds an item, and how to split or replace an item without releasing its dependents early."
---

# Unblock, split or replace a held item

The **retry circuit breaker** is the check that stops dispatching an item after repeated failed
attempts or too many tokens. Before that, the drain may ask the design seat (the agent role that
makes design decisions) whether the item should be split. It can answer **no-split**: the work does
not divide usefully. If the breaker then trips, the item waits for you with the reason
`retry-circuit-breaker`.

Start with the reason and the last refusal, not with a retry:

```sh
tillr drain why <item-id> --store .tillr/state.db --policy <policy.json>
tillr item show --store .tillr/state.db --item <item-id>
```

## Choose a path

| What you find | What to do |
| :--- | :--- |
| A few named defects remain | [Tell the worker exactly what is left](#continue-after-no-split) |
| The item is several pieces of work, and its block is in a tracked document | [Replace it in the document](#replace-an-item-in-its-document) |
| The item is several pieces of work, and it was filed with `tillr item request` | [File a split](#file-a-split) |
| Another commit already did the work | [Record where it was resolved](#record-work-that-landed-elsewhere) |

## Continue after no-split

Changing the item with `tillr item edit` starts a new count of failed attempts, so the breaker
releases. An explicit `tillr drain retry` does the same. Neither needs the other.

**For a filed request**, put the remaining defects in the task:

```sh
tillr item edit --store .tillr/state.db --item <item-id> --by whale \
  --reason "no-split; two findings remain" \
  --task "Fix only these findings: ..."
```

**For an item declared in a document**, change its block, commit, and run `tillr item sync`. Then
run `tillr drain retry`, because sync alone does not reset the breaker. Do not rely on `edit` here:
when the stored item differs from its block, the next sync restores the block's title and criteria
and clears the edited task.

```sh
tillr drain retry --store .tillr/state.db --item <item-id> --run <latest-finished-run> \
  --by whale --why "named the two remaining findings"
```

Add `--acknowledge gate-failed` or `--acknowledge unjudged` if the refusal asks for it. After a
judge refusal, a retry restores the earlier run's commits. If they are gone, the item is held as
`candidate-lost` instead of silently starting over.

The drain can also give a converging item, one whose last two failed builds left fewer problems
each time, up to two attempts on the `tricky` seat before the breaker holds it. This needs a policy
that maps `tricky` to a different backend from `build`.

## Replace an item in its document

Use this for roadmap and plan items. The new pieces stay in Git, so a rebuilt store recovers them.
The order matters: **a finished item releases everything that waits on it at once**, even if it
points to a replacement that has not landed.

1. Check that the old item has no run in progress. Let a running attempt finish first.
2. In the document, replace the old item block with one block per piece. Use `blocked_by` only where
   one piece needs another.
3. In the same change, edit every block that names the old item in `blocked_by`. Name the piece, or
   pieces, it really needs.
4. Commit, then sync:

   ```sh
   tillr item sync --store .tillr/state.db --root .
   ```

   Sync creates the new items and moves the dependents. It leaves the old item open.
5. Close the old item:

   ```sh
   tillr item close --store .tillr/state.db --item <old-id> --by whale \
     --reason "replaced by <new-id-1>, <new-id-2>"
   ```

   A `close-has-open-dependents` refusal means step 3 missed one. Fix the block and sync again. Do
   not switch to `resolved-elsewhere` to get past the refusal: that releases the dependent before
   the work lands.
6. Run `tillr drain why` and check that each dependent waits on a new piece.

If part of the old item already landed, leave that part out of the new blocks. If old and new items
both exist, close only the old ones whose work the new ones fully cover.

The new items do not inherit the old item's unlanded commits. If those are worth keeping, name the
commit in the new block, or file a split instead.

`tillr item supersede` is not part of this. It replaces the text of one criterion, not an item.

## File a split

`tillr drain split` reads a JSON statement and creates the parts in one step. The original stays
open as the parent, its dependents keep waiting on it, and it finishes only after a check that the
landed parts meet its criteria.

```sh
tillr drain split --root . --store .tillr/state.db --item <item-id> < split.json
```

```json
{
  "parts": [
    {"label": "parser", "title": "Parse the file", "share": "The parser reads the file.",
     "leaves": {"fetcher": "Fetching the file."}, "criteria": ["the parser reads the file"],
     "follows": [], "required": true},
    {"label": "fetcher", "title": "Fetch the file", "share": "The fetcher downloads the file.",
     "leaves": {"parser": "Parsing the file."}, "criteria": ["the fetcher downloads the file"],
     "follows": ["parser"], "required": true}
  ],
  "coverage": {"c1": [{"part": "parser"}], "c2": [{"part": "fetcher"}]}
}
```

Every criterion of the parent needs a required part in `coverage`. To start from existing commits,
add a `donor` with the commit's `sha` and `base_sha`, and set `takes` on each part. The fields are
described in [the split statement](../design/tillr-item-split.md#71-the-split-statement).

The command also accepts an item declared in a document, but its parts exist only in the store. Use
it there when keeping the parent's closing check or donor commits matters more than keeping the
pieces in Git.

It refuses an item with an unsettled attempt (`split-in-flight`) or one waiting for an owner
decision (`split-owner-hold`). Settle that first.

## Record work that landed elsewhere

Only do this once the commit is on the trunk:

```sh
tillr item state --store .tillr/state.db --item <item-id> --state resolved-elsewhere \
  --resolves-via commit:<sha> --by whale --reason "finished by hand from the last attempt"
```

## Behavior behind this page

- Breaker limits and what resets them: `EvaluateCircuitBreaker` and
  `ReadCircuitBreakerStatesForItems` in
  [`repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go).
- Seat change for converging builds: `convergingBuilderSeat` in
  [`work_seat.go`](../../tools/tillr-drain/internal/planner/work_seat.go).
- Commits a retry restores: `operatorRetryCandidate` in
  [`retry_candidate.go`](../../tools/tillr-drain/drain/retry_candidate.go).
- Close and its dependents check: `CloseAs` in
  [`lifecycle.go`](../../tools/tillr-item/item/lifecycle.go).
- Split filing and refusals: `FileSplit` in [`split.go`](../../tools/tillr-item/item/split.go).
- Who acts on a tripped breaker: [the whale, not the owner](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner).
