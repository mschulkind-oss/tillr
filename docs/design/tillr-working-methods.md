---
title: "A working method one run finds reaches later runs before they hold on the same tool"
status: in-review
stage: DESIGN
updated: 2026-12-02
tags:
  - tillr
  - drain
  - run
  - brief
  - obstacle
  - design
summary: "Lets a run that solved an environment or tooling need record a compact working method on its ending call (`land` or `no_change`, or `WORKING-METHODS:` before `RESULT: done`), projects tracked methods from `config/tillr/working-methods.md` into `.tillr/state.db` alongside same-hour run-staged notes, injects bounded recipes into later briefs, checks `OBSTACLE: tooling` against unseen recorded methods before filing a `defect-*` hold, and retires stale notes deterministically."
next: "Build Tasks wm1 through wm3 in tillr-working-methods-plan.md (no open-question wait under OQ-PR8); rule OQ-WM1 (when a worker-found method goes live and how it promotes to the tracked file), OQ-WM2 (default cold-brief inclusion scope), and OQ-WM3 (what happens to a recorded method when an informed run still fails on it) to release Task wm4."
depends-on:
  - ./landing-principles.md
  - ./landing-principles.md#5-only-verdicts-charge
  - ./landing-principles.md#6-a-budget-escalates-it-does-not-loop
  - ./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report
  - ./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out
  - ./landing-principles.md#15-land-the-smallest-functional-change
  - ./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr
  - ../reference/authority-not-approval.md
  - ../reference/authority-not-approval.md#terms
  - ../reference/authority-not-approval.md#what-owner-only-is-for
  - ../reference/tillr-queue-persistence.md
  - ../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store
  - ../reference/tillr-store-contention.md
  - ./tillr-vocabulary.md#5-the-words
  - ./tillr-landing-call.md
  - ./tillr-worker-outside-work.md
  - ./tillr-outside-condition-holds.md
  - ./tillr-lane-env.md
  - ./tillr-per-step-question-holds.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../tillr/decision-provenance-review.md#6-how-this-stops-happening
  - ../tillr/decision-provenance-review.md#decision-ledger
vantage:
  status-chip: true
---

# A working method one run finds reaches later runs before they hold on the same tool

