---
title: "Add safe recovery guidance to trunk rewrite holds"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
tags:
  - tillr
  - tillr-drain
  - tillr-view
  - trunk
  - recovery
  - design
summary: "Makes a trunk-rewritten hold explain itself in human and JSON output. When the hold records a trunk rewrite, it says what is blocked, including the next workflow step of started items, and gives three conditional recovery routes with the lost tip filled in. When the hold does not say which branch moved, every part of the diagnostic stays neutral and no trunk command is offered. No hold, ancestry or acceptance check changes, and nothing runs automatically."
depends-on:
  - landing-principles.md
  - ../reference/tillr-trunk-history-rewrite.md
  - ../reference/tillr-restart.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Add safe recovery guidance to trunk rewrite holds

**Status:** 2026-12-25. Decided, not built. The [build plan](./trunk-rewrite-hold-guidance-plan.md) has two tasks, `trhg1` and `trhg2`. Surveyed at `0842e864`.

> **In short.** When the trunk's history is replaced, tillr holds new work and the next workflow step of started items, and tells the operator only to "restore the trunk's history". Two supported commands can also clear the hold, and the hold names neither. This design adds one shared recovery text, shown by `tillr drain why` and `tillr-view`. It gives the trunk routes only when the hold records a trunk rewrite. For any other rewrite hold, the whole diagnostic stays neutral, because the branch that moved may be a fork's.

**Why it matters.** Consumer report Flapboard `TILLR-496` describes a harmless documentation amend that left every new dispatch waiting, with no pointer to the supported recovery. A hold that does not say what it blocks falls short of [Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report).

