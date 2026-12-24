---
title: "Allow split-closing-extend to settle a split parent as superseded - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - split-closing-extend-superseded-outcome.md
summary: "Resurveyed at commit 05e99e555029: e790406c already landed the outcome=superseded exit on trunk (statemap, parser, evidence checks, atomic settlement, event replay, view projection). The one remaining slice (scse1) refuses every commit the parent or its parts ever landed instead of only each part's current landing, makes refusals and the extension brief complete, and adds the missing refusal, recovery, reopen and view tests."
---

# Implementation plan: allow `split-closing-extend` to settle a split parent as superseded

**Design:** [`split-closing-extend-superseded-outcome.md`](./split-closing-extend-superseded-outcome.md)
**Tree surveyed at:** `05e99e555029` (2026-12-24)

**Build status:** 2026-12-24. The main feature is already on trunk: `e790406c` landed it separately from this plan's own lane. The remaining build slice is `scse1` below, which closes one evidence gap, two message gaps and the test gaps. Build it as edits to the code on trunk. Do not build the feature again.

## Ground truth on HEAD (`05e99e555029`)

**Already built by `e790406c`; keep it working and do not replace it:**

- [`candidate-landing.sm`](../../tools/tillr-drain/internal/candland/candidate-landing.sm), [`handlers.go`](../../tools/tillr-drain/internal/candland/handlers.go), the generated transitions and [`candidate-landing-transitions.md`](../reference/candidate-landing-transitions.md) define `split_closed`, `Superseded`, `SplitExtendSuperseded` and `CloseSplitParentSuperseded`.
- [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) holds the whole path: `parseExtensionOutput` and `validateSupersededSchema` (JSON shape), `verifySupersededEvidence` (Git checks before the write transaction), `validateSupersededStore` (criteria, own-part and `item:` checks), and the superseded branch of `settleExtend` (finding, close, event, then receipt).
- `ReadState` replays `ClosedKind`: it sets `st.Closed`, clears `st.Held` and marks the run settled, so `st.Started` is nil and `RunningLanes` omits the lane. A later `StartedKind` clears `st.Closed`. The earlier lane candidate that left the closed run active is not the code on trunk.
- [`drain/split.go`](../../tools/tillr-drain/drain/split.go) wires `IsCommitAncestor` and `OnClose`; [`drain/events.go`](../../tools/tillr-drain/drain/events.go) registers the event; [`tillr-view/split.go`](../../tools/tillr-view/split.go) replays it in both queries.
- Tests that name the outcome: a `settle split extend` case in `TestSplitParentCompletionTransitions`, `TestParseSupersededExtensionOutput`, and the end-to-end `TestSplitClosingExtendClosesParentWhenFindingCriteriaAreSuperseded`.

**Still missing:**

1. **Own-commit evidence gap.** `validateSupersededStore` builds `ownCommits` from `landings[].Commit`. That value comes from `item.ReadSplitPartLandings`, which reports only `CurrentLanding(...).TrunkAfter`: the latest final landing that was not reverted. An earlier, reverted or early (documents-only) landing of a part, any landing of the parent, and the replacement of a rewritten landing commit can all be trunk ancestors, so all pass as evidence today.
2. **Refusals name one ID at a time.** `validateSupersededStore` returns at the first unknown criterion and the first omitted finding criterion. Three consecutive refusals trip the circuit breaker, so a payload with several mistakes can be held before the design seat has seen them all. The unknown or unlanded `item:` refusals also do not say to cite `commit:<sha>` instead.
3. **The brief contradicts itself.** The `## Settled decisions` section of `FormatExtensionBrief` still says without condition to add at least one new required part, although its Task section offers the superseded exit.
4. **Untested behavior.** No test named above covers the settlement refusals, receipt recovery, restart after reopen, the close hook, dependents after a superseded close, or the view projection.

## Map and traps

- **Filter on `result = 'landed'`.** `prepareLanding` in [`landing.go`](../../tools/tillr-land/land/landing.go) sets `trunk_after` to the current trunk tip before it decides, so a `refused` or `squash-conflict` row holds somebody else's commit. A query on `item_id` alone would refuse valid superseding commits.
- **Do not filter on `kind` or reverts.** The question is what these items ever landed, not what is current. Do not reuse `CurrentLanding`, and do not change `ReadSplitPartLandings`: its callers need the current landing.
- **Follow rewrites forward.** `trunk_rewrites` maps `old_sha` to `new_sha` when trunk history is rewritten. Landing rows keep the old SHA, while evidence may name the new one. Use the recursive forward walk that `currentLandingQuery` in [`current_landing.go`](../../tools/tillr-item/item/current_landing.go) uses. Older and minimal stores may lack either table: check `sqlite_master` first, as `landingTables` does there.
- **Keep the new reader in `split_closing.go`.** Do not change `tools/tillr-item`. Do not add a second parser or settlement file beside the code on trunk.
- **Refusal routing depends on message prefixes.** `settleExtend` treats a store-check error as a refusal only when it starts with `outcome "superseded"` or `invalid superseded evidence`. Any other prefix is returned as an infrastructure error and leaves the run unsettled.
- **The check already runs at the right time.** `validateSupersededStore` runs once before the Git checks with the pointers as written, and again inside `WriteTx` with full 40-character SHAs. The second run decides; keep the own-commit check inside it and add no Git subprocess there.
- **Fixture collision.** `landPartOnTrunk` in [`drain/split_closing_test.go`](../../tools/tillr-drain/drain/split_closing_test.go) uses `land-<item>` as the primary key, so calling it twice for one part fails. Insert the extra history rows with their own `landing_id`.
- **Brief preflight.** Literal braces added to `FormatExtensionBrief` are counted by the preflight test; keep `TestSplitClosingBriefsPassPreflight` green. Leave `FormatDefectiveBrief` alone.
- **Pack mirror.** `tools/tillr-drain` and `tools/tillr-view` are mirrored under `yolo-packs/tillr/files/local/share/tillr/`. Run `just pack-sync` and commit the mirror changes with the source.
- **Scope boundary.** No statemap change is needed. Do not relax the missing `split-extension.json` hold, emit `drain.graph-completed` on this path, change `split-defective-repair`, or edit `docs/design/tillr-item-split.md`.

