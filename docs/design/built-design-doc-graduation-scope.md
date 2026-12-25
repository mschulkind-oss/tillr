---
title: "Scope and deletion policy for remaining stage: BUILT design-doc graduations"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
tags:
  - tillr
  - design
  - graduation
  - documents
summary: "Settles how stage: BUILT designs leave docs/design/. Git decides which designs graduate, one item per design. The source is deleted and never replaced by a redirect. When Markdown outside docs/ links to the source, tillr-item sync records the whole ordered chain (write the page, repoint the links, delete the source) in one transaction while the source is still BUILT. The documents gate refuses every new redirect and every deletion that would break one of those links."
next: "Build bdg-1 (repoint the live links to two existing redirects) and bdg-2 (the shared link rule and the sync chain); then bdg-3 (the documents gate guard, after bdg-2) and bdg-4 (delete the existing redirects, after bdg-1)."
depends-on:
  - ./no-open-questions-in-references.md
  - ../reference/operating-rulings.md
  - ../reference/graduation-criterion-roadmap-path.md
  - ../tillr/design-status.md
  - ../roadmap.md
vantage:
  status-chip: true
---

# Scope and deletion policy for remaining `stage: BUILT` design-doc graduations

**Status:** 2026-12-25, settled at `stage: DECIDED` against `8391ab84`, with no open question. Per-design graduation items already exist in `tillr-item sync`. The shared link rule, the ordered chain, the gate guard and the cleanup below are not built.

> **In short.** Each `stage: BUILT` design graduates through its own item, chosen from Git. Its source file is deleted and no redirect is left behind. If Markdown outside `docs/` still links to the source, sync first records three ordered items, all in one transaction: write the reference page, repoint the links, delete the source. The source stays `BUILT` until the last one lands, so a lost record can always be rebuilt from Git.

