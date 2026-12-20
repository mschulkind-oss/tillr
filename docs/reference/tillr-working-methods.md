---
title: "A working method one run finds reaches later runs before they hold on the same tool"
status: accepted
stage: CURRENT
verified: 2026-12-08
verified_commit: 829982374c02c00a34f84bb70a53b5ebddcf8fe2
covers:
  - config/tillr/brief-template.md
  - tools/tillr/settings/settings.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-item/item/working_methods.go
  - tools/tillr-item/item/sync.go
  - tools/tillr-item/contract/readers/item.txt
  - tools/tillr-run/run/working_methods.go
  - tools/tillr-run/backends/pi/working_methods.ts
  - tools/tillr-run/backends/pi/land.ts
  - tools/tillr-run/backends/pi/no_change.ts
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/native/ending.go
  - tools/tillr-run/extract/report.go
  - tools/tillr-run/backends/brief-template.md
  - tools/tillr-run/backends/brief-template-non-landing.md
  - tools/tillr-drain/internal/storelog/events.go
  - tools/tillr-drain/internal/workingmethods/doc.go
  - tools/tillr-drain/internal/workingmethods/match.go
  - tools/tillr-drain/internal/workingmethods/methods.go
  - tools/tillr-drain/internal/workingmethods/obstacle.go
  - tools/tillr-drain/internal/workingmethods/select.go
  - tools/tillr-drain/internal/workingmethods/settle.go
  - tools/tillr-drain/drain/working_methods_bridge.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/plain_stage.go
  - tools/tillr-drain/drain/post_landing.go
  - tools/tillr-drain/drain/obstacle_route.go
  - tools/tillr-drain/drain/defect.go
  - tools/tillr-drain/drain/workflow_exit_record.go
  - tools/tillr-drain/drain/settings_reload.go
  - tools/tillr-drain/main.go
  - tools/tillr-drain/README.md
  - tools/tillr-view/status.go
  - tools/tillr-view/status_store.go
  - tools/tillr-view/payloads.go
  - tools/tillr-view/serve.go
  - yolo-packs/tillr/skills/tillr-operating/SKILL.md
tags:
  - tillr
  - drain
  - run
  - brief
  - obstacle
  - reference
summary: "How a run that solves an environment or tooling need records a compact working method on its ending call (land, no_change, or WORKING-METHODS: before RESULT: done), how tracked methods in config/tillr/working-methods.md project into .tillr/state.db alongside same-hour run-staged notes, how bounded recipes inject into later briefs, how OBSTACLE: tooling checks unseen recorded methods before filing a defect-* hold, and how stale notes retire deterministically."
vantage:
  status-chip: true
---

# A working method one run finds reaches later runs before they hold on the same tool

