---
title: "Goldfish CLI anti-rot probes and gate check"
status: accepted
stage: CURRENT
verified: 2026-12-22
verified_commit: 5d05e7c206444c5d94252e25733495cc047f2f75
covers:
  - goldfish.json
  - tools/gate/goldfish_manifest_test.go
  - tools/gate/goldfish_cli_test.go
  - tools/gate/checks/goldfish-cli.json
tags: [tillr, statemap, cli, gate, testing, reference]
summary: "How repository-root goldfish.json, fast manifest validation in TestGoldfishManifestValid, build-tagged TestGoldfishCLIAntiRot (unconditional pure-Go Layer A probes plus optional Layer B goldfish check), and the heavy goldfish-cli gate check lock CLI ergonomics across statemap and all fourteen tillr* binaries."
vantage:
  status-chip: true
---

# Goldfish CLI anti-rot probes and gate check

**Status:** Verified 2026-12-22 against `5d05e7c20644`. Built on `main` in `d3f83f99`, with bounded-parallel probe execution and stripped builds added in `a98f77bc`. Designer's decisions [`D-GAR1`](#D-GAR1) through [`D-GAR6`](#D-GAR6) (from the filed request and standing gate rules in [`gate.md`](./gate.md); open to owner overturn) are preserved in [Why it's this way](#why-its-this-way).

Goldfish CLI anti-rot locks read-only and refusal CLI ergonomics across `statemap` and all fourteen `tillr*` binaries so subcommand or flag edits cannot silently emit ANSI escapes on piped output, create stray files in `HOME` or the working directory, produce invalid JSON, or regress `--help` and `__schema` discovery. One versioned manifest at repository root drives a fast manifest validator in `go-test-gate` and a dedicated heavy tree-scope gate check that builds each binary, runs unconditional pure-Go probe assertions, and runs `goldfish check --level <N>` whenever `goldfish` is installed on `PATH`.

| Component | Lives in |
| :--- | :--- |
| Probe manifest and per-binary conformance levels | [`goldfish.json`](../../goldfish.json) |
| Fast manifest schema validator and probe-result assertion logic | [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) (`loadGoldfishManifest`, `validateGoldfishManifest`, `checkProbeResult`, `TestGoldfishManifestValid`, `TestValidateGoldfishManifestRejectsInvalidInputs`, `TestCheckProbeResult`) |
| Build-tagged black-box verifier (Layer A probes + Layer B `goldfish check`) | [`tools/gate/goldfish_cli_test.go`](../../tools/gate/goldfish_cli_test.go) (`//go:build goldfish_cli`, `TestGoldfishCLIAntiRot`) |
| Heavy tree-scope gate declaration | [`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json) |
| Scoped Landlock read edges for fast manifest validation | [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), [`tools/gate/checks/go-test-gate.json`](../../tools/gate/checks/go-test-gate.json), [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json) |

**Reads with:** [Gate](./gate.md) (check declarations, tiers, budgets, and lane selection), [Gate test caching](./gate-test-caching.md) (Landlock read-edge enforcement), [statemap](./statemap.md), and [utility contracts](../design/tillr-utility-contracts.md) (the `tillr*` binary inventory).

**Terms:**

- **Probe manifest** *(coined here)*: Repository-root [`goldfish.json`](../../goldfish.json), which declares top-level discovery arguments and per-binary build targets, conformance levels, and probes for both `goldfish check --probes` and the Go verifier.
- **Goldfish level**: The numeric conformance tier (`0`, `1`, or `2`) enforced via `goldfish check --level <N>`: Level 1 checks `--help` usage/examples, ANSI absence, zero side effects, and unknown-subcommand refusal; Level 2 adds CLI Schema v1 discovery and zero discovery side effects; Level 0 defers Layer B while still running Layer A.
- **CLI Schema v1**: The machine-readable discovery JSON object emitted by a binary's discovery command (`__schema`), carrying schema version `1`, non-empty `name` and `version`, and a non-empty `commands` array.
- **Layer A** *(coined here)*: Unconditional pure-Go probe assertions run by `TestGoldfishCLIAntiRot` (`checkProbeResult`) against every declared probe, regardless of whether `goldfish` is on `PATH`.
- **Layer B** *(coined here)*: External `goldfish check --level <N>` verification run by `TestGoldfishCLIAntiRot` for binaries with `goldfish_level >= 1` whenever `exec.LookPath("goldfish")` succeeds.
- **Read-only probe / refusal probe**: A manifest entry under `probes[]` marked `kind: "read-only"` (non-mutating discovery, help, docs, or version invocation) or `kind: "refusal"` (invalid subcommand, flag, or missing-input invocation that must reject cleanly with a non-zero exit).
- **Landlock read edge**: An explicit path entry in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and check `reads` that grants a Landlocked Go test read-only filesystem access to a file outside its package directory (see [Gate test caching](./gate-test-caching.md)).

---

## Invariants and boundaries

- **Ratchet-only conformance levels ([`D-GAR2`](#D-GAR2)).** Each binary carries the highest `goldfish_level` it passes in `0..2`. `validateGoldfishManifest` locks `statemap` at `goldfish_level >= 2`. When a CLI-ergonomics change brings a Level-0 or Level-1 binary up to a higher level, that commit bumps its `goldfish_level` in [`goldfish.json`](../../goldfish.json). Lowering a binary's `goldfish_level` is forbidden without an explicit owner-approved rollback.
- **Layer A never skips ([`D-GAR3`](#D-GAR3)).** Absence of `goldfish` from `PATH` skips only Layer B with one diagnostic log line; Layer A still builds every binary and enforces exit codes, zero side effects, ANSI absence, valid JSON, and CLI Schema v1. A non-`ErrNotFound` lookup error or malformed JSON from an installed `goldfish` fails the test immediately with no silent fallback.
- **Zero working-tree or store mutation.** Every probe executes inside fresh per-probe `t.TempDir()` directories for `cwd` and `HOME` with no access to `.tillr/` and no writes to the repository checkout. Built executables live in per-binary temp directories and are read-only once compiled, leaving zero shared mutable state across parallel subtests.
- **Fast-gate budget and Landlock hygiene ([`D-GAR4`](#D-GAR4), [`D-GAR6`](#D-GAR6)).** Cross-module binary builds stay behind `//go:build goldfish_cli` in a `tier: "heavy"` check so fast checks remain inside the fast-tier ceiling in [`tools/gate/checks/gate-budget.json`](../../tools/gate/checks/gate-budget.json) and `go-test-gate` shards never need Landlock read access to `tools/statemap/` or `tools/tillr*/`.

> [!WARNING]
> **Preserve parent `HOME` and `PATH` for Layer B.** Pass `os.Environ()` to `goldfish check` in `TestGoldfishCLIAntiRot`. Launcher shims (such as `~/.yolo/bin/launch/goldfish`) rely on the parent environment to resolve the real `goldfish` binary; `goldfish check` isolates `HOME` and `cwd` for the target binary internally. Isolate `HOME` and `cwd` only on Layer A's direct invocations of the built binaries.

> [!WARNING]
> **Do not add `"goldfish"` to `tools` in [`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json).** Listing an optional external tool in `tools` turns environments without `goldfish` into `could not judge` instead of judging Layer A.

### What this mechanism does not cover

- **Goldfish Level-3 `DecisionEnvelope` probes.** `goldfish check --level 2 --probes goldfish.json` reads only top-level `discovery_args` (ignoring extra keys) and runs Level 1 plus Level 2 checks; Level-3 envelope probes are not wired.
- **Mutating or store-backed CLI subcommands.** All declared probes are zero-store read-only or refusal invocations that must leave isolated `cwd` and `HOME` completely empty.
- **Production CLI changes.** The verifier tests built binaries as black boxes and never alters production `statemap` or `tillr*` code to mask a failure.

---

## Manifest contract

Repository-root [`goldfish.json`](../../goldfish.json) ([`D-GAR1`](#D-GAR1), [`D-GAR5`](#D-GAR5)) keeps top-level `discovery_args` compatible with direct `goldfish check <bin> --level 2 --probes goldfish.json` invocations while adding a `binaries[]` array for the Go runner. Do not mirror the full probe list in prose; [`goldfish.json`](../../goldfish.json) is the authoritative inventory of binaries and probes.

`validateGoldfishManifest` in [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) enforces the schema rules:

- **Top level:** `discovery_args` is a non-empty array of non-blank strings; `binaries` is non-empty with unique, non-blank `name` values.
- **Per binary (`goldfishBinary`):**
  - `module` (repo-relative Go module directory, verified to exist on disk) and `pkg` (build package path passed to `go -C <module> build`) are non-blank.
  - `goldfish_level` is an integer in `0..2`, with `statemap` required to be present at `goldfish_level >= 2`.
  - Optional `discovery_args` entries, when present, are non-blank strings.
  - `probes` is non-empty with unique, non-blank probe `name` values and at least one `kind: "read-only"` and one `kind: "refusal"` probe.
- **Per probe (`goldfishProbe`):**
  - `args` is non-empty.
  - Exactly one of `expect_exit` (exact integer) or `expect_nonzero: true` is set.
  - Optional `expect_json` requires non-empty valid JSON on stdout; optional `expect_schema_v1` implies `expect_json` and checks the `goldfishSchemaV1` fields (`schemaVersion == 1`, non-empty `name`, non-empty `version`, and a non-empty JSON array `commands`).
  - Optional `expect_stdout_contains` and `expect_stderr_contains` require case-sensitive substring matches.

`TestGoldfishManifestValid` additionally checks that `goldfish.json` covers a required subset (`wantCovered`) of `statemap` and all fourteen `tillr*` binaries (`tillr`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-roll`, `tillr-bridge`, and `tillr-audit`).

---

## Two-layer verification

Verification splits across two test files in `tools/gate` (module `github.com/mschulkind-oss/tillr-repo-gate`):

1. **Fast untagged manifest validator ([`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go), [`D-GAR6`](#D-GAR6)).** Runs in `go-test-gate` with zero binary builds. `TestGoldfishManifestValid` parses and validates [`goldfish.json`](../../goldfish.json) and its required binary subset; `TestValidateGoldfishManifestRejectsInvalidInputs` covers malformed-manifest rejection across empty/duplicate fields, out-of-range levels, `statemap` demotion, missing modules, missing refusal probes, and invalid exit expectations; `TestCheckProbeResult` unit-tests ANSI, `HOME` side-effect, invalid-JSON, and empty-`commands` rejections.
2. **Build-tagged black-box runner ([`tools/gate/goldfish_cli_test.go`](../../tools/gate/goldfish_cli_test.go), `//go:build goldfish_cli`, [`D-GAR3`](#D-GAR3)).** `TestGoldfishCLIAntiRot` loads and validates [`goldfish.json`](../../goldfish.json), looks up `goldfish` once on `PATH`, and launches parallel per-binary subtests. Each binary subtest builds its target once into `t.TempDir()` with `CGO_ENABLED=0` and stripped, VCS-free flags, then runs:
   - **Layer A (`probe/<name>`, parallel subtests):** executes the built binary in isolated `cwd` and `HOME` temp directories with a minimal non-TTY environment (`HOME`, parent `PATH`, `NO_COLOR=1`, `TERM=dumb`) and piped stdout/stderr, then validates exit code, absence of ANSI CSI sequences on stdout and stderr, empty `cwd` and `HOME` directories (`readDirNames`), JSON/Schema v1 validity, and substring expectations via `checkProbeResult`.
   - **Layer B (`goldfish-level-<N>`):** when `goldfish` is on `PATH` and `bin.GoldfishLevel >= 1`, runs `goldfish check <binPath> --level <N> --probes <manifestPath> --output json` with inherited `os.Environ()`, parses `goldfishCheckReport`, and fails on invalid JSON, non-zero exit, or `!report.OK`, printing every failing finding's `id`, `detail`, and `fix`.

### Failure modes

- **Manifest errors:** missing or malformed [`goldfish.json`](../../goldfish.json), invalid schema fields, or a missing required binary fail `TestGoldfishManifestValid` in the fast gate naming the offending binary or probe.
- **Layer A regressions:** mismatched exit codes, created files in isolated `cwd` or `HOME`, ANSI CSI bytes on stdout/stderr, invalid JSON, malformed CLI Schema v1 output, or missing substrings fail `TestGoldfishCLIAntiRot` with the exact probe name and diagnostic snippet.
- **Layer B regressions:** any `!ok` Goldfish finding, non-zero `goldfish` exit, or malformed JSON output fails `TestGoldfishCLIAntiRot` listing every failing finding.
- **Hangs:** binary builds, Layer A probes, and Layer B `goldfish check` invocations each run under a `context.WithTimeout` hang-only guard (`hangGuard`), killing wedged processes and failing the subtest immediately; this guard is a hang safety net, not a performance target.

---

## Gate wiring

[`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json) ([`D-GAR4`](#D-GAR4)) registers `goldfish-cli` as a `tier: "heavy"`, `scope: "tree"` check invoking `TestGoldfishCLIAntiRot` under `-tags goldfish_cli` while preserving any inherited `GOFLAGS` alongside `-trimpath`.

- **Input fingerprinting vs. pre-merge lane selection:** `reads` includes `tools/tillr/` (alongside [`goldfish.json`](../../goldfish.json), the check declaration, both test files, `tools/statemap/`, and all thirteen `tools/tillr-*/` directories) so remembered passes recompute whenever shared library code changes. `lane_gate_selects` narrows `tools/tillr/` to `tools/tillr/cmd/tillr-audit/` so unrelated shared-library edits do not force heavy cross-module CLI builds in pre-merge lane gates while still selecting `goldfish-cli` on changes to the manifest, tests, `statemap`, `tillr-audit`, or any `tools/tillr-*/` binary.
- **Landlock read edges:** `"goldfish.json"` is listed in `reads` of [`tools/gate/checks/go-test-gate.json`](../../tools/gate/checks/go-test-gate.json) and [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json), and under `github.com/mschulkind-oss/tillr-repo-gate` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) (`reads` and `read_tests["goldfish.json"]: ["TestGoldfishManifestValid"]`). This grants Landlock read-only access to [`goldfish.json`](../../goldfish.json) strictly for `TestGoldfishManifestValid` without widening other gate tests.

---

## Current values

Verified at `5d05e7c20644`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Manifest path and top-level `discovery_args` | `goldfish.json`, `["__schema"]` | [`goldfish.json`](../../goldfish.json) |
| Covered binaries and `goldfish_level` split | 15 binaries total: 13 at Level 2 (`statemap`, `tillr`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-audit`); 2 at Level 0 (`tillr-roll`, `tillr-bridge`) | [`goldfish.json`](../../goldfish.json), `wantCovered` in [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) |
| Valid `goldfish_level` range and `statemap` floor | `0..2`; `statemap >= 2` | `validateGoldfishManifest` in [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) |
| ANSI CSI detection prefix | `\x1b[` (checked on stdout and stderr) | `checkProbeResult` in [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) |
| Build tag and build flags | `//go:build goldfish_cli`; `CGO_ENABLED=0`, `go -C <mod> build -buildvcs=false -ldflags=-s -w` | [`tools/gate/goldfish_cli_test.go`](../../tools/gate/goldfish_cli_test.go) |
| Layer A isolated environment | `HOME=<temp>`, `PATH=<parent PATH>`, `NO_COLOR=1`, `TERM=dumb` | `TestGoldfishCLIAntiRot` in [`tools/gate/goldfish_cli_test.go`](../../tools/gate/goldfish_cli_test.go) |
| Per-command hang-only deadline (`hangGuard`) | `5 * time.Minute` | [`tools/gate/goldfish_cli_test.go`](../../tools/gate/goldfish_cli_test.go) |
| Gate check ID, scope, tier, timeout, and `tools` | `goldfish-cli`, `tree`, `heavy`, `timeout_ms: 180000`, `["sh", "go", "git"]` | [`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json) |
| Gate check command | `cd tools/gate && CGO_ENABLED=0 GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath" go test -tags goldfish_cli -run '^TestGoldfishCLIAntiRot$' .` | [`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json) |
| Fast-gate manifest read edge | `read_tests["goldfish.json"]: ["TestGoldfishManifestValid"]` | [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) |

---

## Why it's this way

All entries below are **designer's decisions** (synthesized from the filed request and standing gate rules in [`gate.md`](./gate.md)), not owner rulings. The owner may overturn any entry.

| ID | Decision |
| :--- | :--- |
| <a id="D-GAR1"></a>`D-GAR1` | **Designer's decision (owner may overturn):** Keep one repository-root [`goldfish.json`](../../goldfish.json) manifest with top-level `discovery_args: ["__schema"]` and a `binaries[]` array so one versioned file serves both `goldfish check --probes` and the Go probe runner without duplicating probe lists. |
| <a id="D-GAR2"></a>`D-GAR2` | **Designer's decision (owner may overturn):** Ratchet `goldfish_level` per binary in `0..2` with `statemap` locked at `>= 2`; future CLI-ergonomics changes bump a binary's level in the same commit, and lowering a level is forbidden without an owner-approved rollback. |
| <a id="D-GAR3"></a>`D-GAR3` | **Designer's decision (owner may overturn):** Split `TestGoldfishCLIAntiRot` into unconditional pure-Go Layer A probe assertions and optional Layer B `goldfish check --level N` (preserving parent `os.Environ()` for launcher shims) so environments without `goldfish` still enforce mechanical anti-rot coverage. |
| <a id="D-GAR4"></a>`D-GAR4` | **Designer's decision (owner may overturn):** Wire [`tools/gate/checks/goldfish-cli.json`](../../tools/gate/checks/goldfish-cli.json) as a `tier: "heavy"`, `scope: "tree"` check behind `//go:build goldfish_cli` with `tools: ["sh", "go", "git"]` (omitting `goldfish`), protecting the fast-check budget, `go-test-gate` Landlock isolation, and clean-clone Layer A judging. |
| <a id="D-GAR5"></a>`D-GAR5` | **Designer's decision (owner may overturn):** Require `statemap` and all fourteen `tillr*` binaries (`tillr`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-roll`, `tillr-bridge`, `tillr-audit`) to carry at least one `read-only` and one `refusal` probe. |
| <a id="D-GAR6"></a>`D-GAR6` | **Designer's decision (owner may overturn):** Keep an untagged fast validator (`TestGoldfishManifestValid`) in [`tools/gate/goldfish_manifest_test.go`](../../tools/gate/goldfish_manifest_test.go) with a scoped `read_tests["goldfish.json"]` Landlock edge so malformed manifest edits fail immediately in `go-test-gate` without cross-module builds. |
