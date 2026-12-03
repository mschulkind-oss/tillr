---
title: "Repository-declared lane environment variables"
status: accepted
stage: BUILT
created: 2026-11-30
updated: 2026-12-03
summary: >
  A repository declares lane environment variables once under [lanes.env] in
  its trunk .tillr.toml, with bounded caller-environment interpolation, a hard
  denylist of Tillr, scratch, shell, Git, and credential variable names, and a
  staged brief summary so every lane run receives shared state paths without
  per-request configuration.
depends-on:
  - ./tillr-lane-shims.md
  - ./tillr-shared-install-paths.md
  - ./tillr-native-agent-backend.md
---

# Repository-declared lane environment variables

**Status:** 2026-11-30. Nothing built; codebase evidence verified at `a43bf548fdeb`.

> **In short.** A repository declares environment variables once under `[lanes.env]` in its trunk `.tillr.toml`, and `tillr-run` resolves and exports them into every lane worker while keeping each run's own scratch directory isolated.

**Why it matters.** On 2026-11-28 in a consumer repository whose tools store shared state under the caller's **harness durable-scratch variable** *(coined here)*, replacing that variable with per-run scratch left lane workers reading empty state — blocking three workers in one night and forcing two others to reconstruct the path alone.

**The shape.** Trunk-only `[lanes.env]` parsing and validation in [`tools/tillr/settings/`](../../tools/tillr/settings/), caller-environment snapshotting and pre-claim enforcement in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), trunk-root propagation in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), live reload and drift alarms in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), and a sorted facts block in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go).