**Why it matters.** Graduations have been leaving redirects behind. A redirect counts as finished work, so nothing ever comes back to delete it: ten such files exist on `8391ab84` ([Section 1](#1-inventory-on-8391ab84)).

**The shape.** Four designer's decisions, all open to owner overturn:

- [`D-BDG1`](#D-BDG1): Git alone decides which designs graduate.
- [`D-BDG2`](#D-BDG2): the source is deleted, and each seat keeps to its own files.
- [`D-BDG3`](#D-BDG3): sync records the full chain before any graduation work starts, and the `documents` gate refuses the two changes that could defeat it.
- [`D-BDG4`](#D-BDG4): a one-time cleanup removes the ten existing redirects.

**Cost.** One new `[sync]` setting, one shared Go function, and three landings instead of one for a design that is linked from outside `docs/` (four of the 17 `BUILT` designs today). Sync reads the tracked Markdown outside `docs/` only when a graduation is pending.

**Start at [Section 4](#4-the-ordered-chain-d-bdg3)** for who records the items and when, and [Section 5](#5-what-the-gate-refuses-d-bdg3) for what stops a landing when a record is missing.

**Needs your ruling:** None.

**Reads with:** [An open question goes in a new design document](./no-open-questions-in-references.md) (`R-NOQ1`, an owner ruling), [Operating rulings](../reference/operating-rulings.md), and [Graduation criterion roadmap target](../reference/graduation-criterion-roadmap-path.md) (how today's graduation items are created).

**Terms** (the first three are coined here):

- **Redirect:** a file under `docs/design/` kept at `stage: GRADUATED` or `stage: SUPERSEDED` only to point at its replacement.
- **External link:** a real Markdown link, in a tracked Markdown file outside `docs/`, to a design or its companion plan. [Section 3](#3-one-rule-for-external-links-d-bdg3) gives the exact rule.
- **Chain:** the ordered items that graduate one design.
- **Source:** the `docs/design/<topic>.md` file being graduated, together with its companion plan `docs/design/<topic>-plan.md` when one exists.
- **Sync:** `tillr-item sync`, which turns tracked documents into queue items.

---

## 1. Inventory on `8391ab84`

Measured 2026-12-25 with `rg -l '^stage: BUILT' docs/design` (and the same for `GRADUATED` and `SUPERSEDED`), plus a scan of tracked Markdown using the rule in [Section 3](#3-one-rule-for-external-links-d-bdg3).

### 1.1 `stage: BUILT`: 29 files, 17 designs

Twelve companion plans are also `BUILT`. Five designs have a plan still at `DECIDED`, and those plans are deleted with their designs. No `BUILT` file holds an unanswered question, and none has a same-name page under `docs/reference/`.

| Group | Topics (each is `docs/design/<topic>.md`) |
| :--- | :--- |
| Four with external links | `fast-path-landing-and-batch-code-audit` (from `tools/tillr-land/README.md`), `operator-decisions-inside-tillr` (from `tools/tillr-item/README.md`), `tillr-review-rules` and `tillr-seat-profiles` (both from `tools/tillr-drain/README.md`). Each README also has a generated copy under `yolo-packs/`. |
| Eleven with no external link, in sync's reach | `agy-usage-extract-unknown-cost`, `constant-time-critical-paths`, `detached-gate-abs-paths`, `drain-quota-burn-and-scope-controls`, `forbid-raw-kill-outside-procgroup`, `landlock-drain-listing-edges`, `statemap-liveness`, `tillr-run-watch-build-edge`, `tillr-watch-settle-no-change`, `tillr-watch/resolved-elsewhere-split-parent`, `watch-exclude-post-gate-conflicts` |
| Two that sync cannot see | [`statemap-remaining-migrations`](./statemap-remaining-migrations.md) carries `planning-actions: none`, which `graduationCandidates` skips. [`statusline-queue-hold-reasons`](./statusline-queue-hold-reasons.md) has no direct link from [the roadmap](../roadmap.md), and this repository's sync reads only designs the roadmap links. |

### 1.2 Redirects: ten files, six topics

| Topic | Files | Replacement page | External links |
| :--- | :--- | :--- | :--- |
| `conflict-answer-write-scope-base` | design and plan | [exists](../reference/conflict-answer-write-scope-base.md) | none |
| `graduation-criterion-roadmap-path` | design and plan | [exists](../reference/graduation-criterion-roadmap-path.md) | none |
| `trunk-proof-quarantine-cascade` | design and plan | [exists](../reference/trunk-proof-quarantine-cascade.md) | none |
| `tillr-convergence` | design and plan | [exists](../reference/tillr-convergence.md), though neither file has a `superseded-by:` line | none |
| `tillr-shared-install-paths` | design | [exists](../reference/tillr-shared-install-paths.md) | `tools/tillr-run/shims/README.md` and its generated copy |
| `tillr-separable-parts` | design | [exists](../reference/tillr-separable-parts.md) | `tools/tillr/examples/recorded-verdict/README.md` and its generated copy, `yolo-packs/tillr/README.md`, `yolo-packs/tillr/tasks/autoqa-handoff.md` |

---

## 2. Scope, deletion and seats (`D-BDG1`, `D-BDG2`)

*Designer's decisions; the owner may overturn them.*

### 2.1 Git decides what graduates

The draft of this document asked the owner which designs a catch-all cleanup request should cover, because that request excluded topics named only in the runtime store. That question ([`OQ-BDG1`](#OQ-BDG1)) is closed:

- [The charter](../charter.md#state-storage-and-ephemerality) makes the store temporary and rebuildable from Git, so a list that exists only in the store cannot set scope.
- `planDesignGraduations` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) already gives each eligible design its own item, such as `item-graduate-design-tillr-seat-profiles`. Eligible means `stage: BUILT`, no unanswered question, not blocked, and no unfinished work on the design.
- Avoiding duplicate work is an operating matter, which [Operating rulings 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) keep away from the owner.

A design with an unanswered question does not graduate (`R-NOQ1`). Answer the question first, or move it to the design that owns the unbuilt work.

### 2.2 The source is deleted

Graduation ends with `git rm` of the design and its companion plan, whatever stage the plan shows. Git history keeps the old text. The reference page keeps the settled decisions and their anchors, as plain ledger rows with no question directives.

The same holds for a design that another design replaces before it is built: delete it and rewrite its inbound links. If it has external links, repoint those first as ordinary `build` work.

### 2.3 Which seat does what

| Seat | Writes | Never does |
| :--- | :--- | :--- |
| `design` | `docs/reference/`, links inside `docs/`, deletion under `docs/design/` | edits files outside `docs/` |
| `build` | external links, and generated copies through `just pack-sync` | edits or deletes a file under `docs/design/` |

The `build` limit is already written into its brief by `DesignDocumentRule` in [`stage.go`](../../tools/tillr-drain/internal/stager/stage.go). Both limits are instructions to the worker, not file permissions. That is why [Section 5](#5-what-the-gate-refuses-d-bdg3) relies on the gate.

---

## 3. One rule for external links (`D-BDG3`)

Sync and the gate call the same pure Go function, in a new package under `tools/tillr/`, so they cannot disagree:

`FindExternalMarkdownLinks(target string, mdFiles map[string]string, ignorePrefixes []string) []string`

It returns the sorted paths of the files that link to `target`. Callers run it for the design and for its companion plan, and combine the results. A file counts when all of these hold:

1. **It is live Markdown outside `docs/`.** The path ends in `.md`, is not under `docs/` or a configured design directory, has no `.forks`, `node_modules` or `.yolo` segment, and starts with no ignored prefix.
2. **It holds a real link outside fenced code.** The four forms are those in `linkPatterns` in [`change_common.go`](../../tools/gate/change_common.go): `](<target>)`, `](target)`, `[label]: target`, and `href=` or `src=`. A path in plain prose or inline code is not a link.
3. **The link resolves to `target`.** Drop any `#fragment` and `?query`, decode percent escapes, then resolve relative to the linking file. A path starting with `docs/` also resolves from the repository root. An `http(s)` URL counts when the part after `/blob/<branch>/` is `target`.

Go comments, test strings, fenced examples and plain mentions therefore never create work and never block a deletion.

**Setting.** `[sync] external_link_ignore_prefixes` is a list of directory prefixes, empty by default. This repository sets it to `yolo-packs/tillr/files/local/share/tillr/docs/`, the dated copy of the documents that `just pack-docs` writes and nobody edits by hand. Both callers read it only from the tracked `.tillr.toml`, never from a machine-local overlay, so they always use the same list.

The same exclusion applies when a graduation item is judged. Its criterion to "rewrite inbound links" does not cover links under an ignored prefix, so a stale link in that dated copy is not a reason to refuse the graduation. The next `just pack-docs` run picks up the rewritten links. This holds now, before the setting is built.

---

## 4. The ordered chain (`D-BDG3`)

### 4.1 Who records it, and when

Sync is the only writer. It records the chain while the source is still `stage: BUILT`, in the one write transaction it already uses, before any graduation work can be dispatched. If the transaction fails, nothing is recorded and nothing can start.

| Step | Item | Seat | Work | Blocked by |
| :--- | :--- | :--- | :--- | :--- |
| 1. Page | `item-graduate-page-<slug>` | `design` | Write the page under `docs/reference/` and add `superseded-by: <page>` to the source's frontmatter. The source stays `BUILT`. | nothing |
| 2. Links | `item-graduate-links-<slug>` | `build` | Repoint every external link to the page and regenerate any generated copies (here, `just pack-sync`). | step 1 |
| 3. Delete | `item-graduate-<slug>` (today's graduation item) | `design` | Rewrite the remaining links inside `docs/`, update the roadmap, and `git rm` the source. | step 2 |

`<slug>` is the existing `designSlug` value, such as `design-tillr-seat-profiles`. All three items carry the source as `design_doc` and `body_ref`. The step 2 criterion lists the linking files found when it was created and says the rule in Section 3 decides completeness. Item text in `tillr-item` stays generic; it does not name `just pack-sync`.

With no external link, sync records only step 3, unblocked, and that item does all the documentation work in one commit, as today.

### 4.2 The chain is derived from Git every time

For each `BUILT` source whose graduation item is unfinished or about to be created, sync reads two facts from the tracked files:

- **Links remain:** the rule in Section 3 returns at least one file.
- **Page exists:** the source's `superseded-by:` names a tracked file under `docs/reference/`. A same-name file is not enough, because a reference page can exist before the design that changes it graduates.

| Links remain | Page exists | Unfinished items sync ensures |
| :--- | :--- | :--- |
| yes | no | page, links and delete, with both edges |
| yes | yes | links and delete, with one edge |
| no | either | delete only |

This table is also the recovery rule. If the store is lost at any point, the source is still `BUILT`, and the next sync recreates exactly the steps that remain.

### 4.3 When each step finishes

- **Page** and **links** finish by landing, like any other item. If the tracked files already show a step is done, sync moves its unfinished item to `resolved-elsewhere`. Both states satisfy a `blocked_by` edge (`EdgeSatisfied` in [`readiness.go`](../../tools/tillr-drain/readiness/readiness.go)).
- **Delete** finishes by landing. Any chain item still unfinished once the source is gone is closed by the existing "design document retired or removed" path.
- **A finished step whose result is missing is reopened.** This covers a reverted landing, and a new external link that arrives after step 2 landed. Sync uses the existing `reopenFinishedDesignItem`. For a landed step it first checks that the recorded landing commit is an ancestor of the commit whose documents it read, so a sync that began before the landing cannot reopen it by mistake.
- **An operator's close is respected.** Sync does not reopen a step that someone else closed. A closed blocker does not satisfy the edge, so the delete item stays visibly held on it.

A finished delete item keeps today's behavior: sync creates nothing more for that design.

### 4.4 Changes to existing code

- **Keep the `item-graduate-` prefix on the new items.** This is required, not cosmetic. `EvaluateTrunkPreflight` in [`trunk_preflight.go`](../../tools/tillr-drain/internal/docintake/trunk_preflight.go) retires any other `design`-seat or sync-created item whose design is already `BUILT`, before a worker starts. Under another prefix, steps 1 and 2 would be marked done with no work performed. The prefix also gives the new items the existing handling for a moved trunk (`staleGraduationConflict`), for a missing item block, and for a landed item whose source is gone (`landedGraduation`).
- **Identify a step by its full ID.** Compute the expected ID from the item's `design_doc`; do not parse the prefix. If a stored item has the expected ID but a different `design_doc`, sync refuses with an error that names both.
- **Exempt the chain from the in-flight check.** `planDesignGraduations` skips a design when another unfinished item names it. The page and links items for the same source must not count as other work.
- **Resolve all three when a source is already retired.** The planner's candidate loop resolves only the delete item today.
- **Create in order.** Page, links, then delete, because `replaceEdges` refuses an edge to an item that does not exist yet. Updates to held items already run after creates.
- **Read external Markdown before the transaction opens,** and only when a `BUILT` candidate or an unfinished graduation item exists. If the planner needs that text and it was not read, sync fails. It must not treat "not read" as "no links".

### 4.5 A graduation item that already exists

When links remain and the delete item is already held and unfinished, sync creates the missing earlier steps and adds the links item to the delete item's `blocked_by`, in the same transaction. Its other blockers, criteria and recorded verdicts stay as they are, which keeps [`D-GCR2`](../reference/graduation-criterion-roadmap-path.md#D-GCR2).

If that item is already running, the run is left alone. Its result can still land if it leaves no external link behind. Otherwise the gate refuses the deletion, and the new edge holds the next attempt until step 2 is done. The cost is at most one wasted attempt.

### 4.6 The interim state is allowed

Between steps 1 and 3 the tree holds a `BUILT` source beside its new `CURRENT` page. Nothing read for this design rejects that. The `documents` check has no rule comparing the two files, the preflight reads only an item's own design, and sync never treats a page under `docs/reference/` as a graduation candidate. On 2026-12-25, `uvx vantage-check` passed a `BUILT` design that had been given a temporary `superseded-by:` line naming an existing reference page. The whole `documents` check has not been run on a complete interim tree, so `bdg-2` must include that test.

---

## 5. What the gate refuses (`D-BDG3`)

`runDocumentsChangeCheck` in [`change_common.go`](../../tools/gate/change_common.go) gains one guard, `designRetirementFindings`. It compares base with head and refuses two things:

1. **A new redirect, without exception.** Refuse when a Markdown file under `docs/design/` is at `GRADUATED` or `SUPERSEDED` in head and was absent or at another stage in base. A valid `superseded-by:` or a live external link does not excuse it. The message says to delete the file, or to leave it `BUILT` until its links are repointed.
2. **A deletion that breaks an external link.** Refuse when a Markdown file under `docs/design/` is deleted and the rule in Section 3 still finds a link to it in head. The message lists the linking files.

**What blocks a landing if an item was never recorded.** The gate does not need to know, and does not read the store:

| Missing record | What could go wrong | What stops it |
| :--- | :--- | :--- |
| Delete item | A redirect lands and nobody removes it | Clause 1: no redirect can land. The source is still `BUILT`, so the next sync records the item. |
| Links item | The source is deleted under live links | Clause 2 refuses the deletion. The next sync records the links item. |
| Page item | Links are repointed to a page that does not exist | Sync never creates the links item without its edge to an unfinished page item unless the page exists. |

So every tree that can land is one of two: a `BUILT` source from which sync can rebuild the rest of the chain, or no source at all.

**Details the build must get right:**

- Run the guard before the existing `len(documents) == 0` return. That list drops deleted files, so a change that only deletes Markdown currently passes without being judged.
- A file already at `GRADUATED` or `SUPERSEDED` in base may be edited or deleted. Existing redirects never fail an unrelated change.
- A renamed redirect is refused, because the diff runs with `--no-renames` and reports it as a new file.
- Read `.tillr.toml` and the external Markdown from head's Git objects, in one `git cat-file --batch` call, and only when the change deletes a design. A missing setting means no ignored prefixes. An unreadable file or a failed Git call returns the check's "could not judge" result (exit 4), never a pass.

**Known limit.** If a deletion lands first and a separate change then adds a link to the deleted file, neither clause sees it. The result is an ordinary broken link, not a leftover redirect.

---

## 6. Build slices and tests (`D-BDG4`)

*Designer's decision; the owner may overturn it.*

| Slice | Seat | After | Work |
| :--- | :--- | :--- | :--- |
| `bdg-1` | `build` | none | Repoint the external links to `tillr-shared-install-paths` and `tillr-separable-parts` listed in [Section 1.2](#12-redirects-ten-files-six-topics) to their reference pages; run `just pack-sync`. |
| `bdg-2` | `build` | none | Add the shared function, the setting, and the chain in sync; set the ignored prefix in `.tillr.toml`. |
| `bdg-3` | `build` | `bdg-2` | Add the gate guard. Document it in [Gate check rules](../reference/gate-check-rules.md), and add one line to the documents section of `AGENTS.md`: graduate by deleting the source, never by leaving a redirect. |
| `bdg-4` | `design` | `bdg-1` | Delete every redirect found by the Section 1 command at that time, after confirming its replacement page exists, and rewrite links to it inside `docs/`. Remove `planning-actions: none` from [`statemap-remaining-migrations`](./statemap-remaining-migrations.md) and link [`statusline-queue-hold-reasons`](./statusline-queue-hold-reasons.md) from the roadmap, so sync can graduate both. |

`bdg-3` follows `bdg-2` because the gate alone would leave the four externally linked designs with no way to land. The 17 `BUILT` designs then graduate through their own items, not through these slices.

**Sync tests (`bdg-2`):**

1. A linked `BUILT` source creates all three items and both edges in one transaction. An injected failure on the last create leaves none of them.
2. An unlinked `BUILT` source creates only the delete item, unblocked.
3. With an empty store, each row of the [Section 4.2](#42-the-chain-is-derived-from-git-every-time) table recreates exactly the remaining steps and edges.
4. An already-held delete item gains the links blocker and keeps its criteria, verdicts and other blockers. A second sync writes nothing.
5. A new external link after step 2 landed reopens step 2. A sync whose documents predate the landing does not.
6. Comment-only, fenced, plain-prose and ignored-prefix references create no links item.
7. The preflight does not retire the page or links item while the source is `BUILT`.
8. A planner that needs external Markdown and was not given it returns an error.

**Gate tests (`bdg-3`):**

1. A new redirect is refused even with a valid `superseded-by:` and a live external link.
2. Moving a `BUILT` design to `GRADUATED` or `SUPERSEDED` is refused.
3. Deleting a design with a live external link is refused, including when the change touches no other Markdown. The same applies to a companion plan.
4. Deleting a design with only comment, fenced, plain-prose or ignored-prefix references passes.
5. Editing or deleting an existing redirect with no external link passes, as does an unrelated change while redirects exist.

**Done means:** the Section 1 command finds no `GRADUATED` or `SUPERSEDED` file under `docs/design/`, both test lists pass, and the `documents` and `tillr-docs` checks pass.

---

## 7. Alternatives rejected

- **Land a redirect, then clean it up.** This was the earlier form of this design. Extra landing conditions can prove the configuration is right, but not that the deletion item was recorded. Removing the redirect removes the gap.
- **Have the gate read the store for the successor items.** The gate would then judge the same commit differently on different machines, and a rebuilt store would refuse good work.
- **Let one `design` item repoint external links and delete the source in one commit.** This needs the fewest items, and the gate would accept it. It is rejected because it sends the `design` seat into tool and pack files, which `D-BDG2` keeps with `build`. It is the simplest fallback if the owner prefers fewer items over that boundary.
- **Keep permanent redirects.** They keep old URLs working, but they leave finished documents on the design shelf and nothing ever revisits them.

---

## Decision Ledger

Every row is a **designer's decision** that the owner may overturn. Only the cited rulings carry the owner's authority.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-BDG1"></a>[`OQ-BDG1`](#OQ-BDG1) | **Closed without an owner ruling.** Which designs graduate is decided from Git, so no exclusion list from the store is needed. | 2026-12-25 | [Section 2.1](#21-git-decides-what-graduates) | Yes |
| <a id="D-BDG1"></a>`D-BDG1` | **Git decides scope, one item per design.** Replaces the draft's hold on [`OQ-BDG1`](#OQ-BDG1). | 2026-12-25 | [Section 2.1](#21-git-decides-what-graduates) | Yes, for designs in sync's reach |
| <a id="D-BDG2"></a>`D-BDG2` | **Graduation deletes the design and its companion plan.** `design` owns `docs/`; `build` owns external links and generated copies. | 2026-12-25 | [Section 2.2](#22-the-source-is-deleted) | Partly: deleted sources already settle cleanly |
| <a id="D-BDG3"></a>`D-BDG3` | **Record the whole chain first, and never land a redirect.** Sync writes page, links and delete items with their edges in one transaction while the source is `BUILT`, and rebuilds them from Git. The `documents` gate refuses every new redirect and every deletion that breaks an external link. Both use one link rule. | 2026-12-25 | [Section 3](#3-one-rule-for-external-links-d-bdg3), [Section 4](#4-the-ordered-chain-d-bdg3), [Section 5](#5-what-the-gate-refuses-d-bdg3) | No (`bdg-2`, `bdg-3`) |
| <a id="D-BDG4"></a>`D-BDG4` | **One-time cleanup of the existing redirects,** links first and deletion second, and bring the two unseen `BUILT` designs into sync's reach. | 2026-12-25 | [Section 6](#6-build-slices-and-tests-d-bdg4) | No (`bdg-1`, `bdg-4`) |
