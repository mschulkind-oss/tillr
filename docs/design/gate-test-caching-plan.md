---
title: "Skip test work whose result is proved unchanged — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - gate-test-caching.md
summary: "Seven-task implementation plan for gate-test-caching.md: foundation tasks gc1–gc3 are built on main (82a8a26e, fd76cf16, ae8a995e) — closing undeclared cross-module/child-build test edges, moving all 14 Go module checks onto tillr-gate shards --cache with cache-hit telemetry, and hardening ComputePackageVerdictDigest v2 and shared child-env scrubbing without cross-worktree skipping — while four question-held tasks (gc4–gc7) wait on OQ-GC1 through OQ-GC5 for Linux Landlock enforcement, the shared content-keyed verdict store, single-compile duration-balanced shard checkpointing, and loop-free leaf package carving."
vantage:
  status-chip: true
---

# Skip test work whose result is proved unchanged — implementation plan

**Design:** [`gate-test-caching.md`](./gate-test-caching.md)
**Design stamped at:** `331f2f13690888e95a1aaf2dec827dd127ca8070`
**Tree surveyed at:** `9bad51252e17` (2026-12-02)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-GC1`](./gate-test-caching.md#D-GC1)–[`D-GC6`](./gate-test-caching.md#D-GC6)) translating [`gate-test-caching.md`](./gate-test-caching.md). Only [`R-GC1`](./gate-test-caching.md#R-GC1) is an owner ruling; open questions [`OQ-GC1`](./gate-test-caching.md#OQ-GC1) through [`OQ-GC5`](./gate-test-caching.md#OQ-GC5) remain open for the owner in [`gate-test-caching.md` §6](./gate-test-caching.md#6-open-questions).

Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), **Tasks `gc1` through `gc3` are built on `main`** (`82a8a26e`, `fd76cf16`, `ae8a995e`, alongside same-item Go package verdict reuse in `d41e0ecc`): they closed live cross-module and child-build edge omissions, moved all `14` Go module checks onto `shards --cache` + `disabled-tests.json` `-skip` + cache-hit telemetry, and hardened `ComputePackageVerdictDigest` `v2` and user-space child-environment scrubbing (`tools/tillr-gate/internal/userenv/userenv.go`) while keeping cross-worktree verdict skipping off until [`OQ-GC1`](./gate-test-caching.md#OQ-GC1) is ruled. **Tasks `gc4` through `gc7` remain unbuilt and held** on the open questions in [`gate-test-caching.md`](./gate-test-caching.md#6-open-questions) whose answers govern their mechanism or scope. Every task touching [`tools/tillr-gate`](../../tools/tillr-gate/) or [`tools/gate`](../../tools/gate/) obeys the pre-merge gate fence ([`I3`](../reference/gate.md#I3), [`D-GR32`](../reference/gate.md#D-GR32), [`D-GR50`](../reference/gate.md#D-GR50)), and every task touching `tools/tillr*` runs `just format` and `just pack-sync` in the same commit.

## Tasks

### Task gc1: Close undeclared cross-module and child-build test edges and enforce edge parity in `go-edges`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate go-edges && go -C tools/gate test . -run 'GoEdges|EveryGoTest' && go -C tools/tillr-gate test ./goaffected -run 'Selection|EdgeInputs' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and corresponding `edge_inputs_test.go` files add complete `reads`, `builds`, `read_tests`, and `build_tests` entries ([`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51), [`D-GC1`](./gate-test-caching.md#D-GC1)) for the unmitigated packages audited in [§3.2](./gate-test-caching.md#32-files-outside-the-packages-module) and [§3.3](./gate-test-caching.md#33-anything-a-child-process-reads-and-raw-process-environments) — including `github.com/mschulkind-oss/tillr-roll/roll` ([`tools/tillr-roll/roll/roll_test.go`](../../tools/tillr-roll/roll/roll_test.go)), `github.com/mschulkind-oss/tillr-loop/loop` ([`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go)), `github.com/mschulkind-oss/tillr/gitidentity` ([`tools/tillr/gitidentity/precommit_test.go`](../../tools/tillr/gitidentity/precommit_test.go) building `github.com/mschulkind-oss/tillr/cmd/pre-commit-hook`), and `github.com/mschulkind-oss/tillr-drain/keep` ([`tools/tillr-drain/keep/keep_test.go`](../../tools/tillr-drain/keep/keep_test.go) building `github.com/mschulkind-oss/tillr-drain`).
  - **c2:** [`tools/gate/checks/go-test-tillr-roll.json`](../../tools/gate/checks/go-test-tillr-roll.json) adds `docs/guide.md` and `tools/gate/checks/` to check-level `reads`, [`tools/gate/checks/go-test-tillr-loop.json`](../../tools/gate/checks/go-test-tillr-loop.json) adds `tools/tillr-drain/drain/`, `yolo-packs/tillr/programs/tillr-item/run`, and `tools/gate/disabled-tests.json` to check-level `reads`, and stale `"python3"` tool declarations are removed from [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json).
  - **c3:** `cmdGoEdges` in [`tools/gate/go_edges.go`](../../tools/gate/go_edges.go) (`repo-gate go-edges`, remaining within its `200 ms` fast-check budget) verifies that every package key in `tools/gate/go-test-edges.json` resolves to a real `tools/` Go test package containing a `*_test.go` file that reads `TILLR_GATE_EDGE_INPUTS`, and fails when a `*_test.go` file invokes an undeclared intra-`tools/` `go build` or `go test` target; `just format` and `just pack-sync` leave [`yolo-packs/tillr`](../../yolo-packs/tillr/) clean.

### Task gc2: Move the six unsharded Go module checks onto `tillr-gate shards --cache` and wire cache-hit telemetry

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-roll test ./roll -run 'TestShardedModulesMatchTheGate' && go -C tools/tillr-gate test ./shards ./goaffected -run 'Cached|Evidence' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/gatespans/... && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json), [`go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json), [`go-test-tillr-loop.json`](../../tools/gate/checks/go-test-tillr-loop.json), [`go-test-tillr-roll.json`](../../tools/gate/checks/go-test-tillr-roll.json), [`go-test-tillr-trace.json`](../../tools/gate/checks/go-test-tillr-trace.json), and [`go-test-tillr-watch.json`](../../tools/gate/checks/go-test-tillr-watch.json) run `CGO_ENABLED=0 go run -C tools/tillr-gate . shards tools/<module> -k 6 --cache --timeout 0` ([`D-GC2`](./gate-test-caching.md#D-GC2)), giving all `14` Go modules `TILLR_GATE_EDGE_INPUTS` cache salting, [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) `-skip` exclusion ([`OQ-TPF1`](./trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)), private `GIT_CONFIG_GLOBAL`, and child-subreaper reaping, with `TestShardedModulesMatchTheGate` in [`tools/tillr-roll/roll/roll_test.go`](../../tools/tillr-roll/roll/roll_test.go) updated to assert all `14` modules.
  - **c2:** [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json) and [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go) (`WriteGateTimingReport`, preserving `TestArchitecture` under [`D-GC5`](./gate-test-caching.md#D-GC5)) record per-package and per-shard cached versus executed counts from `go-affected --evidence-out` into `gate.timing.jsonl` without losing check stdout or failure classification.
  - **c3:** [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) prints explicit package/group cache counts (`hit`, `partial`, `miss`) in its summary output and honors `TILLR_GO_SHARDS_EVIDENCE_OUT` when set, closing both telemetry blind spots in [§2](./gate-test-caching.md#2-recorded-cache-hits-and-test-runs-today); `just format` and `just pack-sync` pass.

### Task gc3: Harden `ComputePackageVerdictDigest` `v2` inputs and unify user-space child-environment scrubbing

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./goaffected ./shards -run 'Verdict|Digest|Env|Symlink|Disabled' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `ComputePackageVerdictDigest` in [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) advances its domain tag to `v2` ([`D-GC3`](./gate-test-caching.md#D-GC3)), hashing `GOVERSION`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOFLAGS`, and `GOEXPERIMENT`, resolving intra-repo symlinks inside package and `testdata/` trees while returning `""` (fail-closed, uncacheable) on broken or repo-escaping symlinks, and retaining `disabled:<sorted-names>` from [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) ([`D-GC4`](./gate-test-caching.md#D-GC4)) so re-enabling a disabled test never matches a digest computed while that test was skipped.
  - **c2:** [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) and [`tools/tillr-gate/shards/env.go`](../../tools/tillr-gate/shards/env.go) share one user-space child-environment contract: private per-invocation scratch for `TMPDIR`, `GOTMPDIR`, and scratch durable dir, `GIT_CONFIG_NOSYSTEM=1` plus private `GIT_CONFIG_GLOBAL`, `GIT_CEILING_DIRECTORIES` containing the scratch root, `TZ=UTC`, and stripped `GIT_DIR` / `GIT_WORK_TREE` / `GIT_INDEX_FILE` / `GIT_OBJECT_DIRECTORY` / `GIT_ALTERNATE_OBJECT_DIRECTORIES`.
  - **c3:** Unit tests in `tools/tillr-gate/goaffected` and `tools/tillr-gate/shards` verify digest sensitivity to Go env flags, intra-repo versus escaping symlinks, and disabled-test toggles, while confirming cross-worktree test skipping remains off until [`OQ-GC1`](./gate-test-caching.md#OQ-GC1) is ruled; `just format` and `just pack-sync` pass.

### Task gc4: Enforce Linux Landlock read-and-network boundary around cached Go test binaries

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc1, gc2, gc3
- **Waits on questions:**
  - [`docs/design/gate-test-caching.md#OQ-GC1`](./gate-test-caching.md#OQ-GC1) — chooses whether cached Go test verdicts require kernel-enforced Linux Landlock read sandboxing under Option A or Option C versus manifest declarations and static lints only under Option B
  - [`docs/design/gate-test-caching.md#OQ-GC2`](./gate-test-caching.md#OQ-GC2) — chooses whether tillr builds Landlock sandboxing natively in `tools/tillr-gate` under Option A versus migrating to Bazel under Option B or `GOCACHEPROG` under Option C
- **Verify:** `go -C tools/tillr-gate test ./... -run 'Landlock|Sandbox|Cached' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Under [`OQ-GC1`](./gate-test-caching.md#OQ-GC1) Option A or Option C and [`OQ-GC2`](./gate-test-caching.md#OQ-GC2) Option A, `tools/tillr-gate` provides a `go test -exec` Linux Landlock wrapper ([§4.2](./gate-test-caching.md#42-option-2-enforced-input-boundary-so-undeclared-reads-fail-loud)) granting read-write access only to private invocation scratch and declared `GOCACHE`, read-only access only to toolchain paths, the package's own directory, and the exact repository paths declared in `go-test-edges.json` `reads` and `builds`, and denying undeclared repository/worktree paths (`EACCES`) plus non-loopback TCP ports where Landlock ABI v4+ is available.
  - **c2:** On non-Linux hosts or kernels without Landlock ([`installing-tillr-outside-yolo.md`](./installing-tillr-outside-yolo.md)), `tillr-gate` runs tests cleanly for local developer invocations without writing un-sandboxed pass verdicts into any shared drain verdict store.
  - **c3:** Automated tests in `tools/tillr-gate` prove that an undeclared sibling file open, an undeclared child `go build`, and a non-loopback TCP dial fail immediately with `EACCES` under the wrapper while declared `reads`, `builds`, loopback `httptest`, and Unix domain sockets succeed; `just format` and `just pack-sync` pass.

### Task gc5: Enable shared content-keyed test verdict store across ruled gate, proof, and replay contexts

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc3, gc4
- **Waits on questions:**
  - [`docs/design/gate-test-caching.md#OQ-GC1`](./gate-test-caching.md#OQ-GC1) — determines whether shared content-keyed skipping turns on immediately with Landlock enforcement under Option A, with manifest/lint keys under Option B, or after a Landlock soak window under Option C
  - [`docs/design/gate-test-caching.md#OQ-GC2`](./gate-test-caching.md#OQ-GC2) — chooses native `<git-common-dir>/tillr-gate/test-verdicts/` storage under Option A versus Bazel `--disk_cache` under Option B or `GOCACHEPROG` under Option C
  - [`docs/design/gate-test-caching.md#OQ-GC3`](./gate-test-caching.md#OQ-GC3) — decides whether clean base and culprit replays consult and populate the shared verdict store and whether `tillr-drain/drain` stays after-merge under Option A/B or returns to pre-merge `go-affected` immediately under Option C
  - [`docs/design/gate-test-caching.md#OQ-GC4`](./gate-test-caching.md#OQ-GC4) — decides whether content-keyed verdicts ignore wall-clock age with contradiction/failure disabling under Option A, expire after a fixed window under Option B, or fold UTC calendar date for calendar-formatting packages under Option C
- **Verify:** `go -C tools/tillr-gate test ./... -run 'Verdict|Store|Contradict' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/gatespans/... && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Under [`OQ-GC2`](./gate-test-caching.md#OQ-GC2) Option A, `tools/tillr-gate` stores lock-free atomic content-keyed pass verdicts under `<git-common-dir>/tillr-gate/test-verdicts/` ([§4.1](./gate-test-caching.md#41-option-1-content-keyed-test-result-store)), honoring the [`OQ-GC1`](./gate-test-caching.md#OQ-GC1) soundness bar and [`OQ-GC4`](./gate-test-caching.md#OQ-GC4) clock policy, never reusing recorded failures, and skipping store writes whenever `TILLR_RUN_ID` is set ([`D-ER9`](./tillr-evidence-registry-and-suite-guardrail.md#D-ER9), [`OQ-ER1`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1), [`D-GC4`](./gate-test-caching.md#D-GC4)).
  - **c2:** [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json), `go-test-*.json` shard runners, and — if ruled in [`OQ-GC3`](./gate-test-caching.md#OQ-GC3) Option A or Option C — [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go) consult and populate the content-keyed store across distinct item worktrees, restarts, and rolling proofs, while `tillr-drain/drain` pre-merge inclusion follows [`OQ-GC3`](./gate-test-caching.md#OQ-GC3) ([`D-GR53`](../reference/gate.md#D-GR53)).
  - **c3:** Trunk-proof failures continue to disable failing tests immediately in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) ([`OQ-TPF1`](./trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)), while a pass-plus-fail flip on the identical unit content key in a gate or replay triggers contradiction disabling ([`D-GR21`](../reference/gate.md#D-GR21)) and `tillr-gate forget` / tombstones clear invalidated keys cleanly; `just format` and `just pack-sync` pass.

### Task gc6: Add single-compile duration-targeted test shards with immediate per-shard checkpointing

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc5
- **Waits on questions:**
  - [`docs/design/gate-test-caching.md#OQ-GC2`](./gate-test-caching.md#OQ-GC2) — chooses native `tillr-gate shards` compilation and sharding under Option A versus Bazel `shard_count` under Option B
  - [`docs/design/gate-test-caching.md#OQ-GC5`](./gate-test-caching.md#OQ-GC5) — chooses between `~20–30 s` duration-targeted shards compiled once via `go test -c -trimpath` with immediate per-shard checkpointing under Option A, keeping `6`-shard thresholds under Option B, or per-`Test*` subprocess execution under Option C
- **Verify:** `go -C tools/tillr-gate test ./shards ./goaffected -run 'Shard|Checkpoint|Duration|CompileOnce' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Under [`OQ-GC5`](./gate-test-caching.md#OQ-GC5) Option A (or per-test granularity under Option C), `tillr-gate shards` and `tillr-gate go-affected` compile each sharded package's test binary once per content key (`CGO_ENABLED=0 go test -c -trimpath`, [§4.3](./gate-test-caching.md#43-option-3-finer-duration-balanced-shards-and-per-shard-result-checkpointing)) and partition active non-disabled tests into duration-targeted buckets (`~20–30 s` from `tools/go-test-durations.json`) while keeping concurrent subprocess count bounded by existing capacity rules.
  - **c2:** Each completed shard writes its content-keyed pass verdict (keyed on the compiled binary digest, per-shard test list, per-shard `read_tests`/`build_tests` edge closure, and `disabled-tests.json` subset) immediately on exit `0`, so a cancelled rolling trunk proof or restarted landing gate skips already-completed shards on the next run without re-executing them.
  - **c3:** Automated tests verify mid-run cancellation followed by resumption skipping completed shards, narrowed `read_tests`/`build_tests` shard invalidation, and zero `TestMain` / temp-scratch cross-shard leakage; `just format` and `just pack-sync` pass.

### Task gc7: Carve loop-free leaf subpackages out of concentrated Go suites

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** gc1
- **Waits on questions:**
  - [`docs/design/gate-test-caching.md#OQ-GC5`](./gate-test-caching.md#OQ-GC5) — chooses between opportunistic loop-free leaf-package carving in `tillr-view` and `tillr-drain` without exporting `Loop` internals under Option A, exporting `drain` internals into subpackages under Option B, or per-test subprocess execution without package carving under Option C
- **Verify:** `go -C tools/tillr-view test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate go-edges && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Following the [`OQ-GC5`](./gate-test-caching.md#OQ-GC5) ruling ([§4.4](./gate-test-caching.md#44-option-4-carving-leaf-packages-out-of-monolithic-suites)), cohesive loop-free helpers and their unit tests in [`tools/tillr-view`](../../tools/tillr-view/) (and any remaining pure helpers in [`tools/tillr-drain`](../../tools/tillr-drain/) placed under `tools/tillr-drain/internal/` per [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) and [`D-GC5`](./gate-test-caching.md#D-GC5)) are extracted into leaf Go subpackages that do not import the parent orchestrator package, leaving white-box `package drain` `Loop` integration tests intact under Option A ([`D-GR54`](../reference/gate.md#D-GR54)).
  - **c2:** Import-ban architecture tests (`TestArchitecture` in `tools/tillr-drain` and an equivalent leaf-import test in `tools/tillr-view`) forbid extracted leaf packages from importing the parent package or building parent binaries without a declared `go-test-edges.json` edge.
  - **c3:** Editing a carved leaf subpackage selects and recompiles only that leaf subpackage in `tillr-gate go-affected` when sibling subpackages do not import it, and `just format` + `just pack-sync` pass cleanly.
