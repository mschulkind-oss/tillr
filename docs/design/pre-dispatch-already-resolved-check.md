---
title: "Pre-dispatch already-resolved screening and closes-via / resolves-via verification before first worker launch"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - preflight
  - resolved-elsewhere
  - design
summary: "Extends preflightTrunkBeforeDispatch with a zero-LLM mechanical pre-dispatch screen combining optional explicit resolves-via / closes-via pointer leads and bounded first-parent trunk commit matching (explicit IDs and normalized title overlap), triggering the existing independent read-only verify closing check (trunkclaim) only on candidate hits (with head-bound repeat suppression) and settling verified items to resolved-elsewhere against the verified trunk tip before staging a worktree or launching a build worker."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/authority-not-approval.md
  - operator-decisions-inside-tillr.md
  - external-origin-commit-lifecycles.md
vantage:
  status-chip: true
---

# Pre-dispatch already-resolved screening and `closes-via` / `resolves-via` verification before first worker launch

**Status:** 2026-12-23. Nothing built. Ground truth verified on `14974739afdcc1791f84a61d6e3c4a5d3208d251`.

**Design settlement:** This design is settled at `status: accepted`, `stage: DECIDED` with zero open questions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). Its [companion build plan](./pre-dispatch-already-resolved-check-plan.md) carries `planning-actions: none` at the same stage and is routed from [Milestone 2 of the roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish), so clearing `.tillr/state.db` and running `tillr-item sync` recovers implementation task `pdr1` with its `items.roadmap_milestone` intact. It promotes, completes, and supersedes the unbuilt, unrouted [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17) extension from the `stage: BUILT` [operator-decisions design](./operator-decisions-inside-tillr.md).

> **In short.** Today, `preflightTrunkBeforeDispatch` inspects only whole-document frontmatter `stage:` values, so an individual companion-plan task or ad-hoc request whose fix already landed on trunk launches expensive worker runs before discovering nothing remains to build. Adding a zero-LLM mechanical pre-dispatch candidate screen — combining optional explicit `resolves-via` / `closes-via` pointer verification with bounded first-parent trunk commit matching — and running the existing independent read-only `verify` closing check (`trunkclaim`) only when a candidate matches settles already-satisfied items to `resolved-elsewhere` (recording the verified trunk tip while keeping matched commits as screening leads) before any worktree is staged or worker run starts, without adding ceremony to ordinary unresolved items or weakening Rule T5.

**Why it matters.** On 2026-12-23, commit `693b73db64398738b6d3849aa745c075aed7d0cc` (`feat(tillr-drain): add planner pass subphase profiling and attribution boundaries (ct0)`) landed on `main` 12 seconds before `item-constant-time-critical-paths-ct0` was filed from [`constant-time-critical-paths-plan.md`](./constant-time-critical-paths-plan.md) (`alrt-f275611957f4abcb112f3cd9004e376e`, seq `539277`). Because the multi-task plan (`ct0`–`ct5`) stayed `stage: DECIDED`, whole-doc preflight missed it and the item burned 5 worker attempts (~8.5M tokens) before closing.

**The shape.** Pure mechanical lead extraction and commit-subject screening in [`tools/tillr-drain/internal/docintake/`](../../tools/tillr-drain/internal/docintake/); shared read-only `verify` closing-check wiring (`trunkclaim` + `splitclosing`) inside `preflightTrunkBeforeDispatch` ([`already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go) and [`definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go)); and one new head-bound idempotency/audit event kind (`drain.preflight-stale-checked`) registered across drain and shared event contracts.

**Cost.** One new event kind (`drain.preflight-stale-checked`), one additive optional `Trigger` field on `trunkclaim.Claim`, and one bounded `git log --first-parent -n 5000` read on first-dispatch landing items. Zero new domain `.go` files in `tools/tillr-drain/drain/`, zero new fields or mutexes on `struct Loop`, zero LLM calls on non-matching items, zero changes to `tools/tillr-item` schema or synchronous sync intake, and zero tillr directives leaked into tracked documents.

