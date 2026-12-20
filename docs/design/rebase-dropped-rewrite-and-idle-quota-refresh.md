---
title: "Rebase-dropped already-applied local commits on trunk advance, and idle quota refresh in the live loop"
status: accepted
stage: DECIDED
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - drain
  - trunk-rewrite
  - quota
  - design
summary: "Adds one last, all-or-nothing absorption check for lost non-landed commits whose change the new trunk already holds, deletes the proved pointer instead of carrying it when that check was used, and lets the sync actor's idle fallback run its sync step when a quota pool is due for a probe; splits the two behaviors under F5."
depends-on:
  - ./unattended-drain.md
  - ../reference/tillr-trunk-history-rewrite.md
  - ../reference/tillr-quota-profile-switching.md
vantage:
  status-chip: true
---

# Rebase-dropped already-applied local commits on trunk advance, and idle quota refresh in the live loop

**Status:** 2026-12-20. Decided; nothing here is built. Read against base `7382f964a433`. [`D-RQR1`](#D-RQR1) through [`D-RQR3`](#D-RQR3) are the **designer's decisions**, made from an operator field report; the owner may overturn any of them. None is an owner ruling.

> **In short.** The field report names two failures in the live drain. Each fix can ship without the other, so the request splits under flaw `F5` (several behaviors) in [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json):
>
> 1. **Part `trunk-rewrite` (criterion `c5`):** when `git pull --rebase` drops a local commit because the new `origin/main` already holds its change, the loop absorbs that commit instead of stopping on `trunk-rewritten`.
> 2. **Part `idle-quota-refresh` (criterion `c6`):** an idle live loop re-probes a due backend quota pool without a restart, so a healthy backend's stale `ALARM backend-window` clears once a fresh reading below the reserve limit is recorded.

**Needs your ruling:** None. The new absorption check never absorbs a recorded trunk landing and runs after every existing absorption step (only when no repair map is present), so [`D-UD11`](./unattended-drain.md#rewritten-blocker-landings) and the existing owner hold on `trunk-rewritten` stay as they are. The quota change keeps [`D-QPS4`](../reference/tillr-quota-profile-switching.md#D-QPS4) as it is.

**Terms used here.**

- *Lost history*: the old trunk tip the loop recorded before trunk moved to a commit that does not contain it. The *lost range* is every commit from `merge-base(lost, tip)` (exclusive) to the lost tip.
- *Recorded trunk landing*: a commit in the set `(*Loop).reconcileRewrittenLandings` builds in `tools/tillr-drain/drain/trunk_rewrite.go` - `landings` rows with `result = 'landed'` and a non-empty `trunk_after`, patch-ref deliveries (`base_ref` under `refs/heads/patch/`) left out, each `trunk_after` resolved through `heavy.RewriteResolve`.
- *Already-applied commit* (a term this document coins): a single-parent lost commit outside that set whose own change, replayed onto the new tip, leaves the tip's tree unchanged.
- *Proved pointer*: the ref `refs/tillr/green` (`GreenRef`), which names the newest trunk commit the heavy checks passed on.

---

## 1. Part `trunk-rewrite`: absorb an already-applied commit (`c5`)

### 1.1 What the tree does today

`(*Loop).observeTrunkLocked` in `tools/tillr-drain/drain/trunk_history.go` handles a trunk that moved off the recorded history. It tries, in this order: a known repair replay (`exactReplay`), `IdentityRewrite` (same tree and message, new authorship or dates), `(*Loop).proveRewrite`, `(*Loop).absorbRoutineDivergence` when the proof is still open, and finally adoption of a known repair map that covers the lost range. If the result is still not `Proved()`, the loop records the lost tip and raises `trunk-rewritten`, which `tools/tillr-drain/holdrules/holdrules.go` hands to `HandlerOwner` (the owner).

`(*Loop).proveRewrite` in `tools/tillr-drain/drain/trunk_rewrite.go` pairs lost commits with trunk commits by `git patch-id --stable` only. A lost commit whose change upstream already carries in a commit with a different patch ID stays in `Unmatched`. That happens when upstream folded the same fix into a larger commit, or applied it with different surrounding lines. Git's rebase drops such a commit as one that became empty. `(*Loop).absorbRoutineDivergence` clears only merge, `[skip ci]` / `[ci skip]`, and empty commits, so an ordinary fix commit freezes the loop.

The tree cannot show which of these the field case was: the report carries no store or commit IDs. The build therefore starts with a failing reproduction (section 1.5) that runs the field sequence, not with a guess.

### 1.2 One added last step in `observeTrunkLocked` (`D-RQR1`)

The new check runs in `(*Loop).observeTrunkLocked` after every existing absorption step (`exactReplay`, `IdentityRewrite`, `(*Loop).proveRewrite`, `(*Loop).absorbRoutineDivergence`, and known-map adoption), and only when all of these hold:

- the absorption came from `(*Loop).proveRewrite` (neither `exactReplay` nor `IdentityRewrite` produced it);
- no known repair map was passed in (`known == nil`);
- the absorption is still not `Proved()`.

The check then looks at every commit `D` still in `Unmatched`. It absorbs them only if **every one** meets all three conditions:

1. `D` has exactly one parent.
2. `D` is not a recorded trunk landing, as defined in the terms above.
3. `git merge-tree --write-tree --merge-base=<D>^ <tip> <D>` exits `0` and prints a tree ID equal to `<tip>^{tree}`.

If every unmatched commit passes, `Unmatched` becomes empty and those commits are listed in a new field on `fixer.RewriteAbsorption` that names the already-applied commits. They get **no** entry in `Pairs`. No single trunk commit replaces any of them, so nothing is written to `trunk_rewrites` for them and no landed marker moves for them. The absorption's `Evidence` text names how many commits this check absorbed. If any unmatched commit fails, the check changes nothing: the absorption keeps exactly the `Unmatched` list it had, and the loop raises `trunk-rewritten` as it does today.

`git merge-tree --write-tree` builds the merge in the object store only; it touches neither the worktree nor the index.

Why the check comes last and is all-or-nothing:

- Every earlier step sees exactly the input it sees today, and the known-map step never runs for this check because `known == nil`. The only outcome the check can change is a `trunk-rewritten` hold that would otherwise be raised.
- A recorded trunk landing never passes condition 2, so a rewrite that still has an unmatched landing when the new check runs keeps its `trunk-rewritten` hold. The check makes no promise about earlier steps: `(*Loop).absorbRoutineDivergence` keeps its current test, which reads raw `landings.trunk_after` values rather than the resolved set, and whatever it clears today it still clears. Narrowing that step is outside this request.
- A lost commit whose change the new tip lacks fails condition 3, so the whole rewrite still holds.

### 1.3 The proved pointer when the check was used (`D-RQR2`)

Today, once an absorption is proved, `(*Loop).observeTrunkLocked` moves `refs/tillr/green` to `Pairs[green]`, or to `GreenOverride` when a repair set one. An already-applied commit has no pair, and a commit paired earlier in the same lost range may sit on a tree that differs from the old one. That is because the dropped change reached the trunk in a different shape.

So when the proved absorption lists at least one already-applied commit, and `refs/tillr/green` exists and is not an ancestor of the new tip, the loop deletes `refs/tillr/green` instead of running the carry. The deletion names the pointer's current value as the expected old value. The after-merge heavy run already handles a missing pointer: it writes the receipt and sets the pointer from the zero value in `tools/tillr-drain/drain/heavy_loop.go`. It proves the new tip as it would after any trunk advance. Leaving the pointer where it is would not work: the same settlement code returns without moving a pointer that is not an ancestor of the proved tip, so an off-trunk pointer would never advance again.

In every other case the existing pointer step runs unchanged. An absorption that lists an already-applied commit never carries a `GreenOverride`, because the check only runs when no known repair map was passed in.

Rejected: carrying the pointer to the tip or to a paired commit. That moves a proof to a tree it was not run on, which [`D-HR3`](../reference/tillr-trunk-history-rewrite.md#D-HR3) forbids. Also rejected: rewinding to an older commit that has a receipt. The tip needs a fresh proof either way, and the rewind adds a receipt search for no gain.

### 1.4 `accept-rewrite` is unchanged

Criterion `c5` asks that the loop either recognize the safe rewrite or let `tillr drain accept-rewrite` settle it. With `D-RQR1` the loop recognizes it, so `fixer.AcceptRewrite` in `tools/tillr-drain/fixer/trunk_rewrite_accept.go` keeps its current checks, including its refusal of a moved-base rebase when the proved pointer is off the trunk. A rewrite the existing steps and the new check cannot prove still stops on `trunk-rewritten` and still goes to the owner. Examples are a dropped non-routine change that upstream does not hold, or a non-routine recorded landing with no patch-ID match.

### 1.5 Tests for part `trunk-rewrite`

In `tools/tillr-drain/drain/trunk_rewrite_pull_test.go`, written first and seen failing:

1. **Field case.** A local non-landed commit whose fix `origin/main` already holds in a commit with a different stable patch ID, plus three newer upstream commits. Run `git pull --rebase origin main`. The loop absorbs the dropped commit with no `trunk-rewritten` hold. If `refs/tillr/green` was on the dropped commit, the pointer is deleted, not carried.
2. **Patch-identical case.** The same sequence with a patch-identical upstream commit still absorbs through the existing patch-ID pass. This guards against regression.
3. **Real loss.** A dropped local commit whose change upstream does not hold, and that is not a routine commit, still raises `trunk-rewritten`.
4. **Recorded landing.** A non-routine recorded trunk landing (an ordinary message, a non-empty change, one parent) whose change upstream holds with a different patch ID is not absorbed by the new check, and the rewrite still raises `trunk-rewritten`.
5. **All or nothing.** A rewrite leaves two commits unmatched: a non-routine local commit whose change the new tip holds, and a `[skip ci]` recorded landing first recorded at `A` and resolved through a recorded rewrite to `B` (whose change the new tip also holds with a different patch ID). The rewrite still raises `trunk-rewritten`, and the local commit is not listed as already-applied.
6. **Repair map present.** With a known repair map passed in, the new check does not run, and the existing repair handling of the pointer and `GreenOverride` is unchanged.

---

## 2. Part `idle-quota-refresh`: re-read a stale quota while idle (`c6`)

### 2.1 What the tree does today

`(*Loop).runSyncStep` in `tools/tillr-drain/drain/sync.go` calls `(*Loop).refreshQuotas` on every non-startup run. `(*Loop).refreshQuotas` probes only pools with a missing or stale reading that are not in failure backoff. The sync actor started by `(*Loop).startSyncActor` runs that step on each wake and on a fallback poll every `StorePollInterval` (`DefaultFallbackPollInterval` when unset). When the poll comes from the fallback timer, a file watcher exists, and `(*Loop).syncIdleFallbackUnchanged` reports nothing changed, the actor returns before `runSyncStep`. In an idle live loop no quota reading is refreshed on that path.

`quotaAlarms` in `tools/tillr-drain/alarms/alarms.go` raises `ALARM backend-window` with cause `quota reading is stale` once a reading is older than the probe interval. It raises `quota reading predates the provider reset` once a window's `ResetAt` has passed. Loop startup calls `(*Loop).refreshQuotasForced`, which bypasses the fresh-reading cache (failure backoff still applies); when a pool is not in backoff and the probe succeeds with every window below the reserve limit, the new reading clears a stale or pre-reset `ALARM backend-window`, which matches what the field report observed on restart.

The first build attempt added a quota deadline to `(*Loop).captureIdleState` in `tools/tillr-drain/drain/idle.go`. That broke `TestReplayIsInvariantToClockRateAndTriggerSuppression` in `tools/tillr-drain/drain/trigger_test.go`, which the conflict record reports. `captureIdleState` decides when the main pass wakes, so it is the wrong place for this.

### 2.2 Skip the idle return when a quota pool is due (`D-RQR3`)

In the fallback callback in `(*Loop).startSyncActor`, the idle early return also requires that no quota pool is due for a probe. "Due" means exactly the pools an unscoped, unforced `policy.RefreshQuotas` would probe on this call. `refreshQuotaPools` in `tools/tillr-drain/internal/policy/quota_probe.go` decides that today:

1. It orders the policies with the active one first.
2. It keeps the first definition of each backend name.
3. It groups backends with a quota command into pools.
4. It treats a pool as due when any member's stored reading is missing or fails `QuotaFresh` for the pool's command, unless the pool is still in its failure backoff.

The build moves that selection into one helper in the same file. Both `refreshQuotaPools` and the guard call it, on the same `(*Loop).allPolicies()` result, so the guard cannot check a backend definition the refresh would never probe. For example, a profile that is not active and defines an already-defined backend name with a different command is shadowed in both. The helper draws backoff jitter through `quotaBackoffJitter` on every call, so the guard and the refresh agree on backend definitions and freshness but can disagree about a pool in its last moments of backoff, for one poll; the next poll decides again. Agreement on the full pool list holds only when both calls see the same jitter, which a test gets by replacing `quotaBackoffJitter` with a fixed function, as the existing tests already do.

When a pool is due, the callback does not return early. It runs the ordinary path: the stop check, `(*Loop).runSyncStep` with its existing locks and its `refreshQuotas` call, and the existing wake when a non-telemetry event follows.

- **Bounded cadence.** The freshness check runs at most once per fallback poll, so the fallback poll interval bounds how long a stale reading can go unnoticed. A refresh probes only pools that have a reading failing `QuotaFresh`; a pool whose readings are all fresh is skipped. A reading can stop being fresh before `QuotaProbeInterval` passes when one of its windows reaches `ResetAt`, and that early re-probe is intended. A failing command keeps the per-pool failure backoff, including provider `Retry-After`; while its pool is in backoff it is not due, so the idle return still holds.
- **`D-QPS4` unchanged.** Time past `ResetAt` still never reopens a quota-probed backend by itself. Only a fresh error-free reading does.
- **`captureIdleState` and `idleUnchanged` unchanged.** No deadline is added to them, so the main pass sees the same idle deadlines as today.
- **Wakes stay as they are.** `drain.quota-updated` stays a non-telemetry event, so a refresh that writes a new reading wakes the main pass once. Classifying it as telemetry was rejected: `policy.ReadQuotaOnlyShut` decides shut backends from the stored readings, so a new reading can change what may dispatch.

### 2.3 Tests for part `idle-quota-refresh`

In `tools/tillr-drain/drain/quota_window_refresh_test.go`, written first and seen failing:

1. An idle live loop with a file watcher, a backend with a quota command, no backend hold, and a stale reading re-probes on the fallback poll and records a fresh reading without a restart. With every window below the reserve limit, the `backend-window` alarm then no longer reports `quota reading is stale`.
2. The same holds for a reading whose window `ResetAt` has passed.
3. With every reading fresh, the idle fallback still returns early and does not run the sync step.
4. A profile that is not active defines the same backend name with a different quota command. The idle fallback still returns early while the active command's reading is fresh.
5. A stale pool still in its failure backoff does not stop the idle fallback from returning early.

In `tools/tillr-drain/internal/policy/quota_pool_test.go`: with `quotaBackoffJitter` replaced by a fixed function, the shared selection helper returns the same pools that `refreshQuotaPools` probes for the same policies, stored readings, and time, including a stale pool inside and outside its backoff.

`TestReplayIsInvariantToClockRateAndTriggerSuppression` must still pass unchanged.

---

## 3. Split and constraints

- **`F5` split.** Part `trunk-rewrite` takes `c5`. Part `idle-quota-refresh` takes `c6`. They share no code path and either can land alone.
- **No new non-test `.go` files under `tools/tillr-drain/drain/`.** Both parts edit existing files there, so `TestArchitecture` in `tools/tillr-drain/architecture_test.go` needs no new entry.

---

## 4. Decision Ledger

Every row is the **designer's decision, made from an operator request**; the owner may overturn it.

| ID | Decision | Date & authority | Rationale and rejected alternatives |
| :--- | :--- | :--- | :--- |
| <a id="D-RQR1"></a>`D-RQR1` | As the last step in `(*Loop).observeTrunkLocked`, after every existing absorption step (`exactReplay`, `IdentityRewrite`, `(*Loop).proveRewrite`, `(*Loop).absorbRoutineDivergence`, and known-map adoption), and only when the absorption came from `(*Loop).proveRewrite`, no known repair map was passed in (`known == nil`), and the proof is still open: if every commit still unmatched has one parent, is not a recorded trunk landing, and makes `git merge-tree --write-tree --merge-base=<D>^ <tip> <D>` exit `0` with `<tip>^{tree}`, absorb them all as already-applied, with no `Pairs` entries. If any fails, change nothing. No earlier step changes. | 2026-12-20, designer (from operator request); owner may overturn | A rebase drops a commit whose change upstream already holds, even when the patch IDs differ. Running last and all-or-nothing means the check can only turn a would-be `trunk-rewritten` hold into a proof, and never changes what an earlier step sees. Rejected: adding the check inside `(*Loop).proveRewrite`, which would shrink the input to `(*Loop).absorbRoutineDivergence` and change its outcome. Rejected: applying the check to recorded landings, which `D-UD11` keeps on the owner path. Rejected: relaxing the owner hold on `trunk-rewritten`. Rejected: changing `accept-rewrite` instead, because `c5` is met by recognition. |
| <a id="D-RQR2"></a>`D-RQR2` | When a proved absorption lists an already-applied commit and `refs/tillr/green` exists and is not an ancestor of the new tip, delete the pointer (guarded on its current value) instead of running the carry; the after-merge run proves the tip. In every other case the existing pointer step runs unchanged, including any repair `GreenOverride`. | 2026-12-20, designer (from operator request); owner may overturn | Keeps [`D-HR3`](../reference/tillr-trunk-history-rewrite.md#D-HR3): no proof moves to a tree it was not run on. Rejected: carrying to the tip or a paired commit. Rejected: rewinding to an older receipt-bearing commit, since the tip needs proof anyway. |
| <a id="D-RQR3"></a>`D-RQR3` | The sync actor's idle fallback return in `(*Loop).startSyncActor` also requires that no quota pool is due, using one helper shared with `refreshQuotaPools`: the active policy first, the first definition of each backend name, a pool due when a member's reading is missing or fails `QuotaFresh`, and a pool in failure backoff not due. When a pool is due, the callback runs the ordinary sync step, which calls `(*Loop).refreshQuotas`. `captureIdleState`, `idleUnchanged`, `drain.quota-updated` classification, and `D-QPS4` are unchanged. | 2026-12-20, designer (from operator request); owner may overturn | One shared helper keeps the guard and the refresh agreeing on which backends count. Rejected: checking every backend definition in every loaded policy, which can defeat the idle return on every poll for a shadowed command the refresh never probes. Rejected: a quota deadline in `captureIdleState`, which broke `TestReplayIsInvariantToClockRateAndTriggerSuppression`. Rejected: treating `drain.quota-updated` as telemetry, since stored readings decide quota-only shut backends. |
