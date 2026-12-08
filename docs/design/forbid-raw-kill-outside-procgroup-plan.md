---
title: "Forbid raw syscall.Kill and unix.Kill outside procgroup and proctest — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - forbid-raw-kill-outside-procgroup.md
summary: "Surveyed at commit 32b64aa36b7f: two trunk-green build slices (rk1 adding proctest.SignalOwned and the Go AST raw-kill scanner with unit tests; rk2 migrating all 17 offending *_test.go files under tools/ and enabling *_test.go enforcement in TestNoDirectGroupKillOutsideHelper), with zero open-question waits."
---

# Forbid raw `syscall.Kill` and `unix.Kill` outside `procgroup` and `proctest` — implementation plan

**Design:** [`forbid-raw-kill-outside-procgroup.md`](./forbid-raw-kill-outside-procgroup.md)
**Tree surveyed at:** `32b64aa36b7f` (2026-12-08)

All decisions ([`D-RK1`](./forbid-raw-kill-outside-procgroup.md#D-RK1)–[`D-RK5`](./forbid-raw-kill-outside-procgroup.md#D-RK5)) are designer's decisions (synthesized from the filed request and existing `procgroup`/`proctest` contracts), which the owner may overturn. Both tasks wait on zero open questions.

## Ground truth on HEAD (`32b64aa36b7f`)

- **`tools/tillr/procgroup/procgroup_test.go`** defines `TestNoDirectGroupKillOutsideHelper`, which currently skips `*_test.go` and uses a single-line regex (`syscall\.Kill\(\s*(-|0\s*,)`).
- **`tools/tillr/proctest/proctest.go`** exposes `Signal(t testing.TB, reported int, sig syscall.Signal) error`, `Kill(t testing.TB, reported int)`, `Alive`, and `IsAlive`, but has no `testing.TB`-free `SignalOwned`.
- **`tools/gate/go-test-edges.json`** already declares `read_tests` for `github.com/mschulkind-oss/tillr/procgroup` (`TestNoDirectGroupKillOutsideHelper`) across all 16 Go module directories under `tools/`.
- **Module dependencies:** `tools/tillr-drain`, `tools/tillr-gate`, `tools/tillr-land`, `tools/tillr-run`, and `tools/tillr-watch` already `require` and `replace github.com/mschulkind-oss/tillr => ../tillr` in their `go.mod` files.
- **17 offending `*_test.go` files under `tools/`** (`rg -n '\b(syscall|unix)\.Kill\b' tools/`):
  - Process-group (`-pgid` / `-cmd.Process.Pid`) kills: `tools/tillr-drain/drain/base_replay_orphan_test.go`, `tools/tillr-drain/drain/killed_worktree_add_test.go`, `tools/tillr-drain/drain/loop_test.go`, `tools/tillr-gate/shards/single_compile_test.go`, `tools/tillr-land/idempotent_test.go`, `tools/tillr-run/run/children_test.go`, `tools/tillr-run/run/lane_shims_rules_test.go`, `tools/tillr-run/run/settled_monitor_test.go`, `tools/tillr-run/status_interrupted_test.go`, `tools/tillr/scenario/landing_lifecycle_test.go`.
  - Unguarded single-PID test kills: `tools/tillr-drain/drain/base_replay_orphan_test.go`, `tools/tillr-drain/drain/lane_children_test.go`, `tools/tillr-drain/drain/restart_live_test.go`, `tools/tillr-drain/drain/surviving_processes_test.go`, `tools/tillr-drain/internal/procguard/surviving_processes_test.go`, `tools/tillr-run/pi_settled_exit_test.go`, `tools/tillr-run/pihelper/stop_at_gap_test.go`, `tools/tillr-run/status_interrupted_test.go`, `tools/tillr-watch/git_process_cli_test.go`.

## Map and traps

- **Preserve `TestNoDirectGroupKillOutsideHelper` name:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) binds all 16 `tools/*` read edges to this exact test name; keeping it avoids edge-file drift.
- **Env-scrubbed / custom-`Env` reparented orphans:** In `tools/tillr-drain/drain/lane_children_test.go`, `tools/tillr-drain/drain/surviving_processes_test.go`, and `tools/tillr-drain/internal/procguard/surviving_processes_test.go`, the test spawns a backgrounded child with `Env = []string{}` (or custom `Env` omitting `TILLR_PROCTEST_OWNER`) via `cmd.Output()`, reparenting the child to PID 1. `proctest.Owned` returns `false` for those processes, so `proctest.Signal` would silently no-op and leak the child. Set `cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}` on the launcher `exec.Cmd` and signal `procgroup.Signal(cmd.Process.Pid, ...)` / `procgroup.Kill(cmd.Process.Pid)` (passing `cmd.Process.Pid`, which is the spawned process group's PGID — not the inner child's PID).
- **`tools/tillr-drain` architecture rules (`TestArchitecture`):** `rk2` only edits existing `*_test.go` files in `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/procguard/` — never add a new non-test `.go` file in `tools/tillr-drain/drain/`. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` on `rk2`.
- **AST edge cases:** Unwrap `*ast.ParenExpr` around PID and signal expressions; detect both `"syscall"` and `"golang.org/x/sys/unix"` import aliases (ignoring `_` and `.`); treat `syscall.Signal(0)` / `unix.Signal(0)` / `0` as liveness probe `0`; treat `os.Getpid()` (using `"os"` import aliases) as allowed self-crash.
- **Formatting and pack mirror:** Both slices touch `tools/tillr*`, so run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task rk1: Add `proctest.SignalOwned` and the Go AST raw-kill scanner in `tools/tillr/procgroup`

Add `SignalOwned(reported int, sig syscall.Signal) error` in [`tools/tillr/proctest/proctest.go`](../../tools/tillr/proctest/proctest.go) (with `Signal` delegating to it) and unit tests in [`tools/tillr/proctest/proctest_test.go`](../../tools/tillr/proctest/proctest_test.go) ([Section 3.1](./forbid-raw-kill-outside-procgroup.md#31-testingtb-free-helper-in-toolstillrproctest-d-rk3), [`D-RK3`](./forbid-raw-kill-outside-procgroup.md#D-RK3)). Implement the Go AST raw-kill scanner in `tools/tillr/procgroup/scan.go` covering `syscall.Kill` and `unix.Kill` per the forbidden/permitted table ([Section 2](./forbid-raw-kill-outside-procgroup.md#2-static-check-policy-and-ast-scanner), [`D-RK1`](./forbid-raw-kill-outside-procgroup.md#D-RK1), [`D-RK2`](./forbid-raw-kill-outside-procgroup.md#D-RK2)), wire `TestNoDirectGroupKillOutsideHelper` to use it on non-test files (keeping trunk green ahead of `rk2`), and add unit tests in [`tools/tillr/procgroup/procgroup_test.go`](../../tools/tillr/procgroup/procgroup_test.go) verifying both `procgroup` refusal and the AST scanner's rejection/acceptance rules on synthetic fixtures ([Section 4](./forbid-raw-kill-outside-procgroup.md#4-verification-invariants-and-rollout-d-rk5), [`D-RK5`](./forbid-raw-kill-outside-procgroup.md#D-RK5)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **Creates:** `tools/tillr/procgroup/scan.go`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./procgroup ./proctest && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr/proctest/proctest.go`](../../tools/tillr/proctest/proctest.go) exports `SignalOwned(reported int, sig syscall.Signal) error` (shared with `Signal`), and [`tools/tillr/proctest/proctest_test.go`](../../tools/tillr/proctest/proctest_test.go) verifies that `SignalOwned` refuses `pid <= 1`, `os.Getpid()`, `os.Getppid()`, and unowned PIDs without signaling them.
  - **c2:** `tools/tillr/procgroup/scan.go` implements a Go AST scanner (`go/parser` + `go/ast`) that flags negative/zero-PID `syscall.Kill` and `unix.Kill` calls (including import aliases and parenthesized/multiline calls) in all Go files outside `tools/tillr/procgroup` and `tools/tillr/proctest`, and flags non-self, non-zero-signal `Kill` calls in `*_test.go` while permitting `os.Getpid()` self-crash and positive-PID `Kill(pid, 0)` liveness probes.
  - **c3:** [`tools/tillr/procgroup/procgroup_test.go`](../../tools/tillr/procgroup/procgroup_test.go) has unit tests verifying both `procgroup` refusal of unsafe PGIDs (`<= 1`, own, parent) and the AST scanner rejecting raw negative-PID `syscall.Kill`/`unix.Kill`, zero-PID kills, and unguarded test kills while accepting allowed forms; `TestNoDirectGroupKillOutsideHelper`, `just format`, and `just pack-sync` pass.