## Tasks

### Task scse1: Support explicit `outcome: "superseded"` exit in `split-closing-extend` and add `tools/tillr-drain` unit tests

The exit itself is on trunk since `e790406c`; this task finishes [`D-SCSE2`](./split-closing-extend-superseded-outcome.md#D-SCSE2) and the test coverage for [`D-SCSE1`](./split-closing-extend-superseded-outcome.md#D-SCSE1) through [`D-SCSE5`](./split-closing-extend-superseded-outcome.md#D-SCSE5). The task is not already satisfied: a commit is required.

1. **Failing test first.** In `tools/tillr-drain/drain/split_closing_test.go`, add `TestSplitClosingSupersededRefusesOwnLandingHistory`. Give a part an older `landed` row and a newer one, cite the older commit, and watch the parent close when it must be refused.
2. **Fix the evidence gap.** In [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go), add `readOwnLandedCommits(r *store.Reader, itemIDs []string) (map[string]bool, error)`. It returns every non-empty `trunk_after` from `landings` rows with `result = 'landed'` for those items, whatever their `kind` or revert status, plus every forward replacement in `trunk_rewrites`. `validateSupersededStore` calls it with the parent and every part in `statement.Parts`, replaced parts included, and uses the result in place of `ownCommits` from `landings`.
3. **Complete the refusals.** `validateSupersededStore` lists all unknown criterion IDs in one message and all omitted finding criterion IDs in one message. An unknown or unlanded `item:` refusal adds that a landed `commit:<sha>` can be cited instead.
4. **Fix the brief.** In `FormatExtensionBrief`, make the "add at least one new required part" line apply only when writing a `SplitExtension`.
5. **Add the remaining tests** listed in `c4`, then run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 120s ./internal/candland ./internal/splitclosing ./drain -run 'Split|Superseded|TestRequiredPart' && go -C tools/tillr-view test -timeout 60s . -run 'Split' && go run -C tools/statemap ./cmd/statemap-repo-check --liveness && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** The `split_closed` state, `Superseded` input, `SplitExtendSuperseded` guard and `CloseSplitParentSuperseded` effect already on trunk still route a superseded outcome to `split_closed` from `StateSplitExtending` and to refusal, then a repeat hold, from `StateSplitDefectiveExtending`; `statemap-repo-check --liveness` passes.
  - **c2:** Superseded evidence is refused when a `commit:` pointer resolves to any commit the parent or any of its split parts ever landed: current, earlier, reverted, early, or the forward replacement of one in `trunk_rewrites`. A commit that appears only as `trunk_after` on a non-`landed` row of those items is not refused for that reason. One refusal lists every unknown criterion ID, one lists every omitted finding criterion ID, and an unknown or unlanded `item:` refusal points to `commit:<sha>`. The extension brief requires a new part only when a `SplitExtension` is written, and the brief preflight test passes. The existing refusals and the missing `split-extension.json` hold are unchanged.
  - **c3:** The settlement already on trunk is preserved: a valid superseded outcome closes the parent with its finding and `drain.split-closing-closed` in one transaction, without `drain.graph-completed`; after it, `ReadState` returns nil `Started`, `RunningLanes` omits the run's lane, and a later start after reopen clears `Closed`.
  - **c4:** Tests in `tools/tillr-drain` cover each own-commit case and the non-`landed` row case in `c2`; refusal of zero findings, several unknown or omitted criteria, a nonexistent or off-trunk commit, an unknown or unlanded item, the parent and its own part as `item:` evidence; an error without settlement when `IsCommitAncestor` is nil; the defective-repair refusal and repeat hold; an orphaned `closing-superseded.json` replaced on retry; `OnClose` called once; `why` reporting `done` for the closed parent; a `blocked_by` dependent and a `waiting_on: item:<parent>` waiter released; and `item.Reopen` returning the parent to `blocked`, with the next start clearing `Closed`. A `tools/tillr-view` test covers `drain.split-closing-closed` clearing a hold. `pack-sync-check` passes.
