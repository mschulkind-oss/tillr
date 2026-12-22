---
title: "Add --body/--body-file, interactive TTY stdin guard, and stdin docs to tillr-item request ()"
status: accepted
stage: DECIDED
stage-since: 2026-12-11
updated: 2026-12-22
tags:
  - tillr
  - tillr-item
  - cli
  - design
summary: "Adds --body and --body-file flags, an interactive TTY stdin guard using isatty (never os.ModeCharDevice, which misclassifies /dev/null), and explicit stdin/flag usage documentation with examples to tillr-item request. Partially landed; the remaining contract and documentation gaps are reconciled here."
depends-on:
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Add `--body`/`--body-file`, interactive TTY stdin guard, and stdin docs to `tillr-item request` (``)

**Status:** 2026-12-22. Decided; partially built. [`d08bb6eb`](#implementation-audit) landed the basic body sources and direct-TTY refusal, but the implementation does not yet satisfy the complete [`D-RBG1`](#D-RBG1) through [`D-RBG5`](#D-RBG5) contract. Those decisions are designer's decisions (synthesized from the `` operator request and existing `tillr-item` CLI conventions), not owner rulings; the owner may overturn any of them. The remaining implementation work stays in task `rbg1` in [`tillr-item-request-body-and-tty-guard-plan.md`](./tillr-item-request-body-and-tty-guard-plan.md).

> **In short.** On the original 2026-12-11 tree, `tillr-item request` read its body unconditionally from `os.Stdin` and omitted stdin body reading from `--help`, so an interactive invocation without piped stdin or `</dev/null` waited silently for EOF. The partial implementation now has both flags and a direct-stdin guard; completing every stdin route, the error/test contract, and `--help`/README documentation will make the command fail fast and self-teach on every body source.

**Why it matters.** A human or agent invoking `tillr-item request --store … --title …` in a PTY/TTY with no piped stdin gets zero output and an indefinite hang, and running `tillr-item request --help` gives no clue that the body comes from standard input.

**The shape.** Extend `requestFace` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) with `--body` and `--body-file`, a `go-isatty`-backed TTY guard on stdin, and explicit stdin/flag examples in `fs.Usage`, keeping `item.FileRequest` and the store schema unchanged.

**Cost.** One direct dependency promotion (`github.com/mattn/go-isatty`, already indirect in [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod)) and zero schema, wire-format, or store-behavior changes.

**Start at [Section 2](#2-proposed-cli-behavior)** - the body-source flags, interactive TTY guard, and help/README updates.

**Needs your ruling:** None. All requirements are fixed by the `` request and existing `tillr-item` CLI error conventions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-RBG1`](#D-RBG1)–[`D-RBG5`](#D-RBG5) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./tillr-item-request-body-and-tty-guard-plan.md) (`rbg1` implementation slice) and [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md#filing-a-request) (module reference updated in the same commit).

---

## 1. Diagnosis

### Implementation audit

Reconciled on 2026-12-22 against `3537bed9b836829a43a22f16795490721fc858ee`. `git merge-base --is-ancestor d08bb6eb HEAD` exited `0`, so the initial implementation is on this tree. Reading the named implementation, tests, module file, and README found this status:

- **Landed:** `--body`, file-backed `--body-file`, `--body-file -`, `fs.Visit` presence tracking, bounded reads, direct-`os.Stdin` `go-isatty` detection, and basic filing/help/TTY tests exist in [`request.go`](../../tools/tillr-item/internal/cli/request.go) and [`request_test.go`](../../tools/tillr-item/internal/cli/request_test.go); `go-isatty` is direct in [`go.mod`](../../tools/tillr-item/go.mod).
- **Still incomplete:** the help output has no piped-stdin or `--body-file` example, the [`README filing section`](../../tools/tillr-item/README.md#filing-a-request) still says words come only from standard input, `--body-file -` bypasses the TTY guard although it reads stdin, explicit empty `--body-file` lacks its specified refusal, file read errors are not consistently wrapped as the specified usage errors, and the tests omit real `/dev/null`, oversized-file, and several empty-flag/error cases.
- **No policy disagreement:** the 2026-12-22 [`operating rulings`](../reference/operating-rulings.md) update does not conflict with this command-local CLI design. Their open-question gate confirms that these are settled engineering mechanics, and companion plans remain advice updated in place. No open question is needed.

The original diagnosis below was verified on `55ec93f607b6` on 2026-12-11 in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go). It remains useful as the pre-implementation evidence, not as a claim about the current tree:

1. **`--help` omits stdin body reading and examples.** `fs.Usage` in `requestFace` prints the `Usage:` line, the Principle Zero two-doors intake standard, and `fs.PrintDefaults()`, with no mention that the request body comes from standard input and no invocation example.
2. **No `--body` or `--body-file` flags.** `requestFace` accepts no flag for supplying request words inline or from a file; every caller must pipe or redirect `os.Stdin`.
3. **Unconditional stdin read hangs on interactive TTYs.** `requestFace` calls `io.ReadAll(io.LimitReader(os.Stdin, item.MaxIdeaWords+1))` without checking whether `os.Stdin` is an interactive terminal, so invoking `tillr-item request` from a TTY/PTY without piped input or `</dev/null` blocks forever with no prompt or error.

---

## 2. Proposed CLI behavior

### 2.1 Help text and module README (`D-RBG1`)

Update `fs.Usage` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) to:

- State explicitly that the request body is read from standard input unless `--body` or `--body-file` is passed, and that invoking `request` from an interactive terminal without `--body`, `--body-file`, or redirected stdin refuses immediately.
- Include concise examples covering piped stdin, `--body`, and `--body-file`:

```sh
printf 'Fix X in tools/tillr-item/...\n' | tillr item request --store .tillr/state.db --title "Fix X"
tillr item request --store .tillr/state.db --title "Fix X" --body "Fix X in tools/tillr-item/..."
tillr item request --store .tillr/state.db --title "Fix X" --body-file request.txt
```

Update the missing-required-flags usage error in `requestFace` so it reflects `--body` / `--body-file` alongside standard input, and update [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md#filing-a-request) in the same commit to document `--body`, `--body-file`, and the interactive TTY stdin refusal.

### 2.2 Body-source flags: `--body` and `--body-file` (`D-RBG2`, `D-RBG3`)

Add two flags to `requestFace`:

- `--body <text>`: inline request body text (mutually exclusive with `--body-file`; skips reading stdin).
- `--body-file <path>`: path to a file containing the request body, or `-` to read from standard input (mutually exclusive with `--body`).

Track flag presence with `fs.Visit` (`bodySet`, `bodyFileSet`) rather than checking non-empty strings, matching `editFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) and `byExplicit` in `requestFace`:

