---
title: "How a Git-landing repository declares its own landing steps and item kinds"
status: in-review
stage: DESIGN
updated: 2026-11-30
next: "Rule OQ-RL1 — whether a repository may declare landing steps, item kinds, or both, and in which file — before writing a companion plan or build tasks; review D-RL1 to D-RL5."
depends-on:
  - tillr-core-and-git-landing.md
  - landing-principles.md
tags: [tillr, design, charter, landing, item-kinds, boundaries]
summary: "Opens with the owner's choice of what a repository may declare — landing steps, item kinds, or both — and in which tracked file, then specifies the trunk-loaded seam that lets fork handling leave tillr's core and item kinds enter the store without slowing land.lock."
vantage:
  status-chip: true
---

# How a Git-landing repository declares its own landing steps and item kinds

**Status:** Unbuilt at `8f877e997e8c` (`2026-11-30`). The only per-repository extension seam in a Git-landing store today is a declared gate check under [`tools/gate/checks/`](../../tools/gate/checks/); `rg -n 'landing_steps|stage_target' tools/ config/` and `rg -n 'RegisterColumn\("item",\s*"items",\s*"kind"' tools/` both return nothing, while `fd 'pi-forks|fork-pins' .` returns nothing even though fork handling remains wired into [`tools/tillr-land/land/`](../../tools/tillr-land/land/), [`tools/tillr-drain/forkgate/`](../../tools/tillr-drain/forkgate/), and [`tools/tillr-drain/remotesync/held_fork.go`](../../tools/tillr-drain/remotesync/held_fork.go).

> **In short.** A Git-landing repository should add repository-specific landing steps and item kinds by declaring them in tracked repository files read from the trunk, while `tillr-land` keeps `land.lock` restricted to its own atomic Git ref and commit-tree updates so no repository subprocess ever holds the landing lock.