**Start at [§2](#2-eligibility-and-two-source-mechanical-screening-d-pdr1-d-pdr2)** — the pure candidate trigger, head-bound repeat guard, and why common-case dispatch stays zero-LLM.

**Needs your ruling:** None. Decisions [`D-PDR1`](#D-PDR1) through [`D-PDR5`](#D-PDR5) are **designer's decisions** synthesized from the filed operator request under standing [operating rulings](../reference/operating-rulings.md) and [Authority, not approval](../reference/authority-not-approval.md), not owner rulings; the owner may overturn any row in [§6](#6-decision-ledger).

**Reads with:** [`pre-dispatch-already-resolved-check-plan.md`](./pre-dispatch-already-resolved-check-plan.md) (the single-slice companion build plan), [What the operator settles is settled inside tillr](./operator-decisions-inside-tillr.md#53-an-item-whose-fix-already-landed) (Rule T5, [`D-OD6`](./operator-decisions-inside-tillr.md#decision-ledger), and prior unbuilt extension [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17)), [External origin commit lifecycles](./external-origin-commit-lifecycles.md#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2) (forward-only origin cursor boundary), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Diagnosis on `14974739afdcc1791f84a61d6e3c4a5d3208d251`

Inspecting [`tools/tillr-drain/drain/already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go), [`tools/tillr-drain/internal/docintake/trunk_preflight.go`](../../tools/tillr-drain/internal/docintake/trunk_preflight.go), [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go), and [`tools/tillr-drain/internal/trunkclaim/trunkclaim.go`](../../tools/tillr-drain/internal/trunkclaim/trunkclaim.go) at `14974739afdcc1791f84a61d6e3c4a5d3208d251` establishes four structural gaps that caused `item-constant-time-critical-paths-ct0` to burn five worker attempts:

1. **Whole-document frontmatter preflight misses single-task resolution inside multi-task plans.**
   - `docintake.EvaluateTrunkPreflight` retires a companion-plan task (`<planPath>#task-...`) only when the entire companion plan's YAML frontmatter `stage:` is `BUILT` or post-`BUILT` terminal.
   - [`constant-time-critical-paths-plan.md`](./constant-time-critical-paths-plan.md) declares tasks `ct0` through `ct5` and remains `stage: DECIDED` after commit `693b73db64398738b6d3849aa745c075aed7d0cc` landed `ct0` (`feat(tillr-drain): add planner pass subphase profiling and attribution boundaries (ct0)`).
2. **Existing `trunkclaim` verification runs only *after* a worker burns a run.**
   - `closingCheckAlreadyOnTrunk` in [`definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go) already implements the independent read-only `verify` closing check that judges every item criterion against the trunk tip and settles `resolved-elsewhere`.
   - However, it is reachable only from `resolveDefinitionAlreadyFixed` after a build/tricky worker finishes and reports `OBSTACLE: definition` naming an ancestor commit in `EVIDENCE:`.
   - Furthermore, `closingCheckAlreadyOnTrunk` reads `item.RequestWords(r, d.ItemID)` alone, which is empty for `sync-plan` items like `ct0` whose task prose lives in `items.title`, `items.task` / `items.prose`, and `items.body_ref`.
3. **Forward-only origin reconciliation does not cover pre-filing or local-lane resolutions.**
   - [`D-EOC2`](./external-origin-commit-lifecycles.md#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2) and [`D-EOC3`](./external-origin-commit-lifecycles.md#3-deterministic-matching-and-ambiguous-overlap-d-eoc3) (unbuilt on `HEAD`: `rg -n 'origin_reconcile|OriginReconcile' tools/` returns no matches) bootstrap `origin_reconcile_cursor` at `HEAD` without historical backfill and explicitly exclude local `landings.trunk_after` commits.
   - A commit that landed 12 seconds before filing — or a sibling local lane that landed the same work while the item waited in `in-queue` — is therefore never caught by forward external-origin reconciliation alone.
4. **Prior extension [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17) is unbuilt, unrouted, and misses live cases.**
   - Verified by `rg -n 'preflight-stale-checked|DefaultStaleCommitWindow' tools/` returning zero matches: `D-OD17` was added to the `stage: BUILT` [operator-decisions design](./operator-decisions-inside-tillr.md) as a separately filed extension with no active roadmap milestone or companion-plan task, so clearing `.tillr/state.db` and running `tillr-item sync` does not recover it.
   - In addition, `D-OD17` excluded commits with `commit.CommitterUnix > itemCreatedAtUnix` (missing items filed seconds *before* a parallel lane or hand commit landed the same work while the item sat unstarted in `in-queue`), allowed unguarded short parenthetical local IDs, did not consume explicit `Resolves via:` / `Closes via:` pointer leads, and credited a screening candidate SHA directly rather than recording the verified trunk tip.

### Why standing rulings settle every policy boundary without an owner OQ

- **Correctness vs. efficiency ([Operating ruling 0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing)) and [Authority, not approval](../reference/authority-not-approval.md#placing-an-operation):** Closing an item unbuilt is a correctness decision; commit subjects and unverified pointer text are leads, not proof. Every candidate hit must pass the independent read-only `verify` closing check ([`D-OD6`](./operator-decisions-inside-tillr.md#decision-ledger) / Rule T5) before settling `resolved-elsewhere` — keeping closure **Delegated** (Placement Test 2: recorded evidence packet in SQLite, zero unpublished work lost, lossless reversal via `tillr item state`).
- **Speed and ceremony parity ([Operating rulings 0.2](../reference/operating-rulings.md#02-speed-and-ceremony-parity-with-isolated-subagents) and [3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)):** Unconditional pre-dispatch LLM verification on every queued item is forbidden. Common-case screening stays strictly zero-LLM and mechanical.
- **Language-agnostic core and markup-light docs ([Operating rulings 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) and [3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents)):** Screening uses Git commit ancestry, subject tokens, and optional plain-Markdown `commit:<sha>` / `item:<id>` references — zero language-specific parsers and zero tillr HTML directive comments.
- **No `operator_next` ([Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)):** Settling already-resolved items happens inside `tillr-drain` without waking the whale or waiting on a person.

---

## 2. Eligibility and two-source mechanical screening (`D-PDR1`, `D-PDR2`)

### 2.1 Trigger placement, eligibility, candidate priority, and head-bound repeat guard (`D-PDR1`)

<a id="D-PDR1"></a>**`D-PDR1` (designer's decision; the owner may overturn it).** Extend `(*Loop).preflightTrunkBeforeDispatch` in [`tools/tillr-drain/drain/already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go) (invoked from `stageDispatches` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) before staging a worktree or spawning a worker). The new already-resolved screen runs **strictly after** the existing terminal-state check (`finishedState`) and whole-doc `docintake.EvaluateTrunkPreflight` both return `Resolved == false`.

**Eligibility predicate (every clause must hold; otherwise skip screening with zero LLM calls and return `proceed = true`):**

1. **Ordinary landing dispatch:** `!l.nonLanding`, `l.cfg.Root != ""`, `l.cfg.Store != ""`, `!evaluatorNode(d)`, `d.RunRequest != nil`, `d.BlockConflict == nil`, `d.SplitCall == nil`, `d.RewriteCall == nil`, `!d.FilingRead`, `len(d.LeftUndone) == 0`, `!item.IsCommentItem(d.ItemID)`, `!IsTrunkFixer(d.ItemID)`, `!IsDisabledRepair(d.ItemID)`, and `!IsDefectItem(d.ItemID)`.
2. **First worker dispatch only:** `SELECT 1 FROM runs WHERE item_id = ? LIMIT 1` returns no row. Items already in flight, retried after a refusal, or reopened after prior runs are never re-screened pre-dispatch.
3. **At least one criterion:** `item_criteria` contains at least one row for `d.ItemID` (required by `trunkclaim.Parse`).
4. **Non-empty base commit:** `baseSHA` (resolved via `resolveCommit(ctx, l.cfg.Root, baseSHA)`, falling back to `l.trunkRef()` when `baseSHA == ""`) resolves to a full 40-character lowercase commit OID (`resolvedBase`).

**Two mechanical candidate sources (both zero-LLM; merged and deduplicated by canonical 40-character lowercase SHA, capped at `MaxPreflightCandidates = 3`; all matched commits are strictly screening leads):**

1. **Source A — Optional explicit `resolves-via` / `closes-via` pointer verification (priority `0`):**
   - Extract explicit resolution leads purely via `docintake.ExtractResolvesViaLeads` from two read-only inputs:
     - the referenced companion-plan task section at `resolvedBase` (when `body_ref` has the form `<path>#task-...`, reading the bullets under that task heading up to the next `###`/`##` heading), and
     - the item's saved request words (`item.RequestWords`) or `items.prose` / `items.task`.
   - Do not treat the stored `items.resolves_via` column as an unfinished-item input. `item.SetStateWithReceipt` clears that field on unfinished moves and writes it only while entering a finished state, so an eligible `in-queue` item normally has no pointer there. Reading a residue from that column would create a second, weaker pointer channel outside the documented state/lifecycle contract.
   - Mechanically verify each extracted lead outside any SQLite `WriteTx`:
     - **`commit:<hex-sha>`:** resolve `<hex-sha>^{commit}` to a full 40-character lowercase OID and check trunk ancestry via `containsCommit(ctx, l.cfg.Root, fullSHA, resolvedBase)` (rewrite-aware `git merge-base --is-ancestor`). Nonexistent objects or non-ancestors are dropped; a Git infrastructure error logs a warning and drops the lead without failing dispatch.
     - **`item:<other-id>`:** reject self-reference (`other-id == d.ItemID`); read `other-id` from `items` and `landings` under a read transaction and require `state == "landed"` plus a current unreverted final `landings` row (`result = 'landed'`) whose `trunk_after` commit resolves and passes `containsCommit(..., resolvedBase)`. Map the verified lead to that landed commit SHA. Non-landed or unknown items are dropped.
   - Any verified lead produces a screening candidate with `Basis = "resolves-via"` and priority `0`.
   - **Markup-light guarantee:** `Resolves via:` / `Closes via:` metadata is strictly optional plain text. Existing companion plans and requests need zero edits, and `parseCompanionPlan` in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) keeps its current task grammar untouched.

2. **Source B — Bounded first-parent trunk commit-history screen (priority `1` for `explicit-id`, priority `2` for `subject-overlap`):**
   - Run one bounded read-only Git query at `resolvedBase`:
     `git log --first-parent -n 5000 --format=%H%x1f%ct%x1f%s <resolvedBase>` (`DefaultStaleCommitWindow = 5000`).
   - **Full bounded window (superseding [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17)'s pre-filing timestamp cutoff):** Do **not** discard commits with `commit.CommitterUnix > itemCreatedAtUnix`. Because the item has zero prior worker runs and is about to stage from `resolvedBase`, any ancestor commit already on `resolvedBase` — whether committed 12 seconds before `item.add` (like `693b73db` for `ct0`) or landed by another local lane or hand commit while the item waited in `in-queue` — is equally capable of satisfying the item on trunk. Local landings are excluded from [`D-EOC2`](./external-origin-commit-lifecycles.md#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2), so screening the full bounded ancestor window closes both sides of the filing-vs-landing race without breaking forward origin reconciliation.
   - Pass the parsed commit list to pure `docintake.EvaluateStaleCommitPreflight`.

**Head-bound idempotency gate before calling `verify`:**

- After merging Source A and Source B into up to `MaxPreflightCandidates = 3` canonical SHAs, read prior `drain.preflight-stale-checked` events for `(object_type = 'item', object_id = d.ItemID)`.
- Suppress verification and return `proceed = true` **only when** a prior `drain.preflight-stale-checked` event already evaluated the **same trunk head** (`event.head_sha == resolvedBase`) **and** its `candidate_shas` set is a **superset** of the current candidate SHA set.
- **Why head-binding is required:** A `trunkclaim` `unmet` verdict establishes only that the evaluated trunk head (`event.head_sha`) failed to satisfy every criterion. If an `unmet` event was recorded at head `H1` (for example, before staging completed or across a restart while the item still has zero `runs` rows) and trunk later advances to `H2 != H1` in a commit whose subject does not match the mechanical screen, `candidate_shas` stays unchanged — yet `H2` may now satisfy the missing criterion. Binding suppression to `event.head_sha == resolvedBase` guarantees that:
  - repeated passes on the **same** `resolvedBase` with the same (or subset) candidates launch zero duplicate `verify` runs;
  - advancing trunk to a **changed** `resolvedBase` (`H2 != H1`) while the item still has zero `runs` rows re-verifies against `H2` even if `candidate_shas` is unchanged, catching newly valid closures before spending a worker run; and
  - a newly added screening lead on the same `resolvedBase` is evaluated once.
- When zero candidates match across Source A and Source B, emit no event, launch zero LLM runs, and return `proceed = true`.

### 2.2 Pure normalization, matching, and pointer-extraction rules (`D-PDR2`)

<a id="D-PDR2"></a>**`D-PDR2` (designer's decision; the owner may overturn it).** Place all text normalization, token matching, and pointer extraction in pure functions under [`tools/tillr-drain/internal/docintake/`](../../tools/tillr-drain/internal/docintake/) with zero Git, SQLite, or clock side effects:

1. **Pointer extraction (`ExtractResolvesViaLeads`):**
   - Recognize lines (outside fenced code blocks) matching optional list bullet + optional Markdown bold + case-insensitive `Resolves via:` or `Closes via:` (also accepting hyphenated `Resolves-via:` / `Closes-via:`), followed by one or more comma/whitespace-separated typed pointers.
   - Accept strictly two typed forms:
     - `commit:<hex>` where `<hex>` matches `^[0-9a-fA-F]{7,40}$`;
     - `item:<id>` where `<id>` matches `^[A-Za-z0-9][A-Za-z0-9._-]*$` and differs from `in.ItemID`.
   - Ignore untyped prose, `doc:<path>` pointers (which name no commit for `trunkclaim`), duplicates, and malformed tokens without returning an error.
2. **Subject & title normalization (`NormalizeSubjectTokens`):**
   - On commit subjects, strip one leading conventional-commit prefix matching `^[a-zA-Z]+(\([^)]+\))?!?:[[:space:]]*`.
   - On item titles, strip one leading `Task <id>:` prefix (case-insensitive).
   - Lowercase, split on any run of non-ASCII-alphanumeric characters (`[^a-z0-9]+`), deduplicate into a set, and drop tokens of length `< 3` and the fixed stop-word set:
     `the`, `and`, `for`, `with`, `from`, `that`, `this`, `into`, `onto`, `when`, `where`, `all`, `both`, `not`, `are`, `was`, `were`, `has`, `have`, `had`, `its`, `per`, `via`, `use`, `add`, `fix`, `still`, `already`, `more`, `than`, `only`, `before`, `after`, `under`, `over`, `between`, `within`, `without`.
3. **Two commit-subject match predicates (`EvaluateStaleCommitPreflight`):**
   - **`explicit-id` (priority `1`):**
     - Exact delimiter-bounded match of `in.ItemID` (case-insensitive) in the raw commit subject; OR
     - When `in.BodyRef` carries `#task-<local-id>` (extracting `<local-id>` as the token immediately following `#task-` before the next `-` or end-of-fragment, matching `parseCompanionPlan`'s heading slug of `### Task <local-id>: <Title>` — e.g., `ct0` from `#task-ct0-profile-...` and `gp0a` from `#task-gp0a-handle-...`), match case-insensitively:
       - `task <local-id>` or `Tillr-Task: <local-id>` (delimiter-bounded) for any valid local ID; AND
       - `(<local-id>)` or `[<local-id>]` **only when** `len(localID) >= 3` and `localID` contains at least one ASCII letter (`[a-z]`) and at least one ASCII digit (`[0-9]`).
     - This catches `(ct0)` in commit `693b73db64398738b6d3849aa745c075aed7d0cc` (`feat(tillr-drain): add planner pass subphase profiling and attribution boundaries (ct0)`) and `(gp0a)` while rejecting generic short parentheticals such as `(1)`, `(v2)`, `(ci)`, or `(WIP)`.
   - **`subject-overlap` (priority `2`):**
     - Require `len(itemTokens) >= 3` and `len(commitTokens) >= 3`.
     - Compute `shared = |itemTokens ∩ commitTokens|` and `ratio = shared / min(len(itemTokens), len(commitTokens))`.
     - Match iff `(shared >= 4 || (min(len(itemTokens), len(commitTokens)) == 3 && shared == 3))` AND `ratio >= 0.60`.
4. **Ranking and deterministic tie-breaking:**
   - Order merged candidates by:
     1. ascending priority (`0` `resolves-via` < `1` `explicit-id` < `2` `subject-overlap`),
     2. descending `ratio` (for `subject-overlap`),
     3. descending `shared` token count,
     4. ascending first-parent position (newest ancestor on `resolvedBase` first).
   - Keep at most `MaxPreflightCandidates = 3` unique canonical commit SHAs.
5. **Degenerate inputs and failure paths:**
   - Empty commit window, shallow clone, empty title, or `< 3` significant tokens with no explicit ID or pointer lead → zero candidates, `proceed = true`.
   - Malformed `git log` line (wrong field count or non-40-char hex SHA) → skip that line and continue.
   - `git log` execution error (other than `ctx.Err()`) → log via `l.reportf`, fail open (`proceed = true`), never hold or fail ordinary dispatch. If `ctx.Err() != nil`, return `ctx.Err()`.

---

## 3. Mandatory read-only closing check and truthful trunk-tip settlement (`D-PDR3`)

<a id="D-PDR3"></a>**`D-PDR3` (designer's decision; the owner may overturn it).** A candidate hit from [`D-PDR1`](#D-PDR1) **never** closes an item by itself. Every candidate hit runs the existing independent read-only `verify` closing check (`trunkclaim` + `splitclosing`) against the resolved trunk tip (`resolvedBase`) before settling, and records the verified trunk tip (`"commit:" + resolvedBase`) in `ResolvesVia` while keeping matched commits strictly as screening leads.

### 3.1 Shared closing-check runner and truthful verifier brief

Refactor `closingCheckAlreadyOnTrunk` in [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go) around a shared helper `runAlreadyOnTrunkClosingCheck(ctx, params)` used by both post-obstacle `resolveDefinitionAlreadyFixed` and pre-dispatch `preflightTrunkBeforeDispatch`:

- **Run identity:** Pre-dispatch verification uses `runID = "preflight-" + d.RunRequest.RunID` (distinct from `"claim-" + d.RunRequest.RunID` for post-worker obstacle claims) and lane ID `splitclosing.LaneID(runID)`.
- **Admission & capacity:** Check `l.checkRestartAdmission(ctx, false)` before staging, and acquire `l.waitAcquireAdHocCapSlot(ctx, runID, splitclosing.LaneID(runID), d.ItemID, req.Backend, "verify", "pre-dispatch-already-resolved", d.RunRequest.RunID)` so `BackendCaps` and `SeatCaps` are strictly respected.
- **Complete item context (`claim.Words` and `claim.Criteria`):**
  - Load every row of `item_criteria` ordered by `itemmeta.CriterionOrderSQL("criterion_id")`.
  - Populate `claim.Words` from `item.RequestWords(r, d.ItemID)` when non-empty. When `RequestWords` is empty (as on `sync-plan` tasks like `item-constant-time-critical-paths-ct0`), assemble `claim.Words` from `items.title`, non-empty `items.task` / `items.prose`, and the referenced task section extracted from `items.body_ref` at `resolvedBase` (falling back to checkout read).
- **Truthful brief trigger (`trunkclaim.Claim.Trigger`):** Add optional `Trigger string` to `trunkclaim.Claim` ([`tools/tillr-drain/internal/trunkclaim/trunkclaim.go`](../../tools/tillr-drain/internal/trunkclaim/trunkclaim.go)). When empty, `trunkclaim.Brief` keeps its existing sentence (*"A worker or a design seat claims the trunk already satisfies this item."*). Pre-dispatch calls populate `Trigger` with the exact mechanical lead (e.g., *"Pre-dispatch trunk screening matched candidate trunk commit lead(s) (`explicit-id` / `resolves-via` / `subject-overlap`) before launching a worker."*), keeping all ten required brief sections, the explicit *"Treat the claim and its commits as leads, not proof"* instruction, and strict `trunkclaim.Parse` verdict checks unchanged.

### 3.2 Truthful attribution and exact settlement for all three verifier outcomes

**Why `ResolvesVia` records `resolvedBase` (never an unattributed screening candidate SHA):** A passing `trunkclaim.Parse` verdict proves that every criterion of the item is satisfied on trunk tip `evaluated_head == resolvedBase`. It does **not** prove that the highest-ranked screening candidate authored the resolution: a similarly named commit, an earlier partial commit, or a stale `Resolves via:` pointer can trigger the screen while a different commit already in `resolvedBase` satisfied the item. Recording `ResolvesVia: "commit:" + resolvedBase` aligns with `resolvePreflightElsewhere` in [`already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go), satisfies `item.SetStateWithReceipt` validation and `fulfilsWaitChain` / `enqueueResolvedOnCommit` waiter release, and never misattributes unrelated work to a screening lead. Matched candidate SHAs and match basis are preserved explicitly as **screening leads** in `lifecycle_reason` and in the `drain.preflight-stale-checked` audit event.

| Verifier outcome | Store mutation (`WriteTx`) | Return to `stageDispatches` |
| :--- | :--- | :--- |
| **Pass (`outcome.Pass == true`)** — every criterion `"done"` with non-empty evidence at exact `evaluated_head == resolvedBase` | Single `WriteTx`: `refuseTerminalItem` guard → `item.SetStateWithReceipt` to `StateResolvedElsewhere` (`ResolvesVia: "commit:" + resolvedBase`, `By: "run:" + verifyRunID`, `Reason` naming verified trunk tip `shortSHA(resolvedBase)`, `verifyRunID`, and the triggering screening lead short SHA(s) + match basis labeled explicitly as screening leads; falling back to `StateLanded` if `item.RejectionOf` reports `"already-landed"`) → `endItemUnfinishedRunsInTx` → append `drain.preflight-stale-checked` (`outcome: "resolved"`, `head_sha: resolvedBase`, `candidate_shas`, `match_basis`, `verify_run_id`). | `proceed = false` — zero worktree staged, zero build worker runs launched; downstream `blocked_by` and `waiting_on: item:<id>` waiters released atomically by `item.SetStateWithReceipt`. |
| **Unmet (`outcome.Pass == false`)** — one or more criteria `"not-done"` or missing evidence | Single `WriteTx`: append `drain.preflight-stale-checked` (`outcome: "unmet"`, `head_sha: resolvedBase`, `candidate_shas`, `match_basis`, `verify_run_id`, `unmet_criteria`, `findings`). Item stays `in-queue`. | `proceed = true` — ordinary build worker dispatches immediately on this pass; future passes at the **same** `resolvedBase` skip re-checking the same (or subset) `candidate_shas`, while a **changed** `resolvedBase` re-verifies even if `candidate_shas` is unchanged. |
| **Unavailable / unusable** — `pol == nil`, empty `pol.SeatList("verify")`, `runRestartable` error or non-zero exit, missing `eval.output`, or `trunkclaim.Parse` error | No store write (no `drain.preflight-stale-checked`, no state change). Log via `l.reportf`. If `errors.Is(runErr, errRestartPending)` or `ctx.Err() != nil`, return that error so restart/shutdown pauses cleanly without faulting. | `proceed = true` (fail open) — ordinary dispatch proceeds; transient verifier outages never strand items or permanently suppress screening. |

---

## 4. Event contract, one-writer ownership, concurrency, and invariants (`D-PDR4`)

<a id="D-PDR4"></a>**`D-PDR4` (designer's decision; the owner may overturn it).**

### 4.1 Event contract (`drain.preflight-stale-checked`)

Register `PreflightStaleCheckedKind = "drain.preflight-stale-checked"` in all three pinned contract locations (keeping sorted order required by `eventcontract.mustDecode` and `TestContractNameSets`):

1. [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) (`eventKinds`),
2. [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), and
3. [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (under provider `"tillr-drain"`).

Event payload shape (appended on `object_type = "item"`, `object_id = item_id`; `head_sha` is the evaluated trunk tip and `candidate_shas` are the ranked screening leads — no unattributed resolving-commit field):

```json
{
  "item_id": "item-constant-time-critical-paths-ct0",
  "head_sha": "14974739afdcc1791f84a61d6e3c4a5d3208d251",
  "candidate_shas": ["693b73db64398738b6d3849aa745c075aed7d0cc"],
  "match_basis": "explicit-id",
  "verify_run_id": "preflight-run-item-constant-time-critical-paths-ct0-a1-n1",
  "outcome": "resolved",
  "unmet_criteria": []
}
```

### 4.2 State ownership, concurrency, and architecture invariants

| State | Sole writer | Ordering / concurrency rule |
| :--- | :--- | :--- |
| `items.state`, `items.resolves_via`, `items.lifecycle_reason`, `items.lifecycle_by` | `tools/tillr-item` (`item.SetStateWithReceipt` inside `WriteTx`) | Serialized by SQLite `BEGIN IMMEDIATE` write lock; `refuseTerminalItem` guarantees a concurrent landing or operator close is never overwritten. |
| `drain.preflight-stale-checked` events | `tillr-drain loop` (`preflightTrunkBeforeDispatch` inside `WriteTx`) | Written only after `verify` completes with a parseable verdict; never written while Git or verifier subprocesses hold a SQLite lock. |
| Pure candidate matching & pointer extraction | Stateless (`tools/tillr-drain/internal/docintake`) | Pure functions over immutable inputs; zero mutexes, zero filesystem or store writes. |

**Forbidden behaviors:**

- **Never** close or retire an item on commit-subject similarity, explicit task ID, or `Resolves via:` / `Closes via:` text alone without a passing `trunkclaim.Parse` verdict.
- **Never** credit an unattributed screening candidate SHA in `ResolvesVia`; `ResolvesVia` records `"commit:" + resolvedBase` (the verified trunk tip) while `candidate_shas` and `lifecycle_reason` keep matched commits strictly as screening leads.
- **Never** run an LLM or `verify` seat when zero mechanical candidates match.
- **Never** run Git subprocesses or `runRestartable` inside a SQLite `WriteTx`.
- **Never** re-screen an item that already has a row in `runs`, or re-run `verify` for a `(resolvedBase, candidate_shas)` pair already covered by a recorded `drain.preflight-stale-checked` event at the **same** `head_sha` — and **never** suppress verification at a **changed** `resolvedBase` based on an `unmet` event from an older `head_sha`.
- **Never** add a new non-test `.go` file directly under `tools/tillr-drain/drain/` or add fields/mutexes to `struct Loop` (preserving `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).
- **Never** add LLM calls or commit-subject rejections to synchronous `tools/tillr-item` intake (`FileRequest` / `tillr-item sync`).
- **Existing store state on upgrade:** Requires zero schema migrations. Existing queued items with zero `runs` rows become immediately eligible on the next dispatch pass; items already running or already terminal are unaffected.

---

## 5. What done looks like and build scope (`D-PDR5`)

<a id="D-PDR5"></a>**`D-PDR5` (designer's decision; the owner may overturn it).** One cohesive build slice (`pdr1` in [`pre-dispatch-already-resolved-check-plan.md`](./pre-dispatch-already-resolved-check-plan.md)) delivers the full change plus pack-mirror parity (`just pack-sync`) and regression tests.

**Observable operator outcomes (what done looks like):**

1. **Zero worker spend on already-resolved items with truthful trunk-tip receipts:** When an item such as `item-constant-time-critical-paths-ct0` is filed after (or sits unstarted while) a matching commit such as `693b73db64398738b6d3849aa745c075aed7d0cc` (`... (ct0)`) lands on trunk — or carries a verified `Resolves via:` / `Closes via:` `commit:<sha>` or landed `item:<id>` lead — `tillr-drain` runs one read-only `verify` closing check (`preflight-...`) against `resolvedBase`, transitions the item to `resolved-elsewhere` with `resolves_via = "commit:<resolvedBase>"` (the verified trunk tip) and `lifecycle_by = "run:preflight-..."`, emits `drain.preflight-stale-checked` (`outcome: "resolved"`, `head_sha: resolvedBase`, `candidate_shas`), releases downstream waiters, stages zero worktrees, and launches zero build worker runs.
2. **No silent loss on partial matches and no stale suppression when trunk advances:** When a candidate commit matches by title or ID but `verify` marks any criterion `not-done` at `H1`, `tillr-drain` records `drain.preflight-stale-checked` (`outcome: "unmet"`, `head_sha: H1`, `candidate_shas`), leaves the item `in-queue`, dispatches the build worker on the same pass, and skips repeating `verify` at the **same** `H1` for those same candidate SHAs; if the item still has zero `runs` rows when trunk later advances to `H2 != H1` and a non-matching commit satisfies the missing criterion, preflight re-verifies `H2` and closes cleanly without launching a worker.
3. **Zero added LLM overhead on ordinary work:** An ordinary queued item with no matching trunk commit or pointer lead launches zero `verify` runs and dispatches directly to its worker.
4. **Clear observability:** `tillr item show <id>` displays `state: resolved-elsewhere`, `resolves_via: commit:<resolvedBase>`, `lifecycle_by: run:preflight-...`, and `lifecycle_reason` naming the verified trunk tip, verifier run ID, and triggering screening lead(s)/basis; `tillr-view` / `events` shows `drain.preflight-stale-checked`; and drain logs print the pre-dispatch screening line via `l.reportf`.

### Rejected alternatives

| Alternative | Why rejected (designer's rationale; the owner may overturn it) |
| :--- | :--- |
| Auto-close on `(ct0)` / `explicit-id` / `subject-overlap` / `Resolves via:` without a `verify` closing check | Violates [`D-OD6`](./operator-decisions-inside-tillr.md#decision-ledger) (Rule T5) and [Operating ruling 0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing); a partial or similarly named commit would silently drop unbuilt criteria. |
| Record `ResolvesVia: "commit:" + primaryCommitSHA` (the top-ranked screening candidate) on a passing closing check | `trunkclaim` verifies that trunk tip `evaluated_head == resolvedBase` satisfies every criterion, not that the top screening candidate authored the change; a similarly named commit could trigger the check and receive false credit for unrelated work. |
| Suppress repeat checks by `candidate_shas` alone without binding `head_sha` | An `unmet` verdict only holds for the evaluated trunk head; if a later non-matching commit on a newer head satisfies the missing criterion while the item still has zero `runs` rows, candidate-only suppression would skip a valid closure and launch a wasted worker. |
| Run an LLM `verify` check before every ordinary item dispatch | Violates [Operating rulings 0.2](../reference/operating-rulings.md#02-speed-and-ceremony-parity-with-isolated-subagents) and [3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony). |
| Keep [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17)'s `commit.CommitterUnix <= itemCreatedAtUnix` cutoff | Leaves items filed seconds before a parallel lane or hand commit landed unscreened, even though `D-EOC2` excludes local landings (`landings.trunk_after`) and the item has zero worker runs. |
| Require companion-plan authors or workers to edit Markdown with `Resolves via:` or tillr HTML directive comments | Violates [Operating rulings 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) and [3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents) and would not have caught commit `693b73db64398738b6d3849aa745c075aed7d0cc` (which did not edit the plan). |
| Reject duplicate items synchronously inside `tillr-item sync` / `FileRequest` | `tillr-item` is a fast offline store writer with no backend policy or `verify` seat. |

---

## 6. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-PDR1` | **Designer's decision (from filed request; owner may overturn).** Extend `preflightTrunkBeforeDispatch` (after terminal and whole-doc checks) for eligible first-dispatch landing items (zero rows in `runs`, >=1 criterion) with a zero-LLM mechanical screen combining optional verified `Resolves via:` / `Closes via:` leads from task/request prose (priority `0`) and a bounded 5,000-commit first-parent trunk history screen (`DefaultStaleCommitWindow = 5000`, full ancestor window at `resolvedBase`, superseding [`D-OD17`](./operator-decisions-inside-tillr.md#D-OD17)'s pre-filing timestamp cutoff), capped at `MaxPreflightCandidates = 3` and suppressed only when a prior `drain.preflight-stale-checked` event matches the same `head_sha == resolvedBase` and covers a superset of `candidate_shas` (re-verifying whenever `resolvedBase` changes). `items.resolves_via` is a terminal receipt, not an input on unfinished items. | 2026-12-23 | [§2.1](#21-trigger-placement-eligibility-candidate-priority-and-head-bound-repeat-guard-d-pdr1) | No |
| `D-PDR2` | **Designer's decision (from filed request; owner may overturn).** Keep pointer extraction (`ExtractResolvesViaLeads`, accepting strict `commit:<hex>` and non-self `item:<id>`), subject/title normalization (`NormalizeSubjectTokens`), and matching (`EvaluateStaleCommitPreflight`: `explicit-id` guarding bare `(<id>)`/`[<id>]` to len >= 3 with both letter and digit, plus `subject-overlap` >= 4 shared or 3/3 and ratio >= 0.60) pure in `tools/tillr-drain/internal/docintake/`, failing open on degenerate inputs or Git errors. | 2026-12-23 | [§2.2](#22-pure-normalization-matching-and-pointer-extraction-rules-d-pdr2) | No |
| `D-PDR3` | **Designer's decision (from filed request; owner may overturn).** Never close on a mechanical trigger alone; route every matched candidate set through a shared read-only `verify` closing-check runner (`runID = "preflight-" + d.RunRequest.RunID`, enforcing `BackendCaps`/`SeatCaps`, populating non-request `claim.Words` from `title`/`task`/`prose`/`body_ref`, and setting truthful `trunkclaim.Claim.Trigger`). Pass settles `resolved-elsewhere` with `ResolvesVia: "commit:" + resolvedBase` (the verified trunk tip, keeping matched commits strictly as screening leads in `Reason` and the audit event rather than crediting an unattributed candidate SHA), `By: "run:" + verifyRunID`, and `already-landed` fallback, with zero worker runs; unmet records `drain.preflight-stale-checked` (`outcome: "unmet"`, `head_sha: resolvedBase`) and dispatches normally; unavailable verifier fails open (propagating `errRestartPending`/`ctx.Err()`). | 2026-12-23 | [§3](#3-mandatory-read-only-closing-check-and-truthful-trunk-tip-settlement-d-pdr3) | No |
| `D-PDR4` | **Designer's decision (from filed request; owner may overturn).** Register `drain.preflight-stale-checked` (recording `head_sha`, `candidate_shas`, `match_basis`, `verify_run_id`, `outcome`, `unmet_criteria`) in `drain/events.go`, `contract/names/event-kinds.txt`, and `tools/tillr/eventcontract/contract.json`; keep all store mutations inside `WriteTx` after subprocesses complete (`item.SetStateWithReceipt` sole state writer), zero schema migrations, zero new `.go` files in `tools/tillr-drain/drain/`, zero new `struct Loop` fields/mutexes (`TestArchitecture`), and zero changes to `tools/tillr-item` synchronous intake. | 2026-12-23 | [§4](#4-event-contract-one-writer-ownership-concurrency-and-invariants-d-pdr4) | No |
| `D-PDR5` | **Designer's decision (from filed request; owner may overturn).** Deliver as one build slice (`pdr1`) with pack-mirror sync (`just pack-sync`) and unit + `workflowLoopFixture` drain regression tests covering pre-filing `(ct0)` match, post-filing ancestor match, strict-ancestor lead closing with `ResolvesVia: "commit:" + resolvedBase`, `Resolves via:` commit/item leads, unmet-check fallthrough + same-head suppression + changed-head re-verification and closure with unchanged candidates, ordinary zero-LLM dispatch, and existing-run/missing-backend skip. | 2026-12-23 | [§5](#5-what-done-looks-like-and-build-scope-d-pdr5) | No |