**Status:** Verified 2026-12-08 against `829982374c02c00a34f84bb70a53b5ebddcf8fe2`. All mechanisms, bounds, defaults, and test contracts below ([`D-WM1`](#D-WM1)–[`D-WM6`](#D-WM6) and pruned [`OQ-WM1`](#OQ-WM1)–[`OQ-WM3`](#OQ-WM3) in [Why it's this way](#7-why-its-this-way)) are recorded from an operator request as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Zero owner rulings are claimed here.

A lane run that discovers a supported command or environment recipe (such as offline package install flags or a local cache) records a structured working method on its ending call. `tillr-drain` settles verified methods into `.tillr/state.db` for same-hour sibling runs while keeping durable repository state in a tracked Markdown file (`config/tillr/working-methods.md`), injects bounded recipes into later briefs under `{{METHOD}}`, checks `OBSTACLE: tooling` against unseen recorded methods before filing a `defect-*` hold, and retires stale notes deterministically on evidence with zero wall-clock TTL.

| Component | Lives in |
| :--- | :--- |
| `[working_methods]` settings (`file`, `brief_scope`, `worker_activation`, `failure_demotion`) and event contract | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`DefaultWorkingMethods`), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) |
| SQLite tables (`working_methods`, `working_method_reports`, `working_method_deliveries`, `working_method_failures`), `ValidateEntry`, Markdown parser/renderer, and `tillr item sync` projection | [`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go), [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), [`tools/tillr-item/contract/readers/item.txt`](../../tools/tillr-item/contract/readers/item.txt) |
| Worker `working_methods` validation/transport on `land` and `no_change`, `WORKING-METHODS:` footer extraction, and brief templates | [`tools/tillr-run/run/working_methods.go`](../../tools/tillr-run/run/working_methods.go), [`tools/tillr-run/backends/pi/working_methods.ts`](../../tools/tillr-run/backends/pi/working_methods.ts), [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`tools/tillr-run/backends/pi/no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go), [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`tools/tillr-run/backends/brief-template-non-landing.md`](../../tools/tillr-run/backends/brief-template-non-landing.md), [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) |
| Single-writer settlement, pure `SelectForStage` brief selection, `MatchObstacle` / `CheckToolingObstacle` interception, CLI operations, and drain bridge | [`tools/tillr-drain/internal/workingmethods/doc.go`](../../tools/tillr-drain/internal/workingmethods/doc.go), [`tools/tillr-drain/internal/workingmethods/settle.go`](../../tools/tillr-drain/internal/workingmethods/settle.go), [`tools/tillr-drain/internal/workingmethods/select.go`](../../tools/tillr-drain/internal/workingmethods/select.go), [`tools/tillr-drain/internal/workingmethods/match.go`](../../tools/tillr-drain/internal/workingmethods/match.go), [`tools/tillr-drain/internal/workingmethods/obstacle.go`](../../tools/tillr-drain/internal/workingmethods/obstacle.go), [`tools/tillr-drain/internal/workingmethods/methods.go`](../../tools/tillr-drain/internal/workingmethods/methods.go), [`tools/tillr-drain/drain/working_methods_bridge.go`](../../tools/tillr-drain/drain/working_methods_bridge.go) |
| Drain staging, post-landing settlement, obstacle routing, live settings reload, event registration, and `tillr drain method` CLI | [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-drain/drain/defect.go`](../../tools/tillr-drain/drain/defect.go), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md), [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) |
| `tillr view status` and Observatory unshared/candidate/suspect counters | [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/status_store.go`](../../tools/tillr-view/status_store.go), [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go), [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) |

**Reads with:** [Queue persistence](./tillr-queue-persistence.md) (what lives in Git versus `.tillr/state.db`), [Worker outside work](./tillr-worker-outside-work.md) (sibling ending-call channel for filing separate defects), [Outside condition holds](../design/tillr-outside-condition-holds.md) (holding items when a host resource is genuinely absent), [Repository-declared lane environment variables](./tillr-lane-env.md) (trunk-declared `[lanes.env]` variables known ahead of time), [The landing call](./tillr-landing-call.md) (`land`, `no_change`, and `obstacle` answers), [Landing principles](../design/landing-principles.md), [Operating rulings](./operating-rulings.md), and [Authority, not approval](./authority-not-approval.md).

