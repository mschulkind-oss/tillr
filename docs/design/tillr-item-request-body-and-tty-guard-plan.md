---
title: "Add --body/--body-file, interactive TTY stdin guard, and stdin docs to tillr-item request (TILLR-24) — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-11
planning-actions: none
depends-on:
  - tillr-item-request-body-and-tty-guard.md
summary: "Surveyed at commit 55ec93f607b6: single-commit build slice (rbg1) adding --body, --body-file, go-isatty interactive TTY stdin guard, --help/README stdin documentation, and unit tests to tillr-item request, with zero open-question waits."
---

# Add `--body`/`--body-file`, interactive TTY stdin guard, and stdin docs to `tillr-item request` (`TILLR-24`) — implementation plan

**Design:** [`tillr-item-request-body-and-tty-guard.md`](./tillr-item-request-body-and-tty-guard.md)
**Tree surveyed at:** `55ec93f607b6` (2026-12-11)

All decisions ([`D-RBG1`](./tillr-item-request-body-and-tty-guard.md#D-RBG1)–[`D-RBG5`](./tillr-item-request-body-and-tty-guard.md#D-RBG5)) are designer's decisions (synthesized from the `TILLR-24` operator request and `tools/tillr-item` CLI conventions), which the owner may overturn. Precedence: the design doc wins on behavior, the tree wins on fact, and this plan is advice. Task `rbg1` waits on zero open questions.

## Ground truth on HEAD (`55ec93f607b6`)

- **[`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go):** `requestFace` defines `fs.Usage` without mentioning stdin body reading or examples, defines neither `--body` nor `--body-file`, and unconditionally runs `io.ReadAll(io.LimitReader(os.Stdin, item.MaxIdeaWords+1))`.
- **[`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go):** `editFace` uses `fs.Visit` into `setFlags` to distinguish explicit empty string flags from omitted flags and wraps file read errors with `item.Usagef("reading --words-file %s: %v", ...)`.
- **[`tools/tillr-item/internal/cli/inprocess.go`](../../tools/tillr-item/internal/cli/inprocess.go):** `RunInProcessWithIO` captures stdout/stderr (with optional `combineStderr`) under `runInProcessMu` and replaces `os.Stdin` with a pipe when `stdin != ""`.
- **[`tools/tillr-item/internal/cli/request_test.go`](../../tools/tillr-item/internal/cli/request_test.go):** Already has `TestRequestDefaultBlockedByFromEnv` using `RunInProcessWithIO` against a temporary SQLite store.
- **[`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod):** Already pins `github.com/mattn/go-isatty v0.0.24 // indirect`.
- **[`tools/tillr-item/README.md`](../../tools/tillr-item/README.md#filing-a-request):** Documents `request` as reading words only from standard input and lists its flags without `--body` or `--body-file`.

## Map and traps

| Path | Change |
| :--- | :--- |
| [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) | Add `--body`, `--body-file`, `stdinIsTTY` guard (`go-isatty`), updated `fs.Usage` with stdin docs and examples, and updated missing-flags usage hint. |
| [`tools/tillr-item/internal/cli/request_test.go`](../../tools/tillr-item/internal/cli/request_test.go) | Add unit tests covering `--body`, `--body-file`, mutual exclusion, explicit empty flags, TTY refusal, `/dev/null` non-TTY check, and `--help` output. |
| [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) | Promote `github.com/mattn/go-isatty v0.0.24` from indirect to direct requirement. |
| [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) | Document `--body`, `--body-file`, and interactive TTY stdin refusal under `## Filing a request`. |
| [`yolo-packs/tillr`](../../yolo-packs/tillr/) | Regenerated automatically by `just pack-sync` (never hand-edit). |

- **Trap — `os.ModeCharDevice` misclassifies `/dev/null`:** On Unix/Linux, `/dev/null` has `os.ModeCharDevice != 0`. **Constraint:** use `isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())` so `tillr-item request … </dev/null` is never falsely rejected as an interactive TTY.
- **Trap — explicit empty `--body ""` or `--body-file ""`:** Checking `*body != ""` instead of `fs.Visit` causes `--body ""` to fall through to `os.Stdin` and hang on a TTY. **Constraint:** track `bodySet` and `bodyFileSet` via `fs.Visit` (already used for `byExplicit` in `requestFace`).
- **Trap — pack mirror and formatting:** Because `tools/tillr-item/` changes, stage new/changed files, run `just format`, and run `just pack-sync` before committing; verify with `go run -C tools/tillr ./cmd/pack-sync-check` (never `tools/gate/repo-gate pack-sync`, which does not exist).

## Tasks

### Task rbg1: Add `--body`/`--body-file`, TTY stdin guard, stdin `--help`/README docs, and unit tests to `tillr-item request`

Update `requestFace` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) to:

1. Document stdin body reading and examples (piped stdin, `--body`, `--body-file`) in `fs.Usage` and update the missing-required-flags usage error ([Section 2.1](./tillr-item-request-body-and-tty-guard.md#21-help-text-and-module-readme-d-rbg1), [`D-RBG1`](./tillr-item-request-body-and-tty-guard.md#D-RBG1)).
2. Add `--body` and `--body-file` flags tracked via `fs.Visit`, refusing both together (exit `2`), refusing empty `--body-file ""` (exit `2`), routing explicit empty `--body ""` to `words-empty` without reading stdin, supporting `--body-file -` as stdin, and capping file reads at `item.MaxIdeaWords+1` bytes before opening the store ([Section 2.2](./tillr-item-request-body-and-tty-guard.md#22-body-source-flags---body-and---body-file-d-rbg2-d-rbg3), [`D-RBG2`](./tillr-item-request-body-and-tty-guard.md#D-RBG2), [`D-RBG3`](./tillr-item-request-body-and-tty-guard.md#D-RBG3)).
3. Add a package-private `stdinIsTTY` hook backed by `github.com/mattn/go-isatty` (`IsTerminal || IsCygwinTerminal`, promoted to direct in [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod)) that refuses interactive TTY stdin (when neither `--body` nor file-backed `--body-file` is passed) with exit `2` and the hint `pipe body on stdin, pass --body/--body-file, or redirect </dev/null` ([Section 2.3](./tillr-item-request-body-and-tty-guard.md#23-interactive-tty-stdin-guard-d-rbg4-d-rbg5), [`D-RBG4`](./tillr-item-request-body-and-tty-guard.md#D-RBG4), [`D-RBG5`](./tillr-item-request-body-and-tty-guard.md#D-RBG5)).
4. Update [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md#filing-a-request) to document `--body`, `--body-file`, and the TTY stdin guard, and add unit tests in [`tools/tillr-item/internal/cli/request_test.go`](../../tools/tillr-item/internal/cli/request_test.go) covering all body sources, error paths, TTY refusal, real `/dev/null` non-TTY detection, and `--help` output.
5. Run `just format` and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./internal/cli -run '^Test(Request|BlockedByWithEnvDefault)' && go -C tools/tillr-item test . && uvx vantage-check tools/tillr-item/README.md && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-item request --help` explicitly documents stdin body reading and includes invocation examples for piped stdin, `--body`, and `--body-file`, and [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md#filing-a-request) reflects the same flags and TTY guard.
  - **c2:** `tillr-item request` accepts `--body` and `--body-file` (mutually exclusive via `fs.Visit`, with `--body-file` capped at `item.MaxIdeaWords+1` bytes and `--body-file -` reading stdin) and produces the same `request_words` bytes and item ID as piped stdin for identical input.
  - **c3:** When reading from stdin on an interactive TTY (detected via `github.com/mattn/go-isatty`, never `os.ModeCharDevice`), `tillr-item request` refuses immediately with exit code `2` and the hint `pipe body on stdin, pass --body/--body-file, or redirect </dev/null`; passing `--body` or `--body-file <path>` succeeds on a TTY, and `</dev/null` is not treated as a TTY.
  - **c4:** Unit tests in [`tools/tillr-item/internal/cli/request_test.go`](../../tools/tillr-item/internal/cli/request_test.go) cover `--body`, `--body-file`, mutual exclusion, empty-flag handling, TTY stdin refusal, real `/dev/null` non-TTY check, and `--help` stdin documentation; `just format`, `just pack-sync`, `uvx vantage-check tools/tillr-item/README.md`, and `go run -C tools/tillr ./cmd/pack-sync-check` all pass cleanly.
