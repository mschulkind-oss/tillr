---
title: "Forbid raw syscall.Kill and unix.Kill outside procgroup and proctest"
status: accepted
stage: BUILT
stage-since: 2026-12-15
updated: 2026-12-22
tags:
  - tillr
  - procgroup
  - proctest
  - gate
  - safety
  - design
summary: "Built on main in 97f4e5b9: the tools/tillr/procgroup AST check covers production and *_test.go files under tools/, proctest.SignalOwned provides ownership-checked signaling, and forbidden raw syscall.Kill and unix.Kill call sites were migrated to procgroup or proctest."
depends-on:
  - process-slot-bounds-and-run-reaping.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Forbid raw `syscall.Kill` and `unix.Kill` outside `procgroup` and `proctest`

**Status:** Built on `main` and verified at `3537bed9b836829a43a22f16795490721fc858ee` on 2026-12-22. Commit `97f4e5b9` added the AST scanner and ownership-checked signaling helper, migrated the forbidden call sites, and enabled enforcement across production and test files. The intended two slices (`rk1` and `rk2`) were delivered together in that verified commit; no build work remains, and both this document and its [`companion plan`](./forbid-raw-kill-outside-procgroup-plan.md) are `stage: BUILT`. [`D-RK1`](#D-RK1) through [`D-RK5`](#D-RK5) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed request and existing [`tools/tillr/procgroup`](../../tools/tillr/procgroup/procgroup.go) / [`tools/tillr/proctest`](../../tools/tillr/proctest/proctest.go) contracts), not owner rulings; the owner may overturn any of them. Dependency updates through 2026-12-22 leave these decisions unchanged.

> **In short.** `TestNoDirectGroupKillOutsideHelper` in `tools/tillr/procgroup` now uses a Go abstract syntax tree (AST) scanner for `syscall.Kill` and `unix.Kill` across production and `*_test.go` files under `tools/`. The original bypass skipped tests, missed aliases and `unix.Kill`, and left 17 test files able to signal a `0`, `1`, or private-namespace PID that could name an unrelated outer process. Commit `97f4e5b9` replaced the regex check, migrated the forbidden sites to `procgroup` or `proctest`, and closed the bypass permanently.

**Why it matters.** A drain test signaling init (PID 1) killed the container jail. When `pgid` (process group ID) or `cmd.Process.Pid` is `0` or `1`, `syscall.Kill(-pgid, sig)` signals the caller's own process group (`0`) or every process the caller may signal (`-1` - the entire container as root). Likewise, when a test reads a PID emitted inside a private PID namespace (such as `7`) and passes it raw to `syscall.Kill`, it signals an unrelated outer process.

**The shape.** One Go AST static scanner in [`tools/tillr/procgroup`](../../tools/tillr/procgroup/) enforced by `TestNoDirectGroupKillOutsideHelper` across all `.go` files (including `*_test.go`) under `tools/` outside `tools/tillr/procgroup` and `tools/tillr/proctest`, paired with a `testing.TB`-free helper in [`tools/tillr/proctest`](../../tools/tillr/proctest/proctest.go) and migration of all offending test call sites under `tools/`.

**Cost.** Zero new binaries, zero store schema changes, zero `go.mod` dependency additions (`tools/tillr-drain`, `tools/tillr-gate`, `tools/tillr-land`, `tools/tillr-run`, and `tools/tillr-watch` already depend on `github.com/mschulkind-oss/tillr`), and zero weakening of Landlock (the Linux kernel filesystem-sandboxing mechanism used by the gate to restrict which paths a test may read) [`go-test-edges.json`](../../tools/gate/go-test-edges.json) scoping. Standalone root `tests/observatory_dev_test.go` (outside `tools/` with no `go.mod`) remains out of scope.

**Start at [Section 2](#2-static-check-policy-and-ast-scanner)** - the exact forbidden/permitted call matrix and scanner design.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), the request and the existing `procgroup` / `proctest` safety contracts settle every behavioral boundary; designer's decisions [`D-RK1`](#D-RK1)–[`D-RK5`](#D-RK5) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./forbid-raw-kill-outside-procgroup-plan.md) (`rk1` and `rk2` implementation slices) and [Counting process slots, stopping shim loops, and reaping or holding run survivors](./process-slot-bounds-and-run-reaping.md) (sibling process-group and subreaper safety invariants).

---

## 1. Diagnosis

Verified on `32b64aa36b7f` on 2026-12-08 (`rg -n '\b(syscall|unix)\.Kill\b' tools/`):

1. **The existing guard skips all tests and misses `unix.Kill`.** `TestNoDirectGroupKillOutsideHelper` in [`tools/tillr/procgroup/procgroup_test.go`](../../tools/tillr/procgroup/procgroup_test.go) explicitly skips `*_test.go` (`strings.HasSuffix(path, "_test.go")`) and matches only a single-line regex (`syscall\.Kill\(\s*(-|0\s*,)`). It does not inspect `golang.org/x/sys/unix.Kill`, import aliases, multiline calls, or unguarded positive-PID kills in tests.
2. **Ten test files under `tools/` call raw negative-PID `syscall.Kill`.** These bypass `procgroup.Check`:
   - `tools/tillr-drain/drain/base_replay_orphan_test.go`
   - `tools/tillr-drain/drain/killed_worktree_add_test.go`
   - `tools/tillr-drain/drain/loop_test.go`
   - `tools/tillr-gate/shards/single_compile_test.go`
   - `tools/tillr-land/idempotent_test.go`
   - `tools/tillr-run/run/children_test.go`
   - `tools/tillr-run/run/lane_shims_rules_test.go` (including `syscall.Kill(-pgid, 0)`)
   - `tools/tillr-run/run/settled_monitor_test.go`
   - `tools/tillr-run/status_interrupted_test.go`
   - `tools/tillr/scenario/landing_lifecycle_test.go`
3. **Nine test files under `tools/` call raw non-self positive-PID `syscall.Kill` with a non-zero signal** (two overlap with the list above, for 17 distinct test files total):
   - `tools/tillr-drain/drain/base_replay_orphan_test.go`
   - `tools/tillr-drain/drain/lane_children_test.go`
   - `tools/tillr-drain/drain/restart_live_test.go`
   - `tools/tillr-drain/drain/surviving_processes_test.go`
   - `tools/tillr-drain/internal/procguard/surviving_processes_test.go`
   - `tools/tillr-run/pi_settled_exit_test.go`
   - `tools/tillr-run/pihelper/stop_at_gap_test.go`
   - `tools/tillr-run/status_interrupted_test.go`
   - `tools/tillr-watch/git_process_cli_test.go`
4. **Landlock read edges already cover `tools/`.** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) already declares `reads` and `read_tests` for `github.com/mschulkind-oss/tillr/procgroup` (`TestNoDirectGroupKillOutsideHelper`) across all 16 Go module directories under `tools/`.

---

## 2. Static check policy and AST scanner

### 2.1 Single AST scanner in `tools/tillr/procgroup` (`D-RK1`)

Replace the regex scan in `tools/tillr/procgroup` with an AST-based scanner (using Go's `go/parser` and `go/ast`, matching the import-alias pattern used by [`tools/gate/test_env_lint.go`](../../tools/gate/test_env_lint.go)) exposed as reusable functions in `tools/tillr/procgroup/scan.go` and invoked by `TestNoDirectGroupKillOutsideHelper`.

- **Scope:** Every `.go` file (both production `*.go` and test `*_test.go`) under `tools/`, skipping `.git`, `node_modules`, and `testdata`.
- **Exempt packages:** Only `tools/tillr/procgroup/` and `tools/tillr/proctest/` may issue raw `syscall.Kill` or `unix.Kill` calls without restriction, because they are the sole safety wrappers that enforce `pgid > 1` / own-group / parent-group checks (`procgroup`) and descendant / `TILLR_PROCTEST_OWNER` (the environment variable `proctest` stamps on child processes to verify test ownership) + namespace resolution (`proctest`).
- **Matched callees:** Any call expression `pkg.Kill(pidExpr, sigExpr)` where `pkg` is a non-blank import alias (including the default name) for `"syscall"` or `"golang.org/x/sys/unix"`.
- **Rejected alternatives:** Extending the existing single-line regex was rejected because regexes miss `unix.Kill`, import aliases, and multiline or parenthesized arguments while false-positiving on comments and strings. Adding a separate `repo-gate` subcommand in `tools/gate/` was rejected because [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) already wires `TestNoDirectGroupKillOutsideHelper` to read all 16 Go module directories under `tools/` so `go-affected` (the gate's change-impact selector in [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/)) triggers it on every Go change under `tools/` without new gate wiring.

### 2.2 Exact forbidden vs. permitted call rules (`D-RK2`)

Every `syscall.Kill(pidArg, sigArg)` or `unix.Kill(pidArg, sigArg)` call outside `tools/tillr/procgroup` and `tools/tillr/proctest` is judged deterministically:

| File kind | Call form | Verdict | Replacement / rationale |
| :--- | :--- | :--- | :--- |
| Any `.go` or `*_test.go` | Negative or zero PID (`-expr`, integer literal `<= 0`, or unary minus on any expression), for **any** signal including `0` | **Forbidden** | Use `procgroup.Kill(pgid)`, `procgroup.Signal(pgid, sig)`, or `procgroup.KillOwnGroup()`. |
| `*_test.go` | `Kill(os.Getpid(), sig)` where `os` is an import alias for `"os"` | **Permitted** | Safe self-crash injection used by crash-recovery tests (`contention_test.go`, `owner_race_test.go`, `timing_test.go`, `procname_other_test.go`). |
| `*_test.go` | `Kill(pid, 0)` (or `syscall.Signal(0)` / `unix.Signal(0)`) with non-negative `pid` | **Permitted** | Non-destructive liveness probe (`proctest.Alive` / `proctest.IsAlive` preferred when PID may be namespaced). |
| `*_test.go` | Any other `Kill(pid, sig)` (unguarded positive PID with non-zero signal) | **Forbidden** | Use `proctest.Kill(t, pid)`, `proctest.Signal(t, pid, sig)`, `proctest.SignalOwned(pid, sig)`, or `Setpgid: true` with `procgroup.Signal`/`procgroup.Kill`. |
| Non-test `*.go` | Non-negative `Kill(pid, sig)` | **Permitted** | Production single-PID signaling (`stop.go`, `children.go`, `guard_linux.go`, `pidfd_darwin.go`, `fakes/cli_*.go`, `trials/*.go`, liveness probes) cannot use test-only `proctest`. |

**Rejected alternatives:**
- **Blanket ban on every `syscall.Kill`/`unix.Kill` outside `procgroup`/`proctest`:** Rejected because crash-recovery tests legitimately signal `os.Getpid()` to exercise self-crash paths, positive-PID `Kill(pid, 0)` probes deliver no signal, and production single-PID callers cannot import test-only `proctest`.
- **Banning only negative/zero PIDs while allowing unguarded positive-PID kills in `*_test.go`:** Rejected because a test that reads a PID emitted inside a private PID namespace (such as `7`) and passes it raw to `syscall.Kill` can signal an unrelated outer process.

**Failure reporting:** Each finding names the repo-relative path, line number, rendered call expression, and the concrete replacement (`procgroup.Signal`/`procgroup.Kill` for group signals, `proctest.Signal`/`proctest.Kill`/`proctest.SignalOwned` for test single-PID signals). Parse errors on any scanned `.go` file fail the check loudly rather than silently skipping the file.

**Degenerate inputs:** Empty directories and files without `"syscall"` or `"golang.org/x/sys/unix"` imports return zero findings immediately. Parenthesized expressions around a negative or zero PID (e.g., `(-pgid)`) are unwrapped before classification.

---

## 3. Helper contract and test migration

### 3.1 `testing.TB`-free helper in `tools/tillr/proctest` (`D-RK3`)

[`tools/tillr/proctest/proctest.go`](../../tools/tillr/proctest/proctest.go) already pairs `Alive(t testing.TB, reported int) bool` with `IsAlive(reported int) bool`. Add the matching `testing.TB`-free signaling helper:

- `SignalOwned(reported int, sig syscall.Signal) error` - resolves `reported` through `Resolve(reported)`; if `Resolve` returns `0` (including `reported <= 1`, `os.Getpid()`, `os.Getppid()`, exited processes, or unowned processes), sends no signal and returns `nil`; otherwise calls `syscall.Kill(pid, sig)` and treats `syscall.ESRCH` ("no such process") as `nil`.
- `Signal(t testing.TB, reported int, sig syscall.Signal) error` delegates to `SignalOwned` so both paths share one implementation.
- **Rejected alternative:** Threading `testing.TB` through every test helper function that signals a child process was rejected because it adds signature churn across helpers when `proctest` already establishes the `testing.TB`-free pair (`IsAlive` alongside `Alive`).

### 3.2 Migrating all 17 offending test files under `tools/` (`D-RK4`)

1. **Process-group kills and group liveness probes** (`-cmd.Process.Pid`, `-pgid`, `-foreign.Process.Pid`, `-add.Process.Pid`, `-pid`): replace with `procgroup.Kill(pgid)` or `procgroup.Signal(pgid, sig)`. Where a test previously checked `err != nil`, treat `syscall.ESRCH` as already-exited and fail on unexpected errors (including `procgroup.ErrRefused`).
2. **Test single-PID kills** (`pid`, `owned`): replace with `proctest.Kill(t, pid)`, `proctest.Signal(t, pid, sig)`, or `proctest.SignalOwned(pid, sig)` (when called inside a helper without `testing.TB`).
3. **Env-scrubbed or custom-`Env` reparented orphans** (`pScrubbedPID` in `lane_children_test.go` and `surviving_processes_test.go`, and `pid` in `internal/procguard/surviving_processes_test.go`): because these tests intentionally launch a backgrounded child with `Env = []string{}` (or a custom `Env` lacking `TILLR_PROCTEST_OWNER`) whose parent exits so the child is reparented to PID 1, `proctest.Owned` cannot prove ownership by parent chain or environment mark and `proctest.Signal` would silently no-op. Spawn the launcher with `SysProcAttr: &syscall.SysProcAttr{Setpgid: true}` and clean up the group with `procgroup.Signal(cmd.Process.Pid, ...)` / `procgroup.Kill(cmd.Process.Pid)` (using the launcher's PID as PGID, not the backgrounded child's PID).
4. **Out of scope:** Root [`tests/observatory_dev_test.go`](../../tests/observatory_dev_test.go) sits outside `tools/` in a directory without `go.mod` and cannot import `github.com/mschulkind-oss/tillr/procgroup`; adding a new `go.mod` under `tests/` or duplicating `procgroup` logic there was rejected as outside the request's `tools/` scope.

---

## 4. Verification, invariants, and rollout (`D-RK5`)

- **Delivered rollout:** The plan divided the work into two intended trunk-green slices: `rk1` would add `proctest.SignalOwned` and the AST scanner with production scanning and unit tests, then `rk2` would migrate the forbidden test call sites and enable test scanning. Commit `97f4e5b9` delivered the same outcome atomically instead: the scanner, helper, migrations, mirror updates, and full production/test enforcement landed together, so the invariant was never enabled without the required migrations. The landed tree preserves every intended invariant and leaves zero build work.
  - **Rejected alternative:** enabling `*_test.go` scanning before migrating the forbidden calls was rejected because it would leave trunk red between commits. Atomic delivery avoided that intermediate state but did not retain the originally preferred review split.
- **Invariants:**
  - `procgroup.Check` refuses `pgid <= 1`, own PGID, and parent PGID (`ErrRefused`) with zero signals sent.
  - `proctest.Signal` and `proctest.SignalOwned` refuse `pid <= 1`, `os.Getpid()`, `os.Getppid()`, and any unowned PID with zero signals sent.
  - `TestNoDirectGroupKillOutsideHelper` stays the test name in `tools/tillr/procgroup`, preserving all existing `read_tests` declarations in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) without churn.
  - `tools/tillr-drain` edits touch only existing `*_test.go` files, preserving `TestArchitecture` (the standing package-layout guard test in `tools/tillr-drain`).
  - Both commits run `just format` (after `git add`) and `just pack-sync` so [`yolo-packs/tillr`](../../yolo-packs/tillr/) stays synced.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and existing `procgroup`/`proctest` contracts on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RK1"></a>`D-RK1` | **Keep the static check in `tools/tillr/procgroup` (`TestNoDirectGroupKillOutsideHelper`) using a Go AST scanner (`go/parser` + `go/ast`).** | Extending the single-line regex, or adding a separate `repo-gate` subcommand in `tools/gate/`. | Designer (from filed request), 2026-12-08 | `tools/gate/go-test-edges.json` already wires `TestNoDirectGroupKillOutsideHelper` to read all 16 Go module directories under `tools/` so `go-affected` (the gate's change-impact selector in [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/)) triggers it on any Go change under `tools/`; AST inspection catches `unix.Kill`, import aliases, and multiline calls without regex false positives. |
| <a id="D-RK2"></a>`D-RK2` | **Forbid all negative/zero-PID `syscall.Kill`/`unix.Kill` calls in every `.go` and `*_test.go` file outside `procgroup`/`proctest`, and forbid all non-self, non-zero-signal `Kill` calls in `*_test.go` while permitting `os.Getpid()` self-crash and positive-PID `Kill(pid, 0)` liveness probes.** | Blanket ban on all `syscall.Kill`/`unix.Kill` calls (breaking self-crash tests, liveness probes, and production single-PID signaling), or banning only negative/zero PIDs (leaving namespaced test PIDs unguarded). | Designer (from filed request), 2026-12-08 | Directly implements the request's scope without breaking legitimate self-crash tests, non-destructive liveness probes, or production single-PID signaling, while still preventing unguarded namespaced PID kills in tests. |
| <a id="D-RK3"></a>`D-RK3` | **Add `proctest.SignalOwned(reported int, sig syscall.Signal) error` parallel to `proctest.IsAlive`.** | Threading `testing.TB` through every test helper function that signals a child process. | Designer (from filed request), 2026-12-08 | Lets test helper functions without `testing.TB` route signals through `proctest.Resolve` ownership checks without invasive signature churn, matching `proctest.IsAlive`. |
| <a id="D-RK4"></a>`D-RK4` | **Migrate all 17 offending `*_test.go` files under `tools/` to `procgroup` / `proctest` (using `Setpgid: true` + `procgroup` for env-scrubbed reparented orphans) and leave standalone `tests/observatory_dev_test.go` out of scope.** | Adding a `go.mod` under `tests/` or duplicating `procgroup` guards inside `tests/observatory_dev_test.go`. | Designer (from filed request), 2026-12-08 | Every Go module under `tools/` already depends on `github.com/mschulkind-oss/tillr`; `tests/` sits outside the request's `tools/` scope with no `go.mod`. |
| <a id="D-RK5"></a>`D-RK5` | **Deliver the helper/scanner and call-site migrations in a trunk-green rollout, with full test scanning enabled only after the forbidden calls are migrated.** The preferred plan used two slices (`rk1`, `rk2`), but `97f4e5b9` delivered the equivalent atomic transition in one verified commit. | Activating `*_test.go` scanning before migrating the forbidden test calls, or splitting the work in a way that leaves an intermediate red trunk. | Designer (from filed request), 2026-12-08; rollout reconciled 2026-12-22 | The atomic landed commit kept trunk green, synchronized the pack mirror, and preserved all intended invariants without an intermediate scanner-bypass state. |