**Start at [Section 2](#2-decisions-and-contract)** — the five design decisions and their contracts.

**Needs your ruling:** None — five designer's decisions from an operator request ([`D-LEV1`](#D-LEV1) through [`D-LEV5`](#D-LEV5)) sit in the [Decision Ledger](#decision-ledger), which the owner may overturn.

**Reads with:** [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md) (`[lanes] protected_paths` precedent in `.tillr.toml` and `Exec`), [`tillr-lane-shims.md`](./tillr-lane-shims.md) (preventative run boundaries), [`tillr-native-agent-backend.md`](./tillr-native-agent-backend.md) ([`D-NAB4`](./tillr-native-agent-backend.md#D-NAB4) credential scrubbing), and [`tillr-restart.md`](../reference/tillr-restart.md) (`tillr-drain loop --check` and live `.tillr.toml` reload).

---

## 1. Context and the 2026-11-28 Consumer Incident

When `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) launches a **lane worker** (an isolated agent execution working one item node inside a per-item Git worktree; see [`tillr-vocabulary.md`](./tillr-vocabulary.md#5-the-words)), it creates a per-run **scratch** directory (`ScratchDir(durableBaseDir, req.RunID)` at `<laneDir>/scratch/<run_id>`) and rewrites **the harness durable-scratch variable** *(coined here: the process environment variable spelled out in the fenced specimen below, which tells adapters, extensions, and test runners where per-run durable scratch lives; kept inside fenced specimens per [`scratch.json`](../../tools/gate/checks/scratch.json))*:

```text
Caller environment before Exec:
  YOLO_DURABLE_DIR=<caller-durable-dir>

Child environment built by Exec (default ScratchEnv == nil || *ScratchEnv == true):
  YOLO_DURABLE_DIR=<laneDir>/scratch/<run_id>
```

On 2026-11-28 at 01:37 ET in a consumer repository operated by **the whale** (the coordinating AI session operating Tillr on the owner's behalf; see [`authority-not-approval.md`](../reference/authority-not-approval.md#terms)), repository tools stored shared state under the caller's durable directory. Because `Exec` replaced that variable with each lane's empty scratch directory, tools invoked inside lanes saw empty state: three workers ended blocked in one night, two others diagnosed and worked around the missing path on their own, and the operator had to file a separate setup-script item because filed request text carries no lane-environment setup.

At commit `a43bf548fdeb`, Tillr offers no repository-level way to pass environment variables into lanes:

- `Request.ScratchEnv` (`*bool`) in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) is per-request only and all-or-nothing: setting `scratch_env: false` preserves the caller's scratch variable at the cost of collapsing per-run scratch isolation across concurrent lanes.
- `Request.EnvRefs` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) is per-request and unimplemented (`SUB-2`, refused by `checkRequest`).
- [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) parses `.tillr.toml` into `Settings`, whose `Lanes` struct holds `Express` and `ProtectedPaths` (`rg -n 'lanes\.env|ReadLaneEnv|ParseLaneEnv' tools/` returns nothing).

---

## 2. Decisions and Contract

Each of the five decisions requested by the operator (`D-LEV1` through `D-LEV5`) is settled below as a **designer's decision (from an operator request) that the owner may overturn**.

### 2.1 Where the declaration lives (`D-LEV1`)

**Decision ([`D-LEV1`](#D-LEV1), designer's decision from an operator request; the owner may overturn it):** Declare repository-wide lane environment variables in `.tillr.toml` under the `[lanes.env]` subtable (`lanes.env.<NAME> = "<value>"`), parsed into `Settings.Lanes.Env` by `settings.Read` and by a targeted reader `settings.ReadLaneEnv(root)` / `settings.ParseLaneEnv(path, raw)` in [`tools/tillr/settings/`](../../tools/tillr/settings/).

```toml
[lanes]
express = 2
protected_paths = ["~/.local/bin"]

[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}"
REPO_TOOL_MODE = "shared"
```

| Alternative | Validation, `--check`, and live reload | Quoting and parser rules | Operator ergonomics | Disposition |
| :--- | :--- | :--- | :--- | :--- |
| **A. `[lanes.env]` in `.tillr.toml`** | Validated in one pass by `settings.Read`, `tillr-drain loop --check` ([`tillr-restart.md`](../reference/tillr-restart.md#tillr-drain-restart-and-tillr-drain-loop---check)), and `Loop.reloadSettingsOnLanding` in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) alongside `[lanes] express` and `[lanes] protected_paths` ([`D-SIP1`](./tillr-shared-install-paths.md#D-SIP1)) | Standard TOML v1.0 string escaping via `go-toml/v2`; zero shell dotenv ambiguity over quotes, inline `#` comments, `export` prefixes, or multiline values | One tracked repository settings file to read and review | **Chosen ([`D-LEV1`](#D-LEV1)).** |
| **B. Separate named file (`.tillr.env` or `config/tillr/lane.env`)** | Splits startup validation, `StartupLine()`, `landingChangedSettingsFile`, and `settings-drift` alarms across a second file and parser | Requires inventing or adopting a dotenv dialect and deciding how comments, quotes, and whitespace behave | Scatters lane configuration across `.tillr.toml` and a second file | **Rejected.** |
| **C. Per-request `ScratchEnv` or `env_refs`** | None at repository level | JSON per run request | Violates the goal: forces operators or workflows to repeat setup on every request | **Rejected.** |

`settings.ReadLaneEnv(root)` mirrors `settings.ReadLaneProtectedPaths(root)` ([`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md#31-tillrtoml-setting-lanes-protected_paths)): it decodes only `[lanes.env]` from `<root>/.tillr.toml` and ignores unrelated top-level tables so `tillr-run` continues to launch cleanly if another `.tillr.toml` section gains keys ahead of a `tillr-run` binary roll, while still failing closed on malformed TOML, a non-table `[lanes]` or `[lanes.env]`, non-string values, or invalid variable names and interpolation syntax. `Settings.StartupLine()` appends `lanes.env=[...]` with sorted key names (never values) only when `len(s.Lanes.Env) > 0`, leaving unset repositories' startup lines byte-identical.

**Pinned by:** `TestLaneEnvSettings` in `tools/tillr/settings/lane_env_test.go` and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` in `tools/tillr-drain/drain/lane_env_test.go` ([Section 4](#4-verification-and-named-tests)).

### 2.2 Trunk-only authority and repository-root discovery (`D-LEV2`)

**Decision ([`D-LEV2`](#D-LEV2), designer's decision from an operator request; the owner may overturn it):** `[lanes.env]` is read **exclusively from the repository's trunk checkout** (`<repoRoot>/.tillr.toml`), never from `<candidate.Worktree>/.tillr.toml`.

Why candidate `.tillr.toml` files must not supply `[lanes.env]`:

1. **Candidate confinement before landing:** Today `<candidate.Worktree>/.tillr.toml` is consulted solely by `settings.ReadChecksDir` for `[gate] checks_dir`. If `tillr-run` or staging read `[lanes.env]` from the lane's worktree, an unlanded worker commit could modify `.tillr.toml` on its lane branch to inject environment variables into subsequent `verify`, `review`, `test-run`, or conflict-repair runs before the change ever passed the gate and landed on the **trunk** (the repository's landing branch).
2. **Consistent authority with `[lanes] protected_paths` and live reload:** Reading `<repoRoot>/.tillr.toml` matches `settings.ReadLaneProtectedPaths(repoRoot)` in [`exec.go`](../../tools/tillr-run/run/exec.go) ([`D-SIP1`](./tillr-shared-install-paths.md#32-per-run-canonicalization-and-read-only-configenv-pinning)). Once a `.tillr.toml` change passes the gate and lands on the trunk, `Loop.reloadSettingsOnLanding` in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) updates `l.cfg.PostLanding.Lanes.Env` in memory and `tillr-run exec` reads the updated `<repoRoot>/.tillr.toml` on the very next run launch without restarting `tillr-drain loop`.

**Closing the `repoRoot` discovery gap across external `--lane-root` layouts:**

At commit `a43bf548fdeb`, `ProcessSteps.Run` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) exports `TILLR_REPO_ROOT` in `runEnv` **only** when `s.nonLanding` is `true`. On normal landing repositories (`s.nonLanding == false`) whose `--lane-root` sits outside `<repo>/.tillr/lanes` — including `newLoopFixture` in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) and any host placing `--lane-root` on a separate disk — `triageRepoRoot(root, os.Environ())` in [`tools/tillr-run/run/triage_guard.go`](../../tools/tillr-run/run/triage_guard.go) falls back to `filepath.Dir(laneRoot)`, missing `<s.Root>/.tillr.toml`. Two coordinated rules fix this for both `[lanes.env]` and `[lanes] protected_paths`:

1. **Drain step propagation:** `ProcessSteps.Run` in [`steps.go`](../../tools/tillr-drain/drain/steps.go) strips any stale `TILLR_REPO_ROOT` and exports `TILLR_REPO_ROOT=<abs(s.Root)>` whenever `s.Root != ""`, for landing and non-landing runs alike.
2. **Standalone `tillr-run exec` fallback:** When `TILLR_REPO_ROOT` is unset in `os.Environ()` and `!nonLanding`, `Exec` in [`exec.go`](../../tools/tillr-run/run/exec.go) inspects `discoverGitCommonDir(workDir, ...)` and, when `filepath.Base(commonDir) == ".git"`, uses `filepath.Dir(commonDir)` (the main trunk checkout owning the linked lane worktree) before falling back to `triageRepoRoot(root, os.Environ())`.

**Pinned by:** `TestExecAppliesRepositoryLaneEnv` in [`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go), `TestSettingsReloadAppliesAndGuardsLaneEnv` in [`tools/tillr-drain/drain/settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` in `tools/tillr-drain/drain/lane_env_test.go`.

### 2.3 Denied variable names and loop behavior on violation (`D-LEV3`)

**Decision ([`D-LEV3`](#D-LEV3), designer's decision from an operator request; the owner may overturn it):** Every key in `[lanes.env]` must be a valid POSIX environment variable identifier (`^[A-Za-z_][A-Za-z0-9_]*$`) mapped to a TOML string containing no NUL (`\x00`) bytes, and **may not** match any reserved or secret-shaped name class below. In particular, **the harness durable-scratch variable itself may not be set or overridden in `[lanes.env]`**; a repository instead exposes the caller's durable directory under a second repository-chosen variable name ([Section 2.4](#24-referencing-the-callers-environment-d-lev4)).

| Denied target class | Why a repository may not set it in `[lanes.env]` |
| :--- | :--- |
| **Tillr runtime and shim contract** (`TILLR_*`, `__TILLR_*`) | Carries run/item/lane/node identity, `TILLR_ACCESS`, `TILLR_EVIDENCE_FILE`, `TILLR_PROGRESS_FILE`, `TILLR_SEAT_BASH_ENV`, and read-only **shims** pins ([`tillr-lane-shims.md`](./tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)); overriding any of them corrupts run accounting or confinement |
| **The harness durable-scratch variable** (exact name in fenced specification below) | Adapters (`run-pi`, `land.ts`, `obstacle.ts`, `no_change.ts`, `run-claude`), sub-agent session trees, and Go/Node test runners write per-run state there (`ScratchDir` in [`exec.go`](../../tools/tillr-run/run/exec.go)); overriding it repository-wide would make concurrent lanes collide in one shared scratch directory. Exposing the caller's value under a second variable name preserves per-run scratch isolation while giving repository tools their shared directory (`Request.ScratchEnv = false` remains the single-run escape hatch) |
| **Legacy drain brief and session markers** (`BOARD_DRAIN_*`) | `BOARD_DRAIN_BRIEF`, `BOARD_DRAIN_RUN`, and `BOARD_DRAIN_SESSION` are adapter handoff markers |
| **Shell startup, lookup path, dynamic loader, home, temp, and agent-dir controls** (`PATH`, `BASH_ENV`, `ENV`, `CDPATH`, `IFS`, `SHELLOPTS`, `BASHOPTS`, `LD_*`, `DYLD_*`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`) | Overriding `PATH`, `BASH_ENV`, `LD_PRELOAD`, or `DYLD_*` bypasses `$TILLR_SHIM_BIN` and `bash-shim.sh` ([`tillr-lane-shims.md`](./tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)); overriding `HOME`, `TMPDIR`, `GOTMPDIR`, or `PI_CODING_AGENT_DIR` redirects harness authentication and compiler caches across lanes |
| **Git repository, ceiling, config, and hook controls** (`GIT_*`) | `installGitGuard` and `installTriageGuard` in [`tools/tillr-run/run/`](../../tools/tillr-run/run/) control `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, and `GIT_CEILING_DIRECTORIES` (`D-VO17` in [`tillr-vocabulary.md`](./tillr-vocabulary.md#51-the-work-and-its-statement)); `GIT_CONFIG_*`, `GIT_OBJECT_DIRECTORY`, `GIT_SSH_COMMAND`, `GIT_EXEC_PATH`, and `GIT_TEMPLATE_DIR` can redirect commits, hooks, or identity checks |
| **Credentials and secrets** (`AWS_ACCESS_KEY_ID*`, `AWS_SECRET_ACCESS_KEY*`, `AWS_SESSION_TOKEN*`, `AWS_BEARER_TOKEN_BEDROCK*`, `GITHUB_TOKEN`, `GH_TOKEN`, `COPILOT_*`, or any key containing `_API_KEY`, `_SECRET`, `_TOKEN`, `_PASSWORD`, or `_PASSWD`, case-insensitive) | Tracked `.tillr.toml` must never carry or alias secrets ([`D-NAB4`](./tillr-native-agent-backend.md#D-NAB4), `native.IsSecretEnvKey` in [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go)), and every `[lanes.env]` value is surfaced in `brief.md` ([Section 2.5](#25-how-the-brief-tells-the-worker-what-was-set-d-lev5)) |

Exact case-insensitive denylist specification checked by `settings.ValidateLaneEnvKey(key)` (key syntax is case-preserving ASCII `^[A-Za-z_][A-Za-z0-9_]*$`; denylist matching normalizes `strings.ToUpper(key)`):

```text
Denied exact names:
  YOLO_DURABLE_DIR
  PATH, BASH_ENV, ENV, CDPATH, IFS, SHELLOPTS, BASHOPTS
  HOME, TMPDIR, GOTMPDIR, PI_CODING_AGENT_DIR
  GITHUB_TOKEN, GH_TOKEN

Denied prefixes:
  TILLR_*, __TILLR_*, BOARD_DRAIN_*
  GIT_*
  LD_*, DYLD_*
  AWS_ACCESS_KEY_ID*, AWS_SECRET_ACCESS_KEY*, AWS_SESSION_TOKEN*, AWS_BEARER_TOKEN_BEDROCK*
  COPILOT_*

Denied substrings:
  *_API_KEY*, *_SECRET*, *_TOKEN*, *_PASSWORD*, *_PASSWD*
```

**What the loop and runner do when a declaration names a forbidden variable:**

1. **At `tillr-drain loop` startup and `tillr-drain loop --check`:** `settings.Read` returns an error naming `.tillr.toml`, `lanes.env.<KEY>`, and the violated rule (adding a specific remedy to expose `${...}` under a second variable name when `<KEY>` is the harness durable-scratch variable). `tillr-drain loop` writes the error to `stderr` and exits `2` without starting a pass; `tillr-drain restart` sees `--check` fail and settles the restart request as `refused` without replacing the running loop ([`tillr-restart.md`](../reference/tillr-restart.md#tillr-drain-restart-and-tillr-drain-loop---check)).
2. **At the pre-merge candidate gate:** Any candidate branch that edits `.tillr.toml` to introduce a forbidden `[lanes.env]` key fails `settings.Read` during gate validation (`disabled-tests` in [`tools/gate/`](../../tools/gate/)) and is refused before landing on the trunk.
3. **On live trunk reload (`Loop.reloadSettingsOnLanding`):** If a commit naming a forbidden `[lanes.env]` key reaches the trunk outside the normal gate (for example, a hand-made commit or direct edit), `settings.Read(l.cfg.Root)` in [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) fails, `recordUnreadableSettings` logs `loop: landed .tillr.toml at <sha> could not be read; keeping running settings: ...`, records a `settings-drift` alarm (`alarms.SettingsDriftKind`) naming `.tillr.toml` and `lanes.env.<KEY>`, and retains the last valid in-memory `Settings`.
4. **At `tillr-run exec` launch (`Exec`):** `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) calls `settings.ReadLaneEnv(repoRoot)` **before `claimLane`**. If `<repoRoot>/.tillr.toml` on disk contains a forbidden key or invalid `[lanes.env]` syntax, `Exec` returns `Externalf("reading lane env: %v", err)` (exit `4`) before claiming a `lanes` row in SQLite or starting any child process. No worker ever launches with a forbidden variable, no lane lease is leaked, and `tillr-drain` handles the `*runStartError` as an infrastructure start fault rather than charging a verdict against the item.

**Pinned by:** `TestLaneEnvSettings` in `tools/tillr/settings/lane_env_test.go`, `TestExecAppliesRepositoryLaneEnv` in [`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go), and `TestSettingsReloadAppliesAndGuardsLaneEnv` in [`tools/tillr-drain/drain/settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go).

### 2.4 Referencing the caller's environment (`D-LEV4`)

**Decision ([`D-LEV4`](#D-LEV4), designer's decision from an operator request; the owner may overturn it):** String values in `[lanes.env]` support bounded, single-pass interpolation of caller environment variables using `${VAR}`, `${VAR:-default}`, and a doubled dollar sign for a literal `$`, evaluated against the incoming caller environment **before** `Exec` replaces the run's scratch variable.

Grammar and evaluation rules (`settings.ResolveLaneEnv(decls, lookup)`):

```toml
[lanes.env]
# 1. Direct caller reference (unset in caller -> target variable omitted & stripped):
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}/shared-tools"

# 2. Caller reference with literal fallback when unset or empty:
TOOL_CACHE_MODE = "${REPO_CACHE_MODE:-readonly}"

# 3. Literal dollar sign via doubled '$':
PRICE_FORMAT = "$$0.00"
```

1. **Strict parse-time token syntax:** Every `$` in a `[lanes.env]` string must begin either a doubled-`$` escape, `${VAR}`, or `${VAR:-default}`, where `VAR` matches `^[A-Za-z_][A-Za-z0-9_]*$` and `default` contains no unescaped `${` or `}`. Bare `$VAR`, `${VAR-default}`, `${VAR:=...}`, `$(...)`, backticks, and unclosed `${` are rejected at parse time by `settings.Read` and `settings.ReadLaneEnv`. No shell is invoked, and expanded values are never scanned a second time (preventing recursive injection from caller values containing `$`).
2. **Allowed and denied `${VAR}` source names:**
   - **Allowed:** `VAR` **may** name the harness durable-scratch variable (the primary consumer use case from 2026-11-28) as well as ordinary caller variables (`HOME`, `USER`, `XDG_*`, repository-specific caller variables).
   - **Denied:** `VAR` **may not** match `TILLR_*`, `__TILLR_*`, or the credential/secret pattern class of [`D-LEV3`](#23-denied-variable-names-and-loop-behavior-on-violation-d-lev3) (`AWS_ACCESS_KEY_ID*`, `AWS_SECRET_ACCESS_KEY*`, `AWS_SESSION_TOKEN*`, `AWS_BEARER_TOKEN_BEDROCK*`, `GITHUB_TOKEN`, `GH_TOKEN`, `COPILOT_*`, `*_API_KEY*`, `*_SECRET*`, `*_TOKEN*`, `*_PASSWORD*`, `*_PASSWD*`). Denying secret source names prevents `.tillr.toml` from copying a caller credential into a benignly named child variable (which would evade `native.ScrubBashEnv` in [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go)) or printing it in `brief.md`.
3. **Snapshot timing and ordering in `Exec`:**
   - `Exec` captures `callerEnv := os.Environ()` at the start of environment construction, *before* stripping `TILLR_*` keys and *before* rewriting the child's durable-scratch variable to `durableDir`.
   - `ResolveLaneEnv` resolves `[lanes.env]` against `callerEnv` in sorted target-key order. Because evaluation is single-pass against `callerEnv`, one `[lanes.env]` entry cannot depend on the ordering of another `[lanes.env]` entry.
   - Resolved entries are written into `env` (replacing any same-named variable inherited from `os.Environ()`) **before** `Exec` writes `TILLR_*`, the per-run scratch variable, `GIT_CEILING_DIRECTORIES`, `installGitGuard` / `installTriageGuard`, and `InstallLaneShims`. Even without [`D-LEV3`](#23-denied-variable-names-and-loop-behavior-on-violation-d-lev3), Tillr's own runtime pins remain last-writer-wins.
4. **Unset caller variable behavior:** When a `[lanes.env]` value contains `${VAR}` (with no `:-default`) and `VAR` is **unset** in `callerEnv` (`lookup(VAR)` returns `("", false)`), `ResolveLaneEnv` marks that target entry `SkippedUnset` (`MissingVar = VAR`) rather than substituting `""`, and `Exec` strips any inherited definition of that target key (`withoutEnv(env, key)`). That prevents `"${...}/shared-tools"` from silently collapsing to `"/shared-tools"` at the filesystem root when run by a caller that did not set `VAR`. (When `VAR` is set to `""` in `callerEnv`, `${VAR}` expands to `""`, whereas `${VAR:-default}` uses `default` per POSIX `:-` semantics.)

**Pinned by:** `TestLaneEnvSettings` in `tools/tillr/settings/lane_env_test.go`, `TestExecAppliesRepositoryLaneEnv` in [`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` in `tools/tillr-drain/drain/lane_env_test.go`.

### 2.5 How the brief tells the worker what was set (`D-LEV5`)

**Decision ([`D-LEV5`](#D-LEV5), designer's decision from an operator request; the owner may overturn it):** Without adding any new `{{...}}` placeholder to brief templates, staging appends a deterministic **Repository lane environment** block to `{{FACTS}}` (`## Facts carried`) whenever the trunk `.tillr.toml` declares one or more `[lanes.env]` entries, and omits it completely when `[lanes.env]` is absent or empty.

Why `{{FACTS}}` rather than a new template placeholder:

- Adapter preflight scripts under [`tools/tillr-run/backends/`](../../tools/tillr-run/backends/) enforce the fixed `##` section headings and reject unexpanded `{{...}}` tokens, and repositories with custom `[brief] template` files only carry existing placeholders. Appending to `{{FACTS}}` — the exact mechanism `LaneStager.stageEvidence` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) already uses (replacing `"None carried: ..."` when `FACTS` is otherwise empty, or appending after `\n\n`) — works across [`stage.go`](../../tools/tillr-drain/drain/stage.go), [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), and [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) with zero template churn.

Rendered shape produced by `settings.FormatLaneEnvBriefSection(resolved, durableDir)` when `[lanes.env]` is non-empty (keys sorted in ASCII order; multiline values escaped with `%q` or single-line sanitized so no value can inject Markdown headings or `<!-- tillr: ... -->` directives into `brief.md`):

```markdown
Repository lane environment (declared in `.tillr.toml` `[lanes.env]`):
- `REPO_TOOL_MODE="shared"` (exported from `.tillr.toml` `[lanes.env]`)
- `SHARED_DURABLE_DIR="/workspace/.shared-durable/shared-tools"` (exported from `.tillr.toml` `[lanes.env]`)
- `OPTIONAL_ENDPOINT`: not set in this run (`OPTIONAL_HOST` was unset in the caller environment; declared in `.tillr.toml` `[lanes.env]`)
Note: `YOLO_DURABLE_DIR` remains this run's isolated scratch directory (`<durableDir>`); any external path named above is outside the target worktree's tracked commit fence.
```

**Pinned by:** `TestStageBriefReportsDeclaredLaneEnv` in [`tools/tillr-drain/drain/stage_test.go`](../../tools/tillr-drain/drain/stage_test.go).

---

## 3. Architecture Boundaries, Edge Cases, and Existing State

- **Drain `TestArchitecture` and module DAG:** Parsing (`ParseLaneEnv`, `ReadLaneEnv`), denylist validation (`ValidateLaneEnvKey`, `ValidateLaneEnvSource`), single-pass resolution (`ResolveLaneEnv`), and brief formatting (`FormatLaneEnvBriefSection`) live in `tools/tillr/settings/lane_env.go`, with `Env map[string]string` (or ordered slice) stored on `settings.Lanes` (`l.cfg.PostLanding.Lanes.Env`). That adds **zero** new domain `.go` files to `tools/tillr-drain/drain/` and **zero** fields or mutexes to `struct Loop`, keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) and `go-edges` green.
- **Degenerate inputs:**
  - Absent `.tillr.toml`, absent `[lanes]`, or empty `[lanes.env]`: `ReadLaneEnv` returns `nil, nil`, `StartupLine()` is unchanged, `Exec` alters no extra environment entries, and `brief.md` carries no lane-environment block.
  - Empty string literal (`FOO = ""`): valid; exports `FOO=` into the child environment and lists `` `FOO=""` `` in `## Facts carried`.
  - Duplicate TOML keys under `[lanes.env]`: rejected by `go-toml/v2` during `settings.Read` / `ReadLaneEnv`.
- **Concurrency, `Resume`, and `SessionTurn`:** `ResolveLaneEnv` is a pure function over immutable `Lanes.Env` declarations and a per-call environment slice; concurrent lane launches share no mutable state. On `Resume` and `SessionTurn` in [`exec.go`](../../tools/tillr-run/run/exec.go), `Exec` builds `cmd.Env` through the same code path, so continued sessions receive the exact same `[lanes.env]` exports.
- **Interaction with `OutOfFence` and `[lanes] protected_paths`:** `[lanes.env]` only populates process environment variables; it never widens `fence.txt`, `OutOfFence(durableDir)` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)), `TakeBoundary`, or `paths.sh` ([`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md)). If a repository wants workers to read a shared tool directory without modifying it, pairing `[lanes.env]` with `[lanes] protected_paths` exposes the path by variable name while refusing shimmed writes (`install`, `cp`, `mv`, `ln`, `rm`, `truncate`) to it.
- **Existing repositories and in-flight state:** Shipping `[lanes.env]` requires no SQLite migration and changes nothing for repositories whose `.tillr.toml` omits `[lanes.env]`.

---

## 4. Verification and Named Tests

Implementation ships with five automated tests pinning every decision above, plus `go -C tools/tillr-drain test . -run '^TestArchitecture$'`:

1. **`TestLaneEnvSettings` (`tools/tillr/settings/lane_env_test.go`, pinning [`D-LEV1`](#D-LEV1), [`D-LEV3`](#D-LEV3), and [`D-LEV4`](#D-LEV4)):**
   - Verifies absent `.tillr.toml`, absent `[lanes]`, and empty `[lanes.env]` return empty declarations and leave `Settings.StartupLine()` unchanged, while non-empty `[lanes.env]` appends sorted key names (never values) to `StartupLine()` and `ReadLaneEnv` ignores unknown top-level tables.
   - Verifies valid literal strings, `${VAR}`, `${VAR:-default}`, and doubled-`$` escapes.
   - Verifies parse-time refusals naming `.tillr.toml` and `lanes.env.<KEY>` across every denied target class in [`D-LEV3`](#23-denied-variable-names-and-loop-behavior-on-violation-d-lev3) (`TILLR_RUN_ID`, `__TILLR_INTERNAL`, the harness durable-scratch variable, `BOARD_DRAIN_BRIEF`, `PATH`, `BASH_ENV`, `LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`, `GIT_DIR`, `GIT_CONFIG_GLOBAL`, `GITHUB_TOKEN`, `AWS_SECRET_ACCESS_KEY`, `CUSTOM_API_KEY`, `APP_SECRET`, `DB_PASSWORD`), denied `${VAR}` source names (`${TILLR_LOOP_STORE}`, `${AWS_SECRET_ACCESS_KEY}`, `${SERVICE_TOKEN}`), invalid identifiers, bare `$VAR`, unclosed `${`, NUL bytes, and non-string TOML values.

2. **`TestExecAppliesRepositoryLaneEnv` ([`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go), pinning [`D-LEV2`](#D-LEV2), [`D-LEV3`](#D-LEV3), and [`D-LEV4`](#D-LEV4)):**
   - Verifies `Exec` snapshots the caller's durable-scratch variable before scratch replacement so `[lanes.env]` expands it into `SHARED_DURABLE_DIR=<caller-durable>/shared` while the child's own durable-scratch variable remains isolated at `<laneDir>/scratch/<run_id>` (including standalone `tillr-run exec` on a linked Git worktree with `TILLR_REPO_ROOT` unset).
   - Verifies unset caller `${VAR}` omits `SHARED_DURABLE_DIR` and strips any inherited value rather than exporting `"/shared"`, while `${VAR:-fallback}` exports `"fallback"`.
   - Verifies a candidate worktree's unlanded `.tillr.toml` `[lanes.env]` is ignored in favor of `<repoRoot>/.tillr.toml`.
   - Verifies an invalid `<repoRoot>/.tillr.toml` `[lanes.env]` fails `Exec` with exit `4` (`Externalf`) *before* `claimLane`, leaving zero `lanes` rows in SQLite.

3. **`TestStageBriefReportsDeclaredLaneEnv` ([`tools/tillr-drain/drain/stage_test.go`](../../tools/tillr-drain/drain/stage_test.go), pinning [`D-LEV2`](#D-LEV2) and [`D-LEV5`](#D-LEV5)):**
   - Verifies unset repositories produce a byte-identical `brief.md`, while a trunk `.tillr.toml` with `[lanes.env]` appends sorted variable lines, unset-caller notes, and the per-run scratch isolation note under `## Facts carried` (and ignores unlanded candidate `.tillr.toml` edits).

4. **`TestSettingsReloadAppliesAndGuardsLaneEnv` ([`tools/tillr-drain/drain/settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go), pinning [`D-LEV2`](#D-LEV2) and [`D-LEV3`](#D-LEV3)):**
   - Verifies `tillr-drain loop --check` exits `2` naming `.tillr.toml` and `lanes.env.<KEY>` when `[lanes.env]` names a denied variable; verifies landing a valid `[lanes.env]` commit on the trunk updates `l.postLandingSettings().Lanes.Env` live without restart; and verifies a trunk commit carrying a denied `[lanes.env]` key emits `alarms.SettingsDriftKind` (`settings-drift`) naming `.tillr.toml` and `lanes.env.<KEY>` while retaining the prior valid in-memory `Settings`.

### 4.1 Loop-level two-run test (`TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns`)

5. **`TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` (`tools/tillr-drain/drain/lane_env_test.go`, pinning [`D-LEV1`](#D-LEV1), [`D-LEV2`](#D-LEV2), and [`D-LEV4`](#D-LEV4) end-to-end across two lane runs):**
   - Creates a `newLoopFixture` repository whose `f.laneRoot` sits outside `f.root` (exercising `ProcessSteps.Run` `TILLR_REPO_ROOT` propagation in [`steps.go`](../../tools/tillr-drain/drain/steps.go)) and commits `.tillr.toml` once on `main` with `[lanes.env]` declaring `SHARED_DURABLE_DIR` (interpolating the caller's durable-scratch variable) and `REPO_TOOL_MODE = "shared"`.
   - Sets the loop process's incoming durable-scratch variable to a temporary shared directory pre-populated with a marker file (`shared-state.txt`).
   - Files **two** independent items (`item-a` and `item-b`) with **no** per-request environment flags, **no** `ScratchEnv` override, and **no** `EnvRefs`.
   - Drives the loop through the real `tillr-run` binary across both items' lane runs and asserts that **both** lane runs:
     1. Receive `SHARED_DURABLE_DIR=<caller-shared-dir>` and read `shared-state.txt` from it;
     2. Receive `REPO_TOOL_MODE=shared`;
     3. Receive distinct, isolated per-run durable-scratch directories (`<laneRoot>/item-a/.../scratch/<run-a>` and `<laneRoot>/item-b/.../scratch/<run-b>`), never `<caller-shared-dir>`; and
     4. Carry the rendered `[lanes.env]` summary inside each staged `brief.md` under `## Facts carried`.

---

## Decision Ledger

| ID | Decision | Date & actor | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LEV1"></a>[`D-LEV1`](#D-LEV1) | **Designer's decision (from an operator request); the owner may overturn it.** Declare per-repository lane environment variables once under `[lanes.env]` in `.tillr.toml`, parsed by `settings.Read` and targeted `settings.ReadLaneEnv` / `ParseLaneEnv` in [`tools/tillr/settings/`](../../tools/tillr/settings/), logging sorted key names (never values) in `Settings.StartupLine()` when non-empty. **Pinned by:** `TestLaneEnvSettings` (`tools/tillr/settings/lane_env_test.go`) and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` (`tools/tillr-drain/drain/lane_env_test.go`). **Rejected:** a separate `.tillr.env` / `config/tillr/lane.env` file; repeating per-request `ScratchEnv` or `env_refs`. | 2026-11-30, designer (from operator request) | [Section 2.1](#21-where-the-declaration-lives-d-lev1), [Section 4](#4-verification-and-named-tests) | 2026-12-03 (`tools/tillr/settings/lane_env.go`, `tools/tillr/settings/settings.go`) |
| <a id="D-LEV2"></a>[`D-LEV2`](#D-LEV2) | **Designer's decision (from an operator request); the owner may overturn it.** Read `[lanes.env]` exclusively from the trunk checkout (`<repoRoot>/.tillr.toml`), never from `<candidate.Worktree>/.tillr.toml`; export `TILLR_REPO_ROOT=<abs(s.Root)>` from `ProcessSteps.Run` ([`steps.go`](../../tools/tillr-drain/drain/steps.go)) for all runs whenever `s.Root != ""` and teach `Exec` ([`exec.go`](../../tools/tillr-run/run/exec.go)) to fall back to the linked worktree's `.git` common-dir parent before `triageRepoRoot`; and reload `Lanes.Env` live on trunk landings via `Loop.reloadSettingsOnLanding` ([`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)). **Pinned by:** `TestExecAppliesRepositoryLaneEnv` ([`environment_test.go`](../../tools/tillr-run/run/environment_test.go)), `TestSettingsReloadAppliesAndGuardsLaneEnv` ([`settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go)), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` (`tools/tillr-drain/drain/lane_env_test.go`). **Rejected:** reading `[lanes.env]` from unlanded candidate worktrees. | 2026-11-30, designer (from operator request) | [Section 2.2](#22-trunk-only-authority-and-repository-root-discovery-d-lev2), [Section 4](#4-verification-and-named-tests) | 2026-12-03 (`tools/tillr-run/run/exec.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/settings_reload.go`) |
| <a id="D-LEV3"></a>[`D-LEV3`](#D-LEV3) | **Designer's decision (from an operator request); the owner may overturn it.** Forbid `[lanes.env]` from setting `TILLR_*`, `__TILLR_*`, the harness durable-scratch variable, `BOARD_DRAIN_*`, `PATH`, `BASH_ENV`, `ENV`, `CDPATH`, `IFS`, `SHELLOPTS`, `BASHOPTS`, `LD_*`, `DYLD_*`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`, `GIT_*`, and secret-shaped keys (`AWS_ACCESS_KEY_ID*`, `AWS_SECRET_ACCESS_KEY*`, `AWS_SESSION_TOKEN*`, `AWS_BEARER_TOKEN_BEDROCK*`, `GITHUB_TOKEN`, `GH_TOKEN`, `COPILOT_*`, `*_API_KEY*`, `*_SECRET*`, `*_TOKEN*`, `*_PASSWORD*`, `*_PASSWD*`). On violation: `tillr-drain loop` and `tillr-drain loop --check` exit `2` naming `.tillr.toml` and `lanes.env.<KEY>` (`tillr-drain restart` settles as `refused`); the candidate gate refuses before landing; `reloadSettingsOnLanding` raises `settings-drift` and keeps prior valid settings; and `Exec` refuses via `ReadLaneEnv` before `claimLane` (`Externalf`, exit `4`) without leaking a lane lease or charging an item verdict. **Pinned by:** `TestLaneEnvSettings` (`tools/tillr/settings/lane_env_test.go`), `TestExecAppliesRepositoryLaneEnv` ([`environment_test.go`](../../tools/tillr-run/run/environment_test.go)), and `TestSettingsReloadAppliesAndGuardsLaneEnv` ([`settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go)). **Rejected:** allowing `[lanes.env]` to override the per-run scratch variable repository-wide, or silently ignoring forbidden keys. | 2026-11-30, designer (from operator request) | [Section 2.3](#23-denied-variable-names-and-loop-behavior-on-violation-d-lev3), [Section 4](#4-verification-and-named-tests) | 2026-12-03 (`tools/tillr/settings/lane_env.go`, `tools/tillr-run/run/exec.go`, `tools/tillr-drain/drain/settings_reload.go`) |
| <a id="D-LEV4"></a>[`D-LEV4`](#D-LEV4) | **Designer's decision (from an operator request); the owner may overturn it.** Support single-pass `${VAR}`, `${VAR:-default}`, and doubled-`$` literal escapes in `[lanes.env]` string values, resolved against the caller's environment snapshot *before* `Exec` replaces the run's scratch variable; allow the harness durable-scratch variable and ordinary caller variables as `${VAR}` sources while forbidding `TILLR_*`, `__TILLR_*`, and secret-shaped source names; reject bare `$` and malformed `${...}` at parse time; and omit (plus strip any inherited value of) target keys whose `${VAR}` has no fallback and is unset in the caller. **Pinned by:** `TestLaneEnvSettings` (`tools/tillr/settings/lane_env_test.go`), `TestExecAppliesRepositoryLaneEnv` ([`environment_test.go`](../../tools/tillr-run/run/environment_test.go)), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` (`tools/tillr-drain/drain/lane_env_test.go`). **Rejected:** shell/command expansion, recursive expansion, substituting `""` for unset `${VAR}` without `:-default`, or allowing secret source interpolation. | 2026-11-30, designer (from operator request) | [Section 2.4](#24-referencing-the-callers-environment-d-lev4), [Section 4](#4-verification-and-named-tests) | 2026-12-03 (`tools/tillr/settings/lane_env.go`, `tools/tillr-run/run/exec.go`) |
| <a id="D-LEV5"></a>[`D-LEV5`](#D-LEV5) | **Designer's decision (from an operator request); the owner may overturn it.** Without adding new `{{...}}` brief-template placeholders, append a sorted `[lanes.env]` summary block to `{{FACTS}}` (`## Facts carried`) during staging ([`stage.go`](../../tools/tillr-drain/drain/stage.go), [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) whenever `[lanes.env]` is non-empty, stating each exported variable's resolved value (or why it was omitted when a caller `${VAR}` was unset) and reminding the worker that its run scratch variable remains `<durableDir>` and external paths sit outside the worktree commit fence. **Pinned by:** `TestStageBriefReportsDeclaredLaneEnv` ([`stage_test.go`](../../tools/tillr-drain/drain/stage_test.go)) and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` (`tools/tillr-drain/drain/lane_env_test.go`). **Rejected:** adding a new `{{LANE_ENV}}` template placeholder that breaks custom `[brief] template` files, or exporting `[lanes.env]` silently without telling the worker in `brief.md`. | 2026-11-30, designer (from operator request) | [Section 2.5](#25-how-the-brief-tells-the-worker-what-was-set-d-lev5), [Section 4](#4-verification-and-named-tests) | 2026-12-03 (`tools/tillr/settings/lane_env.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-drain/drain/plain_stage.go`, `tools/tillr-drain/drain/alert_triage.go`) |

---

## Open Questions

None. All five decisions ([`D-LEV1`](#D-LEV1) through [`D-LEV5`](#D-LEV5)) were settled by the designer from an operator request and may be overturned by the owner.