1. **Mutual exclusion:** Passing both `--body` and `--body-file` refuses immediately (before file or store I/O) with exit code `2` (`item.Usagef("request takes at most one of --body or --body-file")`).
2. **Explicit empty `--body ""`:** Recognized via `bodySet == true`; does **not** fall through to `os.Stdin`. Passes empty bytes to `item.FileRequest`, which returns the existing `words-empty` rejection.
3. **Explicit empty `--body-file ""`:** Recognized via `bodyFileSet == true`; refuses immediately with exit code `2` (`item.Usagef("--body-file requires a non-empty file path")`) rather than falling through to `os.Stdin`.
4. **File reads (`--body-file <path>` where `<path> != "-"`):** Open and read via `io.ReadAll(io.LimitReader(f, item.MaxIdeaWords+1))` before opening the store so oversized files cannot cause unbounded allocation before `item.IdeaHash` rejects `words-too-large`. Open or read errors fail with exit code `2` (`item.Usagef("reading --body-file %s: %v", *bodyFile, err)`).
5. **Stdin reads (neither flag set, or `--body-file -`):** Subject to the interactive TTY guard ([Section 2.3](#23-interactive-tty-stdin-guard-d-rbg4-d-rbg5)) and read via `io.ReadAll(io.LimitReader(os.Stdin, item.MaxIdeaWords+1))`.
6. **Byte-identical storage and idempotence:** All three sources populate `item.RequestFiling.Words` with raw bytes, so `words_hash`, `input_hash`, `item-request-<hash>`, and refile deduplication in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) are identical regardless of how the body was supplied.

### 2.3 Interactive TTY stdin guard (`D-RBG4`, `D-RBG5`)

When `requestFace` would read from `os.Stdin` (neither `--body` nor a file-backed `--body-file` was passed):

- Check whether `os.Stdin` is an interactive terminal using `github.com/mattn/go-isatty` (`isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())`), which is already in [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) as an indirect dependency (promoted to a direct requirement).
- **Never use `os.ModeCharDevice` alone:** on Unix/Linux, `/dev/null` is a character device (`os.ModeCharDevice != 0`), so a `ModeCharDevice` check would falsely refuse `tillr-item request … </dev/null` with a hint telling the user to redirect `</dev/null`. `go-isatty` queries terminal ioctls and returns `true` only for real TTYs/PTYs and `false` for `/dev/null`, pipes, and regular files.
- If stdin is an interactive TTY, refuse immediately before reading stdin or opening the store with exit code `2` (`item.Usagef(...)`) and the actionable hint:

```text
refusing to read request body from an interactive terminal: pipe body on stdin, pass --body/--body-file, or redirect </dev/null
```

- When `--body` or `--body-file <path>` (non-`-`) is passed from an interactive terminal, stdin is not checked or read and the request proceeds normally.
- When `</dev/null` is redirected without `--body`/`--body-file`, the TTY guard passes (`false`), `io.ReadAll` returns `0` bytes immediately without hanging, and `item.FileRequest` rejects with `words-empty`.
- Expose a package-private function variable `stdinIsTTY` in `tools/tillr-item/internal/cli/request.go` so unit tests can exercise interactive TTY refusal deterministically without allocating a PTY, alongside a real `/dev/null` test proving `stdinIsTTY` returns `false` on `/dev/null`.

---

## 3. Non-goals

- Do **not** modify `tillr-item idea`, `tillr-item edit`, or other `tillr-item` faces; this change is scoped strictly to `tillr-item request`.
- Do **not** alter the SQLite schema, `item.RequestFiling`, `request_words`, or `item.request` JSON envelope format.
- Do **not** add interactive prompting or editor launching.

---

## 4. State ownership, invariants, and verification

- **No store or schema change:** `requestFace` resolves the request body bytes before opening the store write transaction, preserving the existing rule that all non-store I/O runs before `s.WriteTx`.
- **Verification invariants:**
  - Unit tests in [`tools/tillr-item/internal/cli/request_test.go`](../../tools/tillr-item/internal/cli/request_test.go) cover: `--body` filing (including when `stdinIsTTY` returns `true`), `--body-file` filing (happy path, missing file error, `-` stdin, oversized file `words-too-large`), mutual exclusion (`--body` + `--body-file`), explicit empty `--body ""` and `--body-file ""`, interactive TTY refusal message and exit code `2`, real `/dev/null` returning `false` from `stdinIsTTY`, and `--help` output documenting stdin body reading and examples.
  - [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) passes `uvx vantage-check tools/tillr-item/README.md`.
  - Because files under `tools/tillr-item/` change, `just format` and `just pack-sync` must run before committing so [`yolo-packs/tillr`](../../yolo-packs/tillr/) stays synced, verified by `go run -C tools/tillr ./cmd/pack-sync-check`.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the `` operator request and `tools/tillr-item` CLI conventions on 2026-12-11), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-RBG1"></a>`D-RBG1` | **Document stdin body reading and examples in `tillr-item request --help` and `tools/tillr-item/README.md`.** Update `fs.Usage`, the missing-flags usage hint, and the `Filing a request` README section together. | Designer (from `` request), 2026-12-11 | Directly satisfies requirement 1 of `` and prevents `--help` and README drift. |
