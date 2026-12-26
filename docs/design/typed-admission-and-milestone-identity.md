---
title: "An item passes a milestone cutoff on stored facts, never on its name"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-26
tags:
  - tillr
  - design
  - admission
  - milestones
summary: "Settles the missing decisions behind Milestone 2, Pillar 3 of the 5-Whys plan. Milestones get an ID kept in the roadmap file. Work passes a cutoff only through a credential derived from stored facts, so a defect- name alone admits nothing. A wait names its root blockers and split leaves. Restart and roll compare a policy format version. The Docs Wave 2 cleanup is the shelf work already designed elsewhere, plus one audit test."
next: "Build the five slices in Section 6, starting with typed admission; they are filed as parts of the operator request, not from the roadmap."
depends-on:
  - ../reference/operating-rulings.md
  - ./tillr-intake-paths.md
  - ./built-design-doc-graduation-scope.md
  - ./keep-restart-build-verification.md
vantage:
  status-chip: true
---

# An item passes a milestone cutoff on stored facts, never on its name

**Status:** 2026-12-25. Nothing in this design is built. Claims about today's code were read from the tree on that date.

> **In short.** A cutoff should be decided by what tillr recorded about an item, not by how the item or its milestone is spelled. Renaming a milestone must change nothing, and naming an item `defect-…` must grant nothing.

**Why it matters.** Today any item whose ID starts with `defect-` passes every cutoff, and renaming a roadmap heading can change which items a cutoff holds.

**The shape.** Five separate pieces: milestone IDs, admission credentials, a view of what a wait really depends on, a version check before restart or roll, and a documentation shelf test.

**Cost.** Milestone headings used by a cutoff need one extra line. An older loop repair whose origin was never recorded is held until the loop files it again or an operator marks it express.

