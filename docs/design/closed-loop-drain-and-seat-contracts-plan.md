---
title: "Build and verify closed-loop drain recovery in an isolated pilot"
status: accepted
stage: DECIDED
updated: 2026-12-30
planning-actions: none
next: "File Slice 0 and prove strict admission and rollback before the live pilot."
depends-on:
  - closed-loop-drain-and-seat-contracts.md
summary: "Build order, source ownership, red controls, and rollout for the named pilot queue."
---

# Build and verify closed-loop drain recovery in an isolated pilot

**Written against:** `02a668c84ad2ad38877e88ee204ad5dc95d39bf8`, December 29, 2026 (checkout clock).
**Design:** [Accepted design and decision ledger](closed-loop-drain-and-seat-contracts.md#decision-ledger). The design wins on behavior, the tree on current facts, and this plan is the first thing to correct. See the [Tillr glossary](../glossary.md) for drain, store, item, seat, lane, and watcher; see the design for [statemap, recovery episode and child slot](closed-loop-drain-and-seat-contracts.md#the-graph-proves-the-handoff-not-just-a-local-arrow), [seat contract and spike](closed-loop-drain-and-seat-contracts.md#a-seat-gets-work-that-fits-its-contract), and [cord and fault buckets](closed-loop-drain-and-seat-contracts.md#only-three-conditions-pull-the-cord).

## How to dispatch these items

Each slice below is one filing, one worktree and one commit. Its heading gives the filing title, its dependency is the queue prerequisite, and its witness is the acceptance criterion. The `ID`, `After`, and `Criteria` fields under Tasks are the filing input read by `tools/tillr-item/item/companion_plan.go:parseCompanionPlan`. `planning-actions: none` is required for a companion plan: the design routes it and the task entries carry the work, so the plan itself is not an extra planning action. Verify the synced IDs before activation. Admit only those exact IDs, not a prefix, label, whole roadmap, or intake source. File the items under the top milestone `ms-closed-loop-drain-pilot`; the milestone orders release, and the explicit list authorizes admission. Do not replace existing ranks or move backlog into the pilot.

| Wave | Items in filing order | Release condition |
| :--- | :--- | :--- |
| 0 | 0 | Prove strict admission and rollback off the live store; then activate and immediately dispatch the verified list (Decision #19). |
| 1 | C1, C2, C3, C8, C9 | C8 may start after C1 and C9 after C8 and C3. Land C8's CLI changes after C2 if their checker integration overlaps. |
| 2 | C4, C5, C6, C7 | Prepare replays independently after C3. Land shared edits C4 → C5 → C6 → C7. |
| 3 | S1, S2, S3 | S1 may prepare after C3; land after C5 for retry provenance and after C6 for settlement ownership. |
| 4 | E1, E2 | Freeze the respective cases before running; don't widen admission after publication. |

**Shared write boundary.** The store writer commits admission, settlement and consumption; a planner may select an action from a read snapshot and still lose the compare-and-write race. In particular, serialize edits to `drain/item_fault.go`, `drain/pass.go`, `drain/workflow.go`, `schema/schema.go`, `schema/ddl/ddl.go` (under `tools/tillr-drain/`), `.statemap.json`, generated references and mirrors. Rebase before regenerating. C9 owns reads only and must land after C3 if both touch view startup. E1 and E2 serialize benchmark manifest and replay code. Follow [landing principles](landing-principles.md). These are coordination fences (tier 3); transaction guards and production verification are mechanical (tiers 1 and 2).

**Common preconditions and report.** Start on the landed prerequisites with a clean tree, run the named test with the new fixture first, and record the failed assertion before changing production. Names beginning `TestPilot` below are new test names, not claims about existing tests. A compile failure or `no tests to run` is not a red control. Re-run that command green and the broader gate. Report the red/green output, artifact identities, and tree drift. For any source slice that ships mirrored files, run `just pack-sync` followed by `go run -C tools/tillr ./cmd/pack-sync-check` in the same commit; do not edit mirrors directly. Stop without committing if the red reason differs, a named seam has disappeared, another writer has dirty files, an edit crosses a fence, or a gate is red outside this item. File an upstream blocker instead of widening scope. Private factoring and fixture helper names are cheap; changing owner authority, admission credentials or on-disk interpretation is not.

## Tasks

### Task 0: Prove the baseline and isolate pilot admission

- **ID:** `item-closed-loop-0`
- **After:** none
- **Criteria:**
  - **c1:** Only the named pilot roots and eligible attached children can claim; unrelated ordinary, express and generated work stays parked across restart and rollback.

**Independent. Settled:** “Admit only explicitly named machinery, benchmark and replay items and their eligible attached work.” Rollout starts dispatch immediately, and rollback stops new pilot admissions without undoing runs or receipts.

#### Baseline observed before planning

Run from the repository root. The installed local CLI checks one file per invocation; repository mode also verifies generated output. Checked on the written-against tree:

| Command | Observed result |
| :--- | :--- |
| `statemap check` | Exit 2, usage requires one `<spec>`. This is not a repository check. |
| `git ls-files 'tools/*.sm' \| while IFS= read -r f; do statemap check "$f" --liveness \|\| exit; done` | Exit 0, 18 tracked source specs, no findings. |
| `go test -C tools/statemap -count=1 ./...` | Exit 0, nine test packages passed; `internal/testfixture` has no tests. |
| `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` | Exit 0, no findings; source structure and generated drift green. |
| `go run -C tools/statemap ./cmd/statemap-repo-check --live-consumers` | Exit 0, no findings at current enrollment. |
| `go run -C tools/tillr ./cmd/pack-sync-check` | Exit 0; 13 module mirrors, 2,539 module files, 23 statemap/skill files in each delivered statemap copy. The dated docs snapshot reported five changed source documents; this was the normal check, not `--fresh`. |

The seed's report of candidate-landing export drift did not reproduce. The command below reported 18 names twice, including `candidate_landing`; the two copies are source and distribution, not two canonical machines. `tools/tillr/packsync/packsync.go` checks delivered statemap file sets, content and executable bits separately; use `just pack-sync statemap` to regenerate both copies.

```bash
git ls-files '*.sm' | while IFS= read -r f; do sed -nE 's/^machine ([^ :]+).*/\1/p' "$f"; done | sort | uniq -cd
```

If a rerun finds drift, restore the producer/output agreement as separate baseline work; don't remove the mirror or suppress the check.

#### Implement and rehearse the boundary

- **Read and reuse:** `tools/tillr-drain/dispatch_scope_face.go:dispatchScopeFace` writes `dispatch_intake_sources`, `dispatch_scope_unpaused`, `dispatch_roadmap_focus` and `dispatch_scope_rules` through `internal/runtimeconfig/runtimeconfig.go` (`EffectiveDispatchScope`). These are store overrides, not `[lanes]` values in `tools/tillr/settings/settings.go`. `tools/tillr-drain/main.go:cutoffFace` calls `drain/heavycadence_bridge.go:SetCutoff`; `tools/tillr/heavy/cutoff.go:CutoffKey` is `release_cutoff`. `tools/tillr/heavy/roadmap_milestones.go:MilestoneBoundary` reads synced milestone position and identity. `MilestoneAdmittedSet` and `computeDispatchScopeAdmitted` in `internal/planner/plan.go` are separate predicates. `tools/tillr/cutoffadmission/admission.go:Decide` still permits stored repair and express credentials past a normal cutoff. The ordinary scope always admits `isMandatoryDispatchScopeRepair`, even with every `--only` rule off. Neither current switch, alone or together, is the strict boundary.
- **Change:** Add an opt-in strict pilot mode to `dispatchScopeFace` and `runtimeconfig.go`, persisted as one pilot record in existing `RuntimeConfigSchema` (`schema/ddl/ddl.go`). CLI spellings below are **new** and part of this slice. Record the milestone ID and exact root IDs together with the active/paused state. Use the same eligibility calculation for `HeldByDispatchScope`, initial planning, `running_agents.go:UnleasedWorkflowPausedByDispatchScope`, and the admission recheck in `drain/pass.go` using `tx.Reader()`. Fail closed for incomplete/mismatched settings. Strict mode intersects the pilot roots and qualifying attached descendants with the active cutoff; skip global repair, express, source, upstream dependency and followup seeding. Reuse persisted split membership for eligible parts and committed parent-child linkage for repairs, never an ID prefix. C3 extends the attachment reader to its child slots. Keep the ordinary scope unchanged and retain its settings in place. Faults must not punch a hole in the list or erase the identity S3 uses to count unresolved admitted work.
- **Tests first:** Extend `tools/tillr-drain/dispatch_scope_test.go` and add the claim replay in `tools/tillr-drain/drain/item_fault_store_test.go`. With a synced pilot milestone, `pilot-a` and `pilot-b`, add a lower ordinary item, unset-rank express item, unattached generated item with `repair_kind=defect`, and an unrelated `TrunkRepair`/`fixer-main-*`. Give a generated `defect` with the same credential a committed link to `pilot-a`; also attach a child without a credential and leave it outside milestone eligibility. Assert only the pilot roots and qualifying child can receive claims. Remove a root after planning but before claim; the transaction must refuse it. Reopen the store with an in-flight pilot run and a parked backlog fault; pause, restart, verify no new claim, then explicitly restore the captured prior scope/cutoff and verify preserved ranks, run and evidence. `--only` with all rules false is the negative control for the mandatory fixer bypass.
- **Gates:** `go test -C tools/tillr-drain -count=1 ./... -run 'TestPilotAdmission|TestDispatchScopeFace|TestSetCutoffByIDStoresIDAndPlace'`; repeat the baseline table's successful commands; `go run -C tools/tillr ./cmd/pack-sync-check` after syncing changed modules. Ship CLI discovery in `tools/tillr-drain/discovery.go`, help, and rollout/rollback in [drain README](../../tools/tillr-drain/README.md). No change to ordinary cutoff credentials or `.tillr.toml` lane policy.
- **Commit:** `feat(drain): isolate dispatch to the named pilot milestone`

#### Operator runbook (after the rehearsal is green)

Use [the whale operating manual](../reference/whale-operating-manual.md) to identify the target. Verify the replacement binaries before stopping anything. Stand down its keeper and then stop the loop without `--end-runs` before changing cutoff or syncing. First run on a disposable clone and store. `ROOT` is that checkout, `STORE` is its initialized store, and `PILOT_IDS` below is the declared inventory; verify it against the sync report before use. Verify the synced milestone resolves by stable ID, precedes the existing work milestones, and contains the pilot work; if the sync doesn't materialize the pilot items, correct their filing before activation. On the planning baseline, sync into a disposable store created all 15 task IDs under that heading and also previewed a separate design item. The cutoff resolved at position 2 (`Ordering basis` precedes the first work milestone), with `item-closed-loop-e2` as its boundary. Neither the raw position nor that extra design item authorizes admission. Compare existing ranks before and after sync; never use a rank rewrite as isolation. Keep the previous cutoff target (or inactive state), prior scope JSON, and original launch arguments as rollout evidence.

```bash
cd "$ROOT"
tillr-item sync --root "$ROOT" --check-plan docs/design/closed-loop-drain-and-seat-contracts-plan.md
tillr-item sync --root "$ROOT" --store "$STORE" --roadmap docs/roadmap.md --dry-run --json
PILOT_IDS=$(printf '%s\n' item-closed-loop-{0,c1,c2,c3,c8,c9,c4,c5,c6,c7,s1,s2,s3,e1,e2} | paste -sd, -)
tillr-drain dispatch-scope --root "$ROOT" --store "$STORE" --status --json
tillr-drain cutoff --root "$ROOT" --store "$STORE" --status --json
tillr-drain keep --root "$ROOT" --stop
tillr-drain stop --root "$ROOT" --store "$STORE"
tillr-item sync --root "$ROOT" --store "$STORE" --roadmap docs/roadmap.md --json
tillr-drain cutoff --root "$ROOT" --store "$STORE" --stop-after ms-closed-loop-drain-pilot
tillr-drain dispatch-scope --root "$ROOT" --store "$STORE" --pilot ms-closed-loop-drain-pilot --only "$PILOT_IDS"
tillr-drain dispatch-scope --root "$ROOT" --store "$STORE" --status --json
just tillr-restart --root "$ROOT"
```

Use the verified Slice 0 binaries. Slice 0 must land through an isolated implementation worktree, before turning on the new pilot mode; it cannot bootstrap that mode by dispatching itself through it. The proposed `--pilot … --only …` operation must overlay, not rewrite, ordinary scope; refuse empty, unknown or wrong-milestone IDs. Inspect the first pass and actual claims immediately after restart, not just the configured list. Later wave items are listed but blocked by their prerequisites. If the boundary or evidence fails, run `tillr-drain dispatch-scope --root "$ROOT" --store "$STORE" --pause-pilot` (new) immediately; keep settling existing runs. Restore the captured cutoff with `tillr-drain cutoff --root "$ROOT" --store "$STORE" --stop-after "$PREVIOUS_TARGET"`, or `tillr-drain cutoff --root "$ROOT" --store "$STORE" --clear` if previously inactive, while pilot admission remains paused. Confirm the ordinary scope is unchanged; restore it only with explicit `tillr-drain dispatch-scope --root "$ROOT" --store "$STORE" --leave-pilot` (new). Never use `--all` as shorthand for restoration. Rehearse pause and leave separately, including with persisted settings across restart. No live mutation belongs to the planning commit.

### Task c1: Check composition over one canonical graph

- **ID:** `item-closed-loop-c1`
- **After:** 0
- **Criteria:**
  - **c1:** The canonical checker refuses duplicate machines, missing outcomes, manual-only fallback and indefinite refusal or deadline reset while preserving local exports.

**After 0. Settled:** Every committed admission and observation outcome needs a winning automatic path; an indefinite refusal cannot be hidden by success. Manual edges, shutdown and projections cannot prove progress. The concrete `.sm` composition grammar, slot compatibility rules, `scope=episode` bounds, strict enrollment marking, and `SM014`–`SM017` rules are settled in [the design's composed `.sm` grammar section](closed-loop-drain-and-seat-contracts.md#composed-sm-grammar-slot-rules-bounds-and-strict-enrollment) (Decision #21, designer's specification open to owner overturn).

- **Change:**
  - **Spec & parser (`tools/statemap/spec/model.go`, `parser.go`):** Add `Machine.Strict bool`, `Machine.Slots []SlotDecl` (`Line`, `Name`, `Machine`, `Entry`, `Outcomes []string`, `Deadline string`), `State.Awaits string`, `BoundedSpec.Scope string` (`BoundScopeEpisode = "episode"`), `SpawnSpec` (`Line`, `Machine`, `Entry`, `Slot`), `AwaitSpec` (`Line`, `Slot`, `Outcomes []string`), and `Transition.Spawns`/`Transition.Awaits`. Parse bare `strict` in `parseMachineBody` (forbidding `storage:`), top-level `slot <name> machine=<machine> entry=<state> [outcomes=<o1,o2,...>] [deadline=<duration>]` via `parseSlot`, `awaits=<slot>` in `applyStateAttr`, `spawns <machine> entry=<state> slot=<slot>` and `awaits <slot> outcome=<o1[,o2,...]>` in `parseTransition`, and optional `scope=episode` in `parseBounded`.
  - **Canonical loader & config (`tools/statemap/verify/verify.go`, `.statemap.json`):** Add optional `Roots []string` (`json:"roots,omitempty"`) to `verify.Config` and `Strict bool` (`json:"strict,omitempty"`) to `verify.SpecConfig`. Factor `loadConfig`, `discoverSpecs` (restricting to `Roots` prefixes when non-empty, then applying `Exclude`), and spec parsing into an exported canonical loader (`LoadCanonical`) shared with C8; resolve by `Machine.Name`, reject duplicate canonical machine names and orphan `.statemap.json` `specs[]` entries. Set `"roots": ["tools"]` and `"exclude": ["yolo-packs/"]` in this repository's `.statemap.json` so distribution mirrors under `yolo-packs/` are excluded from canonical loading while `pack-sync-check` verifies them independently. `tools/statemap/discovery/schema.go` describes CLI schema; it does not discover repository specs.
  - **Local & composed checker (`tools/statemap/check/check.go`, `automatic.go`, new `composition.go`):** Add `Strict bool` to `check.Options` (effective strictness `m.Strict || opts.Strict` in repository mode, separate from legacy `--liveness`). Retain unchanged `SM001`–`SM013` for legacy non-strict, non-spawning machines; for strict or spawning admission events in `checkAutomaticRecovery` (`automatic.go`), relax both `SM011`'s forced `admission failed` self-loop (`tr.From != tr.To`) and its `failed > 1` branch-count check (requiring `committed == 1 && failed >= 1`, still rejecting `committed > 1`, `failed == 0`, non-automatic admissions, and unmarked `others > 0` transitions on `(from, event)`), and update `SM012`/`admissionPaired` to recognize `committed == 1 && failed >= 1` automatic strict/spawning admissions while delegating full winning-path verification of committed ingress, all failed branches, and strict goals (`(terminal && !held)`, obligation-free `idle`, or `owner-decision`) to `composition.go`. In `check/composition.go`, implement `SM014` (canonical duplicate/orphan declarations, strict/storage conflict, required `actor` stanza on strict routers, per-machine slot uniqueness, 1-to-1 `slot`↔`awaits=<slot>` binding, compatible `(machine, entry)` across shared `spawns` edges, committed-`spawns`-only ingress to `awaits` states, unresolved machine/entry/slot/outcome refs, and single-file unresolved composition guidance pointing to `statemap verify` / `statemap-repo-check`), `SM015` (acyclic `parent -> child` spawn graph), `SM016` (reverse-topological AND/OR proof that all `admission committed` + `admission failed` branches and all required outcomes `ReachableTerminals(child, entry) ∪ slot.Outcomes ∪ ({"timed-out"} if deadline != "")` have winning automatic paths to `(terminal && !held)`, obligation-free `idle`, or `owner-decision`, excluding manual/shutdown/observation edges), and `SM017` (active-subgraph cycle proof requiring `bounded ... scope=episode` with an escaping winning escalation on any cycle containing `spawns`, `awaits`, `wait` timeout, or `timed-out`, rejecting deadline-reset loops and unbounded `admission failed` self-loops).
- **Tests first:** Extend `verify/verify_test.go:TestRunWithManifestAndExclude` with two canonical `tools/` specs declaring the same `Machine.Name`, an orphan `.statemap.json` `specs[]` entry, and an excluded mirror duplicate as a separate passing control. In `check/composition_test.go` (new), start with strict parent `admit → await → verify` (`slot`, `spawns`, `awaits=`, `awaits ... outcome=`, `bounded ... scope=episode`), a child with terminal states `landed` and `closed`, and passing failure/exhaustion exits. Mutate in turn: remove `closed`, replace failed admission with a `witness`-only self-loop, make the only fallback `actor operator` (`manual`), add a conflicting `(machine, entry)` or second `awaits=` state for the same slot, add a cyclic spawn dependency, and add a deadline-reset cycle (`timed-out` or `wait` timeout routing back to `admit` without an escaping `scope=episode` bound). Each mutation must fail with the expected `SM014`–`SM017` rule; the original and a tracked excluded mirror copy must pass. Repeat via `cmd/statemap-repo-check` and test single-file unresolved composition guidance in `cmd/statemap`.
- **Gates:** `go test -C tools/statemap -count=1 ./...`; `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`. Update [statemap reference](../reference/statemap.md), `tools/statemap/README.md`, and CLI help. Regenerate mirrors with `just pack-sync statemap` then run `go run -C tools/tillr ./cmd/pack-sync-check`. Fence runtime files, legacy Go/SQL/JSON/Markdown output and non-enrolled maps.
- **Commit:** `feat(statemap): prove composed recovery over canonical sources`

### Task c2: Verify production progress and handoff bindings

- **ID:** `item-closed-loop-c2`
- **After:** c1
- **Criteria:**
  - **c1:** Removing any required production consumer fails enrollment even when test-only callers remain.

**After C1. Settled:** Removing a production progress consumer, question publisher, queue reader or immediate notifier breaks enrollment, even if tests still call it.

- **Change:** Extend `tools/statemap/verify/verify.go` live-consumer config and `verify/live_consumers.go:liveConsumerFindings, loadConsumers, recordRoutedSites`; reuse production command reachability and existing `durable` caller/handoff pairs in `.statemap.json`. Bind each strict edge to ingress, writer and independent observation; bind owner exit to publisher, durable handoff, ranked queue reader and immediate delivery consumer. A Go call graph proves presence, not successful effects; C3 owns the effects replay. Keep expensive reachability in `tools/gate/checks/statemap-live-consumers.json`. C7 owns enrolling the three runtime routers.
- **Tests first:** Extend `verify/verify_test.go:TestRunLiveConsumers` with production command fixtures and test-only duplicate references. Remove each binding in turn without changing the fixtures that still call the generated router; expect the missing role and edge named in diagnostics. A publisher with no durable handoff and a queue reader with no notifier must fail independently.
- **Gates:** `go test -C tools/statemap -count=1 ./verify ./cmd/...`; `go run -C tools/statemap ./cmd/statemap-repo-check --live-consumers`; `just pack-sync statemap`; `go run -C tools/tillr ./cmd/pack-sync-check`. Document binding syntax in the [statemap reference](../reference/statemap.md). No new runtime writer or strict enrollment here.
- **Commit:** `feat(statemap): check production bindings for composed recovery`

### Task c3: Settle one durable fault and prove owner delivery

- **ID:** `item-closed-loop-c3`
- **After:** c2
- **Criteria:**
  - **c1:** One durable settlement episode recovers after restart, consumes results once, and proves blocking publication and delivery with nonblocking and failure controls.

**After C2. Settled:** Commit the child identity with the parent handoff. A restart reconciles the same slot. A blocking owner wait counts only with publication, queue visibility and delivery; a nonblocking question stays batched.

- **Storage and writer:** In `tools/tillr-drain/schema/ddl/ddl.go` and `schema/schema.go:init` add registered storage for episode, slot, root, child lifetime/admission sequence, absolute deadline, action consumption and outcome. Use `tools/tillr/store/registry.go:RegisterDDL`; upgrade old stores additively. Reuse `drain/item_fault.go:appendItemFaultAt, admitItemFaultTx, fileInvestigationTx, writeItemFaultRowsTx` and `store.WriteTx`. Implement one settlement/candidate fault vertical path before generalizing. Validate attachment and prevent self-links, child dependence on parent, and recursive repairs of the same root. Commit child + active wait atomically; a refused or rolled-back admission never creates an await. Preserve valid legacy evidence; record missing links as failed admission and unknowns as contract faults, not retries.
- **Observation and effects:** In a new `drain/recovery_episode.go` classify only committed facts, in identity → receipt → fault → block → refusal → deadline order. Check receipt sequence within the adopted lifetime, including a receipt before the 24-hour deadline found on a late scan; reopening or late landing cannot reverse settlement. Reuse `drain/pass.go:reconcileBeforeAdmission` and `item_fault.go:retryItemFaultAdmissionsAfterRecovery` for startup/pass ingress; compare active episode and unconsumed slot in the write. Release claims/leases before waiting. Keep receipt facts with their existing writer. Publish through `drain/owner_question.go:prepareOwnerQuestion, settleWorkflowOwnerQuestion`; persist notification obligation by episode, then deliver via `tools/tillr-watch/wait.go` foreground delivery (transport wake in `wake.go` is not delivery). Retry reconciliation once; record failed publication/delivery and mechanic alert without dropping protection or an already published question. Bind answer consumption to the same active episode. `tools/tillr-view/waiting.go:assembleWaitingRows` and `recorded_waits.go:readRecordedWaits`, and drain `why`, project recorded outcomes only.
- **Tests first:** Add `TestPilotRecovery` cases to `drain/item_fault_pass_admission_test.go` using existing store fixtures: rollback, missing/replaced child, closed without independent proof, blocked, queued but faulted, durable policy refusal versus lane contention, deadline, matching predeadline receipt discovered after restart, and stale/pre-adoption/post-reopen receipts. Force duplicate scans and compare consumed counts. Extend `drain/design_owner_hold_test.go`, `tools/tillr-view/owner_waiting_test.go` and `tools/tillr-watch/wait_escalated_wake_test.go` with `TestPilotOwner` cases: a refused publisher, failed delivery, restart between commit and delivery, and a successful blocking delivery plus same-episode answer. Verify the nonblocking control emits no immediate delivery and remains ranked/batched.
- **Gates:** `go test -C tools/tillr-drain ./drain ./schema`; `go test -C tools/tillr-view . -run 'TestPilotOwner|Test.*Owner'`; `go test -C tools/tillr-watch . -run 'TestPilotOwner|Test.*Wait'`. Update [alert and owner delivery reference](../reference/tillr-watch-alert-workflow.md). No unrelated router enrollment or new owner reasons.
- **Commit:** `feat(drain): reconcile a durable recovery episode and owner handoff`

### Task c8: Render the canonical graph in an offline atlas

- **ID:** `item-closed-loop-c8`
- **After:** c1
- **Criteria:**
  - **c1:** The offline atlas renders the canonical graph and rejects bad overlays without replacement; every diagram supports the specified interactions.

**After C1. Settled:** One deterministic self-contained HTML file with per-machine diagrams and a composition diagram; no server needed. Every diagram supports fullscreen, wheel zoom and drag pan.

- **Change:** In `tools/statemap/cmd/statemap/main.go:runExport`, add `--html` and a repository root argument (`--root`, new on export); reuse C1 canonical loader and `writeFileAtomically` plus `export/export.go:CheckDrift`. New `tools/statemap/export/html.go` owns deterministic rendering, diagram interactions and strict optional `--overlay` parsing. Share the versioned graph digest and overlay validator with C9; sort canonical identities; omit time of export; escape text as data rather than injecting markup or script. Reject unknown/duplicate fields or identities, unknown states, non-increasing sequences, digest mismatch and input over 8 MiB before replacing output. Absent counts are unavailable. Leave Markdown/JSON and code generators behavior unchanged.
- **Tests first:** Extend `tools/statemap/cmd/statemap/main_test.go` and add `export/html_test.go`. Render the same source twice; compare bytes; reject a changed output in `--check` without rewriting it; inject `</script>` in display text and a mismatched digest, duplicate field, non-increasing sequence and 8 MiB + 1 byte overlays. Assert invalid input preserves a sentinel output file. Exercise local and repository modes and ensure a mirrored duplicate does not leak into the graph while a canonical duplicate fails both verifier and HTML input.
- **Gates:** `go test -C tools/statemap ./...`; `statemap export --html --root . --out "$ATLAS"`; `statemap export --html --root . --check --out "$ATLAS"` with Slice C8 binary and a disposable output path. Open the generated file with networking disabled; for every machine and the composition graph, open fullscreen, wheel zoom, drag, follow a state path, search/filter and select a sparse trace. Record the browser and pass/fail per diagram. Run pack sync and update [statemap reference](../reference/statemap.md) and `tools/statemap/README.md`. No Tillr runtime/database import.
- **Commit:** `feat(statemap): export an interactive offline atlas`

### Task c9: Export a bounded Tillr snapshot without writing the store

- **ID:** `item-closed-loop-c9`
- **After:** c8, c3
- **Criteria:**
  - **c1:** One read-only snapshot exports full counts and bounded mapped traces, excluding sensitive data and binding to the canonical digest.

**After C8 and C3. Settled:** Capture counts and mapped observations in one read transaction with the default item definition, no inferred history or sensitive payloads.

- **Change:** New `tools/tillr-view/statemap_snapshot.go` and `statemap_snapshot_test.go`, registered in `tools/tillr-view/main.go:run` and `discovery.go:tillrViewSchema` as `statemap-snapshot` (new). Use `tools/tillr/store/open.go:OpenRead`, `store/read.go:ReadTx`, and `tools/tillr/definition/store.go:ForReader` for the established definition reader; use the repository default item definition for mapping (do not infer mappings for custom charters). Reuse C8 digest and wire contract without starting the drain or the web server. Count the full snapshot, then select at most 20 most recently updated items with stable ties and 50 newest mapped observations per trace; output each trace in ascending sequence. Allowlist event-to-state mappings with recorded provenance. No commands, raw payloads, prompts or environment data. Reject graph mismatch and oversize output; write only to stdout or caller-owned output.
- **Tests first:** `TestPilotAtlasSnapshot` opens a seeded disposable store read-only, includes 21 items and 51 observations plus forbidden text, and asserts 21 counted, 20 traced, 50 observations and no secrets. Hold a concurrent writer across the capture to verify counts and traces are from one committed snapshot. Verify empty-store output, unchanged store tables/event head and successful C8 import with matching digest. Change a machine in the graph and reject the stale overlay.
- **Gates:** `go test -C tools/tillr-view . -run 'TestPilotAtlasSnapshot'`; `go test -C tools/statemap ./export`; after building both tools, `tillr-view statemap-snapshot --root . --store "$PILOT_STORE" > "$OVERLAY"` and `statemap export --html --root . --overlay "$OVERLAY" --out "$ATLAS"`. Ship help and snapshot examples in the [statemap reference](../reference/statemap.md); C8 owns exporter interaction and wire rules. No new event history writer.
- **Commit:** `feat(view): export read-only statemap observations`

### Task c4: Recover holds and commands with typed evidence

- **ID:** `item-closed-loop-c4`
- **After:** c3
- **Criteria:**
  - **c1:** Case 2 settles the exact offered check failure, including a partial mirror repair; command faults use one read-only preflight.

**After C3; land before C5. Settled:** “A formatting refusal cannot become `boundary-scope-escape` through `RefusalFence`.” A passing weaker command cannot satisfy the gate that failed.

- **Change:** `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` retains existing automatic exits; extend only missing typed paths. In `drain/workflow.go:settleNodeFormat`, `drain/landing_call.go` offer/refusal mapping, `drain/refusal.go:refuse`, and `drain/settle_judge.go:judgeSettledCandidate`, preserve exact check ID, base/candidate evidence and coupled paths. Use `drain/split.go` for legal decomposition and the existing settlement path for idempotent reoffer/restage; only concrete outside-fence paths support scope escape. Evaluate classification before effects; use C3 to count once, commit reason-specific recovery and end unproved repairs. Command preflight checks identity, cwd, policy and requirements once without replay or secrets; admit one diagnosed environment repair and require a passing probe. Guard unchanged input against redispatch.
- **Tests first:** Extend `drain/landing_call_test.go:TestLandingCallOfferAndFooterSettlement` with `TestPilotOfferedFormatRepair`: dirty base, `format=fail` and `pack-sync=fail`, source and mirror in the fence, repair edits source only, exact gate remains red. Assert typed check failure, bounded continuation immediately and after restart; a matching pass clears only its check. Positive escape control writes outside the fence. Extend `drain/command_loop_test.go:TestCommandWorkflowOutcomesAndPreservation` with `TestPilotCommandPreflight`: denied environment, no command replay, one child at most and no resume on failed probe.
- **Gates:** `go test -C tools/tillr-drain ./drain -run 'TestPilotOffered|TestPilotCommand|TestLandingCall|TestCommandWorkflow'`; `go test -C tools/tillr-drain ./internal/holdlifecycle`; repository statemap liveness. Regenerate the changed machine outputs and update [drain transitions](../reference/drain-transitions.md) and drain README. C5 owns run authorization, C6 heavy, C7 enrollment.
- **Commit:** `feat(drain): settle command and hold failures with exact evidence`

### Task c5: Bind run recovery to authorization and backend health

- **ID:** `item-closed-loop-c5`
- **After:** c4
- **Criteria:**
  - **c1:** Both cutoff branches preserve the authorization refusal; four provider timeouts affect backend health without consuming an item try.

**After C3; land after C4. Settled:** Missing authorization remains refused with or without a qualifying child. Provider timeout/quota affects backend eligibility without charging an item try.

- **Change:** Extend `tools/tillr-drain/internal/runrecovery/run-recovery.sm`, `drain/retries.go:AuthorizeRetry, recordBuildRetry`, and C3 admission through `drain/item_fault.go:admitItemFaultTx`. Reuse `GenerationDDL`, `RetryDDL`, `BackendOutcomesDDL` in `schema/ddl/ddl.go`. Preserve interrupted outputs and reconcile once. In the retry transaction match current run, episode, evidence and authorization before advancing generation. For a diagnosed repair use `tools/tillr/cutoffadmission/admission.go:Decide, ValidRepairKind` with stored generated credentials plus attachment; otherwise persist policy refusal and typed exhaustion, with mechanic alert. No generic breaker fixer. Route provider failures through `drain/planner_bridge.go:RecordBackendOutcomes`, `internal/policy/backend_outcomes.go` and existing probe/availability checks. Neither planning nor retry policy can invent health evidence.
- **Tests first:** Add `TestPilotRunRecovery` in `drain/item_fault_pass_admission_test.go` using the Milestone 2 style fixture (`internal/heavycadence/milestone_ids_test.go`). Compare missing current authorization with an older mechanic diagnosis under (1) qualifying generated `defect` and (2) absent recognized repair kind. Assert only the former may claim, neither advances generation; refuse the latter immediately and repeat after restart. Extend `drain/backend_recorded_test.go:TestBackendOutcomesCaptureEveryEndedRunOnce` with `TestPilotProviderTimeouts`: four provider timeout events change health and refuse dependent dispatch to that backend while budget/generation and generic fixer counts stay unchanged. Include a healthy backend or passing probe control.
- **Gates:** `go test -C tools/tillr-drain ./drain -run 'TestPilotRunRecovery|TestPilotProvider|TestBackendOutcomes'`; `go test -C tools/tillr-drain ./internal/runrecovery ./internal/policy`; `go test -C tools/tillr ./cutoffadmission`; statemap repository liveness and live-consumer commands from the baseline. Update [run recovery transitions](../reference/run-recovery-transitions.md) and generate drift/mirrors; S1 owns brief/usage changes.
- **Commit:** `feat(drain): bind retry recovery to evidence and backend health`

### Task c6: Settle each heavy check and re-prove the applicable tip

- **ID:** `item-closed-loop-c6`
- **After:** c5
- **Criteria:**
  - **c1:** Per-check heavy obligations release both locks, reject stale or incomplete receipts, and require canonical same-tip reproof.

**After C3; land after C5. Settled:** One obligation per check, neither proof lock held while waiting, no green until canonical reproof after all required receipts.

- **Change:** Reuse `tools/tillr/heavy/heavy-proof.sm`, `handlers.go:DefaultHandlers.IsProofRunSuperseded`, and `tools/tillr-drain/drain/heavy_loop.go:repairHeavyRun, fixHeavyChecks, recordFixerItemsWithLock, recordTypedWatermarkProofAndDerive`. `drain/heavy_link.go:linkMatchingOpenFixers` and `internal/heavyproof/heavy_link.go:ItemExplicitlyLinksCheck` supply explicit linkage, not proof. Register episode storage through C3; keep existing trunk proof writer and schema parity in `schema/trunk-proof-store.sm` and `schema/ddl/ddl.go:TrunkProofsDDL`. Derive per-tip/check obligations; release loop and proof locks before durable await, treat stale tip as superseded, and require canonical same-tip proof for green.
- **Tests first:** Extend `drain/heavy_link_test.go:TestHeavyProofLinksMatchingCheckAndFilesFixerForUnmatchedCheck` and `repair_landing_watermarks_test.go:TestRedHeavySelectorUnprovedReceiptsRemainUnresolved` with `TestPilotHeavyProof`: two checks; one matching pass, one closed/faulted or unproved child; no false green, both locks acquirable during wait, repeat after restart. Land a new tip mid-wait and assert old evidence cannot green it; eligible same-tip all-pass triggers one canonical reproof. Where one existing fixer covers two checks, keep two obligations even if the item is shared.
- **Gates:** `go test -C tools/tillr-drain ./drain ./schema -run 'TestPilotHeavy|TestHeavyProof|Test.*Watermark|Test.*Parity'`; `go test -C tools/tillr ./heavy`; repository statemap liveness. Update [heavy proof transitions](../reference/heavy-proof-transitions.md); leave C7 to enroll the router.
- **Commit:** `feat(drain): settle heavy repairs per check before canonical reproof`

### Task c7: Enforce strict enrollment in the fast and heavy gates

- **ID:** `item-closed-loop-c7`
- **After:** c6
- **Criteria:**
  - **c1:** Enroll the three routers; reject lost exits, missing production consumers and newly discovered unenrolled routers.

**After C4–C6. Settled:** Enroll hold lifecycle, run recovery and heavy proof once green; migrate other routers individually and reject new unenrolled routers. Storage graph parity remains a separate check.

- **Change:** Populate `.statemap.json` for the three `.sm` files named in C4–C6 using C2 bindings. In `tools/statemap/verify/verify.go` and `cmd/statemap-repo-check/main.go`, distinguish a discovered router from a storage machine; record the existing legacy router inventory as a ratchet (only deletions as routers enroll). Put structure, liveness and generated drift in `tools/gate/checks/statemap.json`, live bindings in `statemap-live-consumers.json`. Do not count a manual clear or stored write as an automatically scheduled successor. Coordinate with the [automatic recovery plan](statemap-liveness-plan.md): don't file its already built exits again.
- **Tests first:** Extend `tools/statemap/verify/verify_test.go` with `TestPilotStrictEnrollment`: strip an automatic exit from each enrolled router in turn and require the fast check red; remove a live consumer and require the heavy check red; add an unlisted router and reject it, add a valid storage map and keep parity testing without falsely treating it as a router.
- **Gates:** `go test -C tools/statemap ./...`; both repository verifier commands from the baseline; `go test -C tools/tillr-drain ./schema`; `go run -C tools/tillr ./cmd/pack-sync-check`. Update [statemap reference](../reference/statemap.md). Do not redesign runtime routes in the enrollment commit; an unproved edge blocks enrollment.
- **Commit:** `build(statemap): enforce strict recovery enrollment`

### Task s1: Carry the effective brief, validated handoff and actual usage

- **ID:** `item-closed-loop-s1`
- **After:** c6
- **Criteria:**
  - **c1:** The effective brief and designer answer survive validation and restart, with one wake and actual or explicitly unknown usage.

**After C3; land after C5 and C6. Settled:** Lead with amendments and applicable rulings; preserve superseded request text as provenance. Validate inside the tool. A parse or runner failure must not lose the answer or spend a try.

- **Change:** In `tools/tillr-drain/internal/stager/stage.go:RenderBriefWithEnding, LeftUndoneBriefRule` and `drain/retry_brief.go:itemGuidanceBrief`, put effective spec, evidence and next step first. Reuse `internal/amendment/left_undone.go:ParseLeftUndoneBlock, ParseLeftUndoneDesignAnswerWithSplit` for legal quote-only unfinished items and filer IDs. Align `drain/workflow.go:settleNodeFormat` and `tools/tillr-run/native/ending.go:executeEndingTool` with the effective criterion IDs and schema; preserve raw answer and candidate on validation failure. Only committed, validated answers wake consumers, once per episode. C5 owns authorization; do not derive it from stale triage or a rendered brief. `tools/tillr-run/run/exec.go:readSpend, writeTerminal` write attributable usage once per run; `run/schema.go:UsageKind` currently documents missing usage, so evolve readers and writer together. `tools/tillr-view/pass_spend.go:readPassSpend`, item view and drain why distinguish unknown spend from zero; display title, rank, age, attempts and next action.
- **Tests first:** Add `TestPilotEffectiveHandoff` using `drain/answered_obstacle_test.go:TestDesignAnswerReachesNewAndResumedBuilderBrief` and `tools/tillr-run/native/ending_test.go`. Replay Case 1 amendments and ruling `R-DFD1`, quote-only `LEFT-UNDONE` on a request without filer criteria and illegal `c1`; invalid schema is correctable before exit. Crash after valid answer before consume; restart twice, assert preserved answer/candidate and one wake. Include stale retry authorization and Pi resume fault controls without try loss. Add `TestPilotActualUsage` in runner tests with known usage, repeated finish, failed/abandoned with available data and unknown usage; assert no double count or fabricated zero.
- **Gates:** `go test -C tools/tillr-drain ./drain ./internal/stager ./internal/amendment`; `go test -C tools/tillr-run ./run ./native . -run 'TestPilot|Test.*Ending|Test.*Resume|Test.*Spend'`; `go test -C tools/tillr-view . -run 'Test.*Spend|Test.*Usage|Test.*Request'`. Update runner/native ending help, [native adapter README](../../tools/tillr-run/backends/native/README.md), and drain README. No seat authority change.
- **Commit:** `feat(run): retain effective briefs, validated answers, and usage`

### Task s2: Admit bounded seat contracts and pass spike results by reference

- **ID:** `item-closed-loop-s2`
- **After:** s1
- **Criteria:**
  - **c1:** Versioned contracts bound authority and both spike modes wake the correct designer and pass reusable context by reference.

**After S1 and C3. Settled:** `build`, `tricky`, `spike`, `design` and `review` have versioned work and proof bounds independent of backend/model selection. Only a matching spike result wakes the designer; failure wakes it with that outcome.

- **Change:** Extend `tools/tillr-drain/internal/policy/seat_catalog.go:SeatCatalog, LoadSeatCatalog` and task admission through `drain/pass.go` and `internal/planner/plan.go`. Read contract inputs, writes/tools, output and proof as data; pure fit check precedes claim, admission validates again. `config/tillr/workflows/planned-build@v1.json` and `design-from-scouts@v1.json` are the existing build/design authoring seams. New spike children use C3 slots and `internal/contextdag/store.go:Store.Put, Store.Get` for content identity, with `seat_bundle.go`/`seat_inject.go` for by-reference briefing. Persist question, contract version, source provenance and compressed result; bind by episode and question. Read-only research and fenced write/run measurement cannot land their changes as the parent's implementation; review stays read-only.
- **Tests first:** Add `TestPilotSeatContract` to `internal/policy/seat_catalog_test.go` for over-broad build, bounded tricky and review with write access denied. Add `TestPilotSpikeContext` to `drain/workflow_evaluator_test.go`: run both spike modes, verify provenance and one result reused across two slices, refuse a stale result, wake once for refusal, timeout, missing or failure, and prove a measurement child cannot land its prototype as parent work. Verify no backend change upgrades authority.
- **Gates:** `go test -C tools/tillr-drain ./internal/policy ./internal/contextdag ./drain`; `go run -C tools/tillr ./cmd/pack-sync-check` after workflow/runner module sync. Ship contract version and examples in drain README and the workflow files. Do not tune production model or tool policy from benchmark outcomes here.
- **Commit:** `feat(drain): admit versioned seat contracts and reusable spike context`

### Task s3: Enforce the rung budget and rank pressure

- **ID:** `item-closed-loop-s3`
- **After:** s2
- **Criteria:**
  - **c1:** The rung budget survives restart; only Bucket C restricts rank, the cap counts admitted pilot items only, and consultation policy is configurable.

**After S2 and C4–C6. Settled:** Two attributable `build` tries, one `tricky`, then a forced `design` move. Bucket A changes backend/tool recovery, Bucket B publishes without a line stop, and only Bucket C restricts lower-ranked admissions. Decision #18 counts only admitted pilot items (three distinct unresolved broken items initially). Decision #20 makes bounded-default versus consultation appetite configurable per owner/project.

- **Change:** Add an episode-scoped ledger through `tools/tillr-drain/schema/ddl/ddl.go`, `schema/schema.go`, and the C3 writer in `drain/item_fault.go`; atomically consume before effects, independent of generation. `internal/planner/plan.go:computeAttemptInputs` and `drain/planner_bridge.go:Plan` consume recorded facts. `internal/policy/seat_escalation.go:EscalationNext` currently changes backend within a seat; don't reuse its counters for rung budget. Use the same eligibility in planning and transactional claim (`drain/pass.go`). A forced designer returns an admissible split, named spike, or actionable owner question. Spike completion finishes the same forced move. New budget requires materially changed scope/context/proof; reject an unchanged brief even after restart.
- **Policy and visibility:** In `internal/policy/policy.go` validate and version the owner-consultation setting with repository/owner policy and record its effective value with the decision. It may control only where the existing authority permits a bounded default; it never suppresses mandatory cord protection or grants owner authority. C3 publishes and delivers. Apply every active cord, preserve higher-ranked and in-flight work and qualifying affected repairs, and derive release only from proved fix, admissible split or explicit closure. Update `tools/tillr-view/waiting.go` and `item_fault_view.go` and drain why with threshold, rank, affected IDs, cause and parked backlog count. Fault transition updates recorded broken/admitted facts together; an item with a live admitted fault still counts even if its latest state is not selectable for a run. Closure of the failed operation alone is not release.
- **Tests first:** `TestPilotRungsAndCord` in `drain/item_fault_store_test.go` and related `tools/tillr-view/waiting_dispatch_stop_test.go`: two builds then tricky then design, direct tricky, no budget reset, repeat forced move refused, Bucket A/B do not stop unrelated work. With two broken admitted items plus three parked and one duplicate fault, no cap; a third distinct admitted item triggers it. Two simultaneous cords, affected repair and in-flight controls; acknowledgment doesn't release; matching proof releases only its cord. `TestPilotConsultationPolicy` in `internal/policy/seat_escalation_test.go` varies owner/project appetite on the same optional case and verifies identical mandatory triggers and explicit effective policy evidence.
- **Gates:** `go test -C tools/tillr-drain ./drain ./internal/planner ./internal/policy -run 'TestPilot|Test.*Escalat|Test.*Cutoff'`; `go test -C tools/tillr-view . -run 'TestPilot|Test.*DispatchStop'`. Update policy help and drain README. Editor/benchmark changes do not alter the production default without authorization.
- **Commit:** `feat(drain): enforce bounded seat escalation and conditional line stops`

### Task e1: Compare seats and calibrate escalation with the owner

- **ID:** `item-closed-loop-e1`
- **After:** s3
- **Criteria:**
  - **c1:** Frozen paired runs include every outcome, prior cold predictions, independent quality and human labels on candidate questions and cord pulls.

**After versioned S2 contracts; treatment runs after S3. Settled:** Pair arms on frozen inputs, classify fit before seeing results, record all outcomes, and keep surveys separate. Decision #20 explicitly requires human-in-the-loop escalation calibration as a first-class evaluation criterion.

- **Change:** Extend `tools/tillr/bench/freeze.go:Freeze`, `replay.go:StageReplayRoot`, and `cmd/tillr-bench/main.go` (`shortlist`, `freeze`, `dry-run` currently). New `bench/closed_loop.go` and source-named tests own a versioned paired manifest and result collection; the existing `DryRun` measures gate checks, not agent convergence. Add `closed-loop` (new command) for preflight and execution. Freeze case IDs, base, candidate/brief, contract/policy/model identities, resource limits, allowed differences, repetition/sample rules and rubric before any run. Compare spikes on/off, designer tool limits on/off and rung ladder vs existing retry separately, using fresh stores, worktrees and sessions per arm. Designer tool limits vary only inside the benchmark.
- **Evidence:** Capture cold fit predictions from only the versioned contract and task/context; blind independent review to arms where possible. Record every arm/case/repetition, elapsed time, attempts, changed-plan/ask time, convergence, first-pass rate, tokens/priced spend or unknown, proof result, invalid output and timeout. Record surveys only after outcomes. Queue candidate owner questions **and** cord pulls for the human owner, including candidates where policy took a default. Present case, rank, timing, choices and bounded-default evidence without sending a live notification or exposing secrets. Persist one human judgment per candidate (`should-have-asked`, `bounded-default`, `ask-earlier`), plus missing review and rationale; review missed asks against the same case timeline, not just delivered prompts. Publish false-positive, missed, late and incomplete judgments by effective policy/project alongside measured results. Policy tuning remains a later owner decision.
- **Tests first:** `TestPilotPairedBenchmark` uses `tools/tillr/bench/benchfixture/benchfixture.go` and a scripted runner: same base for both arms, one timeout, one invalid output and one unknown usage still yield all rows; verify distinct stores and worktrees and reject cross-arm inputs. `TestPilotEscalationCalibration` collects a question and a cord, accepts only the three human labels, preserves unreviewed records, and refuses to treat agent survey text as a human judgment.
- **Gates:** `go test -C tools/tillr ./bench ./cmd/tillr-bench`; after building the new face, `go run -C tools/tillr ./cmd/tillr-bench closed-loop --manifest "$MANIFEST" --check` (new flag); publish command, date, manifest identity and complete per-case results and owner review with the evidence packet. No production policy change or live owner delivery from the benchmark.
- **Commit:** `feat(bench): compare seat contracts and calibrate owner consultation`

### Task e2: Replay the three Case 1 checkpoints and publish the pilot evidence

- **ID:** `item-closed-loop-e2`
- **After:** e1
- **Criteria:**
  - **c1:** Replay all three Case 1 checkpoints with isolated inputs and publish complete per-case evidence and deterministic refusal witnesses.

**After E1, S1–S3 and C5. Settled:** Replay the `tricky`, forced split and spike decisions against reset inputs; deterministic refusal witnesses are separate from live-model comparisons.

- **Change:** Extend `tools/tillr/bench/replay.go:StageReplayRoot` and the E1 manifest/command; add `bench/closed_loop_checkpoints_test.go`. Each frozen input pins the Case 1 base, candidate, amended effective spec (`R-DFD1`), allowed context, item/generation and applicable attempt ledger. Keep the three checkpoints distinct; replay actual child work. Reuse C5 typed refusal and S1 handoff fixtures for missing authorization, invalid schema and resume fault without a model. Do not fill a lost checkpoint with a historical outcome; report missing input and stop that case.
- **Tests first:** `TestPilotCheckpointReplay` perturbs the frozen candidate, amendment digest and stale authorization separately; refuse each mismatch before dispatch. Repeat in a new store per arm and compare scope/proof, time, attempt and spend evidence per case. Verify extracted outputs include failure, timeout and unknown usage rows. Include C4's Case 2 actual offered-landing witness in the packet, without running it as a Case 1 benchmark arm.
- **Gates:** `go test -C tools/tillr ./bench ./cmd/tillr-bench -run 'TestPilotCheckpoint|TestPilotPaired|Test.*Freeze|Test.*DryRun'`; `go run -C tools/tillr ./cmd/tillr-bench closed-loop --manifest "$CHECKPOINT_MANIFEST" --check` then run without `--check` on disposable stores. Inspect every result row and underlying verdict before citing aggregate numbers. Verify milestone cutoff, admitted claims (including eligible children) and parked ordinary/express/generated witnesses again before release. Publish per-case results, surveys and owner calibration, then stop at the pilot boundary; no existing backlog admission.
- **Commit:** `test(bench): replay Case 1 at the three escalation checkpoints`