**Why it matters.** Because a repository can declare gate checks (`tools/gate/checks/*.json`) and workflow templates (`config/tillr/workflows/*.json`) today without editing Go, but cannot declare a landing step or an item kind, both patch-series fork delivery ([roadmap entry 4](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code)) and `idea` / `design` / `build` item handling ([roadmap entry 48](../tillr/roadmap.md#5-items-how-work-enters-is-sized-and-is-repaired)) were either written directly into `tillr-land` and `tillr-drain` or held back from the store.

**The shape.** The document opens at [`OQ-RL1`](#OQ-RL1) with the owner's choice of scope (landing steps, item kinds, or both) and file placement; contingent on that choice, repository declarations load strictly from the committed trunk, custom landing steps split into pre-lock `prepare`, in-lock Git CAS updates owned by `tillr-land`, and post-receipt `after-land`, and Git-landing item kinds share the single `items.kind` column with non-landing charters.

**Cost.** One tracked declaration surface to validate and sync from the trunk, one `items.kind` additive store column (`store.SchemaVersion` bump, shared with [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md)), and a bounded JSON `prepare` / `after-land` step runner around `tillr-land`'s existing ref transaction; zero extra files or lock overhead for repositories that use plain trunk squashes.

**Start at [Open Questions](#open-questions) ([`OQ-RL1`](#OQ-RL1)), then [Section 2](#2-what-the-fork-code-actually-does-today).**

**Needs your ruling:** [`OQ-RL1`](#OQ-RL1) below. In addition, [`D-RL1`](#D-RL1) through [`D-RL5`](#D-RL5) in [the Decision Ledger](#decision-ledger) are designer's decisions contingent on [`OQ-RL1`](#OQ-RL1); the owner may overturn any of them.

**Reads with:** [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (core versus charter boundary), [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md) (`idea`, `design`, and `build` item kinds), [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) (multi-kind charters for hook-completed stores), [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) (charter-supplied policy tables), and [`landing-principles.md`](./landing-principles.md) (verdict and `land.lock` invariants). No companion `-plan.md` exists yet: every build task turns on [`OQ-RL1`](#OQ-RL1), so none are written ahead of the owner's answer.

---

## Open Questions

1. 💬 **OQ-RL1: What may a Git-landing repository declare — landing steps, item kinds, or both — and in which tracked file?**

   A repository running tillr's Git-landing mode already declares its own gate checks as JSON files under [`tools/gate/checks/`](../../tools/gate/checks/), its agent workflows under [`config/tillr/workflows/`](../../config/tillr/workflows/), and its loop settings in [`.tillr.toml`](../../.tillr.toml), while its item lifecycle comes from an embedded charter file ([`landing.json`](../../tools/tillr/definition/landing.json), the JSON file that states item states, allowed moves, and hook commands). When a repository needs a step that runs as part of landing — such as advancing a patch branch, writing a companion pin commit, or refreshing a local checkout — or needs item kinds with distinct intake, staging, default seats, and completion rules (`idea`, `design`, and `build`), there is nowhere to declare either one. Today, patch-series fork handling is hardcoded in `tillr-land` and `tillr-drain` (even though `bin/pi-forks` is gone from this repository), `idea` and `design` items are inferred from item-ID prefixes or side tables rather than a store column, and a separate consumer pipeline ([`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md)) has already proposed a `"kinds"` map inside charter JSON for stores that do not land in Git. That leaves two coupled choices over a small known set (one historical fork workflow being removed here, three `idea` / `design` / `build` kinds waiting in this repository, one external non-landing consumer with two kinds, and unsurveyed future repositories): whether a repository may declare landing steps, item kinds, or both, and which tracked file holds them.

   - **A — Declare both landing steps and item kinds in one optional tracked charter file (`config/tillr/charter.json`).** A repository that customizes neither omits the file and runs the embedded [`landing.json`](../../tools/tillr/definition/landing.json) default; a repository that customizes either commits `config/tillr/charter.json`, keeping one file where a reader sees the whole workflow and reusing one `"kinds"` schema across Git-landing and non-landing stores. *Cost:* `tillr item sync` and `tillr drain` must sync the trunk's `config/tillr/charter.json` into `.tillr/state.db` and hold when an occupied state or kind becomes incompatible, and concurrent edits to kinds and landing steps touch one JSON file.
   - **B — Declare both landing steps and item kinds in [`.tillr.toml`](../../.tillr.toml) (`[kinds.<name>]` and `[[landing.step]]`).** Every repository knob sits in the single root configuration file beside `[trunk]`, `[gate]`, `[roll]`, `[push]`, and `[sync]`, which the drain already reads directly from the trunk without updating `.tillr/state.db`'s stored charter. *Cost:* splits item-kind syntax across two formats in tillr (TOML tables for Git-landing repositories versus JSON `"kinds"` in charter files for non-landing stores) and grows [`.tillr.toml`](../../.tillr.toml) beyond operational settings into lifecycle policy.
   - **C — Declare both landing steps and item kinds as individual JSON files under `config/tillr/landing/<id>.json` and `config/tillr/kinds/<kind>.json`.** Adding or removing one landing step or one item kind is a self-contained file edit with no merge conflict on neighbors, matching [`tools/gate/checks/`](../../tools/gate/checks/) and [`config/tillr/workflows/`](../../config/tillr/workflows/). *Cost:* gives up having a single file that shows the whole workflow and introduces a multi-file loader alongside single-file charters.
   - **D — Declare landing steps only (in `config/tillr/charter.json` or [`.tillr.toml`](../../.tillr.toml)), and keep Git-landing item kinds (`idea`, `design`, `build`) fixed in the embedded [`landing.json`](../../tools/tillr/definition/landing.json).** Unblocks removing fork code from the core and unblocks fixed `idea`, `design`, and `build` kinds in the store while preventing repositories from inventing custom item kinds under Git landing. *Cost:* a repository with a custom landing step that also needs non-trunk staging or its own gate directory has no declared item kind to route those items, forcing item-ID prefix rules or a separate classification hook.
   - **E — Declare item kinds only (in `config/tillr/charter.json`), and allow zero custom landing steps in `tillr-land`.** Keeps `tillr-land` closed to plain trunk squashes, deletes fork handling outright (since `bin/pi-forks` is already absent from this tree), and pushes any post-merge work to post-completion hooks outside landing. *Cost:* a repository that genuinely needs to advance a secondary Git ref or write a companion commit during landing cannot express it under Git landing and must replace `git-landing` wholesale with a `completes: "hook"` charter.

   <!-- vantage: question id=OQ-RL1 leaning="A — declare both landing steps and item kinds in one optional tracked charter file (config/tillr/charter.json), defaulting to the embedded git-landing charter when absent" -->

   _Leaning:_ A — a custom landing target needs an item kind to select its staging and gate checks without item-ID prefix hacks, and putting both in one optional `config/tillr/charter.json` preserves the one-file charter rule while sharing a single `"kinds"` schema with non-landing stores.

   **Answer:**

   > _(empty — fill in when decided)_

---

## 1. Words, starting points, and governing rulings

### 1.1 Vocabulary and boundaries

This design inherits *core*, *charter* (`definition` in Go packages), *`git-landing` charter*, *hook program*, *item*, *lane*, *gate*, and *lander* from [`tillr-vocabulary.md`](./tillr-vocabulary.md) and [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#the-words-this-document-uses). Three terms are specific to this seam:

- **Declared landing step** *(coined here)* — a repository-authored step attached to landing in a `completes: "landing"` store: an executable `argv` that prepares guarded Git ref updates or companion trunk tree entries before `land.lock` is acquired, hands those updates to `tillr-land`'s atomic ref transaction, or refreshes local state after `land.lock` releases. It is **not** a gate check (which judges a tree or diff before landing and mutates nothing), **not** a workflow node (which runs inside an agent lane before candidate examination), and **not** a `completes: "hook"` completion binary (which replaces `git-landing` entirely for stores that never land in Git).
- **Landing target** *(coined here)* — the Git reference and lane checkout an item stages from, runs `tillr-gate` against, and publishes onto. By default it is the repository's trunk branch (`refs/heads/main`) in a standard item worktree; a repository item kind may bind a secondary ref and checkout hook instead. It is **not** a remote push destination (`[push]` in [`.tillr.toml`](../../.tillr.toml)), which mirrors already-landed refs to an external remote after landing finishes.
- **Repository item kind** *(coined here)* — a named item category stored in `items.kind` (such as `idea`, `design`, `build`, or a repository-specific delivery kind) whose declaration selects intake validation, landing target, default seat and workflow, express-lane eligibility, lifecycle rules, and declared landing steps without branching on item-ID prefixes in Go. It is **not** a workflow template (`config/tillr/workflows/<name>@v<N>.json`), which defines only the internal prompt graph of one run after staging and gate routing are already chosen.

### 1.2 Starting points and sibling designs

Two documents are named by [roadmap entry 3](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code) as starting points, and three sibling designs touch adjacent seams:

| Document | What it settles or proposes | Where this design meets it |
| :--- | :--- | :--- |
| [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) ([§1](./tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words), [§7](./tillr-core-and-git-landing.md#7-where-follow-up-charter-and-non-landing-gaps-live), [Decision Ledger](./tillr-core-and-git-landing.md#decision-ledger)) | Splits tillr into the core and a single-file charter (`landing.json` for Git landing, or a custom `completes: "hook"` charter via `tillr store init --definition`), and defers repository-declared landing steps and item kinds to entry 3. | Extends the `completes: "landing"` path so a Git-landing repository can customize landing steps and item kinds without dropping down to `completes: "hook"` and losing `tillr-land`'s squash, verdict check, and trunk proof. |
| [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md) ([§1](./tillr-idea-pipeline.md#1-item-kinds-states-and-edges), [§6.1](./tillr-idea-pipeline.md#61-settled-decisions), [§8](./tillr-idea-pipeline.md#8-remaining-work)) | Specifies `idea`, `design`, and `build` item kinds (defaulting existing rows to `build`) sharing the six-state lifecycle, with per-kind intake validation, artifact ownership, and `resolved-elsewhere` closure; `item_edges.kind` (`blocked_by`, `after`) is built in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), while `items.kind` and `derived_from` remain unbuilt ([entry 48](../tillr/roadmap.md#5-items-how-work-enters-is-sized-and-is-repaired)). | Supplies the tracked declaration seam through which this repository declares `idea`, `design`, and `build` instead of hardcoding `item-idea-*` and `item-design-*` branches in the drain. |
| [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) ([§3.2](./tillr-charter-kinds-moves-and-owner-handoff.md#32-recommendation-and-designer-specification-d-ck1-d-ck2), [`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)) | Proposes `Definition.Kinds` (`map[string]Lifecycle`), `default_kind`, and `items.kind TEXT NOT NULL DEFAULT ''` for multi-kind `completes: "hook"` charters ([entry 74](../tillr/roadmap.md#9-packaging-and-contracts)). | Shares one `items.kind` column (`D-RL4`) and extends per-kind entries with optional Git-landing fields (`dispatch`, `target`, `landing_steps`) rather than creating a competing `kind` column. |
| [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) ([§5.6](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own)) | Moves post-worker steps (gate, land attempt, take-in, cut) into item-graph nodes selected by a charter's policy table. | Bounds what the `land attempt` and staging nodes execute when a repository declares custom landing steps or targets; policy-table transitions stay pure while step execution lives in the process runner. |
| [`landing-principles.md`](./landing-principles.md) ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)) | Enforces [`D-GR2`](../reference/gate.md#D-GR2) (nothing a landing waits for under `land.lock` is shared between lanes except the squash itself), candidate verdicts versus machinery faults, and named movers on every hold. | Prohibits running arbitrary repository commands, network fetches, builds, or `git repack` inside `land.lock` (`D-RL2`, `D-RL3`). |

---

## 2. What the fork code actually does today

[Roadmap entry 4](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code) lists the fork modules that must leave tillr's core once entry 3 gives repositories a seam. Reading those files shows that "fork support" was never just a post-merge hook: it coupled an **undeclared item kind** (selecting how a lane is staged, fenced, and gated) with **three landing behaviors** inside `tillr-land`.

### 2.1 Fork modules in `tillr-land`, `tillr-drain`, and `tillr-roll`

| Current file and symbols | What is hardcoded in Go today | General responsibility behind it | Fate after entries 3 and 4 |
| :--- | :--- | :--- | :--- |
| [`tools/tillr-land/land/fork_rebase.go`](../../tools/tillr-land/land/fork_rebase.go) (`patchPrefix`, `patchHistoryRef`, `hasRebaseVerdict`, `sameTreeRewrite`, `releaseRebase`, `moveForkRebase`) and [`landing.go`](../../tools/tillr-land/land/landing.go) (`PatchRef`, `ReasonPatchRewind`, `ReasonPatchAtHead`, `decide`) | Recognizes `refs/heads/patch/<fork>`, inspects `.tillr/loop/<run>/fork.registry.json` for literal check ID `"fork-build"`, calls `bin/pi-forks patch-branch target --fetch` before `land.lock`, allows history-pinned non-fast-forward moves onto `refs/tillr/patch-history/<fork>/<old>`, and defines core refusal constants `patch-rewind` and `patch-at-head`. | **Custom ref preparation and guarded ref move:** resolve upstream/base invariants before `land.lock`, require declared gate check IDs, and hand guarded `(ref, old_sha, new_sha, history_pin_ref)` updates or a structured candidate refusal to `tillr-land`. | Deleted from `tillr-land`; replaced by a declared landing step's `prepare` output and `require_checks` list (`D-RL2`, `D-RL3`). |
| [`tools/tillr-land/land/fork_pin.go`](../../tools/tillr-land/land/fork_pin.go) (`forkPinUpdate`, `prepareForkPin`, `forkPinMergeBase`, `forkSourceRef`, `Landing.ForkPinCommit`) | Writes `yolo-packs/fork-pins/<fork>` on `refs/heads/main` with commit subject `chore(fork-pins): update <fork> pin to <sha>` via `hash-object`, temporary index `read-tree` / `update-index` / `write-tree`, and `commit-tree`, checking `OwnerPlan` for dirty trunk paths and storing `fork_pin_commit` on the landing receipt. | **Companion trunk tree update:** fold deterministic file updates (such as a pin or manifest blob) onto `trunkBefore` inside `tillr-land`'s atomic `update-ref --stdin` transaction using `LandingIdentity`, recording generic `companion_commits` on `landings`. | Deleted from `tillr-land`; replaced by companion trunk tree entries in `landing.step-plan` (`D-RL2`). |
| [`tools/tillr-land/land/fork_cache.go`](../../tools/tillr-land/land/fork_cache.go) (`forkCache`, `ensureForkCache`, `prepareForkCache`, `RefreshForkCache`, `retainForkInput`) | Clones, fetches, detaches, and runs `git repack -a -d` inside `.forks/<fork>` **while holding `land.lock` before writing the landing receipt**, plus pins `refs/tillr/cache-refresh/<fork>/<tip>`. | **Post-publish local refresh:** update derived local caches or retain build inputs **after** `land.lock` releases and the landing receipt is durable, surfacing failures as operator faults rather than holding sibling lanes. | Deleted from `tillr-land` (fixing a [`D-GR2`](../reference/gate.md#D-GR2) violation); replaced by the `after-land` phase outside `land.lock` (`D-RL3`). |
| [`tools/tillr-drain/forkgate/forkgate.go`](../../tools/tillr-drain/forkgate/forkgate.go) (`ForkQuality`, `BuildCommand`, `QualityCommand`, `Run`) | Implements CLI face `tillr-drain fork-gate`, hardcoding commands for `"pi"`, `"pi-session-search"`, and `"pi-subagents"` (`npm test`, `npm run check`, `bin/pi-forks build --check`), and synthesizes a temporary `fork.registry.json` with checks `"fork-build"` and `"fork-quality"`. | **Kind-scoped gate check directory:** run standard `tillr-gate` against a directory of declared `tools/gate/checks/*.json` files chosen by the item's kind. | Deleted from `tillr-drain`; any non-trunk item kind points `tillr-gate` at a tracked checks directory (`D-RL4`). |
| [`tools/tillr-drain/remotesync/held_fork.go`](../../tools/tillr-drain/remotesync/held_fork.go) (`ForkTarget`, `HeldForkInputs`, `CandidatePinRef`, `ForkTargetAtLane`, `RebaseHeldPath`, `RebindForkFence`) and drain/roll call sites ([`workflow_arguments.go`](../../tools/tillr-drain/workflow/workflow_arguments.go), [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go), [`stage.go`](../../tools/tillr-drain/drain/stage.go), [`post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), [`pi_roll.go`](../../tools/tillr-drain/drain/pi_roll.go), [`tools/tillr-roll/`](../../tools/tillr-roll/)) | Reads `bin/pi-forks.list` and `yolo-packs/*/pack.json`, stages `.forks/lanes/<lane>/<fork>` via `bin/pi-forks setup`, rewrites `.forks/lanes/` fences in workflow args, repairs held fork rebases, and triggers `--pi` rolls when `refs/heads/patch/pi-fork` lands. | **Kind-scoped staging target and post-completion roll:** invoke a declared `stage-target` hook when staging or rebasing a non-trunk item kind, scope `write_scope` from its returned checkout path, and trigger post-landing rolls from `[roll]` / `after-completion`. | Deleted from `tillr-drain` and `tillr-roll`; replaced by optional per-kind `target` hooks (`D-RL4`) and standard `[roll]` commands. |

### 2.2 Undeclared item kinds in this repository today

Even without forks, `tillr-drain` and `tillr-item` already branch on implicit item kinds in Go because `items` has no `kind` column (`SchemaVersion = 6` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go)):

- **Idea items** are detected in [`tools/tillr-drain/internal/docintake/idea.go`](../../tools/tillr-drain/internal/docintake/idea.go), [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go), and [`tools/tillr-view/idea_words.go`](../../tools/tillr-view/idea_words.go) by joining the side table `idea_intake` or matching `item-idea-*`, running hardcoded pre-gate checks (`words-missing`, `words-altered`, `idea-no-outcome`) and permitting `resolved-elsewhere` closure without a Git commit.
- **Design items** are detected in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) by prefix `item-design-` (`isDesignItemID`), routing to design workflows and companion-plan checks.
- **Ordinary build items** are everything else, defaulting to the `build` seat and trunk squash.

In this checkout, `bin/` contains only `hooks-install` and `yolo-packs/` contains only `tillr` (`fd 'pi-forks|fork-pins' .` returns nothing). Consequently, once entry 3 lands and entry 4 removes the fork files above, **this repository declares zero fork steps**: its own use of entry 3 is declaring `idea`, `design`, and `build` ([entry 48](../tillr/roadmap.md#5-items-how-work-enters-is-sized-and-is-repaired)), while declared landing steps and secondary staging targets are proved end-to-end against self-contained temporary Git repositories in Go tests.

---

## 3. Comparing the declaration shapes

A Git-landing repository already has four tracked configuration or declaration surfaces. [`OQ-RL1`](#OQ-RL1) chooses whether to extend one of them or add per-declaration files:

| Surface today | Loader and validation today | How it reaches a running drain | Trade-off for [`OQ-RL1`](#OQ-RL1) |
| :--- | :--- | :--- | :--- |
| [`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json) (embedded charter; optional `config/tillr/charter.json` in **Options A, D, E**) | [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) (`Parse`, strict `checkJSONKeys`, transition and hook validation). | Stored in `.tillr/state.db` (`meta['store.definition']`); requires trunk-to-store sync in `tillr item sync` (`D-RL1`) if tracked in the repository. | **Strongest structural fit:** keeps one workflow file ([`tillr-core-and-git-landing.md` §1](./tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words)) and one `"kinds"` schema across `git-landing` and `completes: "hook"` charters ([`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)). |
| [`.tillr.toml`](../../.tillr.toml) (**Option B**, or step-only **Option D**) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`Load`, strict unknown-key rejection). | Read directly from the repository root / trunk with no SQLite `meta` copy. | **Simplest reload:** no `definition.Set` sync step, at the cost of splitting item-kind declarations between TOML (for Git landing) and charter JSON (for non-landing stores). |
| [`tools/gate/checks/`](../../tools/gate/checks/) and [`config/tillr/workflows/`](../../config/tillr/workflows/) (mirrored by `config/tillr/landing/*.json` + `config/tillr/kinds/*.json` in **Option C**) | Directory scan of `*.json`, rejecting duplicate `id` values and unknown keys. | Read from the trunk per pass; isolated one-file diffs. | **Lowest merge-conflict surface:** each step or kind is its own file, at the cost of scattering workflow policy across directories and duplicating charter `kinds`. |

Regardless of which file [`OQ-RL1`](#OQ-RL1) selects, one security and determinism boundary applies unconditionally (`D-RL1`):

> [!WARNING]
> **Declarations are read strictly from the committed trunk, never from an unlanded lane worktree.** If `tillr-drain` or `tillr-land` read landing steps or kind hooks from the candidate branch under examination, an untrusted or faulty worker run could edit the declaration file in its lane and execute its own `prepare` or `stage-target` binary before its commit ever passed review or landed. Changes to declaration files land as ordinary trunk commits first and govern runs dispatched or landed after that trunk commit.

---

## 4. How declared landing steps work without slowing `land.lock`

*Contingent on [`OQ-RL1`](#OQ-RL1) permitting declared landing steps (Options A, B, C, or D).*

### 4.1 Why a landing step cannot be an arbitrary script inside `land.lock`

[`landing-principles.md` §3](./landing-principles.md#3-gate-what-will-be-the-tip-once) ([`D-GR2`](../reference/gate.md#D-GR2)) requires landings to outpace ten and twenty independent lanes, holding nothing shared across lanes except the squash and ref update itself. The legacy [`fork_cache.go`](../../tools/tillr-land/land/fork_cache.go) violated that rule by running `git clone`, `git fetch`, and `git repack -a -d` while holding `land.lock`.

At the same time, [`fork_rebase.go`](../../tools/tillr-land/land/fork_rebase.go) and [`fork_pin.go`](../../tools/tillr-land/land/fork_pin.go) needed real atomicity under `land.lock`: the target ref (`refs/heads/patch/<fork>`) and the companion pin commit on `refs/heads/main` had to check expected old SHAs and move together in one `git update-ref --stdin` transaction.

Splitting every declared landing step into **outside-lock preparation (`prepare`)**, **in-lock Git plumbing owned by `tillr-land`**, and **outside-lock refresh (`after-land`)** (`D-RL2`, `D-RL3`) satisfies both requirements:

```mermaid
flowchart LR
  Gate["Verified candidate<br/>(gate.verdict binds base_sha + tree_sha)"] --> Prep["Phase 1: step argv prepare<br/>(OUTSIDE land.lock)<br/>Checks invariants, emits landing.step-plan"]
  Prep -->|"exit 1: candidate refusal"| Refused["Record ResultRefused<br/>(step:&lt;id&gt;:&lt;reason&gt;)<br/>Return verdict to lane"]
  Prep -->|"exit >= 2: step fault"| Fault["Leave gate.verdict standing<br/>Hold landing-step-fault"]
  Prep -->|"exit 0: landing.step-plan"| Lock["Phase 2: tillr-land commit<br/>(INSIDE land.lock — zero subprocesses)<br/>Verify CAS old_sha + OwnerPlan,<br/>re-apply companion blobs on trunkBefore,<br/>atomic git update-ref --stdin + receipt"]
  Lock --> After["Phase 3: step argv after-land<br/>(OUTSIDE land.lock)<br/>Idempotent cache / state refresh"]
```

### 4.2 Declaration fields and `landing.step-plan` contract (`D-RL2`, `D-RL3`)

Each declared landing step carries five fields:

- `id` (`^[a-z][a-z0-9-]*$`, unique within the repository): stable identifier recorded in receipts and refusal codes.
- `argv` (non-empty string array, passed directly to `exec.Command` with no shell; repository-relative `argv[0]` resolves under the trunk checkout, rejecting `..` segments): the repository-owned step program.
- `phases` (non-empty subset of `["prepare", "after-land"]`): which phases `tillr-land` invokes on `argv`.
- `require_checks` (optional array of gate check IDs): check IDs that must appear with `status == "pass"` in the bound `gate.verdict` before `tillr-land` accepts the candidate — replacing hardcoded `"fork-build"` in [`landing.go`](../../tools/tillr-land/land/landing.go) and [`fork_rebase.go`](../../tools/tillr-land/land/fork_rebase.go).
- `delivery` (`"trunk-squash"` default, or `"custom-refs"`): whether the candidate's own diff is squashed onto the trunk branch or published exclusively through the `ref_updates` returned by `prepare` (the patch-branch case). At most one step bound to an item may set `"custom-refs"`.

When `"prepare"` is enabled, `tillr-land` runs `<argv...> prepare` **before acquiring `land.lock`**, passing a JSON request on stdin (`item_id`, `run_id`, `kind`, `base_ref`, `base_sha`, `head_sha`, `tree_sha`, `trunk_ref`, `trunk_sha`, `verdict_digest`) under a stall watchdog ([`D-GR15`](../reference/gate.md#D-GR15)). Exit codes follow [`landing-principles.md` §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which):

| `prepare` exit | Stdout record | How `tillr-land` and `tillr-drain` treat it |
| :--- | :--- | :--- |
| `0` | `{"kind": "landing.step-plan", "ref_updates": [...], "companion_files": [...], "companion_message": "..."}` | Acquires `land.lock` and applies the plan in Phase 2. Every `ref_updates` entry names `ref` (must lie outside `refs/tillr/`), `old_sha`, `new_sha` (an existing commit object), and optional `history_pin_prefix` (`refs/tillr/step-history/<id>/`) when non-fast-forward replacement is intended. Every `companion_files` entry names a repository-relative `path` and `blob_sha` (or UTF-8 `content`). |
| `1` | `{"kind": "landing.step-refusal", "reason": "<slug>", "detail": "..."}` | Candidate refusal: writes a `landings` row with `result = "refused"` and `reason = "step:<id>:<slug>"`, returning the finding to the item's active seat as a verdict (replacing hardcoded `ReasonPatchRewind` and `ReasonPatchAtHead`). |
| `2` | Usage or schema error on stderr | Declaration fault: leaves `gate.verdict` untouched, pins `refs/tillr/runs/<run_id>`, and holds the item as `landing-step-fault` (mover: `owner` / `tooling`). |
| `>= 3` or malformed JSON | Diagnostic stderr | Machinery fault: leaves `gate.verdict` untouched, never charges the candidate ([`landing-principles.md` §5](./landing-principles.md#5-only-verdicts-charge)), and holds as `landing-step-fault`. |

Inside `land.lock` (Phase 2), `tillr-land` executes **zero** external commands:

1. **Crash-idempotence check:** if `refs/tillr/landed/<run_id>` already exists from an interrupted prior attempt, `tillr-land` writes the missing SQLite `landings` receipt and exits `0` without re-applying refs.
2. **CAS and trunk replay:** `tillr-land` verifies every `ref_updates[].old_sha` against current refs (returning `ReasonNotFastForward` on mismatch so the drain rebases or re-runs `prepare`). If `trunk` advanced between `prepare` and acquiring `land.lock`, `companion_files` are applied onto the current `trunkBefore` tree via `git update-index` / `write-tree` (or folded into `Trunk.Squash`), checking `OwnerPlan` so dirty paths in the owner's checkout refuse with `ReasonTrunkUncommitted` rather than clobbering uncommitted edits.
3. **Single atomic ref transaction:** `Trunk.Move` writes `refs/tillr/landed/<run_id>`, any `refs/tillr/step-history/<id>/<old_sha>` pin, the squashed or companion trunk commit (authored with `Trunk.LandingIdentity`), and all `ref_updates` in one `git update-ref --stdin` batch, then records generic `step_ids` and `companion_commits` on `landings` (replacing `ForkPinCommit`).

After `land.lock` releases and the `landings` row commits (Phase 3), `tillr-land` runs each `"after-land"` step's `<argv...> after-land` with the committed `land.landing` JSON on stdin. A non-zero exit never un-lands a published ref; it records `Landing.Faults` and raises a visible `after-land-fault` event ([`landing-principles.md` §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)).

---

## 5. How repository-declared item kinds work under `git-landing`

*Contingent on [`OQ-RL1`](#OQ-RL1) permitting item kinds (Options A, B, C, or E).*

### 5.1 One `items.kind` store column across all charters (`D-RL4`)

Both [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md#8-remaining-work) (`idea`, `design`, `build`) and [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md#32-recommendation-and-designer-specification-d-ck1-d-ck2) (`D-CK1`, `D-CK2`) need `items.kind` in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go). Rather than introducing separate columns or incompatible rules:

- `items` gains `kind TEXT NOT NULL DEFAULT ''` via `store.RegisterColumn("item", "items", "kind", "TEXT NOT NULL DEFAULT ''")` (bumping `store.SchemaVersion` once for whichever of entry 3 / 48 or entry 74 lands first).
- When a repository declares kinds with a `default_kind` (such as `"build"` in this repository), `tillr item apply` stamps `default_kind` when `payload.kind` is omitted, refuses unknown kinds (`kind-unknown`), and refuses changing a non-empty `items.kind` (`kind-immutable`), while allowing legacy `""` rows to adopt `default_kind` on backfill or next update.

### 5.2 The five concerns a Git-landing kind declaration binds (`D-RL4`, `D-RL5`)

A Git-landing item kind is an entry under `kinds.<name>` with five optional blocks, each defaulting to standard trunk-build behavior so `build` needs almost no configuration:

| Property on `kinds.<name>` | Default when omitted | How this repository's `idea` / `design` / `build` use it | How a secondary-checkout kind (the former fork case) uses it |
| :--- | :--- | :--- | :--- |
| **Lifecycle** (`states`, `ready`, `blocked`, `closed`, `finished`, `transitions`) | Inherits the charter's top-level six-state `git-landing` lifecycle (`in-queue`, `claimed`, `needs-input`, `changes-requested`, `landed`, `closed`). | All three (`idea`, `design`, `build`) inherit the six-state lifecycle ([`tillr-idea-pipeline.md` §1](./tillr-idea-pipeline.md#1-item-kinds-states-and-edges)). | Inherits the six-state lifecycle. |
| **Dispatch defaults** (`default_seat`, `default_workflow`, `express`) | `default_seat: "build"`, `express: false`, standard workflow selection. | `idea`: `default_seat: "design"`, `express: true`; `design`: `default_seat: "design"`, `default_workflow: "scouted-design@v1"`; `build`: defaults. Explicit item fields override kind defaults. | Sets whichever seat and workflow build that target. |
| **Staging target** (`target`: `"trunk"` or `{"argv": [...], "checks_dir": "..."}`) | `"trunk"` — stages `<lane-root>/<item-id>/worktree` on `refs/heads/main` and runs `[gate] checks_dir`. | All three use `"trunk"`. | Runs `<argv> stage` / `<argv> rebase` returning `{worktree, base_ref, base_sha, write_scope}` and runs `tillr-gate` against `checks_dir` — replacing `stage.go`'s `ensureForkCheckout`, `held_fork.go`, `workflow_arguments.go`, and `forkgate/`. |
| **Candidate check & closure** (`candidate_check` argv, `allows_resolved_elsewhere`) | None; completion requires a Git landing (`completes: "landing"`). | `idea` binds `candidate_check` (validating unchanged owner words and a filed outcome) and `allows_resolved_elsewhere: true` so an idea that files no repository diff closes cleanly as `resolved-elsewhere` instead of branch-empty holding (`D-RL5`). | Optional candidate check; `allows_resolved_elsewhere: false`. |
| **Landing steps** (`landing_steps`: ordered `["<step-id>", ...]`) | `[]` — plain `Trunk.Squash` onto `refs/heads/main`. | `[]` on all three. | `["patch-branch", "pin-commit", "cache-refresh"]`. |

### 5.3 Trunk-to-store sync, degenerate cases, and observable done-conditions (`D-RL1`)

When declarations live in a tracked charter file (`config/tillr/charter.json` under [`OQ-RL1`](#OQ-RL1) Option A, D, or E), `tillr item sync` — which `tillr-drain` already runs at startup and after each trunk landing — reads `config/tillr/charter.json` from `refs/heads/main` (`git show refs/heads/main:config/tillr/charter.json`):

- **Absent file:** if `config/tillr/charter.json` does not exist on `refs/heads/main`, the store uses embedded [`landing.json`](../../tools/tillr/definition/landing.json). Every existing repository and test fixture with no custom file continues to work unchanged.
- **Valid update:** when the trunk file's SHA-256 digest differs from `meta['store.definition']`, `tillr item sync` applies it atomically via `definition.Set`.
- **Incompatible or malformed update:** if `Parse` fails (duplicate IDs, unknown keys, missing `landing_steps` target, `..` in relative paths) or `definition.Set` returns `*definition.OccupiedStatesError` because existing items occupy a removed state or kind, `tillr item sync` refuses to overwrite `meta['store.definition']`, emits a `charter-sync-failed` alert/hold (mover: `owner`), and dispatches no new runs until repaired. A fast gate check (`charter`, beside [`workflows.json`](../../tools/gate/checks/workflows.json)) validates any candidate change to the declaration file before merge so malformed declarations never land on the trunk.
- **In-flight runs across a declaration change:** runs already claimed finish against the staging checkout recorded on their run; at landing time, `tillr-land` reads the current trunk declaration and holds cleanly as `landing-step-missing` (leaving `gate.verdict` intact) if a step bound to the item was deleted while the worker ran.

When built (after [`OQ-RL1`](#OQ-RL1) is ruled and entry 4 follows), completion is observable from four checks: `tillr store definition` and `tillr item show` display the active kind and bound `landing_steps`; `land.landing` receipts record `step_ids` and `companion_commits`; fixture tests drive a non-trunk ref + companion commit + `after-land` step with zero fork imports; and `rg -n 'pi-forks|fork_rebase|fork_pin|fork_cache|forkgate|held_fork|ForkPinCommit' tools/` returns nothing.

---

## 6. What this design does not cover

- **Stores that never land in Git (`completes: "hook"`):** owned by [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) and [`tillr-non-landing-workflow-gaps.md`](./tillr-non-landing-workflow-gaps.md).
- **Recorded `"decision": true` moves and non-terminal `complete-item` handoffs for hook charters:** owned by [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) ([entry 74](../tillr/roadmap.md#9-packaging-and-contracts)); this design shares `items.kind` and `Definition.Kinds` so the two designs never collide.
- **Turning `git-landing`'s post-worker sequence into pure item-graph policy tables:** owned by [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own) ([entry 33](../tillr/roadmap.md#4-a-drain-that-runs-unattended)).
- **Removing the retired rolling-program report parser or adding `pi` run-adapter compatibility mode:** owned by [roadmap entries 5 and 6](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code).
- **Declaring a patch-series fork in this repository:** `bin/pi-forks` and `yolo-packs/fork-pins/` are absent from this tree (`fd 'pi-forks|fork-pins' .` returns nothing), so this repository declares no fork step after entry 4 removes the hardcoded fork packages.

---

## 7. Risks and sequencing

| Risk | Mitigation |
| :--- | :--- |
| A lane worker edits the declaration file in its candidate commit to execute an unreviewed `prepare`, `after-land`, or `stage-target` binary before merge. | `tillr-drain` and `tillr-land` load declarations strictly from `refs/heads/main` (`D-RL1`), never from a lane worktree; candidate edits to declaration files are inert until squashed onto the trunk. |
| A repository's custom landing step runs slow I/O, network fetches, or `git repack` under `land.lock`, serializing twenty lanes ([`D-GR2`](../reference/gate.md#D-GR2)). | `prepare` and `after-land` execute outside `land.lock`; Phase 2 inside `land.lock` runs only `tillr-land`'s own Git object/ref plumbing (`D-RL2`, `D-RL3`). |
| Entry 3 / 48 (`git-landing` kinds) and entry 74 ([`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md)) define incompatible `items.kind` columns or charter keys. | Both register `items.kind TEXT NOT NULL DEFAULT ''` and attach kind metadata under `kinds.<name>` on `version: 1` `Definition` (`D-RL4`). |
| Historical events in `.tillr/state.db` carry `fork_pin_commit` or `DeliveryDecision` payloads after entry 4 deletes fork packages. | Historical JSON event readers ignore or display legacy fields as inert strings while active staging, gating, and landing drop all fork code paths. |

### Why no build tasks are written yet

Per the request and [roadmap.md](../tillr/roadmap.md#open-decisions-that-block-entries), **zero build tasks and no companion `-plan.md` are written ahead of the owner's answer to [`OQ-RL1`](#OQ-RL1)**. Every concrete build slice — whether `tools/tillr/definition` or `tools/tillr/settings` or a new directory loader parses the declaration, whether `landing_steps`, `kinds`, or both are built, and whether entry 4 replaces fork code with a fixture-tested landing-step runner or deletes fork delivery outright (Option E) — depends directly on [`OQ-RL1`](#OQ-RL1).

Once the owner answers [`OQ-RL1`](#OQ-RL1), planning and builds proceed in four ordered steps:

1. **Entry 3 (this design's companion plan, written after [`OQ-RL1`](#OQ-RL1)):** implement trunk-only loading and gate validation of the chosen declaration file, plus whichever of `landing_steps` (`D-RL2`, `D-RL3`) and `items.kind` / per-kind dispatch and target hooks (`D-RL4`, `D-RL5`) the owner selects, proved on self-contained fixture repositories.
2. **Entry 4 ([roadmap.md](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code)):** delete `fork_rebase.go`, `fork_pin.go`, `fork_cache.go`, and `"fork-build"` / `PatchRef` branches from [`tools/tillr-land/land/`](../../tools/tillr-land/land/), delete [`tools/tillr-drain/forkgate/`](../../tools/tillr-drain/forkgate/) and [`held_fork.go`](../../tools/tillr-drain/remotesync/held_fork.go) along with `.forks/lanes/` and `bin/pi-forks*` call sites across `tillr-drain`, and delete `--pi` from [`tools/tillr-roll/`](../../tools/tillr-roll/).
3. **Entry 6 ([roadmap.md](../tillr/roadmap.md#2-a-core-that-carries-only-its-own-code)):** drop `bin/pi-forks.list` and `yolo-packs/matt/` reads from `pi-build-agent-dir` alongside `pi` compatibility mode.
4. **Entry 48 ([`tillr-idea-pipeline.md` §8](./tillr-idea-pipeline.md#8-remaining-work)):** declare `idea`, `design`, and `build` in this repository's settled declaration file, replace prefix-based `item-idea-*` / `item-design-*` dispatch branches, and build `derived_from` and `LineageTree`.

---

## Decision Ledger

Every entry below is a **designer's decision** contingent on the owner's answer to [`OQ-RL1`](#OQ-RL1); none is an owner ruling, and the owner may overturn any of them when reviewing [`OQ-RL1`](#OQ-RL1).

| ID | Decision (and rejected alternatives) | Date & by | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RL1"></a>[`D-RL1`](#D-RL1) | **Designer's decision; the owner may overturn this.** Load repository declarations strictly from the committed trunk ref (`refs/heads/main`), never from an unlanded candidate worktree; validate candidate edits to declaration files in a fast gate check before merge; and when [`OQ-RL1`](#OQ-RL1) places declarations in `config/tillr/charter.json`, sync trunk changes into `meta['store.definition']` during `tillr item sync`, holding as `charter-sync-failed` (mover: `owner`) on `*definition.OccupiedStatesError` or parse errors rather than dispatching under stale rules. **Rejected:** reading declarations from the candidate lane worktree (allows unreviewed privilege escalation); requiring manual `tillr store definition --set` after a trunk commit lands. | 2026-11-30, designer | [§3](#3-comparing-the-declaration-shapes), [§5.3](#53-trunk-to-store-sync-degenerate-cases-and-observable-done-conditions-d-rl1) | — |
| <a id="D-RL2"></a>[`D-RL2`](#D-RL2) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-RL1`](#OQ-RL1) allowing declared landing steps (Options A–D), split custom landing steps into `<argv> prepare` outside `land.lock` (emitting `landing.step-plan` with guarded `ref_updates` and `companion_files`, or exit-`1` `landing.step-refusal`), an in-lock commit phase executed solely by `tillr-land` via `Trunk.Squash` / `OwnerPlan` / atomic `git update-ref --stdin` with `refs/tillr/landed/<run_id>` crash idempotence, and `<argv> after-land` outside `land.lock` after the `landings` receipt commits. **Rejected:** running repository subprocesses, network fetches, or `git repack` while holding `land.lock` (violates [`D-GR2`](../reference/gate.md#D-GR2)); forcing repositories with one custom ref or pin file to abandon `git-landing` for `completes: "hook"`. | 2026-11-30, designer | [§4.1](#41-why-a-landing-step-cannot-be-an-arbitrary-script-inside-landlock), [§4.2](#42-declaration-fields-and-landingstep-plan-contract-d-rl2-d-rl3) | — |
| <a id="D-RL3"></a>[`D-RL3`](#D-RL3) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-RL1`](#OQ-RL1) allowing declared landing steps (Options A–D), replace hardcoded `"fork-build"`, `ReasonPatchRewind`, `ReasonPatchAtHead`, and `ForkPinCommit` in `tillr-land` with per-step `require_checks`, scoped candidate refusal reasons `step:<id>:<slug>` (exit `1`), non-charging `landing-step-fault` holds leaving `gate.verdict` intact on exit `>= 2`, and `after-land-fault` records when post-receipt refresh fails. **Rejected:** collapsing step crashes into candidate refusals (violates [`landing-principles.md` §1](./landing-principles.md#1-a-refusal-must-be-a-verdict) and [§5](./landing-principles.md#5-only-verdicts-charge)); rolling back already-published refs on `after-land` failure. | 2026-11-30, designer | [§4.2](#42-declaration-fields-and-landingstep-plan-contract-d-rl2-d-rl3) | — |
| <a id="D-RL4"></a>[`D-RL4`](#D-RL4) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-RL1`](#OQ-RL1) allowing item kinds (Options A, B, C, or E), share one `items.kind TEXT NOT NULL DEFAULT ''` column and `version: 1` `kinds.<name>` map with [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) (`D-CK1`, `D-CK2`), extending Git-landing kind entries with optional dispatch defaults (`default_seat`, `default_workflow`, `express`), staging `target` (`"trunk"` default, or `stage`/`rebase` hook + `checks_dir`), `candidate_check`, `allows_resolved_elsewhere`, and `landing_steps`. **Rejected:** adding a second Git-landing kind column; continuing to infer item kinds from `item-idea-*` / `item-design-*` ID prefixes or `bin/pi-forks.list`. | 2026-11-30, designer | [§5.1](#51-one-itemskind-store-column-across-all-charters-d-rl4), [§5.2](#52-the-five-concerns-a-git-landing-kind-declaration-binds-d-rl4-d-rl5) | — |
| <a id="D-RL5"></a>[`D-RL5`](#D-RL5) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-RL1`](#OQ-RL1) allowing item kinds, gate `resolved-elsewhere` no-diff completion behind per-kind `allows_resolved_elsewhere: true` combined with a passing `candidate_check` hook (so `idea` items close cleanly after filing downstream items while `build` items with an empty branch still hold rather than closing silently). **Rejected:** allowing any item kind to close `resolved-elsewhere` on an empty branch; hardcoding `"idea"` in `tillr-drain`. | 2026-11-30, designer | [§5.2](#52-the-five-concerns-a-git-landing-kind-declaration-binds-d-rl4-d-rl5) | — |
