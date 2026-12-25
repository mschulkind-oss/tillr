---
title: "One typed SubprocessEnvSpec builder closes tillr-drain environment leaks"
status: accepted
stage: DECIDED
stage-since: 2026-12-16
updated: 2026-12-25
tags:
  - tillr
  - subprocenv
  - drain
  - env
  - architecture
  - design
summary: "Defines the shared typed SubprocessEnvSpec builder and Go AST scanner in tools/tillr/subprocenv, classifies sensitive environment keys and production subprocess call sites across tools/tillr-drain, tools/tillr, tools/tillr-gate, and the ten remaining tools/tillr* modules, and specifies TestArchitecture enforcement."
depends-on:
  - ../reference/composable-audit-loops.md
  - drain-subpackages-and-parallel-tests.md
  - external-ticket-bridge.md
  - forbid-raw-kill-outside-procgroup.md
  - ../reference/tillr-lane-shims.md
  - ../reference/tillr-lane-env.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# One typed `SubprocessEnvSpec` builder closes `tillr-drain` environment leaks

**Status:** 2026-12-25. The shared builder and AST scanner package `tools/tillr/subprocenv`
landed in `89eb0982` and `tools/tillr-drain` migrated (`e873fa8f` through `84896ad5`); module
migrations across `tools/tillr`, `tools/tillr-gate`, and the ten remaining `tools/tillr*` modules
have not yet landed ([Section 1](#1-diagnosis)). The filed request records that the owner selected
Option A on brainstorm brief `brief-a6f8c6215c` (`shape:subprocess-env-leak`, 3 incidents).
Decisions [`D-SE1`](#D-SE1) through [`D-SE8`](#D-SE8) in the [Decision Ledger](#6-decision-ledger)
are designer's decisions synthesized from that request and standing repository contracts; the owner
may overturn any entry.

> **In short.** Hand-rolled `cmd.Env = append(os.Environ(), ...)` slices and unscrubbed external
> executable launches across `tools/tillr-drain`, `tools/tillr`, `tools/tillr-gate`, and the
> remaining `tools/tillr*` modules leak ambient environment variables (from the parent process
> `os.Environ()`), Git repository overrides,
> [lane-shim](../reference/tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)
> `PATH` and `BASH_ENV` hooks, and worker-run identity variables across process boundaries. Routing
> production subprocess environments through one fail-closed builder in `tools/tillr/subprocenv`
> and enforcing that boundary with an abstract syntax tree (AST) scanner in `TestArchitecture`
> prevents the failure class by construction.

**Why it matters.**
[Cluster 2 of Composable audit and meta-loops](../reference/composable-audit-loops.md#seeded-real-world-clusters-grounded-on-head-bdb35617-2026-12-05)
documents three production incidents (`pi-compact` dropping harness environment variables, triage
runs missing trace flags, and lane-shim `PATH` or sibling-binary leaks), motivating the owner's
Option A selection on `brief-a6f8c6215c`.

**The shape.** One Go standard-library-only leaf package (a package with no internal dependents
inside `tools/tillr/`) at `tools/tillr/subprocenv`, migration of production environment-building and
named external-executable call sites in `tools/tillr-drain/` ([`D-SE3`](#D-SE3)), `tools/tillr/`
([`D-SE6`](#D-SE6)), `tools/tillr-gate/` ([`D-SE8`](#D-SE8)), and the ten remaining follow-up
modules (`tools/tillr-bridge`, `tools/tillr-cli`, `tools/tillr-item`, `tools/tillr-land`,
`tools/tillr-loop`, `tools/tillr-roll`, `tools/tillr-store`, `tools/tillr-trace`,
`tools/tillr-view`, `tools/tillr-watch`, [`D-SE7`](#D-SE7)), a sixth check inside `TestArchitecture`
in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go), a new
`TestArchitecture` in `tools/tillr/architecture_test.go` (paired with
`tools/tillr/edge_inputs_test.go` reading `TILLR_GATE_EDGE_INPUTS`), a new `TestArchitecture` in
`tools/tillr-gate/architecture_test.go` (paired with existing
[`tools/tillr-gate/edge_inputs_test.go`](../../tools/tillr-gate/edge_inputs_test.go)), and
`TestArchitecture` enforcement in
[`tools/tillr-view/architecture_test.go`](../../tools/tillr-view/architecture_test.go) plus root
`architecture_test.go` files in the other nine follow-up modules.

**Cost.** Zero external dependencies, zero store schema changes, one `go.mod` edit in
[`tools/tillr-roll/go.mod`](../../tools/tillr-roll/go.mod) adding
`github.com/mschulkind-oss/tillr => ../tillr` (permitted by import conformance rule `RI-40` in
[`tools/tillr/conformance/contract_test.go`](../../tools/tillr/conformance/contract_test.go);
`tools/tillr-drain`, `tools/tillr-gate`, and the other nine follow-up modules already declare that
replacement), zero new non-test files inside `tools/tillr-drain/drain/` (preserving
`drainAllowlist`, the monotonic allowlist of permitted non-test filenames enforced by
`checkDrainFiles` in
[`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)), zero new
Linux Landlock (filesystem test-sandbox) entries for `tools/tillr-drain/` or `tools/tillr-view/` in
[`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) (which already declare
`TestArchitecture` read edges for `tools/tillr-drain/`, `tools/tillr/`, and `tools/tillr-view/`),
one new `"github.com/mschulkind-oss/tillr"` read edge in
[`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) for
`tools/tillr/architecture_test.go` (reading `TILLR_GATE_EDGE_INPUTS` to satisfy
`edgeParityFindings` in [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go)), adding
`"TestArchitecture"` to `read_tests["tools/tillr-gate/"]` under
`"github.com/mschulkind-oss/tillr-gate"` in
[`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and
`"tools/<mod>/": ["TestArchitecture"]` read edges added to existing root entries in
[`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) for the other nine
follow-up modules (all of which already read `TILLR_GATE_EDGE_INPUTS` in a root `*_test.go`).

**Start at [Section 2](#2-builder-package-and-api-d-se1)** for the builder contract.

**Needs your ruling:** None. Under
[Section 2.2a of Operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents),
the owner's Option A selection and standing repository contracts settle every behavioral boundary.

**Reads with:** [Composable audit and meta-loops](../reference/composable-audit-loops.md#41-bug-class-audit--owner-brainstorm-brief)
(Cluster 2 failure shape and `SubprocessEnvSpec` concept),
[Preventative shell shims and run boundaries](../reference/tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)
(lane-shim `PATH` and `BASH_ENV` hooks),
[Repository-declared lane environment variables](../reference/tillr-lane-env.md#3-key-denylist-and-violation-handling)
(`ValidateLaneEnvKey` for `[lanes.env]`),
[Sub-package boundaries and native `t.Parallel()` test isolation](./drain-subpackages-and-parallel-tests.md#22-strict-integer-layer-dag-and-d-gr47-dependency-direction)
(package-isolation rule `D-GR47` and internal layer directed acyclic graph), and
[Forbid raw `syscall.Kill` and `unix.Kill` outside `procgroup` and `proctest`](./forbid-raw-kill-outside-procgroup.md#2-static-check-policy-and-ast-scanner)
(AST scanner precedent `ScanRawKills` in [`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go)), and
[External ticket bridge](./external-ticket-bridge.md#3-the-clijson-adapter-contract-d-etb2)
(`D-ETB2` strict adapter environment allowlist in `tools/tillr-bridge/supervisor`).

---

## 1. Diagnosis

Measured on 2026-12-16 against the repository tree:

1. **Shared builder landed in `89eb0982`; module helpers not yet migrated.** Commit `89eb0982`
   landed [`tools/tillr/subprocenv/subprocenv.go`](../../tools/tillr/subprocenv/subprocenv.go),
   [`tools/tillr/subprocenv/scan.go`](../../tools/tillr/subprocenv/scan.go), and unit tests
   ([`subprocenv_test.go`](../../tools/tillr/subprocenv/subprocenv_test.go),
   [`scan_test.go`](../../tools/tillr/subprocenv/scan_test.go)). Existing helpers
   (`suiteSubprocessEnv` and `stripShimPATH` in
   [`tools/tillr-drain/internal/mechanic/suite.go`](../../tools/tillr-drain/internal/mechanic/suite.go),
   `ReplayChildEnv` and `AppendGitConfigEnv` in
   [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go),
   `BoundaryGitEnv` in
   [`tools/tillr-drain/internal/boundary/boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go)
   and [`tools/tillr-drain/fixer/fixer.go`](../../tools/tillr-drain/fixer/fixer.go), and
   `ProcessSteps` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go))
   duplicate key stripping, deduplication, and `PATH` cleanup locally.
2. **Exact production counts in `tools/tillr-drain/`.** Running
   `rg --files tools/tillr-drain -g '*.go' -g '!**/*_test.go' | wc -l` on 2026-12-16 yields **890**
   non-test Go files:
   - `rg -l '\.Env\s*=' tools/tillr-drain -g '*.go' -g '!**/*_test.go' | wc -l` returns **50** files.
     Two files assign only non-`exec.Cmd` struct fields:
     [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)
     assigns `l.cfg.PostLanding.Lanes.Env` (settings struct) and
     [`tools/tillr-drain/drain/remote_sync_landing.go`](../../tools/tillr-drain/drain/remote_sync_landing.go)
     assigns `trunk.Env` (`*land.Trunk` struct). The remaining **48** files contain `exec.Cmd.Env`
     assignments, including two boundary cases:
     [`tools/tillr-drain/drain/push_refused.go`](../../tools/tillr-drain/drain/push_refused.go)
     assigns both `trunk.Env` (`*land.Trunk`) and `mt.Env` (`*exec.Cmd`), and
     [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go)
     assigns `cmd.Env` on an `*exec.Cmd` returned by package-local helper `gitCommandContext`
     (in [`tools/tillr-drain/internal/lanepool/refs.go`](../../tools/tillr-drain/internal/lanepool/refs.go))
     without importing `"os/exec"` itself.
   - `rg -l 'os\.Environ\(' tools/tillr-drain -g '*.go' -g '!**/*_test.go' | wc -l` returns **32**
     files. Each builds a subprocess or `syscall.Exec` environment
     (`execWithNice` in
     [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go)
     passes `os.Environ()` to `syscall.Exec`).
   - Checking those 890 non-test Go files on 2026-12-16 for `exec.Command(` or `exec.CommandContext(`
     without a file-local `.Env =` assignment returns **67** files: **13** launch dynamic or
     configured external executables, probes, hooks, or sibling binaries, and **54** run fixed
     read-only `git`, `go`, `lsof`, or utility queries.
3. **Existing `TestArchitecture` coverage.** Running
   `rg -n "Environ|subprocenv" tools/tillr-drain/architecture_test.go` on 2026-12-16 returns empty
   output. `TestArchitecture` in
   [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) enforces
   five checks today:
   [package-isolation rule `D-GR47`](./drain-subpackages-and-parallel-tests.md#22-strict-integer-layer-dag-and-d-gr47-dependency-direction)
   (forbidding non-`drain` packages in `tools/tillr-drain` from importing `drain`),
   the [internal layer directed acyclic graph (DAG)](./drain-subpackages-and-parallel-tests.md#22-strict-integer-layer-dag-and-d-gr47-dependency-direction)
   declared in `doc.go`, `checkDrainFiles` (the monotonic `drainAllowlist` filename list, which may
   shrink but never gain entries, plus AST checks on `*_bridge.go` and `*_aliases.go` files),
   `checkLoopCeiling` (field and mutex ceilings on `drain.Loop`), and `checkDrainLeafParentBuilds`
   (leaf-to-parent build isolation). It has no subprocess-environment check.
4. **Pack-mirror verification recipe.** Running `rg -n '^pack-sync' .justfile` on 2026-12-16 lists
   `pack-sync` and `pack-sync-test` (which runs `go run -C tools/tillr ./cmd/pack-sync-check`
   against the pack mirror, the synchronized copy of `tillr` tools and documentation under
   `yolo-packs/tillr/`). There is no `pack-sync-check` recipe in [`.justfile`](../../.justfile).
5. **Exact production counts in `tools/tillr/`.** Running
   `rg --files tools/tillr -g '*.go' -g '!**/*_test.go' | wc -l` on 2026-12-16 yields **234**
   non-test Go files:
   - `rg -l '\.Env\s*=' tools/tillr -g '*.go' -g '!**/*_test.go' | wc -l` returns **17** files: one
     assigns a non-`exec.Cmd` struct field (`s.Lanes.Env = env` in
     [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), whose package has
     no `"os/exec"` import), and **16** assign `*exec.Cmd.Env` (zero `exec.Cmd{Env: ...}` composite
     literals).
   - **12** production files call `os.Environ()` (excluding
     [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go), where
     `os.Environ()` appears only in a doc comment), including
     [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go) (`runBuild`, which
     calls `goflags.TrimpathEnabledSlice(os.Environ())` without assigning `.Env =`) and
     [`tools/tillr/scenario/isolation_linux.go`](../../tools/tillr/scenario/isolation_linux.go)
     (`//go:build linux`, which calls `os.Environ()` for `syscall.Exec` inside `init` in addition to
     two `cmd.Env =` assignments). The union of production `os.Environ()` and `*exec.Cmd.Env` files
     in `tools/tillr/` is **17** files.
   - **19** non-test files invoke `exec.Command(` or `exec.CommandContext(` without a same-file
     `.Env =` assignment (including
     [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go), already counted
     above): **11** additional files launch sibling binaries, dynamic/configured commands, or
     `git`/`go` helpers sensitive to ambient `GIT_*`, `PATH`/shims, `GOFLAGS`, `TMPDIR`, or
     `TILLR_*`; **4** are standalone examples, testdata fixtures, or fake agent CLIs; and **3** run
     fixed read-only OS utilities (`ionice`, `lsof`, `ps`).
   - [`tools/tillr/goflags/goflags.go`](../../tools/tillr/goflags/goflags.go) imports only
     `"strings"` (running `rg -n 'os\.Environ|exec\.Command' tools/tillr/goflags` on 2026-12-16
     returns empty output), confirming that `tools/tillr/subprocenv` importing `tools/tillr/goflags`
     cannot introduce an import cycle.
   - Running `ls tools/tillr/*.go` and
     `rg -n '"github\.com/mschulkind-oss/tillr"' tools/gate/go-test-edges.json` on 2026-12-16 both
     return no matches, confirming `tools/tillr/` currently has no root `.go` or `*_test.go` file
     and no `"github.com/mschulkind-oss/tillr"` entry in
     [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json). Every key declared in
     [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) is checked by
     `edgeParityFindings` in [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go) (enforced by
     [`tools/gate/checks/go-edges.json`](../../tools/gate/checks/go-edges.json)), which refuses any
     manifest key whose package directory has no `*_test.go` file reading `TILLR_GATE_EDGE_INPUTS`.
6. **Exact production counts across the ten remaining `tools/tillr*` modules.** Running
   `ls -d tools/tillr*` on 2026-12-16 returns **14** directories (matching the 13 entries in
   [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json) plus
   `tools/tillr-loop`, with zero fifteenth `tools/tillr*` directory on disk): four core/sibling
   modules (`tools/tillr` under [`D-SE6`](#D-SE6), `tools/tillr-drain` under [`D-SE3`](#D-SE3),
   `tools/tillr-gate`, and `tools/tillr-run`) and ten follow-up modules totaling **343** non-test
   `.go` files (excluding `*_test.go` and `testdata/`):
   - **66** production `exec.Command` / `exec.CommandContext` sites across the ten modules:
     `tools/tillr-bridge` (`6`), `tools/tillr-cli` (`2`), `tools/tillr-item` (`16`),
     `tools/tillr-land` (`4`), `tools/tillr-loop` (`8`), `tools/tillr-roll` (`2`),
     `tools/tillr-store` (`2`), `tools/tillr-trace` (`4`), `tools/tillr-view` (`22`), and
     `tools/tillr-watch` (`0`).
   - **15** production files form the union of `os.Environ()` callers (**11** files) and
     `*exec.Cmd.Env` assignments (**11** files, with zero `exec.Cmd{Env: ...}` composite literals):
     [`tools/tillr-bridge/supervisor/supervisor.go`](../../tools/tillr-bridge/supervisor/supervisor.go),
     [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go),
     [`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go),
     [`tools/tillr-land/land/build_check.go`](../../tools/tillr-land/land/build_check.go),
     [`tools/tillr-land/land/one.go`](../../tools/tillr-land/land/one.go),
     [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go),
     [`tools/tillr-roll/roll/lifecycle.go`](../../tools/tillr-roll/roll/lifecycle.go),
     [`tools/tillr-roll/roll/prebuild.go`](../../tools/tillr-roll/roll/prebuild.go),
     [`tools/tillr-roll/roll/types.go`](../../tools/tillr-roll/roll/types.go),
     [`tools/tillr-store/inventory.go`](../../tools/tillr-store/inventory.go),
     [`tools/tillr-store/trials/writer.go`](../../tools/tillr-store/trials/writer.go),
     [`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go),
     [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go),
     [`tools/tillr-view/internal/heavymissgit/heavy_miss_git.go`](../../tools/tillr-view/internal/heavymissgit/heavy_miss_git.go),
     and [`tools/tillr-watch/wait.go`](../../tools/tillr-watch/wait.go).
   - **3** `syscall.Exec` process-image-replacement sites exist across the ten modules:
     `run` in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) (front-door dispatch to
     `tillr-<noun>`), `revisionCheck` in
     [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) (direct-stdio handover
     to sibling `tillr-gate`, falling back to `exec.Command` when stdio is redirected), and
     `reexecWait` in [`tools/tillr-watch/wait.go`](../../tools/tillr-watch/wait.go) (self-reexec on
     binary upgrade via `nextReexecEnv`). Each passes `os.Environ()` today.
   - **Existing `go.mod`, `TestArchitecture`, and gate-edge baseline:** Nine of the ten modules
     already declare `github.com/mschulkind-oss/tillr => ../tillr`; only
     [`tools/tillr-roll/go.mod`](../../tools/tillr-roll/go.mod) does not yet require
     `github.com/mschulkind-oss/tillr`, and rule `RI-40` (`Consumer: "*"`, `Provider: "tillr"`,
     `Kind: riImport`) in
     [`tools/tillr/conformance/contract_test.go`](../../tools/tillr/conformance/contract_test.go)
     already permits every `tillr-*` utility to import it. Only
     [`tools/tillr-view/architecture_test.go`](../../tools/tillr-view/architecture_test.go) defines
     `TestArchitecture` among the ten modules today. All ten modules already have root entries in
     [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and a root `*_test.go`
     file reading `TILLR_GATE_EDGE_INPUTS` (`edge_inputs_test.go` in nine modules and
     `contract_test.go` in `tools/tillr-roll/`).
7. **Exact production counts in `tools/tillr-gate/` (measured on 2026-12-22 at `4e713cee`):**
   Running `git ls-tree -r --name-only HEAD tools/tillr-gate/` filtered to `*.go` excluding
   `*_test.go` and `testdata/` yields **76** non-test Go files. Running
   `git grep -n -E '\.Env[[:space:]]*(=|,)|Env[[:space:]]*:|\.Environ[[:space:]]*\(' HEAD -- 'tools/tillr-gate/**/*.go' 'tools/tillr-gate/*.go' ':!*_test.go' ':!**/testdata/**'`
   over those 76 files on 2026-12-22 yields:
   - **21** files containing **46** `.Env =` assignments (all 46 target `*exec.Cmd.Env`, including
     three multi-assignments `cmd.Dir, cmd.Env = ...` in
     [`tools/tillr-gate/goenvmemory.go`](../../tools/tillr-gate/goenvmemory.go) and `gitBlob` in
     [`tools/tillr-gate/goaffected/commentonly.go`](../../tools/tillr-gate/goaffected/commentonly.go),
     added since `056cf0efa71a`; the same `git grep` returns zero non-`exec.Cmd` `.Env =`
     assignments and zero `exec.Cmd{Env: ...}` composite literals; three non-`exec.Cmd` `Env:`
     struct-literal fields in
     [`tools/tillr-gate/classify.go`](../../tools/tillr-gate/classify.go),
     [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go), and
     [`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go) are ignored by
     `ScanModule`).
   - **12** files containing **19** executable `os.Environ()` calls (plus one doc-comment mention
     in [`tools/tillr-gate/goaffected/env.go`](../../tools/tillr-gate/goaffected/env.go); the same
     `git grep` returns zero `cmd.Environ()` calls). Two of those calls feed `syscall.Exec`
     directly (`Exec` in
     [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)
     and `execToolDirect` in
     [`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go)).
   - **9** production files hold **14** sensitive implicit ambient-environment `git`/`go`
     `exec.Command` sites (including the conditional `verCmd` fallback in `warmTrimmedGoCache` in
     [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) and
     `acquireHeavyCheckSlot` in
     [`tools/tillr-gate/heavy_lock.go`](../../tools/tillr-gate/heavy_lock.go), added since
     `056cf0efa71a`).
   - **5** transparent pass-through files forward caller-constructed environments
     ([`tools/tillr-gate/goaffected/guard_linux.go`](../../tools/tillr-gate/goaffected/guard_linux.go),
     [`tools/tillr-gate/goaffected/guard_other.go`](../../tools/tillr-gate/goaffected/guard_other.go),
     [`tools/tillr-gate/shards/guard.go`](../../tools/tillr-gate/shards/guard.go),
     [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go),
     and [`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go)).
     [`tools/tillr-gate/watchdog.go`](../../tools/tillr-gate/watchdog.go) now delegates to
     `github.com/mschulkind-oss/tillr/stallwatch` (direct read on 2026-12-22 confirms no
     `exec.Command`, `os.Environ()`, or `.Env =` remains in that file).
   - **Existing `go.mod`, `TestArchitecture`, and gate-edge baseline:**
     [`tools/tillr-gate/go.mod`](../../tools/tillr-gate/go.mod) already declares
     `replace github.com/mschulkind-oss/tillr => ../tillr`; `tools/tillr-gate/` has no
     `architecture_test.go` yet (`ls tools/tillr-gate/*architecture*` returns no matches on
     2026-12-22); [`tools/tillr-gate/edge_inputs_test.go`](../../tools/tillr-gate/edge_inputs_test.go)
     already defines `TestEdgeInputs` reading `TILLR_GATE_EDGE_INPUTS`; and
     `"github.com/mschulkind-oss/tillr-gate"` in
     [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) already declares
     `"tools/tillr-gate/"` in `reads` with `read_tests["tools/tillr-gate/"]` containing only
     `"TestClassificationScanGoSites"`.

---

## 2. Builder package and API (`D-SE1`)

Introduce package `subprocenv` at `tools/tillr/subprocenv`
(`github.com/mschulkind-oss/tillr/subprocenv`). It depends only on the Go standard library and
`EnsureTrimpathSlice` in [`tools/tillr/goflags/goflags.go`](../../tools/tillr/goflags/goflags.go),
which applies Go's `-trimpath` build flag (removing local filesystem paths from compiled binaries).

**Terms:** `SubprocessEnvSpec` is the typed environment specification selected in
[Cluster 2 of Composable audit and meta-loops](../reference/composable-audit-loops.md#seeded-real-world-clusters-grounded-on-head-bdb35617-2026-12-05).
*Ambient environment* means the parent process environment returned by `os.Environ()`. *Lane shim*
means a confined executable wrapper injected via `PATH` and `BASH_ENV` under
[Preventative shell shims and run boundaries](../reference/tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them).
*Fail-closed hermetic base* (coined here) means a zero-value specification starts from an empty
environment and never calls `os.Environ()` implicitly.

### 2.1 Core types, degenerate inputs, and deterministic evaluation

```go
package subprocenv

type BaseMode string

const (
	// BaseHermetic starts from an empty slice and copies only InheritKeys
	// looked up from Base (when non-nil) or os.Environ() (when Base is nil).
	BaseHermetic BaseMode = "hermetic"

	// BaseHost starts from a copy of Base (when non-nil) or os.Environ()
	// (when Base is nil), then applies stripping, PATH edits, and overrides.
	BaseHost BaseMode = "host"
)

type SubprocessEnvSpec struct {
	Mode           BaseMode
	Base           []string
	InheritKeys    []string
	StripKeys      []string
	StripPrefixes  []string
	ScrubSensitive bool
	KeepKeys       []string
	StripShimPATH  bool
	PathPrepend    []string
	PathAppend     []string
	Set            map[string]string
	MergeRaw       []string
	GitConfig      [][2]string
	EnsureTrimpath bool
}
```

**Fail-closed zero-value and degenerate-input contract:**
- When `Mode == ""` and `Base == nil`, `Build()` runs in `BaseHermetic` mode and never reads
  `os.Environ()`.
- When `Mode == ""` and `Base != nil`, `Build()` starts from `Base`. A non-nil empty `[]string{}`
  stays empty and never falls back to `os.Environ()`.
- Callers that want ambient host inheritance opt in explicitly through `Mode: BaseHost` or one of
  the host-based constructors in [Section 2.2](#22-methods-concurrency-and-canonical-profile-constructors).
- Malformed entries in `Base` or `MergeRaw` lacking `"="` or having an empty key before `"="` are
  ignored.
- Empty strings in `PathPrepend`, `PathAppend`, `StripKeys`, `StripPrefixes`, or `WithGitCeiling`
  are ignored.
- If an existing `GIT_CONFIG_COUNT` in the snapshot is non-numeric or negative, `GitConfig` resets
  the starting index to `0` and overwrites `GIT_CONFIG_COUNT` with `len(GitConfig)`.

**Pure `Build() []string` pipeline (never mutates `Base` or any receiver field):**

1. **Snapshot:** Read source entries from `Base` when `Base != nil`, or from `os.Environ()` only
   when `Base == nil` and (`Mode == BaseHost` or `len(InheritKeys) > 0`). Deduplicate source
   entries keeping the last value for each key so child lookups cannot be shadowed by earlier
   duplicates (matching `withoutEnv` in
   [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)).
2. **Base selection:** `BaseHermetic` retains only keys named in `InheritKeys` (in declared order,
   omitting keys absent from the source snapshot). `BaseHost` starts from all deduplicated source
   entries.
3. **Stripping:** Remove keys matching `StripKeys`, `StripPrefixes`, or (when `ScrubSensitive` is
   true) `SensitiveKeys` and `SensitivePrefixes`. Exact keys listed in `KeepKeys` survive
   `StripPrefixes` and `ScrubSensitive`, while an explicit match in `StripKeys` still removes the
   key.
4. **Raw merges (`MergeRaw`):** Apply each `"KEY=VALUE"` entry in order (last value wins, replacing
   any prior entry for that key). This accepts `ProcessSteps.ChildEnv`, `heavy.GitEnv(ctx)` from
   [`tools/tillr/heavy/status.go`](../../tools/tillr/heavy/status.go), and `extra ...string`
   without leaving duplicate `KEY=` entries.
5. **Typed overrides (`Set`):** Apply `Set` in sorted key order, replacing any prior entry for each
   key.
6. **`PATH` edits:**
   - When `StripShimPATH` is true, split `PATH` with `filepath.SplitList`, drop any empty entry,
     any directory matching the snapshot's `TILLR_SHIM_BIN`, or any entry carrying a lane-shim or
     triage-guard directory marker (`/shims/bin` or `/triage-bin`, matching `isShimPathEntry` and
     `stripShimPATH` in
     [`tools/tillr-drain/internal/mechanic/suite.go`](../../tools/tillr-drain/internal/mechanic/suite.go)),
     and rejoin.
   - Prepend non-empty `PathPrepend` entries and append non-empty `PathAppend` entries,
     deduplicating exact directory strings while keeping first-occurrence precedence.
   - Emit `PATH=<joined>` only if `PATH` existed in the built environment or `PathPrepend` /
     `PathAppend` supplied at least one non-empty directory.
7. **Git config entries (`GitConfig`):** When non-empty, read any existing `GIT_CONFIG_COUNT`,
   append `GIT_CONFIG_KEY_<i>` and `GIT_CONFIG_VALUE_<i>` pairs, and write the updated
   `GIT_CONFIG_COUNT` (preserving prior entries, matching `AppendGitConfigEnv` in
   [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go)).
8. **Trimpath (`EnsureTrimpath`):** When true, run `goflags.EnsureTrimpathSlice`.

### 2.2 Methods, concurrency, and canonical profile constructors

**Pure vs. effectful split and single-writer rule:** `Build()` is pure whenever `Base != nil` and
allocates fresh output slices. `Apply(cmd *exec.Cmd)` is the sole effectful writer of
`exec.Cmd.Env` across migrated production code (`Apply(nil)` is a no-op; otherwise it
assigns `cmd.Env = s.Build()`). Because `SubprocessEnvSpec` is passed by value and every `With*`
helper clones modified slices and maps, concurrent goroutines may share one base spec and call
`With*`, `Build`, and `Apply` without locks or data races.

- `func (s SubprocessEnvSpec) Build() []string` returns the deduplicated `KEY=VALUE` slice.
- `func (s SubprocessEnvSpec) Apply(cmd *exec.Cmd)` assigns `cmd.Env = s.Build()`.
- Immutable fluent helpers: `WithSet(key, value string)`, `WithStrip(keys ...string)`,
  `WithMergeRaw(pairs ...string)`, `WithPathPrepend(dirs ...string)`, and
  `WithGitCeiling(dir string)` (sets `GIT_CEILING_DIRECTORIES=dir` when `dir != ""`).
- Six canonical constructors:
  1. `Hermetic(inheritKeys ...string)`: `Mode: BaseHermetic`, `InheritKeys: inheritKeys`.
  2. `FromHost()`: `Mode: BaseHost` over `os.Environ()`.
  3. `FromBase(base []string)`: `Mode: BaseHost`, `Base: base` (reads `os.Environ()` when
     `base == nil`; keeps a non-nil empty `[]string{}` empty).
  4. `Git(base []string, ceilingDir string)`: `FromBase(base)` stripping `SensitiveGitKeys` and
     applying `WithGitCeiling(ceilingDir)`.
  5. `Tool(base []string)`: `FromBase(base)` with `StripShimPATH: true` and stripping
     `SensitiveShimKeys` plus `TILLR_SQLITE_TRACE`.
  6. `WorkerIsolated(base []string)`: `Tool(base)` additionally stripping `SensitiveWorkerKeys`.

**Rejected alternatives:** Adding environment builders to `tools/tillr/procgroup` or
`tools/tillr/settings` was rejected because those packages own OS process-group signals and
`.tillr.toml` decoding. Defaulting zero-value `SubprocessEnvSpec{}` to `os.Environ()` was rejected
because an empty struct would silently re-introduce ambient inheritance. Exposing an untyped
`ApplyRaw(cmd, []string)` helper was rejected because callers could bypass typed specs.

---

## 3. Sensitive keys and call-site classification (`D-SE2`, `D-SE3`, `D-SE6`, `D-SE7`, `D-SE8`)

### 3.1 Sensitive-key classes vs. `[lanes.env]` (`D-SE2`)

`ValidateLaneEnvKey` in [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go)
([Section 3 of Repository-declared lane environment variables](../reference/tillr-lane-env.md#3-key-denylist-and-violation-handling))
restricts what a repository's `.tillr.toml` may inject into confined lane workers. It does not
forbid `tillr-drain`'s own subprocesses from inheriting `PATH`, `HOME`, `TMPDIR`, or host
credentials needed by Git remotes, `tillr-run` agent backends, `pi-compact`, or external probes.

Package `subprocenv` defines three explicit sensitive-key slices (`SensitiveGitKeys`,
`SensitiveShimKeys`, `SensitiveWorkerKeys`, combined into `SensitiveKeys` when
`ScrubSensitive: true`):

| Class | Keys | Policy in `tools/tillr-drain` |
| :--- | :--- | :--- |
| **Ambient Git repo/index overrides** (`SensitiveGitKeys`) | `GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_COMMON_DIR` | Stripped by `subprocenv.Git(...)` (matching `StrippedOuterEnv` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)), then set explicitly via `Set` only where a call site targets a custom index (`GIT_INDEX_FILE`) or ceiling (`GIT_CEILING_DIRECTORIES`). |
| **Lane-shim and shell-startup hooks** (`SensitiveShimKeys`) | `BASH_ENV`, `ENV` (Portable Operating System Interface shell-startup hook denied by `ValidateLaneEnvKey`), `TILLR_SEAT_BASH_ENV`, `TILLR_PREV_SEAT_BASH_ENV`, `TILLR_PREV_BASH_ENV`, `TILLR_BASH_SHIM`, `TILLR_SHIM_BIN`, `TILLR_SHIM_DIR`, `TILLR_SHIM_CONFIG`, `TILLR_SHIM_LOG`, plus `/shims/bin` and `/triage-bin` directories in `PATH` | Stripped by `subprocenv.Tool(...)` and `WorkerIsolated(...)` (matching `InstallLaneShims` and `WireLaneShimEnv` in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go)) for sibling `tillr-*`, `go`, `pi-*`, mechanic suites, replays, hooks, and external probes so host tools never execute lane shims. |
| **Worker-run identity and trace handles** (`SensitiveWorkerKeys`) | `TILLR_RUN_ID`, `TILLR_RUN_EXEC_ID`, `TILLR_LANE_EXEC_ID`, `TILLR_ITEM_ID`, `TILLR_LANE_ID`, `TILLR_LOOP_STORE`, `TILLR_NODE_ID`, `TILLR_SQLITE_TRACE`, `BOARD_DRAIN_RUN`, `BOARD_DRAIN_SESSION`, `BOARD_DRAIN_BRIEF` | Stripped by `subprocenv.WorkerIsolated(...)` (matching `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), `suiteSubprocessEnv` in [`tools/tillr-drain/internal/mechanic/suite.go`](../../tools/tillr-drain/internal/mechanic/suite.go), and lane markers in [`tools/tillr-drain/internal/boundary/worktree_authority.go`](../../tools/tillr-drain/internal/boundary/worktree_authority.go)) for replays, mechanic suites, non-worker gate runs, and probes; explicitly set via `Set` only on calls that intentionally forward run or item identity ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/drain/designer_compaction.go`](../../tools/tillr-drain/drain/designer_compaction.go), [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go)). |
| **Toolchain, home, temp, and credentials** | Non-shim `PATH`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`, `TILLR_PI_BUILDS_DIR`, the harness durable-scratch variable, `AWS_*`, `GITHUB_TOKEN`, `GH_TOKEN`, `COPILOT_*`, `*_API_KEY*`, `*_SECRET*`, `*_TOKEN*` | Inherited in `BaseHost` profiles so Git remotes, `pi-compact`, `tillr-run`, CI probes, and adapters keep working; overridden explicitly via `Set` where isolated scratch is required ([`tools/tillr-drain/internal/mechanic/suite.go`](../../tools/tillr-drain/internal/mechanic/suite.go), [`tools/tillr-drain/cmd/cache-test/main.go`](../../tools/tillr-drain/cmd/cache-test/main.go)); excluded automatically in `Hermetic(...)`. |

**Rejected alternative:** Applying `[lanes.env]`'s `ValidateLaneEnvKey` denylist to `tillr-drain`'s
own subprocesses was rejected because it strips `PATH`, `HOME`, `TMPDIR`, and credentials required
by host Git, Go, and agent backends.

### 3.2 Bounded `tools/tillr-drain/` migration matrix (`D-SE3`)

Production call sites in `tools/tillr-drain/` fall into three explicit sets:

1. **All production `exec.Cmd.Env` and `os.Environ()` files (mandatory migration):**
   Migrate all 32 `os.Environ()` files and all 48 `exec.Cmd.Env` files (including
   [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go),
   which assigns `cmd.Env` on a helper-returned `*exec.Cmd`,
   [`tools/tillr-drain/drain/push_refused.go`](../../tools/tillr-drain/drain/push_refused.go) for
   its `mt.Env` assignment while leaving its `*land.Trunk` `trunk.Env` field intact, and
   [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go),
   whose `syscall.Exec` call switches to `subprocenv.FromHost().Build()` and whose `ApplyHeavyToCmd`
   switches to `subprocenv.FromBase(cmd.Env).WithSet(...).Apply(cmd)`). Existing domain wrappers
   (`drain.ProcessSteps`, `boundary.BoundaryGitEnv`, `fixer.BoundaryGitEnv`,
   `gatespans.ReplayChildEnv`, `mechanic.suiteSubprocessEnv`, `lanepool.slotGitEnv`,
   `lanepool.SharedCacheEnv`, `ciwatch.mergeEnv`, `procguard.WithoutProcessEnv`) remain thin
   wrappers delegating assembly to `subprocenv.SubprocessEnvSpec`. Callers merging `[]string`
   slices from sibling modules (such as `heavy.GitEnv(ctx)`) pass them through `WithMergeRaw(...)`
   or `FromBase(...)` and finish with `.Apply(cmd)`.
   - **Legitimate overrides preserved verbatim:** Every intentional per-site override
     (`GIT_CEILING_DIRECTORIES`, `GIT_INDEX_FILE`, `GIT_OPTIONAL_LOCKS=0`,
     `GIT_TERMINAL_PROMPT=0`, `GIT_CONFIG_*`, `GIT_AUTHOR_*`, `GIT_COMMITTER_*`, `TILLR_*`
     run/item/repo/non-landing/span/fast-verdict/launcher/nice keys, `BOARD_DRAIN_*`,
     `PYTHONDONTWRITEBYTECODE=1`, `GOMAXPROCS=1`, `TMPDIR`, the harness durable-scratch variable in
     [`tools/tillr-drain/cmd/cache-test/main.go`](../../tools/tillr-drain/cmd/cache-test/main.go),
     `YOLO_NO_LAUNCH_FLAGS=1`, `LC_ALL=C`, shared cache variables in `lanepool.SharedCacheEnv`, and
     the `PATH` prepend in [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go))
     stays intact as typed `SubprocessEnvSpec` fields.
   - **Non-`exec.Cmd` struct assignments untouched:**
     [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)
     (`l.cfg.PostLanding.Lanes.Env`),
     [`tools/tillr-drain/drain/remote_sync_landing.go`](../../tools/tillr-drain/drain/remote_sync_landing.go)
     (`trunk.Env` on `*land.Trunk`), and the `trunk.Env` field assignment in
     [`tools/tillr-drain/drain/push_refused.go`](../../tools/tillr-drain/drain/push_refused.go)
     assign configuration or trunk fields rather than `exec.Cmd.Env` and need no migration.
2. **Named implicit ambient-environment external-executable, probe, hook, and sibling-binary files
   (mandatory migration, 13 files):**
   Each of these 13 production files runs a dynamic or configured command, probe, hook, or sibling
   binary without setting `.Env` today and must attach `subprocenv.Tool(nil).Apply(cmd)` (or
   `subprocenv.WorkerIsolated(nil).Apply(cmd)` for gates, checks, and probes) so lane shims and
   parent worker or SQLite-trace handles cannot leak across the boundary:
   - [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)
   - [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)
   - [`tools/tillr-drain/drain/trigger.go`](../../tools/tillr-drain/drain/trigger.go)
   - [`tools/tillr-drain/internal/checkloop/engine.go`](../../tools/tillr-drain/internal/checkloop/engine.go)
   - [`tools/tillr-drain/internal/conditionhold/probe.go`](../../tools/tillr-drain/internal/conditionhold/probe.go)
   - [`tools/tillr-drain/internal/docintake/candidate_check.go`](../../tools/tillr-drain/internal/docintake/candidate_check.go)
   - [`tools/tillr-drain/internal/escalation/hook.go`](../../tools/tillr-drain/internal/escalation/hook.go)
   - [`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go)
   - [`tools/tillr-drain/internal/liverun/runner.go`](../../tools/tillr-drain/internal/liverun/runner.go)
   - [`tools/tillr-drain/internal/policy/backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go)
   - [`tools/tillr-drain/internal/policy/quota_probe.go`](../../tools/tillr-drain/internal/policy/quota_probe.go)
   - [`tools/tillr-drain/internal/readfacetiming/sampler.go`](../../tools/tillr-drain/internal/readfacetiming/sampler.go)
   - [`tools/tillr-drain/internal/ticketbridge/bridge.go`](../../tools/tillr-drain/internal/ticketbridge/bridge.go)
3. **Explicitly out of scope for this item:**
   - All `*_test.go` files and test fixtures under `tools/tillr-drain/`.
   - The remaining 54 non-test files running fixed read-only `git`, `go`, `lsof`, or utility calls
     without `.Env =`.
   - Non-drain modules under `tools/tillr*` (owned by the parent request and sibling items).

**Rejected alternative:** Migrating all 54 remaining fixed read-only `git`/`lsof` files in this
commit was rejected because it doubles churn with no matching leak vector or AST rule.

### 3.3 Bounded `tools/tillr/` migration matrix (`D-SE6`)

Production call sites in `tools/tillr/` fall into three explicit sets:

1. **All 17 production `os.Environ()` and `*exec.Cmd.Env` files (mandatory migration):**
   Migrate every production `os.Environ()` call and `*exec.Cmd.Env` assignment in these 17 files
   onto `subprocenv.SubprocessEnvSpec`, preserving every legitimate override verbatim:
   - [`tools/tillr/bench/bench.go`](../../tools/tillr/bench/bench.go) (`gitEnv`, `git`),
   - [`tools/tillr/bench/benchfixture/benchfixture.go`](../../tools/tillr/bench/benchfixture/benchfixture.go)
     (`cleanEnv`, `run`),
   - [`tools/tillr/bench/dryrun.go`](../../tools/tillr/bench/dryrun.go) (`tillrGate`; `GateRequest`
     struct field `Env:` is not an `exec.Cmd` literal),
   - [`tools/tillr/fakes/workspace.go`](../../tools/tillr/fakes/workspace.go) (`bash` switches to
     `subprocenv.FromBase(w.Env).Apply(cmd)`, preserving exact nil-inherits-host vs. non-nil-custom
     `w.Env` semantics without stripping test-injected lane variables),
   - [`tools/tillr/gitidentity/precommit.go`](../../tools/tillr/gitidentity/precommit.go) (`runGit`),
   - [`tools/tillr/heavy/status.go`](../../tools/tillr/heavy/status.go) (`GitCommandContext` uses
     `subprocenv.FromHost().WithMergeRaw(env...).Apply(cmd)` when `len(env) > 0`, deduplicating
     caller-supplied `WithGitEnv` overrides including custom `PATH`),
   - [`tools/tillr/installprefix/installprefix.go`](../../tools/tillr/installprefix/installprefix.go)
     (`buildEnv`, `build`),
   - [`tools/tillr/pack/git.go`](../../tools/tillr/pack/git.go) (`runGit` sets
     `GIT_TERMINAL_PROMPT=0` via `subprocenv.Git(nil, "").WithSet(...).Apply(cmd)`),
   - [`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go)
     (`ensureWebModules`, `buildWebDistIntoDesired`, and same-file Git calls such as
     `listLiveFiles`),
   - [`tools/tillr/scenario/isolation_linux.go`](../../tools/tillr/scenario/isolation_linux.go)
     (`//go:build linux`: `init` builds `syscall.Exec` env via
     `subprocenv.FromHost().WithStrip(netNSExecEnv).Build()`, `CanUseLoopbackNetNS` uses
     `subprocenv.Hermetic().WithSet(netNSProbeEnv, "1").Apply(cmd)`, and `WrapLoopbackNetNS` uses
     `subprocenv.FromBase(cmd.Env).WithSet(netNSExecEnv, "1").Apply(cmd)`),
   - [`tools/tillr/scenario/runner.go`](../../tools/tillr/scenario/runner.go) (`RunScenario`),
   - [`tools/tillr/scenario/world.go`](../../tools/tillr/scenario/world.go) (`SandboxEnv`,
     `runGitOut`, `runBinStdin`),
   - [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go) (`runBuild` constructs
     `spec := subprocenv.Tool(nil)`, checks `goflags.TrimpathEnabledSlice(spec.Build())`, and calls
     `spec.Apply(cmd)` on the `go build` command, eliminating both the raw `os.Environ()` call and
     the unscrubbed `go build` launch),
   - [`tools/tillr/tillrdocs/consumercontract.go`](../../tools/tillr/tillrdocs/consumercontract.go)
     (`ConsumerContractHelpErrors`),
   - [`tools/tillr/tillrdocs/faces.go`](../../tools/tillr/tillrdocs/faces.go) (`GoBuildEnv`,
     `scrubHelpEnv`, `BuildModule`, `FacesHelpError`),
   - [`tools/tillr/watch/git.go`](../../tools/tillr/watch/git.go) (`gitOutputWith` routes the 18
     repository-local Git overrides currently stripped by `gitProjectionEnv` through
     `subprocenv.Git(nil, "").WithStrip(...).Apply(cmd)` instead of assigning
     `cmd.Env = gitProjectionEnv(cmd.Environ())`), and
   - [`tools/tillr/watch/lint_charter.go`](../../tools/tillr/watch/lint_charter.go)
     (`runHookDescribe` uses `subprocenv.Tool(nil).WithSet("TILLR_HOOK_CALL", "1").Apply(cmd)`).
   - **Non-`exec.Cmd` assignments untouched:**
     [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)
     (`s.Lanes.Env = env`) assigns a TOML configuration field in a package with no `"os/exec"` import,
     and [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go) mentions
     `os.Environ()` only in a doc comment; neither needs migration.
2. **Named implicit ambient-environment files in `tools/tillr/` (mandatory migration, 11 files):**
   Each of these 11 production files runs a sibling binary, dynamic/configured command, or `git`/`go`
   helper without setting `.Env` today and must attach a typed `subprocenv` profile:
   - [`tools/tillr/bench/freeze.go`](../../tools/tillr/bench/freeze.go) (`extractReport` ->
     `tillr-run`: `subprocenv.Tool(nil).Apply(cmd)`),
   - [`tools/tillr/bench/replay.go`](../../tools/tillr/bench/replay.go) (`StageReplayRoot` ->
     configured sibling, default `tillr-store`: `subprocenv.Tool(nil).Apply(cmd)`),
   - [`tools/tillr/cmd/capture-backend-fixture/main.go`](../../tools/tillr/cmd/capture-backend-fixture/main.go)
     (`run` -> `go test`, `captureLive` -> dynamic backend CLI: `subprocenv.Tool(nil).Apply(cmd)`,
     preserving host credentials while stripping lane shims),
   - [`tools/tillr/loops/deepdive.go`](../../tools/tillr/loops/deepdive.go) (`defaultCommandRunner`
     -> configured/dynamic command: `subprocenv.Tool(nil).Apply(cmd)`),
   - [`tools/tillr/packdocs/packdocs.go`](../../tools/tillr/packdocs/packdocs.go) (`runGit` ->
     `git`: `subprocenv.Git(nil, "").Apply(cmd)`),
   - [`tools/tillr/packsync/packsync.go`](../../tools/tillr/packsync/packsync.go) (7 `git` helpers
     -> `subprocenv.Git(nil, "").Apply(cmd)`; `CaseDocsDeclaration` invoking `tools/gate/repo-gate`
     -> `subprocenv.WorkerIsolated(nil).Apply(cmd)`),
   - [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) (`runGit` -> `git`:
     `subprocenv.Git(nil, "").Apply(cmd)`),
   - [`tools/tillr/setupcheck/charter.go`](../../tools/tillr/setupcheck/charter.go)
     (`CheckWorkflowGitTracked` -> `git ls-files`: `subprocenv.Git(nil, "").Apply(cmd)`),
   - [`tools/tillr/tillrdocs/rolling.go`](../../tools/tillr/tillrdocs/rolling.go)
     (`CheckRollingEnabled` -> `git ls-files`: `subprocenv.Git(nil, "").Apply(cmd)`),
   - [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)
     (`CheckDesignerSessionSelectionDocumented` invoking scratch-built `tillr-run` ->
     `subprocenv.WorkerIsolated(nil).Apply(cmd)`; `findRepoRoot` ->
     `subprocenv.Git(nil, "").Apply(cmd)`), and
   - [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) (`RunIndexCommand` ->
     configured/dynamic command, default `uvx vantage-check`: `subprocenv.Tool(nil).Apply(cmd)`).
3. **Explicitly kept clean / out of scope in `tools/tillr/`:**
   - `tools/tillr/subprocenv/` itself (the shared builder and scanner package).
   - All `*_test.go` files under `tools/tillr/`.
   - Four standalone example, testdata fixture, and fake-CLI files intentionally kept clean:
     [`tools/tillr/examples/recorded-verdict/hook.go`](../../tools/tillr/examples/recorded-verdict/hook.go)
     (`//go:build ignore` standalone stdlib-only consumer example),
     [`tools/tillr/scenario/testdata/pair-check/main.go`](../../tools/tillr/scenario/testdata/pair-check/main.go)
     (under `testdata/`, already skipped by `ScanModule`), and
     [`tools/tillr/fakes/cli_claude.go`](../../tools/tillr/fakes/cli_claude.go) /
     [`tools/tillr/fakes/cli_pi.go`](../../tools/tillr/fakes/cli_pi.go) (fake backend CLIs executed
     inside simulated test-lane environments, which must preserve test-configured `BASH_ENV`, lane
     shims, and `TILLR_*` variables). None of these four files call `os.Environ()` or assign
     `cmd.Env =`, so `ScanModule` passes them without special exemptions.
   - Three fixed read-only OS utility queries without `.Env =` or `os.Environ()`:
     [`tools/tillr/procgroup/priority.go`](../../tools/tillr/procgroup/priority.go) (`ionice`),
     [`tools/tillr/store/holders_darwin.go`](../../tools/tillr/store/holders_darwin.go)
     (`//go:build darwin`, `lsof`), and
     [`tools/tillr/watch/process_source.go`](../../tools/tillr/watch/process_source.go) (`ps`).

**Rejected alternatives:** Scrubbing `BASH_ENV` or `TILLR_*` inside `fakes/cli_claude.go` or
`fakes/cli_pi.go` was rejected because fake backend CLIs must execute hooks and Git commands inside
the test harness's simulated lane environment. Importing `tools/tillr/subprocenv` from
`examples/recorded-verdict/hook.go` was rejected because the `//go:build ignore` example demonstrates
a zero-dependency external consumer hook.

### 3.4 Bounded migration matrix for the ten remaining `tools/tillr*` modules (`D-SE7`)

This follow-up item covers the ten named modules (`66` production `exec.Command` /
`exec.CommandContext` sites, `15` production `os.Environ()` / `*exec.Cmd.Env` files, and `3`
`syscall.Exec` image-replacement sites on 2026-12-16) using the shared `tools/tillr/subprocenv`
contract settled in [`D-SE1`](#D-SE1), [`D-SE2`](#D-SE2), and [`D-SE4`](#D-SE4):

| Module | Prod `exec.Command*` sites | Migration contract (`D-SE1` profiles and preserved overrides) |
| :--- | :---: | :--- |
| `tools/tillr-bridge` | 6 | [`supervisor/supervisor.go`](../../tools/tillr-bridge/supervisor/supervisor.go) (`BuildEnv`, `RunUnary`, `RunWatch`): preserve [`D-ETB2`](./external-ticket-bridge.md#3-the-clijson-adapter-contract-d-etb2) strict credential isolation and injectable `Config.LookupEnv` (defaulting to `os.LookupEnv`) by resolving the union of `safeBaseEnvVars` (`PATH`, `HOME`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ`, `USER`, `LOGNAME`, `TERM`) and `envRefs` through `lookup` into a non-nil `base` slice, then building via `subprocenv.SubprocessEnvSpec{Mode: subprocenv.BaseHermetic, Base: base, InheritKeys: keys, StripShimPATH: true}` (so `Build()` stays pure, honors injected `LookupEnv` without reading `os.Environ()`, omits absent keys, and strips lane-shim `PATH` entries) and applying via `.Apply(cmd)` in `RunUnary` and `RunWatch`. [`originwatch/originwatch.go`](../../tools/tillr-bridge/originwatch/originwatch.go) (`defaultCommandRunner` invoking `gh`, `Stream` invoking configured external watchers) and [`adapters/flapboard/main.go`](../../tools/tillr-bridge/adapters/flapboard/main.go) (`invoke`, `watch`): attach `subprocenv.Tool(nil).Apply(cmd)` (preserving host or adapter-forwarded credentials while stripping lane shims and `TILLR_SQLITE_TRACE`). |
| `tools/tillr-cli` | 2 | [`doctor.go`](../../tools/tillr-cli/doctor.go) (`doctorRolledBinaryCheck`, `doctorRolledBinaryRevision`): attach `subprocenv.Git(nil, "").Apply(cmd)` for the `git` query and `subprocenv.Tool(nil).Apply(cmd)` for the sibling binary check. [`main.go`](../../tools/tillr-cli/main.go) (`run`): switch `syscall.Exec(..., os.Environ())` to `subprocenv.FromHost().Build()`, preserving exact front-door process-image-replacement semantics while satisfying `ScanModule`'s `raw-os-environ` rule with zero exemptions. |
| `tools/tillr-item` | 16 | Migrate all 16 `git` subprocess sites across [`docshare/docshare.go`](../../tools/tillr-item/docshare/docshare.go) (`TrackedPathsForDirs`, 3 sites), [`item/dependency_notices.go`](../../tools/tillr-item/item/dependency_notices.go) (`gitLSTreeBlobs`, `IsSubstantiveGitBlobDiff`, 4 sites), [`item/reconcile.go`](../../tools/tillr-item/item/reconcile.go) (`Reconcile`, 1 site), [`item/sync_charter.go`](../../tools/tillr-item/item/sync_charter.go) (`syncCharter`, 2 sites), [`item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`noChangeSettled`, 1 site), [`item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) (`gitHasHead`, `gitHeadHasPath`, `gitShowHead`, 3 sites), [`item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) (`isTrackedFile`, 1 site), and [`internal/cli/judge.go`](../../tools/tillr-item/internal/cli/judge.go) (`judgeGitObject`, 1 site) onto `subprocenv.Git(nil, "").Apply(cmd)`. [`internal/cli/inprocess.go`](../../tools/tillr-item/internal/cli/inprocess.go) (`RunInProcessWithIO`) mutates process env in-process via `os.LookupEnv`/`os.Setenv`/`os.Unsetenv` (no subprocess or `os.Environ()`) and stays untouched. |
| `tools/tillr-land` | 4 | [`land/trunk.go`](../../tools/tillr-land/land/trunk.go) (`gitEnv`, `gitEnvWith`, `runGitStdin`): route `gitEnv` through `subprocenv.Git(nil, "").Build()`, `gitEnvWith(extra)` through `subprocenv.Git(nil, "").WithMergeRaw(extra...).Build()`, and `runGitStdin` through `subprocenv.Git(nil, "").WithMergeRaw(t.Env...).WithMergeRaw(extraEnv...).Apply(cmd)` (leaving the `Trunk.Env` struct field intact). [`land/build_check.go`](../../tools/tillr-land/land/build_check.go): `extract` (`git archive`) uses `subprocenv.Git(nil, "").Apply(cmd)`; `goIn` (`go`) uses `subprocenv.Tool(nil).WithStrip(subprocenv.SensitiveGitKeys...).WithSet("GOFLAGS", "-mod=readonly").WithSet("GOWORK", "off").Apply(cmd)`. [`land/one.go`](../../tools/tillr-land/land/one.go) (`judge`): invokes the configured gate via `subprocenv.Tool(nil).WithStrip(subprocenv.SensitiveGitKeys...).Apply(cmd)`. |
| `tools/tillr-loop` | 8 | [`loop/loop.go`](../../tools/tillr-loop/loop/loop.go): migrate `gitCmd` and `adapterBuildName` (`git`) to `subprocenv.Git(nil, "").Apply(cmd)`, `itemBuildName` (`go version -m`) to `subprocenv.Tool(nil).Apply(cmd)`, and `composeVerdict` (2 sites), `execute` (classify), `invoke`, and the non-direct-stdio `exec.Command` branch of `revisionCheck` (sibling `tillr-gate`) to `subprocenv.Tool(nil)` (with `invoke` applying `Step.Env` entries such as `TILLR_GO_VERDICTS_OUT` and `TILLR_GO_VERDICTS_PRIOR_RUN` via `WithSet`) `.Apply(cmd)`. Switch the direct-stdio `syscall.Exec(execPath, argv, os.Environ())` branch in `revisionCheck` to `subprocenv.FromHost().Build()`, preserving image-replacement semantics while satisfying `raw-os-environ`. |
| `tools/tillr-roll` | 2 | Add `github.com/mschulkind-oss/tillr v0.0.0` and `replace github.com/mschulkind-oss/tillr => ../tillr` to [`tools/tillr-roll/go.mod`](../../tools/tillr-roll/go.mod). [`roll/lifecycle.go`](../../tools/tillr-roll/roll/lifecycle.go) (`newRollSession`): build `baseEnv` via `subprocenv.Tool(nil).WithStrip("TILLR_SQLITE_TRACE", "TILLR_ROLL_VERIFICATION").Build()` and `buildEnv` via `subprocenv.FromBase(baseEnv).WithSet("CGO_ENABLED", "0").Build()` (keeping [`roll/web.go`](../../tools/tillr-roll/roll/web.go) `ensureWebDist`'s `NODE_DISABLE_COMPILE_CACHE=1` override over `buildEnv`). [`roll/prebuild.go`](../../tools/tillr-roll/roll/prebuild.go) (`PrebuildLaunchers`): build `env` via `subprocenv.Tool(nil).WithSet("TILLR_SOURCE_ROOT", root).WithSet("TILLR_LAUNCHER_PREBUILD", "1").Build()`. [`roll/types.go`](../../tools/tillr-roll/roll/types.go) (`Run`): replace `if opts.Env != nil { cmd.Env = opts.Env }` with `subprocenv.FromBase(opts.Env).Apply(cmd)` when `opts.Env != nil` and `subprocenv.Tool(nil).Apply(cmd)` when `opts.Env == nil`. [`roll/roll.go`](../../tools/tillr-roll/roll/roll.go) (`defaultRestart`): attach `subprocenv.Tool(nil).Apply(cmd)`. |
| `tools/tillr-store` | 2 | [`inventory.go`](../../tools/tillr-store/inventory.go) (`inventoryRefs`): replace the raw `os.Environ()` loop and `cmd.Env =` appends with `subprocenv.Git(nil, "").WithStrip("GIT_NAMESPACE", "GIT_OPTIONAL_LOCKS").WithSet("GIT_OPTIONAL_LOCKS", "0").Apply(cmd)`. [`trials/writer.go`](../../tools/tillr-store/trials/writer.go) (`roleCommand`): replace `cmd.Env = append(os.Environ(), ...)` with `subprocenv.Tool(nil).WithSet(roleEnv, cfg.Role).WithSet(cfgEnv, string(raw)).Apply(cmd)`. |
| `tools/tillr-trace` | 4 | [`eval.go`](../../tools/tillr-trace/eval.go) (`evalGitEnv`, `gitOutWithConfig`, `replayTask`): snapshot `base := subprocenv.Tool(nil).Build()`, collect every key in `base` matching `strings.HasPrefix(strings.ToUpper(name), "GIT_")` (preserving `evalGitEnv`'s case-insensitive `GIT_` stripping without modifying `tools/tillr/subprocenv`, whose `StripPrefixes` field is case-sensitive), and build `subprocenv.FromBase(base).WithStrip(gitKeys...)` with `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_TEMPLATE_DIR=<template>`, `GIT_TERMINAL_PROMPT=0`, `GIT_AUTHOR_DATE=2000-01-01T00:00:00Z`, and `GIT_COMMITTER_DATE=2000-01-01T00:00:00Z` via `WithSet`; apply `subprocenv.FromBase(env).Apply(cmd)` in `gitOutWithConfig` and `replayTask`'s `git worktree` calls, and `subprocenv.FromBase(env).WithSet(...)` (or `.WithMergeRaw(...)`) for the 11 `EVAL_*` variables (`EVAL_TASK_ID`, `EVAL_SEAT`, `EVAL_CONFIG`, `EVAL_PROMPT_FILE`, `EVAL_WORKTREE`, `EVAL_METRICS_FILE`, `EVAL_MODEL`, `EVAL_PROVIDER`, `EVAL_EFFORT`, `EVAL_CONTEXT_DAG`, `EVAL_COMPACTION_MODE`) on `replayTask`'s agent shell `exec.CommandContext`. |
| `tools/tillr-view` | 22 | Migrate the 12 `git` sites across [`build.go`](../../tools/tillr-view/build.go) (`runGit`), [`disabled_tests.go`](../../tools/tillr-view/disabled_tests.go) (`loadDisabledListForView`, `readDisabledListedTimes`), [`hosted_ci.go`](../../tools/tillr-view/hosted_ci.go) (`hostedCIUnsettledCommits`), [`idea_tree.go`](../../tools/tillr-view/idea_tree.go) (`committedIdeaWords`), [`push_summary.go`](../../tools/tillr-view/push_summary.go) (`pushRefCommit`, `commitsAhead`), and [`internal/heavymissgit/heavy_miss_git.go`](../../tools/tillr-view/internal/heavymissgit/heavy_miss_git.go) (`heavyMissGit`) to `subprocenv.Git(nil, "").Apply(cmd)` - with `heavyMissGit` preserving its overrides via `.WithSet("GIT_NO_REPLACE_OBJECTS", "1").WithSet("GIT_NO_LAZY_FETCH", "1").WithSet("GIT_OPTIONAL_LOCKS", "0").Apply(cmd)` (`subprocenv.Git` already strips `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, and `GIT_ALTERNATE_OBJECT_DIRECTORIES`). Migrate the 10 sibling, relay, restart, and detail-hook sites across [`restart.go`](../../tools/tillr-view/restart.go) (`(*serving).watch`), [`serve.go`](../../tools/tillr-view/serve.go) (`(*server).itemDetailPayload`), [`serveidea.go`](../../tools/tillr-view/serveidea.go) (`ideaHandler`), [`serveplace.go`](../../tools/tillr-view/serveplace.go) (`placeHandler`), [`servequestionwait.go`](../../tools/tillr-view/servequestionwait.go) (`questionWaitHandler`), [`serveread.go`](../../tools/tillr-view/serveread.go) (`(*traceReader).exec`, `execSlow`, `execSlowAggregate`), [`servews.go`](../../tools/tillr-view/servews.go) (`(*server).startDetachedRelay`), and [`why.go`](../../tools/tillr-view/why.go) (`plannerWhyAt`) to `subprocenv.Tool(nil).Apply(cmd)` - with `serve.go`'s `itemDetailPayload` adding `.WithGitCeiling(filepath.Dir(absRoot))` when `declared.Parsed.Completes != "landing" && s.root != ""`. |
| `tools/tillr-watch` | 0 | Zero production `exec.Command*` sites. In [`wait.go`](../../tools/tillr-watch/wait.go) (`reexecWait`, `nextReexecEnv`), replace `os.Environ()` in `reexecWait` with `subprocenv.FromHost().Build()`, preserving exact self-reexec process-image-replacement semantics and `nextReexecEnv`'s `TILLR_WATCH_REEXEC_STATE` rapid-reexec cap while satisfying `ScanModule`'s `raw-os-environ` rule with zero exemptions. |

**Explicitly kept clean / out of scope for `D-SE7`:**
- All `*_test.go` files and `testdata/` fixtures across the ten named modules.
- Non-`exec.Cmd` struct fields (`land.Trunk.Env`, `loop.Step.Env`, `roll.RunOpts.Env`,
  `supervisor.Config.EnvRefs`, `supervisor.Config.LookupEnv`).
- The four core/sibling modules outside this follow-up scope: `tools/tillr` ([`D-SE6`](#D-SE6)),
  `tools/tillr-drain` ([`D-SE3`](#D-SE3)), `tools/tillr-gate`, and `tools/tillr-run` (owned by
  their own items). On 2026-12-16 (`ls -d tools/tillr*`), no fifteenth `tools/tillr*` directory
  exists.

**Rejected alternatives:** Adding a second incompatible builder or `Lookup` field to `D-SE1` solely
for `tools/tillr-bridge/supervisor` was rejected because resolving `lookup` into a non-nil `Base`
slice passed to `SubprocessEnvSpec{Mode: BaseHermetic, Base: base, InheritKeys: keys, StripShimPATH: true}`
preserves `D-ETB2` and injectable `LookupEnv` without changing `D-SE1`. Leaving raw `os.Environ()`
in the three `syscall.Exec` image-replacement sites (`tools/tillr-cli/main.go`,
`tools/tillr-loop/loop/loop.go`, `tools/tillr-watch/wait.go`) was rejected because `D-SE4`'s
`raw-os-environ` rule forbids production `os.Environ()` calls without file-level exemptions, and
`subprocenv.FromHost().Build()` keeps identical image-replacement behavior. Expanding this item into
`tools/tillr-gate` or `tools/tillr-run` was rejected because those core modules belong to separate
items and would make this follow-up unbounded.

### 3.5 Bounded `tools/tillr-gate/` migration matrix (`D-SE8`)

This follow-up item covers module `tools/tillr-gate` (`76` non-test Go files: `21` files with `46`
`*exec.Cmd.Env` assignments, `12` files with `19` executable `os.Environ()` calls, and `9` files
with `14` sensitive implicit ambient-environment `git`/`go` sites on 2026-12-22) reusing the landed
`tools/tillr/subprocenv` package (`89eb0982`, [`D-SE1`](#D-SE1), [`D-SE2`](#D-SE2),
[`D-SE4`](#D-SE4), [`D-SE5`](#D-SE5)):

1. **All 21 `*exec.Cmd.Env` files (46 assignments) and 12 `os.Environ()` files (19 calls)
   (mandatory migration):**
   - **Root package** (`change_gate.go`, `checkgroup.go`, `gate.go`, `goenvmemory.go`, `memory.go`,
     `run.go`, `tree_check.go`): route `checkEnvironment`, `supportsChangeScope`,
     `warmTrimmedGoCache`, `changeGateFace`, `inheritHeavyOwnership`, `runGateProgram`,
     `cachedGoEnv`, `goModuleIdentity` (splitting its three `cmd.Dir, cmd.Env = ...`
     multi-assignments into `cmd.Dir = ...` plus `.Apply(cmd)`), `treeFingerprint`,
     `runCheckWithOptions`, `checkEnvWithStripped`, and `runTreeCheck` through `subprocenv` specs.
     Preserve every domain rule verbatim: `checkEnvWithStripped` (`TILLR_SQLITE_TRACE` and
     `check.Drop` stripping, `privateCheckEnv`, non-live `isLiveCredentialEnv` stripping,
     `check.Env` overrides, pinned `GOCACHE`), `withCheckTmp` (`TMPDIR`/`GOTMPDIR`), optional
     `goBuildEvidenceEnv`/`goAffectedEvidenceEnv`/`checkProfileEnv` sidecar overrides,
     `inheritHeavyOwnership` heavy-check slot propagation, and `warmTrimmedGoCache`'s `GOTMPDIR`.
   - **`goaffected/`** (`commentonly.go`, `disabled.go`, `discovery.go`, `env.go`, `guard_linux.go`
     `RunGuardedCommandBounded`, `guard_other.go` `RunGuardedCommandBounded`, `parity.go`,
     `runner.go`, `verdicts.go`): migrate `gitBlob` (`commentonly.go`), `trunkTipList`,
     `listModulePackages`, `GitChangedPaths`, `BuildEnv` (starting from
     `subprocenv.Tool(nil).WithStrip(strippedOuterEnv...).Build()` so `SensitiveShimKeys` including
     `ENV` and `TILLR_SHIM_CONFIG`, `TILLR_SHIM_*`, shim `PATH`, `TILLR_SQLITE_TRACE`, and
     `strippedOuterEnv` are all stripped), `SharedCacheDir`, `GlobalGitConfig`,
     `WritePrivateGitconfig`, `RunGuardedCommandBounded` (`subprocenv.FromBase(env).Apply(proc)`),
     `loadRetiredDrainTests`, `hasDeletedOrMovedDrainTest`, `countDrainTestsAtRev`,
     `resolveGoToolchainEnv`, `compileGoAffectedTestBinary`, and `loadGoEnv` onto `subprocenv`,
     preserving `CGO_ENABLED=0`, `strippedOuterEnv`, `EnsureTrimpath`, `bypassGitShimEnv`, `uvx`
     `PATH` stripping, and private gitconfig semantics.
   - **`shards/`** (`cached.go`, `edges.go`, `env.go`, `guard.go` `startGuardedCommand`,
     `runner.go`): migrate `compileCachedTestBinary`, `RunCached`, `resolveShardsGoToolchainEnv`,
     `BuildEnv` (starting from `subprocenv.Tool(nil).WithStrip(StrippedOuterEnv...).Build()` so
     `SensitiveShimKeys` including `ENV` and `TILLR_SHIM_CONFIG`, `TILLR_SHIM_*`, shim `PATH`,
     `TILLR_SQLITE_TRACE`, and `StrippedOuterEnv` are all stripped), `listModulePackages`,
     `GlobalGitConfig`, `WritePrivateGitConfig`, `PrivateEnvironment`, `startGuardedCommand`
     (`subprocenv.FromBase(env).Apply(cmd)`), `startGuardedWithWait`, and `RunUncached` onto
     `subprocenv`, preserving `CGO_ENABLED=0`, `StrippedOuterEnv`, `EnsureTrimpath`,
     `BypassGitShimEnv`, `TILLR_LAUNCHER` removal, `userenv.Apply`,
     `pathenv.StripExecutableFromPath` (`uvx` stripping), and private gitconfig semantics.
   - **Image-replacement `syscall.Exec` sites** (zero scanner exemptions):
     - [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)
       (`Exec`): replace `mergeChildEnv(os.Environ(), p.ChildEnv)` with
       `mergeChildEnv(subprocenv.FromHost().Build(), p.ChildEnv)`, keeping `mergeChildEnv` (directly
       unit-tested in
       [`tools/tillr-gate/internal/landlock/landlock_test.go`](../../tools/tillr-gate/internal/landlock/landlock_test.go))
       and `syscall.Exec` forwarding intact while satisfying `ScanModule`'s `raw-os-environ` rule.
     - [`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go)
       (`execToolDirect`): replace `syscall.Exec(tool, args, os.Environ())` with
       `syscall.Exec(tool, args, subprocenv.FromHost().Build())`, preserving `-toolexec`
       image-replacement semantics while satisfying `ScanModule`'s `raw-os-environ` rule.
2. **All 9 production files holding 14 sensitive implicit ambient-environment `git`/`go` sites
   (mandatory migration):**
   Attach explicit `subprocenv` specs so ambient Git repository/index overrides
   (`SensitiveGitKeys`), lane-shim hooks (`SensitiveShimKeys`, including `ENV` and
   `TILLR_SHIM_CONFIG`, plus `TILLR_SHIM_*`), shim `PATH` entries, and `TILLR_SQLITE_TRACE` cannot
   leak implicitly (per [`D-SE2`](#D-SE2), `BaseHost` profiles intentionally inherit host `TMPDIR`
   and user `GIT_CONFIG_*`, and `FromBase` does not scrub its supplied base; scratch
   `TMPDIR`/`GOTMPDIR`, private gitconfig, and `StrippedOuterEnv` outer gate/drain handoff
   stripping come from `withCheckTmp`, `checkEnvWithStripped`, `BuildEnv`, `PrivateEnvironment`,
   and `WritePrivateGitconfig`):
   - **12 implicit `git` sites -> `subprocenv.Tool(nil).WithStrip(subprocenv.SensitiveGitKeys...).Apply(cmd)`:**
     - [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go) (`changeGitOutput`),
     - [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) (`goBuildNeeded`,
       `warmTrimmedGoCache` `git`, `changeGateFace` 2 `git` calls),
     - [`tools/tillr-gate/heavy_lock.go`](../../tools/tillr-gate/heavy_lock.go)
       (`acquireHeavyCheckSlot`),
     - [`tools/tillr-gate/internal/testverdicts/store.go`](../../tools/tillr-gate/internal/testverdicts/store.go)
       (`Open`),
     - [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) (`memoryGitOutput`),
     - [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)
       (`workerRepositoryModule`),
     - [`tools/tillr-gate/shards/suitegrant.go`](../../tools/tillr-gate/shards/suitegrant.go)
       (`editedTestCommands`), and
     - [`tools/tillr-gate/tree_check.go`](../../tools/tillr-gate/tree_check.go) (`runTreeCheck` 3
       `git` calls).
   - **2 implicit `go` sites:**
     - [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go)
       (`warmTrimmedGoCache` `verCmd`): unconditionally apply
       `subprocenv.Tool(nil).WithStrip(subprocenv.SensitiveGitKeys...)` (adding
       `.WithSet("GOTMPDIR", gotmp)` when `gotmp != ""`).
     - [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go) (`RunUncached`
       `go list`): apply `subprocenv.Tool(EnvMapToSlice(BuildEnv())).Apply(cmd)`. `shards.BuildEnv()`
       (starting from `subprocenv.Tool(nil).WithStrip(StrippedOuterEnv...).Build()`) strips
       `StrippedOuterEnv` (including `SensitiveGitKeys` and outer gate/drain handoff variables),
       sets `CGO_ENABLED=0`, ensures `-trimpath`, and calls `BypassGitShimEnv`, while wrapping with
       `subprocenv.Tool(...)` guarantees every `SensitiveShimKeys` entry (including `ENV` and
       `TILLR_SHIM_CONFIG`), `TILLR_SHIM_*`, `TILLR_SQLITE_TRACE`, and shim `PATH` entry is
       stripped at the call site as well.
3. **Explicitly kept clean / out of scope for `D-SE8`:**
   - All `*_test.go` files and `testdata/` fixtures under `tools/tillr-gate/`.
   - Non-`exec.Cmd` `Env:` struct-literal fields (`PlanCheck.Env` in `classify.go` and `plan.go`,
     `Check.Env` in `registry.go`).
   - Transparent inner pass-through `exec.Command` calls whose parent guard or Go toolchain process
     already runs with the caller-constructed environment and which neither call `os.Environ()` nor
     assign `.Env =` (so `ScanModule(".")` passes them with zero exemptions):
     `goaffected/guard_linux.go` (`InvocationGuardMain`), `goaffected/guard_other.go`
     (`InvocationGuardMain`), `shards/guard.go` (`GuardMain`), and `internal/linkcache/linkcache.go`
     (`Main` and `execToolDirect`'s fallback `exec.Command`).
     [`tools/tillr-gate/watchdog.go`](../../tools/tillr-gate/watchdog.go) delegates to
     `github.com/mschulkind-oss/tillr/stallwatch` and requires no change.
   - Other `tools/tillr*` modules and `tools/tillr/subprocenv/` itself (reused as landed in
     `89eb0982`).
4. **Package-scoped landing order for `D-SE8` (designer's decision, 2026-12-25; owner may
   overturn):**
   Deliver `tools/tillr-gate/` in four green-at-every-step slices so each package stays within
   single-pass build-seat budget and `TestArchitecture` activates only once zero module-wide
   `ScanModule(".")` findings remain:
   - **Three parallel package slices** (disjoint Go files, each adding targeted leak-prevention
     unit tests and running `just pack-sync` and `just pack-sync-test`):
     - `goaffected`: 9 production files (`14` `.Env =`, `4` `os.Environ()`, `18` `ScanModule`
       findings, `0` implicit-env sites).
     - `shards`: 6 production files (`10` `.Env =`, `7` `os.Environ()`, `17` `ScanModule` findings,
       `3` implicit-env sites).
     - `root`: 9 production files (`22` `.Env =`, `6` `os.Environ()`, `28` `ScanModule` findings,
       `10` implicit-env sites).
   - **Closing slice (`internal-and-arch`, following `goaffected`, `shards`, and `root`):**
     Migrates the 3 remaining `internal/` files (`internal/landlock/landlock_linux.go`,
     `internal/linkcache/linkcache.go`, and `internal/testverdicts/store.go` plus its unit test),
     adds `tools/tillr-gate/architecture_test.go` (`TestArchitecture` via
     `subprocenv.ScanModule(".")` with zero file-level exemptions), adds `"TestArchitecture"` to
     `read_tests["tools/tillr-gate/"]` under `"github.com/mschulkind-oss/tillr-gate"` in
     [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and verifies
     `tools/gate/repo-gate go-edges`, `go -C tools/tillr-gate test . -run ^TestArchitecture$`,
     `just pack-sync`, and `just pack-sync-test`.

**Rejected alternatives:** Writing a separate custom AST scanner with file-level allowlists in
`tools/tillr-gate/architecture_test.go` was rejected because `subprocenv.ScanModule(".")`
([`D-SE4`](#D-SE4)) already enforces the module-wide contract uniformly across `tools/tillr*` with
zero exemptions. Enabling `TestArchitecture` before all three package-migration slices land was
rejected for the same zero-exemption reason, and forcing all 65 `ScanModule` findings, 14
implicit-env sites, unit tests, and `TestArchitecture` into one monolithic build pass was rejected
because it exceeded build-seat budget. Leaving raw `os.Environ()` in
`internal/landlock/landlock_linux.go` or `internal/linkcache/linkcache.go` was rejected because
`raw-os-environ` forbids production `os.Environ()` calls without exemptions and
`subprocenv.FromHost().Build()` preserves image-replacement forwarding. Using plain
`subprocenv.FromBase(EnvMapToSlice(BuildEnv()))` without `subprocenv.Tool(...)` was rejected
because `StrippedOuterEnv` omits `ENV` and `TILLR_SHIM_CONFIG`. Omitting
`tools/gate/go-test-edges.json` from the item's scope was rejected because `TestArchitecture`
walks subdirectories under `tools/tillr-gate/` and requires a `"TestArchitecture"` entry in
`read_tests["tools/tillr-gate/"]` for Linux Landlock and `go-affected` parity.

---

## 4. Architecture test enforcement (`D-SE4`)

Expose a reusable Go AST scanner in `tools/tillr/subprocenv/scan.go`, modeled on
[`tools/tillr/procgroup/scan.go`](../../tools/tillr/procgroup/scan.go) using `go/parser` and
`go/ast` with `parser.SkipObjectResolution`:

```go
type Finding struct {
	Path        string
	Line        int
	Rule        string // "raw-os-environ" | "direct-cmd-env-assign" | "direct-cmd-env-literal"
	Snippet     string
	Replacement string
}

func ScanModule(moduleRoot string) ([]Finding, error)
```

### 4.1 Exact scanner rules

- **Walked files and failure behavior:** Walk every `*.go` file under `moduleRoot`, skipping
  `.git`, `node_modules`, `testdata`, `*_test.go`, and any path under `subprocenv/` (so the same
  scanner can guard `tools/tillr/` and sibling `tools/tillr*` modules later). Any filesystem read
  or Go parse error returns an error immediately and fails `TestArchitecture` loudly; files are
  never silently skipped.
- **Rule `raw-os-environ`:** Forbid every `alias.Environ()` call where `alias` is any non-blank
  import alias (including default `os`) for `"os"`. This catches both bare `os.Environ()` and
  `append(os.Environ(), ...)`.
- **Rule `direct-cmd-env-literal`:** In files importing `"os/exec"` under any non-blank alias
  `execAlias`, forbid any Go struct composite literal `execAlias.Cmd{..., Env: ...}` that sets
  `Env`.
- **Rule `direct-cmd-env-assign`:** Across every package directory that imports `"os/exec"` in at
  least one non-test file (catching helper-returned `*exec.Cmd` assignments such as
  [`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go)),
  forbid any `ast.AssignStmt` whose left-hand side contains a field-selector expression `<expr>.Env`
  targeting an `*exec.Cmd`:
  - Matched when `<expr>` is a direct `execAlias.Command(...)` or `execAlias.CommandContext(...)`
    call expression, or when `<expr>` is an `*ast.Ident` (such as `cmd.Env = ...` or `mt.Env = ...`)
    not bound in the enclosing function to a non-`exec.Cmd` type.
  - Permitted when `<expr>` is a nested field selector (such as `l.cfg.PostLanding.Lanes.Env`) or
    an identifier initialized in the enclosing function from a non-`exec.Cmd` composite literal,
    type declaration, or qualified call to another package (such as
    `trunk, err := land.OpenTrunk(root)` in
    [`tools/tillr-drain/drain/remote_sync_landing.go`](../../tools/tillr-drain/drain/remote_sync_landing.go)
    and [`tools/tillr-drain/drain/push_refused.go`](../../tools/tillr-drain/drain/push_refused.go),
    `req := run.Request{}`, or `spec := gateSpec{}`).
- **Wiring in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go):**
  Add a sixth check inside `TestArchitecture` calling `subprocenv.ScanModule(".")` and reporting
  each finding's path, line, rule, snippet, and replacement
  (`subprocenv.SubprocessEnvSpec.Apply(cmd)` or `.Build()`).
- **Wiring in `tools/tillr/architecture_test.go`, `tools/tillr/edge_inputs_test.go`, and
  [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) (`D-SE6`):**
  - Add `tools/tillr/architecture_test.go` (`package tillr_test`) containing `TestArchitecture`,
    which reads `_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")` and calls `subprocenv.ScanModule(".")`,
    reporting each finding's path, line, rule, snippet, and replacement.
  - Add sibling `tools/tillr/edge_inputs_test.go` (`package tillr_test`, matching
    [`tools/tillr-drain/edge_inputs_test.go`](../../tools/tillr-drain/edge_inputs_test.go))
    containing `TestEdgeInputs` calling `_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")`. Reading
    `TILLR_GATE_EDGE_INPUTS` satisfies `edgeParityFindings` in
    [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go) (enforced by fast gate check
    [`tools/gate/checks/go-edges.json`](../../tools/gate/checks/go-edges.json)) and ensures Go's
    test cache invalidates both full-package and targeted `-run ^TestArchitecture$` runs when edge
    inputs change.
  - Add `"github.com/mschulkind-oss/tillr"` to
    [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) with `"builds": []`,
    `"reads": ["tools/tillr/"]`, and `"read_tests": {"tools/tillr/": ["TestArchitecture"]}` so
    affected-test selection re-runs `TestArchitecture` on every `tools/tillr/` edit and Linux
    Landlock grants full module read access to `TestArchitecture`. Because `ScanModule` skips
    `subprocenv/`, `testdata/`, and `*_test.go`, and ignores non-`exec.Cmd` `.Env` assignments in
    packages without `"os/exec"` (covering `s.Lanes.Env = env` in
    [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)), no file-level
    exemption list is needed for `tools/tillr/`.
- **Wiring across the ten remaining `tools/tillr*` modules (`D-SE7`):**
  - Extend `TestArchitecture` in
    [`tools/tillr-view/architecture_test.go`](../../tools/tillr-view/architecture_test.go) to call
    `subprocenv.ScanModule(".")` alongside its existing leaf-isolation and parent-build checks.
  - Add root `architecture_test.go` (`func TestArchitecture(t *testing.T)`) calling
    `subprocenv.ScanModule(".")` in each of the other nine follow-up modules (`tools/tillr-bridge`,
    `tools/tillr-cli`, `tools/tillr-item`, `tools/tillr-land`, `tools/tillr-loop`,
    `tools/tillr-roll`, `tools/tillr-store`, `tools/tillr-trace`, `tools/tillr-watch`), reporting
    each finding's path, line, rule, snippet, and replacement.
  - Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json):
    `"github.com/mschulkind-oss/tillr-view"` already declares `"tools/tillr-view/"` in `reads` and
    `"tools/tillr-view/": ["TestArchitecture"]` in `read_tests`. For each of the other nine
    follow-up modules, add `"tools/<mod>/"` to its root entry's `reads` and
    `"tools/<mod>/": ["TestArchitecture"]` to `read_tests` so Linux Landlock grants subdirectory
    read access for multi-package modules (`tillr-bridge`, `tillr-item`, `tillr-land`, `tillr-loop`,
    `tillr-roll`, `tillr-store`, `tillr-watch`) and `go-affected` re-runs `TestArchitecture` on
    every production edit in all ten modules. Because all ten modules already have a root
    `*_test.go` reading `TILLR_GATE_EDGE_INPUTS`, `edgeParityFindings` in
    [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go) passes without adding new
    `edge_inputs_test.go` files. No file-level exemption list is needed for any of the ten modules.
- **Wiring in `tools/tillr-gate/architecture_test.go` and
  [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) (`D-SE8`):**
  - Add `tools/tillr-gate/architecture_test.go` (`package main_test`) containing `TestArchitecture`
    calling `subprocenv.ScanModule(".")` and reporting each finding's path, line, rule, snippet,
    and replacement, with zero file-level exemptions.
  - Add `"TestArchitecture"` to `read_tests["tools/tillr-gate/"]` under
    `"github.com/mschulkind-oss/tillr-gate"` in
    [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) (preserving
    `"TestClassificationScanGoSites"` and existing `reads` entries) so Linux Landlock grants full
    `tools/tillr-gate/` subdirectory read access and `go-affected` re-runs `TestArchitecture` on
    every production edit. Existing
    [`tools/tillr-gate/edge_inputs_test.go`](../../tools/tillr-gate/edge_inputs_test.go) already
    reads `TILLR_GATE_EDGE_INPUTS`, satisfying `edgeParityFindings` in
    [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go) without adding another edge-inputs
    test file.

**Rejected alternatives:** Regex scanning was rejected because import aliases and multi-line AST
nodes evade regexes. Scanning only files that directly import `"os/exec"` was rejected because
[`tools/tillr-drain/internal/lanepool/preserved.go`](../../tools/tillr-drain/internal/lanepool/preserved.go)
assigns `cmd.Env` on an `*exec.Cmd` returned by a same-package helper (`gitCommandContext` in
[`tools/tillr-drain/internal/lanepool/refs.go`](../../tools/tillr-drain/internal/lanepool/refs.go))
without importing `"os/exec"` itself. Banning every `.Env =` selector blindly was rejected because
[`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go),
[`tools/tillr-drain/drain/remote_sync_landing.go`](../../tools/tillr-drain/drain/remote_sync_landing.go),
and [`tools/tillr-drain/drain/push_refused.go`](../../tools/tillr-drain/drain/push_refused.go)
assign non-`exec.Cmd` struct fields (`Lanes.Env`, `trunk.Env`).

---

## 5. Verification, invariants, and what done looks like (`D-SE5`)

- **Shared builder reuse:** `tools/tillr/subprocenv` (builder, profile constructors, AST scanner,
  and unit tests per [`D-SE1`](#D-SE1) and [`D-SE4`](#D-SE4)) landed on trunk in commit `89eb0982`.
  Module migration items (`tools/tillr/`, `tools/tillr-drain/`, `tools/tillr-gate/` under
  [`D-SE8`](#D-SE8), and the ten remaining `tools/tillr*` modules under [`D-SE7`](#D-SE7)) reuse
  `tools/tillr/subprocenv` as landed without recreating it or adding unrequested API helpers.
- **Standing `drainAllowlist` invariant:** Add zero new non-test `.go` files under
  `tools/tillr-drain/drain/` because `checkDrainFiles` in
  [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) enforces
  the monotonic `drainAllowlist`. All shared builder and scanner code lives in
  `tools/tillr/subprocenv/`.
- **Required unit tests in `tools/tillr/subprocenv/`:**
  - Leak-prevention tests covering: fail-closed zero-value `SubprocessEnvSpec{}` (no `os.Environ()`
    inheritance); non-nil empty `Base: []string{}` staying empty; `Git` stripping `GIT_DIR`,
    `GIT_WORK_TREE`, and `GIT_INDEX_FILE` while setting `GIT_CEILING_DIRECTORIES`; `Tool` stripping
    `BASH_ENV`, `TILLR_SEAT_BASH_ENV`, `TILLR_PREV_SEAT_BASH_ENV`, `TILLR_PREV_BASH_ENV`,
    `TILLR_BASH_SHIM`, `TILLR_SHIM_*`, `TILLR_SQLITE_TRACE`, and `/shims/bin` or `/triage-bin`
    directories from `PATH` while keeping non-shim `PATH` entries and honoring
    `PathPrepend`/`PathAppend` precedence; `WorkerIsolated` stripping `TILLR_RUN_ID`,
    `TILLR_RUN_EXEC_ID`, `TILLR_LANE_EXEC_ID`, `TILLR_ITEM_ID`, `TILLR_LANE_ID`, `TILLR_NODE_ID`,
    `TILLR_LOOP_STORE`, and `BOARD_DRAIN_*`; `Set` and `MergeRaw` deduplication (last write wins,
    zero duplicate `KEY=` entries); `GitConfig` extending an existing `GIT_CONFIG_COUNT` and
    recovering from malformed counts; `EnsureTrimpath` preserving existing `GOFLAGS`; and
    immutability of `Base` and receiver fields across `With*`/`Build`.
  - AST scanner tests in `tools/tillr/subprocenv/scan_test.go` covering synthetic positive fixtures
    (raw `os.Environ()`, aliased `os` import, `append(os.Environ(), ...)`, `cmd.Env = ...` in a
    file importing `"os/exec"`, helper-returned `cmd.Env = ...` in a sibling file of an `"os/exec"`
    package, `&exec.Cmd{Env: ...}`) and negative controls (`*_test.go`, `subprocenv/` itself,
    nested `Lanes.Env = ...`, and `trunk, err := land.OpenTrunk(root); trunk.Env = ...`).
- **Observable done state:**
  - `go test ./subprocenv` passes in `tools/tillr/`.
  - For the `tools/tillr-drain/` item: `go test . -run TestArchitecture` passes in
    `tools/tillr-drain/` with the new `subprocenv.ScanModule` check enforced, targeted `go test`
    runs pass for modified `tools/tillr-drain` packages, and introducing a raw `os.Environ()` call
    or production `cmd.Env =` assignment anywhere in `tools/tillr-drain/` causes `TestArchitecture`
    to fail with the offending file, line, rule ID, source snippet, and `subprocenv` replacement.
  - For the `tools/tillr/` item: `go test .` passes in `tools/tillr/` (running both
    `TestArchitecture` with `subprocenv.ScanModule(".")` and `TestEdgeInputs` reading
    `TILLR_GATE_EDGE_INPUTS`), `"github.com/mschulkind-oss/tillr"` is declared in
    [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) with
    `read_tests["tools/tillr/"] = ["TestArchitecture"]`, `tools/gate/repo-gate go-edges` exits `0`,
    targeted `go test` runs pass for modified `tools/tillr/` packages, and introducing a raw
    `os.Environ()` call or production `cmd.Env =` assignment outside `tools/tillr/subprocenv/`
    causes `TestArchitecture` in `tools/tillr/` to fail with the offending file, line, rule ID,
    source snippet, and `subprocenv` replacement.
  - For the ten remaining `tools/tillr*` modules item ([`D-SE7`](#D-SE7)): `go -C tools/<mod> test . -run ^TestArchitecture$`
    and `go -C tools/<mod> test ./...` pass for all ten named modules (`tools/tillr-bridge`,
    `tools/tillr-cli`, `tools/tillr-item`, `tools/tillr-land`, `tools/tillr-loop`,
    `tools/tillr-roll`, `tools/tillr-store`, `tools/tillr-trace`, `tools/tillr-view`,
    `tools/tillr-watch`); `go -C tools/tillr test ./conformance` passes (confirming
    [`tools/tillr-roll/go.mod`](../../tools/tillr-roll/go.mod)'s new
    `github.com/mschulkind-oss/tillr` dependency satisfies `RI-40`);
    `"tools/<mod>/": ["TestArchitecture"]` is declared in `reads`/`read_tests` of
    [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) for all ten modules and
    `tools/gate/repo-gate go-edges` exits `0`; and introducing a raw `os.Environ()` call or
    production `cmd.Env =` assignment in any of the ten modules causes its `TestArchitecture` to
    fail with the offending file, line, rule ID, source snippet, and `subprocenv` replacement.
  - For the `tools/tillr-gate/` item ([`D-SE8`](#D-SE8)): `go -C tools/tillr-gate test . -run ^TestArchitecture$`
    passes using `subprocenv.ScanModule(".")` with zero exemptions; targeted unit tests in
    `tools/tillr-gate/` verify subprocess environment leak prevention across the migrated builders
    and call sites (`Tool(nil).WithStrip(SensitiveGitKeys...)` stripping `SensitiveGitKeys`,
    `SensitiveShimKeys` including `ENV` and `TILLR_SHIM_CONFIG`, `TILLR_SHIM_*`,
    `TILLR_SQLITE_TRACE`, and shim `PATH` entries; `BuildEnv()` and `checkEnvWithStripped`
    stripping `StrippedOuterEnv` and `TILLR_SQLITE_TRACE` outer gate/drain handoff variables, with
    `BuildEnv()` built on `subprocenv.Tool(nil)` so `ENV` and `TILLR_SHIM_CONFIG` are stripped too;
    and `withCheckTmp` / `PrivateEnvironment` isolating per-check `TMPDIR`/`GOTMPDIR` and private
    gitconfig while preserving legitimate overrides); targeted `go -C tools/tillr-gate test` checks
    pass for the modified packages (`./`, `./goaffected`, `./shards`, `./internal/landlock`,
    `./internal/linkcache`, `./internal/testverdicts`); `"TestArchitecture"` is declared in
    `read_tests["tools/tillr-gate/"]` under `"github.com/mschulkind-oss/tillr-gate"` in
    [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and
    `tools/gate/repo-gate go-edges` exits `0`; and introducing a raw `os.Environ()` call or
    production `cmd.Env =` assignment in `tools/tillr-gate/` causes `TestArchitecture` to fail with
    the offending file, line, rule ID, source snippet, and `subprocenv` replacement.
  - `just format` (after `git add`), `just pack-sync`, and `just pack-sync-test` all exit `0`.

**Rejected alternative:** Blocking this item on an unlanded sibling `tools/tillr*` item was
rejected because defining and provisioning `tools/tillr/subprocenv` on demand keeps this module
self-contained while guaranteeing API convergence across modules.

---

## 6. Decision Ledger

All entries below are designer's decisions synthesized on 2026-12-16, 2026-12-22, and 2026-12-25
from the filed request carrying the owner's Option A selection on `brief-a6f8c6215c` and existing
`tools/tillr*` module contracts. They are not owner rulings; the owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SE1"></a>`D-SE1` | **Create Go standard-library-only `tools/tillr/subprocenv` with fail-closed `SubprocessEnvSpec` (zero value is `BaseHermetic`), pure deduplicated `Build()`, single-writer `Apply(cmd)`, immutable `With*` helpers, and six profile constructors (`Hermetic`, `FromHost`, `FromBase`, `Git`, `Tool`, `WorkerIsolated`).** | Adding environment builders to `tools/tillr/procgroup` or `tools/tillr/settings`, defaulting zero-value `SubprocessEnvSpec{}` to `os.Environ()`, or exposing an untyped `ApplyRaw(cmd, []string)`. | Designer (from filed request), 2026-12-16 | Keeps `procgroup` and `settings` focused, avoids external deps, prevents silent ambient environment inheritance, and matches every existing `tools/tillr-drain/` wrapper. |
| <a id="D-SE2"></a>`D-SE2` | **Define three sensitive-key classes (`SensitiveGitKeys`, `SensitiveShimKeys`, `SensitiveWorkerKeys`) distinct from `[lanes.env]`'s `ValidateLaneEnvKey`, inheriting toolchain, home, temp, and credential variables in `BaseHost` profiles and excluding them in `Hermetic`.** | Applying `[lanes.env]`'s `ValidateLaneEnvKey` denylist (which forbids `PATH`, `HOME`, `TMPDIR`, and credentials) to `tillr-drain`'s own subprocesses. | Designer (from filed request), 2026-12-16 | Host `git`, `go`, `pi-compact`, `tillr-run`, and external probes require `PATH`, `HOME`, and credentials; [Cluster 2](../reference/composable-audit-loops.md#seeded-real-world-clusters-grounded-on-head-bdb35617-2026-12-05) leaks come from Git repository overrides, lane shims, and worker identity or trace handles. |
| <a id="D-SE3"></a>`D-SE3` | **Scope the `tools/tillr-drain/` migration to (1) all 32 `os.Environ()` files and 48 `exec.Cmd.Env` files (including `tools/tillr-drain/internal/lanepool/preserved.go` and `mt.Env` in `tools/tillr-drain/drain/push_refused.go`), plus (2) the 13 named implicit ambient-environment external-executable, probe, hook, and sibling-binary files; preserve legitimate overrides and leave `*_test.go`, non-`exec.Cmd` struct assignments (`tools/tillr-drain/drain/settings_reload.go`, `tools/tillr-drain/drain/remote_sync_landing.go`, and `trunk.Env` in `tools/tillr-drain/drain/push_refused.go`), the 54 fixed read-only `git`/`go`/`lsof` files, and non-drain `tools/tillr*` modules untouched.** | Rewriting all 54 fixed read-only `git`/`lsof` files in one commit, or expanding this deferred follow-up across every `tools/tillr*` module. | Designer (from filed request), 2026-12-16 | Bounds the follow-up cleanly to `tools/tillr-drain/` and closes every ad-hoc environment builder and sensitive external launch without unbounded churn. |
| <a id="D-SE4"></a>`D-SE4` | **Enforce in `tools/tillr-drain/architecture_test.go` (`TestArchitecture`) via a reusable `go/parser` + `go/ast` scanner `subprocenv.ScanModule` forbidding production `os.Environ()`, `exec.Cmd{Env: ...}`, and package-scoped `exec.Cmd.Env = ...` outside `tools/tillr/subprocenv/` while exempting `*_test.go` and non-`exec.Cmd` `.Env` fields.** | Regex scanning, scanning only files that directly import `"os/exec"` (which misses `tools/tillr-drain/internal/lanepool/preserved.go`), or blindly banning every `.Env =` selector. | Designer (from filed request), 2026-12-16 | Mirrors `tools/tillr/procgroup/scan.go`, catches helper-returned `*exec.Cmd` assignments without false positives on `settings.Lanes.Env` or `land.Trunk.Env`, and stays reusable across `tools/tillr*`. |
| <a id="D-SE5"></a>`D-SE5` | **Reuse the landed `tools/tillr/subprocenv` package (`89eb0982`) directly across module migrations, add zero new non-test files under `tools/tillr-drain/drain/` (`drainAllowlist`), keep leak-prevention and scanner unit tests green, and verify with `just format`, `just pack-sync`, and `just pack-sync-test`.** | Adding unrequested builder helpers or duplicating `tools/tillr/subprocenv` per module, or adding helper files inside `tools/tillr-drain/drain/`. | Designer (from filed request), 2026-12-16 | Keeps API convergence across `tools/tillr*` on the landed `89eb0982` contract while preserving `drainAllowlist` and pack-mirror parity. |
| <a id="D-SE6"></a>`D-SE6` | **Scope the `tools/tillr/` migration to (1) all 17 production `os.Environ()` and `*exec.Cmd.Env` files (including `tools/tillr/testbin/testbin.go`, `tools/tillr/scenario/isolation_linux.go`, `tools/tillr/fakes/workspace.go`, and `tools/tillr/watch/git.go`), plus (2) the 11 named implicit ambient-environment sibling-binary, dynamic-command, and `git`/`go` files; keep `tools/tillr/subprocenv/`, `*_test.go`, `tools/tillr/settings/settings.go`, four example/testdata/fake-CLI files (`examples/recorded-verdict/hook.go`, `scenario/testdata/pair-check/main.go`, `fakes/cli_claude.go`, `fakes/cli_pi.go`), and three fixed OS-utility probes (`procgroup/priority.go`, `store/holders_darwin.go`, `watch/process_source.go`) clean/untouched; wire `TestArchitecture` in `tools/tillr/architecture_test.go` (`package tillr_test`) calling `subprocenv.ScanModule(".")` and sibling `tools/tillr/edge_inputs_test.go` (`package tillr_test`) with both reading `os.Getenv("TILLR_GATE_EDGE_INPUTS")` to satisfy `edgeParityFindings` in `tools/gate/go_edges.go`, paired with a `"github.com/mschulkind-oss/tillr"` read edge in `tools/gate/go-test-edges.json`; and provision `tools/tillr/subprocenv` per `D-SE1`/`D-SE4`/`D-SE5` if still absent on trunk.** | Blocking `tools/tillr/` on an unlanded sibling item, scrubbing fake backend CLIs (`fakes/cli_claude.go`, `fakes/cli_pi.go`) or importing internal packages into the `//go:build ignore` consumer example, or adding `"github.com/mschulkind-oss/tillr"` to `tools/gate/go-test-edges.json` without reading `TILLR_GATE_EDGE_INPUTS` in `tools/tillr/*_test.go`. | Designer (from filed request), 2026-12-16 | Unblocks the `tools/tillr/` migration with the same shared `tools/tillr/subprocenv` contract as `tools/tillr-drain/`, keeps test fixtures and examples clean, satisfies `tools/gate/checks/go-edges.json` (`edgeParityFindings`), and ensures Landlock and `go-affected` run `TestArchitecture` reliably. |
| <a id="D-SE7"></a>`D-SE7` | **Bound the remaining follow-up migration to the ten named `tools/tillr*` modules (`tools/tillr-bridge`, `tools/tillr-cli`, `tools/tillr-item`, `tools/tillr-land`, `tools/tillr-loop`, `tools/tillr-roll`, `tools/tillr-store`, `tools/tillr-trace`, `tools/tillr-view`, `tools/tillr-watch` - 66 production `exec.Command*` sites, 15 production `os.Environ()`/`*exec.Cmd.Env` files, and 3 `syscall.Exec` image-replacement sites using `subprocenv.FromHost().Build()`): reuse landed `tools/tillr/subprocenv` (`89eb0982`) without adding `WithStripPrefix`, add `github.com/mschulkind-oss/tillr => ../tillr` to `tools/tillr-roll/go.mod`, preserve `D-ETB2` `LookupEnv` isolation in `tools/tillr-bridge/supervisor/supervisor.go` via non-nil `Base` + `BaseHermetic`, preserve all per-site overrides (including `heavyMissGit` in `tools/tillr-view/internal/heavymissgit/heavy_miss_git.go`, `itemDetailPayload` in `tools/tillr-view/serve.go`, case-insensitive `GIT_` stripping in `evalGitEnv` in `tools/tillr-trace/eval.go` via `subprocenv.Tool(nil).Build()` + `WithStrip`, `newRollSession`/`PrebuildLaunchers`/`ensureWebDist` in `tools/tillr-roll/roll/`, `inventoryRefs`/`roleCommand` in `tools/tillr-store/`, and `Step.Env` in `tools/tillr-loop/loop/loop.go`), extend `tools/tillr-view/architecture_test.go` and add root `architecture_test.go` (`TestArchitecture`) calling `subprocenv.ScanModule(".")` in the other nine modules with matching `"tools/<mod>/": ["TestArchitecture"]` read edges in `tools/gate/go-test-edges.json` (reusing `TestEdgeInputs` in `tools/tillr-roll/contract_test.go` with no duplicate `edge_inputs_test.go`), keep `*_test.go`, non-`exec.Cmd` struct fields, and the four sibling/core modules (`tools/tillr`, `tools/tillr-drain`, `tools/tillr-gate`, `tools/tillr-run`) out of scope, and verify with `just pack-sync` and `just pack-sync-test`.** | Adding a second incompatible builder, `Lookup` field, or case-sensitive `WithStripPrefix` helper to `D-SE1`, leaving raw `os.Environ()` in the three `syscall.Exec` image-replacement sites (which trips `D-SE4`'s `raw-os-environ` rule), or expanding this follow-up unboundedly into `tools/tillr-gate` and `tools/tillr-run`. | Designer (from filed request), 2026-12-16 | Converges all ten remaining follow-up modules on the landed `89eb0982` `D-SE1`/`D-SE4` `tools/tillr/subprocenv` contract, keeps `D-ETB2` and `RI-40` conformance intact, satisfies `edgeParityFindings` and Landlock across multi-package modules, and keeps `tools/tillr-gate` and `tools/tillr-run` cleanly bounded to their own items. |
| <a id="D-SE8"></a>`D-SE8` | **Scope the `tools/tillr-gate/` follow-up migration to (1) all 21 production `*exec.Cmd.Env` files (46 assignments, including `goenvmemory.go`'s three `cmd.Dir, cmd.Env = ...` multi-assignments and `goaffected/commentonly.go`'s `gitBlob`) and 12 `os.Environ()` files (19 calls, including `goaffected/discovery.go` `BuildEnv` and `shards/edges.go` `BuildEnv` starting from `subprocenv.Tool(nil).WithStrip(...)` so `ENV`, `TILLR_SHIM_CONFIG`, `SensitiveShimKeys`, `TILLR_SHIM_*`, shim `PATH`, and `StrippedOuterEnv`/`strippedOuterEnv` are all stripped, plus `syscall.Exec` in `internal/landlock/landlock_linux.go` via `mergeChildEnv(subprocenv.FromHost().Build(), p.ChildEnv)` and `internal/linkcache/linkcache.go` via `subprocenv.FromHost().Build()`), plus (2) all 9 production files holding 14 sensitive implicit ambient-environment `git`/`go` sites (`change.go`, `change_gate.go`, `heavy_lock.go`, `internal/testverdicts/store.go`, `memory.go`, `shards/edges.go`, `shards/suitegrant.go`, `tree_check.go` using `subprocenv.Tool(nil).WithStrip(subprocenv.SensitiveGitKeys...)`, plus optional `GOTMPDIR` on `warmTrimmedGoCache` `verCmd`, and `shards/runner.go` `RunUncached` `go list` using `subprocenv.Tool(EnvMapToSlice(BuildEnv()))`); preserve every per-site override and isolation helper (`checkEnvWithStripped`, `withCheckTmp`, sidecar vars, `inheritHeavyOwnership`, `StrippedOuterEnv`, `BypassGitShimEnv`, `PrivateEnvironment`, `EnsureTrimpath`, and `mergeChildEnv`, keeping `D-SE2`'s host-`TMPDIR` and `GIT_CONFIG_*` inheritance rule intact on `BaseHost` profiles); keep `*_test.go`, non-`exec.Cmd` struct-literal `Env:` fields (`classify.go`, `plan.go`, `registry.go`), `watchdog.go` (now delegating to `stallwatch`), and the transparent inner pass-through `exec.Command` calls in `goaffected/guard_linux.go`, `goaffected/guard_other.go`, `shards/guard.go`, and `internal/linkcache/linkcache.go` clean; deliver in four green-at-every-step package slices — three parallel package-migration slices (`goaffected`: 9 files / 18 `ScanModule` findings; `shards`: 6 files / 17 `ScanModule` findings and 3 implicit-env sites; `root`: 9 files / 28 `ScanModule` findings and 10 implicit-env sites; each with targeted leak-prevention unit tests, `just pack-sync`, and `just pack-sync-test`), followed by a closing slice (`internal-and-arch`, depending on `goaffected`, `shards`, and `root`) that migrates the 3 remaining `internal/` files (`landlock_linux.go`, `linkcache.go`, `testverdicts/store.go` plus unit test) and then activates `tools/tillr-gate/architecture_test.go` (`package main_test`, `TestArchitecture` calling `subprocenv.ScanModule(".")` with zero file-level exemptions) and adds `"TestArchitecture"` to `read_tests["tools/tillr-gate/"]` under `"github.com/mschulkind-oss/tillr-gate"` in `tools/gate/go-test-edges.json` (reusing existing `tools/tillr-gate/edge_inputs_test.go`), verified with `tools/gate/repo-gate go-edges`, `just pack-sync`, and `just pack-sync-test`.** | Writing a separate custom AST scanner with file-level allowlists in `tools/tillr-gate/architecture_test.go`, enabling `TestArchitecture` before all three package-migration slices land (which fails zero-exemption `ScanModule(".")`), forcing all 65 `ScanModule` findings, 14 implicit-env sites, unit tests, and `TestArchitecture` into one monolithic build pass (which exceeded build-seat budget), leaving raw `os.Environ()` in `internal/landlock/landlock_linux.go` or `internal/linkcache/linkcache.go`, omitting `heavy_lock.go` or `goaffected/commentonly.go`, using plain `FromBase(EnvMapToSlice(BuildEnv()))` without `Tool(...)` (which would preserve ambient `ENV` and `TILLR_SHIM_CONFIG`), or forbidding edits to `tools/gate/go-test-edges.json`. | Designer (from filed request), 2026-12-22; four-slice landing order added by Designer, 2026-12-25 (owner may overturn) | Reuses the landed `89eb0982` `tools/tillr/subprocenv` builder and `ScanModule` contract uniformly, matches `D-SE2` and `subprocenv.go`'s exact profile semantics (including `ENV` and `TILLR_SHIM_CONFIG`), reflects the live `tools/tillr-gate/` tree (`heavy_lock.go` and `goaffected/commentonly.go` added, `watchdog.go` moved to `stallwatch`), preserves `landlock_test.go`'s `mergeChildEnv` contract, satisfies Landlock and `go-affected` edge parity, and keeps each slice within single-pass build-seat budget while delaying `TestArchitecture` until zero module-wide findings remain. |
