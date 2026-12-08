---
title: "Declared cheap checks answer a worker inside its offer call before candidate intake"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-08
tags:
  - tillr
  - gate
  - run
  - landing
  - checks
  - sessions
  - design
summary: "Lets a repository declare seconds-long checks in [gate] checks_dir that tillr-run executes through tillr-gate inside the worker's land call before writing landing-offer.json or parking the session. A failing check returns immediately as that call's error result in the live session with bounded check output, keeps evidence-registry writes outside worker lanes under OQ-ER1, and records run.offer-check on the run with zero gate.started, gate.verdict, or drain.refusal events. Settled OQ-OCH1 on Option C (fast tier by default with optional offer overrides, budget_ms <= 10000) and built across och1 (5151a154), och2 (b9207e3f), och3 (a1e9fd49), and och4 (7b3fa49d)."
depends-on:
  - landing-principles.md
  - ../reference/tillr-landing-call.md
  - tillr-change-scoped-checks.md
  - ../reference/gate.md
  - ../reference/tillr-evidence-registry-and-suite-guardrail.md
  - ../reference/authority-not-approval.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Declared cheap checks answer a worker inside its offer call before candidate intake

**Status:** Built on `HEAD` (`378b6576022d`, completion audit 2026-12-08) under [`OQ-OCH1`](#OQ-OCH1) Option C (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn). [`D-OCH1`](#D-OCH1) through [`D-OCH4`](#D-OCH4) in the [Decision Ledger](#decision-ledger) are the designer's decisions from an operator request — not owner rulings, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). All four tasks in the companion implementation plan ([`tillr-offer-checks-plan.md`](./tillr-offer-checks-plan.md)) are built on `main`: `och1` (`5151a154`, building on `85cff693` and `7cf18b14`), `och2` (`b9207e3f`), `och3` (`a1e9fd49`), and `och4` (`7b3fa49d`).

> **In short.** Seconds-long repository rules belong inside the worker's `land` call before `landing-offer.json` exists, planned and classified by `tillr-gate` from `[gate] checks_dir` and returned by `tillr-run` as an immediate tool error in the live session — never queued behind 10-minute candidate checks and never counted as a gate refusal.

**Why it matters.** On 2026-11-25 in a consumer repository, builders failed three times on whole-tree invariant and package-boundary lint tests that take seconds alone; each miss paid a 10-minute candidate gate, a base replay, a second attempt, and another hand-written paragraph in the brief template. `tillr` carries the same scar tissue by hand in [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) (`TestArchitecture`) and five bespoke `format.json` readers across `tools/tillr-run` and `tools/tillr-drain`.

**The shape.** Repositories declare cheap checks in their existing `[gate] checks_dir` JSON files ([`OQ-OCH1`](#OQ-OCH1)); when a worker calls `land`, `tillr-run` calls `tillr-gate checks --offer` before writing `landing-offer.json` ([`D-OCH1`](#D-OCH1)), returns any `fail` outcome at once in the running session ([`D-OCH2`](#D-OCH2)), and logs pre-candidate failures as `run.offer-check` events with zero `gate.*` or `drain.refusal` events ([`D-OCH3`](#D-OCH3)).

**Cost.** Successful `land` calls run seconds-long checks (`budget_ms <= 10000`) in-process before parking. Inside a worker lane (`TILLR_RUN_ID` set), `tillr-gate checks --offer` may reuse already-remembered passes from `<git-common-dir>/tillr-gate/evidence/` but skips writing new registry evidence under owner ruling [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1); the loop-owned candidate gate runs the cheap check once outside the worker lane and publishes the authoritative pass for later stages. Under Options **B** or **C** of [`OQ-OCH1`](#OQ-OCH1), `tillr-gate` schema support must reach `refs/tillr/green` before repository check files use the new field ([`D-GR32`](../reference/gate.md#result-classification)).

**Start at [Section 4](#4-which-program-runs-them-and-how-a-failure-reaches-the-workers-session)** — the boundary between `tillr-run` and `tillr-gate` and how a failure returns inside the active turn.

**Needs your ruling:** None; [`OQ-OCH1`](#OQ-OCH1) is settled in the [Decision Ledger](#decision-ledger), and designer's decisions [`D-OCH1`](#D-OCH1) through [`D-OCH4`](#D-OCH4) remain open to your review and overturn.

**Reads with:** [the landing call](../reference/tillr-landing-call.md) (the suspended `land` tool and immediate pre-park checks), [the gate reference](../reference/gate.md) (check declarations, budgets, fingerprinting, and `checkresult`), [evidence registry and whole-suite guardrail](../reference/tillr-evidence-registry-and-suite-guardrail.md) (registry write authority under [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), [change-scoped checks](./tillr-change-scoped-checks.md) (`readsChanged` scoping and base replay), [landing principles](./landing-principles.md) (verdicts vs. machinery faults), and [authority, not approval](../reference/authority-not-approval.md) (what waits on the owner).

---

## 1. Diagnosis and principles

### 1.1 Why fast checks speak only after slow ones today

Verified against `2c03f82700af` on 2026-11-30:

1. **Candidate checks share one barrier.** When a worker offers a commit and parks, [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) runs `cmdChangeGate` in [`tools/gate/change_gate.go`](../../tools/gate/change_gate.go), which invokes `tillr-gate checks --fast-tree --scope-to-change --base <base> --head <head>`. In [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), `checksFace` admits every declaration satisfying `check.Scope == "change" || *fastTree && check.Scope == "tree" && check.Tier == "fast"` into a single `Plan` and `RunWith` pass. Because six `scope: "change"` declarations in [`tools/gate/checks/`](../../tools/gate/checks/) are `tier: "heavy"` (`go-affected` at `3,600,000 ms`, `gate-adapters-test` at `900,000 ms`, `change-checks-test` at `300,000 ms`, `go-vet` at `300,000 ms`, `go-module-inventory` at `120,000 ms`, and `workflows` at `20,000 ms`), `RunWith` emits `gate.verdict` only after the slowest selected check finishes. A `400 ms` lint failure therefore waits behind a 2-to-10-minute `go-affected` run, triggers a base replay, and wakes a parked session in a new node.
2. **Every workaround in the tree duplicates the gate poorly.**
   - **Hardcoded `format.json` execution in five places.** `unformattedPaths` in [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), `formatCheckCommand` / `parseFormatFindings` in [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), `UnformattedPaths` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) (also called from [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go)), and `UnformattedRepoFiles` in [`tools/tillr-drain/internal/boundary/format_check.go`](../../tools/tillr-drain/internal/boundary/format_check.go) each parse and execute `format.json` directly — bypassing `[gate] checks_dir` on `pi`, skipping `readsChanged`, writing no result fingerprint, running no stall watchdog, and bypassing `checkresult.Classify`.
   - **Prose reminders in brief templates.** [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) instructs every seat in prose to run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, and consumer repositories paste new paragraphs into their briefs each time an invariant lint fails. Prose is an unenforced prompt reminder: workers forget it, unrelated items read it on every turn, and a consumer repository's custom invariant test cannot reach `land` without editing `tillr-run`.
3. **The unconditional fast-tier budget blocks path-scoped lint tests in `tillr`.** The `16` `tier: "fast"` declarations in [`tools/gate/checks/`](../../tools/gate/checks/) sum to `9,000 ms`, matching `LimitMS = 9000` in [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go) (`FastTierCapMS = 9000` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)). Because `totalBudget` sums every `tier: "fast"` declaration unconditionally regardless of `reads`, a `2,500 ms` check scoped to `tools/tillr-drain/` (`TestArchitecture`) cannot be added as `tier: "fast"` today without changing either the declaration schema or the budget rule.

### 1.2 Governing principles

- **P1. Answer inside the active `land` call before candidate intake.** A cheap check runs while the worker process is still alive and before `landing-offer.json` is written ([the landing call, Section 2.2](../reference/tillr-landing-call.md#22-immediate-pre-park-checks)). A commit that fails an offer check never becomes a candidate, never starts a gate, and never parks the session.
- **P2. Declare once in `[gate] checks_dir`; plan, classify, and remember in `tillr-gate`.** No check command is hardcoded in `tillr-run` or duplicated in a second config file. `tillr-gate` remains the single loader, diff scoper, watchdog, fingerprint store, and `checkresult` classifier ([the gate reference](../reference/gate.md#invariants)).
- **P3. Keep evidence-registry write authority outside worker lanes ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)).** Offer checks run only after the worktree is verified clean at `HEAD` and may read existing passes from `<git-common-dir>/tillr-gate/evidence/`, but because `tillr-run` invokes `tillr-gate checks --offer` inside a worker run (`TILLR_RUN_ID` set), `workerRun()` in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) skips writing registry evidence (`outcome.Memory = "not remembered"`, `outcome.UnboundPath = "worker run"`). Under owner ruling [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1), only loop-owned runners outside worker lanes (such as the candidate gate) publish authoritative check passes into the evidence registry; re-running a seconds-long (`budget_ms <= 10000`) offer check in the candidate gate is cheap and preserves that trust boundary.
- **P4. "Could not judge" never convicts the worker's commit.** By [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), a check that stalled or crashed is a statement about the machinery, not a failure of the worker's code; unless the worker's own diff broke a check declaration, `tillr-run` lets the offer proceed to the drain's candidate gate where stall reruns and machinery holds have named movers ([Landing Principle §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)).
- **P5. Pre-candidate failures are observable on the run and never count as gate refusals.** By [Landing Principle §5](./landing-principles.md#5-only-verdicts-charge), an in-session check answered before candidate intake emits a `run`-owned telemetry event (`run.offer-check`) and zero `call.offered`, `gate.started`, `gate.verdict`, or `drain.refusal` events.

---

## 2. Vocabulary and state ownership

Terms defined elsewhere keep their exact meanings from [the landing call](../reference/tillr-landing-call.md#1-the-words) (**Offer**, **Landing call**, **Park**, **Answer**, **Ending capability**) and [the gate reference](../reference/gate.md) (**Check**, **Candidate**, **Fast tier**, **Fingerprint**). Three terms are introduced here:

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Offer check** *(coined here)* | A check declaration in `[gate] checks_dir` selected by `tillr-gate checks --offer` to run inside a worker's ending call before `landing-offer.json` is written | Not a separate check file outside `[gate] checks_dir`, and not a candidate gate stage after the session parks |
| **Offer-check refusal** *(coined here)* | An immediate error result returned to the live worker session when one or more offer checks classify as `fail` | Not a `call.answered` landing-call answer, and not a `drain.refusal` (`step: "gate"`) |
| **Offer-check record** *(coined here)* | One JSONL entry in `offer-checks.jsonl` inside the run's scratch directory, ingested by `tillr-run exec` as a `run.offer-check` store event | Not a `gate.verdict` event, and not read by `tillr-land` |

### One writer per state surface

| Surface | Single writer | Readers |
| :--- | :--- | :--- |
| `<checks_dir>/*.json` | Repository commits | `tillr-gate` (`loadCheckDirectory`) |
| `<git-common-dir>/tillr-gate/evidence/` | Loop-owned `tillr-gate` runners with `TILLR_RUN_ID` unset (`resultStore` under atomic rename; skipped inside worker runs per [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)) | Later `tillr-gate` runs across all worktrees of the repository (including `--offer` reads) |
| `<run-scratch>/offer-checks/<seq>/<id>.log` and `offer-checks.jsonl` | `tillr-run` offer-check helper (inside the ending hook, serialized by `O_APPEND` + file lock) | The worker (reading check logs), and `workerRecords` in `tillr-run exec` |
| `landing-state.json` (`offer_refused` entries) and `landing-offer.json` | `tillr-run` ending hook (atomic temp-file + `rename`) | Subsequent `land` calls in the same run; `tillr-drain` after the process exits |
| `run.offer-check` event in `.tillr/state.db` | `tillr-run exec` (`workerRecords`, `owner = "run"`) | `tillr-view` and audit queries |
| `call.*`, `gate.*`, `drain.refusal` events in `.tillr/state.db` | `tillr-drain` / `tillr-gate` (untouched on offer-check failure) | `tillr-drain`, `tillr-view`, `tillr-watch` |

---

## 3. Where offer checks are declared

Every offer check is declared in a standard `*.json` file directly under the repository's configured `[gate] checks_dir` in `.tillr.toml` (`tools/gate/checks/` by default, resolved via `settings.ReadChecksDir` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)). No check is declared in `.tillr.toml` tables, brief templates, or adapter source code.

How a declaration inside `[gate] checks_dir` enters the `--offer` set is a repository-contract decision put to the owner in [`OQ-OCH1`](#OQ-OCH1). All downstream mechanics in [Section 4](#4-which-program-runs-them-and-how-a-failure-reaches-the-workers-session) through [Section 6](#6-verification-and-the-named-end-to-end-test) are identical across the three options; only the predicate `isOfferCheck(decl)` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) and [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go) differs:

| Aspect | Option A: Existing `tier: "fast"` declarations | Option B: Explicit opt-in `"offer": true` field | Option C: `"offer"` defaults to `tier == "fast"`, with `"offer": true \| false` override |
| :--- | :--- | :--- | :--- |
| **Schema change in `checkFile`** | None (`checkFile` unchanged) | Optional `Offer *bool` (`"offer": true \| false`, default `false`); requires `budget_ms <= 10000` when `true` | Optional `Offer *bool` (`"offer": true \| false`, default `tier == "fast"`); requires `budget_ms <= 10000` when `true` |
| **What runs at offer time out of the box** | Every `tier: "fast"` check (`scope: "tree"` or `"change"`) whose `reads` overlap `base..head` | Nothing until declarations add `"offer": true` | Every `tier: "fast"` check whose `reads` overlap `base..head`, unless a file sets `"offer": false` |
| **How `TestArchitecture` (`~2.5 s`, `reads: ["tools/tillr-drain/"]`) or consumer lint tests join** | Declare as `tier: "fast"`, and narrow `gate-budget` (`LimitMS = 9000`) to count only unconditional whole-tree fast checks (`reads` covering `"."`) while capping any single fast check at `budget_ms <= 5000` | Declare `drain-architecture.json` with `"offer": true, "budget_ms": 3000` (valid on `tier: "heavy"` with `timeout_ms` or `tier: "fast"` within `LimitMS`) | Same as Option B: `drain-architecture.json` sets `"tier": "heavy", "offer": true, "budget_ms": 3000, "timeout_ms": 30000, "reads": ["tools/tillr-drain/"]` without disturbing `LimitMS = 9000` |
| **Can a repository keep a slower fast check (e.g. `go-build` or `documents`) gate-only?** | No — every `tier: "fast"` check runs inside `land` when its `reads` change | Yes — omit `"offer": true` on checks meant only for `change-gate` | Yes — set `"offer": false` on that declaration |
| **`D-GR32` two-step landing needed?** | Only for the `--offer` CLI flag on `tillr-gate checks` | Yes — `checkFile` must accept `"offer"` on `refs/tillr/green` before any `tools/gate/checks/*.json` file sets it | Yes — same as Option B if any tracked declaration sets `"offer"` explicitly; zero declaration edits required for existing `tier: "fast"` checks |

Under both **Option B** and **Option C**, `checkFile.validate()` enforces `OfferCheckItemCapMS = 10000` (`10 s` target per check) whenever `"offer": true` is set: `budget_ms` must be present, positive, and at most `10,000`, so a multi-minute suite can never be marked `"offer": true` by accident. As in the rest of `tillr-gate` ([`D-GR15`](../reference/gate.md#budgets-and-the-stall-watchdog)), `budget_ms` remains an admission target rather than a kill timer; only the 60-second progress watchdog ends a stalled process.

---

## 4. Which program runs them, and how a failure reaches the worker's session

### 4.1 Division of responsibility (`D-OCH1`)

Neither `tillr-run` alone nor `tillr-gate` alone owns the whole path:

- **`tillr-gate` plans, runs, remembers, and classifies.** `tillr-gate checks` gains an `--offer` mode (`tillr-gate checks --offer --scope-to-change --base <base> --head <head> --worktree <cwd> --logs <dir>`), mutually exclusive with `--fast-tree` and `--heavy-tree`. It loads `[gate] checks_dir`, selects declarations matching the [`OQ-OCH1`](#OQ-OCH1) predicate whose declared `reads` overlap `base..head` (`readsChanged`, running checks with undeclared/`"."` reads on every offer), executes them with `RunWith` and `watchCommand`, reuses existing passes from `<git-common-dir>/tillr-gate/evidence/` (writing passing `scope: "tree"` fingerprints only when invoked outside a worker run with `TILLR_RUN_ID` unset, per [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), classifies every check via `tools/tillr/checkresult`, and writes the standard `gate.verdict` JSON envelope to standard output. It touches no `.tillr/state.db` store.
- **`tillr-run` owns the session hook, scratch record, and immediate error return.** One shared Go entrypoint in `tillr-run` (`claude.RunOfferChecks`, exposed on the CLI as `tillr-run offer-check --cwd <worktree> --durable <scratch> --base <base> --head <head> [--call-id <id>]`) invokes `tillr-gate checks --offer`, writes `offer-checks.jsonl` and `landing-state.json` updates in the run's scratch directory, and formats any `fail` result for the active session. `claude/landing.go` and `native/ending.go` call the Go function directly in-process; `pi`'s `land.ts` and `keep-going.ts` invoke `$TILLR_RUN_BIN offer-check`, keeping zero check-loading or classification code in TypeScript.

```mermaid
sequenceDiagram
    participant M as Worker Model
    participant H as Harness / tillr-run hook
    participant G as tillr-gate checks --offer
    participant D as tillr-drain

    M->>H: call land() on commit C1
    H->>H: local checks (HEAD != base, clean worktree, ancestor, wakes)
    H->>G: --offer --scope-to-change --base B --head C1
    G-->>H: verdict result = fail (invariant-lint)
    H->>H: append offer-checks.jsonl + offer_refused[C1] (no landing-offer.json)
    H-->>M: immediate error tool_result (check id, command, output)
    Note over M,D: Same process and session_id continue with zero gate started
    M->>M: fix issue, commit C2
    M->>H: call land() on commit C2
    H->>G: --offer --scope-to-change --base B --head C2
    G-->>H: verdict result = pass (no registry write in worker run, OQ-ER1)
    H->>H: write landing-offer.json, park (exit 0)
    H->>D: process exited with offer C2
    D->>D: call.offered(C2) -> candidate gate (runs check outside lane & publishes pass) -> land
```

### 4.2 Exact trigger, ordering, and degenerate cases

Inside `land`, preconditions run in strict order:

1. **Replay and open-call guards first.** If `landing-answer.json` matches `call_id`, return the staged answer; if `landing-offer.json` or `landing-state.json` already holds `call_id` open, park again; if another `call_id` is open, refuse immediately. Replaying a resumed call therefore never re-runs offer checks.
2. **Local Git and wake preconditions second.** Verify `HEAD != base`; `git merge-base --is-ancestor <base> HEAD` (refusing a detached or rewound branch that dropped `base`); zero uncommitted or untracked non-ignored paths; `HEAD` not in `landing-state.json`'s `refused` list; and zero owed background-task wakes on `pi`.
3. **Same-SHA offer-check suppression third.** If `landing-state.json`'s `offer_refused` list already holds `HEAD`, return its saved refusal text immediately (`"Commit <sha> already failed offer checks; commit a fix or report an obstacle"`) without spawning `tillr-gate` again.
4. **`tillr-gate checks --offer` fourth — only on a clean worktree.** Running after step 2 guarantees the working tree matches `HEAD^{tree}`, so offer checks judge the exact committed tree and can reuse any already-published pass from `<git-common-dir>/tillr-gate/evidence/`. Because `tillr-run` preserves `TILLR_RUN_ID` in `offerCheckEnv()` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)), `workerRun()` in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) skips writing new evidence from inside the worker lane ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)).
5. **Write `landing-offer.json` and park fifth.** Reached only when step 4 does not fail.

Degenerate inputs have explicit, non-silent behavior:

- **No `.tillr.toml` and no default `tools/gate/checks/` directory on disk** (for example, minimal unit-test git fixtures): `RunOfferChecks` checks `os.Stat` when `.tillr.toml` did not explicitly set `[gate] checks_dir`; if the default directory is absent, `0` checks run and `land` parks normally. If `.tillr.toml` explicitly configured a missing or malformed `checks_dir`, step 4 answers `unknown` (handled by [Section 4.4](#44-could-not-judge-never-convicts-the-workers-commit)).
- **Zero matching offer checks, or all matching checks skipped by `--scope-to-change`:** `tillr-gate checks --offer` exits `0` with `result: "pass"` and `0` executed checks; `land` writes `landing-offer.json` and parks with no `offer-checks.jsonl` entry.
- **`disabled` and `unavailable` checks** (contradicted checks with an active disabled marker under [Landing Principle §17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking), or missing `ref:` needs): `checkresult.Aggregate` excludes both from `fail` and `unknown`, so neither blocks the worker's offer.
- **`obstacle` and `no_change` calls:** never invoke `RunOfferChecks`. A worker reporting an obstacle or a zero-diff finding is not offering a commit.

### 4.3 How a failure reaches the worker across harnesses (`D-OCH2`)

When `tillr-gate checks --offer` returns classified outcome `fail`, `tillr-run` leaves `landing-offer.json` unwritten and delivers the refusal inside the active session:

| Harness & ending capability | Hook site | How the refusal reaches the session |
| :--- | :--- | :--- |
| **`pi` (`call-suspends`)** | `executeLand` in [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts) via `tillr-run offer-check` | Throws an `Error` carrying the formatted check refusal, which `pi` writes as an `isError: true` `toolResult` for `land` in the live turn without parking |
| **Claude Code (`call-suspends`)** | `PreToolUse` handler in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) | Returns `permissionDecision: "deny"` with `permissionDecisionReason` set to the formatted check refusal; Claude Code delivers it as an error `tool_result` without deferring or exiting |
| **`native` (`call-suspends`)** | `executeEndingTool` in [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go) | Returns `(text, isErr = true, parked = false)` directly into the in-process agent loop's next turn |
| **`pi`, Claude Code, `native` (`footer`)** | `keep-going.ts`, Claude `Stop` hook, [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go) | When a worker stops with `RESULT: done` on a clean committed tree (`HEAD != base`), the stop hook runs `RunOfferChecks` and blocks the settle with a continuation message carrying the check output. If the worker repeats the identical `(HEAD, status, message)` fingerprint without changing the commit, the existing repeat guard lets the run exit so the candidate gate judges it |
| **`muse`, `agy` (one-shot `footer`, no in-session hook)** | None in-session | The process exits once without a stop hook; `tillr-run exec` does not discard the committed candidate post-exit, leaving judgment to `repo-gate change-gate` |

The refusal text follows the same output budget as [the landing call, Section 2.3](../reference/tillr-landing-call.md#23-closed-set-of-answers):

- Lists each failing check's `id`, `label`, and `command`, followed by its output inline up to `30,000` characters per check (or the first `5,000` and last `25,000` characters when longer, plus the readable log path `<run-scratch>/offer-checks/<seq>/<id>.log`).
- Tells the worker its two valid moves:
  1. **If this change caused the failure:** fix the files, commit (or `git commit --amend`) a new `HEAD`, and call `land` again.
  2. **If a `scope: "tree"` check is already failing on untouched `base_sha`:** call `obstacle` with `kind: "trunk"`, `checks: "<check-id>"`, and `base: "<base_sha>"` (`RESULT: blocked` with `OBSTACLE: trunk` under `footer`), which routes to the drain's clean-base replay without charging the item ([change-scoped checks](./tillr-change-scoped-checks.md)).

### 4.4 "Could not judge" never convicts the worker's commit

When `tillr-gate checks --offer` returns classified outcome `unknown` (`ExitExternal`, `ExitInternal`, or `ExitStalled`), `RunOfferChecks` separates worker-authored declaration errors from machinery faults ([Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)):

- **Broken check or settings file in `base..head`:** If `tillr-gate` failed while loading `.tillr.toml` or `<checks_dir>/*.json` and `git diff --name-only <base> <head>` includes `.tillr.toml` or a path under `<checks_dir>/`, `RunOfferChecks` returns the loader error in-call as an offer-check refusal so the worker repairs its malformed declaration before parking.
- **Any other `unknown` outcome (stalled check, missing external binary, crashed runner):** `RunOfferChecks` appends `offer-checks.jsonl` with `result: "unknown"`, logs the warning to standard error, **does not refuse `land`**, and writes `landing-offer.json` so the session parks normally. The drain's candidate gate then runs under its existing stall-rerun (`gate-stall-rerun` -> `gate-stalled`) and `gate-no-verdict` rules, where every hold has a named mover rather than trapping the worker inside a broken runner.

### 4.5 Alternatives considered and rejected

1. **Have `tillr-run` parse `<checks_dir>/*.json` and spawn check commands directly (extending `unformattedPaths` / `UnformattedPaths`).** *Rejected.* Forces `tillr-run` (across Go and TypeScript) to duplicate declaration validation, `readsChanged` path matching, `<base> <head>` argument injection, `treeFingerprint` lookup, the 60-second CPU/log progress watchdog, and `checkresult.Classify` (violating `TestClassificationScanGoSites` in [`tools/tillr-gate/classification_scan_test.go`](../../tools/tillr-gate/classification_scan_test.go)), and fails to reuse existing `<git-common-dir>/tillr-gate/evidence/` passes.
2. **Park the session on `land`, accept the commit as a candidate, and run a fast pre-pass in `tillr-drain` before `go-affected`.** *Rejected.* Once `landing-offer.json` is written and the worker exits, the commit is already a candidate (`call.offered`): a fast-pass failure starts a gate (`gate.started`), writes `gate.verdict` and `drain.refusal` (`step: "gate"`), increments `gate_refusals`, pays process teardown plus a drain pass and promptless `--resume`, and fails the requirement that no gate start for a commit rejected by a cheap check ([Section 6](#6-verification-and-the-named-end-to-end-test)).
3. **Keep adding prose instructions to `brief-template.md` per repository.** *Rejected.* Unenforced prose reminders bloat every seat's prompt, miss rules the operator has not yet suffered three 10-minute gates to discover, and cannot carry machine-checked `reads` scoping or result caching.

---

## 5. Recording a pre-candidate failure without counting a gate refusal

### 5.1 What counts as a gate refusal today — and stays untouched

Across `tillr-drain`, `tillr-view`, and `tillr-watch`, a gate refusal is defined by five store artifacts:

1. `call.offered` (`object_type = "call"`) in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go), marking candidate intake;
2. `gate.started` and `gate.verdict` (`object_type = "run"`) in [`tools/tillr-drain/lanestate/read.go`](../../tools/tillr-drain/lanestate/read.go), which also cause `tillr drain retry` and [`tools/tillr-drain/readiness/readiness.go`](../../tools/tillr-drain/readiness/readiness.go) (`retryAckGateFailed`) to require `--acknowledge gate-failed`;
3. `drain.refusal` with `payload.step = "gate"` (`RefusalGate` in [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go)), which `readItemProgress` in [`tools/tillr-view/item_progress.go`](../../tools/tillr-view/item_progress.go) counts into `itemProgress.GateRefusals` (`gate_refusals`) via `WHERE e.kind = 'drain.refusal' AND json_extract(e.payload, '$.step') = 'gate'`;
4. `call.answered` with `kind = "refused", stage = "gate"`;
5. Watch rules under [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) (`drain-repeated-refusal.toml`, `gate-fail-then-pass.toml`, `gate-verdict-overdue.toml`, `gate-drain-stalls.toml`, `fast-gate-slow.toml`), which key on `drain.refusal`, `gate.started`, and `gate.verdict`.

When an offer check fails inside `land`, **none of those five records is written**: `landing-offer.json` does not exist, the session does not park, `tillr-drain` sees no candidate, `GateRefusals` remains `0`, `tillr drain retry` never demands `--acknowledge gate-failed`, `repeatedEnding` in `returned.go` is not triggered, and no gate watch rule fires.

### 5.2 The `offer-checks.jsonl` scratch record and `run.offer-check` store event (`D-OCH3`)

Because ending hooks run inside the worker environment without holding `.tillr/state.db`'s write lock, pre-candidate failures follow the exact two-step ingestion pattern `workerRecords` already uses for `TILLR_PROGRESS_FILE` (`run.progress`) and stream timeouts (`run.model-timeout`) in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go):

1. **Hook append in the run's scratch directory.** Each `RunOfferChecks` invocation whose aggregate outcome is `fail` or `unknown` writes per-check logs to `<run-scratch>/offer-checks/<seq>/<check-id>.log` and appends one complete newline-terminated JSON line to `<run-scratch>/offer-checks.jsonl`:

   ```json
   {
     "seq": 1,
     "at": "2026-11-30T07:30:12.418Z",
     "call_id": "toolu_019ab3",
     "base_sha": "<base_sha>",
     "head_sha": "<head_sha>",
     "tree_sha": "<tree_sha>",
     "result": "fail",
     "wall_ms": 1420,
     "failed_checks": ["invariant-lint"],
     "checks": [
       {
         "id": "invariant-lint",
         "result": "fail",
         "duration_ms": 1395,
         "log_path": "offer-checks/1/invariant-lint.log"
       }
     ]
   }
   ```

2. **Store ingestion by `tillr-run exec`.** [`tools/tillr-run/run/schema.go`](../../tools/tillr-run/run/schema.go) registers `OfferCheckKind = "run.offer-check"` with `event.Register("run.offer-check", "run")`. In `progress.go`, `workerRecords.observeOfferChecks` tracks `w.offerCheckOffset`, reads complete lines appended to `<durableDir>/offer-checks.jsonl` during periodic `sample(ctx, false)` ticks and the final `sample(ctx, true)` flush in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), enriches each entry with `run_id`, `item_id`, `lane_id`, `backend`, and `node`, and appends one `run.offer-check` event (`object_type = "run"`, `object_id = req.RunID`).

Idempotency and existing-store compatibility:

- **No migration required.** Existing stores with zero `run.offer-check` events leave all queries at `0`; `readItemProgress` in [`tools/tillr-view/item_progress.go`](../../tools/tillr-view/item_progress.go) keeps `GateRefusals` scoped strictly to `drain.refusal` (`step = "gate"`), and may optionally expose `OfferCheckFailures` (`COUNT(*)` over `run.offer-check` where `result = 'fail'`) as a separate diagnostic column on run and item detail views so operators can see how many bad offers were caught in-session and their wall-clock cost (`wall_ms`).
- **Crash recovery.** If a worker process is killed after `offer-checks.jsonl` is written and `tillr-run exec` resumes the same `durableDir`, `newWorkerRecords` initializes `offerCheckOffset` from existing `run.offer-check` `seq` events for `req.RunID` so no line is ingested twice.

---

## 6. Verification and the named end-to-end test

### 6.1 Named integration test (`D-OCH4`)

The end-to-end proof that a failing cheap check answers the worker in the same session without starting any gate is:

- **Package and file:** `tools/tillr-drain/drain` (`tools/tillr-drain/drain/offer_check_test.go`, `package drain`)
- **Test function:** `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate`

Exact scenario and assertions:

1. **Fixture setup.** Stage a fixture repository whose `[gate] checks_dir` (`tools/gate/checks/invariant-lint.json`) declares an offer check (matching the [`OQ-OCH1`](#OQ-OCH1) rule) whose command exits `1` printing `"forbidden import in internal/bad"` when `bad.txt` exists and exits `0` otherwise. Configure the `native` `call-suspends` backend with a two-turn scripted provider (`drainScriptedProvider`) and attach a gate-invocation recorder on the drain loop that records every `(run_id, head_sha)` handed to the candidate gate.
2. **Turn 1 — failing commit `C1` stays inside `land`.** The worker writes `bad.txt`, commits `C1`, and calls `land` (`call-1`). Assert inside the provider's second-turn request:
   - the second model turn runs in the **same process and same `session_id`** (`RunsStarted == 1`, no resume dispatch);
   - the trailing message for `call-1` is an `is_error: true` `tool_result` naming `invariant-lint` and `"forbidden import in internal/bad"`;
   - `landing-offer.json` does **not** exist on disk when Turn 2 begins.
3. **Turn 2 — repaired commit `C2` parks and lands.** In that same session, the worker removes `bad.txt`, writes `good.txt`, commits `C2`, and calls `land` (`call-2`), which passes `invariant-lint` (without publishing worker-lane evidence to the registry, per [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), writes `landing-offer.json` for `C2`, and exits `0` (parked).
4. **Drain pass and store assertions.** Run the drain pass until the item lands on `main`, and assert:
   - **No gate started for `C1`:** the gate-invocation recorder holds `0` calls for `C1` and `1` call for `C2` (whose `gate.verdict` runs `invariant-lint` outside the worker lane and records `result == "pass"` / `memory == "passed"`, not `remembered`, honoring [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1));
   - **Zero gate-refusal records:** `.tillr/state.db` contains `0` `call.offered` events with `commit == C1`, `0` `gate.started` or `gate.verdict` events for `C1`, and `0` `drain.refusal` events (`readItemProgress` reports `GateRefusals == 0` and `RunsStarted == 1`);
   - **Pre-candidate failure recorded:** `.tillr/state.db` contains exactly `1` `run.offer-check` event on the run with `head_sha == C1`, `call_id == "call-1"`, `result == "fail"`, and `failed_checks == ["invariant-lint"]`.

### 6.2 Companion unit tests across `tillr-gate` and `tillr-run`

Alongside `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate`, each layer carries targeted unit tests:

- `tools/tillr-gate`: `TestChecksOfferSelectsAndCachesPassingTreeChecks` (verifies `--offer --scope-to-change` selection, `OfferCheckItemCapMS` validation, `readsChanged` skipping, and `resultStore` fingerprint reuse on a subsequent `--fast-tree` gate call).
- `tools/tillr-run`: `TestOfferCheckRefusalReturnsInSessionWithoutParking` in [`tools/tillr-run/claude/landing_test.go`](../../tools/tillr-run/claude/landing_test.go) and [`tools/tillr-run/native/ending_test.go`](../../tools/tillr-run/native/ending_test.go), plus the matching `executeLand` and `keep-going` cases in [`tools/tillr-run/backends/pi/testdata/land.test.mjs`](../../tools/tillr-run/backends/pi/testdata/land.test.mjs) (verifying `pi`, Claude Code `PreToolUse` `deny`, `native`, same-SHA `offer_refused` short-circuiting, `unknown` pass-through under [Section 4.4](#44-could-not-judge-never-convicts-the-workers-commit), and `run.offer-check` ingestion in `progress_test.go`).

---

## 7. Costs, risks, and sequencing

### 7.1 What this deletes

Once offer checks ship and `format.json` (plus `drain-architecture.json` for `TestArchitecture`) is active at offer time:

- Delete `unformattedPaths` from [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), `formatCheckCommand` / `parseFormatFindings` from [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), and `UnformattedPaths` from [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) and its call in [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go).
- Remove the `build`-seat prose paragraph in [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) instructing workers to run `TestArchitecture` manually before reporting done (updating [`tools/tillr-drain/brief_architecture_test.go`](../../tools/tillr-drain/brief_architecture_test.go) to pin the check declaration instead of brief prose).

### 7.2 Risks and mitigations

| Risk | Consequence if unhandled | Mitigation |
| :--- | :--- | :--- |
| Installed `tillr-gate` on `refs/tillr/green` predates `--offer` or `"offer"` field (`D-GR32`) | Green gate refuses unknown JSON field in `tools/gate/checks/*.json` or `tillr-run` hits unknown flag `--offer` | Land `tillr-gate` flag and schema support first with tests and zero callers; wire `tillr-run` and check declarations only after `refs/tillr/green` advances past that commit ([Section 7.3](#73-sequencing)) |
| A worker loops calling `land` on the exact same failing commit without amending | Repeatedly runs seconds-long checks in one turn | `offer_refused` in `landing-state.json` short-circuits identical `HEAD` SHAs immediately with `0` subprocess spawns ([Section 4.2](#42-exact-trigger-ordering-and-degenerate-cases)) |
| A whole-tree offer check is already red on untouched `base_sha` | Worker cannot fix files outside its item fence | Refusal text names `obstacle({kind: "trunk", checks: "<id>", base: "<base_sha>"})`, which triggers the drain's clean-base replay without charging the item ([Section 4.3](#43-how-a-failure-reaches-the-worker-across-harnesses-d-och2)) |
| A repository marks a slow test suite as an offer check | Holds the live model process idle for minutes during `land` | `checkFile.validate()` refuses `budget_ms > 10000` on offer checks; `over_budget_ms` is recorded in `run.offer-check` so slow checks are visible |
| `tillr-gate` crashes or stalls inside `land` | Worker falsely told its code failed a check | `unknown` outcomes pass through to `landing-offer.json` unless `base..head` edited `.tillr.toml` or `<checks_dir>/` ([Section 4.4](#44-could-not-judge-never-convicts-the-workers-commit)) |

### 7.3 Sequencing

Build waits until the owner rules [`OQ-OCH1`](#OQ-OCH1) and the planner completes [`tillr-offer-checks-plan.md`](./tillr-offer-checks-plan.md) (with every `tools/tillr-drain` task obeying `TestArchitecture`: new domain code under `tools/tillr-drain/internal/`, wrappers at most 10 lines, `struct Loop` ceilings unchanged, and `just format` + `just pack-sync` in every `tools/tillr*` commit):

1. **Slice 1 (`tillr-gate`, standalone under [`D-GR32`](../reference/gate.md#result-classification)):** Add `tillr-gate checks --offer` and the [`OQ-OCH1`](#OQ-OCH1) declaration rule (`checkfiles.go`, `checks.go`, and `gate_budget.go` if Option A) with unit tests and zero callers; wait for `refs/tillr/green` to prove it.
2. **Slice 2 (`tillr-run` + `tillr-drain` integration test):** Add `OfferCheckKind` (`"run.offer-check"`), `observeOfferChecks` in `progress.go`, `claude.RunOfferChecks` / `tillr-run offer-check`, wire `land.ts`, `claude/landing.go`, `native/ending.go`, `keep-going.ts`, and `native/keep_going.go`, delete `unformattedPaths` / `UnformattedPaths`, and land `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate` in `tools/tillr-drain/drain/offer_check_test.go`.
3. **Slice 3 (repository declarations & observability):** Declare `drain-architecture.json` (`TestArchitecture`) in `tools/gate/checks/` per [`OQ-OCH1`](#OQ-OCH1), retire the redundant prose reminder in `config/tillr/brief-template.md`, and surface `run.offer-check` counts and `wall_ms` on run/item detail views in `tools/tillr-view`.

---

## 8. What this does not cover

- **Changing which heavy suites run before vs. after merge.** Pre-merge `go-affected` selection and deferred trunk proof ([the gate reference](../reference/gate.md#tiers)) are unchanged; offer checks only move seconds-long rules ahead of candidate intake.
- **Read-only seats, `triage`, `plan`, and non-landing workflows.** Runs with `TILLR_NON_LANDING=1` or read-only access make no commit offer and never run offer checks.
- **Replacing the pre-merge gate.** `repo-gate change-gate` still runs every fast and change check before `tillr-land` merges to `main` (running offer checks once outside the worker lane per [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) and publishing their authoritative passes to `<git-common-dir>/tillr-gate/evidence/` for trunk proof and later gates).
- **Agentic diff review or compliance seats.** LLM-based review nodes ([diff review](./tillr-diff-review.md), [design-document compliance](./tillr-design-document-check.md)) run as graph nodes after candidate intake, never inside `tillr-gate checks --offer`.

---

## Decision Ledger

`D-OCH1` through `D-OCH4` are the designer's decisions from an operator request; none is an owner ruling, and the owner may overturn any of them. The `Built` column is verified against `HEAD` (`378b6576022d`, 2026-12-08).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OCH1"></a>`D-OCH1` | Designer's decision; the owner may overturn this. Split execution cleanly between `tillr-run` and `tillr-gate`: `tillr-run` (`claude.RunOfferChecks` / `tillr-run offer-check`) intercepts the worker's ending inside the live session after clean-worktree validation and invokes `tillr-gate checks --offer --scope-to-change --base <base> --head <head> --worktree <cwd> --logs <dir>`, so `tillr-gate` remains the single declaration loader, `readsChanged` scoper, progress watchdog, `resultStore` fingerprinter, and `checkresult` classifier. **Rejected:** executing check commands directly inside `tillr-run` without `tillr-gate`, and parking on `land` to run a fast pre-pass in `tillr-drain`. | 2026-11-30 | [Section 4.1](#41-division-of-responsibility-d-och1), [Section 4.2](#42-exact-trigger-ordering-and-degenerate-cases), [Section 4.5](#45-alternatives-considered-and-rejected) | Yes (`och1` in `5151a154`; `och2` in `b9207e3f`) |
| <a id="D-OCH2"></a>`D-OCH2` | Designer's decision; the owner may overturn this. When `tillr-gate checks --offer` classifies as `fail`, `tillr-run` leaves `landing-offer.json` unwritten and returns the check IDs, commands, and bounded output (`30,000` chars inline + scratch log path) immediately in the active session (`isError: true` on `pi` and `native`, `PreToolUse` `deny` on Claude Code, stop-hook continuation on `footer`), short-circuiting repeated `land` calls on the identical `HEAD` SHA via `offer_refused` in `landing-state.json`; when `tillr-gate` classifies as `unknown` for reasons outside `.tillr.toml` / `<checks_dir>/` edits in `base..head`, let the offer park for the drain's existing machinery/stall holds ([Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). | 2026-11-30 | [Section 4.3](#43-how-a-failure-reaches-the-worker-across-harnesses-d-och2), [Section 4.4](#44-could-not-judge-never-convicts-the-workers-commit) | Yes (`och2` in `b9207e3f`) |
| <a id="D-OCH3"></a>`D-OCH3` | Designer's decision; the owner may overturn this. Record pre-candidate offer-check failures by appending `offer-checks.jsonl` in the run's scratch directory and ingesting each line in `tillr-run exec` (`workerRecords.observeOfferChecks`) as `run.offer-check` (`owner = "run"`), emitting zero `call.offered`, `gate.started`, `gate.verdict`, or `drain.refusal` (`step = "gate"`) events so `itemProgress.GateRefusals` stays `0` and `tillr drain retry` never requires `--acknowledge gate-failed`. | 2026-11-30 | [Section 5](#5-recording-a-pre-candidate-failure-without-counting-a-gate-refusal) | Yes (`och2` in `b9207e3f`; `och4` in `7b3fa49d`) |
| <a id="D-OCH4"></a>`D-OCH4` | Designer's decision (amended 2026-12-07 to align with owner ruling [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)); the owner may overturn this. Pin the end-to-end invariant in `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate` (`tools/tillr-drain/drain/offer_check_test.go`), proving in a single worker session (`RunsStarted == 1`) that commit `C1` fails an offer check inside `land` with `landing-offer.json` absent and zero gate invocations, `C2` amends and lands in the same session with the loop-owned candidate gate running `invariant-lint` outside the worker lane (`result == "pass"`, `memory == "passed"`, not `remembered`, since `TILLR_RUN_ID` skips in-lane registry writes under [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), `GateRefusals == 0`, and `run.offer-check` records `C1`. | 2026-12-07 | [Section 6](#6-verification-and-the-named-end-to-end-test) | Yes (`och3` in `a1e9fd49`) |
| <a id="OQ-OCH1"></a>[`OQ-OCH1`](#OQ-OCH1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard convention-over-configuration gate engineering; owner may overturn).** Run `tier: "fast"` checks inside `land` by default, with optional `"offer": true | false` overrides (`budget_ms <= 10000`) for opt-in path-scoped lint checks or opt-outs (Option C). | 2026-12-02, designer | [Section 4.1](#41-division-of-responsibility-d-och1) | Yes (`och1` in `5151a154`; `och4` in `7b3fa49d`) |