**Status:** 2026-12-02. Proposed; nothing of run-found working methods is built at `2127d3a570d1` (`rg -n 'working_methods|WorkingMethod|WORKING-METHODS' tools/` returns nothing on 2026-12-02; [`stage.go`](../../tools/tillr-drain/drain/stage.go), [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), and [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) render only the brief template, the item's words, same-item retry/preserved state, and [`config/tillr/plan-guidance.md`](../../config/tillr/plan-guidance.md) on `plan` nodes, while [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), and [`defect.go`](../../tools/tillr-drain/drain/defect.go) file `defect-*` and hold immediately on `OBSTACLE: tooling`). Every mechanism, file grammar, schema, size cap, obstacle check, retirement rule, and test contract below ([`D-WM1`](#D-WM1) through [`D-WM6`](#D-WM6) in the [Decision Ledger](#decision-ledger)) is recorded from an operator request as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Zero owner rulings are claimed here; [`OQ-WM1`](#OQ-WM1), [`OQ-WM2`](#OQ-WM2), and [`OQ-WM3`](#OQ-WM3) await the owner's ruling. Companion build plan: [`tillr-working-methods-plan.md`](./tillr-working-methods-plan.md) (Tasks `wm1`–`wm3` wait on no open question under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); Task `wm4` waits on [`OQ-WM1`](#OQ-WM1)–[`OQ-WM3`](#OQ-WM3)).

> **In short.** A run that finds a working command or environment recipe records a structured note on its ending call, `tillr-drain` bridges it in `.tillr/state.db` for same-hour runs while keeping durable state in a tracked Markdown file (`config/tillr/working-methods.md`), and `OBSTACLE: tooling` checks unseen recorded methods before filing a `defect-*` hold.

**Why it matters.** Observed on 2026-11-28 at 13:15 ET in a consumer repository: one worker held its item with `OBSTACLE: tooling` because a cold build could not reach the package index, while a sibling lane in the same hour had already found the supported offline install and landed five items with it — costing the hold, operator log archaeology across both runs, and roughly $4 for a wasted run.

**The shape.** One tracked repository file `config/tillr/working-methods.md` synced into `.tillr/state.db` alongside same-hour run-staged notes ([§2](#2-where-working-methods-live-and-who-may-write-one)), strict per-note and per-brief byte bounds ([§3](#3-keeping-notes-small-deduplicated-and-safe-to-render)), configurable brief selection ([§4](#4-which-later-briefs-include-a-recorded-method)), one pre-hold check ahead of `OBSTACLE: tooling` ([§5](#5-checking-obstacle-tooling-against-recorded-methods-before-holding)), and event-driven retirement with no timer ([§6](#6-retiring-wrong-or-stale-methods)).

**Cost.** Optional `working_methods` fields on ending adapters and footer extraction, four SQLite tables in `tools/tillr-item/item/`, one `// tillr-arch: layer=0` package `tools/tillr-drain/internal/workingmethods/` respecting [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go), `[working_methods]` settings in [`.tillr.toml`](../../.tillr.toml), and `tillr drain method` CLI faces. Zero extra model calls when no method is promoted to a tracked commit.

**Start at** [§2](#2-where-working-methods-live-and-who-may-write-one) for how tracked durability and same-hour sibling speed fit together, then [§5](#5-checking-obstacle-tooling-against-recorded-methods-before-holding) for the pre-hold check on `OBSTACLE: tooling`.

**Needs your ruling:** [`OQ-WM1`](#OQ-WM1), [`OQ-WM2`](#OQ-WM2), and [`OQ-WM3`](#OQ-WM3) (plus six designer's decisions [`D-WM1`](#D-WM1) to [`D-WM6`](#D-WM6) in the [Decision Ledger](#decision-ledger), which the owner may overturn).

**Reads with:** [implementation plan](./tillr-working-methods-plan.md) (Tasks `wm1`–`wm3` ready under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); `wm4` held on [`OQ-WM1`](#OQ-WM1)–[`OQ-WM3`](#OQ-WM3)), [queue persistence](../reference/tillr-queue-persistence.md) (what lives in Git versus `.tillr/state.db`), [worker outside work](./tillr-worker-outside-work.md) (sibling ending-call channel for filing separate defects), [outside condition holds](./tillr-outside-condition-holds.md) (holding items when a host resource is genuinely absent), [repository-declared lane environment variables](./tillr-lane-env.md) (trunk-declared `[lanes.env]` variables known ahead of time), [the landing call](./tillr-landing-call.md) (`land`, `no_change`, and `obstacle` answers), [landing principles](./landing-principles.md), and [authority, not approval](../reference/authority-not-approval.md).

**Words.** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, **store**, and **whale** (**operator**) keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words) and [authority, not approval](../reference/authority-not-approval.md#terms). Four terms are coined here:

- **Working method** *(coined here)*: a compact, structured operational recipe stating how to invoke a tool, install dependencies, build, or reach a local cache in the workspace when the naive command fails. It is not an architectural design decision, not an `outside_work` defect ticket ([`tillr-worker-outside-work.md`](./tillr-worker-outside-work.md)), and not an `outside_condition` wait ([`tillr-outside-condition-holds.md`](./tillr-outside-condition-holds.md)).
- **Method key** *(coined here)*: the canonical `1..64`-byte lowercase ASCII identifier (`^[a-z0-9][a-z0-9._/-]*$`, such as `pip/offline-wheelhouse`) naming one tool and environment need for deduplication, brief tracking, and retirement. It is not a commit SHA, an item ID, or a `<doc>#<OQ>` question anchor.
- **Tracked method** *(coined here)*: a working method committed in the repository's configured Markdown file (`config/tillr/working-methods.md` by default), written in lasting repository terms with zero item or run IDs and projected into `.tillr/state.db` by `tillr item sync`.
- **Run-staged method** *(coined here)*: a working method settled into `.tillr/state.db` by `tillr-drain` when a verified worker run finishes, available within the current store epoch before a tracked commit lands and surfaced as unpromoted until promoted to `config/tillr/working-methods.md` or retired.

---

## 1. The 2026-11-28 Observation, What Exists Today, and Non-Goals

### 1.1 The 2026-11-28 sibling-lane miss and what staging renders today

On 2026-11-28 at 13:15 ET in a consumer repository, a worker held its item on `OBSTACLE: tooling` because a cold build could not reach an external package index. In the same hour, a sibling lane had already discovered the repository's supported offline install command and landed five items with it. Neither worker could pass that recipe to the other:

1. **Worker briefs carry no cross-item operational findings.** `LaneStager.Stage` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) and `LaneStager.stagePlain` ([`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)) render [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) (or `[brief] template` in [`.tillr.toml`](../../.tillr.toml), such as [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md)), while `workflowNodeBrief` ([`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)) appends [`config/tillr/plan-guidance.md`](../../config/tillr/plan-guidance.md) only when `spec.Node.Seat == "plan"`. Store-backed context injected today is restricted to the same item (`preservedFacts` in [`preserved.go`](../../tools/tillr-drain/drain/preserved.go) and `itemGuidanceBrief` in [`retry_brief.go`](../../tools/tillr-drain/drain/retry_brief.go)), parent-to-child split gaps (`SplitGapsForSibling` in [`split.go`](../../tools/tillr-item/item/split.go)), or trunk check results (`Stage` in [`snapshot.go`](../../tools/tillr-drain/internal/evidencebrief/snapshot.go)).
2. **Workers cannot write tracked notes inside an ordinary item or write `.tillr/` directly.** Standard request criterion `c1` (`requestCriteria` in [`request.go`](../../tools/tillr-item/item/request.go)) and [Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change) forbid modifying unasked files such as [`AGENTS.md`](../../AGENTS.md) inside a build commit, and [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) plus lane shims forbid lane writes to `.tillr/`.
3. **`OBSTACLE: tooling` files a defect and holds unconditionally.** Both `routeObstacle` ([`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), for document-backed items) and `reportedBlock` -> `holdToolingDefect` ([`blocked.go`](../../tools/tillr-drain/drain/blocked.go) and [`defect.go`](../../tools/tillr-drain/drain/defect.go), for filed requests and workflow nodes) compute `DefectItemIDFor(command, paths)`, create or widen `defect-<hash>`, and hold the item behind `item:<defectID>` without checking whether a supported command already works.

### 1.2 Relation to outside work, condition holds, and tooling-defect items

| Mechanism | When it applies | What it produces | Why it does not solve the 2026-11-28 miss |
| :--- | :--- | :--- | :--- |
| **`OBSTACLE: tooling` defect** ([`defect.go`](../../tools/tillr-drain/drain/defect.go)) | A repository tool, script, or adapter is genuinely broken and needs a code change | Files `defect-<hash>` and holds the reporting item behind it | The offline install already worked; holding the item and filing a repair item wasted a run and stalled ready work |
| **Outside condition hold** ([`tillr-outside-condition-holds.md`](./tillr-outside-condition-holds.md)) | A host resource (such as local model weights) is absent everywhere until someone provides it | Holds waiting items under one `condition_key` until answered or probed | The wheelhouse was already on disk; workers needed the flags to use it, not a wait |
| **Declared lane environment** ([`tillr-lane-env.md`](./tillr-lane-env.md)) | A repository maintainer already knows static environment variables every lane needs and commits `[lanes.env]` in `.tillr.toml` | Exports declared variables into every `tillr-run` process and lists them in `{{FACTS}}` | Carries nothing a running worker discovers mid-epoch (such as CLI flags or an undocumented offline cache) before `.tillr.toml` is edited |
| **Worker outside work** ([`tillr-worker-outside-work.md`](./tillr-worker-outside-work.md)) | A finishing worker spots an unrelated bug in the codebase | Queues one ordinary follow-up item within `[outside_work]` caps | Queuing a follow-up item does not tell sibling lanes running *this hour* how to run `pip install` |
| **Working methods (this design)** | A run finds a working invocation or environment recipe for a non-obvious workspace constraint | Stores a keyed recipe, injects it into matching briefs, and answers unseen `OBSTACLE: tooling` reports in place | Bridges same-hour sibling runs in `.tillr/state.db` and persists lasting methods in `config/tillr/working-methods.md` |

### 1.3 Non-goals

- **Not a bypass for genuinely broken repository tools.** When a recorded method already exists in a worker's brief and the command still fails, `tillr-drain` escalates immediately to `defect-<hash>` rather than looping ([§5.2](#52-single-turn-obstacle-answer-versus-defect-escalation-d-wm4)).
- **Not a general scratchpad or architectural memory.** Design rulings belong in `docs/design/` ledgers and Evergreen references under `docs/reference/`; working methods hold only executable command/environment recipes (`<= 600` UTF-8 bytes each).
- **Not direct store or unasked Git mutation from a lane.** Workers emit structured output on their run ending; `tillr-drain` is the sole writer to `.tillr/state.db` and promotes tracked entries outside the reporting item's feature commit.

---

## 2. Where Working Methods Live and Who May Write One

*Designer's decisions ([`D-WM1`](#D-WM1) and [`D-WM2`](#D-WM2), from an operator request), bounded by owner open question [`OQ-WM1`](#OQ-WM1); the owner may overturn either.*

### 2.1 Tracked repository file paired with store projection (`D-WM1`)

Storing methods *only* in `.tillr/state.db` breaks the owner's rule that durable state lives in tracked files ([queue persistence](../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store)) and loses every method when a store is rebuilt on a clean machine. Storing methods *only* in a tracked file misses the 2026-11-28 failure mode unless sibling lanes wait for a separate documentation item to queue, gate, and land.

Pairing one tracked Markdown file with a store projection resolves both constraints cleanly:

1. **Durable source of truth in Git (`config/tillr/working-methods.md`):**
   - [`.tillr.toml`](../../.tillr.toml) accepts an optional `[working_methods]` table parsed in [`settings.go`](../../tools/tillr/settings/settings.go), defaulting `file = "config/tillr/working-methods.md"`. If the configured file does not exist on the trunk (including on day one when this feature ships), `tillr item sync` treats the tracked set as empty without error.
   - Each entry in `config/tillr/working-methods.md` is a level-3 Markdown section carrying zero item IDs, run IDs, or ephemeral queue state ([`OQ-PR1`](../tillr/decision-provenance-review.md#decision-ledger)):

     ```markdown
     ### pip/offline-wheelhouse: Install Python packages from the local wheelhouse without network access

     - **Commands:** `pip install`, `uv pip install`
     - **Paths:** `pyproject.toml`, `requirements.txt`, `python/`
     - **Symptom:** `Temporary failure in name resolution`
     - **Retire when:** `.justfile` wraps `pip install` with `--find-links` by default.
     - **Recipe:**
         pip install --no-index --find-links /opt/wheelhouse -r requirements.txt
     ```

   - Whenever `tillr item sync` runs (at loop startup, whenever `refs/heads/main` advances in [`sync.go`](../../tools/tillr-drain/drain/sync.go), and on hand `tillr item sync`), it parses `config/tillr/working-methods.md` and reconciles `origin = 'tracked'` rows in `.tillr/state.db` (`content_hash = sha256(canonical_entry)`), so `LaneStager` reads SQLite without reparsing Markdown on every dispatch.
2. **Epoch staging and provenance tables in `.tillr/state.db` (`tools/tillr-item/item/working_methods.go`):**
   - `working_methods(method_key PRIMARY KEY, origin, state, summary, commands_json, paths_json, symptom, recipe, retire_when, content_hash, verified_sha, retired_reason, created_at, updated_at)` holds the active projection (`origin IN ('tracked', 'run-staged')`, `state IN ('active', 'candidate', 'suspect', 'retired')`).
   - `working_method_reports(report_id PRIMARY KEY, method_key, source_item_id, source_run_id, landed_sha, entry_hash, disposition, created_at)` keeps private `(source_item_id, source_run_id)` provenance in `.tillr/state.db` (`UNIQUE(source_run_id, entry_hash)`), matching [`D-RS5` in queue persistence](../reference/tillr-queue-persistence.md#what-stays-private-d-rs5) so run IDs remain auditable locally without ever touching Git history.
   - `working_method_deliveries(run_id, item_id, method_key, content_hash, delivery_kind, delivered_at, PRIMARY KEY (run_id, method_key, content_hash))` records exact method versions delivered at stage time (`'staged-brief'`) or via obstacle turn-around (`'obstacle-answer'`).
   - `working_method_failures(failure_id PRIMARY KEY, method_key, content_hash, item_id, run_id, command, evidence, created_at)` records runs that still hit `OBSTACLE: tooling` after receiving `(method_key, content_hash)`.
   - Unpromoted `run-staged` rows are counted in `tillr view status` and Observatory (`unshared_working_methods`, [Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)) so store-only methods never hide silently.

### 2.2 Who may write a method and when it becomes live (`D-WM2`)

Three actors can originate a working method, and **only `tillr-drain` or an explicit CLI/Git edit writes state**:

1. **Owner or operator in Git:** Committing an entry to `config/tillr/working-methods.md` makes it `origin = 'tracked'`, `state = 'active'` on the next `tillr item sync`. When both a `run-staged` row and a `tracked` entry share `method_key`, the `tracked` version wins unconditionally and absorbs the `run-staged` row.
2. **Operator or owner CLI (`tillr drain method record|promote`):** `tillr drain method record` validates and inserts a method (or writes `config/tillr/working-methods.md` with `--tracked`); `tillr drain method promote <method_key>` writes a `run-staged` method's lasting Markdown section into `config/tillr/working-methods.md` (stripping all run/item provenance).
3. **Finishing worker runs (`land`, `no_change`, or `RESULT: done` footer):**
   - Suspending ending tools (`land` in [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go), and `no_change` in [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts)) accept an optional `working_methods?: WorkingMethodEntry[]` array, validated pre-park and persisted in `landing-offer.json`.
   - Footer runs (`EndingFooter`) accept an optional `WORKING-METHODS:` JSON array block immediately above `RESULT: done` (extracted in [`report.go`](../../tools/tillr-run/extract/report.go); malformed footer JSON logs `item.working-method-malformed` without failing a valid candidate, matching [`tillr-worker-outside-work.md` §2.2](./tillr-worker-outside-work.md#22-symmetric-transport-across-suspending-ending-tools-and-footer-harnesses)).
   - **Proof-of-work gate before settlement:** Unlike `outside_work` (which can be recorded as soon as an offer arrives), `tillr-drain` (`tools/tillr-drain/internal/workingmethods/`, `// tillr-arch: layer=0`, bridged via `<= 10`-line wrappers in `tools/tillr-drain/drain/working_methods_bridge.go` with zero new fields or mutexes on `struct Loop`) settles a worker's `working_methods` into `working_methods` **only after the run's candidate passes verification and the gate and lands on the trunk** (or `no_change` passes verification). A note emitted by a run whose candidate fails the gate, escapes its fence, or ends `RESULT: blocked` is never activated: landing is the mechanical proof that the worker's build/test method actually worked.
   - Whether a landed worker's note enters `state = 'active'` immediately (and auto-queues tracked promotion) or waits as `state = 'candidate'` until operator/owner promotion touches repository and spend authority ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)), so [`OQ-WM1`](#OQ-WM1) leaves that choice to the owner.

---

## 3. Keeping Notes Small, Deduplicated, and Safe to Render

*Designer's decision ([`D-WM3`](#D-WM3), from an operator request); the owner may overturn this.*

Without hard bounds at write time and stage time, run-discovered notes decay into verbose war stories that bloat every brief. Five deterministic rules keep them compact without wall-clock expiry:

1. **Strict per-entry size and hygiene bounds (`ValidateEntry`):**
   - `method_key`: required, `1..64` ASCII bytes matching `^[a-z0-9][a-z0-9._/-]*$`.
   - `summary`: required single line, `1..120` UTF-8 bytes, no `\r` or `\n`.
   - `commands`: required `1..8` entries, `1..80` UTF-8 bytes each after whitespace collapse (for example, `"pip install"`).
   - `paths`: optional `0..16` cleaned repo-relative path prefixes (no leading `/`, no `..`; empty means repository-wide).
   - `symptom`: optional single line, `1..160` UTF-8 bytes naming the error text the method resolves.
   - `recipe`: required `1..600` UTF-8 bytes and at most `8` lines (`\n`-split), stating only the command/environment invocation and a one-sentence condition.
   - `retire_when`: required single line, `1..200` UTF-8 bytes naming what makes the note obsolete.
   - **Forbidden tokens:** entries matching item IDs (`\bitem-[a-z0-9-]+\b`), run IDs (`\brun-[a-z0-9-]+\b`), or durable scratch paths are rejected pre-park on suspending tools (returning a synchronous local tool error so the worker rewrites the note in repository terms) and skipped with `item.working-method-malformed` on footers.
   - **Per-run cap:** at most `3` entries per ending call (`MaxWorkingMethodsPerRun = 3`).
2. **Key and recipe deduplication (`BEGIN IMMEDIATE` `store.WriteTx`):**
   - If an incoming entry matches an existing non-retired `method_key`, or has identical normalized `(commands, recipe)` to an active row, `RecordWorkingMethods` does **not** create a second note: it appends a `working_method_reports` row (`disposition = 'corroborated'`) and updates `verified_sha` on the existing row. If a landed run supplies an updated `recipe` for an existing `run-staged` `method_key`, it updates that key in place (`content_hash` advances); it never overwrites a `tracked` row in SQLite without a commit to `config/tillr/working-methods.md`.
3. **Total brief budget (`MaxBriefMethodsBytes = 2048` bytes / `2 KiB`):**
   - Active methods selected for a brief are ordered deterministically: path-overlapping `tracked` methods first, repository-wide `tracked` methods second, path-overlapping `run-staged` methods third, and repository-wide `run-staged` methods fourth (ties broken by `method_key ASC`).
   - Full recipes render until adding the next entry would push the `### Recorded working methods` subsection past `2048` UTF-8 bytes. Any remaining selected methods render as one-line index bullets (`- <method_key>: <summary>`) rather than being silently dropped, and `tillr-drain` emits `drain.working-methods-over-budget` so the set can be compacted or retired ([Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)).
4. **Template placeholder and preflight safety:**
   - Every rendered method block is formatted with `quoteBriefLines` ([`retry_brief.go`](../../tools/tillr-drain/drain/retry_brief.go)) and counted by `braceLiteralCount` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) when writing `brace-literals`, so recipes containing shell `{{...}}` syntax or `#` comments cannot spoof top-level brief headings or fail [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh).

---

## 4. Which Later Briefs Include a Recorded Method

*Designer's decision on selection mechanics ([`D-WM3`](#D-WM3)), with default cold-brief scope left to the owner in [`OQ-WM2`](#OQ-WM2).*

The request names three candidate scopes for which later briefs receive a recorded method. Each trades cold-brief tokens against whether an unrelated item still pays a failed build turn first:

| Candidate scope | Cold-brief cost | Same-parent sibling items | Unrelated items hitting the same environment need (the 2026-11-28 case) |
| :--- | :--- | :--- | :--- |
| **1. Every later brief** (filtered by `paths` overlap when the note declares `paths`; repository-wide when `paths` is empty) | `0..2 KiB` (`~50–350` tokens when active notes exist; `0` bytes when none exist) | Included at cold stage before any failed command | **Included at cold stage** — worker runs the offline install on try one with zero obstacle round-trip |
| **2. Same-parent briefs only** (sharing `design_doc`, companion plan, `item_splits` parent, or `item_followups.source_item_id`), plus obstacle match | `0` bytes on unrelated items; `<= 2 KiB` on sibling slices | Included at cold stage | **Missed at cold stage** whenever the two lanes work independent requests or designs; caught only if `OBSTACLE: tooling` checks recorded methods ([§5](#5-checking-obstacle-tooling-against-recorded-methods-before-holding)) |
| **3. Obstacle-chosen briefs only** (injected only after a run reports a matching `OBSTACLE: tooling` or retry) | `0` bytes on every cold brief | Pays one failed build attempt + obstacle round-trip per item | Pays one failed build attempt + obstacle round-trip (`ANSWER: obstacle-answer` or continuation run), avoiding the hold but not the failed turn |

### Pure selection and delivery tracking

`workingmethods.SelectForStage(methods []Method, ctx StageContext, scope ScopeMode)` is a pure function called by `LaneStager.Stage` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) and `LaneStager.stagePlain` ([`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)) before rendering `{{METHOD}}`:

- **Pinned obstacle/continuation methods always appear first:** Any `method_key` already recorded in `working_method_deliveries` with `delivery_kind = 'obstacle-answer'` for any prior run of `ctx.ItemID` is included unconditionally on retry/continuation briefs of `ctx.ItemID`, regardless of `scope`.
- **Cold-stage filter (`scope` from `[working_methods] brief_scope`, governed by [`OQ-WM2`](#OQ-WM2)):**
  - `"all"` (Scope 1): selects active methods whose `paths` is empty or overlaps `ctx.EffectiveFence` (or `ctx.TaskPaths` extracted from request words/title).
  - `"same-parent"` (Scope 2): selects active methods where `ctx.ItemID` shares `design_doc`, companion plan stem, `item_splits` lineage, or `item_followups.source_item_id` with any `working_method_reports.source_item_id` on that method (plus all `origin = 'tracked'` methods whose `paths` match).
  - `"obstacle-only"` (Scope 3): selects no unpinned methods at cold dispatch; methods enter only when `OBSTACLE: tooling` matches ([§5](#5-checking-obstacle-tooling-against-recorded-methods-before-holding)).
- **Delivery receipt:** After writing `brief.md`, staging records `(run_id, item_id, method_key, content_hash, 'staged-brief')` in `working_method_deliveries` for every method rendered in full (not truncated to a one-line overflow summary), so obstacle routing knows with byte-level precision whether the worker already had the full recipe.

---

## 5. Checking `OBSTACLE: tooling` Against Recorded Methods Before Holding

*Designer's decision ([`D-WM4`](#D-WM4), from an operator request), bounded by owner open question [`OQ-WM3`](#OQ-WM3); the owner may overturn this.*

### 5.1 One check ahead of both obstacle routes

Today, `OBSTACLE: tooling` splits across two code paths: document-backed items take `routeObstacle` (`case ObstacleTooling:` in [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)), whereas filed requests (`requestWordsFor != nil`) return `false` from `routeObstacle` and settle through `reportedBlock` -> `holdToolingDefect` ([`blocked.go`](../../tools/tillr-drain/drain/blocked.go) and [`defect.go`](../../tools/tillr-drain/drain/defect.go)). Both paths, across both suspending `obstacle` tool calls ([`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) and `RESULT: blocked` footers, must run `workingmethods.CheckToolingObstacle` **before** calling `fileDefectItem` and `holdBehindDefect`.

`MatchObstacle(methods []Method, command string, paths []string, evidence string)` matches active (`state = 'active'`) methods deterministically:

1. Normalize `command` by collapsing whitespace and stripping leading `KEY=VALUE` environment assignments (`bareCmd`) while keeping the full normalized command (`fullCmd`).
2. A method's `commands` matches when any declared prefix `c` equals `fullCmd` or `bareCmd`, or prefixes `fullCmd + " "` or `bareCmd + " "` on a token boundary (so `"pip install"` matches `"pip install -r requirements.txt"` and `"PYTHONPATH=. pip install ."` without matching `"pipenv install"`).
3. A method's `paths` matches when `len(method.Paths) == 0` or any normalized obstacle `PATHS` entry shares a path-prefix boundary with `method.Paths`.
4. Candidate match requires `(command_match || (len(method.Paths) > 0 && path_match))` **and** `(method.Symptom == "" || containsFold(evidence, method.Symptom))`.

### 5.2 Single-turn obstacle answer versus defect escalation (`D-WM4`)

When `MatchObstacle` returns one or more active methods for a non-generated worker run (`!IsGeneratedRepair(itemID)`), `CheckToolingObstacle` inspects `working_method_deliveries` for `(item_id, method_key, content_hash)`:

1. **Case 1 — At least one matched `(method_key, content_hash)` has NOT been delivered to `item_id` yet (`AnswerWithMethod`):**
   - Covers three arrival orders:
     - a sibling run that was already staged before the method was recorded (the exact 2026-11-28 race);
     - `"same-parent"` or `"obstacle-only"` brief scopes under [`OQ-WM2`](#OQ-WM2);
     - a method whose `recipe` (`content_hash`) was updated since the run started.
   - **Zero defect item, zero hold:** `tillr-drain` does **not** call `fileDefectItem` and does **not** move the item to `StateBlocked`.
   - Inside `store.WriteTx`, `tillr-drain` inserts `working_method_deliveries(run_id, item_id, method_key, content_hash, 'obstacle-answer')` and appends `drain.tooling-obstacle-answered-by-method`.
   - `tillr-drain` refuses the obstacle report as `RefusalNoOp` (`EvidenceKey = "working-method:" + methodKey + ":" + contentHash[:12]`, which does not charge an attempt failure per [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge)):
     - **On suspending backends (`EndingCallSuspends`):** `answerLandingRefusal` in [`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go) already converts `RefusalNoOp` on a parked `"obstacle"` call into `ANSWER: obstacle-answer` inside `landing-answer.json`, waking the **same warm worker session in place** with the matched `recipe` and instructions to apply it and continue.
     - **On footer backends (`EndingFooter`):** For both document-backed items and filed requests, `RefusalNoOp` leaves the item runnable (`ReasonReturned`) rather than entering `reportedBlock`, and the next tick dispatches the continuation run with the matched method pinned at the top of `{{METHOD}}` and quoted in the refusal detail.
2. **Case 2 — Every matched `(method_key, content_hash)` was ALREADY delivered to `item_id` in its staged brief or an earlier `obstacle-answer` (`EscalateToDefect`):**
   - Sending the same recipe twice would violate [Landing Principle 6 — A budget escalates, it does not loop](./landing-principles.md#6-a-budget-escalates-it-does-not-loop).
   - `tillr-drain` records a `working_method_failures` row (`method_key`, `content_hash`, `item_id`, `run_id`, `command`, `evidence`) and emits `drain.working-method-failed`.
   - `tillr-drain` proceeds to `fileDefectItem` + `holdBehindDefect` (`RefusalToolingDefect`), augmenting `defectCriterion` with `"Recorded working method <method_key> was present in the run's brief and did not resolve this failure"` and — when the contested method is `origin = 'tracked'` — adding the configured `[working_methods] file` (`config/tillr/working-methods.md`) to the `defect-<hash>` item's `allowed_paths` so the repair worker fixes the tool and updates or deletes the stale method in one commit.
   - How Case 2 affects *other* items' briefs while `defect-<hash>` is open is governed by [`OQ-WM3`](#OQ-WM3).

---

## 6. Retiring Wrong or Stale Methods

*Designer's decision ([`D-WM5`](#D-WM5), from an operator request); the owner may overturn this.*

Per [Landing Principle 11 — A failure is diagnosed, not waited out](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), working methods carry **zero wall-clock TTL and zero silent FIFO eviction**: an offline wheelhouse rule that stays true for six months stays active, and a rule that breaks twenty minutes later is retired by evidence. Four deterministic events retire or supersede a method:

1. **Removal from `config/tillr/working-methods.md` on trunk (`tillr item sync`):** When a commit deletes a `### <method_key>:` heading from `config/tillr/working-methods.md`, `tillr item sync` transitions that `origin = 'tracked'` row to `state = 'retired'` (`retired_reason = "removed-from-tracked-file"`, `verified_sha = mainSHA`). Cold store rebuilds never recreate it because the section is absent from Git.
2. **Landing of a `defect-<hash>` repair covering the same `(COMMAND, PATHS)`:** When a `defect-*` item lands on the trunk, post-landing settlement checks active `run-staged` methods matching that defect's `(COMMAND, PATHS)` and marks them `state = 'retired'` (`retired_reason = "superseded-by-defect-fix:" + defectID`). Tracked methods contested by Case 2 include `config/tillr/working-methods.md` in the `defect-*` fence so the repair commit deletes or updates the tracked section directly.
3. **Informed-worker failure (`Case 2` in [§5.2](#52-single-turn-obstacle-answer-versus-defect-escalation-d-wm4)):** When a worker whose brief or prior `obstacle-answer` already included `(method_key, content_hash)` still hits `OBSTACLE: tooling` on that command, `working_method_failures` records the counterexample and transitions the method's status for sibling runs per the owner's ruling on [`OQ-WM3`](#OQ-WM3).
4. **Explicit operator or owner retirement (`tillr drain method retire <method_key> --by <who> --reason <text>`):** Transitions a `run-staged` method to `state = 'retired'` (`drain.working-method-retired`) in `.tillr/state.db` immediately, and with `--write-tracked` removes the section from `config/tillr/working-methods.md` in the target checkout (or records a local suppression against that exact `content_hash` until the tracked removal lands).

---

## 7. Verification and Named Brief-Carryover Tests

*Designer's decision ([`D-WM6`](#D-WM6), from an operator request); the owner may overturn this.*

Three named automated test suites verify brief carryover (`c6`), obstacle interception (`c7`), tracked sync/retirement (`c5`), and drain package boundaries:

1. **`TestWorkingMethodRecordedByRunAppearsInLaterRunBrief` (`tools/tillr-drain/drain/working_methods_test.go`):**
   - **Targeted command:**
     ```sh
     go -C tools/tillr-drain test ./drain -run '^TestWorkingMethodRecordedByRunAppearsInLaterRunBrief$'
     ```
   - **Subtests and setup:**
     - `suspending_land_offer`: Run 1 (`item-alpha`, `EndingCallSuspends`) commits its own deliverable and parks `land` with `working_methods: [{"method_key": "pip/offline-wheelhouse", "summary": "Install from /opt/wheelhouse offline", "commands": ["pip install"], "symptom": "Temporary failure in name resolution", "recipe": "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt", "retire_when": "wheelhouse flag wired into .justfile"}]`. The loop gates and lands `item-alpha`, then stages unrelated `item-bravo` via `LaneStager.Stage`.
     - `footer_result_done`: Same sequence using `EndingFooter` with a `WORKING-METHODS:` JSON block above `RESULT: done`.
     - `tracked_file_cold_store_sync`: Commits `config/tillr/working-methods.md` on `main`, opens a fresh empty `.tillr/state.db`, runs `tillr item sync`, and stages `item-bravo`.
     - `unverified_run_does_not_publish`: Run 1 emits `working_methods` on a candidate that **fails** the gate; stages `item-bravo` and asserts the unverified note is absent.
   - **Assertions:**
     - `item-alpha`'s landed Git commit modifies only `item-alpha`'s target file (never touching `config/tillr/working-methods.md` inside `item-alpha`'s diff).
     - `item-bravo`'s staged `<lane>/brief.md` contains `### Recorded working methods`, `pip/offline-wheelhouse`, and the blockquote-escaped recipe `pip install --no-index --find-links /opt/wheelhouse -r requirements.txt` inside `## Method`, with zero occurrences of `item-alpha` or `run-item-alpha` in `brief.md`.
     - Running [`tools/tillr-run/backends/preflight.sh`](../../tools/tillr-run/backends/preflight.sh) against `item-bravo`'s staged lane passes even when the recipe contains literal `{{` braces and `#` comment lines.
     - `working_method_deliveries` records `(run_bravo, "item-bravo", "pip/offline-wheelhouse", content_hash, "staged-brief")`.
2. **`TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold` (`tools/tillr-drain/drain/working_methods_test.go`):**
   - **Targeted command:**
     ```sh
     go -C tools/tillr-drain test ./drain -run '^TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold$'
     ```
   - Exercises both a document-backed item (`routeObstacle` in [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)) and a filed request (`holdToolingDefect` in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) / [`defect.go`](../../tools/tillr-drain/drain/defect.go)), across both a parked `obstacle` tool call and a `RESULT: blocked` footer:
     - `unseen_method_answers_in_place`: `item-bravo` is staged *before* `pip/offline-wheelhouse` exists; `item-alpha` then lands and activates `pip/offline-wheelhouse`; `item-bravo` reports `OBSTACLE: tooling` (`COMMAND: pip install -r requirements.txt`, `EVIDENCE: Temporary failure in name resolution`, `PATHS: pyproject.toml`). Asserts zero `defect-*` items exist in `items`, `item-bravo` is not `blocked`, `landing-answer.json` receives `ANSWER: obstacle-answer` containing the offline `pip install` recipe (or footer continuation stages `item-bravo` with the recipe pinned in `## Method`), and `item-bravo` lands on the resumed/next turn.
     - `already_seen_method_escalates_once`: `item-bravo`'s staged brief already carried `(pip/offline-wheelhouse, content_hash)` and `item-bravo` still reports `OBSTACLE: tooling` on `pip install -r requirements.txt`. Asserts `tillr-drain` does **not** return a second time: it records `working_method_failures`, files `defect-<hash>`, and holds `item-bravo` behind `item:<defectID>`.
3. **`TestWorkingMethodsTrackedSyncAndRetirement` (`tools/tillr-drain/internal/workingmethods/workingmethods_test.go`) and `TestArchitecture`:**
   - Verifies per-entry byte/line/token rejection (`ValidateEntry`), `2 KiB` overflow summarization (`drain.working-methods-over-budget`), tracked deletion sync retirement, `defect-*` landing retirement, `tillr drain method retire`, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.

---

## 8. Fit with Settled Principles, Build Slices, and Alternatives

### 8.1 Check against landing principles, queue persistence, and provenance rules

| Rule / Principle | How this design conforms |
| :--- | :--- |
| **[Landing Principle 5 — Only verdicts charge](./landing-principles.md#5-only-verdicts-charge)** | Answering an unseen `OBSTACLE: tooling` with a recorded method uses `RefusalNoOp` (`ANSWER: obstacle-answer`), charging zero attempt failures against the item; malformed footer `WORKING-METHODS:` blocks never fail a good commit. |
| **[Landing Principle 6 — A budget escalates, it does not loop](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)** | `working_method_deliveries` binds `(item_id, method_key, content_hash)`; a second `OBSTACLE: tooling` after receiving that exact recipe escalates immediately to `defect-<hash>`. |
| **[Landing Principle 7 — Surface parked work](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)** | Unpromoted `run-staged` methods, `candidate` methods, and `suspect`/contested methods are counted in `tillr view status`, `tillr drain method list`, and Observatory. |
| **[Landing Principle 11 — Diagnose, never wait out](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)** | Zero TTLs and zero FIFO eviction; retirement happens only on tracked deletion, `defect-*` landing, informed-run failure, or explicit `retire`. |
| **[Queue persistence](../reference/tillr-queue-persistence.md) & [`OQ-PR1`](../tillr/decision-provenance-review.md#decision-ledger)** | Durable state lives in tracked `config/tillr/working-methods.md` with zero item/run IDs; `.tillr/state.db` holds only the rebuildable sync projection and private epoch provenance. |
| **[`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21) & [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)** | Worker activation/tracked-promotion authority ([`OQ-WM1`](#OQ-WM1)), default cold-brief token scope ([`OQ-WM2`](#OQ-WM2)), and failure quarantine ([`OQ-WM3`](#OQ-WM3)) remain open for the owner while explicit-config plumbing builds independently. |

### 8.2 Build slices (overview)

Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), Slices 1 through 3 build safely with explicit `[working_methods]` configuration (defaulting worker submissions to `candidate` until [`OQ-WM1`](#OQ-WM1) is ruled, and supporting all three `brief_scope` modes for [`OQ-WM2`](#OQ-WM2)):

1. **Slice 1 (`tools/tillr`, `tools/tillr-item`):** `[working_methods]` settings in [`settings.go`](../../tools/tillr/settings/settings.go), Markdown parser/renderer for `config/tillr/working-methods.md`, SQLite tables and `tillr item sync` projection in `tools/tillr-item/item/working_methods.go`, and `TestWorkingMethodsTrackedSyncAndRetirement`.
2. **Slice 2 (`tools/tillr-run`):** `working_methods` validation and serialization on `land` and `no_change` across `pi`, `claude`, and `native`, `WORKING-METHODS:` footer extraction in [`report.go`](../../tools/tillr-run/extract/report.go), and brief template ending instructions.
3. **Slice 3 (`tools/tillr-drain`, `tools/tillr-view`):** `tools/tillr-drain/internal/workingmethods/` + `drain/working_methods_bridge.go`, post-landing settlement, `LaneStager` `{{METHOD}}` injection and `working_method_deliveries`, `CheckToolingObstacle` wired ahead of `routeObstacle` and `holdToolingDefect`, `tillr drain method list|record|promote|retire`, Observatory status counts, `TestWorkingMethodRecordedByRunAppearsInLaterRunBrief`, and `TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold`.
4. **Slice 4 (waits on [`OQ-WM1`](#OQ-WM1), [`OQ-WM2`](#OQ-WM2), and [`OQ-WM3`](#OQ-WM3)):** Wire the owner's ruled defaults for worker activation and tracked promotion ([`OQ-WM1`](#OQ-WM1)), default `brief_scope` ([`OQ-WM2`](#OQ-WM2)), and informed-failure demotion/quarantine ([`OQ-WM3`](#OQ-WM3)).

### 8.3 Alternatives considered

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Store working methods only in `.tillr/state.db`** | Violates the owner's rule that durable state lives in tracked files and loses every learned workspace recipe when a store is wiped or rebuilt on another machine. | Rejected. |
| **Require the discovering worker to edit `AGENTS.md` or `config/tillr/working-methods.md` inside its own commit** | Violates request criterion `c1` (*"nothing the words do not ask for is changed"*), escapes narrow item fences, and causes hot-file merge conflicts across concurrent lanes. | Rejected. |
| **Share methods only after a separate documentation item lands on `main`** | Fails the 2026-11-28 same-hour sibling race whenever the documentation item sits behind ordinary queue work while sibling lanes are already running. | Rejected in favor of `.tillr/state.db` epoch staging + tracked promotion. |
| **Expire notes after `N` days or keep only the last `K` notes** | Violates [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out): evicts valid environment rules on quiet weeks and keeps broken ones alive inside the TTL window. | Rejected. |

---

## Open Questions

1. 💬 **OQ-WM1: When a worker lands an item and reports a working method, how should it become active and reach `config/tillr/working-methods.md`?**

   Lane A lands its item using an offline install and reports that recipe, while Lane B is queued right behind it in the same hour. Activating the note immediately saves Lane B a failed run, while committing to `config/tillr/working-methods.md` changes a tracked repository file.

   - **A — Live immediately after Lane A lands, and queue a tracked-file update.** Sibling runs get the recipe at once, and one small item commits it to `config/tillr/working-methods.md` in lasting repository words.
   - **B — Live in the store after Lane A lands; operator or you promote to `config/tillr/working-methods.md`.** Same-hour runs get the recipe immediately, `tillr view status` counts unpromoted notes, and nothing commits to Git without promotion.
   - **C — Saved as a candidate only until promoted into `config/tillr/working-methods.md`.** No worker note enters another brief until you, the operator, or `design` promotes it; unattended same-hour siblings still hit the obstacle.

   <!-- vantage: question id=OQ-WM1 leaning="B (live in the store after a landed run, promoted to config/tillr/working-methods.md by operator or owner) — stops same-hour $4 sibling holds immediately using a recipe proved by a landed commit, without queueing unattended commits to a tracked config file." -->

   _Leaning:_ **B** (live in the store after a landed run, promoted to `config/tillr/working-methods.md` by operator or owner) — stops same-hour $4 sibling holds immediately using a recipe proved by a landed commit, without queueing unattended commits to a tracked repository file.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-WM2: Which cold worker briefs should include active working methods by default?**

   Active recipes are capped at `2 KiB` total (`<= 600` bytes per note), and an unseen method still answers a matching `OBSTACLE: tooling` before any hold. Choosing which cold briefs include active notes trades a small prompt cost on every run against one failed build attempt before an obstacle answer.

   - **A — Every cold brief whose paths overlap the note (plus repository-wide notes).** Unrelated items get repository-wide recipes (such as an offline package install) on their first try, costing up to `2 KiB` per brief when notes exist.
   - **B — Cold briefs from the same parent only, plus reactive `OBSTACLE: tooling` answers for others.** Sibling slices get the recipe up front; unrelated items carry zero extra prompt text unless they hit the tooling obstacle.
   - **C — Reactive `OBSTACLE: tooling` answers only.** Every cold brief stays untouched; any run hitting the tool gets the recipe in its obstacle answer instead of holding.

   <!-- vantage: question id=OQ-WM2 leaning="A (every cold brief matching paths or repository-wide, capped at 2 KiB) — in the 2026-11-28 incident sibling lanes often work independent items in the same build environment, and 100-300 tokens up front is far cheaper than a failed build turn." -->

   _Leaning:_ **A** (every cold brief matching paths or repository-wide, capped at `2 KiB`) — sibling lanes in one workspace share the same build environment even when their items share no parent, and a few hundred tokens up front costs far less than a failed build turn.

   **Answer:**

   > _(empty — fill in when decided)_

3. 💬 **OQ-WM3: When a worker already has a recorded method in its brief and still hits `OBSTACLE: tooling` on that command, what should happen to that method for other items?**

   The failing run escalates once to `defect-<hash>` instead of looping. Meanwhile, other queued items may still match that recorded method while `defect-<hash>` is open.

   - **A — Demote unpromoted store notes at once; keep tracked Git notes active with a contested warning until `defect-<hash>` lands.** One bad worker run never silently turns off a tracked rule in `config/tillr/working-methods.md`, while unpromoted store notes stop spreading immediately.
   - **B — Quarantine both store and tracked notes from new briefs until `defect-<hash>` updates or clears them.** Sibling lanes stop receiving a broken recipe immediately, even if one worker misapplied a valid tracked note.
   - **C — Keep both active until `defect-<hash>` lands or someone runs `retire`.** Sibling lanes keep receiving the recipe until the repair lands, risking repeated failed attempts if the environment shifted.

   <!-- vantage: question id=OQ-WM3 leaning="A (demote unpromoted store notes immediately; keep tracked notes active with a contested warning until the defect fix or operator updates Git) — respects tracked files as authoritative while cutting off unreviewed store notes on the first counterexample." -->

   _Leaning:_ **A** (demote unpromoted store notes immediately; keep tracked notes active with a contested warning until the defect fix or operator updates Git) — respects tracked files as authoritative while cutting off unreviewed store notes on the first counterexample.

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), zero owner rulings are claimed in this document, and every row `D-WM1` through `D-WM6` below is **the designer's decision (from an operator request), not an owner ruling**, which the owner may overturn. [`OQ-WM1`](#OQ-WM1), [`OQ-WM2`](#OQ-WM2), and [`OQ-WM3`](#OQ-WM3) enter this ledger only when closed with the owner's dated words verbatim.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-WM1"></a>[`D-WM1`](#D-WM1) | **Designer's decision (from an operator request); the owner may overturn this.** Store durable working methods in a tracked Markdown file (`[working_methods] file` in `.tillr.toml`, default `config/tillr/working-methods.md`) carrying zero item or run IDs ([`OQ-PR1`](../tillr/decision-provenance-review.md#decision-ledger)), project tracked sections into `.tillr/state.db` (`working_methods`) on `tillr item sync`, and bridge same-hour worker discoveries via `origin = 'run-staged'` rows with private `(source_item_id, source_run_id)` provenance in `working_method_reports` and unpromoted counts on `tillr view status` and Observatory. **Rejected:** store-only persistence or tracked-only sharing without same-hour staging. | 2026-11-30, designer, from an operator request | [§2.1](#21-tracked-repository-file-paired-with-store-projection-d-wm1) | No |
| <a id="D-WM2"></a>[`D-WM2`](#D-WM2) | **Designer's decision (from an operator request); the owner may overturn this.** Accept worker-reported `working_methods` on suspending `land` and `no_change` offers and `WORKING-METHODS:` JSON blocks before `RESULT: done` on footer runs (alongside Git edits and `tillr drain method record|promote`), settled single-writer by `tillr-drain` (`tools/tillr-drain/internal/workingmethods/`, `// tillr-arch: layer=0`, zero new `Loop` fields or mutexes) **only after** the reporting run's candidate passes verification and the gate and lands (or `no_change` verifies); workers never edit `config/tillr/working-methods.md` unasked or touch `.tillr/`. **Rejected:** lane-side `.tillr/` writes, unasked edits in build diffs, or activating notes from failed runs. | 2026-11-30, designer, from an operator request | [§2.2](#22-who-may-write-a-method-and-when-it-becomes-live-d-wm2) | No |
| <a id="D-WM3"></a>[`D-WM3`](#D-WM3) | **Designer's decision (from an operator request); the owner may overturn this.** Enforce per-note bounds (`method_key` `1..64` ASCII bytes, `summary` `<= 120`B, `commands` `1..8`, `paths` `0..16`, `symptom` `<= 160`B, `recipe` `<= 600`B and `<= 8` lines, `retire_when` `<= 200`B, max `3` per run, rejecting item/run IDs and scratch paths), deduplicate on `method_key` and normalized `(commands, recipe)`, cap rendered `### Recorded working methods` in `{{METHOD}}` at `2048`B (summarizing overflow to one-line index items with `drain.working-methods-over-budget`), escape with `quoteBriefLines` + `braceLiteralCount`, and record `working_method_deliveries` per staged run. | 2026-11-30, designer, from an operator request | [§3](#3-keeping-notes-small-deduplicated-and-safe-to-render), [§4](#4-which-later-briefs-include-a-recorded-method) | No |
| <a id="D-WM4"></a>[`D-WM4`](#D-WM4) | **Designer's decision (from an operator request); the owner may overturn this.** Wire `CheckToolingObstacle` ahead of **both** `routeObstacle` (`obstacle_route.go`) and `holdToolingDefect` (`blocked.go` / `defect.go`) for suspending `obstacle` calls and `RESULT: blocked` footers: when an active method matches `(COMMAND, PATHS, EVIDENCE)` and `(item_id, method_key, content_hash)` is unseen in `working_method_deliveries`, return to the worker via `RefusalNoOp` (`ANSWER: obstacle-answer` on warm parked sessions, or returned continuation with pinned `{{METHOD}}` on footers) with zero `defect-*` item or hold; when already delivered, never loop — record `working_method_failures`, widen tracked `defect-*` fences to `[working_methods] file`, and escalate to `fileDefectItem` + `holdBehindDefect`. | 2026-11-30, designer, from an operator request | [§5](#5-checking-obstacle-tooling-against-recorded-methods-before-holding) | No |
| <a id="D-WM5"></a>[`D-WM5`](#D-WM5) | **Designer's decision (from an operator request); the owner may overturn this.** Retire methods deterministically with zero wall-clock TTL or FIFO count eviction: (1) section deletion in `config/tillr/working-methods.md` on `tillr item sync`, (2) landing of `defect-<hash>` covering the same `(COMMAND, PATHS)`, (3) informed-worker failure recorded in `working_method_failures` (per [`OQ-WM3`](#OQ-WM3)), and (4) `tillr drain method retire <method_key> --by <who> --reason <text>`. **Rejected:** age-based TTLs and count-based LRU/FIFO eviction. | 2026-11-30, designer, from an operator request | [§6](#6-retiring-wrong-or-stale-methods) | No |
| <a id="D-WM6"></a>[`D-WM6`](#D-WM6) | **Designer's decision (from an operator request); the owner may overturn this.** Pin end-to-end brief carryover in `TestWorkingMethodRecordedByRunAppearsInLaterRunBrief` and pre-hold obstacle interception plus single-turn escalation in `TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold` (`tools/tillr-drain/drain/working_methods_test.go`), alongside `TestWorkingMethodsTrackedSyncAndRetirement` (`tools/tillr-drain/internal/workingmethods/workingmethods_test.go`) and `TestArchitecture`. | 2026-11-30, designer, from an operator request | [§7](#7-verification-and-named-brief-carryover-tests) | No |
