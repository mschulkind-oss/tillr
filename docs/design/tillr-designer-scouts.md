---
title: "What a designer reads, checks, and measures itself, and what goes to cheaper scouts"
status: draft
stage: DESIGN
updated: 2026-12-25
tags:
  - tillr
  - drain
  - design
  - scouts
  - subagents
  - planning
  - seats
summary: "Defines what a drain designer does directly (drafting, reading named files, checking its own page) and what goes to cheap read-only scouts (broad search, test suites, store and log measurement), with the measurement behind the split, tool limits that stop long shell searches on the most expensive model without blocking small tasks, and the same question answered for the plan seat. Tasks rs1 through rs5 are built on HEAD, which covers D-RD2 through D-RD5, OQ-RD1 and OQ-RD2 in full and D-RD1 except Pi's child-role allowlist and read-only tool ceiling. D-RD6 is partly built (heredoc-aware splitting, the literal file-write exemption, and git global-option skipping for policy-listed git commands are owed). D-RD7 (the Pi ceiling), D-RD8 (subagent hook exemption and Claude scout-route gating) and OQ-RD3 (Task rs6) are unbuilt. OQ-RD1 (Option A), OQ-RD2 (Option B), and OQ-RD3 (Option A) remain settled as designer's decisions under the open-question gate (owner may overturn), and OQ-SD1 is open for owner ruling on whether a tactical stopgap may drop the read-only open stage from config/tillr/workflows/scouted-design@v1.json (narrowing owner ruling OQ-IG2)."
next: "Owner answers OQ-SD1 on whether scouted-design@v1 keeps its open stage intact, drops open in place (narrowing OQ-IG2 to planned-build@v1), or retires scouted-design@v1 and design-from-scouts@v1 together. The unbuilt tasks in tillr-designer-scouts-plan.md (rs6 for OQ-RD3, rs7 for the D-RD6 remainder, rs8 for D-RD7, rs9 for D-RD8) are not held by OQ-SD1 under per-step question holds (OQ-PR8)."
depends-on:
  - tillr-planning-node-model-tiering.md
  - tillr-seat-profiles.md
  - ../reference/tillr-designer-sessions.md
  - tillr-design-document-check.md
  - tillr-graph-is-the-path.md
  - ../reference/tillr-per-step-question-holds.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "9098f2aad2d326625c23f73610ca3aa3f4d35384c347d29e5b7fac715ea1398f"
  open-oqs:
    - OQ-IG2
    - OQ-SD1
---

# Designers draft, read named files, and check their own page; broad search, test runs, and store measurements go to cheap scouts

**Status:** Partly built on `HEAD` (source read at `f7db9efc`, 2026-12-25; no tests run for this audit). Tasks `rs1` through `rs5` in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) are built, and four pieces of work remain.

**Built:**