**Cost.** Two exported types and one function in `holdrules`, and one added JSON field. Each held row grows by the length of the text in [Section 2](#2-what-the-guidance-says) while the hold lasts.

**Needs your ruling:** None. Every entry in the [decision ledger](#6-decision-ledger) is a designer's decision that the owner may overturn.

**Reads with:** the [trunk history rewrite reference](../reference/tillr-trunk-history-rewrite.md), the [restart reference](../reference/tillr-restart.md) and the [roadmap](../roadmap.md#runtime-recovery-and-mechanic).

## Terms

- **Lost tip:** the last trunk commit tillr recorded before the history was replaced.
- **Recorded trunk rewrite:** a hold whose reason is `trunk-rewritten: <lost> -> <observed>`. Only the trunk's own history check writes this form.
- **Bare rewrite hold:** a hold whose reason is `trunk-rewritten` with no pair of tips. It does not say which branch moved.
- **Fork patch branch:** `refs/heads/patch/<fork>`, the branch that receives work delivered to a fork instead of the trunk.
- **Workflow step:** one node of an item's workflow, such as design, build or check. Each step starts through its own dispatch.
- **Keeper:** the `tillr-drain keep` process, which [starts the loop again when it exits](../reference/tillr-restart.md).
- **Heavy proof:** the slow gate checks that run detached from the loop after a landing.
- **Commit map:** a file of `<old-sha> <new-sha>` pairs that says which commit replaced which.

## 1. What the tree does today

1. **The hold names one route of three.** The `trunk-rewritten` rule in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) has the mover (the text saying what clears a hold) `restore the trunk's history`. [`hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) repeats it. The `accept-rewrite` and `rewrite-history` commands exist and are not named.
2. **The hold stops continuations as well as new items.** Before staging, [`pass.go`](../../tools/tillr-drain/drain/pass.go) turns every planned `ActionDispatch` or `ActionRetry` into a hold. The test is on the action, not on whether the item is new, so an item whose earlier step completed also waits. Lanes with a fork patch branch (`lanePatchRef`) are excluded, and running workers continue. No output says any of this.
3. **A bare rewrite hold can be about a fork.** `landCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) records a bare `trunk-rewritten` item fault in two cases: a landing onto a fork patch branch was refused, or a trunk landing was refused with no lost tip recorded.
4. **Two short texts name the trunk whatever moved.** The rule's mover says "the trunk's history", and its plain-English phrase says "Main branch history was rewritten unexpectedly". For a fork refusal, both are wrong.
5. **The commands' defaults can be wrong during a hold.** Without `--old-tip`, `RewriteHistory` in [`rewrite.go`](../../tools/tillr-drain/internal/rewritehistory/rewrite.go) uses the observed tip, which can already be the new one. `--trunk` defaults to `refs/heads/main`, whatever trunk the repository configures.
6. **The commands check less than an operator may assume.**
   - `rewrite-history` refuses while a loop session, a worker or heavy proof is live. It stops none of them and does not look for a keeper.
   - `accept-rewrite` makes no such check. Its help text only says to stop the loop first.
   - `rewrite-history` does not compare the commit map with the full range of replaced commits, so it does not catch every gap.
7. **A command in the mover can be published as ready to run.** `whyUnblockCommand` in [`why.go`](../../tools/tillr-drain/drain/why.go) copies any `tillr drain …` text from the mover into `unblock_command`, unless it contains `<` or `>`.

## 2. What the guidance says

### 2.1 Recorded trunk rewrite

The human output prints this block, with the lost tip in place of `LOST`:

```text
trunk rewrite recovery:
  effect: trunk-bound dispatches and retries do not start while this hold is active.
    This holds new trunk-bound items, and it also holds the next workflow step of a
    started item, even when its earlier step completed successfully. Workers already
    running, and lanes bound to a fork patch branch, are not stopped by this hold.
  choose one route; tillr runs none of them for you:
  1. The old history should come back: restore it, so that the trunk contains LOST again.
     The hold clears on a later pass.
  2. The content is unchanged (only messages, authorship or commit ids differ):
     tillr drain accept-rewrite --root <repo> --store <store> --lost LOST --current <current-trunk-tip> --by <who> --why <reason> --now <RFC3339-time>
     Before running: stop the keeper, then the loop. The command does not check this.
     It refuses a replacement that it cannot match to the lost history.
  3. The content changed and the change has been reviewed:
     tillr drain rewrite-history --root <repo> --store <store> --trunk <configured-ref> --old-tip LOST --commit-map <path>
     Before running: stop the keeper first so it cannot respawn the loop; then stop the
     loop, all workers and detached heavy proof. The command refuses while the loop, a
     worker or heavy proof is live. It does not stop them, and it does not check for a keeper.
     The map holds one "<old-sha> <new-sha>" pair per line, using full commit ids, and must
     cover every replaced commit. Check this yourself: the command does not detect every gap.
     Proof does not carry over to a changed tree. The trunk must be proved again.
```

The build may change line breaks, but must keep every fact and every flag.

### 2.2 Values filled in and values left open

- **`LOST`** comes from the reason, after dropping any trailing ` (no match on the trunk for …)`. Both tips must be single words for the reason to count as a recorded trunk rewrite.
- `LOST` is filled in only when it is 7 to 64 lowercase hexadecimal characters. Otherwise the text shows `<recorded-lost-tip>`, so an unchecked string never enters a command.
- **`--old-tip` and `--trunk`** are always spelled out, because [their defaults can be wrong](#1-what-the-tree-does-today).
- **`--current`** stays open. The trunk may have moved since the hold was recorded.
- Every other `<…>` value stays open. `holdrules` reads neither the store nor the settings, and must not guess.

### 2.3 Bare rewrite hold

No route and no recovery command for the trunk is offered:

```text
rewrite hold recovery (this hold does not record which branch was rewritten):
  effect: this item's landing was refused because its target branch no longer contains
    the commit tillr last saw there. This item waits; the hold does not stop other items.
  next: read the detail under "why" to find the target branch.
    If it names a fork patch branch (refs/heads/patch/<fork>), restore or repair that branch.
    Commands that recover the repository trunk do not apply to it.
    If it names no branch, the landing was onto the trunk and no lost tip was recorded.
    Find out how the trunk moved before choosing a recovery.
    When the branch is right, clear this item's fault:
    tillr drain clear-fault --store <store> --item <item> --fault <seq>
```

### 2.4 The short texts agree with the block

The mover and the plain-English phrase appear in tables and on pages that do not show the block, so they must follow the same split:

| Hold | Mover | Plain-English phrase |
| :--- | :--- | :--- |
| Bare rewrite hold, and the table row itself | `find which target branch was rewritten, then repair it (see recovery)` | `A landing branch's history was rewritten unexpectedly` |
| Recorded trunk rewrite | `restore the trunk's history, or record its reviewed replacement (see recovery)` | `Main branch history was rewritten unexpectedly` (unchanged) |

The neutral text is the default. A reader that looks up the bare reason, or reads the rules table directly, can therefore never show trunk advice for a fork.

Neither mover contains a command, so neither adds an `unblock_command`. The rule's class, stage, handler, bucket and next mover do not change.

## 3. Where it appears

### 3.1 One source

Add to [`holdrules`](../../tools/tillr-drain/holdrules/holdrules.go):

```go
type Recovery struct {
	Target string          `json:"target"` // "trunk" or "unknown"
	Effect string          `json:"effect"`
	Routes []RecoveryRoute `json:"routes,omitempty"` // only for "trunk"
	Note   string          `json:"note,omitempty"`   // only for "unknown"
}

type RecoveryRoute struct {
	When    string   `json:"when"`
	Action  string   `json:"action"`
	Command string   `json:"command,omitempty"`
	Before  []string `json:"before,omitempty"`
	Limits  []string `json:"limits,omitempty"`
}

// RecoveryFor returns nil for every reason except trunk-rewritten.
func RecoveryFor(reason string) *Recovery
```

A `Lines()` method returns the human text, so both programs print the same words.

One unexported parser decides whether a reason is a recorded trunk rewrite. `RecoveryFor` uses it to choose the block, and `For` uses it to choose the mover and phrase, so the two cannot disagree. `For` already adjusts the mover this way for `staging-failed`.

### 3.2 Human and JSON output

| Surface | Human output | JSON output |
| :--- | :--- | :--- |
| `tillr drain why`, with or without an item | Each distinct block once, after the summary | `recovery` on each `trunk-rewritten` row |
| `tillr-view waiting`, live and `--history` | Each distinct block once, after the main table | `recovery` on each `trunk-rewritten` row |
| `GET /api/v1/waiting` | None | The same |
| `GET /api/v1/why`, recorded pass and planner fallback | None | The same |

- Ten items held by one rewrite print the block once.
- `recovery` is left out of a row whose final hold is something else, including a row whose rewrite hold was replaced by a later one.
- No existing field is renamed or removed.

## 4. Failure modes and boundaries

- **Unexpected reason text** gets the neutral diagnostic. `RecoveryFor` never fails.
- **Nothing new is stored.** The guidance is computed from the reason on each read and disappears with the hold.
- **The planner's own overlay is broader than the drain's.** `trunkRewriteHold` in [`why.go`](../../tools/tillr-drain/drain/why.go) does not exclude fork lanes as `pass.go` does. This design does not change which items `why` shows as held. The effect text describes what the drain does.

**One earlier decision narrows.** [Section 2.2 of the unblock-command design](./hold-unblock-ergonomics.md#22-precedence-and-exact-command-per-hold-class) gave `trunk-rewritten` a single `rewrite-history` command in `unblock_command`. That command is wrong for a harmless amend and for a fork. The row now gives no command and points here ([`D-TRHG2`](#D-TRHG2)).

This design does not:

- change when a rewrite hold is recorded or cleared, any ancestry check, or what either command accepts;
- run, schedule or publish a recovery command as `unblock_command`;
- change automatic re-anchoring or the `accept-rewrite` refusal message, which `item-request-71f1ab68f8` owns;
- change how `rewrite-history` runs or reports progress, which `item-request-834d5b7abc` owns;
- revisit missing-worktree handling, which `item-request-3232b23941` covers.

## 5. Done when

1. With a recorded trunk rewrite, `tillr drain why` prints the block in [Section 2.1](#21-recorded-trunk-rewrite) once, with the lost tip in both commands, however many items are held.
2. An item whose earlier step completed is held before its next step, and human and JSON output both say why.
3. `tillr drain why --json` carries `recovery` with three routes and no `unblock_command` on each such row.
4. For a fork refusal, the mover, phrase and recovery text give no trunk recovery advice, and no `accept-rewrite` or `rewrite-history` command appears in human or JSON output.
5. Every `tillr-view` surface in [Section 3.2](#32-human-and-json-output) shows the same guidance.
6. Existing tests for recording, absorbing, accepting and clearing rewrites pass with only the expected text changed.

## 6. Decision ledger

All entries are designer's decisions, made from the filed request for `TILLR-496`. The owner may overturn any of them.

| ID | Decision | Date and author | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TRHG1"></a>`D-TRHG1` | Keep the guidance in one pure function, `holdrules.RecoveryFor`, used by both programs. **Rejected:** separate text in each program, which could drift apart. | 2026-12-25, designer | [Section 3.1](#31-one-source) | No |
| <a id="D-TRHG2"></a>`D-TRHG2` | Keep commands out of the mover and out of `unblock_command`. **Rejected:** publishing one route as ready to run, because choosing a route needs a person to judge what changed. | 2026-12-25, designer | [Section 2.4](#24-the-short-texts-agree-with-the-block) | No |
| <a id="D-TRHG3"></a>`D-TRHG3` | Give three routes for a recorded trunk rewrite, each with its condition, and always spell out `--old-tip` and `--trunk`. **Rejected:** relying on defaults that can name the new tip or the wrong branch. | 2026-12-25, designer | [Section 2.1](#21-recorded-trunk-rewrite) | No |
| <a id="D-TRHG4"></a>`D-TRHG4` | Say that the hold stops trunk-bound dispatches and retries, including the next step of started items, but not running workers or fork lanes. **Rejected:** "no new worker starts", which is false for fork lanes. | 2026-12-25, designer | [Section 2.1](#21-recorded-trunk-rewrite) | No |
| <a id="D-TRHG5"></a>`D-TRHG5` | Print each distinct block once in human output, and put `recovery` on every held row in JSON. **Rejected:** one top-level JSON field, because `GET /api/v1/waiting` returns a list of rows. | 2026-12-25, designer | [Section 3.2](#32-human-and-json-output) | No |
| <a id="D-TRHG6"></a>`D-TRHG6` | Give a bare rewrite hold neutral guidance with no routes. **Rejected:** trunk routes with a warning, which offer unsafe commands for a fork refusal. | 2026-12-25, designer | [Section 2.3](#23-bare-rewrite-hold) | No |
| <a id="D-TRHG7"></a>`D-TRHG7` | Make the rule's own mover and phrase neutral, and use the trunk wording only for a recorded trunk rewrite. **Rejected:** one shared trunk mover, which contradicts the neutral block for a fork; one neutral text for both, which hides from table readers that the trunk itself moved. | 2026-12-25, designer | [Section 2.4](#24-the-short-texts-agree-with-the-block) | No |