**Terms:** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, **store**, and **whale** (**operator**) keep their definitions in [the vocabulary](../design/tillr-vocabulary.md#5-the-words) and [Authority, not approval](./authority-not-approval.md#terms).

- **Working method:** a compact, structured operational recipe stating how to invoke a tool, install dependencies, build, or reach a local cache in the workspace when the naive command fails. It is distinct from an architectural design decision, an `outside_work` defect ticket ([`tillr-worker-outside-work.md`](./tillr-worker-outside-work.md)), and an `outside_condition` wait ([`tillr-outside-condition-holds.md`](../design/tillr-outside-condition-holds.md)).
- **Method key:** the canonical `1..64`-byte lowercase ASCII identifier (`^[a-z0-9][a-z0-9._/-]*$`, such as `pip/offline-wheelhouse`) naming one tool and environment need for deduplication, brief tracking, and retirement.
- **Tracked method:** a working method committed in the repository's configured Markdown file (`config/tillr/working-methods.md` by default), written in lasting repository terms with zero item or run IDs and projected into `.tillr/state.db` by `tillr item sync`.
- **Run-staged method:** a working method settled into `.tillr/state.db` by `tillr-drain` when a verified worker run finishes, available within the current store epoch before a tracked commit lands and surfaced as unpromoted until promoted to `config/tillr/working-methods.md` or retired.

---

## 1. Storage, projection, and writers (`D-WM1`, `D-WM2`)

### 1.1 Tracked repository file paired with SQLite projection

Durable working methods live in Git, while `.tillr/state.db` holds the rebuildable sync projection and same-hour epoch staging:

1. **Configuration (`[working_methods]` in [`.tillr.toml`](../../.tillr.toml)):** Parsed in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`DefaultWorkingMethods()`):
   - `file`: repository-relative tracked Markdown path (default `"config/tillr/working-methods.md"`). When the configured file does not exist on trunk, `tillr item sync` treats the tracked set as empty without error.
   - `brief_scope`: `"all"` (default, [`OQ-WM2`](#OQ-WM2)), `"same-parent"`, or `"obstacle-only"`.
   - `worker_activation`: `"active"` (default, [`OQ-WM1`](#OQ-WM1)) or `"candidate"`.
   - `failure_demotion`: `"suspect"` (default, [`OQ-WM3`](#OQ-WM3)) or `"candidate"`.
2. **Tracked Markdown format (`config/tillr/working-methods.md`):** Each entry is a level-3 Markdown section carrying zero item IDs, run IDs, or ephemeral queue state:

   ```markdown
   ### pip/offline-wheelhouse: Install Python packages from the local wheelhouse without network access

   - **Commands:** `pip install`, `uv pip install`
   - **Paths:** `pyproject.toml`, `requirements.txt`, `python/`
   - **Symptom:** `Temporary failure in name resolution`
   - **Retire when:** `.justfile` wraps `pip install` with `--find-links` by default.
   - **Recipe:**
       pip install --no-index --find-links /opt/wheelhouse -r requirements.txt
   ```

   Every `tillr item sync` (loop startup, `refs/heads/main` advance, and manual `tillr item sync`) parses the configured file and reconciles `origin = 'tracked'` rows in `.tillr/state.db` (`content_hash = sha256(canonical_entry)`). When both a `run-staged` row and a `tracked` entry share `method_key`, the `tracked` version wins unconditionally and absorbs the `run-staged` row.
3. **SQLite tables ([`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go)):**
   - `working_methods(method_key PRIMARY KEY, origin, state, summary, commands_json, paths_json, symptom, recipe, retire_when, content_hash, verified_sha, retired_reason, created_at, updated_at)` with `origin IN ('tracked', 'run-staged')` and `state IN ('active', 'candidate', 'suspect', 'retired')`.
   - `working_method_reports(report_id PRIMARY KEY, method_key, source_item_id, source_run_id, landed_sha, entry_hash, disposition, created_at)` (`UNIQUE(source_run_id, entry_hash)`) keeping private `(source_item_id, source_run_id)` provenance in `.tillr/state.db` without touching Git history.
   - `working_method_deliveries(run_id, item_id, method_key, content_hash, delivery_kind, delivered_at, PRIMARY KEY (run_id, method_key, content_hash))` recording exact method versions delivered at stage time (`'staged-brief'`) or via obstacle turn-around (`'obstacle-answer'`).
   - `working_method_failures(failure_id PRIMARY KEY, method_key, content_hash, item_id, run_id, command, evidence, created_at)` recording informed runs that still hit `OBSTACLE: tooling`.
4. **Visibility:** `tillr view status` and Observatory ([`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`status_store.go`](../../tools/tillr-view/status_store.go), [`payloads.go`](../../tools/tillr-view/payloads.go), [`serve.go`](../../tools/tillr-view/serve.go)) expose `unshared_working_methods` alongside `candidate` and `suspect` counts so store-only or contested methods never hide silently.

### 1.2 Writers and proof-of-work settlement

Only `tillr-drain` or an explicit CLI/Git edit writes working-method state; workers never edit `config/tillr/working-methods.md` unasked or touch `.tillr/`:

1. **Git commits to `config/tillr/working-methods.md`:** Become `origin = 'tracked'`, `state = 'active'` on the next `tillr item sync`.
2. **CLI (`tillr drain method` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)):**
   - `tillr drain method list` lists recorded methods and states.
   - `tillr drain method record` validates and inserts a method (or writes `config/tillr/working-methods.md` with `--tracked`).
   - `tillr drain method promote <method_key>` writes a `run-staged` method's lasting Markdown section into `config/tillr/working-methods.md`, stripping all run/item provenance.
   - `tillr drain method retire <method_key> --by <who> --reason <text>` retires a method immediately (and removes the tracked section with `--write-tracked`).
3. **Finishing worker runs (`land`, `no_change`, or `RESULT: done` footer):**
   - Suspending ending tools (`land` in [`land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`ending.go`](../../tools/tillr-run/native/ending.go), and `no_change` in [`no_change.ts`](../../tools/tillr-run/backends/pi/no_change.ts)) accept an optional `working_methods` array validated pre-park and persisted in `landing-offer.json`.
   - Footer runs (`EndingFooter`) accept an optional `WORKING-METHODS:` JSON array block immediately above `RESULT: done` (extracted in [`report.go`](../../tools/tillr-run/extract/report.go); malformed footer JSON logs `item.working-method-malformed` without failing a valid candidate).
   - **Proof-of-work gate:** `tools/tillr-drain/internal/workingmethods/` (`// tillr-arch: layer=0`, bridged via `<= 10`-line wrappers in [`working_methods_bridge.go`](../../tools/tillr-drain/drain/working_methods_bridge.go)) settles worker-reported `working_methods` inside `store.WriteTx` **only after** the reporting run's candidate passes verification and the gate and lands on trunk (or `no_change` passes verification). Notes from failed, out-of-fence, or blocked runs are never activated.
   - Under `DefaultWorkingMethods()` (`WorkerActivation: "active"`, [`OQ-WM1`](#OQ-WM1) Option B), landed worker notes enter `state = 'active'` immediately in `.tillr/state.db` while promotion to `config/tillr/working-methods.md` stays an explicit operator/owner action (`tillr drain method promote`). Setting `[working_methods] worker_activation = "candidate"` stages them as `candidate` until promoted.

---

## 2. Entry schema, bounds, deduplication, and brief rendering (`D-WM3`)

1. **Per-entry bounds and hygiene (`ValidateEntry` in [`tools/tillr-item/item/working_methods.go`](../../tools/tillr-item/item/working_methods.go) and [`tools/tillr-run/run/working_methods.go`](../../tools/tillr-run/run/working_methods.go)):**
   - `method_key`: required, `1..64` ASCII bytes matching `^[a-z0-9][a-z0-9._/-]*$`.
   - `summary`: required single line, `1..120` UTF-8 bytes, no `\r` or `\n`.
   - `commands`: required `1..8` entries, `1..80` UTF-8 bytes each after whitespace collapse.
   - `paths`: optional `0..16` cleaned repo-relative path prefixes (no leading `/`, no `..`; empty means repository-wide).
   - `symptom`: optional single line, `1..160` UTF-8 bytes naming the error text resolved.
   - `recipe`: required `1..600` UTF-8 bytes and at most `8` lines (`\n`-split).
   - `retire_when`: required single line, `1..200` UTF-8 bytes naming what makes the note obsolete.
   - **Forbidden tokens:** entries containing item IDs (`\bitem-[a-z0-9-]+\b`), run IDs (`\brun-[a-z0-9-]+-a[0-9]+\b`, the `run-<item>-a<N>` shape with optional `-n<M>` and continuation suffixes), or durable scratch paths are rejected pre-park on suspending tools (returning a synchronous local tool error) and skipped with `item.working-method-malformed` on footers.
   - **Per-run cap:** at most `3` entries per ending call (`MaxWorkingMethodsPerRun = 3`).
2. **Key and recipe deduplication (`store.WriteTx`):**
   - If an incoming entry matches an existing non-retired `method_key` or has identical normalized `(commands, recipe)` to an active row, `SettleLandedReports` / `SettleLandedReportsInTx` ([`settle.go`](../../tools/tillr-drain/internal/workingmethods/settle.go)) appends a `working_method_reports` row (`disposition = 'corroborated'`) and updates `verified_sha` without creating a duplicate. An updated `recipe` for an existing `run-staged` `method_key` updates that key in place (`content_hash` advances); it never overwrites a `tracked` row in SQLite without a commit to `config/tillr/working-methods.md`.
3. **Brief budget (`MaxBriefMethodsBytes = 2048` bytes / `2 KiB`):**
   - Active methods selected for a brief order deterministically: path-overlapping `tracked`, repo-wide `tracked`, path-overlapping `run-staged`, then repo-wide `run-staged` (`method_key ASC` on ties).
   - Full recipes render until adding the next entry would push `### Recorded working methods` past `2048` UTF-8 bytes. Remaining selected methods render as one-line index bullets (`- <method_key>: <summary>`) and `tillr-drain` emits `drain.working-methods-over-budget`.
4. **Preflight and heading safety:**
   - Every rendered method block is formatted with `quoteBriefLines` ([`retry_brief.go`](../../tools/tillr-drain/drain/retry_brief.go)) and counted by `braceLiteralCount` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) when writing `brace-literals`, so recipes containing shell `{{...}}` syntax or `#` comments cannot spoof top-level brief headings or fail [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh).

---

## 3. Brief selection and delivery tracking

`workingmethods.SelectForStage(methods []Method, pinnedKeys map[string]bool, ctx StageContext, scope string) SelectResult` ([`select.go`](../../tools/tillr-drain/internal/workingmethods/select.go)) is a pure function called by `LaneStager.Stage` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) and `LaneStager.stagePlain` ([`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)) before rendering `{{METHOD}}`:

- **Pinned obstacle answers always appear first:** Any `method_key` recorded in `working_method_deliveries` with `delivery_kind = 'obstacle-answer'` for a prior run of `ctx.ItemID` is included unconditionally on retry/continuation briefs of `ctx.ItemID`, regardless of `scope`.
- **Cold-stage scope (`[working_methods] brief_scope`, default `"all"` under [`OQ-WM2`](#OQ-WM2)):**
  - `"all"`: selects active methods whose `paths` is empty or overlaps `ctx.EffectiveFence` (or `ctx.TaskPaths` extracted from request words/title).
  - `"same-parent"`: selects active methods where `ctx.ItemID` shares `design_doc`, companion plan stem, `item_splits` lineage, or `item_followups.source_item_id` with any `working_method_reports.source_item_id` on that method (plus all `origin = 'tracked'` methods whose `paths` match).
  - `"obstacle-only"`: selects no unpinned methods at cold dispatch; methods enter only when `OBSTACLE: tooling` matches.
- **Delivery receipt:** After writing `brief.md`, staging records `(run_id, item_id, method_key, content_hash, 'staged-brief')` in `working_method_deliveries` for every method rendered in full (excluding one-line overflow summaries), so obstacle routing knows with byte-level precision whether the worker already received the full recipe.

---

## 4. Pre-hold `OBSTACLE: tooling` interception and escalation

`workingmethods.CheckToolingObstacle` ([`obstacle.go`](../../tools/tillr-drain/internal/workingmethods/obstacle.go)) runs ahead of **both** `routeObstacle` ([`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)) and `holdToolingDefect` ([`blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`defect.go`](../../tools/tillr-drain/drain/defect.go)) across suspending `obstacle` tool calls and `RESULT: blocked` footers for non-defect worker runs (`!strings.HasPrefix(itemID, "defect-")`).

### 4.1 Deterministic matching (`MatchObstacle` in [`match.go`](../../tools/tillr-drain/internal/workingmethods/match.go))

1. Normalize `command` by collapsing whitespace and stripping leading `KEY=VALUE` environment assignments (`bareCmd`) while keeping the full normalized command (`fullCmd`).
2. `commands` matches when any declared prefix `c` equals `fullCmd` or `bareCmd`, or prefixes `fullCmd + " "` or `bareCmd + " "` on a token boundary.
3. `paths` matches when `len(method.Paths) == 0` or any normalized obstacle `PATHS` entry shares a path-prefix boundary with `method.Paths`.
4. Candidate match requires `(command_match || (len(method.Paths) > 0 && path_match))` and `(method.Symptom == "" || strings.Contains(strings.ToLower(evidence), strings.ToLower(method.Symptom)))`.

### 4.2 Unseen answer versus single-turn defect escalation

1. **Case 1 - At least one matched `(method_key, content_hash)` has not been delivered to `item_id` (`AnswerInPlace: true`):**
   - `tillr-drain` does **not** file `defect-*` and does **not** move the item to `StateBlocked`.
   - Inside `store.WriteTx`, `tillr-drain` inserts `working_method_deliveries(run_id, item_id, method_key, content_hash, 'obstacle-answer')` and appends `drain.tooling-obstacle-answered-by-method`.
   - `tillr-drain` refuses the obstacle as `RefusalNoOp` (`EvidenceKey = "working-method:" + methodKey + ":" + contentHash[:12]`, charging zero attempt failures):
     - On suspending backends (`EndingCallSuspends`), `answerLandingRefusal` writes `ANSWER: obstacle-answer` with the matched `recipe` into `landing-answer.json`, waking the warm worker session in place.
     - On footer backends (`EndingFooter`), the item returns runnable (`ReasonReturned`) and the next tick stages the continuation brief with the matched method pinned at the top of `{{METHOD}}`.
2. **Case 2 - Every matched `(method_key, content_hash)` was already delivered to `item_id` (`AnswerInPlace: false`):**
   - `tillr-drain` never loops: it records a `working_method_failures` row and emits `drain.working-method-failed`.
   - Under `DefaultWorkingMethods()` (`FailureDemotion: "suspect"`, [`OQ-WM3`](#OQ-WM3) Option A), unpromoted `run-staged` notes demote to `suspect` immediately while `tracked` Git notes stay active with a contested warning until the defect fix or operator updates Git.
   - `tillr-drain` proceeds to `fileDefectItem` + `holdBehindDefect` (`RefusalToolingDefect`), augmenting `defectCriterion` to note the failed recorded method and - for `origin = 'tracked'` methods - widening the `defect-<hash>` item's `allowed_paths` to include `[working_methods] file` so the repair commit fixes the tool and updates or removes the stale method together. *(Narrowed 2026-12-18 by designer's decision [`D-ETO2`](../design/ephemeral-tooling-obstacle-routing.md#D-ETO2), not yet built: when `IsEphemeralToolingCommand` classifies `COMMAND` as an ephemeral/ad-hoc lane shell command, this already-delivered fallthrough still records `working_method_failures` and demotion above, then returns to the worker via `RefusalNoOp` carrying `EphemeralToolingEvidenceKey` instead of calling `fileDefectItem` + `holdBehindDefect`.)*

---

## 5. Event-driven retirement (`D-WM5`)

Working methods carry **zero wall-clock TTL and zero FIFO count eviction**. Four deterministic events retire or supersede a method:

1. **Removal from `config/tillr/working-methods.md` on trunk (`tillr item sync`):** Deleting a `### <method_key>:` heading transitions that `origin = 'tracked'` row to `state = 'retired'` (`retired_reason = "removed-from-tracked-file"`, `verified_sha = mainSHA`).
2. **Landing of a `defect-<hash>` repair covering the same `(COMMAND, PATHS)`:** Post-landing settlement ([`post_landing.go`](../../tools/tillr-drain/drain/post_landing.go)) retires matching active `run-staged` methods (`retired_reason = "superseded-by-defect-fix:" + defectID`); contested tracked methods include `[working_methods] file` in the `defect-*` fence.
3. **Informed-worker failure (`Case 2` in [§4.2](#42-unseen-answer-versus-single-turn-defect-escalation)):** Records `working_method_failures` and demotes unpromoted `run-staged` methods per `[working_methods] failure_demotion` (default `suspect`).
4. **Explicit retirement (`tillr drain method retire <method_key> --by <who> --reason <text>`):** Transitions the method to `state = 'retired'` (`drain.working-method-retired`) immediately, and with `--write-tracked` removes its section from `config/tillr/working-methods.md`.

---

## 6. Verification (`D-WM6`)

- **`TestWorkingMethodRecordedByRunAppearsInLaterRunBrief`** (`tools/tillr-drain/drain/working_methods_test.go`): verifies post-landing settlement, blockquote-escaped `{{METHOD}}` rendering with literal `{{` and `#` lines passing `preflight.sh`, zero item/run ID leakage, `working_method_deliveries` receipts, and `2048`-byte overflow summarization with `drain.working-methods-over-budget`.
- **`TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold`** (`tools/tillr-drain/drain/working_methods_test.go`): covers both `routeObstacle` and `holdToolingDefect` across parked `obstacle` calls and `RESULT: blocked` footers - asserting zero `defect-*` hold on an unseen method (`ANSWER: obstacle-answer` / pinned continuation) and single-turn `working_method_failures` + `defect-<hash>` escalation when already delivered.
- **`TestWorkingMethodsSettledDefaultsEndToEnd`** (`tools/tillr-drain/drain/working_methods_test.go`): verifies flagless defaults (`WorkerActivation: active`, `BriefScope: all`, `FailureDemotion: suspect`) end-to-end.
- **`TestWorkingMethodsTrackedSyncAndRetirement`** (`tools/tillr-drain/internal/workingmethods/workingmethods_test.go`) and **`TestWorkingMethodsSyncProjection`** (`tools/tillr-item/item/working_methods_test.go`): verify `ValidateEntry`, tracked Markdown round-trip and cold-store sync, tracked-over-staged precedence, deletion retirement, `defect-*` landing retirement, and explicit `retire`.
- **`TestArchitecture`** (`tools/tillr-drain/architecture_test.go`): enforces `tools/tillr-drain/internal/workingmethods/` (`// tillr-arch: layer=0`), `<= 10`-line wrappers in `working_methods_bridge.go`, and zero new fields or mutexes on `struct Loop`.

---

## 7. Why it's this way

Working methods were motivated by a 2026-11-28 incident in a consumer repository where one worker held on `OBSTACLE: tooling` (unreachable external package index) while a sibling lane in the same hour had already found the local offline install recipe and landed five items with it.

Rejected alternatives:

- **Store-only persistence:** violates [Queue persistence](./tillr-queue-persistence.md) (durable state lives in tracked files) and loses learned workspace recipes on a clean store rebuild.
- **Having workers edit `AGENTS.md` or `config/tillr/working-methods.md` inside build commits:** violates narrow request fences ([Landing Principle 15](../design/landing-principles.md#15-land-the-smallest-functional-change)) and creates hot-file merge conflicts across concurrent lanes.
- **Tracked-only sharing via separate documentation items:** misses the same-hour sibling race whenever the documentation item queues behind active lanes.
- **Wall-clock TTLs or FIFO count eviction:** violates [Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) by evicting valid environment rules on quiet weeks and keeping broken rules alive inside the TTL window.

### Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), zero owner rulings are claimed in this document; every row below is **the designer's decision (from an operator request), not an owner ruling**, which the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-WM1"></a>[`OQ-WM1`](#OQ-WM1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) - standard working-method caching engineering; owner may overturn).** Activate worker-reported working methods in the store immediately after the reporting run lands, and let the operator or owner promote them to `config/tillr/working-methods.md` (Option B). | 2026-12-02, designer | [§1.2](#12-writers-and-proof-of-work-settlement) | Yes (`a81b3490`) |
| <a id="OQ-WM2"></a>[`OQ-WM2`](#OQ-WM2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) - standard brief-injection engineering; owner may overturn).** Include active working methods matching overlapping paths or repository-wide in cold worker briefs, capped at `2 KiB` (Option A). | 2026-12-02, designer | [§3](#3-brief-selection-and-delivery-tracking) | Yes (`a81b3490`) |
| <a id="OQ-WM3"></a>[`OQ-WM3`](#OQ-WM3) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents) - standard cache-invalidation engineering; owner may overturn).** On a repeat `OBSTACLE: tooling` from an informed worker, demote unpromoted store notes immediately and keep tracked Git notes active with a contested warning until the defect fix or operator updates Git (Option A). | 2026-12-02, designer | [§4.2](#42-unseen-answer-versus-single-turn-defect-escalation), [§5](#5-event-driven-retirement-d-wm5) | Yes (`a81b3490`) |
| <a id="D-WM1"></a>[`D-WM1`](#D-WM1) | **Designer's decision (from an operator request); the owner may overturn this.** Store durable working methods in a tracked Markdown file (`[working_methods] file` in `.tillr.toml`, default `config/tillr/working-methods.md`) carrying zero item or run IDs, project tracked sections into `.tillr/state.db` (`working_methods`) on `tillr item sync`, and bridge same-hour worker discoveries via `origin = 'run-staged'` rows with private `(source_item_id, source_run_id)` provenance in `working_method_reports` and unpromoted counts on `tillr view status` and Observatory. | 2026-11-30, designer, from an operator request | [§1.1](#11-tracked-repository-file-paired-with-sqlite-projection) | Yes (`2f1b0143`, `e38b97d2`) |
| <a id="D-WM2"></a>[`D-WM2`](#D-WM2) | **Designer's decision (from an operator request); the owner may overturn this.** Accept worker-reported `working_methods` on suspending `land` and `no_change` offers and `WORKING-METHODS:` JSON blocks before `RESULT: done` on footer runs (alongside Git edits and `tillr drain method record|promote`), settled single-writer by `tillr-drain` (`tools/tillr-drain/internal/workingmethods/`, `// tillr-arch: layer=0`, zero new `Loop` fields or mutexes) **only after** the reporting run's candidate passes verification and the gate and lands (or `no_change` verifies); workers never edit `config/tillr/working-methods.md` unasked or touch `.tillr/`. | 2026-11-30, designer, from an operator request | [§1.2](#12-writers-and-proof-of-work-settlement) | Yes (`98d3c7af`, `ad90f007`, `e38b97d2`) |
| <a id="D-WM3"></a>[`D-WM3`](#D-WM3) | **Designer's decision (from an operator request); the owner may overturn this.** Enforce per-note bounds (`method_key` `1..64` ASCII bytes, `summary` `<= 120`B, `commands` `1..8`, `paths` `0..16`, `symptom` `<= 160`B, `recipe` `<= 600`B and `<= 8` lines, `retire_when` `<= 200`B, max `3` per run, rejecting item/run IDs and scratch paths), deduplicate on `method_key` and normalized `(commands, recipe)`, cap rendered `### Recorded working methods` in `{{METHOD}}` at `2048`B (summarizing overflow to one-line index items with `drain.working-methods-over-budget`), escape with `quoteBriefLines` + `braceLiteralCount`, and record `working_method_deliveries` per staged run. | 2026-11-30, designer, from an operator request | [§2](#2-entry-schema-bounds-deduplication-and-brief-rendering-d-wm3), [§3](#3-brief-selection-and-delivery-tracking) | Yes (`2f1b0143`, `be021a61`) |
| <a id="D-WM4"></a>[`D-WM4`](#D-WM4) | **Designer's decision (from an operator request); the owner may overturn this.** Wire `CheckToolingObstacle` ahead of **both** `routeObstacle` (`obstacle_route.go`) and `holdToolingDefect` (`blocked.go` / `defect.go`) for suspending `obstacle` calls and `RESULT: blocked` footers: when an active method matches `(COMMAND, PATHS, EVIDENCE)` and `(item_id, method_key, content_hash)` is unseen in `working_method_deliveries`, return to the worker via `RefusalNoOp` (`ANSWER: obstacle-answer` on warm parked sessions, or returned continuation with pinned `{{METHOD}}` on footers) with zero `defect-*` item or hold; when already delivered, never loop - record `working_method_failures`, widen tracked `defect-*` fences to `[working_methods] file`, and escalate to `fileDefectItem` + `holdBehindDefect` (narrowed 2026-12-18 by designer's decision [`D-ETO2`](../design/ephemeral-tooling-obstacle-routing.md#D-ETO2), not yet built: for commands classified as ephemeral/ad-hoc by `IsEphemeralToolingCommand`, the already-delivered fallthrough records `working_method_failures` and demotion, then returns via `RefusalNoOp` with zero `defect-*` item instead of calling `fileDefectItem` + `holdBehindDefect`). | 2026-11-30, designer, from an operator request; narrowed 2026-12-18 | [§4](#4-pre-hold-obstacle-tooling-interception-and-escalation) | Yes (`05adcbc3`); `D-ETO2` narrowing not built |
| <a id="D-WM5"></a>[`D-WM5`](#D-WM5) | **Designer's decision (from an operator request); the owner may overturn this.** Retire methods deterministically with zero wall-clock TTL or FIFO count eviction: (1) section deletion in `config/tillr/working-methods.md` on `tillr item sync`, (2) landing of `defect-<hash>` covering the same `(COMMAND, PATHS)`, (3) informed-worker failure recorded in `working_method_failures` (per [`OQ-WM3`](#OQ-WM3)), and (4) `tillr drain method retire <method_key> --by <who> --reason <text>`. | 2026-11-30, designer, from an operator request | [§5](#5-event-driven-retirement-d-wm5) | Yes (`2f1b0143`, `ad90f007`, `05adcbc3`, `e38b97d2`) |
| <a id="D-WM6"></a>[`D-WM6`](#D-WM6) | **Designer's decision (from an operator request); the owner may overturn this.** Pin end-to-end brief carryover in `TestWorkingMethodRecordedByRunAppearsInLaterRunBrief` and pre-hold obstacle interception plus single-turn escalation in `TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold` (`tools/tillr-drain/drain/working_methods_test.go`), alongside `TestWorkingMethodsTrackedSyncAndRetirement` (`tools/tillr-drain/internal/workingmethods/workingmethods_test.go`) and `TestArchitecture`. | 2026-11-30, designer, from an operator request | [§6](#6-verification-d-wm6) | Yes (`be021a61`, `05adcbc3`, `e38b97d2`, `a81b3490`) |
