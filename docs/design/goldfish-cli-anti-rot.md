---
title: "Goldfish CLI Anti-Rot: Starter goldfish.json Probes, Level-2 Verification Tests, and Gate Wiring"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-10
tags:
  - tillr
  - statemap
  - cli
  - gate
  - testing
  - design
summary: "Adds a repository-root goldfish.json probe manifest covering statemap and tillr* read-only verbs and refusal paths, a two-layer Go anti-rot verification test (goldfish check --level 2 when goldfish is on PATH plus unconditional pure-Go zero-side-effects, no-ANSI, exit-code, and valid-JSON assertions), and a dedicated heavy gate check tools/gate/checks/goldfish-cli.json."
depends-on:
  - ../reference/gate.md
  - ../reference/operating-rulings.md
  - tillr-utility-contracts.md
vantage:
  status-chip: true
---

# Goldfish CLI Anti-Rot: Starter `goldfish.json` Probes, Level-2 Verification Tests, and Gate Wiring

**Status:** 2026-12-10. Decided; implementation has not started. Evidence verified at `cfe2d632891b`. Decisions [`D-GAR1`](#D-GAR1) through [`D-GAR6`](#D-GAR6) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed request and standing gate rules in [`gate.md`](../reference/gate.md)), not owner rulings; the owner may overturn any of them. The single implementation task `gar1` lives in [`goldfish-cli-anti-rot-plan.md`](./goldfish-cli-anti-rot-plan.md).

> **In short.** A single repository-root `goldfish.json` manifest paired with a two-layer Go verification test and a dedicated heavy gate check locks CLI ergonomics across `statemap` and `tillr*` against silent regressions — enforcing `goldfish check --level 2` wherever a binary has reached Level 2 (starting with `statemap`) and `goldfish check --level 1` wherever a binary has reached Level 1 (including `tillr-gate`, `tillr-land`, and `tillr-watch`), while unconditionally asserting zero side effects, no ANSI escape codes, expected exit codes, and valid JSON on every declared read-only verb and refusal path even when `goldfish` is absent from `PATH`.

**Why it matters.** `statemap` already implements CLI Schema v1 (`__schema`, landed in `39944c02`) and passes `goldfish check --level 2` (7/7 checks), and `tillr-gate` (`b98934f7`), `tillr-land` (`4f7cbdd5`), and `tillr-watch` (`efc5ee54`) already pass `goldfish check --level 1` (5/5 checks), while shared `__schema` and `docs` helpers have landed in `tools/tillr/discovery/` (`9a2c6c44`, `f966e925`). Yet across the fourteen user-facing `tillr*` binaries and `statemap`, no shared mechanical gate prevents a subcommand or flag edit from reintroducing ANSI escapes on piped output, creating stray files in `HOME` or `cwd` on read-only invocations, emitting invalid JSON, or breaking `--help` / `__schema` discovery silently.

**The shape.** Three cooperating artifacts:

1. A starter `goldfish.json` manifest at repository root declaring top-level `discovery_args` plus per-binary `goldfish_level` and read-only/refusal `probes[]`.
2. Two Go tests under `tools/gate/` — an untagged fast manifest validator (`TestGoldfishManifestValid`) and a build-tagged (`goldfish_cli`) black-box runner (`TestGoldfishCLIAntiRot`) that builds each binary into `t.TempDir()`, executes every probe in isolated `cwd`/`HOME` with `NO_COLOR=1`, and runs `goldfish check --level <N> --probes goldfish.json --output json` when `goldfish` is on `PATH`.
3. A dedicated heavy tree-scope gate check `tools/gate/checks/goldfish-cli.json` selected on changes to `goldfish.json`, `tools/statemap/`, or any covered `tools/tillr*/` module.

**Cost.** Adds one root manifest (`goldfish.json`), two test files in `tools/gate/`, one heavy check declaration under `tools/gate/checks/`, and one `read_tests` edge entry in `tools/gate/go-test-edges.json`. Zero changes to production CLI code in `tools/tillr*` or `tools/statemap`, zero store schema changes, zero impact on the `9000 ms` fast-check budget, and zero widening of `go-test-gate`'s Landlock read policy.

**Start at [Section 2](#2-manifest-and-two-layer-verification-contract)** — the `goldfish.json` schema, ratcheting conformance levels, and two-layer test semantics.

**Needs your ruling:** None. All decisions follow standing gate and architecture rulings ([`gate.md`](../reference/gate.md), [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)); designer's decisions [`D-GAR1`](#D-GAR1)–[`D-GAR6`](#D-GAR6) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./goldfish-cli-anti-rot-plan.md) (`gar1` implementation slice), [the gate reference](../reference/gate.md) (check declarations, tiers, budgets, and Landlock edges), and [utility contracts](./tillr-utility-contracts.md) (the `tillr*` binary inventory).

---

## 1. Ground truth and problem statement

Verified on `cfe2d632891b` (2026-12-10) with `goldfish 0.2.0-dev`:

1. **`statemap` already passes `goldfish check --level 2`.** Building `tools/statemap/cmd/statemap` and running `goldfish check <bin> --level 2 --output json` passes all 7 checks (`l1-help-usage`, `l1-help-no-ansi`, `l1-help-no-side-effects`, `l1-help-examples`, `l1-unknown-subcommand-nonzero`, `l2-cli-schema-v1`, `l2-discovery-no-side-effects`).
2. **`tillr*` binaries span Level 0 and Level 1 today, with Level-2 wiring pending.** Building and checking against `goldfish check <bin> --level 1 --output json` confirms that `tillr-gate` (`b98934f7`), `tillr-land` (`4f7cbdd5`), and `tillr-watch` (`efc5ee54`) already pass all 5 Level-1 checks, while `tillr` (`tools/tillr-cli`) currently fails `l1-help-usage` (`--help` omits case-insensitive `"usage"`). Shared discovery helpers exist in `tools/tillr/discovery/schema.go` (`9a2c6c44`) and `tools/tillr/discovery/docs.go` (`f966e925`), but `rg -n 'discovery\.HandleSchema|discovery\.HandleDocs' tools/` returns zero matches — no `tillr*` binary wires `__schema` yet.
3. **`goldfish` Level 2 vs. Level 3 probe semantics.** Running `goldfish check <bin> --level 2 --probes <file> --output json` reads top-level `discovery_args` from the probe file (ignoring extra top-level keys) and runs Level 1 + Level 2 discovery checks; `goldfish` itself only executes `DecisionEnvelope` probes at `--level 3`. Therefore, verifying arbitrary read-only verbs and refusal paths across `statemap` and `tillr*` requires the Go test harness to execute the declared `probes[]` directly in addition to invoking `goldfish check --level <N>`.
4. **Parent-environment requirement for `goldfish` wrappers.** When `goldfish` is invoked via a launcher shim (such as `~/.yolo/bin/launch/goldfish`), stripping `HOME` or `PATH` from the `goldfish` process itself causes the launcher to fail before reaching the target binary. `goldfish check` already isolates `HOME` and `cwd` for the target binary internally; only the Go harness's direct probe invocations isolate `HOME` and `cwd` on the child process.

---

## 2. Manifest and two-layer verification contract

### 2.1 Repository-root `goldfish.json` manifest (`D-GAR1`, `D-GAR2`, `D-GAR5`)

Place the starter probe manifest at repository root (`goldfish.json`). Its top-level shape stays directly compatible with `goldfish check <bin> --level 2 --probes goldfish.json`:

```json
{
  "discovery_args": ["__schema"],
  "binaries": [
    {
      "name": "statemap",
      "module": "tools/statemap",
      "pkg": "./cmd/statemap",
      "goldfish_level": 2,
      "discovery_args": ["__schema"],
      "probes": [
        {
          "name": "schema-v1",
          "kind": "read-only",
          "args": ["__schema"],
          "expect_exit": 0,
          "expect_json": true,
          "expect_schema_v1": true
        },
        {
          "name": "help",
          "kind": "read-only",
          "args": ["--help"],
          "expect_exit": 0
        },
        {
          "name": "unknown-subcommand",
          "kind": "refusal",
          "args": ["__nonexistent-subcommand__"],
          "expect_nonzero": true
        }
      ]
    }
  ]
}
```

**Schema rules:**

- `discovery_args` (top-level, required, non-empty string array): defaults to `["__schema"]` so `goldfish check <bin> --level 2 --probes goldfish.json` works directly from the repository root.
- `binaries` (required, non-empty array; `name` unique):
  - `name`: binary name (for diagnostics and built temp executable name).
  - `module`: repo-relative Go module directory (for example `tools/statemap`, `tools/tillr-cli`, `tools/tillr`).
  - `pkg`: package path passed to `go -C <module> build` (for example `./cmd/statemap`, `.`, `./cmd/tillr-audit`).
  - `goldfish_level`: integer in `{0, 1, 2}` naming the enforced `goldfish check --level <N>` ratchet for that binary:
    - `2`: full Level 2 conformance (`statemap` starts at `2` immediately).
    - `1`: Level 1 conformance (`--help` usage/examples/no-ANSI/no-side-effects + unknown-subcommand refusal) for every `tillr*` binary that passes `--level 1` on `HEAD` (including `tillr-gate`, `tillr-land`, and `tillr-watch`).
    - `0`: Layer B (`goldfish check`) not yet enabled while the binary's `--help` or discovery surface awaits a separate CLI-ergonomics item; Layer A (all declared `probes[]`) still runs unconditionally.
  - `discovery_args` (optional): per-binary override if a binary uses a discovery invocation other than top-level `discovery_args`.
  - `probes` (required, non-empty array; `name` unique within the binary; must include at least one `kind: "read-only"` probe and at least one `kind: "refusal"` probe):
    - `name`: stable probe identifier for failure messages.
    - `kind`: `"read-only"` or `"refusal"`.
    - `args`: non-empty argv passed to the built binary.
    - `expect_exit`: optional exact expected exit code (`*int`).
    - `expect_nonzero`: optional boolean asserting exit code `!= 0`. Exactly one of `expect_exit` or `expect_nonzero: true` must be set.
    - `expect_json`: optional boolean; when `true`, stdout must decode as valid JSON (`json.Valid`).
    - `expect_schema_v1`: optional boolean; when `true` (implies `expect_json`), stdout must decode as a CLI Schema v1 root object with `schemaVersion == 1`, non-empty `name`, non-empty `version`, and non-empty `commands`.
    - `expect_stdout_contains`: optional string array; each substring must appear in stdout (case-sensitive).
    - `expect_stderr_contains`: optional string array; each substring must appear in stderr (case-sensitive).

**Starter coverage (`D-GAR5`):**

- `statemap` (`tools/statemap`, `./cmd/statemap`, `goldfish_level: 2`): `__schema` (`expect_schema_v1: true`), `--help`, `check --help`, `export --help`, `gen --help`, `verify --help`, plus refusal probes (`__nonexistent-subcommand__` exiting `2`, `check` with missing spec exiting non-zero).
- Core `tillr*` CLI binaries (`tools/tillr-cli` → `tillr`, `tools/tillr-store`, `tools/tillr-item`, `tools/tillr-land`, `tools/tillr-drain`, `tools/tillr-run`, `tools/tillr-gate`, `tools/tillr-view`, `tools/tillr-watch`, `tools/tillr-trace`, `tools/tillr-loop`, `tools/tillr-roll`, `tools/tillr-bridge`, and `tools/tillr` `./cmd/tillr-audit` → `tillr-audit`): each declares key read-only verbs (`--help`, `--version` where supported, plus zero-store read-only `--json` faces where available) and refusal paths (unknown subcommand or unknown flag exiting non-zero). Each `tillr*` binary is stamped with the highest `goldfish_level` (`1` or `0`) it already passes on `HEAD`, without altering production CLI code in this item.

**Ratcheting invariant (`D-GAR2`):** As separate CLI-ergonomics items add `Usage:`/`Examples:` or wire `discovery.HandleSchema` (`__schema`) into a `tillr*` binary, that item bumps the binary's `goldfish_level` in `goldfish.json` to `1` or `2` in the same commit. Lowering a binary's `goldfish_level` is forbidden unless an owner-approved rollback explicitly justifies it.

### 2.2 Two-layer Go verification test (`D-GAR3`, `D-GAR6`)

Split verification into two test files in `tools/gate/` (module `github.com/mschulkind-oss/tillr-repo-gate`):

1. **Fast untagged manifest validator (`tools/gate/goldfish_manifest_test.go`, `TestGoldfishManifestValid`, `D-GAR6`):**
   - Runs as part of `go-test-gate` with zero binary builds (millisecond runtime).
   - Parses `../../goldfish.json` and enforces every schema invariant from [Section 2.1](#21-repository-root-goldfishjson-manifest-d-gar1-d-gar2-d-gar5): non-empty `discovery_args`, unique binary names, valid `module` directories on disk, `goldfish_level` in `0..2`, `statemap` present with `goldfish_level >= 2`, at least one `read-only` probe and one `refusal` probe per binary, unique probe names per binary, non-empty `args`, and mutually exclusive `expect_exit` vs. `expect_nonzero`.
   - Declares `"goldfish.json"` in `tools/gate/checks/go-test-gate.json` `reads` and in `tools/gate/go-test-edges.json` under `github.com/mschulkind-oss/tillr-repo-gate` (`reads` and `read_tests["goldfish.json"]: ["TestGoldfishManifestValid"]`) so Landlock grants read-only access to `goldfish.json` without widening other tests.

2. **Build-tagged black-box anti-rot runner (`tools/gate/goldfish_cli_test.go`, `//go:build goldfish_cli`, `TestGoldfishCLIAntiRot`, `D-GAR3`):**
   - Loads `../../goldfish.json` and builds each declared binary once into `t.TempDir()` using `CGO_ENABLED=0 go -C <module> build -o <bin> <pkg>` (sequential or bounded-parallel subtests with per-command timeout of `15s` for probes and `60s` for `goldfish check`).
   - **Layer A (unconditional pure-Go probe assertions — runs whether or not `goldfish` is on `PATH`):** For every probe in `binary.probes`:
     - Creates fresh `cwd := t.TempDir()` and `home := t.TempDir()`.
     - Runs the built binary with `cmd.Dir = cwd`, minimal isolated environment (`HOME=<home>`, `PATH=<parent PATH>`, `NO_COLOR=1`, `TERM=dumb`), and piped stdout/stderr buffers (non-TTY).
     - Asserts:
       1. Exit code matches `expect_exit` (exact) or `expect_nonzero` (`!= 0`).
       2. Neither stdout nor stderr contains any ANSI CSI escape sequence (`\x1b[`).
       3. Zero side effects: `os.ReadDir(cwd)` and `os.ReadDir(home)` are both empty after the command exits.
       4. When `expect_json` is `true`, stdout is non-empty valid JSON (`json.Valid`).
       5. When `expect_schema_v1` is `true`, stdout decodes to a JSON object with `schemaVersion == 1`, non-empty `name`, non-empty `version`, and non-empty `commands`.
       6. Any `expect_stdout_contains` / `expect_stderr_contains` substrings match.
   - **Layer B (`goldfish check --level <N>` — runs whenever `exec.LookPath("goldfish")` succeeds):**
     - For every binary with `goldfish_level >= 1`:
       - Invokes `goldfish check <built-bin> --level <goldfish_level> --probes <repo-root>/goldfish.json --output json` inheriting `os.Environ()` (preserving `HOME` and `PATH` so launcher shims resolve the real `goldfish` binary; `goldfish` isolates the target binary's `HOME` and `cwd` internally).
       - Parses the JSON output (`ok`, `passed`, `failed`, `findings[]`).
       - Fails the subtest if exit code is non-zero or `!report.OK`, printing every failing finding's `id`, `detail`, and `fix`.
     - If `exec.LookPath("goldfish")` returns `exec.ErrNotFound`, Layer B logs one clear `t.Logf("goldfish not on PATH; skipping goldfish check --level N (Layer A pure-Go probes still enforced)")` line and does **not** skip Layer A.
     - If `goldfish` IS on `PATH` but returns malformed JSON or crashes unexpectedly, the test **fails** (no silent fallback on a broken tool).

---

## 3. Gate wiring and isolation boundaries (`D-GAR4`)

Wire the anti-rot suite as a dedicated heavy tree-scope gate check at `tools/gate/checks/goldfish-cli.json`:

```json
{
  "id": "goldfish-cli",
  "label": "CLI ergonomics anti-rot checks (goldfish.json probes and goldfish check --level 2)",
  "command": [
    "sh",
    "-c",
    "cd tools/gate && CGO_ENABLED=0 GOFLAGS=-trimpath go test -tags goldfish_cli -run '^TestGoldfishCLIAntiRot$' ."
  ],
  "scope": "tree",
  "tier": "heavy",
  "timeout_ms": 180000,
  "reads": [
    "goldfish.json",
    "tools/gate/checks/goldfish-cli.json",
    "tools/gate/goldfish_cli_test.go",
    "tools/gate/goldfish_manifest_test.go",
    "tools/statemap/",
    "tools/tillr/",
    "tools/tillr-bridge/",
    "tools/tillr-cli/",
    "tools/tillr-drain/",
    "tools/tillr-gate/",
    "tools/tillr-item/",
    "tools/tillr-land/",
    "tools/tillr-loop/",
    "tools/tillr-roll/",
    "tools/tillr-run/",
    "tools/tillr-store/",
    "tools/tillr-trace/",
    "tools/tillr-view/",
    "tools/tillr-watch/"
  ],
  "lane_gate_selects": [
    "goldfish.json",
    "tools/gate/checks/goldfish-cli.json",
    "tools/gate/goldfish_cli_test.go",
    "tools/gate/goldfish_manifest_test.go",
    "tools/statemap/",
    "tools/tillr/cmd/tillr-audit/",
    "tools/tillr-bridge/",
    "tools/tillr-cli/",
    "tools/tillr-drain/",
    "tools/tillr-gate/",
    "tools/tillr-item/",
    "tools/tillr-land/",
    "tools/tillr-loop/",
    "tools/tillr-roll/",
    "tools/tillr-run/",
    "tools/tillr-store/",
    "tools/tillr-trace/",
    "tools/tillr-view/",
    "tools/tillr-watch/"
  ],
  "tools": [
    "sh",
    "go",
    "git"
  ]
}
```

**Why this placement:**

- **Preserves fast-check budget:** `tools/gate/checks/gate-budget.json` caps all `tier: "fast"` checks combined at `9000 ms`. Building 15 Go binaries is heavy-tier work, so placing it in `tier: "heavy"` keeps `just fast-checks` fast.
- **Preserves `go-test-gate` Landlock isolation:** Because `goldfish_cli_test.go` carries `//go:build goldfish_cli`, `go-test-gate` shards never execute cross-module `go build` commands and never need Landlock read access to `tools/statemap/` or `tools/tillr-*`. Meanwhile `TestGoldfishManifestValid` runs in `go-test-gate` in milliseconds with only `goldfish.json` added to `read_tests`.
- **Optional `goldfish` binary without `could not judge`:** Declaring `tools: ["sh", "go", "git"]` (omitting `goldfish`) ensures clean clones without `goldfish` installed still judge Layer A (zero side effects, no ANSI, exit codes, valid JSON, schema v1) rather than failing with `could not judge`, while any environment with `goldfish` on `PATH` (including the live yolo jail and CI images carrying `goldfish`) automatically enforces Layer B (`goldfish check --level N`).
- **Pre-merge selection:** `lane_gate_selects` triggers `goldfish-cli` automatically whenever a lane edits `goldfish.json`, the test files, `tools/statemap/`, or any covered `tools/tillr*/` CLI module.

---

## 4. Invariants, failure modes, and observable outcomes

- **Degenerate inputs:** Missing `goldfish.json`, malformed JSON, duplicate binary or probe names, empty `args`, invalid `goldfish_level`, or missing `read-only`/`refusal` probe kinds fail `TestGoldfishManifestValid` with the exact offending binary/probe name.
- **Failure paths:**
  - Any probe creating a file in isolated `cwd` or `HOME` fails Layer A naming the created filename(s).
  - Any probe emitting `\x1b[` on stdout or stderr fails Layer A quoting the offending snippet.
  - Any `expect_json` probe emitting non-JSON fails Layer A with the parse error and raw stdout.
  - Any `goldfish check --level N` finding with `ok: false` fails Layer B quoting `id`, `detail`, and `fix`.
  - A hung binary or hung `goldfish` process is killed at its `context.WithTimeout` deadline (`15s` per probe, `60s` per `goldfish check`) and fails the subtest immediately.
- **Concurrency:** Each probe subtest allocates its own `t.TempDir()` for `cwd` and `HOME`; built binaries are read-only executables in a per-binary temp dir, so subtests have zero shared mutable state.
- **Forbidden behavior:** The test must never mutate the repository working tree, never read or write `.tillr/`, never skip Layer A when `goldfish` is absent, and never alter production `tillr*` or `statemap` CLI code to hide a failure.
- **What done looks like:**
  - `goldfish.json` exists at repo root and validates cleanly with `go -C tools/gate test . -run '^TestGoldfishManifestValid$'`.
  - `cd tools/gate && CGO_ENABLED=0 GOFLAGS=-trimpath go test -tags goldfish_cli -run '^TestGoldfishCLIAntiRot$' .` passes with `statemap` verified at `goldfish check --level 2` (and Level-1 `tillr*` binaries verified at `goldfish check --level 1`) when `goldfish` is on `PATH`, plus all declared `statemap` and `tillr*` probes verified for exit code, zero side effects, no ANSI, and valid JSON.
  - `tools/gate/checks/goldfish-cli.json` is registered, `tools/gate/repo-gate go-edges` and `tools/gate/repo-gate gate-budget tools/gate/checks/` pass, and `tools/gate/repo-gate done --only goldfish-cli` passes on the committed tree.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and standing gate rules in [`gate.md`](../reference/gate.md) on 2026-12-10), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-GAR1"></a>`D-GAR1` | **Place the starter probe manifest at repo-root `goldfish.json` with top-level `discovery_args` and a `binaries[]` array.** Keep top-level `discovery_args: ["__schema"]` so `goldfish check <bin> --level 2 --probes goldfish.json` works directly, while `binaries[]` declares each binary's build target, `goldfish_level`, and read-only/refusal `probes[]`. | Designer (from filed request), 2026-12-10 | Matches `goldfish init` convention and lets one versioned file drive both `goldfish check --probes` and the Go probe runner without duplicating probe lists. |
| <a id="D-GAR2"></a>`D-GAR2` | **Ratchet `goldfish_level` per binary (`statemap` at `2`, `tillr*` at highest currently passing level `0` or `1`).** Lock `statemap` at `goldfish_level: 2` immediately and stamp each `tillr*` binary at the highest level it passes on `HEAD` without changing production `tillr*` CLI code in this item; future CLI-ergonomics items bump `goldfish_level` to `1` or `2` in one line. | Designer (from filed request), 2026-12-10 | Measured on `cfe2d632891b`: `statemap` passes Level 2 today, `tillr-gate`/`tillr-land`/`tillr-watch` pass Level 1, and `tillr` still fails `l1-help-usage` while no `tillr*` binary wires `discovery.HandleSchema` yet. Keeps this anti-rot item scoped strictly to verification without silently weakening `statemap`'s Level-2 lock. |
| <a id="D-GAR3"></a>`D-GAR3` | **Run a two-layer Go test (`TestGoldfishCLIAntiRot`): unconditional pure-Go probe assertions (Layer A) plus `goldfish check --level N` when `goldfish` is on `PATH` (Layer B).** Layer A always verifies exit code, zero side effects in isolated `cwd`/`HOME`, no ANSI escapes with `NO_COLOR=1`, and valid JSON / CLI Schema v1; Layer B runs `goldfish check --level <N> --probes goldfish.json --output json` preserving parent env for launcher shims. | Designer (from filed request), 2026-12-10 | Directly implements the request's wording ("using `goldfish check --level 2` when `goldfish` is on `PATH`, plus zero-side-effects / no-ANSI / valid-JSON assertions") and ensures environments without `goldfish` still get mechanical anti-rot coverage. |
| <a id="D-GAR4"></a>`D-GAR4` | **Wire a dedicated heavy tree-scope check `tools/gate/checks/goldfish-cli.json` using build tag `goldfish_cli` instead of running cross-module builds inside `go-test-gate` or `fast-checks`.** Keep `tools: ["sh", "go", "git"]` and trigger via `lane_gate_selects` on `goldfish.json`, `tools/statemap/`, and covered `tools/tillr*/` paths. | Designer (from filed request), 2026-12-10 | Respects the `9000 ms` `gate-budget` ceiling on `fast` checks, avoids widening `go-test-gate`'s Landlock policy across all 15 tool modules, and avoids `could not judge` when `goldfish` is absent. |
| <a id="D-GAR5"></a>`D-GAR5` | **Cover `statemap` and all 14 `tillr*` CLI binaries (`tillr`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-roll`, `tillr-bridge`, `tillr-audit`) with starter read-only and refusal probes.** Every binary declares at least one read-only verb probe and one refusal probe. | Designer (from filed request), 2026-12-10 | Matches the request's scope ("across `tillr*` and `statemap`") and the canonical binary inventory in `tools/tillr-roll/roll/types.go` plus `tillr-bridge`, `tillr-roll`, `tillr-trace`, and `statemap`. |
| <a id="D-GAR6"></a>`D-GAR6` | **Keep a fast untagged `TestGoldfishManifestValid` in `tools/gate/goldfish_manifest_test.go` with a scoped `read_tests["goldfish.json"]` Landlock edge.** Validate manifest structure, uniqueness, and `statemap`'s `goldfish_level >= 2` lock inside `go-test-gate`. | Designer (from filed request), 2026-12-10 | Catches broken `goldfish.json` edits immediately in `go-test-gate` without paying cross-module build cost, while preserving Landlock least-privilege per [`gate.md`](../reference/gate.md). |