### Task rk2: Migrate all 17 offending test files under `tools/` to `procgroup`/`proctest` and enable `*_test.go` scanning

Migrate all 17 offending `*_test.go` files under `tools/` (`tools/tillr-drain`, `tools/tillr-gate`, `tools/tillr-land`, `tools/tillr-run`, `tools/tillr-watch`, and `tools/tillr/scenario`) from raw `syscall.Kill(-..., ...)` and unguarded positive-PID `syscall.Kill(pid, ...)` calls to `procgroup.Kill`/`procgroup.Signal` and `proctest.Kill`/`proctest.Signal`/`proctest.SignalOwned` (using `Setpgid: true` and `procgroup` on `cmd.Process.Pid` for env-scrubbed reparented orphans per [Section 3.2](./forbid-raw-kill-outside-procgroup.md#32-migrating-all-17-offending-test-files-under-tools-d-rk4), [`D-RK4`](./forbid-raw-kill-outside-procgroup.md#D-RK4)). Enable `*_test.go` scanning in `TestNoDirectGroupKillOutsideHelper` in [`tools/tillr/procgroup/procgroup_test.go`](../../tools/tillr/procgroup/procgroup_test.go) so any future raw negative-PID or unguarded test `syscall.Kill`/`unix.Kill` anywhere under `tools/` fails the test ([Section 4](./forbid-raw-kill-outside-procgroup.md#4-verification-invariants-and-rollout-d-rk5), [`D-RK5`](./forbid-raw-kill-outside-procgroup.md#D-RK5)). Preserve `TestArchitecture` in `tools/tillr-drain`, and run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `rk1`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./procgroup -run '^TestNoDirectGroupKillOutsideHelper$' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s -run '^$' ./drain ./internal/procguard && go -C tools/tillr-gate test -timeout 60s -run '^$' ./shards && go -C tools/tillr-land test -timeout 60s -run '^$' . && go -C tools/tillr-run test -timeout 60s -run '^$' . ./run ./pihelper && go -C tools/tillr-watch test -timeout 60s -run '^$' . && go -C tools/tillr test -timeout 60s -run '^$' ./scenario && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** All raw negative-PID `syscall.Kill(-..., ...)` calls in `*_test.go` files under `tools/` (including `tools/tillr-gate/shards/single_compile_test.go` and `syscall.Kill(-pgid, 0)` in `tools/tillr-run/run/lane_shims_rules_test.go`) are migrated to `procgroup.Kill` / `procgroup.Signal`.
  - **c2:** All unguarded non-self positive-PID `syscall.Kill(pid, sig)` calls (with non-zero signal) in `*_test.go` files under `tools/` are migrated to `proctest.Kill` / `proctest.Signal` / `proctest.SignalOwned` (or `Setpgid: true` + `procgroup.Signal`/`procgroup.Kill` on `cmd.Process.Pid` for env-scrubbed reparented orphans).
  - **c3:** `TestNoDirectGroupKillOutsideHelper` scans both production `*.go` and `*_test.go` files under `tools/` (excluding `tools/tillr/procgroup` and `tools/tillr/proctest`) and passes with zero findings; every modified test package compiles and targeted tests in each modified package, `TestArchitecture`, `just format`, and `just pack-sync` pass.
