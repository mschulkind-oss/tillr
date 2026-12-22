---
title: "Goldfish CLI Anti-Rot: Starter goldfish.json Probes, Level-2 Verification Tests, and Gate Wiring - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - goldfish-cli-anti-rot.md
summary: "Task gar1 is built: repository-root goldfish.json probes cover statemap and all fourteen tillr* CLIs, TestGoldfishManifestValid and TestGoldfishCLIAntiRot enforce the two-layer contract, and tools/gate/checks/goldfish-cli.json wires the heavy gate. Implementation landed at d3f83f99 with performance refinement a98f77bc."
---

# Goldfish CLI Anti-Rot: Starter `goldfish.json` Probes, Level-2 Verification Tests, and Gate Wiring - implementation plan

**Design:** [`goldfish-cli-anti-rot.md`](./goldfish-cli-anti-rot.md)
**Tree surveyed at:** `cfe2d632891b` (2026-12-10)

All decisions ([`D-GAR1`](./goldfish-cli-anti-rot.md#D-GAR1)–[`D-GAR6`](./goldfish-cli-anti-rot.md#D-GAR6)) are designer's decisions (synthesized from the filed request and standing gate rules in [`gate.md`](../reference/gate.md)), which the owner may overturn. Task `gar1` completed with zero open-question waits.

**Implementation status (2026-12-22):** `d3f83f99` added the manifest, verifier tests, Landlock edges, and heavy check; `a98f77bc` made the black-box probes bounded-parallel and removed build debug information. On the current tree, thirteen entries are at Goldfish Level 2 and `tillr-roll` plus `tillr-bridge` remain at Level 0 with all Layer A probes active. No build work remains; the retained task below records the acceptance criteria for the built slice.

## Ground truth on HEAD (`cfe2d632891b`)

- **`tools/statemap/cmd/statemap`** implements `__schema` (CLI Schema v1, landed in `39944c02`) and passes `goldfish check <bin> --level 2 --output json` (7/7 checks).
- **`tools/tillr*` binaries** (`tools/tillr-cli`, `tools/tillr-store`, `tools/tillr-item`, `tools/tillr-land`, `tools/tillr-drain`, `tools/tillr-run`, `tools/tillr-gate`, `tools/tillr-view`, `tools/tillr-watch`, `tools/tillr-trace`, `tools/tillr-loop`, `tools/tillr-roll`, `tools/tillr-bridge`, and `tools/tillr/cmd/tillr-audit`): `tillr-gate` (`b98934f7`), `tillr-land` (`4f7cbdd5`), and `tillr-watch` (`efc5ee54`) already pass `goldfish check --level 1` (5/5 checks), while `tools/tillr-cli` (`tillr`) currently fails `l1-help-usage`; shared helpers exist in `tools/tillr/discovery/schema.go` (`9a2c6c44`) and `tools/tillr/discovery/docs.go` (`f966e925`), but no `tillr*` binary calls `discovery.HandleSchema` yet (`rg -n 'discovery\.HandleSchema' tools/` returns zero matches).
- **`tools/gate/go.mod`** declares module `github.com/mschulkind-oss/tillr-repo-gate`; `tools/gate/checks/go-test-gate.json` runs `tillr-gate shards tools/gate -k 3 --cache --timeout 0 --shared-verdicts --landlock`.
- **`tools/gate/go-test-edges.json`** and `tools/gate/repo-gate go-edges` enforce Landlock read-edge parity for untagged tests in `tools/gate/`.
- **`tools/gate/checks/gate-budget.json`** caps combined `tier: "fast"` check budgets at `9000 ms`, so cross-module binary-building tests belong in a dedicated `tier: "heavy"` check (matching `tools/gate/checks/tree-checks-test.json`).

## Map and traps

- **Parent env for `goldfish` launcher shims:** When invoking `goldfish check <bin> --level <N> --probes <repo>/goldfish.json --output json` in Layer B, pass `os.Environ()` (do **not** strip `HOME` or `PATH` from the `goldfish` process itself - `~/.yolo/bin/goldfish` needs parent `HOME`/`PATH` to locate its real binary, while `goldfish check` isolates `HOME` and `cwd` for the target binary internally). Only Layer A's direct invocations of the built `statemap`/`tillr*` binaries isolate `HOME` and `cwd` via `t.TempDir()`.
- **Build tag for Landlock hygiene:** Place `//go:build goldfish_cli` on `tools/gate/goldfish_cli_test.go` so `go-test-gate` shards stay fast and do not need Landlock read access to `tools/statemap/` or `tools/tillr-*`. Keep `tools/gate/goldfish_manifest_test.go` untagged, and add `"goldfish.json"` to `tools/gate/checks/go-test-gate.json` `reads` and to `tools/gate/go-test-edges.json` under `github.com/mschulkind-oss/tillr-repo-gate` (`reads` and `read_tests["goldfish.json"]: ["TestGoldfishManifestValid"]`).
- **Verify actual `goldfish_level` on HEAD:** Do not edit production `tillr*` or `statemap` CLI code in `gar1`. Measure each `tillr*` binary against `goldfish check <bin> --level 1 --output json` (and `--level 2` if any binary has wired `__schema` by build time) and record the highest passing `goldfish_level` (`2`, `1`, or `0`), while keeping `statemap` locked at `goldfish_level: 2`.
- **Keep `tools: ["sh", "go", "git"]` on `tools/gate/checks/goldfish-cli.json`:** Do not list `"goldfish"` in `tools` so environments without `goldfish` on `PATH` still run and judge Layer A instead of reporting `could not judge`.
- **Verify `go-edges`, `gate-budget`, and `TestEdgesFileHonestAndEnvRead`:** Check all three after editing `tools/gate/go-test-edges.json` and `tools/gate/checks/goldfish-cli.json`. Because `tools/gate/` is not under `tools/tillr*`, `pack-sync` is not triggered unless `tools/tillr*` changes (verify with `tools/gate/repo-gate pack-sync` if in doubt).

## Tasks

### Task gar1: Add starter `goldfish.json` probes, two-layer Go anti-rot tests, and `goldfish-cli` gate check (built)

**Historical acceptance record:** The implementation at `d3f83f99` and `a98f77bc` added repository-root `goldfish.json` covering `statemap` (`goldfish_level: 2`) and all 14 `tillr*` CLI binaries (`tillr`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-roll`, `tillr-bridge`, `tillr-audit`) with key read-only verbs and refusal paths ([Section 2.1](./goldfish-cli-anti-rot.md#21-repository-root-goldfishjson-manifest-d-gar1-d-gar2-d-gar5), [`D-GAR1`](./goldfish-cli-anti-rot.md#D-GAR1), [`D-GAR2`](./goldfish-cli-anti-rot.md#D-GAR2), [`D-GAR5`](./goldfish-cli-anti-rot.md#D-GAR5)). It added untagged `tools/gate/goldfish_manifest_test.go` (`TestGoldfishManifestValid`) and the scoped `"goldfish.json"` read edges in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and [`tools/gate/checks/go-test-gate.json`](../../tools/gate/checks/go-test-gate.json) ([Section 2.2](./goldfish-cli-anti-rot.md#22-two-layer-go-verification-test-d-gar3-d-gar6), [`D-GAR6`](./goldfish-cli-anti-rot.md#D-GAR6)). It added build-tagged `tools/gate/goldfish_cli_test.go` (`//go:build goldfish_cli`, `TestGoldfishCLIAntiRot`) with Layer A (unconditional pure-Go exit-code, zero-side-effects in isolated `cwd`/`HOME`, no-ANSI with `NO_COLOR=1`, valid-JSON, and CLI Schema v1 assertions) and Layer B (`goldfish check --level <N> --probes goldfish.json --output json` when `goldfish` is on `PATH`) ([Section 2.2](./goldfish-cli-anti-rot.md#22-two-layer-go-verification-test-d-gar3-d-gar6), [`D-GAR3`](./goldfish-cli-anti-rot.md#D-GAR3)). It wired the dedicated heavy gate check `tools/gate/checks/goldfish-cli.json` ([Section 3](./goldfish-cli-anti-rot.md#3-gate-wiring-and-isolation-boundaries-d-gar4), [`D-GAR4`](./goldfish-cli-anti-rot.md#D-GAR4)); formatting was part of landing acceptance. These are completed acceptance records, not remaining instructions.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/gate test -timeout 60s . -run '^TestGoldfishManifestValid$' && (cd tools/gate && CGO_ENABLED=0 GOFLAGS=-trimpath go test -timeout 180s -tags goldfish_cli -run '^TestGoldfishCLIAntiRot$' .) && tools/gate/repo-gate go-edges && tools/gate/repo-gate gate-budget tools/gate/checks/ && go -C tools/tillr-gate test -timeout 60s ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'`
- **Criteria:**
  - **c1:** Repository-root `goldfish.json` declares top-level `discovery_args: ["__schema"]` and `binaries[]` covering `statemap` (`goldfish_level: 2`) and all 14 `tillr*` CLI binaries, each with at least one `read-only` probe and one `refusal` probe, without modifying production CLI code in `tools/statemap/` or `tools/tillr*/`.
  - **c2:** `tools/gate/goldfish_manifest_test.go` (`TestGoldfishManifestValid`) validates `goldfish.json` schema invariants (including `statemap` locked at `goldfish_level >= 2`), and `"goldfish.json"` is declared in `tools/gate/checks/go-test-gate.json` `reads` and `tools/gate/go-test-edges.json` (`reads` and `read_tests["goldfish.json"]`) so `tools/gate/repo-gate go-edges` and `TestEdgesFileHonestAndEnvRead` pass.
  - **c3:** `tools/gate/goldfish_cli_test.go` (`//go:build goldfish_cli`, `TestGoldfishCLIAntiRot`) builds each binary into `t.TempDir()`, enforces Layer A unconditionally (exit codes, zero side effects in isolated `cwd`/`HOME`, no ANSI escapes with `NO_COLOR=1`, valid JSON and CLI Schema v1 root object where declared), and runs Layer B (`goldfish check --level <N> --probes goldfish.json --output json`) whenever `goldfish` is on `PATH`, failing on any `!ok` finding without skipping Layer A when `goldfish` is absent.
  - **c4:** `tools/gate/checks/goldfish-cli.json` wires `TestGoldfishCLIAntiRot` as a `tier: "heavy"`, `scope: "tree"` gate check with `lane_gate_selects` covering `goldfish.json`, the test files, `tools/statemap/`, and all covered `tools/tillr*/` modules, and `tools/gate/repo-gate gate-budget tools/gate/checks/` plus `just format` pass cleanly.
