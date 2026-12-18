---
title: "Clear an open drain-heavy-fault alert when a heavy proof of the live trunk tip ends green"
author: "Agent"
date: 2026-12-18
status: accepted
stage: DECIDED
stage-since: 2026-12-18
tags: [tillr, watch, drain, proof, alert, design]
summary: "Amend D-TW47 backward-only: the drain records trunk_sha, the trunk tip it reads fresh inside the store transaction that appends the ended drain.heavy-progress event (never reused from the earlier ancestor-check read; it proves the tip at that read, not at the append instant). drain-heavy-fault reads that event as a broadcast event and clears every open tip episode when a proof ends green with tip_sha equal to trunk_sha."
next: "Build the single follow-up slice in Section 3 across tools/tillr-drain/heavyrun, tools/tillr-watch/rules/drain-heavy-fault.toml, just pack-sync and their tests; the owner may review D-TW-HFG1."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW17
  - ../tillr-watch.md#D-TW22
  - ../tillr-watch.md#D-TW47
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
related:
  - ./lane-children-live-next-run-clear.md
  - ../../reference/tillr-watch/repeated-refusal-shared-cause.md
vantage:
  status-chip: true
---

# Clear an open `drain-heavy-fault` alert when a heavy proof of the live trunk tip ends green

**Status:** 2026-12-18, read against `8ca005ee5600`. [`D-TW-HFG1`](#D-TW-HFG1) is not built yet:
[`drain-heavy-fault.toml`](../../../tools/tillr-watch/rules/drain-heavy-fault.toml) reads only
`drain.heavy-fault` and has no `clear_when`, and `HeavyProgressFact` in
[`heavy_progress_events.go`](../../../tools/tillr-drain/heavyrun/heavy_progress_events.go) has no
`trunk_sha` field. Under owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), this
record lives in its own file and edits zero lines of [`../tillr-watch.md`](../tillr-watch.md). It
amends [`D-TW47`](../tillr-watch.md#D-TW47) backward-only.

> **In short.** A trunk rewrite can move the tip from commit A to commit B while a heavy proof of A
> is running. The proof of A then faults because A has left the trunk, and the proof of B passes
> green seconds later. The `drain-heavy-fault` episode for A stays open because nothing clears it.
> The drain will record the trunk tip it reads just before it records that a proof ended. The rule
> will clear every open tip episode when a proof ends green and the proved tip equals that trunk tip.

**Needs your ruling:** None. [`D-TW-HFG1`](#D-TW-HFG1) answers an operator request filed on
2026-12-18. It is the designer's decision, not an owner ruling, and the owner may overturn it.

## 1. What holds today

- The rule [`drain-heavy-fault`](../../../tools/tillr-watch/rules/drain-heavy-fault.toml) is
  `predicate_match` grouped by `tip_sha` with a one-hour window
  ([`D-TW47`](../tillr-watch.md#D-TW47)). With no `clear_when`, an episode stays open until its
  event leaves the window, and then it waits for an operator to settle it.
- The drain's own alarm, `heavyFaultAlarm` in
  [`trunk_proof.go`](../../../tools/tillr-drain/alarms/trunk_proof.go), already treats the fault as
  over. It looks for a later `drain.heavy-fault-cleared` event, or a later `drain.heavy-progress`
  event whose `phase` is `ended` and whose `outcome` is `green` or `red`. So the watch rule and the
  drain alarm disagree.
- **A green proof is not always a proof of the live tip.** Proofs run one at a time, and the trunk
  can advance while one runs. The green branch of the heavy runner in
  [`heavy.go`](../../../tools/tillr-drain/heavyrun/heavy.go) rereads the trunk and calls
  `fixer.TrunkAncestor(ctx, r.Root, tip, current)`. It accepts a proved tip that is an ancestor of
  the current tip without being equal to it. So a green `ended` event alone does not show that the
  live trunk tip is green.
- The ended event is written by the heavy runner's progress finish in
  [`heavy_progress_events.go`](../../../tools/tillr-drain/heavyrun/heavy_progress_events.go). Its
  payload, `HeavyProgressFact`, carries `tip_sha`, `phase` and `outcome`, but not the trunk tip at
  the end.
- The green proof names a different tip than the faulted one, so a group-keyed `clear_when` cannot
  clear the old tip's episode. The engine already has a cross-group clear: the `broadcast_events`
  key. It is checked by `validateBroadcastEvents` in
  [`rules.go`](../../../tools/tillr/watch/rules.go), and `observeBroadcastRecord` in
  [`pattern.go`](../../../tools/tillr/watch/pattern.go) evaluates `clear_when` against every open
  subject. The landed rule
  [`drain-repeated-refusal.toml`](../../../tools/tillr-watch/rules/drain-repeated-refusal.toml)
  already uses it.
- The expression grammar compares any two operands with `==`, including two event fields
  (`comparison` in [`expression.go`](../../../tools/tillr/watch/expression.go)), and has `empty()`.

## 2. The contract ([`D-TW-HFG1`](#D-TW-HFG1))

### 2.1 The recorded fact

`HeavyProgressFact` gains `trunk_sha` (`json:"trunk_sha,omitempty"`). The drain sets it only on the
`ended` phase.

- **Fresh read, inside the append's transaction.** The drain reads
  `git rev-parse <trunk>^{commit}` inside the `WriteTx` closure in `writeLocked`, immediately before
  its `tx.Append` of the `ended` event. It never reuses an earlier read. In particular it does not
  reuse the `current` value that the green branch in `heavy.go` reads for its ancestor check.
  Green-evidence publication and the `refs/tillr/green` update run between that check and the
  progress finish, and the trunk can move during them.
- **If the read fails,** the field stays empty. An empty field never equals a tip, so the alert
  stays open: there is no fallback that guesses the tip.
- **What the field proves, and what it does not.** `trunk_sha` is the trunk tip at that read: after
  the proof finished, and as close to the append as a read can be. It does not prove the tip at the
  instant of the append. A Git ref is not part of the store transaction, and the trunk rewrite in
  the request need not take the land lock in `tools/tillr-land`. So no read of the trunk can be
  bound to the append without a lock that every trunk writer takes. If the trunk moves from A to B
  between the read and the append, the event records `tip_sha` and `trunk_sha` both A, and the rule
  clears the open episodes even though B has no green proof yet.
- **Why the designer accepts that gap.** It is the same read-then-write gap any check of an
  unlocked ref has, and it is narrowed to one `rev-parse` and one insert. The cleared episodes are
  faults on tips recorded before the read, which a green proof of the tip live at that read does
  answer. B is not left unwatched. Proofs run one at a time and the next one proves B. A fault on B
  appends after this event and opens a new episode. Until B is proved green, the shipped
  [`trunk-proof-lag`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml) rule still compares
  `refs/heads/main` with `refs/tillr/green` and alerts if B stays unproved. A lock taken by every
  trunk writer would close the gap. It was rejected as far more than the request asks for.

### 2.2 The rule

`drain-heavy-fault` keeps its id, scope, severity, `group_by = "tip_sha"`, `window = "1h"`,
guidance and delivery, and changes as follows:

```toml
[rule.reads]
events = ["drain.heavy-fault", "drain.heavy-progress"]

[rule.when]
group_by = "tip_sha"
pattern = "predicate_match"
window = "1h"
match = 'event.kind == "drain.heavy-fault"'
broadcast_events = ["drain.heavy-progress"]
clear_when = 'event.kind == "drain.heavy-progress" and event.phase == "ended" and event.outcome == "green" and not empty(event.trunk_sha) and event.tip_sha == event.trunk_sha'
```

- **Live tip only, at the read.** The clear holds only when the proved commit equals the trunk tip
  read inside the append's transaction ([§2.1](#21-the-recorded-fact)). That is the meaning of "the
  live trunk tip" here. It is not a claim about the instant of the append. A green proof of an
  ancestor, after the trunk advanced during the proof, leaves the alert open until a later proof of
  the live tip ends green.
- **Why not compare with `refs/heads/main` in the rule.** That would need a `git_refs` projection,
  which ties a `core` rule to the `charter:git-landing` scope. Recording the tip on the event keeps
  the rule `core`, so the designer rejected the projection.
- **Green only.** The request says "turns green". A `red` ending does not clear the episode, which
  is narrower than `heavyFaultAlarm`. A red proof already alerts through the revert rules and the
  `trunk-proof-lag` reopen.
- **A later fault opens a new episode** under [`D-TW17`](../tillr-watch.md#D-TW17). A green proof
  recorded before the fault does not clear it, because `predicate_match` clears only on a later
  event.

## 3. The follow-up build slice

One build item does all of the following:

- Add `trunk_sha` to `HeavyProgressFact` and set it on the `ended` phase as in
  [§2.1](#21-the-recorded-fact). Add a test in `tools/tillr-drain/heavyrun`: a green proof whose
  tip is the trunk tip records equal `tip_sha` and `trunk_sha`. A green proof whose trunk advanced
  after the ancestor check, but before the progress finish, records the newer `trunk_sha`. A failed
  trunk read records no `trunk_sha`.
- Edit [`drain-heavy-fault.toml`](../../../tools/tillr-watch/rules/drain-heavy-fault.toml) as in
  [§2.2](#22-the-rule) and run `just pack-sync`.
- Extend `TestDrainHeavyFaultRule` in
  [`heavy_fault_rule_test.go`](../../../tools/tillr-watch/heavy_fault_rule_test.go) with a scratch
  store test:
  - A fault on tip A, then a green `ended` proof with `tip_sha` and `trunk_sha` both B, leaves no
    open episode for A.
  - A green `ended` proof whose `trunk_sha` differs from its `tip_sha`, or is missing, leaves it
    open.
  - A `red` ending, a `started` or `progress` phase, or a green proof recorded before the fault
    leaves it open.
- `tillr watch lint` passes on the shipped rules.

## Decision Ledger

| ID | Decision | Date | Built |
| :--- | :--- | :--- | :--- |
| <a id="D-TW-HFG1"></a>**D-TW-HFG1** | Designer (answering a 2026-12-18 operator request; not an owner ruling, and the owner may overturn it): the drain records `trunk_sha`, the trunk tip it reads fresh inside the store transaction that appends the `ended` `drain.heavy-progress` event, immediately before the append. It proves the tip at that read, not at the instant of the append; the remaining gap and why it is accepted are in [§2.1](#21-the-recorded-fact). `drain-heavy-fault` reads that event as a broadcast event and clears every open `tip_sha` episode when a proof ends with `outcome == "green"` and a non-empty `trunk_sha` equal to its `tip_sha`. Its group, window, match on `drain.heavy-fault` and delivery are unchanged. This amends [`D-TW47`](../tillr-watch.md#D-TW47) backward-only. | 2026-12-18 | no |