| <a id="D-RBG2"></a>`D-RBG2` | **Add mutually exclusive `--body` and `--body-file` flags detected via `fs.Visit`.** Support `--body-file -` for stdin; refuse both flags together and refuse explicit empty `--body-file ""` with exit code `2`; route explicit empty `--body ""` to `words-empty` without falling back to stdin. | Designer (from `` request), 2026-12-11 | Matches `editFace`'s `fs.Visit` presence pattern in `tools/tillr-item/internal/cli/cli.go` and prevents empty-flag values from silently hanging on stdin. |
| <a id="D-RBG3"></a>`D-RBG3` | **Cap `--body-file` reads at `item.MaxIdeaWords+1` bytes before opening the store.** Read through `io.LimitReader(f, item.MaxIdeaWords+1)` matching stdin, and fail open/read errors with `item.Usagef` (exit `2`). | Designer (from `` request), 2026-12-11 | Preserves bounded memory and the pre-transaction I/O invariant already enforced for stdin in `requestFace`. |
| <a id="D-RBG4"></a>`D-RBG4` | **Detect interactive TTY stdin via `github.com/mattn/go-isatty` (never `os.ModeCharDevice`) and refuse with exit `2` and the actionable hint.** Check `isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())` only when reading from stdin, refusing with `pipe body on stdin, pass --body/--body-file, or redirect </dev/null`. | Designer (from `` request), 2026-12-11 | `os.ModeCharDevice` is true for `/dev/null` on Unix and would falsely reject `</dev/null`; `go-isatty` is already in `tools/tillr-item/go.mod` and accurately separates TTYs from `/dev/null` and pipes. |
| <a id="D-RBG5"></a>`D-RBG5` | **Keep `stdinIsTTY` as a package-private test hook and verify real `/dev/null` behavior in unit tests.** Test TTY refusal deterministically via the hook and assert `stdinIsTTY(devNull) == false` on a real `/dev/null` descriptor. | Designer (from `` request), 2026-12-11 | Keeps unit tests hermetic without requiring PTY allocation while locking down the `/dev/null` character-device regression. |
