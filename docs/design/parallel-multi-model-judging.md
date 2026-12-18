---
title: "Opt-in parallel multi-model judging with blinded final adjudication and live precision/recall ledger"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-18
tags:
  - tillr
  - drain
  - trace
  - judge
  - adjudication
  - design
summary: "Settles the shared blind-pooling and three-class adjudication package under tools/tillr/adjudicate, opt-in backend-policy judge_panel configuration, two-stage work-then-judge@v1 execution with unanimous-PASS fast path into gate-and-land, strict Stage 1 and Stage 2 JSON schemas, and the .tillr/state.db precision/recall ledger with a read-only tillr-trace judge-ledger face."
depends-on:
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/operating-rulings.md
  - ./landing-principles.md
vantage:
  status-chip: true
---

# Opt-in parallel multi-model judging with blinded final adjudication and live precision/recall ledger

**Status:** 2026-12-18. Decided; implementation has not started. Verified against `cf9e1749c26b`. [`D-PMJ1`](#D-PMJ1) through [`D-PMJ6`](#D-PMJ6) in the [Decision Ledger](#8-decision-ledger) are designer's decisions (synthesized from the operator's filed request and the live `tools/tillr`, `tools/tillr-drain`, and `tools/tillr-trace` contracts), not owner rulings; the owner may overturn any of them. Recorded design decision [`D-JL1`](../reference/tillr-judge-and-lifecycle.md#21-topology-relative-to-gate-and-land-d-jl1) (`2026-11-14, designer`), owner rulings [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24) and [`D-JL25`](../reference/tillr-judge-and-lifecycle.md#a-backend-or-a-judge-that-cannot-run-is-an-alarm-d-jl25), and [Landing Principles](./landing-principles.md) remain binding and unmodified.

> **In short.** A single review model either spends frontier-model budget on every clean diff or misses defects and emits false alarms when downgraded to a cheaper model. Adding an opt-in `judge_panel` block in the external backend policy runs N configured diverse Stage 1 judge backends concurrently on the candidate diff inside `work-then-judge@v1`. When every Stage 1 judge returns `PASS` with zero findings, Stage 2 is skipped and the candidate advances directly into the normal `tillr-gate` then `tillr-land` path. When any Stage 1 judge raises a finding, a shared blind-pooling engine in `tools/tillr/adjudicate` strips all model, provider, backend, ordering, and vote-count labels, deduplicates the findings, and hands them with the diff to one trusted Stage 2 adjudicator under a three-class rubric (`confirmed_defect`, `factually_wrong`, `nit_or_process`) so only `confirmed_defect` findings return to `work`. Every settled panel atomically writes per-judge hit, miss, false-alarm, and nit counts into `.tillr/state.db` for continuous evaluation via `tillr-trace judge-ledger`.

**Why it matters.** On `cf9e1749c26b`, `tools/tillr-trace/backtest_adjudicate.go` (`package main`) holds only the `TILLR-226` offline backtest adjudicator (`unionFindings`, `adjudicateBacktestCohort`, `PiAdjudicator`) with a four-class taxonomy (`real_defect`, `process_objection`, `false_alarm`, `clean`) and unblinded `candidate %s:` labels; running `rg 'b778455245|TILLR-237' --glob '!.tillr/**'` and `git log --all --grep='TILLR-237\|b778455245'` on `cf9e1749c26b` returns no hits, so no shared blind-pooling engine exists yet. Both the saved request and [`docs/tillr/roadmap.md`](../tillr/roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops) (Milestone 3, Stage 3) require one shared blind-pooling and adjudication engine encoded for `tillr-trace backtest` and reused by `tillr-drain`. Settling that shared package home, policy schema, Stage 1/Stage 2 JSON contracts, gate-preserving fast-path semantics, and `.tillr/state.db` ledger unblocks implementation without colliding with standing rulings or `TestArchitecture`.

**The shape.** Six designer decisions cover the full pipeline:

- [`D-PMJ1`](#D-PMJ1): a single shared blind-pooling and adjudication package (`tools/tillr/adjudicate`), honoring the Milestone 3 Stage 3 order by wiring `tools/tillr-trace/backtest_adjudicate.go` onto it first (or reusing an already-landed `TILLR-237` shared package if present) and reusing the same engine in `tillr-drain`.
- [`D-PMJ2`](#D-PMJ2): an opt-in `judge_panel` (`judges` + `adjudicator`) block in the external backend policy JSON ([`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go)).
- [`D-PMJ3`](#D-PMJ3): two-stage parallel execution in `tools/tillr-drain/internal/judgepanel/` hooked into `work-then-judge@v1`'s `judge` node, preserving `tillr-gate` on fast-path PASS and `D-JL24`/`D-JL25` alarms on infra/quota faults.
- [`D-PMJ4`](#D-PMJ4): strict `stage1-verdict.json` outputs with tree-bound path validation and deterministic blinded deduplication that omits all attribution metadata and unconditionally scrubs backend, model, provider, adapter, run ID, and session ID tokens from every judge-derived rendered pooled finding field (`RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, and `Evidence`), failing closed to `judge-unreadable` on any blinding-check error.
- [`D-PMJ5`](#D-PMJ5): strict `stage2-adjudication.json` outputs under the three-class rubric with mechanical outcome derivation.
- [`D-PMJ6`](#D-PMJ6): additive `.tillr/state.db` tables (`judge_panel_runs`, `judge_panel_judge_outcomes`, `judge_panel_findings`) read by `tillr-trace judge-ledger`.

**Needs your ruling:** None. Six designer decisions ([`D-PMJ1`](#D-PMJ1)–[`D-PMJ6`](#D-PMJ6), open to owner overturn) settle the implementation within standing rulings under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

**Reads with:** [The Item Judge and Lifecycle in Tillr](../reference/tillr-judge-and-lifecycle.md) ([`D-JL1`](../reference/tillr-judge-and-lifecycle.md#21-topology-relative-to-gate-and-land-d-jl1), [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24), [`D-JL25`](../reference/tillr-judge-and-lifecycle.md#a-backend-or-a-judge-that-cannot-run-is-an-alarm-d-jl25)), [Landing principles](./landing-principles.md) ([Section 3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [Section 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [Section 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)), and [Operating rulings](../reference/operating-rulings.md) ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)).

---

## 1. Shared blind-pooling and adjudication package (D-PMJ1)

<a id="D-PMJ1"></a>**`D-PMJ1` (Designer's decision; owner may overturn).** Create a new shared Go package at `tools/tillr/adjudicate` (proposed; import path `github.com/mschulkind-oss/tillr/adjudicate`) inside the root `github.com/mschulkind-oss/tillr` module.

### 1.1 Ground truth on `cf9e1749c26b`

- Both `tools/tillr-drain/go.mod` and `tools/tillr-trace/go.mod` already declare `require github.com/mschulkind-oss/tillr v0.0.0` with `replace github.com/mschulkind-oss/tillr => ../tillr`.
- `tools/tillr-trace/backtest_adjudicate.go` is in `package main`, so `tools/tillr-drain` cannot import `unionFindings`, `adjudicateBacktestCohort`, or `PiAdjudicator`.
- Moreover, `unionFindings` in `tools/tillr-trace/backtest_adjudicate.go` emits `- candidate %s: %s (%s)` containing `cell.Candidate.Label` (unblinded), and `truthClasses` uses the four-class `TILLR-226` taxonomy (`real_defect`, `process_objection`, `false_alarm`, `clean`), whereas live multi-model adjudication requires true blind pooling and the three-class per-finding rubric (`confirmed_defect`, `factually_wrong`, `nit_or_process`).
- Running `rg 'b778455245|TILLR-237' --glob '!.tillr/**'` and `git log --all --grep='TILLR-237\|b778455245'` on `cf9e1749c26b` returns no matches; `item-request-b778455245` / `TILLR-237` has not landed.

### 1.2 Package boundary, Stage 3 order, and two-consumer reuse contract

[`docs/tillr/roadmap.md`](../tillr/roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops) (Milestone 3, Stage 3) specifies encoding shared blind-pooling union-of-findings adjudication in `tillr-trace backtest` and reusing it for opt-in parallel multi-model judging in `tillr-drain`. Because `item-request-b778455245` / `TILLR-237` is absent on `cf9e1749c26b`, this decision preserves that exact reuse contract without reversing its order or leaving two divergent engines:

1. **If `item-request-b778455245` / `TILLR-237` has already landed a shared blind-pooling and adjudication package on trunk before this item builds:** `tools/tillr-drain/internal/judgepanel/` reuses that landed package directly instead of creating a second package.
2. **Otherwise (when building directly on `cf9e1749c26b`):** the build creates `tools/tillr/adjudicate` (proposed) and wires both consumers to it in Stage 3 order:
   - **First, `tools/tillr-trace/backtest_adjudicate.go` (plus its callers in `tools/tillr-trace/backtest_cli.go` and `tools/tillr-trace/backtest_adjudicate_test.go`):** extract and upgrade backtest union-of-findings pooling into `tools/tillr/adjudicate` and switch the backtest cohort and callers to the shared per-finding adjudicator interface:
     - Export `PoolAdjudicationJob` (`CaseIndex`, `Pool`, `Diff`, `Prompt`) and `PoolAdjudicator` (`AdjudicatePool(ctx context.Context, job PoolAdjudicationJob) (Stage2Output, error)`) in `tools/tillr/adjudicate`.
     - Replace `unionFindings`'s unblinded `- candidate %s:` formatting with a helper `backtestSubmissions(c BacktestCase, cells []BacktestCell) ([]adjudicate.JudgeSubmission, []string)` feeding `adjudicate.BuildBlindPool` and `adjudicate.RenderBlindedFindings`, with every synthesized `Stage1Finding` strictly conforming to [Section 4.1](#41-stage1-verdictjson-schema) (closed `category` set, valid UTF-8 trimmed non-empty `summary` ≤ 512 bytes, valid UTF-8 trimmed non-empty `evidence` ≤ 2048 bytes). Normalize all variable text fields through a helper `capTrimUTF8(s string, maxBytes int, fallback string) string` that calls `strings.ToValidUTF8(s, "\uFFFD")`, trims whitespace (`strings.TrimSpace`), truncates at the largest valid UTF-8 rune boundary `<= maxBytes`, trims whitespace a second time (eliminating any trailing space exposed at the byte boundary, such as 2047 `'x'` bytes followed by `' '` and `'y'`), and returns `fallback` if the resulting string is empty:
       - Each candidate cell's failed `BacktestCheckOutput` (`check.IsError || (check.ExitCode != nil && *check.ExitCode != 0)`) becomes a `Stage1Finding` with `Path: "diff"`, `Line: 0`, `Category: "regression"`, `Summary: capTrimUTF8(check.Command, 512, "failed check command")`, and `Evidence: capTrimUTF8(check.Output, 2048, fallbackEvidence)` where `fallbackEvidence` is `fmt.Sprintf("check exited with code %d (no output)", *check.ExitCode)` (when `check.ExitCode != nil`) or `"check returned error (no output)"`.
       - A candidate cell with `Outcome.Status == "ok" && Outcome.Verdict == "FAIL"` and no failed check outputs contributes one `Stage1Finding` (`Path: "diff"`, `Line: 0`, `Category: "bug"`, `Summary: "reviewer returned FAIL verdict"`, `Evidence: capTrimUTF8(cell.Outcome.Error, 2048, "FAIL verdict without failed check output")`).
       - Whenever `c.BaselineVerdict == "FAIL"`, `backtestSubmissions` also contributes one blinded baseline `JudgeSubmission` with a `Stage1Finding` (`Path: "diff"`, `Line: 0`, `Category: "bug"`, `Summary: "recorded historical verdict was FAIL"`, `Evidence: "historical run rejected this change"`). This ensures every contested case (`!unanimousWith(verdicts, c.BaselineVerdict)` — including recorded `FAIL` when all replay candidates return `PASS`) yields a non-empty `BlindPool` (`len(pool.Findings) >= 1`) for the adjudicator to evaluate rather than silently collapsing to an empty pool.
       - All candidate labels/models (`cell.Candidate.Label`, `cell.Candidate.Model`) and baseline identity (`c.BaselineModel`, `c.RunID`) are passed in `PoolOptions.ScrubTerms` (with derived provider/model short tokens in `PoolOptions.ScrubWordTerms`). Update `parseBacktestCandidate` in [`tools/tillr-trace/backtest.go`](../../tools/tillr-trace/backtest.go) to validate that `Label` and `Model` consist solely of `[a-zA-Z0-9._:/-]+` characters (matching `Policy.Check()` in [Section 2.2](#22-schema-and-strict-validation), rejecting specs such as `<***>=vendor/model` at parse time); for any pre-existing historical `BacktestCase` record whose `BaselineModel` or `RunID` contains characters outside that set, `BuildBlindPool`'s character-disjoint sentinel selection ([Section 4.2](#42-blind-pooling-and-deterministic-deduplication)) still guarantees clean scrubbing without self-matching.
     - Retire the legacy `Adjudicator`, `AdjudicationJob`, `AdjudicationResult`, and 4-class `ADJUDICATION:` footer parser (`adjudicationFooter`, `parseAdjudicationFooter`) in `tools/tillr-trace/backtest_adjudicate.go`. Migrate `PiAdjudicator` to implement `adjudicate.PoolAdjudicator` (`AdjudicatePool`), switch `adjudicateBacktestCohort(adj adjudicate.PoolAdjudicator, ...)` and its CLI caller in `tools/tillr-trace/backtest_cli.go` (`var adj adjudicate.PoolAdjudicator`) to `adjudicate.PoolAdjudicator`, and update `fakeAdjudicator` in `tools/tillr-trace/backtest_adjudicate_test.go` to implement `AdjudicatePool` returning per-finding `adjudicate.Stage2Output`.
     - In `adjudicateBacktestCohort`, reduce the per-finding `Stage2Output.Decisions` for each contested case to the single scalar `GroundTruthCase.Class` (joining per-finding reasons into `GroundTruthCase.Reason`) via a deterministic precedence function `adjudicate.ReduceToBacktestClass(decisions []Stage2Decision) string`:
       1. If any finding is `confirmed_defect` → `real_defect`.
       2. Else if any finding is `factually_wrong` → `false_alarm`.
       3. Else if any finding is `nit_or_process` → `process_objection`.
       4. Else (empty decision set) → `clean`.
       This total reduction produces one scalar class for every valid multi-finding case (for example, mixed `factually_wrong` + `nit_or_process` reduces deterministically to `false_alarm`, aligning with `scoreBacktestCell` in `tools/tillr-trace/backtest.go`) while preserving existing `ground-truth.json` `BacktestGroundTruth` schema and human `override` compatibility.
   - **Second, `tools/tillr-drain/internal/judgepanel/`:** reuse the exact same `tools/tillr/adjudicate` pooling, label-stripping, prompt-rendering, strict decoding, and settlement engine for live Stage 1 / Stage 2 judging.

`tools/tillr/adjudicate` (proposed) depends only on the Go standard library (zero SQLite, zero drain, and zero harness subprocess dependencies) and exports:

- Stage 1 verdict and finding types plus strict decoder (`Stage1Verdict`, `Stage1Finding`, `DecodeOptions`, `DecodeStage1Verdict`).
- Blind pooling, scrubbing, and deterministic deduplication (`JudgeSubmission`, `PoolOptions`, `PooledFinding`, `BlindPool`, `BuildBlindPool`, `RenderBlindedFindings`).
- Stage 2 rubric constants, adjudicator interface, prompt renderer, strict decoder, mechanical settlement, and backtest case-class reducer (`ClassConfirmedDefect`, `ClassFactuallyWrong`, `ClassNitOrProcess`, `Stage2Decision`, `Stage2Output`, `PoolAdjudicationJob`, `PoolAdjudicator`, `DecodeStage2Output`, `RenderAdjudicatorPrompt`, `PanelSettlement`, `JudgeScore`, `Settle`, `ReduceToBacktestClass`).

Execution stays harness-agnostic in each caller: `tools/tillr-drain` executes Stage 1 judges and the Stage 2 adjudicator through its existing `Steps.Run` / `run.Request` backend adapter pipeline (supporting Pi, Claude Code, AGY, and Muse uniformly), while `tools/tillr-trace` drives offline backtest adjudication via the shared `adjudicate.PoolAdjudicator` interface (`PiAdjudicator` in `backtest_adjudicate.go` / `backtest_cli.go`, and `fakeAdjudicator` in `backtest_adjudicate_test.go`) and adds `judge-ledger` ([Section 6.2](#62-tillr-trace-judge-ledger-read-face)).

---

## 2. Opt-in backend policy configuration (D-PMJ2)

<a id="D-PMJ2"></a>**`D-PMJ2` (Designer's decision; owner may overturn).** Add an optional `judge_panel` block (`JudgePanel *JudgePanel` with JSON tag `json:"judge_panel,omitempty"`) to `policy.Policy` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go).

### 2.1 Why backend policy rather than `.tillr.toml`

- Tracked `.tillr.toml` holds language-agnostic repository policy (`tools/tillr/settings/settings.go`) and must not hardcode machine-local model IDs or provider credentials.
- External `--policy` / `--profile` JSON files (`policy.Policy`) already own all backend definitions (`backends`) and role-to-backend mappings (`seats`).
- Keeping `seats.review` as a single backend preserves [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24) (no multi-backend `preference` fallback lists on `seats`), while `judge_panel` expresses an explicit opt-in parallel panel plus trusted adjudicator.

### 2.2 Schema and strict validation

```json
{
  "judge_panel": {
    "judges": ["pi-judge-fast", "claude-judge-fast", "agy-judge-fast"],
    "adjudicator": "pi-designer"
  }
}
```

- **Default / opt-in off:** When `judge_panel` is absent (`nil`), `tillr-drain` executes today's single-model `review` seat with zero behavioral change.
- **Strict decode:** `JudgePanel` implements strict JSON decoding (`DisallowUnknownFields`, single JSON object) inside `Policy.UnmarshalJSON` so typos in `judge_panel` keys fail fast at policy load instead of being silently ignored.
- **`Policy.Check()` validation when `judge_panel != nil`:**
  1. `len(judges) >= 2` (a single-judge "panel" is refused; omit `judge_panel` for single-model judging).
  2. Every entry in `judges` is non-empty, unique by backend name (no duplicate backend keys), and declared in `Policy.Backends`.
  3. **Model diversity and identifier hygiene (`run.Backend` in [`tools/tillr-run/run/request.go`](../../tools/tillr-run/run/request.go)):** Every backend listed in `judge_panel.judges` must declare a concrete non-empty `Model` (and no multi-model `Models` rotation list, so each panel slot resolves deterministically to one model), and the trimmed, lowercased `Backend.Model` values across `judge_panel.judges` must be **pairwise distinct** (two backend keys pointing to the same model are refused). Every judge backend key and `Backend.Model` must consist solely of `[a-zA-Z0-9._:/-]+` characters (so no scrub term can ever contain the `<***>` redaction sentinel characters `<`, `*`, or `>`).
  4. `adjudicator` is non-empty and declared in `Policy.Backends` (no silent fallback to `default_backend` or `seats.review`).
- **`Policy.CheckAdapters()`** validates the adapter binary of every backend referenced in `judge_panel.judges` and `judge_panel.adjudicator`.
- Tracked [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) remains an example policy (`"example": true`) and does not activate `judge_panel` by default; `config/tillr/seats.json` requires no new seat because both Stage 1 judges and the Stage 2 adjudicator run under the existing `review` seat role (`access: read_only`).

---

## 3. Two-stage workflow execution and fast-path semantics (D-PMJ3)

<a id="D-PMJ3"></a>**`D-PMJ3` (Designer's decision; owner may overturn).** Hook the opt-in two-stage panel into the `judge` node of `work-then-judge@v1` (the active `git-lean` workflow in [`.tillr.toml`](../../.tillr.toml) and [`config/tillr/charters/git-lean/workflows/work-then-judge@v1.json`](../../config/tillr/charters/git-lean/workflows/work-then-judge@v1.json)), implemented in a new drain subpackage `tools/tillr-drain/internal/judgepanel/` (proposed) invoked through thin bridge wrappers in `tools/tillr-drain/drain/`.

### 3.1 Scope of hook

- On `cf9e1749c26b`, `work-then-judge@v1` declares two stages (`work` -> `judge`, with no `evaluator_slot`). `(*Loop).settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) settles `work-then-judge`'s `judge` stage (`isWorkThenJudgeRejected`, `workThenJudgeFailureDetail`) and calls `(*Loop).finishWorkflow` in [`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go). For an eligible commit-bearing passing candidate, `(*Loop).finishWorkflow` settles the workflow outcome and returns `(false, nil)` so its caller `(*Loop).settle` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) continues into candidate construction (`attachWorkflowJudge`) and hands the candidate to `(*Loop).verify` (directly or via `candidateReadyKind` → `(*Loop).verifyStepOnce`), which invokes `tillr-gate` and `tillr-land`.
- When `policy.JudgePanel != nil` and the dispatched stage is `work-then-judge@v1` stage `id: "judge"` (`seat: "review"`, `access: "read_only"`), `tillr-drain` executes the two-stage panel instead of a single free-form Markdown `judge` run.
- Workflows without a `work-then-judge@v1` `judge` node (`single-worker@v1`, `conflict-answer@v1`, `split-call@v1`) are unaffected.

### 3.2 Stage 1: parallel fan-out and partial-result retention

1. `tillr-drain` computes the immutable candidate diff `git diff <itemBaseSHA>..<headSHA>` once against the read-only lane worktree (matching the `judgeWorkflowNode` `briefBaseSHA = itemBaseSHA` rule in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)).
2. All `N` configured `judge_panel.judges` backends are dispatched concurrently in goroutines bounded by the panel's `N` entries, each with:
   - a deterministic per-judge run ID `<judge-run-id>-j<1..N>` (bounded via existing run-ID bounding conventions),
   - an independent fresh session (`FreshSession: true`) and isolated scratch subdirectory `<run-dir>/panel/j<1..N>/` so judges cannot observe each other's prompts, transcripts, or verdict files,
   - `access: read_only` against the same candidate worktree, and
   - an explicit `stage1-verdict.json` output path inside its own scratch subdirectory.
3. **Resumable panel receipt:** Completed judge verdicts for `(item_id, attempt, base_sha, head_sha)` are persisted in `<run-dir>/panel/receipt.json` (keyed by judge backend and candidate `head_sha` + `tree`). If one sibling judge hits a quota pause or restart, already-completed valid judge verdicts for the exact same candidate tree are reused on resume instead of re-spending those models (mirroring `dispatchQuotaOpen` in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go)).
4. **No silent fallback on failure (standing rulings [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24) and [`D-JL25`](../reference/tillr-judge-and-lifecycle.md#a-backend-or-a-judge-that-cannot-run-is-an-alarm-d-jl25)):**
   - Every one of the `N` configured judges must return a valid `stage1-verdict.json`.
   - If any judge backend ends with an infrastructure error or quota refusal, `tillr-drain` records the backend's closure/quota state, raises the existing `backend-closed` or `backend-window` alarm, and holds the item (retaining the lane and completed sibling verdicts in `receipt.json`). It never silently drops a failed judge from the panel and never declares unanimous PASS from `N - 1` judges.
   - If a judge exits normally with a missing or schema-invalid `stage1-verdict.json`, `tillr-drain` resumes that judge's own session once with the exact validator error (matching single-judge `isJudgeFormRejection` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)); a second refusal holds the item as `judge-unreadable` (`ReasonJudgeUnreadable`).
   - Spend (`usage_tokens`, `usage_cost_usd`) from every Stage 1 judge run and Stage 2 adjudicator run is recorded in `runs` and counted by `(*Loop).countSpend`.

### 3.3 Fast-path unanimous PASS (gate-preserving)

- When all `N` Stage 1 judges return `verdict: "PASS"` with `len(findings) == 0`:
  1. Stage 2 is **skipped** (zero adjudicator dispatch, zero adjudicator spend).
  2. The unanimous-PASS panel record (`fast_path = 1`, `final_outcome = "pass"`) and per-judge rows are written atomically to `.tillr/state.db` ([Section 6](#6-sqlite-precision-and-recall-ledger-and-tillr-trace-read-face-d-pmj6)).
  3. The `judge` workflow node is marked `"passed"`, and `(*Loop).finishWorkflow` settles the workflow and returns `(false, nil)` so `(*Loop).settle` continues directly into candidate construction and `(*Loop).verify` (or `candidateReadyKind` → `(*Loop).verifyStepOnce`) for the normal **gate → land** path (`tillr-gate` followed by `tillr-land`).
- **Why unanimous PASS does not bypass `tillr-gate`:** Under [`D-JL1`](../reference/tillr-judge-and-lifecycle.md#21-topology-relative-to-gate-and-land-d-jl1) and [Landing Principles](./landing-principles.md) ([Section 3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [Section 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [Section 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)), the judge runs before the gate and `tillr-land` requires a passing bound `gate.verdict` on `(base_sha, head_sha^{tree})`. The fast path eliminates Stage 2 adjudication latency and spend while preserving full gate verification before trunk movement.

### 3.4 Stage 2 trigger and return-to-work routing

- Whenever at least one Stage 1 judge returns `verdict: "FAIL"` (or any finding), `tillr-drain` builds the blinded pool via `adjudicate.BuildBlindPool` and renders the Stage 2 prompt via `adjudicate.RenderAdjudicatorPrompt` ([Section 4](#4-stage-1-judge-verdict-schema-and-blind-pool-deduplication-d-pmj4)), then dispatches one read-only Stage 2 run on `judge_panel.adjudicator` (`runID: <judge-run-id>-adj`, isolated scratch `<run-dir>/panel/adjudicator/`).
- If `adjudicate.BuildBlindPool` or `adjudicate.RenderAdjudicatorPrompt` returns an error (for example, a fail-closed post-scrub blinding violation), `judgepanel.Run` does **not** dispatch Stage 2; it retains the Stage 1 receipts and holds the item as `judge-unreadable` (`ReasonJudgeUnreadable`) with the exact blinding error detail.
- The same `D-JL24`/`D-JL25` alarm rules and single-resume form-validation rule apply to the Stage 2 adjudicator.
- `adjudicate.Settle` computes the final outcome and per-judge scores:
  - **Zero `confirmed_defect` findings:** record ledger rows (`fast_path = 0`, `final_outcome = "pass"`), mark `judge` `"passed"`, and let `(*Loop).finishWorkflow` return `(false, nil)` so `(*Loop).settle` continues into `(*Loop).verify` (`tillr-gate` → `tillr-land`).
  - **One or more `confirmed_defect` findings:** record ledger rows (`fast_path = 0`, `final_outcome = "fail"`), format **only** the `confirmed_defect` findings (path, line, adjudicator `reason`, and `actionable_fix` — omitting all `factually_wrong` and `nit_or_process` items) into `Candidate.RefusalDetail`, mark `judge` `"failed"`, and refuse with `RefusalVerifyNotDone` so the item returns cleanly to `work` on the next attempt.

---

## 4. Stage 1 judge verdict schema and blind-pool deduplication (D-PMJ4)

<a id="D-PMJ4"></a>**`D-PMJ4` (Designer's decision; owner may overturn).** Require every Stage 1 panel judge to emit a strict `stage1-verdict.json` file, and deduplicate and blind pooled findings deterministically in `tools/tillr/adjudicate.BuildBlindPool`.

### 4.1 `stage1-verdict.json` schema

Illustrative schema specimen (hypothetical candidate diff; not a defect on `cf9e1749c26b`):

```json
{
  "verdict": "FAIL",
  "findings": [
    {
      "path": "pkg/example/parser.go",
      "line": 42,
      "category": "bug",
      "summary": "Zero limit causes integer division by zero when computing batch size.",
      "evidence": "parseLimit accepts 0 and divides totalItems by limit without guarding limit <= 0."
    }
  ]
}
```

`DecodeStage1Verdict(raw []byte, opts DecodeOptions)` enforces:

1. Single JSON object, `DisallowUnknownFields`, and duplicate-key rejection.
2. `verdict` is strictly `"PASS"` or `"FAIL"`.
3. `verdict == "PASS"` requires `len(findings) == 0`; `verdict == "FAIL"` requires `len(findings) >= 1`.
4. Each finding requires:
   - `path`: non-empty clean repo-relative slash path (no leading `/`, no `..` traversal), or `"diff"` for cross-file findings. When `opts.AllowedPath != nil`, `opts.AllowedPath(path)` must return `true`; in live `tillr-drain` execution, `AllowedPath` is always populated from the candidate's `baseSHA^{tree}` and `headSHA^{tree}` (`git ls-tree -r --name-only`) plus `"diff"`, so a fabricated path such as `pi-judge-fast/file.go` is refused at Stage 1 decode time as a form error (triggering the single form-fix resume, then `ReasonJudgeUnreadable`).
   - `line`: integer `>= 0` (`0` for file-level or diff-level findings).
   - `category`: one of the closed set `"bug"`, `"missing-test"`, `"gap"`, `"regression"`, `"security"`, `"unasked-change"`, `"other"`.
   - `summary`: non-empty valid UTF-8 single-sentence defect statement (`DecodeStage1Verdict` applies `strings.TrimSpace` before verifying `len > 0 && len <= 512` and stores the trimmed value).
   - `evidence`: non-empty valid UTF-8 supporting observation referencing diff/code/checks (`DecodeStage1Verdict` applies `strings.TrimSpace` before verifying `len > 0 && len <= 2048` and stores the trimmed value).

### 4.2 Blind pooling and deterministic deduplication

`BuildBlindPool(submissions []JudgeSubmission, opts PoolOptions) (BlindPool, error)` and `RenderAdjudicatorPrompt` strip all judge attribution metadata, deduplicate safely before scrubbing, and unconditionally scrub all configured model/provider/run labels across **every** judge-derived rendered field with zero exceptions:

1. **Exact byte-for-byte pre-scrub deduplication (provably keeps distinct observations separate):**
   - `BuildBlindPool` validates every input `Stage1Finding` against the [Section 4.1](#41-stage1-verdictjson-schema) field constraints (`path`, `line >= 0`, closed `category` set, valid UTF-8 already-trimmed `strings.TrimSpace(s) == s` non-empty `summary` ≤ 512 bytes, valid UTF-8 already-trimmed `strings.TrimSpace(s) == s` non-empty `evidence` ≤ 2048 bytes) so live and backtest callers share the exact same schema invariant.
   - Deduplication runs on the **pre-scrub** finding fields before redaction so scrubbing distinct tokens (such as backend keys `route-a` and `route-b`) can never collapse two distinct defects into one finding ID.
   - Two findings merge into the same `PooledFinding` (whether emitted by different judges or repeated verbatim by the same judge) **if and only if** all five pre-scrub fields are byte-for-byte identical (preserving exact character case, internal whitespace, and punctuation — with no lowercasing or lossy normalization):
     - `cleanPath` (the verified unredacted `path.Clean(Path)`) is equal,
     - `category` is equal,
     - `line` is equal,
     - trimmed `summary` is byte-for-byte equal (`a.Summary == b.Summary`), and
     - trimmed `evidence` is byte-for-byte equal (`a.Evidence == b.Evidence`).
   - Because any difference in `summary` or `evidence` — including case-sensitive symbol or environment-key differences (`'The lookup reads PATH.'` vs `'The lookup reads path.'`), distinct tokens (`'route-a fails validation.'` vs `'route-b fails validation.'`), internal whitespace/punctuation differences, or differing observations (`'The handler rejects valid input.'` vs `'The handler accepts invalid input.'`) — produces distinct keys, mechanical pooling **never** conflates two distinct observations into a single finding ID. Every distinct observation receives its own sequential finding ID so Stage 2 can classify each independently, while semantically equivalent `confirmed_defect` findings phrased differently by different judges are grouped cleanly by the Stage 2 adjudicator via `duplicate_of` ([Section 5.2](#52-stage2-adjudicationjson-schema-and-mechanical-settlement)).
   - When exact duplicates merge, the pooled finding keeps the shared `(line, summary, evidence)` and records the deduplicated sorted slice of contributing judge backend names in `PooledFinding.Contributors` (a private field excluded from JSON/prompt serialization to Stage 2). Exact duplicate findings from the same judge collapse into one `PooledFinding` with that judge listed once in `Contributors`.
2. **Zero judge-attribution metadata and unconditional scrubbing of all five judge-derived rendered fields:**
   - By construction, `PooledFinding`'s prompt-visible fields (`ID`, `RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, `Evidence`) omit all attribution metadata: backend names, model IDs, provider names, adapter names, Stage 1 `run_id`s, `session_id`s, judge indices/order, and per-finding vote counts (never "2 of 3 judges flagged this"). `PooledFinding.Contributors` and the unredacted verified fields `PooledFinding.Path`, `PooledFinding.Line` (`int`), and `PooledFinding.Category` (used for deduplication, `.tillr/state.db` `judge_panel_findings`, and `RefusalDetail` returned to `work`) are excluded from Stage 2 prompt serialization.
   - `opts.ScrubTerms` (compound substring terms) contains every configured Stage 1 backend name, full model ID (`provider/model`), adapter name (`run-pi`, `run-claude`, `run-agy`, `run-muse`), every Stage 1 judge `run_id` (`<judge-run-id>-j<1..N>`), the parent `<judge-run-id>`, and every Stage 1 `session_id` (plus backtest `Label`, `Model`, `BaselineModel`, and `RunID`). `opts.ScrubWordTerms` (short single-token identifier-boundary terms) contains derived bare model names (suffix after `/`) and provider prefixes (substring before `/`). Empty entries in either slice are ignored, and every term is escaped with `regexp.QuoteMeta`.
   - **Character-disjoint sentinel selection:** By default, `BuildBlindPool` uses the non-alphanumeric redaction sentinel `<***>`, which is guaranteed disjoint from every valid live panel (`Policy.Check()`) and every valid backtest CLI spec (`parseBacktestCandidate`) because both restrict identifiers to `[a-zA-Z0-9._:/-]+`. If any non-empty term in `opts.ScrubTerms` or `opts.ScrubWordTerms` nevertheless shares a rune (case-insensitively) with `<***>` (for example from a pre-existing historical backtest corpus record or direct library caller), `BuildBlindPool` deterministically selects a fallback 3-rune sentinel `string([]rune{r, r, r})` from the first non-letter, non-digit, non-underscore, non-whitespace Unicode graphic symbol `r >= 0x25A0` with `unicode.SimpleFold(r) == r` (starting at `U+25A0`, `■■■`) that shares zero runes with any term in `opts.ScrubTerms ∪ opts.ScrubWordTerms` (failing closed with a blinding error if none exists).
   - **Fixed-point scrubbing (`scrubToFixedPoint`):** Replacements run longest-term-first using the chosen sentinel across compound terms (`(?i)<quoted>`) and short word terms (`(?i)(^|[^a-z0-9_])<quoted>([^a-z0-9_]|$)`, preserving `${1}` and `${2}`), **iterated to a fixed point** until a full pass makes zero replacements, followed by collapsing adjacent repeated sentinels (`sentinel + sentinel` → `sentinel`). Because the chosen sentinel contains zero `[a-zA-Z0-9_]` characters and shares zero runes with any scrub term, no scrub term can ever overlap an inserted sentinel; every replacement strictly consumes at least one non-sentinel rune, guaranteeing termination in at most `utf8.RuneCountInString(input)` replacements and guaranteeing zero remaining matches at the fixed point — even when an earlier replacement exposes a new identifier boundary (for example `'bugx fails validation.'` with backend key `x` and model `vendor/bug` rewrites `'bugx'` → `'bug<***>'` → `'<***><***>'` → `'<***>'`) or when two word-term occurrences share a separator (`'bug bug'` → `'<***> <***>'`).
   - After deduplication completes, scrubbing runs **unconditionally** on **all five** judge-derived rendered fields of every pooled finding — `RenderedPath` (derived from `Path`), `RenderedLine` (derived from `strconv.Itoa(Line)`), `RenderedCategory` (derived from `Category`), `Summary`, and `Evidence` — with **zero exceptions**. Thus:
     - If a tracked or candidate-added path contains a configured provider, model, or backend token (for example `tools/tillr-run/backends/pi/obstacle.ts` when `pi` is a configured provider prefix), `RenderedPath` carries `tools/tillr-run/backends/<***>/obstacle.ts` while `PooledFinding.Path` retains the exact verified repository path for ledger persistence and `work` refusal details.
     - If a configured backend key or model token collides with a numeric line number (for example backend key `42` alongside a finding with `line: 42`), `RenderedLine` carries `<***>` while `PooledFinding.Line` retains `42` internally.
     - If a configured model's bare name collides with a Stage 1 category value (for example a policy configuring `vendor/bug` alongside a finding with `category: "bug"`), `RenderedCategory` carries `<***>` while `PooledFinding.Category` retains `"bug"` internally.
   - `DecodeStage1Verdict` with `DecodeOptions.AllowedPath` additionally ensures live Stage 1 judges can only cite `"diff"` or paths present in `baseSHA^{tree} ∪ headSHA^{tree}`, preventing fabricated paths at decode time before pooling even starts.
   - `RenderAdjudicatorPrompt` executes a **post-scrub blinding check** using the exact same compiled matcher set (`opts.ScrubTerms` and `opts.ScrubWordTerms`) over all five judge-derived rendered finding fields (`RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, `Evidence`) of every `PooledFinding` (never emitting attribution headers or vote counts). Engine-generated sequential finding IDs (`F-001`, `F-002`, …), static English rubric boilerplate, and the separately supplied raw Git diff are not judge-authored input and are outside the judge-text post-scrub scan, so every valid finding produced by `BuildBlindPool` (including edge cases such as `vendor/F-001`, `vendor/bug`, backend key `42` with `line: 42`, or `'bugx fails validation.'`) provably scrubs to a fixed point with zero remaining matches and proceeds to Stage 2. If any scrub term nevertheless survives in `(RenderedPath, RenderedLine, RenderedCategory, Summary, Evidence)` (defense-in-depth fail-closed guard against unpooled or mutated inputs), `RenderAdjudicatorPrompt` returns a blinding error, Stage 2 is not dispatched, and `judgepanel.Run` holds the item as `judge-unreadable` (`ReasonJudgeUnreadable`).
3. **Order blinding:**
   - Pooled findings are sorted deterministically by `(cleanPath, line, category, sha256(preScrubSummary), sha256(preScrubEvidence))` and assigned opaque engine-generated 1-based sequential IDs formatted as `fmt.Sprintf("F-%03d", i+1)` (minimum three digits, growing naturally to four or more digits when the pool exceeds 999 findings: `F-001`, `F-002`, …, `F-999`, `F-1000`, …). Because ordering depends only on the finding content, judge invocation order cannot leak identity to the adjudicator.

---

## 5. Stage 2 adjudicator rubric and settlement (D-PMJ5)

<a id="D-PMJ5"></a>**`D-PMJ5` (Designer's decision; owner may overturn).** Enforce a single three-class rubric (`confirmed_defect`, `factually_wrong`, `nit_or_process`) in `stage2-adjudication.json` and derive pass/fail mechanically in `adjudicate.Settle`.

### 5.1 Single consistent rubric

The Stage 2 adjudicator prompt (rendered by `adjudicate.RenderAdjudicatorPrompt`) instructs the trusted adjudicator to verify each blinded finding (`F-001`, `F-002`, …) directly against the candidate diff, the item's request/criteria, and repository files in the read-only worktree, classifying each finding into **exactly one** class:

| Class | Constant | Meaning | Candidate effect | Judge ledger effect |
| :--- | :--- | :--- | :--- | :--- |
| `confirmed_defect` | `ClassConfirmedDefect` | Real, verifiable defect in the diff (incorrect behavior, bug, violated criterion, regression, broken invariant, missing required test for changed behavior, security defect, or destructive unasked change). | Rejects candidate; sent back to `work`. | `+1 confirmed_hits` for each contributor; `+1 confirmed_misses` for every non-contributing Stage 1 judge in the panel. |
| `factually_wrong` | `ClassFactuallyWrong` | Judge misread the diff or tree, cited nonexistent behavior, claimed a test/guard is missing when it is present, or contradicted the saved request/criteria. | Does not reject candidate. | `+1 factually_wrong` (false alarm) for each contributor. |
| `nit_or_process` | `ClassNitOrProcess` | Style preference, subjective naming/refactor suggestion, or process/ceremony objection not required by the criteria or repository rules. | Does not reject candidate. | `+1 nit_or_process` for each contributor (tracked separately from `factually_wrong`). |

### 5.2 `stage2-adjudication.json` schema and mechanical settlement

Illustrative schema specimen (continuing the hypothetical `pkg/example/parser.go` specimen above; not a defect on `cf9e1749c26b`):

```json
{
  "decisions": [
    {
      "finding_id": "F-001",
      "classification": "confirmed_defect",
      "reason": "parseLimit accepts 0 and the caller divides totalItems by limit without a zero check.",
      "actionable_fix": "Reject limit <= 0 in parseLimit and add a unit test covering limit == 0."
    }
  ]
}
```

`DecodeStage2Output(raw []byte, expectedIDs []string)` enforces:

1. Single JSON object, `DisallowUnknownFields`, and duplicate-key rejection.
2. Every ID in `expectedIDs` appears **exactly once** (no missing IDs, no duplicate IDs, no invented IDs).
3. `classification` is one of `confirmed_defect`, `factually_wrong`, `nit_or_process`.
4. Optional `duplicate_of` (`string`, omitted or `""` when not a semantic duplicate): when non-empty, permitted **only** when `classification == "confirmed_defect"`, must name a strictly earlier ID in `expectedIDs` by slice position (`indexOf(expectedIDs, duplicate_of) < indexOf(expectedIDs, finding_id)` — never lexical string comparison, so four-or-more-digit IDs such as `F-1000` linking to `F-999` remain valid and acyclic for any pool size), and the target entry must itself have `classification == "confirmed_defect"` and `duplicate_of == ""` (depth-1 canonical root, zero chains).
5. `reason` is non-empty for every decision; `actionable_fix` is non-empty whenever `classification == "confirmed_defect"` and `duplicate_of == ""`.

`adjudicate.Settle(pool, output)` mechanically derives:

- **Canonical confirmed defect groups:** Each `confirmed_defect` entry with `duplicate_of == ""` defines one canonical defect group whose contributor set is the set-union of `PooledFinding.Contributors` across that canonical finding and every `confirmed_defect` finding pointing to it via `duplicate_of`.
- `Passed = (len(canonicalConfirmedGroups) == 0)` (eliminating contradictory top-level verdict strings).
- `ConfirmedFindings`: the ordered slice of canonical `confirmed_defect` findings (`duplicate_of == ""`) to format into `Candidate.RefusalDetail` (so the `work` seat receives each confirmed defect once without duplicate noise).
- `JudgeScores`: per-judge `{Backend, Verdict, ConfirmedHits, ConfirmedMisses, FactuallyWrong, NitOrProcess}` ready for atomic storage in `.tillr/state.db`:
  - Each judge is credited **at most once per canonical `confirmed_defect` group** (`confirmed_hits += 1` if the judge is in the group's union contributor set, else `confirmed_misses += 1`), so neither exact duplicates collapsed in `BuildBlindPool` nor differently-worded semantic duplicates linked via `duplicate_of` can inflate a judge's hits or falsely charge misses to sibling judges who caught the same defect in different words.
  - Each judge is charged `factually_wrong += 1` or `nit_or_process += 1` once per distinct `PooledFinding` in `Contributors` classified `factually_wrong` or `nit_or_process` (exact byte-for-byte duplicates from the same judge collapse in `BuildBlindPool` to one `PooledFinding` and are charged once, while distinct false alarms remain charged individually).

---

## 6. SQLite precision and recall ledger and tillr-trace read face (D-PMJ6)

<a id="D-PMJ6"></a>**`D-PMJ6` (Designer's decision; owner may overturn).** Register three additive drain-owned SQLite tables in `tools/tillr-drain/schema/ddl/judge_panel.go` (proposed) and `tools/tillr-drain/schema/schema.go`, write them atomically from `tillr-drain` on panel settlement, and add a read-only `tillr-trace judge-ledger` command in `tools/tillr-trace/`.

### 6.1 `.tillr/state.db` schema (one writer: `tillr-drain`)

Following [`tools/tillr-drain/schema/ddl/base_replay_memo.go`](../../tools/tillr-drain/schema/ddl/base_replay_memo.go) and [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go), register `ddl.JudgePanelDDL` under owner `"drain"` via `store.RegisterDDL`:

```sql
CREATE TABLE IF NOT EXISTS judge_panel_runs (
  panel_id               TEXT PRIMARY KEY,
  item_id                TEXT NOT NULL,
  attempt                INTEGER NOT NULL,
  judge_run_id           TEXT NOT NULL,
  base_sha               TEXT NOT NULL,
  head_sha               TEXT NOT NULL,
  fast_path              INTEGER NOT NULL CHECK (fast_path IN (0, 1)),
  adjudicator_backend    TEXT NOT NULL DEFAULT '',
  adjudicator_model      TEXT NOT NULL DEFAULT '',
  adjudicator_run_id     TEXT NOT NULL DEFAULT '',
  final_outcome          TEXT NOT NULL CHECK (final_outcome IN ('pass', 'fail')),
  confirmed_count        INTEGER NOT NULL DEFAULT 0,
  factually_wrong_count  INTEGER NOT NULL DEFAULT 0,
  nit_or_process_count   INTEGER NOT NULL DEFAULT 0,
  recorded_at            INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_judge_panel_runs_item ON judge_panel_runs(item_id, attempt);
CREATE INDEX IF NOT EXISTS idx_judge_panel_runs_recorded ON judge_panel_runs(recorded_at);

CREATE TABLE IF NOT EXISTS judge_panel_judge_outcomes (
  panel_id          TEXT NOT NULL,
  judge_backend     TEXT NOT NULL,
  judge_model       TEXT NOT NULL,
  judge_run_id      TEXT NOT NULL,
  verdict           TEXT NOT NULL CHECK (verdict IN ('PASS', 'FAIL')),
  confirmed_hits    INTEGER NOT NULL DEFAULT 0,
  confirmed_misses  INTEGER NOT NULL DEFAULT 0,
  factually_wrong   INTEGER NOT NULL DEFAULT 0,
  nit_or_process    INTEGER NOT NULL DEFAULT 0,
  cost_usd          REAL,
  tokens            INTEGER,
  wall_ms           INTEGER NOT NULL DEFAULT 0,
  recorded_at       INTEGER NOT NULL,
  PRIMARY KEY (panel_id, judge_backend),
  FOREIGN KEY (panel_id) REFERENCES judge_panel_runs(panel_id)
);
CREATE INDEX IF NOT EXISTS idx_judge_panel_outcomes_model ON judge_panel_judge_outcomes(judge_model, recorded_at);

CREATE TABLE IF NOT EXISTS judge_panel_findings (
  panel_id          TEXT NOT NULL,
  finding_id        TEXT NOT NULL,
  path              TEXT NOT NULL,
  line              INTEGER NOT NULL DEFAULT 0,
  category          TEXT NOT NULL,
  summary           TEXT NOT NULL,
  classification    TEXT NOT NULL CHECK (classification IN ('confirmed_defect', 'factually_wrong', 'nit_or_process')),
  duplicate_of      TEXT NOT NULL DEFAULT '',
  reason            TEXT NOT NULL,
  contributors_json TEXT NOT NULL,
  recorded_at       INTEGER NOT NULL,
  PRIMARY KEY (panel_id, finding_id),
  FOREIGN KEY (panel_id) REFERENCES judge_panel_runs(panel_id)
);
```

- **Deterministic `panel_id` and idempotent writes:** `panel_id` is `<judge_run_id>` (unique per `(item_id, attempt, judge_run_id)`). Settlement inserts into all three tables inside one `store.WriteTx` using `ON CONFLICT DO NOTHING` so a crash-recovery replay of settlement never double-counts judge outcomes.
- **Nullable `cost_usd` and `tokens`:** When a backend does not report usage, store SQL `NULL` (never fabricate `0`), matching `spendWords` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go).
- **Schema compatibility:** Because the three tables are purely additive (`CREATE TABLE IF NOT EXISTS`) and `tools/tillr-trace/store.go` already inspects `sqlite_master` on read-only open, older stores open cleanly without requiring a destructive migration, and `store.OpenMigrated` applies `JudgePanelDDL` automatically on write-open.

### 6.2 `tillr-trace judge-ledger` read face

Add a read-only `judge-ledger` subcommand to [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go) (implemented in `tools/tillr-trace/judge_ledger.go`, proposed) using `openStore` (`PRAGMA query_only = ON`) in [`tools/tillr-trace/store.go`](../../tools/tillr-trace/store.go):

- **Flags:** `--store <path>` (defaults to `.tillr/state.db`), `--since <duration|RFC3339>`, `--judge <backend-or-model>`, `--json`.
- **Missing-table handling:** When `judge_panel_runs` or `judge_panel_judge_outcomes` is absent in `sqlite_master` (an older store that has never run a judge panel), return an empty report with exit status `0` (valid empty JSON object when `--json` is passed).
- **Aggregated per-judge metrics** (grouped by `(judge_backend, judge_model)`):
  - `panels`: total settled panels the judge participated in.
  - `fast_path_passes`: panels with `fast_path = 1` where all judges unanimously passed.
  - `confirmed_hits`: sum of `confirmed_hits`.
  - `confirmed_misses`: sum of `confirmed_misses`.
  - `factually_wrong`: sum of `factually_wrong` false alarms.
  - `nit_or_process`: sum of `nit_or_process` findings.
  - `precision`: `*float64` = `confirmed_hits / (confirmed_hits + factually_wrong)` (`nil` / `n/a` when denominator is `0`).
  - `strict_precision`: `*float64` = `confirmed_hits / (confirmed_hits + factually_wrong + nit_or_process)` (`nil` / `n/a` when denominator is `0`).
  - `recall`: `*float64` = `confirmed_hits / (confirmed_hits + confirmed_misses)` (`nil` / `n/a` when denominator is `0`).
  - `total_cost_usd`: sum of non-null `cost_usd` (with `cost_reported_panels` count so unreported cost stays distinguishable from zero).

---

## 7. Failure modes, invariants, architecture guardrails, and verification

### 7.1 Invariants and failure handling

| Failure or edge case | Required behavior |
| :--- | :--- |
| `judge_panel` absent in policy | Exact existing single-model `work-then-judge@v1` behavior; zero extra runs, zero ledger rows. |
| `judge_panel` invalid (`< 2` judges, duplicate judge, unknown backend, missing adjudicator, unknown JSON key) | Refused deterministically by `Policy.UnmarshalJSON` or `Policy.Check()` at startup/load. |
| One Stage 1 judge hits infra error or quota window | Raise `backend-closed` / `backend-window` alarm (`D-JL24`/`D-JL25`), retain completed sibling verdicts in `panel/receipt.json` for the same candidate tree, never drop the judge or declare unanimous PASS. |
| Stage 1 judge or Stage 2 adjudicator emits malformed JSON or wrong finding IDs | Resume that single session once with the validator error; on second refusal hold as `ReasonJudgeUnreadable`. |
| Candidate rebased or worktree head changes before panel finishes | Receipt keyed by `(base_sha, head_sha, tree)` invalidates stale partial Stage 1 outputs so Stage 2 never adjudicates findings from an older tree. |
| Unanimous Stage 1 PASS | Skip Stage 2 completely, record `fast_path = 1`, proceed directly into `tillr-gate` → `tillr-land`. |
| Stage 1 raises findings; Stage 2 classifies all as `factually_wrong` or `nit_or_process` | Zero `confirmed_defect` → candidate passes into `tillr-gate` → `tillr-land`, and originating judges record `factually_wrong` / `nit_or_process` in `.tillr/state.db`. |
| Stage 1 raises findings; Stage 2 confirms subset as `confirmed_defect` | Only `confirmed_defect` findings appear in `RefusalVerifyNotDone` `RefusalDetail` returned to `work`; contributing judges get `confirmed_hits`, non-contributing judges get `confirmed_misses`. |
| Settlement replayed after crash | `ON CONFLICT DO NOTHING` on `panel_id` keeps ledger counts exact. |

### 7.2 Repository guardrails for implementation

- **`TestArchitecture` ([`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** `checkDrainFiles` enforces the monotonic filename allowlist and bridge/alias rules on `tools/tillr-drain/drain/` (so new domain `.go` files belong in `tools/tillr-drain/internal/judgepanel/` with a `// tillr-arch` declaration in `doc.go`, connected via thin bridge wrappers in existing `drain/` files). `checkLoopCeiling` enforces fixed field and `sync.Mutex`/`sync.RWMutex` ceilings (`maxLoopFields`, `maxLoopMutexes`) on `drain.Loop` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go); as a designer constraint to preserve ceiling headroom, keep panel orchestration, receipt persistence, and SQLite ledger writes in `tools/tillr-drain/internal/judgepanel/` without adding new fields or mutexes to `drain.Loop`.
- **Pack mirror parity:** Because the implementation touches `tools/tillr/`, `tools/tillr-drain/`, and `tools/tillr-trace/`, run `just pack-sync` in the implementation commit so `yolo-packs/tillr/` stays synchronized.

### 7.3 Unit-test verification bar (build commit)

1. **`tools/tillr/adjudicate` unit tests:**
   - Strict Stage 1 and Stage 2 decoding (unknown keys, duplicate keys, PASS-with-findings, FAIL-without-findings, fabricated path rejected by `DecodeOptions.AllowedPath`, missing/extra finding IDs, `confirmed_defect` missing `actionable_fix`, and `duplicate_of` validation rejecting cycles, forward references, non-`confirmed_defect` links, and transitive chains while accepting index-ordered links across digit widths such as `F-1000` → `F-999` and rejecting `F-999` → `F-1000`).
   - Blind-pool label stripping and unconditional fixed-point scrubbing (verifying zero attribution metadata, vote counts, backend/model/provider/adapter tokens, Stage 1 `run_id`s, or `session_id`s survive in any of the five judge-derived rendered fields — `RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, `Evidence` — and that `RenderAdjudicatorPrompt` fails closed if a mutated/unpooled finding leaks any term; verifying synthetic paths such as `pi-judge-fast/file.go`, real tree paths such as `tools/tillr-run/backends/pi/obstacle.ts`, numeric backend keys such as `42` with `line: 42`, edge-case models such as `vendor/bug` with `category: "bug"` and `vendor/F-001`, boundary-exposure fixed-point cases such as backend `x` + model `vendor/bug` on `'bugx fails validation.'` → `'<***> fails validation.'` and adjacent `'bug bug'` → `'<***> <***>'`, and fallback character-disjoint sentinel selection when a direct caller supplies `ScrubTerms: []string{"<***>"}` all scrub cleanly and proceed to Stage 2 while `PooledFinding.Path`, `PooledFinding.Line`, and `PooledFinding.Category` preserve exact verified values for ledger and `work` refusal records), exact byte-for-byte pre-scrub deduplication (exact duplicates across judges or within the same judge merge with deduplicated `Contributors`; any finding pair differing in `summary` or `evidence` — including case-sensitive differences such as `'The lookup reads PATH.'` vs `'The lookup reads path.'`, distinct tokens `'route-a fails validation.'` vs `'route-b fails validation.'`, and identical summary `'Route validation fails.'` with evidence `'The handler rejects valid input.'` vs `'The handler accepts invalid input.'` — stays separate with independent finding IDs), and order-independence across permuted judge inputs.
   - `Settle` scoring (`confirmed_hits`, `confirmed_misses`, `factually_wrong`, `nit_or_process`, canonical `confirmed_defect` grouping via `duplicate_of` so two judges catching the same defect in different words both get `confirmed_hits = 1` with `confirmed_misses = 0` and one verbose judge emitting exact or semantic duplicates gets at most one hit per canonical defect) and `ReduceToBacktestClass` precedence (empty → `clean`, `nit_or_process` only → `process_objection`, `factually_wrong` + `nit_or_process` → `false_alarm`, `confirmed_defect` + any other class → `real_defect`).
2. **`tools/tillr-drain/internal/policy` unit tests:**
   - `judge_panel` strict decoding, `< 2` judges refusal, duplicate backend key refusal, duplicate `Backend.Model` across distinct backend keys refusal, empty `Model` or `Models` rotation list refusal, invalid characters outside `[a-zA-Z0-9._:/-]+` in judge backend keys or `Backend.Model` refusal, unknown backend refusal, missing adjudicator refusal, and absent `judge_panel` backwards compatibility.
3. **`tools/tillr-drain/drain` & `internal/judgepanel` unit tests (with fake in-process `Steps`):**
   - Parallel Stage 1 fan-out verifying all `N` diverse judge models execute concurrently on `work-then-judge@v1`.
   - Unanimous PASS fast path verifying Stage 2 is never called, `tillr-gate` and `tillr-land` still execute, and `fast_path = 1` is written to `.tillr/state.db`.
   - Contested findings path verifying all five judge-derived rendered Stage 2 fields (`RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, `Evidence`) contain zero attribution metadata, vote counts, backend/model/provider/adapter labels, or Stage 1 run/session IDs, only `confirmed_defect` findings return to `work` via `RefusalVerifyNotDone` (carrying exact verified `PooledFinding.Path` and `PooledFinding.Line` values), all-`factually_wrong` / `nit_or_process` findings pass to gate-and-land, and `.tillr/state.db` records exact per-judge hits/misses/false-alarms.
   - Fail-closed blinding error path verifying a `RenderAdjudicatorPrompt` error skips Stage 2 dispatch and holds the item as `judge-unreadable` (`ReasonJudgeUnreadable`) while retaining Stage 1 receipts.
   - Infra/quota failure on one Stage 1 judge holds under `backend-closed`/`backend-window` (`D-JL24`/`D-JL25`) without dropping that judge, and resumes without re-running completed siblings.
   - Idempotent ledger write on replayed settlement.
4. **`tools/tillr-trace` unit tests:**
   - `backtest_adjudicate_test.go` and `backtest_test.go` verifying `parseBacktestCandidate` rejects labels or models outside `[a-zA-Z0-9._:/-]+` (such as `'<***>=vendor/model'`), verifying `capTrimUTF8` trims after valid-UTF-8 byte capping (including 2047 `'x'` bytes + `' '` + `'y'` and multi-byte UTF-8 runes crossing byte 2048 so `BuildBlindPool` always accepts the synthesized finding), and verifying `backtestSubmissions` / `adjudicateBacktestCohort` emits Section 4.1-conformant `Stage1Finding` values (including `Category: "regression"` and synthesized non-empty `Evidence` when `BacktestCheckOutput.Output` is empty), passes them through `tools/tillr/adjudicate.BuildBlindPool` with candidate and baseline labels stripped, represents recorded baseline `FAIL` when all replay candidates return `PASS` as an adjudicable pooled finding (never silently forcing `clean`), invokes `adjudicate.PoolAdjudicator` (`PiAdjudicator` / updated `fakeAdjudicator` returning per-finding `Stage2Output`), and reduces multi-finding cases to scalar `GroundTruthCase.Class` via `ReduceToBacktestClass` while preserving existing `BacktestGroundTruth` (`ground-truth.json`) schema and human `override` behavior.
   - `tillr-trace judge-ledger` (human table and `--json`) reading populated `.tillr/state.db` fixtures, filtering by `--since` and `--judge`, computing `precision`, `strict_precision`, `recall`, and nullable cost totals accurately, and exiting 0 with an empty report on a store predating `judge_panel_*` tables.

---

## 8. Decision Ledger

Every `D-PMJ*` row below is a designer's decision (synthesized from the operator's filed request and verified repository contracts) that the owner may overturn; none is an owner ruling.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PMJ1"></a>`D-PMJ1` | Establish one shared blind-pooling and adjudication package at `tools/tillr/adjudicate` (`github.com/mschulkind-oss/tillr/adjudicate`) in Milestone 3 Stage 3 order: reuse an already-landed `TILLR-237` shared package if present on trunk, otherwise migrate `tools/tillr-trace/backtest_adjudicate.go` (`backtestSubmissions`, `PiAdjudicator`, `adjudicateBacktestCohort`) and its callers (`backtest_cli.go`, `backtest_adjudicate_test.go`) onto `tools/tillr/adjudicate` first (switching to `adjudicate.PoolAdjudicator` returning per-finding `Stage2Output`, pooling recorded baseline `FAIL` verdicts alongside candidate findings so every contested case has `>= 1` pooled finding, and reducing multi-finding cases to scalar `GroundTruthCase.Class` via `ReduceToBacktestClass`: `confirmed_defect` > `factually_wrong` > `nit_or_process` > `clean`) and reuse that exact same engine in `tillr-drain`. | Leaving `tools/tillr-trace/backtest_adjudicate.go` unblinded on its 4-class text footer with a second live-only engine in `tillr-drain`, importing `tools/tillr-trace` (`package main`, impossible in Go), or shelling out directly to `pi --print` from `tillr-drain`. | Designer's decision (owner may overturn) | Both the saved request and [`docs/tillr/roadmap.md`](../tillr/roadmap.md#milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops) (Milestone 3, Stage 3) require one shared blind-pooling and adjudication engine across `tillr-trace backtest` and `tillr-drain`; both modules already require `github.com/mschulkind-oss/tillr`. |
| <a id="D-PMJ2"></a>`D-PMJ2` | Configure opt-in parallel judging via an optional `judge_panel` (`judges` >= 2 distinct backends with pairwise distinct non-empty `Backend.Model` values, no `Models` rotation list, `[a-zA-Z0-9._:/-]+` key/model character set, plus explicit `adjudicator`) block on `policy.Policy` in the external `--policy` / `--profile` JSON file, leaving `seats.review` unchanged. | Putting model names in tracked `.tillr.toml`, accepting two backend keys pointing to the same `Backend.Model`, adding a `preference` list to `seats.review`, or falling back silently when `adjudicator` is omitted. | Designer's decision (owner may overturn) | External policy owns models (`AGENTS.md`); saved request and `c5` require diverse judge models; `D-JL24` forbids multi-backend seat fallback lists; no silent fallbacks. |
| <a id="D-PMJ3"></a>`D-PMJ3` | Execute Stage 1 fan-out and Stage 2 adjudication inside `work-then-judge@v1`'s `judge` node via `tools/tillr-drain/internal/judgepanel/` (keeping `drain.Loop` unchanged to preserve `checkLoopCeiling` headroom); unanimous Stage 1 PASS skips Stage 2 and lets `finishWorkflow` return `(false, nil)` to `(*Loop).settle` for normal `(*Loop).verify` (`tillr-gate` → `tillr-land`) continuation; any backend infra/quota error raises `backend-closed`/`backend-window` and retains completed sibling verdicts. | Bypassing `tillr-gate` on unanimous PASS, silently dropping a failed judge to run with `N - 1` judges, or adding domain files to `drain/` or extra fields/mutexes to `drain.Loop`. | Designer's decision (owner may overturn) | `D-JL1` and [`landing-principles.md`](./landing-principles.md) (Sections 3, 8, 18) require `gate.verdict` before landing; `D-JL24`/`D-JL25` forbid silent backend fallback; `TestArchitecture` (`checkDrainFiles`, `checkLoopCeiling`) enforces the `drain/` file allowlist and `drain.Loop` field/mutex ceilings. |
| <a id="D-PMJ4"></a>`D-PMJ4` | Require strict `stage1-verdict.json` (`PASS`/`FAIL` + structured findings with tree-bound `path`, `line`, `category`, `summary`, `evidence`), deduplicate exact byte-for-byte pre-scrub matches `(cleanPath, category, line, summary, evidence)` across and within judges (preserving case, internal whitespace, and punctuation so any pair differing in summary or evidence keeps independent `fmt.Sprintf("F-%03d", i+1)` IDs for Stage 2), omit all attribution metadata and vote counts structurally, unconditionally scrub `ScrubTerms` and `ScrubWordTerms` (backend, model, provider, adapter, Stage 1 `run_id`, `session_id`) to a fixed point using a character-disjoint sentinel (default `<***>`, falling back to a disjoint non-alphanumeric Unicode symbol triple if any caller supplies a term containing `<`, `*`, or `>`) across all five judge-derived rendered fields (`RenderedPath`, `RenderedLine`, `RenderedCategory`, `Summary`, `Evidence`) while keeping exact verified `PooledFinding.Path`, `PooledFinding.Line`, and `PooledFinding.Category` internally, and enforce a matching post-scrub check over `(RenderedPath, RenderedLine, RenderedCategory, Summary, Evidence)` in `RenderAdjudicatorPrompt` (failing closed to `ReasonJudgeUnreadable` without dispatching Stage 2). | Parsing free-form Markdown `Verdict: CHANGES REQUESTED` prose, heuristically or case-insensitively merging findings with differing evidence or summaries before Stage 2 (which can conflate distinct or case-sensitive observations into one ID), single-pass scrubbing that can expose a new identifier-boundary match (e.g. `bugx` → `bug<***>`), leaving model/provider tokens unredacted in any rendered finding field (including `RenderedLine`), or scanning engine-generated finding IDs as judge text. | Designer's decision (owner may overturn) | Saved request requires unqualified stripping of all model/provider labels and accurate deduplication; exact byte-for-byte pre-scrub deduplication eliminates duplicate repeats without ever conflating distinct observations, and fixed-point scrubbing over all five judge-derived rendered fields with a character-disjoint sentinel provably terminates with zero remaining matches for both live and backtest callers. |
| <a id="D-PMJ5"></a>`D-PMJ5` | Enforce the three-class rubric (`confirmed_defect`, `factually_wrong`, `nit_or_process`) in strict `stage2-adjudication.json` covering every pooled finding ID in `expectedIDs` exactly once (with optional depth-1 acyclic `duplicate_of` linking semantically equivalent `confirmed_defect` findings to a strictly earlier canonical ID by `expectedIDs` slice position), deriving pass/fail and per-judge scores mechanically in `adjudicate.Settle` (crediting each judge at most once per canonical confirmed defect group) and returning only canonical `confirmed_defect` findings to `work`. | Reusing `TILLR-226`'s four-class backtest footer (`real_defect`/`process_objection`/`false_alarm`/`clean`), letting the adjudicator emit a separate top-level `PASS`/`FAIL` string, using lexical string order for `duplicate_of` (which breaks at `F-1000` → `F-999`), or charging false misses when two judges describe the same defect differently. | Operator request + designer's decision (owner may overturn) | Saved request names `(confirmed_defect vs factually_wrong / nit_or_process)` and requires only `confirmed_defect` findings to reject; index-ordered canonical `duplicate_of` grouping scales to any pool size while eliminating both false mechanical merges and false recall misses. |
| <a id="D-PMJ6"></a>`D-PMJ6` | Register additive `.tillr/state.db` tables `judge_panel_runs`, `judge_panel_judge_outcomes`, and `judge_panel_findings` in `tools/tillr-drain/schema/ddl/judge_panel.go`, written idempotently in one `WriteTx` by `tillr-drain`, and expose read-only `tillr-trace judge-ledger` with `--since`, `--judge`, and `--json`. | Storing precision/recall only in scratch JSON files or requiring `tillr-trace` to migrate `.tillr/state.db`. | Operator request + designer's decision (owner may overturn) | Saved request and `c7` require `.tillr/state.db` storage readable by `tillr-trace`; `tools/tillr-trace/store.go` is strictly read-only (`PRAGMA query_only = ON`). |
