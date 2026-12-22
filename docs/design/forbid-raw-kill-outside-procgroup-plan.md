---
title: "Forbid raw syscall.Kill and unix.Kill outside procgroup and proctest - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - forbid-raw-kill-outside-procgroup.md
summary: "Built on main in 97f4e5b9 and verified at 3537bed9b836829a43a22f16795490721fc858ee: the proctest helper, Go AST raw-kill scanner, forbidden call-site migrations, test enforcement, and pack mirror updates are complete with zero open-question waits or remaining build work."
---

# Forbid raw `syscall.Kill` and `unix.Kill` outside `procgroup` and `proctest` - implementation plan

**Design:** [`forbid-raw-kill-outside-procgroup.md`](./forbid-raw-kill-outside-procgroup.md)
**Tree verified at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

All decisions ([`D-RK1`](./forbid-raw-kill-outside-procgroup.md#D-RK1)–[`D-RK5`](./forbid-raw-kill-outside-procgroup.md#D-RK5)) are designer's decisions (synthesized from the filed request and existing `procgroup`/`proctest` contracts), which the owner may overturn. Commit `97f4e5b9` delivered the intended `rk1` and `rk2` outcomes atomically; the scanner enforces the policy across production and test files, the forbidden call sites are migrated, and no build tasks remain. Both documents are `stage: BUILT`.

## Landed ground truth on HEAD (`3537bed9b836829a43a22f16795490721fc858ee`)

- **`tools/tillr/procgroup/procgroup_test.go`** defines `TestNoDirectGroupKillOutsideHelper`, which invokes `ScanRawKills` over production and `*_test.go` files under `tools/`; [`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go) provides the Go AST policy check and synthetic fixtures in [`tools/tillr/procgroup/scan_test.go`](../../tools/tillr/procgroup/scan_test.go) cover aliases, multiline and parenthesized forms, permitted calls, and forbidden calls.
- **`tools/tillr/proctest/proctest.go`** exposes `SignalOwned(reported int, sig syscall.Signal) error`; `Signal`, `Kill`, `Alive`, and `IsAlive` preserve the existing `testing.TB` and test-helper API surface on top of the ownership checks.
- **`tools/gate/go-test-edges.json`** already declares `read_tests` for `github.com/mschulkind-oss/tillr/procgroup` (`TestNoDirectGroupKillOutsideHelper`) across all 16 Go module directories under `tools/`.
- **Module dependencies:** `tools/tillr-drain`, `tools/tillr-gate`, `tools/tillr-land`, `tools/tillr-run`, and `tools/tillr-watch` already `require` and `replace github.com/mschulkind-oss/tillr => ../tillr` in their `go.mod` files.
- **Original 17 offending `*_test.go` files are migrated:** the process-group and ownership-sensitive calls listed below now use `procgroup` or `proctest`; the remaining raw test calls allowed by the policy are self-crash `os.Getpid()` calls or zero-signal liveness probes. On 2026-12-22, `go -C tools/tillr test -timeout 60s ./procgroup -run '^(TestNoDirectGroupKillOutsideHelper|TestScanRawKillSourceFlagsForbiddenCalls|TestScanRawKillSourceAllowsPermittedCalls|TestScanRawKillSourceFailsOnParseError|TestScanRawKillsWalksTreeAndSkipsExemptPackages)$'` passed, proving the tree scan and scanner fixtures on this base.
  - Original process-group (`-pgid` / `-cmd.Process.Pid`) sites: `tools/tillr-drain/drain/base_replay_orphan_test.go`, `tools/tillr-drain/drain/killed_worktree_add_test.go`, `tools/tillr-drain/drain/loop_test.go`, `tools/tillr-gate/shards/single_compile_test.go`, `tools/tillr-land/idempotent_test.go`, `tools/tillr-run/run/children_test.go`, `tools/tillr-run/run/lane_shims_rules_test.go`, `tools/tillr-run/run/settled_monitor_test.go`, `tools/tillr-run/status_interrupted_test.go`, `tools/tillr/scenario/landing_lifecycle_test.go`.
  - Original unguarded single-PID test sites: `tools/tillr-drain/drain/base_replay_orphan_test.go`, `tools/tillr-drain/drain/lane_children_test.go`, `tools/tillr-drain/drain/restart_live_test.go`, `tools/tillr-drain/drain/surviving_processes_test.go`, `tools/tillr-drain/internal/procguard/surviving_processes_test.go`, `tools/tillr-run/pi_settled_exit_test.go`, `tools/tillr-run/pihelper/stop_at_gap_test.go`, `tools/tillr-run/status_interrupted_test.go`, `tools/tillr-watch/git_process_cli_test.go`.
- **Pack mirror and rollout are complete:** the implementation and synchronized `yolo-packs/tillr/` tree landed in `97f4e5b9`.

## Map and traps

- **Preserve `TestNoDirectGroupKillOutsideHelper` name:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) binds all 16 `tools/*` read edges to this exact test name; keeping it avoids edge-file drift.
- **Env-scrubbed / custom-`Env` reparented orphans:** The completed rollout handles `lane_children_test.go`, `surviving_processes_test.go`, and `internal/procguard/surviving_processes_test.go` by setting `Setpgid: true` on the launcher and cleaning up its process group through `procgroup`, rather than relying on `proctest.Owned` for children whose environment cannot carry `TILLR_PROCTEST_OWNER`.
- **`tools/tillr-drain` architecture rules (`TestArchitecture`):** The completed rollout changed only existing `*_test.go` files in `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/procguard/`; it added no non-test `.go` file in `tools/tillr-drain/drain/` and preserved `TestArchitecture`.
- **AST edge cases:** The scanner unwraps `*ast.ParenExpr` around PID and signal expressions, detects `"syscall"` and `"golang.org/x/sys/unix"` aliases (ignoring `_` and `.`), classifies zero-valued signals as liveness probes, and permits the `os.Getpid()` self-crash form.
- **Formatting and pack mirror:** The atomic implementation ran formatting and pack synchronization and included the matching [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

The tasks below are completed rollout history, not pending build instructions. Both planned slices landed atomically in `97f4e5b9`.

### Task rk1: Completed `proctest.SignalOwned` and the Go AST raw-kill scanner in `tools/tillr/procgroup`

Commit `97f4e5b9` added `SignalOwned(reported int, sig syscall.Signal) error` in [`tools/tillr/proctest/proctest.go`](../../tools/tillr/proctest/proctest.go), with `Signal` delegating to it and ownership tests in [`tools/tillr/proctest/proctest_test.go`](../../tools/tillr/proctest/proctest_test.go). It added the scanner in [`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go); synthetic fixtures in [`tools/tillr/procgroup/scan_test.go`](../../tools/tillr/procgroup/scan_test.go) cover aliases, multiline and parenthesized forms, permitted calls, and forbidden calls. [`TestNoDirectGroupKillOutsideHelper`](../../tools/tillr/procgroup/procgroup_test.go) uses that scanner. The intended production-only intermediate step from the original two-slice plan was not needed because the migration landed in the same commit.

- **Seat:** `build` (completed)
- **Workflow:** `planned-build@v1` (completed as an atomic rollout)
- **Creates:** [`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go) and [`tools/tillr/procgroup/scan_test.go`](../../tools/tillr/procgroup/scan_test.go)
- **After:** completed in `97f4e5b9`
- **Waits on questions:** none
- **Verify:** completed by the implementation commit and the recorded candidate-tree pass of `TestNoDirectGroupKillOutsideHelper`; the helper and scanner package checks pass on the verified tree.
- **Criteria:**
  - **c1:** Completed: [`tools/tillr/proctest/proctest.go`](../../tools/tillr/proctest/proctest.go) exports `SignalOwned` and shares it with `Signal`; [`tools/tillr/proctest/proctest_test.go`](../../tools/tillr/proctest/proctest_test.go) covers unsafe and unowned PIDs.
  - **c2:** Completed: [`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go) implements the Go AST policy for `syscall.Kill` and `unix.Kill`, including aliases and parenthesized/multiline arguments.
  - **c3:** Completed: scanner fixtures in [`tools/tillr/procgroup/scan_test.go`](../../tools/tillr/procgroup/scan_test.go) cover forbidden and permitted calls, and [`procgroup` refusal tests](../../tools/tillr/procgroup/procgroup_test.go) remain in place.

### Task rk2: Completed migration of offending test files and full `*_test.go` scanning

Commit `97f4e5b9` migrated the original 17 offending `*_test.go` files under `tools/` to `procgroup` and `proctest`, used `Setpgid: true` for the env-scrubbed reparented-orphan cases, and enabled production-and-test scanning in [`TestNoDirectGroupKillOutsideHelper`](../../tools/tillr/procgroup/procgroup_test.go). The synchronized pack mirror landed in the same commit, and `TestArchitecture` was preserved.

- **Seat:** `build` (completed)
- **Workflow:** `planned-build@v1` (completed atomically with `rk1`)
- **After:** `rk1` (completed in the same commit)
- **Waits on questions:** none
- **Verify:** completed on the candidate tree with the focused procgroup scanner check and the implementation commit's package checks.
- **Criteria:**
  - **c1:** Completed: the original raw negative-PID test calls are migrated to `procgroup.Kill` or `procgroup.Signal`.
  - **c2:** Completed: the original unguarded non-self positive-PID test calls are migrated to `proctest` ownership checks or guarded process-group cleanup.
  - **c3:** Completed: `TestNoDirectGroupKillOutsideHelper` scans production and `*_test.go` files under `tools/` and reports zero findings on the verified tree.
