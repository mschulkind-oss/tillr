---
title: "Deterministic path and symbol pre-check before conflict-answer@v1 check"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-25
tags:
  - tillr
  - drain
  - conflict-answer
  - review
  - design
summary: "Adds a high-precision, language-agnostic deterministic path and symbol pre-check inside settleConflictAnswerMechanical before conflict-answer@v1 advances to the LLM check stage, honoring plain-prose new-file/new-symbol carve-outs and settling detected contradictions through the existing warm-session return and repeat-escalation path."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/operating-rulings.md
  - ../reference/conflict-answer-write-scope-base.md
vantage:
  status-chip: true
---

# Deterministic path and symbol pre-check before `conflict-answer@v1` `check`

**Status:** 2026-12-25. Decided and built in `tools/tillr-drain/internal/conflictcheck/lint.go`. Sections 2.2 to 2.4 and 3 were tightened on that date, after a run over the pages in `docs/reference/` showed citation forms that the first rules wrongly reported. [Section 4.1 of the check reference](../reference/tillr-conflict-answer-check.md#41-answer-stage-gates-and-non-committing-bypass) does not list the pre-check yet. The design was first verified against `9e7632d06231`. [`D-CAPSL1`](#D-CAPSL1) through [`D-CAPSL5`](#D-CAPSL5) in the [Decision Ledger](#6-decision-ledger) are designer's decisions (synthesized from the filed operator request, standing owner rulings in [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md), and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract), not owner rulings; the owner may overturn any of them.

> **In short.** Before `conflict-answer@v1` spends a `review`-seat LLM run on `check`, `(*Loop).settleConflictAnswerMechanical` runs a fourth free mechanical stage: a pure, language-agnostic diff linter in `tools/tillr-drain/internal/conflictcheck/` that checks non-carved-out backticked repository file paths and file-anchored or repo-package-qualified symbol references against the candidate worktree at `head_sha`. Any contradiction fails fast through the existing `answer-contradiction` settlement path (resuming `answer`'s warm session and escalating identical repeats); zero findings pass through unchanged to the full LLM `check` stage.

**Why it matters.** Factual errors in committed `docs/` conflict answers - citing nonexistent repository paths or wrong symbol/type names - can be caught deterministically in milliseconds before invoking an LLM `review` session, while keeping the LLM `check` node as the complete semantic safety net for all five closed categories.

**The shape.** Add new pure linting types and functions (`LintInputs`, `RootLintInputs`, `LintAnswerDiff`) in [`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/) reusing `NormalizePath`, `RootExists`, `RootReadFile`, `RootSymbolExists`, `containsSymbol`, `Contradiction`, `ContradictionKey`, and `FormatContradictions`, and invoke `LintAnswerDiff` from `(*Loop).settleConflictAnswerMechanical` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go).

**Cost.** Zero new binaries, zero store schema changes, zero workflow JSON schema changes in [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), zero new domain `.go` files in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (preserving `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)), and zero Go-only AST dependencies in `tillr-drain` core.

**Start at [Section 1](#1-placement-in-conflict-answerv1-d-capsl1)** - where the pre-check sits in the `answer`-stage settlement sequence and why it fails open to the LLM `check` node on pass.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings ([language-agnostic core and markup-light design docs](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [no tillr leakage into tracked documents](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents)) and the settled [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract prune every incompatible option and settle all design boundaries; designer's decisions [`D-CAPSL1`](#D-CAPSL1)–[`D-CAPSL5`](#D-CAPSL5) remain open to owner review and overturn.

**Reads with:** [Conflict-answer check (`conflict-answer@v1`)](../reference/tillr-conflict-answer-check.md), [Operating rulings](../reference/operating-rulings.md), and [Conflict-answer `write_scope` base](../reference/conflict-answer-write-scope-base.md).

---

## 1. Placement in `conflict-answer@v1` (`D-CAPSL1`)

Verified against [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`(*Loop).settleNodeFormat` and `(*Loop).settleConflictAnswerMechanical`):

1. When `answer` (`isConflictAnswerNode(d, "answer")`) commits `head`, `(*Loop).settleNodeFormat` pins `refs/tillr/runs/<rec.RunID>` at `head` via `(*Loop).pinLane` and then calls `(*Loop).settleConflictAnswerMechanical`.
2. Today, `(*Loop).settleConflictAnswerMechanical` runs three mechanical checks before returning `(false, nil)` to advance to `check`:
   - amendment-statement validation (`validateObstacleAmendment`, aliased in [`tools/tillr-drain/drain/amendment_bridge.go`](../../tools/tillr-drain/drain/amendment_bridge.go)) for filed-request conflicts;
   - item-block preservation (`designBlockRemoved`); and
   - fast document checks (`(*Loop).runStepsGate`).
3. **Fourth mechanical stage (new):** Directly after `(*Loop).runStepsGate` passes inside `(*Loop).settleConflictAnswerMechanical`, run the deterministic path and symbol pre-check over `candBase..head` against `target`:
   - Reuse the ancestor-safe `candBase := l.conflictAnswerSettlementBase(ctx, d, target, base, head)` already computed in `settleConflictAnswerMechanical` ([`D-CAW3`](../reference/conflict-answer-write-scope-base.md#D-CAW3)), so a stale sibling `objector_head_sha` never leaks unrelated commits into the linted diff.
   - Skip linting when `candBase == "" || head == "" || candBase == head` (empty diff).
   - Run `git diff <candBase>..<head>` on `target` and pass the diff text into the new `conflictcheck.LintAnswerDiff` function.
4. **Fail-open to `check` on pass:** When `LintAnswerDiff` returns zero contradictions, `settleConflictAnswerMechanical` returns `(false, nil)` and `settleNodeFormat` advances to the LLM `check` stage unchanged. The deterministic pre-check never bypasses `check` on pass, preserving full five-category semantic auditing ([`D-CA1`](../reference/tillr-conflict-answer-check.md#D-CA1), [`D-CA3`](../reference/tillr-conflict-answer-check.md#D-CA3)) and post-gate review deduplication via `conflictAnswerArtifacts` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go).
5. **No workflow JSON change:** [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) keeps its two stages (`answer -> check`) with no new stage `kind` or `workflowFields` change. This extends the free-mechanical-checks stage in [`D-CA5`](../reference/tillr-conflict-answer-check.md#D-CA5) without altering any owner ruling.

---

## 2. Language-agnostic, high-precision extraction and lookup (`D-CAPSL2`)

Under [Section 2.2 of Operating rulings](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), `tillr` core programs must stay language-agnostic: [`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/) must **not** import `go/ast`, `go/parser`, or other Go-only parsers. Whole-identifier matching (reusing `containsSymbol` and `RootSymbolExists` in [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go)) verifies Go symbols and types (such as `pkg.Symbol`, `Type.Method`, and `file.go#Symbol`) as well as symbols in any other repository language.

### 2.1 New pure API in `tools/tillr-drain/internal/conflictcheck/`

Add the following new types and functions for the builder to implement in `tools/tillr-drain/internal/conflictcheck/` (in `conflictcheck.go` or a new `lint.go` file in the same package):

- **`LintInputs` (new struct):**
  - `Exists func(string) bool` - reports whether a normalized repo-relative path exists at `head_sha` (defaults to `RootExists(root)`).
  - `ReadFile func(string) ([]byte, error)` - reads a normalized repo-relative file at `head_sha` (defaults to `RootReadFile(root)`).
  - `SymbolExists func(string) bool` - reports whether a qualified symbol exists in non-`docs/` repository files at `head_sha` (defaults to a single-pass cached lookup with `RootSymbolExists` semantics).
  - `RootDirs map[string]bool` - existing top-level directory names at `head_sha` (excluding `.git`, `.tillr`, `.forks`, `node_modules`, `vendor`).
  - `PackageDirs map[string][]string` - maps each non-`docs/` directory basename (such as `conflictcheck`, `drain`, `item`, `store`, `run`, `workflow`) to its repo-relative directory path(s) at `head_sha`.
- **`RootLintInputs(root string) LintInputs` (new function):** Walks `root` once (skipping `.git`, `.tillr`, `.forks`, `node_modules`, `vendor`) to populate `RootDirs`, `PackageDirs`, `Exists`, `ReadFile`, and a cached `SymbolExists` closure so linting a diff with many cited symbols performs one filesystem pass rather than re-walking the tree per symbol.
- **`LintAnswerDiff(diff string, in LintInputs) []Contradiction` (new function):** Parses the unified diff `candBase..head` file by file (`+++ b/<docPath>`) and inspects only **added lines** (`+` prefix, excluding `+++` headers) in changed `docs/` files.

### 2.2 Fenced code blocks and inline backtick tokenization

- **Fenced code block exclusion:** For each changed `docs/` file in the diff, resolve each added line's 1-based target line number from its `@@ -oldStart,oldCount +newStart,newCount @@` hunk header. When `in.ReadFile(docPath)` succeeds, scan the file once for triple-backtick (```` ``` ````) and triple-tilde (`~~~`) fence toggles so added lines inside fenced code blocks (example payloads, proposed code snippets, shell commands) are skipped even when a diff hunk begins mid-fence. If `in.ReadFile` is nil or returns an error (such as in a pure diff-only unit test), fall back to tracking fence toggles across the hunk's context and added lines.
- **Inline code extraction:** On each non-fenced added line, extract inline single-backtick spans (`` `...` ``). Ignore empty spans, spans containing whitespace (multi-word commands or prose), URLs (`http://`, `https://`, `mailto:`), CLI flags starting with `-`, environment variables starting with `$`, and spans containing placeholder or glob characters (`<`, `>`, `*`, `?`, `{`, `}`, `...`, `[`, `]`, `~`). Drop multi-backtick spans first: backticks inside them are literal text, not citations.

### 2.3 Rule A - Backticked repository file paths (`missing-path`)

A backticked token is checked as a repository file path candidate when, after splitting off any trailing `#fragment` or line suffix such as `:3` or `:3-5` (preserving `#fragment` for Rule B):

1. It contains at least one `/`, has no remaining `:` (as in `origin/main:docs/roadmap.md`), and does not start with `/`, `./`, `../`, or `~`.
2. It passes `NormalizePath` and contains no obvious illustrative placeholder path segment (`example`, `foo`, `bar`, `baz`, `path/to`, `your-`).
3. Its first path segment is present in `in.RootDirs`. Any other path may be shortened to its package, local to one machine, or from another repository, so its absence from the worktree proves nothing. The LLM `check` stage still reads it.
4. The citing line is not carved out by [Section 3](#3-plain-prose-carve-out-policy-d-capsl3).
5. `in.Exists(cleanPath)` returns `false`. (Any new `docs/` file committed by `answer` itself exists at `head_sha` and passes automatically.)

Each failing candidate emits a `Contradiction` with:
- `Category`: `CategoryMissingPath` (`"missing-path"`)
- `Path`: the changed `docs/` file path
- `Claim`: trimmed added line text
- `Checked`: `cleanPath`
- `SymbolOrKey`: `cleanPath`
- `Actual`: `"path <cleanPath> does not exist at head_sha (if this is a new file to create, state explicitly on the line that it is new or to be created)"`

### 2.4 Rule B - Referenced symbols and types (`wrong-symbol-or-type`)

Because the pre-check fails fast before the LLM `check` stage, symbol linting must have near-zero false positives. It therefore checks **two high-precision citation forms** on non-fenced, non-carved-out added lines:

1. **File-anchored symbol citations:**
   - **Direct anchor token:** A backticked `cleanPath#Symbol` where `cleanPath` is an existing non-`docs/` file (`in.Exists(cleanPath)` is true and `cleanPath` is not under `docs/` and not `.md`) and `Symbol` matches an identifier or dotted receiver/member identifier (`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`, normalizing pointer-receiver prose like `(*Loop).settleNode` to `Loop.settleNode`).
   - **Same-line file co-citation:** A line that cites an existing non-`docs/` file `cleanPath` (in backticks or as a Markdown link target resolving to an existing non-`docs/` file) and binds one or more backticked symbol tokens to it in an explicit local pattern: `` `Sym` in `cleanPath` ``, `` `Sym` (`cleanPath`) ``, `` `Sym` (in `cleanPath`) ``, or `` `cleanPath` (`Sym`, ...) ``. To avoid flagging prose words, JSON keys, or CLI tokens, `Sym` must match the identifier pattern above, have length at least 3, and either contain an uppercase letter, an underscore, or a dot (or be immediately preceded by a declaration noun such as `func`, `type`, `struct`, `interface`, `const`, `var`, `method`, `function`, or `class`).
   - **Exclusions:** Rule B.1 emits nothing for a directory or a file it cannot read, because neither shows that a symbol is absent. It also skips prose and data files (`.md`, `.json`, `.toml`, `.yaml`, `.yml`, `.txt`, `.cfg`, `.ini`), which hold keys rather than declarations; tokens that are file names, such as `store_test.go`; and line anchors, such as `#L12`.
   - **Binding limits:** The declaration noun counts only when it is the word directly before the symbol. In the `` `cleanPath` (`Sym`, ...) `` form, the list ends at the first prose word, and a parenthetical that names another file binds nothing. A link whose label is a different path from its target binds nothing. When the cited file is followed directly by another code file, as in `` `Sym` in `a.go`, `b.go` ``, the symbol binds to neither, because either file may hold it. A call such as `` `Sym(ctx)` `` is checked as `Sym`.
   - **Lookup:** Read `cleanPath` via `in.ReadFile(cleanPath)`. For a plain identifier `Sym`, pass when `containsSymbol(text, Sym)` is true. For dotted `Prefix.Member`, pass when `containsSymbol(text, Sym)` or (`containsSymbol(text, Prefix) && containsSymbol(text, Member)`) is true.
   - **Contradiction shape:** `Category: CategoryWrongSymbolOrType`, `Path: docPath`, `Claim: trimmedLine`, `Checked: cleanPath`, `SymbolOrKey: Sym`, `Actual: "symbol <Sym> was not found in <cleanPath> at head_sha (if this is a new symbol to add, state explicitly on the line that it is new or to be added)"`.

2. **Repo-package-qualified symbol citations (`pkg.Symbol`):**
   - A backticked token `pkg.Symbol` (not already checked via Rule B.1 on that line) where:
     - `pkg` matches `^[a-z][a-z0-9_]*$`, exists in `in.PackageDirs` (an actual non-`docs/` directory basename in the worktree), and is **not** in a built-in exclusion list of common Go stdlib / generic package names that collide with short words (`os`, `io`, `fmt`, `fs`, `sql`, `http`, `json`, `path`, `filepath`, `strings`, `bytes`, `errors`, `context`, `time`, `sort`, `slices`, `regexp`, `testing`, `sync`, `exec`, `syscall`, `unix`, `net`, `url`, `bufio`, `crypto`, `math`, `reflect`, `runtime`, `strconv`, `flag`, `log`, `ast`, `parser`, `token`, `types`, `html`, `text`, `image`, `archive`, `compress`, `debug`, `encoding`, `hash`, `index`, `mime`, `plugin`, `unicode`, `unsafe`); and
     - `Symbol` starts with an uppercase ASCII letter (`^[A-Z][A-Za-z0-9_]*$`).
   - **Lookup:** Pass when `in.SymbolExists(pkg + "." + Symbol)` is true.
   - **Contradiction shape:** `Category: CategoryWrongSymbolOrType`, `Path: docPath`, `Claim: trimmedLine`, `Checked:` the unique repo-relative directory from `in.PackageDirs[pkg]` when `len == 1` (otherwise `pkg`), `SymbolOrKey: pkg + "." + Symbol`, `Actual: "symbol <pkg>.<Symbol> was not found in repository code at head_sha (if this is a new symbol to add, state explicitly on the line that it is new or to be added)"`.

3. **Deduplication and deterministic order:** Deduplicate findings by `(Category, Checked, SymbolOrKey)` keeping the first occurrence, and sort deterministically by `(Category, Checked, SymbolOrKey, Path, Claim)` so output is stable and compatible with `ContradictionKey` and `FormatContradictions`.

---

## 3. Plain-prose carve-out policy (`D-CAPSL3`)

[Section 3.2 of `tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md#32-the-five-closed-check-categories) (`D-CA3`) carves out paths the answer explicitly marks as new files or subcommands to create and new types, functions, or flags the answer explicitly specifies for the builder to add.

- **No custom marker syntax:** Standing owner rulings forbid requiring special doc tags or `tillr` markup in repository Markdown ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) and [Section 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents) of `operating-rulings.md`).
- **Plain-English line-level carve-out:** Strip inline backtick spans from the added line before matching (so identifier substrings like `NewClient` or `AddHook` inside backticks do not exempt unrelated tokens unless the surrounding prose marks creation), lowercase the remaining prose, and skip Rule A / Rule B flagging on that line when whole-word / phrase matching finds either:
  - **Creation / future-addition prose:** `new`, `create`, `creates`, `creating`, `created`, `add`, `adds`, `adding`, `added`, `introduce`, `introduces`, `introducing`, `introduced`, `propose`, `proposed`, `proposing`, `author`, `authoring`, `define`, `defines`, `defining`, `implement`, `implements`, `implementing`, `to be created`, `to be added`, `will live`, `not yet`, `planned`; or
  - **Absence / negative / contrastive / illustrative prose:** `does not exist`, `do not exist`, `doesn't exist`, `missing`, `absent`, `no such`, `not found`, `removed`, `deleted`, `renamed`, `replaced`, `replaces`, `instead of`, `rather than`, `no longer`, `formerly`, `retired`, `graduated`, `never`, `forbid`, `forbids`, `forbidden`, `e.g.`, `example`, `for example`, `hypothetical`, `illustrative`.
- **Name-level carve-out:** Skip a single cited name, not the whole line, when `no`, `not`, `without` or `lacks` comes before it with at most one word between, as in "no default `max_wait`".
- **Self-correcting behavior on omission:** If a conflict answer cites a genuinely new file or symbol without stating in plain English on that line that it is new/to be added, the pre-check's `Actual` message explicitly instructs `answer` in its warm session to mark it as new in plain prose. That clarifies the spec for the builder and passes the pre-check on the next turn without custom markup.
- **Rejected alternatives (from the conflict brief):**
  1. *Exempt paths/symbols added in the answer's own diff:* rejected because `answer` is write-fenced to `docs/` and does not commit Go/source files (while newly added `docs/` files already exist at `head_sha` and pass `Exists`).
  2. *Require an explicit fixed marker syntax for new files/symbols:* rejected as forbidden by standing rulings [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) and [Section 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents).
  3. *Flag every absent path/symbol unconditionally and leave false positives to the LLM `check` stage:* rejected as self-contradictory - failing fast prevents `check` from running, and [`D-CA6`](../reference/tillr-conflict-answer-check.md#D-CA6) escalates an identical repeat to `owner`.

---

## 4. Settlement, warm-session return, and repeat-key parity (`D-CAPSL4`)

When `conflictcheck.LintAnswerDiff` returns one or more contradictions inside `(*Loop).settleConflictAnswerMechanical` (`tools/tillr-drain/drain/workflow.go`):

1. **Reuse `answer-contradiction` settlement with exact `answerRunID`:** Call `(*Loop).settleConflictAnswerContradiction` (refactored via a small internal parameter or helper so both the pre-check at `d.NodeIndex == 0` and the `check` node at `d.NodeIndex == 1` share one path):
   - When invoked from `answer` (`d.NodeIndex == 0`), use `answerRunID := rec.RunID` (not `workflowNodeRunID(d, 0)`), because `(*Loop).pinLane` pinned `refs/tillr/runs/<rec.RunID>` and `designContinuationWork` in [`tools/tillr-drain/drain/design_continuation.go`](../../tools/tillr-drain/drain/design_continuation.go) matches `work.Decision.RunRequest.RunID == c.DesignRunID` even if `answer` had a restart suffix.
   - Append accurate provenance to `c.Text`: `"Deterministic path/symbol pre-check found tree contradictions in " + answerRunID + ":\n\n" + conflictcheck.FormatContradictions(contradictions)` (instead of claiming a `check` run ran).
2. **Identical state transitions and repeat escalation:** Record `designUnanswered` with `designCauseAnswerContradiction` and `designEndingKey` (which delegates to `conflictcheck.ContradictionKey(contradictions)` over sorted, deduplicated `(category, checked, symbol_or_key)` tuples). On a first or changed contradiction set, set `c.Status = "raised"`, `c.WaitingOn = "design"`, `c.DesignRunID = answerRunID`, `c.Mover = ""` so `(*Loop).prepareDesignContinuation` resumes `answer`'s warm session at pinned `head` with zero LLM `check` tokens spent. On an identical repeat across turns, `designRepeatOf` triggers `(*Loop).routeDesignRepeat`, matching [`D-CA6`](../reference/tillr-conflict-answer-check.md#D-CA6).
3. **Node outcome and cleanup:** Mark the `answer` node outcome `"failed"` via `(*Loop).nodeOutcome`, call `(*Loop).abandonFromBase` and `(*Loop).markExamined`, and return `(true, nil)` from `settleConflictAnswerMechanical` so `advanceNode` is never called.

---

## 5. Scope, non-goals, pack sync, and verification (`D-CAPSL5`)

- **Out-of-tree audit motivation (non-binding):** The filed request mentions an empirical audit of 152 check runs (72%, 31/43). That figure is background motivation from outside the repository tree; the build must not require reproducing that audit or citing those unrecorded numbers in code, tests, or tracked documents.
- **No new domain `.go` file in `tools/tillr-drain/drain/`:** Implement the linter in [`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/) and wire it inside `(*Loop).settleConflictAnswerMechanical` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), keeping `TestArchitecture` green.
- **Reference doc and pack mirror sync:** When the build lands the code, update [Section 4.1 of `docs/reference/tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md#41-answer-stage-gates-and-non-committing-bypass) to list the fourth mechanical check, and run `just pack-sync` so the mirrors under [`yolo-packs/tillr/files/local/share/tillr/tillr-drain/`](../../yolo-packs/tillr/files/local/share/tillr/tillr-drain/) stay byte-identical.
- **Required verification tests:**
  1. **Unit tests in `tools/tillr-drain/internal/conflictcheck/`:**
     - *Pass cases:* existing backticked repository file paths; newly committed `docs/` files present at `head_sha`; valid `file#Symbol` and same-line `` `Sym` in `file` `` citations (including dotted `Type.Method` / `(*Type).Method`); valid repo-package-qualified `pkg.Symbol` citations; plain-prose new-file and new-symbol carve-outs; negative/contrastive prose (`removed`, `does not exist`, `instead of`); fenced code blocks (including hunks starting mid-fence); placeholders, globs, URLs, flags, and stdlib symbols (`os.Stat`, `context.Context`).
     - *Catch cases:* missing backticked repository file path (`CategoryMissingPath`); nonexistent file-anchored symbol (`file.go#NoSuchFunc` and `` `NoSuchFunc` in `file.go` `` -> `CategoryWrongSymbolOrType`); nonexistent repo-package-qualified symbol (`conflictcheck.NoSuchType` -> `CategoryWrongSymbolOrType`); deterministic deduplication and `ContradictionKey` / `FormatContradictions` stability.
  2. **Drain settlement tests in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go):**
     - `answer` committing a `docs/` diff with a missing path or wrong symbol fails fast in `settleConflictAnswerMechanical` with structured `answer-contradiction`, keeps `waiting_on: "design"` with `DesignRunID == rec.RunID`, and does **not** advance to or dispatch the `check` node.
     - `answer` committing a valid `docs/` diff (or a carved-out new path/symbol) passes `settleConflictAnswerMechanical` and advances to `check`.
     - Repeating the identical pre-check contradiction tuple set escalates through `routeDesignRepeat`.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request, standing owner rulings in [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md), and the existing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) contract on 2026-12-17), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CAPSL1"></a>`D-CAPSL1` | **Run the deterministic path/symbol pre-check as a fourth free mechanical stage inside `(*Loop).settleConflictAnswerMechanical` over `candBase..head`, failing fast on contradictions and passing through unchanged to the LLM `check` stage when clean.** | Adding a new workflow stage kind in `conflict-answer@v1.json`, or letting a clean pre-check skip the LLM `check` stage. | Designer (from operator request), 2026-12-17 | Extends `D-CA5` with zero workflow-schema churn, honors `D-CAW3` ancestor-safe diff bases, and preserves full five-category LLM auditing and `conflictAnswerArtifacts` deduplication. |
| <a id="D-CAPSL2"></a>`D-CAPSL2` | **Implement `LintAnswerDiff` in `tools/tillr-drain/internal/conflictcheck/` using language-agnostic whole-identifier matching (`containsSymbol` / cached `RootSymbolExists`) over high-precision path, file-anchored symbol, and repo-package-qualified `pkg.Symbol` citations on non-fenced added `docs/` lines.** | Importing `go/ast` / `go/parser` in `conflictcheck`, or linting every bare CamelCase backticked token across prose and fenced code blocks. | Designer (from operator request), 2026-12-17 | Obeys the language-agnostic core ruling ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)) while validating Go symbols/types accurately with near-zero false positives. |
| <a id="D-CAPSL3"></a>`D-CAPSL3` | **Honor the `D-CA3` new-file/new-symbol carve-out via plain-English creation and absence/contrastive prose matching outside inline code spans on the citing line, with self-correcting guidance in `Contradiction.Actual` when a doc omits creation intent.** | Requiring custom marker syntax in Markdown, exempting code added by the answer's diff, or flagging unconditionally and letting LLM `check` clear false positives. | Designer (from operator request), 2026-12-17 | Obeys markup-light docs ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)) and no-leakage ([Section 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents)) while preventing false-positive repeat escalations under `D-CA6`. |
| <a id="D-CAPSL4"></a>`D-CAPSL4` | **Settle pre-check findings through the existing `answer-contradiction` path (`designCauseAnswerContradiction`, `ContradictionKey`, `FormatContradictions`, `routeDesignRepeat`) using `answerRunID = rec.RunID` and deterministic pre-check provenance text.** | Inventing a separate refusal/hold reason outside `answer-contradiction`, or using `workflowNodeRunID(d, 0)` when `answer` has a restart suffix. | Designer (from operator request), 2026-12-17 | Keeps warm-session continuation (`prepareDesignContinuation`) working on pinned `refs/tillr/runs/<rec.RunID>` and keeps repeat escalation identical to LLM `check` findings (`D-CA6`). |
| <a id="D-CAPSL5"></a>`D-CAPSL5` | **Deliver in one cohesive build slice (`tools/tillr-drain/internal/conflictcheck/`, `tools/tillr-drain/drain/workflow.go`, unit and settlement tests, `docs/reference/tillr-conflict-answer-check.md` Section 4.1 update, and `just pack-sync`), treating the request's out-of-tree audit percentage as non-binding background motivation.** | Adding a new domain `.go` file in `tools/tillr-drain/drain/` or requiring the build to reproduce or cite the unrecorded audit figure. | Designer (from operator request), 2026-12-17 | Preserves `TestArchitecture`, keeps pack mirrors and `stage: CURRENT` reference docs truthful on landing, and satisfies document evidence rules. |