- **[`D-RD3`](#D-RD3) (Task `rs1`: `6237e76a`, `f6cec8b7`):** Pi and Claude child-session models, tokens, tool counts and USD, plus parent read and non-check shell counts, reach `run.child-session`, `run.record`, `runs`, `tillr drain why` ([`item_spend.go`](../../tools/tillr-drain/internal/runhistory/item_spend.go)) and `tillr-view`. The live view and the stored record classify shell commands with the same prefix table.
- **[`D-RD1`](#D-RD1) and [`D-RD2`](#D-RD2) (Task `rs2`: `f998e4cf`):** a run-scoped `subagent-policy.json` ([`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go)) is applied by [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), and installed authoring skills load on Pi `design` runs. The one missing part of [`D-RD1`](#D-RD1) is Pi's child-role allowlist and read-only tool ceiling, owed under [`D-RD7`](#D-RD7).
- **[`D-RD5`](#D-RD5) (Task `rs3`: `a29ecca3`):** `conflict-design` runs get Tier-1 scouts and the two-step triage brief ([`conflict_triage.go`](../../tools/tillr-drain/internal/policy/conflict_triage.go), [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json)).
- **[`D-RD4`](#D-RD4):** `workflowProposalOnlyPredecessors` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) forwards the report of a predecessor that proposed nothing.
- **[`OQ-RD1`](#OQ-RD1) Option A (Task `rs4`: `f2d0dda7`, `ba3da96a`, `d751cbb0`):** `RequestDefaultWorkflow["design"]` in [`request.go`](../../tools/tillr-item/item/request.go) is `SingleWorkerWorkflow` (`"single-worker@v1"`), and `scouted-design@v1.json` stays intact.
- **[`OQ-RD2`](#OQ-RD2) Option B (Task `rs5`: `d2c51407`, `84cc1188`):** parent tool limits and the `scout_fallback` unlock are enforced on `design` runs.

**Not finished:**

- **[`D-RD6`](#D-RD6) is partly built (`2c2f2575`).** Both guards have the built-in `git status`/`diff`/`add`/`commit` floor and skip git global options before matching it. Task `rs7` owes the rest: heredoc-aware splitting, the literal file-write exemption, and the same option skipping for git commands listed in `uncapped_commands`.
- **[`D-RD7`](#D-RD7) is unbuilt** (Task `rs8`, [Section 4.4](#44-how-the-pi-adapter-enforces-the-child-allowlist-and-read-only-overrides-d-rd7)).
- **[`D-RD8`](#D-RD8) is unbuilt** (Task `rs9`, [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2)).
- **[`OQ-RD3`](#OQ-RD3) Option A is unbuilt** (Task `rs6`).

[`OQ-SD1`](#OQ-SD1) ([Section 10](#10-open-questions)) is open for owner ruling on whether a tactical stopgap may also drop `open` from `scouted-design@v1.json` in place. [`D-RD1`](#D-RD1) through [`D-RD8`](#D-RD8) and [`OQ-RD1`](#OQ-RD1) through [`OQ-RD3`](#OQ-RD3) are the designer's decisions, which the owner may overturn.

> **In short.** Before this design, a drain designer had unrestricted shell and search tools
> and no scout defaults, so it almost never delegated and did its searching at the price of the
> most expensive model. Today a filed design request starts by default in one warm session with
> scouts pinned to the cheap tier. The designer reads named files, writes Markdown and checks
> its own file directly, within limits on reads and on other shell calls, and sends broad
> search, test suites and store or log measurement to scouts. Tool limits enforce that split; a
> total lockout of reading would not. Some shell matching and child-tool enforcement is still
> owed.

**Why it matters.** A scout's whole bounded investigation costs less than half of one design
turn ([Section 1.3](#13-how-often-scouts-ran-and-what-each-unit-cost)), and every line of
raw search output read into the design session is billed again on each later turn.

**The shape.** One warm `design` session (`single-worker@v1`, [`OQ-RD1`](#OQ-RD1) Option A) with direct `read`, `write`, `edit`, uncapped narrow check and commit commands, a 10-call non-check shell budget and read cap with automatic scout-failure unlock ([`OQ-RD2`](#OQ-RD2) Option B), plus parallel read-only `scout` subagents pinned to the cheapest tier of the active seat policy ([`D-RD1`](#D-RD1)).

**Cost.** Retires or bypasses the separate `open` step of
[`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), restricts
the designer's tools and subagents in [`run-pi`](../../tools/tillr-run/backends/pi/run-pi)
and [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), and adds child-session
cost to the run record.

**Start at [Section 3](#3-division-of-labor-what-the-designer-does-itself-and-what-goes-to-scouts).**

**Needs your ruling:** [`OQ-SD1`](#OQ-SD1) - whether a tactical stopgap should drop the read-only `open` stage from [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) (narrowing owner ruling [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) to `planned-build@v1`), keep `scouted-design@v1` intact for explicit opt-in callers, or retire `scouted-design@v1` and `design-from-scouts@v1` together. Under per-step question holds ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)), [`OQ-SD1`](#OQ-SD1) holds only the stopgap work that depends on its answer; the unbuilt tasks in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) (`rs6` for [`OQ-RD3`](#OQ-RD3), `rs7` for the [`D-RD6`](#D-RD6) remainder, `rs8` for [`D-RD7`](#D-RD7), and `rs9` for [`D-RD8`](#D-RD8)) do not depend on [`OQ-SD1`](#OQ-SD1) and are not held by it. [`D-RD1`](#D-RD1) through [`D-RD8`](#D-RD8) and [`OQ-RD1`](#OQ-RD1) through [`OQ-RD3`](#OQ-RD3) are designer's decisions that the owner may overturn.

**Reads with:** [Implementation plan](./tillr-designer-scouts-plan.md),
[planning and model tiering](./tillr-planning-node-model-tiering.md),
[named drain seat profiles](./tillr-seat-profiles.md),
[designer sessions](../reference/tillr-designer-sessions.md#the-desk) (warm document desks),
[the design document check](./tillr-design-document-check.md),
[per-step question holds](../reference/tillr-per-step-question-holds.md), and
[plan step and seat selection](./tillr-plan-step-and-seat-selection.md).

**Terms.** A **scout** is a read-only subagent on the cheapest model tier that answers a
bounded question and returns locators. **Tier 1, 2 and 3** are the cheap, mid and most
expensive model tiers a seat policy assigns; this document names tiers, never models.

---

## 1. What the 2026-11-18 and 2026-11-19 run records show

The split rests on one measurement: every `design`, `scout` and `plan` run in the store over
a two-day window, with tool calls counted from each run's event stream.

### 1.1 Sample windows and seat totals

| Seat | Runs | Parent tool calls | Runs that called a subagent | Runs that proposed a graph |
| :--- | ---: | ---: | ---: | ---: |
| `design` | 178 | 8,653 | 1 | 1 |
| `scout` | 50 | 1,417 | 0 | 0 |
| `plan` | 99 | 12,545 | 0 | 22 |

### 1.2 Where `design` runs and tool calls went

Of the 178 `design` runs, 159 were single-run dispatches (97 of them `conflict-design`), and
those carried 89% of the seat's spend. Only 19 ran inside a multi-node design workflow. The
seat made 4,548 shell calls and 3,787 file reads in the parent session. Classified by intent,
the shell calls were:

- **Search and history inspection:** 76%.
- **Document checks (`uvx vantage-check`):** 12%.
- **Code tests and gate scripts:** 11%, nearly all in `conflict-design` runs reproducing a
  worker's failure.
- **Staging and commits:** 4%.
- **Store and log measurement scripts:** 3%.

(Compound shell lines put a few calls in two categories.)

### 1.3 How often scouts ran, and what each unit cost

1. **Workflow scouts:** 1 of 9 `open` runs proposed scouts. The writer that followed still
   made 139 read and shell calls of its own.
2. **In-session scouts:** 1 of 178 `design` runs called a subagent. Its scouts ran on the
   interactive default model, a tier above the scout tier, because nothing pinned them.
3. **Unit cost:** a bounded scout run averaged $0.029 for about 13 turns; a `design` turn
   averaged $0.066. Per turn, the designer cost about 30 times the scout.

### 1.4 What could not be measured

1. **Child-session spend.** During the 2026-11-18 and 2026-11-19 sample window,
   [`extract-report`](../../tools/tillr-run/backends/pi/extract-report)
   ([`report.go`](../../tools/tillr-run/extract/report.go)) summed only the parent session's
   turns and [`progress.go`](../../tools/tillr-run/run/progress.go) recorded only Pi child
   clocks, roles and turn counts (`run.child-session`), so subagent token and USD spend was
   absent from the store's totals. [`D-RD3`](#D-RD3) (`6237e76a`) has since added child-session
   model, token, tool-call and USD rollup into `run.child-session`, `run.record`, `runs`,
   `tillr drain why` and `tillr-view`.
2. **Tool counts on runs that left no event stream.**
   [`bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) traces only shell subprocesses.
3. **Billing.** Run costs are a client-side estimate at list prices.
4. **Document quality.** With one workflow-scouted and one subagent-scouted item, the records
   show that scouts go unused and what each unit costs; they cannot compare the quality of
   the resulting documents.

---

## 2. Today's drain workflow compared with interactive design

On 2026-11-20 ([`OQ-PR14`](../tillr/decision-provenance-review.md#decision-ledger)), the owner
ruled that no cheap model rewrites wording inside human-read design documents (*"B, already
settled by [OQ-QM1](./tillr-queue-mirrors-designs.md#OQ-QM1); confirm: human-read design
documents hold no build steps, so no cheap model rewrites wording inside them"*), and an earlier 2026-10-22 interactive-design note (recorded
only as an unquoted designer paraphrase before this repository's history) kept Markdown
drafting and single-file checks in the designer's own session while restricting delegation to
read-only scouts, because delegating prose to a separate writer and checks to a verifier spent
turns on coordination and flattened the author's judgment. An interactive design session
follows that split. When this design was written the drain differed in five ways; the last
column also says what has changed since:

| Dimension | Interactive design | The drain |
| :--- | :--- | :--- |
| **Session continuity** | One warm session holds framing, trade-offs, scout questions and drafting. | Previously two cold sessions, `open` then `write`, separated by a drain pass; now [`OQ-RD1`](#OQ-RD1) (Task `rs4`) starts filed design requests in one session by default, and only `scouted-design@v1` keeps the two. |
| **When scouts are dispatched** | On demand: the designer reads a few named documents, finds specific unknowns, and dispatches parallel scouts. | Previously up front: `open` had to commit to a scout graph before drafting began, as it still does in `scouted-design@v1`; now the default single session launches scouts when a gap appears. |
| **Parent tools** | Direct `read`, `write`, `edit` and subagents; no open-ended shell search. | Previously `run-pi` passed no tool restriction, so shell, search and scripting tools were all present; now [`OQ-RD2`](#OQ-RD2) (Task `rs5`) strips the search and script tools and caps other shell calls and reads. |
| **Authoring skills** | The design and Markdown style skills are loaded when installed. | Previously `--no-skills` only; now [`D-RD2`](#D-RD2) (`f998e4cf`) keeps `--no-skills` for blanket discovery while passing explicit `--skill` paths for installed `design-doc`, `vantage-docs`, and `tillr-designs` on `design` runs. |
| **Scout model** | The cheap read-only tier. | Previously the interactive default, unpinned; now [`D-RD1`](#D-RD1) (`f998e4cf`) pins read-only child roles to the policy's Tier-1 `scout` seat via `subagent-policy.json`. |

The drain's two-node workflow also covered only a minority of the measured design spend
([Section 1.2](#12-where-design-runs-and-tool-calls-went)), so the fix had to reach single-run
and `conflict-design` dispatches too.

---

## 3. Division of labor: what the designer does itself and what goes to scouts

Four principles:

- **P1: keep bulk intermediate text out of the designer's context.** Scouts absorb search
  noise in disposable contexts and return compact, cited tables.
- **P2: never delegate synthesis, prose, or the framing of an open question.**
- **P3: keep a no-delegation path for named files and single-file checks.** A subagent adds
  30 to 90 seconds of wall time; reading a file the brief names, or checking the file just
  written, is cheaper and more accurate in the session.
- **P4: scouts return locators, never bare assertions:** repo-relative paths, heading or
  symbol names, commands run and sample counts, so the designer can read any claim that
  carries weight.

### 3.1 The five activities, split cleanly

| Activity | The designer does itself | Goes to read-only scouts | Why the boundary sits here |
| :--- | :--- | :--- | :--- |
| **Drafting and revising** | All of it: design documents, ledgers, open questions, conflict resolutions. | None. | Prose and trade-off framing are inseparable from the design judgment. |
| **Reading the tree** | Named files, typically one to ten: the target, files the brief names, direct `depends-on` designs, and passages a scout flagged. | Broad surveys of six or more unknown files: behavior tables across packages, sweeps of other ledgers, call chains across modules. | A direct read of a known file keeps exact wording; a twenty-file survey fills the expensive context with facts a scout summarizes. |
| **Searching** | Up to 10 non-check shell calls (warning at 6) for quick status or single-symbol checks ([`OQ-RD2`](#OQ-RD2) Option B). | All broad discovery and negative-claim proofs: repo-wide searches, id collision checks, history archaeology, directory walks. | Search is three quarters of the designer's shell use; one parallel scout batch replaces many serial turns. |
| **Measuring** | Specifying the metric (population, window, denominator, caveats) and reading the table; a one-command spot check. | Writing and iterating on measurement scripts over the store and logs. | Working out schemas and log shapes takes many turns, which cost far less on a scout. |
| **Running checks** | Checks on its own diff: `uvx vantage-check` on the target, the fast document gate checks, status, add, commit, land. | Heavy or repo-wide suites, and reproducing a code or test failure during `conflict-design`. | Delegating a single-file check adds a separate verifier round-trip; running suites in the session is the measured waste. |

### 3.2 Applying the split to `conflict-design` (60% of `design` spend)

`conflict-design` runs carried 60% of the seat's measured spend, made no scout calls, and ran
484 of the seat's 501 test and gate commands. Committing `conflict-design` answers run as the
`answer` stage of [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json)
([the conflict-answer check](../reference/tillr-conflict-answer-check.md)), pairing in-session `scout`
subagents during drafting with a post-commit `check` on `review` against the live tree (whose
passing `check` artifact on `head_sha` satisfies
[OQ-RJ4](./tillr-review-rules.md#decision-ledger)'s fact-and-ledger audit without running `review`
twice, and whose `answer-contradiction` refusal returns to `answer`'s warm session under
[`D-JL9`](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)).
Under [`D-RD5`](#D-RD5), both single-turn `conflict-design` dispatches
([`blocked.go`](../../tools/tillr-drain/drain/blocked.go),
[`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)) and the `answer` stage of
`conflict-answer@v1` get the same Tier-1 scouts and a two-step triage:

1. Read the conflict brief, the item's design document and up to four named files in the
   session. If those settle the conflict, resolve it with no subagent.
2. If diagnosis needs a test reproduced, callers checked across packages, or other ledgers
   audited, launch one parallel scout batch, then write the resolution in the session.

---

## 4. Enforcement versus instruction, specific limits, and avoiding delegation handcuffing

### 4.1 Why instruction alone is not enough, and why a lockout is worse

1. **Instruction alone yields almost no delegation.** The design workflow already told
   designers to use scouts; with unrestricted search tools beside them, 176 of 178 runs did
   not.
2. **Delegation handcuffing** *(coined here)*: restricting a high-judgment agent's direct
   read or check tools so tightly that it spends more turns and wall time briefing subagents
   than the small task would have cost directly. It is not healthy parallel fan-out on a
   broad search. Removing `read` forces a round trip to read a short file, and because scouts
   summarize, a designer that cannot read the passage where an edge case lives asks several
   follow-up rounds instead.

### 4.2 Comparing the enforcement postures ([OQ-RD1](#OQ-RD1), [OQ-RD2](#OQ-RD2))

**Session topology ([OQ-RD1](#OQ-RD1), Option A - designer's decision).** Retiring the
separate read-only `open` node as the default for design requests
(`RequestDefaultWorkflow["design"] = "single-worker@v1"`, matching [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1)
and the owner's [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2) retirement of upfront cold planning on build requests) lets a
design item start in one warm writing session that calls scouts when a gap appears, while
keeping [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json),
[`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and
`workflowProposalOnlyPredecessors` intact for in-flight and opt-in graphs.

**Tool limits on the `design` seat ([OQ-RD2](#OQ-RD2), Option B - designer's decision).**
Under every option, `D-RD1` limits the designer's subagents to read-only kinds with the scout
pinned to Tier 1, and `D-RD2` loads the authoring skills. Option B is chosen to stop 40-turn
frontier shell crawls mechanically without handcuffing small two-file checks:

| Posture | Parent tools | Limits | Risk of the designer searching itself | Risk of handcuffing |
| :--- | :--- | :--- | :--- | :--- |
| **A: a check-and-commit tool, no raw shell** *(rejected)* | `read`, `write`, `edit`, subagents, landing and obstacle calls, and one narrow tool for document checks and commits | No arbitrary shell. A warning at 15 direct reads without a scout call; a cap of 30 until a scout batch completes. | Lowest | Moderate: even a one-pattern search needs a scout. |
| **B: shell kept, search and script tools removed, a 10-call search budget** *(chosen, [`OQ-RD2`](#OQ-RD2))* | `read`, `write`, `edit`, shell, subagents, landing and obstacle calls | Dedicated search, script and background tools (`grep`, `find`, `ls`, `codemode`, `background_task`) are stripped. Document checks (`uvx vantage-check`, fast doc gate checks) and `git status`, `diff`, `add`, `commit`, `hash-object` are uncapped. Every other shell call warns at 6 and is refused after 10, with a message saying how to batch a scout call. Direct reads warn at 15, cap at 30, plus 15 per completed scout batch. | Low | Very low: small edits and quick conflict checks finish with no scout. |
| **C: instructions and Tier-1 scout defaults only** *(rejected)* | Unchanged | None; relies on guidance and the run record (`D-RD3`). | High | None |

**What the policy leaves uncapped today.** `DesignUncappedCommands` ([`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go)) holds the document checks and git commands of Option B plus seven later additions: `git merge`, `git rebase`, `git rev-parse` and `git cherry-pick` (`cc28d019`), then `git log`, `go test` and `just test` (`1b1c080b`). These additions change what the guard refuses, not the division of labor: [Section 3.1](#31-the-five-activities-split-cleanly) still sends heavy suites to scouts, by instruction rather than by cap. The parent shell counts of [`D-RD3`](#D-RD3) keep the original 14 prefixes, so the seven additions count there as non-check calls.

**Uncapped git bookkeeping and literal file-write matching ([`D-RD6`](#D-RD6) - designer's decision from an operator request; owner may overturn; partly built).** As first shipped, strict per-line prefix matching in `isUncappedCommand` ([`design-guard.ts`](../../tools/tillr-run/backends/pi/design-guard.ts)) and `IsUncappedShellCommand` ([`design_guard.go`](../../tools/tillr-run/claude/design_guard.go)) capped worktree `git -C <dir>` calls, heredoc commit messages, and chained write-and-commit commands. `2c2f2575` fixed the first of these for the four bookkeeping commands; the other two are still capped. Under [`D-RD6`](#D-RD6), both guards preserve [`OQ-RD2`](#OQ-RD2) Option B's cap on search and script calls while applying four matching rules, each marked with its state at `f7db9efc`:

1. **Built-in git bookkeeping floor (built):** `git status`, `git diff`, `git add`, and `git commit` are always uncapped by the guard in addition to `uncapped_commands`, even if a policy omits them.
2. **Git global-option normalization (built for the floor, owed for `uncapped_commands`):** Before matching `git <subcommand>` against the built-in floor or `uncapped_commands`, skip leading git global options - value-taking options (`-C`, `-c`, `--git-dir`, `--work-tree`, `--namespace`, `--super-prefix`, `--config-env`, `--exec-path`, in both separate-argument and attached `=`/`-C<dir>`/`-c<k>=<v>` forms) and boolean flags (`-p`, `--paginate`, `-P`, `--no-pager`, `--no-replace-objects`, `--bare`, `--literal-pathspecs`, `--glob-pathspecs`, `--noglob-pathspecs`, `--icase-pathspecs`, `--no-optional-locks`, `--no-advice`). Thus `git -C <worktree> add` and `git --no-pager diff` are uncapped, and `git -C <worktree> grep` remains capped. A git command the policy lists gets the same answer with or without global options: `git log` is listed today, so `git -C <worktree> log` is to be uncapped too, but both guards still cap it.
3. **Heredoc-aware segment splitting (owed):** `splitShellSegments` and `SplitShellSegments` track pending heredocs (`<<`, `<<-`, bare or quoted delimiter) and attach each heredoc body (up to its closing delimiter line, stripping leading tabs for `<<-`) to its declaring segment rather than splitting body lines on `\n`, so commands such as `git commit -F - <<'EOF' ... EOF` stay one segment.
4. **Pure literal file-write segments (owed):** A segment with no command substitution (`$(` or backtick outside single quotes on the header line, or inside an unquoted heredoc body; quoted heredocs `<<'EOF'` / `<<"EOF"` do not expand substitutions in POSIX shell) is uncapped standalone or chained via `&&`, `||`, `;`, or `\n` with `cd` and uncapped commands when its header is one of: `cat` with both an output redirect (`>`/`>>`) and a heredoc (`<<`/`<<-`) in either order and no positional input file arguments; `tee` (with optional `-a` and target path(s)) with a heredoc (`<<`/`<<-`); or `printf` / `echo` with an output redirect (`>`/`>>`).

Pipelines (`|`) continue to split into separate segments that must each be uncapped, so `git status | rg foo`, `git -C . diff | grep bar`, and `rg foo | tee out` stay capped. Arbitrary script or search chains (`python3 -c '...' > out.json && git add ... && git commit`, `rg foo > out && git add out && git commit`), disk-reading `cat <file> > <out>`, and write segments containing command substitution (`$(...)` or backticks) also remain capped under [`OQ-RD2`](#OQ-RD2) Option B.

**Exempting subagent tool calls in the design guard and gating Claude guard installation on a registered `scout` agent ([`D-RD8`](#D-RD8) - designer's decision from an operator request; owner may overturn; unbuilt).** [`OQ-RD2`](#OQ-RD2) Option B restricts only the **parent** `design` session; Tier-1 read-only scouts must keep their search tools (`Read`, `Grep`, `Glob` in [`run-claude`](../../tools/tillr-run/backends/claude/run-claude)'s `--agents` definitions, and the read-only child tool list in [Section 4.4](#44-how-the-pi-adapter-enforces-the-child-allowlist-and-read-only-overrides-d-rd7) for Pi) and intentionally have no `Agent` / `subagent` tool so they cannot spawn nested scouts ([Section 6](#6-alternatives-considered)). On `HEAD` (`f7db9efc`), `runDesignGuardPreToolUse` and `runDesignGuardPostToolUse` in [`tools/tillr-run/claude/design_guard.go`](../../tools/tillr-run/claude/design_guard.go) try to exempt subagent calls by checking only `strField(event, "parent_tool_use_id") != ""`. In Claude Code, however, `parent_tool_use_id` is a `stream-json` message field, whereas `PreToolUse` and `PostToolUse` hook stdin JSON events firing from inside a subagent carry **`agent_id`** (alongside `agent_type`, which can also appear without `agent_id` on the main thread of a `--agent` session). As a result, `claude-design-guard` treats every `scout` subagent `Grep` or `Glob` call as a parent call, denies it with `Tool "Grep" is disabled on design-seat runs. Use parallel Tier-1 scouts instead: ...`, and counts `scout` subagent `Read` calls against the parent's `DesignGuardState.ReadCount` counter (and would likewise deny other stripped tools or count `Bash` against `DesignGuardState.ShellCount` on any subagent carrying them). In addition, [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) installs `claude-design-guard` hooks and `--disallowedTools` even when `subagent-policy.json` carries no `claude` route with a model for `scout` and `agents_json` therefore omits `scout`. Under [`D-RD8`](#D-RD8), [`OQ-RD2`](#OQ-RD2) Option B's parent tool stripping and scout refusal wording stay unchanged, and the adapters are to enforce three subagent-exemption and availability rules:

1. **Claude hook subagent check (`tools/tillr-run/claude/design_guard.go`):** Both `runDesignGuardPreToolUse` and `runDesignGuardPostToolUse` exit `0` without denying or mutating `DesignGuardState` whenever `strField(event, "agent_id") != "" || strField(event, "parent_tool_use_id") != ""` (keeping `parent_tool_use_id` for host compatibility). Do **not** exempt on `agent_type` alone when `agent_id` is absent, so a main-thread session started with `--agent` stays guarded.
2. **Claude adapter scout-route gate (`tools/tillr-run/backends/claude/run-claude`):** Install `claude-design-guard` hooks (`guard_settings` / `claude-design-guard prepare`) and parent `--disallowedTools` from `parent_limits` only when `agents_json` actually registers `"scout"` (i.e., `subagent-policy.json` provides a `claude` adapter route with a non-empty `model` for `scout`), so the hook never denies parent tools while advertising an unregistered `subagent_type: "scout"`.
3. **Pi subagent-child defensive guard (`tools/tillr-run/backends/pi/design-guard.ts`):** `designGuardExtension` returns early without attaching `tool_call` or `tool_result` handlers when `process.env.PI_SUBAGENT_CHILD` is non-empty (matching the child marker scrubbed for top-level lanes by `pi_prepare_harness_env` in [`tools/tillr-run/backends/pi/pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh)), so a Pi child process inheriting `TILLR_SUBAGENT_POLICY_FILE` or `BOARD_DRAIN_BRIEF` can never enforce parent caps.

### 4.3 Edge cases, invariants, and observable completion

- **Small items.** An item naming one to three files with no measurement owed completes with
  no scout call. The brief discourages scouts when nothing is unknown.
- **Scout failure.** Each subagent call carries a 300-second timeout. If a scout errors or
  returns nothing after one retry on the seat's fallback chain, the guard of
  [`OQ-RD2`](#OQ-RD2) Option B unlocks the parent's own read and shell for that run and
  records `scout_fallback: true` on the run record, so the designer never deadlocks.
- **One writer.** Every child of a `design` run is read-only. The parent is the sole writer
  of the lane worktree and its progress file. Scouts launch in one parallel call, at most
  four per batch.
- **Runs in flight.** Tool settings apply when the harness process starts. A live run
  finishes under the settings it started with; a resumed
  [designer desk](../reference/tillr-designer-sessions.md#the-desk) session takes the new
  tools on its next turn.
- **Forbidden.** A `design` run never spawns a writing subagent or a Tier-3 child, never
  drops child totals from the run record, and never runs the full local gate inside a lane.
- **What done looks like (`D-RD3`).** The run record and `tillr drain why` show parent and
  child token and cost totals, the number of child runs, and the parent's read and non-check
  shell counts, so both too little and too much delegation are visible.

### 4.4 How the Pi adapter enforces the child allowlist and read-only overrides (`D-RD7`)

This section settles how [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) delivers the
staged child-role allowlist and per-role overrides to Pi. It is the designer's decision
([`D-RD7`](#D-RD7)), which the owner may overturn.

**What `HEAD` does (`f7db9efc`, 2026-12-25).** [`D-RD7`](#D-RD7) is unbuilt. `run-pi` turns the staged
`subagent-policy.json` into the `--subagents-model-settings` value (per-role model pins,
thinking levels and strict `modelScope`). It writes `allowedAgents` only into a scratch copy,
`subagent-run-settings.json`, which Pi never reads. The only Pi extension that reads the
staged policy, [`design-guard.ts`](../../tools/tillr-run/backends/pi/design-guard.ts), loads
only when the policy carries `parent_limits`, and `CompileSubagentPolicy` in
[`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go) sets those
limits on `design` runs only. So a read-only `plan` run has no child-role restriction at all.
The roles themselves are not all read-only either: in the installed pi-subagents builtin
agent files, `scout` lists `write` and `bash` among its tools and `researcher` lists `write`.
`rg -c "agentOverrides|CapabilityCeiling" tools/tillr-run/backends/pi/` returns nothing on
`HEAD`.

**The channels Pi offers.** pi-subagents' `docs/extension-api.md` and `docs/agents.md`
describe four ways to shape a child:

| Channel | What it carries | Verdict |
| :--- | :--- | :--- |
| `--subagents-model-settings` ("Session-local model settings") | Per-role model pins, per-role thinking levels and strict `modelScope`. The decoder is strict and rejects unknown keys. The public page lists five required keys; the installed decoder's key list, `SESSION_MODEL_SETTINGS_KEYS` in pi-subagents `src/shared/session-model-settings.ts`, also accepts an optional sixth key, `thinking`, typed on `SessionModelSettingsV1` as optional per-role thinking levels. Strict scope is checked first when pi-subagents resolves a child's model at launch, before the child starts (`enforceModelScopes` in `src/runs/shared/model-resolution.ts` throws on a strict violation), and again when the child session opens and at every SDK dispatch. | **Kept** for model and thinking. No `agentOverrides` key is ever added to this value; `assertSessionModelSettingsV1` in [`backends_subagent_policy_test.go`](../../tools/tillr-run/backends_subagent_policy_test.go) already asserts its absence there, and that assertion stays true. |
| A session capability ceiling (`registerSubagentCapabilityCeiling`, "Capability ceilings") | `allowedAgents` and `allowedTools`, applied when pi-subagents resolves each child launch, carried to nested, background and workflow children, and refusing a role outside the list before spawn. | **Chosen** for the role allowlist and the read-only tool list. |
| `subagents.agentOverrides` in Pi settings files | Per-agent `model`, `thinking`, `tools` and other fields. | **Rejected:** the user settings file must not change, and a project `.pi/settings.json` would write into the lane worktree. |
| Runtime-registered agents ("Runtime agent registration") | New agent definitions, taking only model fields from overrides. | **Rejected:** the allowed names `scout`, `researcher` and `evidence-auditor` would collide with the builtins. |

**The decision.**

1. **The generated `agentOverrides` map.** For each staged allowed role that has a usable Pi
   route, `run-pi` generates an entry with `model` (the role's first Pi route, the Tier-1
   `scout` seat), `thinking` (that route's effort, when set) and `tools` (the read-only child
   tool list below). The map is written into the run-scoped document beside `allowedAgents`.
   It reaches Pi through two channels. `model` goes into the model-settings value's `roles`
   and `thinking` into its optional `thinking` key, as `run-pi` already does; the key is
   emitted only when some role's route sets an effort, and
   `TestPiAdapterSubagentPolicyAndDesignSkills` asserts both cases. `tools` goes through the
   capability ceiling's `allowedTools`. A Pi whose decoder lacks the `thinking` key rejects
   the whole value with a repair hint, so the run stops rather than running unpinned.
2. **The read-only child tool list.** The adapter owns one fixed list: `read`, `grep`,
   `find`, `ls`, `bash`, `web_search`, `fetch_content`, `get_search_content`,
   `source_check` and `contact_supervisor`. It excludes every file-editing and delegation
   tool (`write`, `edit`, `subagent`). pi-subagents intersects this list with each role's
   own tools at launch, so `scout` loses `write` and `researcher` loses `write`. `bash` stays
   because [Section 3.1](#31-the-five-activities-split-cleanly) sends test suites and
   measurement scripts to scouts. A shell can still write files, so for shell commands the
   one-writer rule of [Section 4.3](#43-edge-cases-invariants-and-observable-completion)
   rests on the scout's instructions, as it does for the read-only `test-run` seat.
3. **Where the check runs.** A small run-scoped Pi extension, separate from
   `design-guard.ts`, registers the ceiling at session start under the session id with
   source `tillr-subagent-policy`. `run-pi` loads it on every run with a readable
   `subagent-policy.json`, whether or not the policy carries `parent_limits`. `allowedAgents`
   is the set of roles that received a model pin. When no role has a usable Pi route, the
   list is empty and the run launches no children; the scout-failure unlock of
   [`OQ-RD2`](#OQ-RD2) still returns reads to a `design` parent. The role check therefore runs
   where pi-subagents resolves the child, so a scripted workflow that picks `worker` is
   refused before spawn. The model check runs at the same point: pi-subagents resolves each
   child's model against the strict per-role and global `modelScope` before it starts the
   child, so a workflow child that names or inherits an out-of-scope model is refused before
   launch and before any API call. The session-opening and SDK-dispatch checks stay as later
   layers and are not what this item relies on. A check that inspects only the fields of a
   `subagent` call is not the enforcement point, because a workflow script picks its children
   itself. If the build finds a workflow launch path in the installed pi-subagents that starts
   a child before resolving its model, that gap is fixed in the pi-subagents fork, not
   accepted here.
4. **No silent fallback.** When pi-subagents is active and the ceiling cannot be registered,
   the extension stops the run before its first model turn with a named error. A host
   without pi-subagents has no child launch to restrict and runs as before. Nothing writes
   `$PI_CODING_AGENT_DIR/settings.json`.
5. **What the build proves.** Hermetic tests in [`tools/tillr-run`](../../tools/tillr-run/)
   with no live model: a staged read-only `plan` policy with no `parent_limits` loads the
   ceiling extension and writes `allowedAgents` and `agentOverrides` into the run-scoped
   document; a scripted workflow child selecting a role outside the list is refused before
   launch; a scripted workflow child selecting a model outside scope is refused before launch,
   with no child process started and no provider call made; the settings
   file's bytes are unchanged; and the model-settings value still has no `agentOverrides`
   key. `TestArchitecture`, the design-lane adapter tests and `just pack-sync` keep passing.

---

## 5. How this fits the plan-step and seat-selection design, and the rule for the `plan` seat

### 5.1 Alignment with plan step and seat selection

[Plan step and seat selection](./tillr-plan-step-and-seat-selection.md) reaches the same
shape for `planned-build@v1`:

1. **The same two-session handoff.** A `plan` node that proposes no split and an `open` node
   that proposes no scouts are the same case. Retiring the upfront node in each gives one
   warm session that fans out only when the code warrants it. For any multi-stage workflow
   that remains, `D-RD4` carries the predecessor's report forward.
2. **One child-policy source.** Build fan-out and design scouting both use one child-policy
   file that the drain compiles at staging from the active
   [seat policy](./tillr-seat-profiles.md) and that both adapters enforce. No adapter
   hard-codes a model name.
3. **More `conflict-design` traffic.** Letting a filed request escalate from `build` to
   `design` replaces build retries with `conflict-design` runs, which is why `D-RD5` matters.

### 5.2 Answering the same question for the `plan` seat ([OQ-RD3](#OQ-RD3))

The 99 measured `plan` runs made 12,545 parent tool calls, about 151 per logged run, and no
subagent call. With [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2) retiring
`planned-build@v1` for build requests while keeping it for mirrored accepted designs on
`seat = "plan"`, [`OQ-RD3`](#OQ-RD3) (Option A - designer's decision under the
[open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents);
owner may overturn) matches parent tool rules to the planner's model tier:

| Planning context | Tier | Does itself | Goes to Tier-1 scouts | Enforcement |
| :--- | :--- | :--- | :--- | :--- |
| A companion-plan writer, or a builder orienting on its first turn | Tier 2 | Reads the target packages, verifies symbols, runs targeted tests, writes the plan or the code. | Parallel surveys only when a design spans three or more packages. | Instructions and the model ceiling of `D-RD1`; no read or shell cap. The price gap to Tier 1 is narrow and exact code mapping is the deliverable. |
| An upfront `plan` node kept in [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) | Tier 3 | Reads the item, its design and up to ten boundary files; chooses the split. | All broad file discovery, caller enumeration and test mapping, in one scout batch. | The same bounds as `design` ([`OQ-RD2`](#OQ-RD2) Option B). |

---

## 6. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Lock the designer out of reading and writing; delegate prose to a writer and checks to a verifier | Rejected: conflicts with [`OQ-PR14`](../tillr/decision-provenance-review.md#decision-ledger) (*"human-read design documents hold no build steps, so no cheap model rewrites wording inside them"*, 2026-11-20) and spends turns coordinating a writer and verifier instead of holding one coherent argument. |
| Keep the `open` node and force it to spawn scouts every time | Rejected: adds a pass of latency per stage, forces decomposition before the designer knows the questions, and leaves the writer cold when follow-up questions arise. |
| Let `design` spawn writing subagents or nested scouts | Rejected: breaks single-writer ownership of the lane worktree and blurs design with implementation. |
| Cap total `design` turns | Rejected: conflicts with `R1` of [the graph design](./tillr-graph-is-the-path.md) (no attempt counts, retry budgets, or arbitrary turn limits), and a cap would stop a long document mid-write. |

---

## 7. What this does not cover

- Which model a policy assigns to `design`, `plan` or `scout`
  ([named drain seat profiles](./tillr-seat-profiles.md)).
- Style compliance or review of a design after commit
  ([the design document check](./tillr-design-document-check.md),
  [diff review before landing](./tillr-diff-review.md)).
- Whether `planned-build@v1` is kept
  ([plan step and seat selection](./tillr-plan-step-and-seat-selection.md)).
- [`run-native`](../../tools/tillr-run/backends/native/run-native), which intentionally spawns
  no nested subagents inside a worker process
  ([the native agent backend](./tillr-native-agent-backend.md#13-what-the-native-agent-backend-is-not));
  [`D-RD1`](#D-RD1) through [`D-RD3`](#D-RD3) govern subagent-capable CLI harnesses
  ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and
  [`run-claude`](../../tools/tillr-run/backends/claude/run-claude)).
- Requiring human-authored designs to be written with a skill
  ([per-step question holds](../reference/tillr-per-step-question-holds.md)) or failing on standalone
  installs that lack personal skill packs
  ([installing tillr outside yolo](./installing-tillr-outside-yolo.md)); [`D-RD2`](#D-RD2)
  loads installed authoring skills when present on disk and skips absent ones cleanly.
- Interactive design sessions outside the drain; [`D-RD2`](#D-RD2) keeps the two tool surfaces
  consistent where those skills are installed.

---

## 8. Sequencing and amendments owed

[`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) stages nine single-commit
tasks (`rs1` through `rs9`). Tasks `rs1` through `rs5` are built on `HEAD`; `rs6` through `rs9`
are not. With [`OQ-RD1`](#OQ-RD1) (Option A), [`OQ-RD2`](#OQ-RD2) (Option B), and
[`OQ-RD3`](#OQ-RD3) (Option A) settled as designer's decisions under the
[open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents),
no plan task waits on an open question (only the separate `scouted-design@v1` stopgap request
waits on [`OQ-SD1`](#OQ-SD1) under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)):

1. **Child-session totals in the run record (`rs1`, [`D-RD3`](#D-RD3); built in `6237e76a`
   and `f6cec8b7`)**,
   first, so every later change is measured with child spend included across
   [`progress.go`](../../tools/tillr-run/run/progress.go),
   [`report.go`](../../tools/tillr-run/extract/report.go), `runs`, `tillr drain why` and
   `tillr-view`.
2. **Run-scoped subagent tiers and authoring skills (`rs2`, [`D-RD1`](#D-RD1),
   [`D-RD2`](#D-RD2); built in `f998e4cf`, with Pi's child ceiling moved to
   `rs8`)** compiled from the active seat policy in
   `tools/tillr-drain/internal/policy/` and enforced in
   [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and
   [`run-claude`](../../tools/tillr-run/backends/claude/run-claude).
3. **`conflict-design` Tier-1 scout triage (`rs3`, [`D-RD5`](#D-RD5); built in `a29ecca3`)** across
   single-turn `conflict-design` runs and the `answer` stage of
   [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json).
4. **Design-workflow session topology (`rs4`, [`OQ-RD1`](#OQ-RD1) Option A; built in
   `f2d0dda7`, `ba3da96a`, `d751cbb0`).**
5. **Parent tool limits and scout-failure unlock on `design` (`rs5`, [`OQ-RD2`](#OQ-RD2)
   Option B; built in `d2c51407`, `84cc1188`).**
6. **`plan`-seat reading and scout rules plus cross-document links (`rs6`, [`OQ-RD2`](#OQ-RD2)
   Option B and [`OQ-RD3`](#OQ-RD3) Option A; unbuilt).**
7. **Heredoc, literal file-write and policy-listed git matching in both guards (`rs7`; unbuilt).** This is
   the remainder of [`D-RD6`](#D-RD6), whose first part landed in `2c2f2575`.
8. **Pi child-role allowlist and read-only tool ceiling (`rs8`, [`D-RD7`](#D-RD7); unbuilt).**
9. **Subagent hook exemption and Claude scout-route gate (`rs9`, [`D-RD8`](#D-RD8); unbuilt),**
   after `rs7` because both edit the two guards.

When `rs6` lands, [planning and model tiering](./tillr-planning-node-model-tiering.md) links
[Section 5.2](#52-answering-the-same-question-for-the-plan-seat-oq-rd3).

---

## 9. Risks

| Risk | Mitigation |
| :--- | :--- |
| A designer hits the search cap mid-investigation and writes a thin design | The refusal names the scout call to make; reads, document checks and commits stay uncapped; a failed scout unlocks the parent's shell. |
| A scout misses an invariant or misreads a control path | Scouts return locators (`P4`), and the designer reads every passage that carries weight. |
| Designers over-delegate small edits | The no-scout path of [Section 3.1](#31-the-five-activities-split-cleanly) and option B. |
| A provider rate-limits parallel scout bursts | Batches are capped at four and use the seat's fallback chain. |
| Child spend grows unseen | [`D-RD3`](#D-RD3) (`rs1`) ships before the tool limits. |

---

## 10. Open Questions

A filed tactical stopgap request asks to remove or bypass the unused Neon `open` stage of [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) (citing `0` scout proposals across `5` audited runs while burning `$5.33` and `1,137` seconds on Neon) so `scouted-design@v1` proceeds directly to `write` without inventing a throwaway gather step. On `HEAD` (`00d248e9`), [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) defines `open` (`kind: "agent"`, `seat: "design"`, `access: "read_only"`, `ending: "plan"`, `outputs: {"proposal": "graph.proposal"}`, `may_replace: {"write": ["design-from-scouts@v1"]}`) -> `write` (`kind: "agent"`, `seat: "design"`, `access: "write"`, `ending: "report"`) with `edges: [{ "from_node": "open", "to_node": "write" }]` and `exit.requires_nodes: ["open", "write"]`. Build execution remains blocked on [`OQ-SD1`](#OQ-SD1) until the owner rules, because dropping `open` narrows owner ruling [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way).

- **Why an owner ruling is required (F7):** Owner ruling [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) (2026-11-15: *"Ship both static `"workflow"` composition and bounded runtime `may_replace` refinement together rather than deferring mid-attempt planning"*) explicitly states that both `scouted-design@v1` (conditional scout fan-out) and `planned-build@v1` (conditional piece decomposition) depend on a read-only opening stage deciding whether fan-out is warranted after reading the repository. Removing `open` removes `scouted-design@v1`'s `may_replace` refinement point and leaves [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json) unreferenced by any other tracked workflow under `config/tillr/workflows/` (`rg 'design-from-scouts@v1' config/tillr/workflows/` matches only `config/tillr/workflows/scouted-design@v1.json`). Meanwhile, [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1) and [`OQ-RD1`](#OQ-RD1) already moved `RequestDefaultWorkflow["design"]` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) to `SingleWorkerWorkflow` (`"single-worker@v1"`, while [`.tillr.toml`](../../.tillr.toml) sets `[workflows.default] design = "work-then-judge@v1"`) and kept `scouted-design@v1.json` intact for opt-in and in-flight graphs. Neither the filed request nor the roadmap entries in [Milestone 0](../roadmap.md#milestone-0-top-priority-carrying-cost-and-dead-code-cleanup) and [Milestone 3](../roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops) carry dated verbatim owner words superseding [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way).
- **Full-request flaw audit (`P6`, [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json)):** Beyond F7, auditing the whole saved request finds two amendable flaws if Option B is approved (and no split under F5): **F3** - `builtinGitLeanFS` in [`tools/tillr/definition/builtin.go`](../../tools/tillr/definition/builtin.go) embeds only `builtin/git-lean/` (`definition.json`, `brief-template.md`, `workflows/single-worker@v1.json`, `workflows/work-then-judge@v1.json`; verified by `fd . tools/tillr/definition/builtin`), so no embedded builtin copy of `scouted-design@v1.json` exists (only [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) and its pack mirror [`yolo-packs/tillr/files/local/share/tillr/workflows/scouted-design@v1.json`](../../yolo-packs/tillr/files/local/share/tillr/workflows/scouted-design@v1.json), synced via `just pack-sync` and checked via `just pack-sync-check`); and **F6** - criterion `c6` joins that nonexistent embedded builtin workflow with the `yolo-packs` mirror and workflow unit tests. (The saved request's mention of `"Neon"` attributes observed spend and runtime to the model bound to `design` and does not assert a hardcoded model ID in `scouted-design@v1.json`, so it is not an F3 contradiction against [`D-IG13`](../reference/tillr-item-graphs.md#why-its-this-way).)
- **Concrete build surface if Option B is approved:** Remove `open` from [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) (`edges: []`, `exit.requires_nodes: ["write"]`, preserving the `write` prompt verbatim for `TestDesignWorkflowPromptsCarryOpenQuestionGate` in [`tools/tillr-drain/drain/brief_seats_test.go`](../../tools/tillr-drain/drain/brief_seats_test.go)), sync and verify [`yolo-packs/tillr/files/local/share/tillr/workflows/scouted-design@v1.json`](../../yolo-packs/tillr/files/local/share/tillr/workflows/scouted-design@v1.json) via `just pack-sync` and `just pack-sync-check`, keep [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json), `workflowProposalOnlyPredecessors` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)), and `selectWorkflowFromStored` ([`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)) intact, and update `TestScoutedDesignWorkflowLoop` ([`scouted_design_test.go`](../../tools/tillr-drain/drain/scouted_design_test.go)), `TestWorkflowDefaultsDesignSingleWorkerAndInFlightScouted` ([`workflow_defaults_test.go`](../../tools/tillr-drain/drain/workflow_defaults_test.go)), and `TestProposalOnlyPredecessors` ([`planned_build_test.go`](../../tools/tillr-drain/drain/planned_build_test.go)) while preserving synthetic `may_replace` + `design-from-scouts@v1` and persisted 2-stage in-flight coverage (`LifecycleFor` string assertions in [`tools/tillr/definition/definition_test.go`](../../tools/tillr/definition/definition_test.go) only check a literal charter string and do not inspect `scouted-design@v1.json`'s stages).

1. <a id="OQ-SD1"></a>💬 **OQ-SD1: Should `scouted-design@v1` drop its read-only `open` stage in place (narrowing [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) to `planned-build@v1`), remain intact for explicit opt-in callers, or be retired alongside `design-from-scouts@v1`?**

   `RequestDefaultWorkflow["design"]` already defaults filed design requests to `single-worker@v1` and this repository's [`.tillr.toml`](../../.tillr.toml) defaults `design` to `work-then-judge@v1`, yet five audited opt-in runs of `scouted-design@v1` ran `open`, proposed zero scouts, and spent `$5.33` and `1,137` seconds before `write` started cold. Dropping `open` from `scouted-design@v1.json` immediately halts that spend for any caller still naming `scouted-design@v1` (matching [Milestone 3](../roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops)), but it removes the `may_replace` conditional scout fan-out documented under owner ruling [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) and leaves a workflow named `scouted-design@v1` that cannot fan out to [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json). Keeping `scouted-design@v1` intact preserves explicit opt-in scouting and [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way), while requiring callers that do not want `open` to use `single-worker@v1` or `work-then-judge@v1`. Retiring both `scouted-design@v1.json` and `design-from-scouts@v1.json` cleanly aligns with [Milestone 0](../roadmap.md#milestone-0-top-priority-carrying-cost-and-dead-code-cleanup) once no caller or consumer charter pins them.

   - **Option A - Keep `scouted-design@v1` intact (decline the stopgap and preserve [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way), [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1), and [`OQ-RD1`](#OQ-RD1)).** Leave [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) as `open` -> `write` for explicit opt-in scouting; callers that want single-session design without `open` stop opting into `scouted-design@v1` and use `single-worker@v1` or `work-then-judge@v1`.
   - **Option B - Drop `open` from `scouted-design@v1.json` in place as a tactical stopgap (narrowing [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) to `planned-build@v1` and amending [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1) / [`OQ-RD1`](#OQ-RD1)).** Make `scouted-design@v1` a single-stage `write` workflow synced to `yolo-packs`, keep `may_replace` (for `planned-build@v1`), `design-from-scouts@v1.json`, and `workflowProposalOnlyPredecessors` intact, amend `c5`/`c6` for the F3/F6 mismatches above, and update the three `tools/tillr-drain/drain` workflow tests.
   - **Option C - Retire both `scouted-design@v1.json` and `design-from-scouts@v1.json` cleanly instead of repurposing `scouted-design@v1` in place.** Remove both tracked workflow files once no caller or consumer charter names `scouted-design@v1` (relying on `selectWorkflowFromStored` to finish persisted in-flight graphs), so no workflow named `scouted-design@v1` silently stops scouting.

   <!-- vantage: question id=OQ-SD1 leaning="Option C if Milestone 0 removes legacy workflows directly; Option B if callers still pin scouted-design@v1 and need the immediate Milestone 3 stopgap first; Option A if callers can simply stop opting into scouted-design@v1." -->

   _Leaning:_ Option C if [Milestone 0](../roadmap.md#milestone-0-top-priority-carrying-cost-and-dead-code-cleanup) removes legacy workflows directly; Option B if callers still pin `scouted-design@v1` and need the immediate [Milestone 3](../roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops) stopgap first; Option A if callers can simply stop opting into `scouted-design@v1`.

   **Answer:**

   > _(empty - fill in when decided)_

---

## Decision Ledger

The design inherits the owner's dated rulings in
[the decision provenance review](../tillr/decision-provenance-review.md#decision-ledger):
[`OQ-PR14`](../tillr/decision-provenance-review.md#decision-ledger) (2026-11-20: *"B, already
settled by [OQ-QM1](./tillr-queue-mirrors-designs.md#OQ-QM1); confirm: human-read design
documents hold no build steps, so no cheap model rewrites wording inside them"*),
[`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)
(2026-11-19: *"A: it matches what you said on 2026-11-18, that you decide product direction
and trade-offs and the agent decides engineering detail"*), and
[`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) (2026-11-27: *"B: today a step waits
on a question that is not about it"*). [`D-RD1`](#D-RD1) through [`D-RD8`](#D-RD8) and
[`OQ-RD1`](#OQ-RD1) through [`OQ-RD3`](#OQ-RD3) are engineering decisions marked as the
designer's; the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RD1"></a>`D-RD1` | **Designer's decision; the owner may overturn this.** The drain compiles run-scoped subagent settings from the active seat policy and both [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) enforce them: a `design` run's children are read-only kinds, and the scout runs on the policy's Tier-1 `scout` model. | 2026-11-20, designer | [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2), [Section 5.1](#51-alignment-with-plan-step-and-seat-selection) | Partly (Task `rs2`, `f998e4cf`: `CompileSubagentPolicy` in [`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go), staged by [`stage.go`](../../tools/tillr-drain/drain/stage.go), with model pins and strict `modelScope` in [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and `--agents` in [`run-claude`](../../tools/tillr-run/backends/claude/run-claude); Pi's child-role allowlist and read-only tool ceiling are owed under [`D-RD7`](#D-RD7), Task `rs8`) |
| <a id="D-RD2"></a>`D-RD2` | **Designer's decision; the owner may overturn this.** `design`-seat runs in [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) load installed design, Markdown authoring, and [`tillr-designs`](../../yolo-packs/tillr/skills/tillr-designs/SKILL.md) skills explicitly instead of running with no skills, skipping any skill absent on a standalone host. | 2026-11-20, designer | [Section 2](#2-todays-drain-workflow-compared-with-interactive-design), [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2) | Yes (`f998e4cf`: explicit `--skill` flags on `design` runs in [`run-pi`](../../tools/tillr-run/backends/pi/run-pi)) |
| <a id="D-RD3"></a>`D-RD3` | **Designer's decision; the owner may overturn this.** Child-session token counts, models, tool-call counts and estimated cost are rolled into the run record, the store, `tillr drain why` and `tillr-view`, so subagent spend is visible alongside parent spend. | 2026-11-20, designer | [Section 1.4](#14-what-could-not-be-measured), [Section 4.3](#43-edge-cases-invariants-and-observable-completion) | Yes (Task `rs1`, `6237e76a`: [`child_usage.go`](../../tools/tillr-run/run/child_usage.go), [`progress.go`](../../tools/tillr-run/run/progress.go), [`parent_calls.go`](../../tools/tillr-run/extract/parent_calls.go), [`schema.go`](../../tools/tillr-run/run/schema.go), [`item_spend.go`](../../tools/tillr-drain/internal/runhistory/item_spend.go), and `tillr-view`; `f6cec8b7` gave [`live_spend.go`](../../tools/tillr-view/live_spend.go) the same prefix table) |
| <a id="D-RD4"></a>`D-RD4` | **Designer's decision; the owner may overturn this.** A stage with no wired inputs receives its predecessor's report when that predecessor proposed no graph replacement. | 2026-11-20, designer | [Section 5.1](#51-alignment-with-plan-step-and-seat-selection) | Yes (`workflowProposalOnlyPredecessors` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) |
| <a id="D-RD5"></a>`D-RD5` | **Designer's decision; the owner may overturn this.** `conflict-design` runs (both single-turn dispatches and the `answer` stage of [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json)) get the same Tier-1 scouts and the two-step triage. | 2026-11-20, designer | [Section 3.2](#32-applying-the-split-to-conflict-design-60-of-design-spend) | Yes (`a29ecca3`: `ConflictDesignTriage` in [`conflict_triage.go`](../../tools/tillr-drain/internal/policy/conflict_triage.go), [`stage.go`](../../tools/tillr-drain/drain/stage.go), and [`conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json)) |
| <a id="D-RD6"></a>`D-RD6` | **Designer's decision (from an operator request); the owner may overturn this.** Within [`OQ-RD2`](#OQ-RD2) Option B, `isUncappedCommand` ([`design-guard.ts`](../../tools/tillr-run/backends/pi/design-guard.ts)) and `IsUncappedShellCommand` ([`design_guard.go`](../../tools/tillr-run/claude/design_guard.go)) treat `git status`/`diff`/`add`/`commit` as a built-in uncapped floor, skip leading git global options (`-C`, `-c`, `--no-pager`, `--git-dir`, `--work-tree`, etc.) before matching `git <subcommand>`, keep heredoc bodies attached in `splitShellSegments`/`SplitShellSegments`, and exempt pure literal file-write segments (`cat` with `>`/`>>` + heredoc and no input file args, `tee` with heredoc, `printf`/`echo` with `>`/`>>`, and no command substitution) standalone or chained via `&&`/`||`/`;`/`\n` with uncapped commands, while keeping pipes into non-uncapped tools (`git status \| rg ...`), script/search chains (`python3 -c ... > file && git commit`, `rg ... > file && git add`), disk-reading `cat <file> > ...`, and command substitutions capped. | 2026-12-17, designer | [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2) | Partly (`2c2f2575`: the built-in git floor and global-option skipping for it, in both guards; owed in Task `rs7`: heredoc-aware splitting, the literal file-write exemption, and global-option skipping for git commands in `uncapped_commands`) |
| <a id="D-RD7"></a>`D-RD7` | **Designer's decision; the owner may overturn this.** On every run with a staged `subagent-policy.json`, including read-only `plan` runs without `parent_limits`, [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) loads a run-scoped Pi extension that registers a pi-subagents session capability ceiling: `allowedAgents` is the roles that received a model pin, and `allowedTools` is a fixed read-only child tool list (`read`, `grep`, `find`, `ls`, `bash`, `web_search`, `fetch_content`, `get_search_content`, `source_check`, `contact_supervisor`). The generated per-role `agentOverrides` map (`model`, `thinking`, `tools`) is recorded in the run-scoped document and delivered through the model-settings value (`roles` for model, its optional `thinking` key, accepted by the installed decoder's `SESSION_MODEL_SETTINGS_KEYS`) and the ceiling (tools), never as an `agentOverrides` key of `--subagents-model-settings` and never in a Pi settings file. Both the role and the model are refused at child-launch resolution, before the child starts or any API call, including for scripted workflow children. A failed registration while pi-subagents is active stops the run. Saved settings overrides and runtime-registered agents are rejected. | 2026-12-20, designer | [Section 4.4](#44-how-the-pi-adapter-enforces-the-child-allowlist-and-read-only-overrides-d-rd7) | No (Task `rs8`) |
| <a id="D-RD8"></a>`D-RD8` | **Designer's decision (from an operator request); the owner may overturn this.** Preserving [`OQ-RD2`](#OQ-RD2) Option B's parent tool stripping and parallel `scout` refusal wording on `design`-seat parent sessions: (1) `runDesignGuardPreToolUse` and `runDesignGuardPostToolUse` in [`design_guard.go`](../../tools/tillr-run/claude/design_guard.go) exempt subagent hook calls whenever `agent_id` or `parent_tool_use_id` is non-empty (never exempting on `agent_type` alone without `agent_id`, so a `--agent` main thread stays guarded), ensuring Claude `--agents` scouts (`tools: ["Read", "Grep", "Glob"]`) can run `Read`, `Grep`, and `Glob` without hitting parent denials or incrementing parent `ReadCount` (and keeping any subagent hook call out of `DesignGuardState`); (2) [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) installs `claude-design-guard` hooks and parent `--disallowedTools` only when `agents_json` registers `"scout"` with a Claude route, never advertising an unregistered `scout` subagent; and (3) `designGuardExtension` in [`design-guard.ts`](../../tools/tillr-run/backends/pi/design-guard.ts) returns early when `PI_SUBAGENT_CHILD` is set. **Rejected:** removing parallel `scout` syntax from parent guard refusals or restoring `Grep`/search tools to the parent `design` session (both would reverse [`OQ-RD2`](#OQ-RD2) Option B). | 2026-12-21, designer | [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2) | No (Task `rs9`) |
| <a id="OQ-RD1"></a>[`OQ-RD1`](#OQ-RD1) | **Designer's decision (Option A; pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - aligned with [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), and [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1)'s 97.3%-no-op measurement; owner may overturn).** Start design requests directly in one warm writing `design` session (`RequestDefaultWorkflow["design"] = "single-worker@v1"`, matching [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1)) that launches parallel Tier-1 scouts mid-session, keeping [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` intact for in-flight and opt-in graphs. | 2026-12-03, designer | [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2) | Yes (Task `rs4`: `f2d0dda7`, `ba3da96a`, `d751cbb0`) |
| <a id="OQ-RD2"></a>[`OQ-RD2`](#OQ-RD2) | **Designer's decision (Option B; pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - internal harness enforcement under [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) after Option C failed empirically on 177/178 measured runs; owner may overturn).** Keep shell on `design` runs, strip dedicated search/script/background tools (`grep`, `find`, `ls`, `codemode`, `background_task`), leave document checks (`uvx vantage-check`, fast doc gate checks) and `git status`/`diff`/`add`/`commit`/`hash-object` uncapped, warn at 6 and refuse after 10 other shell calls with parallel `scout` syntax, warn at 15 and cap at 30 direct `read` calls (`+15` per completed scout batch), and unlock parent `read` and `bash` with `scout_fallback: true` if a scout fails after one fallback-chain retry. | 2026-12-03, designer | [Section 4.2](#42-comparing-the-enforcement-postures-oq-rd1-oq-rd2), [Section 4.3](#43-edge-cases-invariants-and-observable-completion) | Yes (Task `rs5`: `d2c51407`, `84cc1188`; the matching refinement of [`D-RD6`](#D-RD6) is tracked in its own row) |
| <a id="OQ-RD3"></a>[`OQ-RD3`](#OQ-RD3) | **Designer's decision (Option A; pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - internal cost-tiering engineering under [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) following [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2); owner may overturn).** Match planning bounds to model tier: Tier-2 companion-plan writers and orienting builders read code and run targeted tests directly with no parent read/shell cap (calling Tier-1 scouts for 3+-package surveys under `D-RD1`'s ceiling), while any retained Tier-3 `plan` run in `planned-build@v1` gets [`OQ-RD2`](#OQ-RD2) Option B's parent bounds and Tier-1 scouts. | 2026-12-03, designer | [Section 5.2](#52-answering-the-same-question-for-the-plan-seat-oq-rd3) | No (Task `rs6`) |
| [`OQ-SD1`](#OQ-SD1) | **Open (awaits owner decision).** Whether `scouted-design@v1` drops its read-only `open` stage in place (narrowing [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) to `planned-build@v1`), remains intact for explicit opt-in callers (preserving [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way), [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1), and [`OQ-RD1`](#OQ-RD1)), or retires alongside `design-from-scouts@v1`. | Open | [Section 10](#10-open-questions) | Unbuilt |
