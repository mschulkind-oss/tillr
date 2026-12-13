---
title: "Seat skills, judge blinding, and the Git landing flow"
status: in-review
stage: DESIGN
next: "Rule OQ-SS1, OQ-SS2, and OQ-SS3"
tags: [skills, compliance, landing, review, tillr]
---

# Seat skills, judge blinding, and the Git landing flow

**Status:** 2026-12-11. Proposal only, nothing built yet. Evidence verified at commit `95055e528`.

> **In short.** `tillr` should resolve configurable required skills per seat in one place and inject them into each seat's static briefing prefix, so workers and judges follow the same full rules without backend-specific allowlists or silent misses.

**Why it matters.** Today `run-pi` strips skills and hardcodes a three-file design list that omits `prose-style`, while the compliance judge runs off six paraphrased sentences instead of the real skills. Across one overnight drain, 20+ design docs passed review with em-dashes and missing open-question walkthroughs.

**The shape.** Two config layers (repository `.tillr.toml` plus user config), one skill resolver in `tillr-drain`, a static briefing prefix per seat, visible judge-round reporting in `tillr-view` and `tillr-watch`, and an opt-in unblinded calibration loop to audit judge decisions.

**Start at** [How skills flow today](#how-skills-flow-today-and-where-they-break) and [Proposed skill flow](#proposed-skill-flow-configurable-static-prefix).

**Needs your ruling:** [OQ-SS1](#OQ-SS1), [OQ-SS2](#OQ-SS2), [OQ-SS3](#OQ-SS3).

**Reads with:** [`seat-skills-and-landing-flow-plan.md`](./seat-skills-and-landing-flow-plan.md) (companion plan seed, incomplete while open questions remain), [`tillr-design-document-check.md`](./tillr-design-document-check.md) (existing compliance officer design), [`composable-audit-loops.md`](./composable-audit-loops.md) (built-in periodic audit loop format), [`precomputed-context-and-incremental-digests.md`](./precomputed-context-and-incremental-digests.md) (inline precomputed context bundles).

---

## End-to-end Git landing flow

Every queued item moves through one isolated Git worktree, a deterministic test gate, parallel read-only judges, and a three-way squash merge onto `main`:

```mermaid
flowchart TD
    S["1. Stage worktree at trunk base_sha"] --> W["2. Worker edits & commits head_sha"]
    W --> G["3. Deterministic gate (tillr-gate)<br/>Binds verdict to (base_sha, head_sha tree)"]
    G -->|pass| J["4. Post-gate judges in parallel<br/>(landing, compliance, plan, audit)"]
    G -->|fail| W
    J -->|all pass| L["5. Squash merge onto main (tillr-land)<br/>Three-way merge + push + roll"]
    J -->|objections| R{"Same objection<br/>repeated?"}
    R -->|no| W
    R -->|yes| H["Stop for owner review"]
```

1. **Stage worktree:** `tillr-drain` checks out an isolated item worktree at `base_sha` on `main`.
2. **Worker edit and commit:** The assigned seat (`build` or `design`) makes changes, runs targeted checks, and commits `head_sha` (offering the commit via `land` or ending with `RESULT: done`).
3. **Deterministic gate:** `tillr-gate` runs fast affected checks (`base_sha..head_sha`) and binds its verdict to `(base_sha, head_sha^{tree})`.
4. **Post-gate judges:** Read-only judges inspect the candidate in parallel without modifying the worktree. If any judge objects, its findings return to the worker's session; an identical repeated objection stops the item for the owner.
5. **Squash merge and roll:** Once all applicable judges pass, `tillr-land` replays `base_sha..head_sha` onto current `main` with a three-way merge, stamps the landing identity, pushes, and triggers any binary or pack roll.

---

## Who sees what, and who is blinded to what

Each seat has a strict boundary so judges cannot edit code, rewrite designs, or object from personal taste:

| Seat | Tools allowed | Inputs seen | Blinding boundary |
| :--- | :--- | :--- | :--- |
| `build` worker | Full repo read/write, shell, targeted tests | Item text, criteria, brief, worktree files, objection returns | Does not run full-repo heavy suites; does not merge to `main` |
| `design` worker | Full repo read/write, `vantage-check`, shell | Item text, design/plan docs, brief, objection returns | Does not implement code changes; stops at open owner questions |
| `landing` judge | Read-only repo tools | `base..head` diff, item criteria, commit message, passed checks, fact-check preflight | Cannot edit files; cannot demand tests on exempt prose/config/pack paths |
| `compliance` judge | Read-only repo tools | Matched rulebook policies, full file content + diff of covered files, fact-check preflight | Cannot edit files; cannot object from taste or propose rewrites; must quote rule + offending line |
| `plan` judge | Read-only repo tools | Companion plan text, topic design doc, open question IDs, fact-check preflight | Only checks coverage, task order, question holds, verify commands, and testability; cannot critique design or wording |
| `audit` judge | Read-only repo tools | Live design doc text, depended-on ledgers, fact-check preflight | Only checks falsifiable tree facts and ledger contradictions; cannot critique trade-offs, structure, or wording |

---

## How skills flow today (and where they break)

Right now, skill loading is split across shell adapters and hardcoded rule summaries:

```mermaid
flowchart LR
    PI["run-pi (writer)"] -->|"--no-skills + 3-file allowlist"| D1["design-run only:<br/>design-doc, vantage-docs, tillr-designs<br/>(missing prose-style)"]
    AGY["run-agy / run-claude"] -->|"ambient skills left on"| D2["Agent sees skill index,<br/>but brief never requires loading them"]
    COMP["compliance judge"] -->|"design-document-style.toml"| D3["6 paraphrased sentences<br/>(no OQ walkthrough, no em-dash rule)"]
```

This split causes four failures:

1. **`pi` fences out `prose-style` and non-design skills:** `run-pi` passes `--no-skills` and only re-adds `design-doc`, `vantage-docs`, and `tillr-designs` when `design_run` is set.
2. **Other backends have no enforcement:** `run-agy` and `run-claude` leave ambient skills visible, but nothing in the staged brief requires a seat to follow them.
3. **Compliance judges enforce a stale summary:** `design-document-style.toml` lists six short rules and forbids objecting without quoting one, so judges silently pass em-dashes and missing walkthroughs.
4. **Prose compliance findings get downgraded:** Even when a compliance judge flags a prose violation, post-gate routing can downgrade prose-only objections to advisory.

---

## Proposed skill flow (configurable static prefix)

Move skill resolution out of backend shell scripts into `tillr-drain` so every backend receives the exact same required skills in its prompt:

```mermaid
flowchart TD
    R[".tillr.toml<br/>[seats.&lt;name&gt;.skills]"] --> RES["Skill resolver in tillr-drain"]
    U["User config<br/>~/.config/tillr/skills.toml"] --> RES
    RES -->|"resolve SKILL.md from<br/>repo + user skill roots"| PRE["Static briefing prefix<br/>(identical across runs on same seat)"]
    PRE --> WK["Workers (design, build, ...)"]
    PRE --> CJ["Compliance judge<br/>(quotes full skill rules directly)"]
```

- **Two-layer config:** Repository `.tillr.toml` declares shared project skills per seat (for example, `tillr-prose-style`). User config declares owner-level skills per seat (such as `design-doc`, `vantage-docs`, `prose-style`) so personal skills never leak into shared repo files.
- **Additive merge, one precedence rule:** A seat's required skills are the union of repo config and user config, deduplicated by skill name. When the same skill name exists in multiple roots, the repository `.agents/skills/<name>/SKILL.md` wins over user skill directories (`~/.gemini/config/skills`, `~/.pi/agent/skills`, `~/.claude/skills`).
- **Static briefing prefix for cache sharing:** `tillr-drain` reads each required `SKILL.md` and places it in the static prefix of that seat's brief before any per-item or per-run text. Every run on the same seat shares the same prompt-cache prefix across `agy`, `pi`, and `claude`.
- **No skill fencing in `run-pi`:** Keep `pi`'s startup trim (`--no-extensions --no-context-files --no-prompt-templates`) for non-skill overhead, and stop fencing user-installed skills behind a hardcoded shell list.
- **Degenerate inputs and reload:** An empty skill list injects no skill section. Duplicate names collapse to the first resolved path. Config reloads at `tillr-drain loop` startup and on post-land settings reload.

---

## Preventing silent misses and hidden judge churn

A configuration feature that fails silently wastes whole overnight runs. Four checks keep both skill config and judge back-and-forth visible:

1. **Fail loud on bad config:** `tillr doctor` and `tillr-drain loop` startup validate every configured skill name against the skill roots and exit nonzero with the missing skill name and searched paths when a required skill cannot be resolved (subject to [OQ-SS1](#OQ-SS1)).
2. **Stamp resolved skills on every run:** Each staged `brief.md` header and run record logs the resolved skill names and content hashes, so inspecting a run shows immediately which skills the agent actually saw.
3. **Warn when review seats have no skills:** `tillr doctor` and loop startup emit a visible warning when `design` or `compliance` seats have zero configured skills.
4. **Surface judge rounds in `tillr-view` and `tillr-watch`:** Record each post-gate judge round (judge name, outcome, finding count, round number, token spend) so `tillr-view` displays live judge back-and-forth, and fire a `tillr-watch` alert whenever an item bounces through 2 or more objection rounds.

---

## Auditing the blindings (opt-in unblinded calibration loop)

Blinding keeps judges focused and cheap, but a blind spot can hide a real bug or cause needless rework. Workspaces in development mode can opt into a composable audit loop (`judge-calibration-audit`) built on the existing [`composable-audit-loops`](./composable-audit-loops.md) runner (`tillr-audit`):

```mermaid
flowchart LR
    S["Sample recent DAG judgments<br/>(passes & objections)"] --> SC["Cheap unblinded scouts<br/>(full repo + skills + transcripts)"]
    SC --> C["Compare against live<br/>blinded judge verdict"]
    C --> R["Report in tillr-view +<br/>file tuning tickets"]
```

- **Off by default, opt-in per workspace:** The calibration loop is disabled by default because it adds scout spend and sends tuning tickets back to `tillr`; it is meant for `tillr` development and owner-operated workspaces, not every downstream repo.
- **Global view, zero blinding:** Unlike live post-gate judges, calibration scouts can read the full repository, all installed skills, full run transcripts, and downstream landings to ask whether the blinded judge made the right call.
- **Three divergence classes:** Scouts report only concrete disagreements: **False pass** (blinding hid a real defect), **False objection** (blinding caused avoidable rework), and **Rule or skill drift** (judge enforced stale text).
- **Defaults and cost guard:** Runs every `24h` or `20` landings (whichever comes first), samples up to `10` recent judgments per cycle, uses the cheap scout seat, and stays read-only so it never blocks or reverts live landings. Tuning tickets go to the local queue or Flapboard.

---

## Non-goals

- Changing `tillr-land` merge mechanics, `git patch-id` rules, or landing identity checks.
- Per-model skill overrides (skills bind to seats, not models).
- Adding new post-gate judge seats or changing `plan` and `audit` judge scopes.
- Letting the calibration audit loop block or revert live landings (it reports and files tuning tickets only).
- Automatically installing missing skills from external sources.

---

## Open Questions

1. 💬 **OQ-SS1: Should a missing required skill block startup or warn and continue?**

   <!-- vantage: question id=OQ-SS1 leaning="A (Fail startup and doctor): a silent fallback recreates the exact blind spot we hit overnight." -->

   Sam adds `prose-style` to the `design` seat config and starts `tillr-drain loop` in a fresh container where user skills are not mounted yet. Today, missing skills in `run-pi` are silently skipped, so the loop runs all night producing docs that violate the skill. Stopping startup prevents wasted runs, while warning lets other seats keep moving.

   - **A. Fail startup and `tillr doctor`.** `tillr-drain loop` refuses to start and prints the missing skill name and searched directories; an operator fixes the mount or removes the skill from config before dispatching work.
   - **B. Warn at startup and skip the missing skill.** The loop starts and records an alarm in `tillr-watch`, while affected seats run without that skill's text.

   _Leaning:_ A (Fail startup and doctor): a silent fallback recreates the exact blind spot we hit overnight.

   **Answer:**
   > _(empty, fill in when decided)_

2. 💬 **OQ-SS2: Where should personal owner skill requirements live across repositories?**

   <!-- vantage: question id=OQ-SS2 leaning="A (Dedicated user config file): keeps personal skills out of git while applying across every repo." -->

   Sam uses personal writing and design skills across five repositories, including shared projects where other contributors do not install those skills. Putting personal skills into `.tillr.toml` breaks collaborators and pollutes git diffs, while putting them only in one checkout misses the other four repos.

   - **A. Dedicated user config file (`~/.config/tillr/skills.toml`).** Applies to every repository Sam runs `tillr-drain` on, with zero changes to tracked repository files.
   - **B. Uncommitted local override in each repo (`.tillr.local.toml`).** Keeps config beside `.tillr.toml` per repository, but Sam must repeat the same seat skill list in every clone.

   _Leaning:_ A (Dedicated user config file): keeps personal skills out of git while applying across every repo.

   **Answer:**
   > _(empty, fill in when decided)_

3. 💬 **OQ-SS3: Should prose and walkthrough findings from required skills block landing?**

   <!-- vantage: question id=OQ-SS3 leaning="A (Block landing): downgrading them to advisory is why 20+ docs landed with em-dashes." -->

   A `design` worker writes a doc with em-dashes and a broken open-question walkthrough, and the `compliance` judge objects with exact rule and line quotes from the injected skills. Today, `tillr-drain` downgrades prose-only compliance objections to advisory and lets the doc land anyway.

   - **A. Block landing and return to the writer.** Any compliance finding backed by a configured required skill returns to the writer's session to fix, stopping on an identical repeat.
   - **B. Keep prose-only findings advisory.** The doc lands on `main` with the finding logged as a warning, and someone cleans it up later.

   _Leaning:_ A (Block landing): downgrading them to advisory is why 20+ docs landed with em-dashes.

   **Answer:**
   > _(empty, fill in when decided)_