**Start at [Section 2](#2-admission-credentials-d-tam2-d-tam3)**, which removes the bypass.

**Needs your ruling:** None. Every decision here is a designer's decision that the owner may overturn.

**Reads with:** [the roadmap](../roadmap.md) and [the recovery plan](../tasks/recovery-plan.md) (Pillar 3, the source of this work), [Operating rulings](../reference/operating-rulings.md) (the owner's cutoff ruling), and [intake paths](./tillr-intake-paths.md) (the recorded source of each item).

**Terms:**

- **Cutoff:** the boundary set with `tillr-drain cutoff --stop-after <item|rank|milestone>`. Ordinary work past it is held from dispatch.
- **Intake source:** the stored `items.intake_source` value naming how an item entered tillr, defined in [intake paths, Section 4](./tillr-intake-paths.md#4-one-field-records-the-door).
- **Repair kind** *(coined here)*: a stored value, written only by the loop, saying which sort of repair an item is. It is not the intake source, which says only that the loop filed the item.
- **Milestone ID** *(coined here)*: a permanent name for a milestone, written in the roadmap file. It is not the heading text and not the milestone's number.
- **Admission credential** *(coined here)*: a stored fact that lets an item run although it lies past the cutoff. It is not a login or a secret, and nobody types one in.
- **Root blocker** *(coined here)*: an item in a chain of waits that is itself unsatisfied and waits on no other unsatisfied item.
- **Split leaf** *(coined here)*: a root blocker that is a part of a split item.

---

## 1. Milestone identity (`D-TAM1`)

**Today.** Roadmap sync stores the text of the `##` heading on each item ([`sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go)). A cutoff stores that same text, and membership compares a number parsed from it ([`milestone.go`](../../tools/tillr-drain/readiness/milestone.go)). Renaming or renumbering a heading can therefore change what is held.

**The ID lives in the roadmap file,** on its own line directly under the heading:

```markdown
## Milestone 2: Reliable landing

<a id="ms-reliable-landing"></a>
```

The `ms-` prefix marks it as a milestone ID. Other anchors are not IDs: the roadmap already has an anchor beginning `milestone-2-` under Milestone 8.

**Rules:**

1. Sync stores the ID beside the heading text, and records each milestone's roadmap file, heading and position. Sync is the only writer, and rebuilds these records from Git.
2. A cutoff on a milestone stores the ID. The command accepts the ID or the heading.
3. An item belongs inside the cutoff when its milestone sits at or before the cutoff's milestone **in the same roadmap file**. Position decides order, not the number in the heading.
4. Renaming or renumbering a heading changes only the label people see. Moving a milestone does change the order, because that is what moving it means.
5. Prerequisites and split parts of an inside item stay inside, as they are today.

| Situation | What happens |
| :--- | :--- |
| Two milestones share an ID, in one roadmap or across configured roadmaps | Sync refuses and names both places. |
| A new cutoff names a heading with no ID | Refused, with the exact line to add. |
| A cutoff stored before this ships names a heading | It keeps working by heading and is reported as having no ID. The first sync that finds an ID under that heading stores it on the cutoff, once. |
| The cutoff's ID disappears from the roadmap | The last recorded position stays in force, and status reports the ID as missing. |
| An item was given a milestone as free text | It counts when the text matches exactly one milestone's ID or heading. Otherwise it is not a member. |

> [!NOTE]
> An item whose milestone is in a different roadmap file is not a member, even if both headings say "Milestone 2". It can still be inside as a prerequisite.

**Rejected:** an ID generated in the store, because the store is temporary and rebuilt from Git; a hash of the first name seen, because Git alone cannot reproduce it after a rename; the heading's automatic anchor, because it changes with the heading.

---

## 2. Admission credentials (`D-TAM2`, `D-TAM3`)

**Today.** `MilestoneCutoffHold` in [the planner](../../tools/tillr-drain/internal/planner/plan.go) admits any item whose ID starts with `fixer-` or `defect-`, or matches another list of repair names. This is the code the request calls `plan.go:3291–3332`. Similar name lists exist in [the check-in](../../tools/tillr/loops/verifier.go), [the status line](../../tools/tillr-view/statusline.go) and [the drain pass](../../tools/tillr-drain/drain/pass.go). They already differ: the drain pass does not count a milestone's prerequisites, and the status line ignores express for milestone cutoffs.

**The decision has two steps.**

1. **Is the item inside the cutoff?** It is when it is the named item, is ranked at or before an item or rank cutoff, or is a member under [Section 1](#1-milestone-identity-d-tam1). An inside item needs no credential.
2. **If not, does it hold a credential?** There are exactly two kinds:

| Credential | Stored evidence | Who creates the evidence |
| :--- | :--- | :--- |
| `repair` | `intake_source` is `generated` **and** the item has a known repair kind | Only the loop's own filing code |
| `express` | The item is marked express, and its rank is empty or at or before the cutoff's rank | An operator, as today |

Anything else is held.

**Why the source alone is not enough.** The loop also stores `generated` on work that is not a repair, such as a follow-up to owner comments on a design ([`comments.go`](../../tools/tillr-drain/drain/comments.go)). That is ordinary work, and a cutoff holds it today. Admitting everything marked `generated` would let it through.

**The repair kinds** are a closed list, stored in a new `items.repair_kind` column that is empty for all other work:

| Kind | Item names the loop uses today |
| :--- | :--- |
| `trunk-fixer` | `fixer-main-` |
| `defect` | `defect-` |
| `flaky-check` | `flaky-` |
| `slow-check` | `slow-check-` |
| `heavy-check` | `heavy-repair-` |
| `remote-sync` | `sync-remote-` |
| `disabled-test` | `repair-disabled-` |

The names are listed only to show which filing code gets which kind. Today's lists also hold `revert-main-` and `disable-main-`, which the code describes as IDs of landings, not of queued work. They get no kind. If the build finds code that still files an item under either name, that item needs a kind of its own.

**Rules:**

- **One function decides.** The planner, claim transaction, check-in, status line, drain pass and `tillr drain why` all call it. It returns inside, a credential kind with its evidence, or held with a reason.
- **An item ID is never evidence.** This includes values derived from an ID: `effectiveItemIntakeSource` in the planner and the fallback in [`intakemeta.go`](../../tools/tillr-item/intakemeta/intakemeta.go) may still label an item for display, but cannot admit it.
- **The kind is written once, by the filing code,** in the transaction that creates the item. It is passed beside the record, not inside it. `tillr item apply` refuses a record that claims a kind the item does not already have, as it does for a reserved source ([`apply.go`](../../tools/tillr-item/item/apply.go)).
- **A missing or unknown value grants nothing.** Past the cutoff, the item is held as ordinary work. The reason says which of the source or kind is missing, or quotes the unknown value. It does not become an error, and no defect is filed for it.
- **A credential is recomputed at each decision.** It has no expiry and is not stored separately, so it cannot disagree with the item.
- **A credential covers the cutoff only.** Dependencies, question holds, quarantine and every other hold still apply.

**Real repairs keep running (`D-TAM3`).** The owner's 2026-12-03 ruling says fixers and defects "continue through normally" past a cutoff ([Operating rulings, Section 3.1](../reference/operating-rulings.md)). This design keeps that result and changes only how a repair is recognized. The build must therefore, in the same change:

- pass the right kind from every place the loop files a repair. The filing calls read for this design already store `generated`. The code that files `flaky-` items was not traced, so the build must confirm that one;
- give existing unfinished repairs a kind **once, at upgrade**. An item qualifies only when its stored source is `generated` and its `item.add` event shows that the loop or sync filed it. Its name then selects the kind, because the loop chose that name;
- let the loop record the kind on an existing item that has none when it next reports the same repair. It never replaces a kind already set. Until then, an operator can mark the item express.

`IsReleaseStabilizationItem` tests the same names, so the kinds replace it in the cutoff decision too.

> [!WARNING]
> Never give an item a kind from its name alone. Anyone can choose a name, so that would turn the bypass into a stored one.

**Not the same filter.** The drain's README also describes intake sources for `dispatch-scope`. That setting limits which kinds of work run at all. It is separate from the cutoff and does not change.

**Rejected:** a credential field that callers fill in, because any caller could then claim to be a repair; keeping `defect-` as a fallback, because that is the bypass being removed.

---

## 3. Root blockers and split leaves (`D-TAM4`)

**The problem.** A wait often names only the next item in a chain. In [the graph plan](./tillr-graph-is-the-path-plan.md), task `gp9` waits on `gp5`, which was written to wait on `gp4`. Someone looking at `gp9` needs the item at the end of the chain. The request calls this a "gp5-style wait": a wait on an item that has a chain of its own.

`tillr drain why <id>` gains the list of root blockers, in its text and in its `--json` output. For each one it shows the item, its state, its hold reason if it is held, who or what moves it next, and the path from the item asked about.

**How the list is found:**

1. Start at the item and follow every unsatisfied `blocked_by` edge. Ignore `derived_from`, which records history and blocks nothing.
2. At a split item, continue into its unsatisfied required parts, including parts that were split again. Optional parts do not block, so they are not listed.
3. An item with no further unsatisfied blocker is a root blocker. If it is a split part, label it a split leaf. The unsplit parent is never listed in its place.

| Case | Result |
| :--- | :--- |
| Nothing blocks the item | An empty list |
| Two paths reach the same root | Listed once, with the shortest path; ties go to the path that sorts first by item ID |
| The chain loops | The loop is reported with its members. Other roots are still listed. |
| A blocker closed without satisfying the wait | It is a root, shown with its closed state |
| An edge names an item that does not exist | It is a root, shown as missing |

The calculation is a pure function over one snapshot of items, edges and splits. It writes nothing and does not affect dispatch.

---

## 4. Policy version check (`D-TAM5`)

The roadmap assigns this check to Milestone 4: restart and roll compare the running and replacement policy versions and refuse a mismatch.

- **Compare a format version, not the policy's hash.** The hash that `tillr drain config` prints changes with every policy edit, so comparing it would refuse normal restarts. The **policy format version** *(coined here)* is a whole number that goes up only when an older program could misread the stored policy.
- **The running loop records its version** in the store when it starts. Only the loop writes it.
- **The replacement program states the range it can read,** lowest to highest. A recorded version outside that range is a mismatch. The range is what lets an upgrade through.
- **Nothing recorded means version 1,** the format in use when this ships.
- **The check runs before anything stops or is installed,** beside the checks in [restart build verification](./keep-restart-build-verification.md). On a mismatch, or if either value cannot be read, the command refuses, names both values, and leaves the running loop untouched.

Restart and roll use the same function. The three parts below settle where the version is kept, how the range is stated, and what counts as unreadable.

### Where the version is kept (`D-TAM7`)

The version is one row in the store's existing `meta` table: key `policy.format_version`, value a whole number written in decimal. `meta` is a key and value table, so a new key needs no new table or column, and `store.SchemaVersion` stays at 10. The [older-schema rules](./restart-older-schema-compatibility.md) are therefore not involved.

The loop writes the row in the same transaction as its `drain.build-started` event, in `publishDrainBuild` ([`restart.go`](../../tools/tillr-drain/drain/restart.go)). That code runs on a cold start and after an in-place restart, once any store migration is done. If the write fails, the loop does not start, as for the event today.

The version and the lowest version a program can read are two constants in the drain's `policy` package, next to the code that decodes the policy. Both are 1 when this ships.

**Rejected:** a new table or column, because one number does not justify a schema upgrade; a file beside the store, because it could disagree with the store it describes.

### How the range is stated and compared (`D-TAM8`)

The replacement program makes the comparison itself, inside `tillr-drain loop --check`. It holds its own range and can already read the store, so no other program has to parse a range. `--check` reads the recorded version right after it checks the store's schema version.

- **In range:** `--check` carries on, and prints the recorded version and its range as one line on standard error. The `--json` record on standard output does not change, so the files under `tools/tillr-drain/contract/loop-check/` stay as they are.
- **Out of range or unreadable:** `--check` exits 3 (`record.ExitIncompatible`), as it does for a store with a newer schema. The message gives the recorded version and the range.

Every path to a new loop must run that check on the new program first:

| Command | Where the check runs | What this work adds |
| :--- | :--- | :--- |
| `tillr-drain restart` | The running loop checks the candidate before replacing itself, and answers `refused` on failure. | Nothing |
| `tillr-drain keep --restart`, source checkout | `just tillr-build` checks the staged program before the first rename. | Nothing |
| `tillr-drain keep --restart`, no build step | Nowhere today. | When a loop is running, run the installed program's loop check, with the arguments the new keeper will use, before stopping the keeper. A failure refuses the restart. |
| `just tillr-roll` | `CheckLoopCompatibility` checks the staged program before anything is installed. | Nothing |

A failed roll with exit 3 already raises the `store-roll-blocked` alarm for the operator. A policy mismatch uses that alarm too, and its detail line names the versions.

`tillr-view restart` replaces only the observatory, so it is not checked. A loop started by hand, or by the keeper after an exit, is not a restart or a roll. It is not refused, and it records its own version.

> [!WARNING]
> A program built before this check ships cannot compare versions. The change that first raises the version above 1 must therefore also raise `store.SchemaVersion`, because those older programs already refuse a store with a newer schema.

**Rejected:** a separate flag or subcommand, because each caller would have to run and parse it as well as `--check`; a comparison written in each caller, because restart and roll could then disagree.

### Absent and unreadable (`D-TAM9`)

`Store.Meta` ([`open.go`](../../tools/tillr/store/open.go)) already tells a missing row from a failed read: it returns nil for the first and an error for the second.

| What the read finds | Result |
| :--- | :--- |
| No row | Version 1. A loop built before this check is running, or no loop has started on this store. |
| A whole number, 1 or higher | That version is compared with the range. |
| Any other value, including empty, zero or negative | Refused. The message quotes the value. |
| The read fails | Refused. The message gives the error. |

A missing row is never an error, because the first upgrade to a program with this check must be able to pass it.

**Rejected:** having the store migration write the row, because the migration is not the running loop and cannot know which policy format that loop uses.

---

## 5. Docs Wave 2 (`D-TAM6`)

"Docs Wave 2" appears in the roadmap and the recovery plan without a file list. The recovery plan's test for it is that the shelf "has no stale/duplicate shelf entries under its audit test".

This design takes its scope to be the inventory in [the graduation design](./built-design-doc-graduation-scope.md#1-inventory-on-8391ab84). The moves and deletions stay with that design's own slices and graduation items. What remains here is **the audit test**, which fails when:

- a file under `docs/design/` is at `GRADUATED` or `SUPERSEDED` (stale); or
- two files under `docs/design/` have the same title (duplicate).

A `BUILT` design waiting to graduate is not stale. A design and its companion plan are not duplicates unless their titles match. The test names every offending file.

Entries that already fail on the day the test lands go in an explicit list inside the test. The test also fails when a listed entry no longer offends, so the list can only shrink. Cleanup is complete when the list is empty.

---

## 6. Build slices and tests

Each slice lands alone, with its tests in the same commit.

| Slice | After | Tests must show |
| :--- | :--- | :--- |
| Typed admission | none | A `defect-` item filed through `tillr item apply` is held past a cutoff, and so is one with an empty or unknown source or kind. An owner-comment follow-up is held. A defect filed by the loop is admitted. Every repair filer stores its kind. The upgrade gives no kind on a name alone. All readers give the same answer for the same item. |
| Milestone identity | Typed admission, which edits the same code | Renaming and renumbering a cutoff's milestone leaves the held set unchanged. Each row of the [Section 1](#1-milestone-identity-d-tam1) table behaves as written. |
| Root blockers | none | A chain several steps deep, a nested split, a shared root, a loop, a closed blocker and a missing item each give the [Section 3](#3-root-blockers-and-split-leaves-d-tam4) result. |
| Docs Wave 2 audit | none | A stale entry, a duplicate and an outdated list entry each fail the test. |
| Policy version check | none | Restart and roll both proceed in range, and both refuse out of range with the old loop still running. A changed policy hash with the same format version is not refused. Restart here means `tillr-drain restart` and both forms of `keep --restart` in [Section 4](#4-policy-version-check-d-tam5). Each row of the [absent and unreadable table](#absent-and-unreadable-d-tam9) gives its result. A starting loop records its version. |

The first four complete the Milestone 2 work. The policy version check belongs to Milestone 4 and does not hold them up.

**Not covered:** dispatch order, how a cutoff is chosen, the `dispatch-scope` filter, and the remaining ID-prefix readers outside the cutoff, which belong to task `in3` of [the intake plan](./tillr-intake-paths-plan.md).

---

## Decision Ledger

Every row is a **designer's decision (from an operator request); the owner may overturn it.** None is an owner ruling.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TAM1"></a>`D-TAM1` | A milestone's identity is an `ms-` anchor in the roadmap file. Order comes from position in that file. | 2026-12-25 | [Section 1](#1-milestone-identity-d-tam1) | No |
| <a id="D-TAM2"></a>`D-TAM2` | Only two credentials pass a cutoff, `repair` and `express`. Both are derived from stored facts by one shared function. A repair needs a stored repair kind as well as the source `generated`, because the loop files other work under that source. An item ID is never evidence. **Rejected:** `generated` alone. | 2026-12-25 | [Section 2](#2-admission-credentials-d-tam2-d-tam3) | No |
| <a id="D-TAM3"></a>`D-TAM3` | Real loop repairs keep passing, as the owner ruled on 2026-12-03, because every repair filer stores a repair kind, and unfinished repairs the loop is recorded as having filed get one at upgrade. | 2026-12-25 | [Section 2](#2-admission-credentials-d-tam2-d-tam3) | No |
| <a id="D-TAM4"></a>`D-TAM4` | `tillr drain why <id>` lists root blockers and split leaves with their paths. | 2026-12-25 | [Section 3](#3-root-blockers-and-split-leaves-d-tam4) | No |
| <a id="D-TAM5"></a>`D-TAM5` | Restart and roll compare a policy format version against the range the replacement can read, before anything stops. | 2026-12-25 | [Section 4](#4-policy-version-check-d-tam5) | No |
| <a id="D-TAM7"></a>`D-TAM7` | The running loop records the version in the `meta` row `policy.format_version`, in the transaction that records its build. The store schema version does not change. **Rejected:** a new table or column; a file beside the store. | 2026-12-26 | [Section 4](#where-the-version-is-kept-d-tam7) | No |
| <a id="D-TAM8"></a>`D-TAM8` | The replacement compares the recorded version with its own range inside `tillr-drain loop --check`, and exits 3 on a mismatch. `keep --restart` without a build step gains that check when a loop is running. The change that first raises the version above 1 also raises the store schema version. **Rejected:** a separate flag or subcommand; a comparison in each caller. | 2026-12-26 | [Section 4](#how-the-range-is-stated-and-compared-d-tam8) | No |
| <a id="D-TAM9"></a>`D-TAM9` | A missing row means version 1. A failed read, or a value that is not a whole number of 1 or more, refuses. **Rejected:** a row written by the store migration. | 2026-12-26 | [Section 4](#absent-and-unreadable-d-tam9) | No |
| <a id="D-TAM6"></a>`D-TAM6` | Docs Wave 2 is the graduation design's inventory. This work adds only the audit test. | 2026-12-25 | [Section 5](#5-docs-wave-2-d-tam6) | No |
