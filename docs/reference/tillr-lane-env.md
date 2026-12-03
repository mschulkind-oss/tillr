---
title: "Repository-declared lane environment variables"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: f0adb34e5a2b84e477af59a1fe7996d020fe9b24
covers:
  - tools/tillr/settings/lane_env.go
  - tools/tillr/settings/settings.go
  - tools/tillr-run/run/exec.go
  - tools/tillr-drain/drain/steps.go
  - tools/tillr-drain/drain/settings_reload.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/plain_stage.go
  - tools/tillr-drain/drain/alert_triage.go
tags:
  - tillr
  - lanes
  - env
  - settings
  - run
  - drain
  - reference
summary: "How a repository declares lane environment variables once under [lanes.env] in its trunk .tillr.toml, with trunk-only authority, bounded single-pass caller-environment interpolation, a hard denylist of Tillr, scratch, shell, Git, and credential variable names, live reload with settings-drift alarms, and a deterministic summary block in staged worker briefs."
related:
  - ./tillr-restart.md
  - ./authority-not-approval.md
  - ../design/tillr-shared-install-paths.md
  - ../design/tillr-lane-shims.md
  - ../design/tillr-native-agent-backend.md
  - ../design/tillr-vocabulary.md
vantage:
  status-chip: true
---

# Repository-declared lane environment variables

**Status:** Verified 2026-12-03 against `f0adb34e5a2b84e477af59a1fe7996d020fe9b24` (built in
`4858016d`). Five designer's decisions from an operator request
([`D-LEV1`](#D-LEV1)–[`D-LEV5`](#D-LEV5)) are preserved in
[Why it's this way](#6-why-its-this-way) and remain open to owner overturn.

A repository declares environment variables once under `[lanes.env]` in its trunk `.tillr.toml`.
`tillr-run` snapshots the caller's environment before replacing the run's scratch variable, resolves
bounded `${VAR}` / `${VAR:-default}` references in a single pass, and exports the resolved variables
into every lane worker while keeping each run's own scratch directory isolated. Staging appends a
sorted summary block to `## Facts carried` in `brief.md` whenever `[lanes.env]` is non-empty.

| Component | Lives in |
| :--- | :--- |
| `[lanes.env]` parsing, key/source validation, single-pass resolution, and brief formatting | [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go) (`ReadLaneEnv`, `ParseLaneEnv`, `ValidateLaneEnvKey`, `ValidateLaneEnvSource`, `ResolveLaneEnv`, `LookupEnv`, `FormatLaneEnvBriefSection`) |
| `Settings.Lanes.Env` decoding and startup logging | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`Lanes.Env`, `read`, `Settings.StartupLine`) |
| Trunk root discovery, pre-claim validation, caller snapshotting, and child env assembly | [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) (`resolveExecRepoRoot`, `Exec`) |
| `TILLR_REPO_ROOT` propagation for landing and non-landing runs | [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`ProcessSteps.Run`) |
| Live `.tillr.toml` reload and `settings-drift` alarm on trunk landings | [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) (`Loop.reloadSettingsOnLanding`, `recordUnreadableSettings`) |
| Staged brief `## Facts carried` summary | [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) (`appendLaneEnvFacts`, `LaneStager.Stage`), [`tools/tillr-drain/drain/plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go) (`LaneStager.stagePlain`), [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) (`Loop.stageTriageBrief`) |

**Reads with:** [`tillr-restart.md`](./tillr-restart.md) (`tillr-drain loop --check` and live
`.tillr.toml` reload), [`authority-not-approval.md`](./authority-not-approval.md) (terms),
[`tillr-shared-install-paths.md`](../design/tillr-shared-install-paths.md) (`[lanes] protected_paths`
precedent in `.tillr.toml` and `Exec`), [`tillr-lane-shims.md`](../design/tillr-lane-shims.md)
(preventative run boundaries), and
[`tillr-native-agent-backend.md`](../design/tillr-native-agent-backend.md)
([`D-NAB4`](../design/tillr-native-agent-backend.md#D-NAB4) credential scrubbing).

**Terms:**

- **Lane worker:** an isolated agent execution working one item node inside a per-item Git worktree
  ([`tillr-vocabulary.md`](../design/tillr-vocabulary.md#5-the-words)).
- **Trunk:** the repository's landing branch (default `main`).
- **Scratch:** each run's isolated durable directory `<laneDir>/scratch/<run_id>` created by
  `ScratchDir` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go).
- **The harness durable-scratch variable:** the process environment variable spelled out in the
  fenced specimens below, which tells adapters, extensions, and test runners where per-run durable
  scratch lives (kept inside fenced specimens per
  [`scratch.json`](../../tools/gate/checks/scratch.json)).
- **The whale:** the coordinating AI session operating Tillr on the owner's behalf
  ([`authority-not-approval.md`](./authority-not-approval.md#terms)).

---

## 1. Declaration and parsing (`[lanes.env]`)

Repositories declare lane environment variables under the `[lanes.env]` table in `.tillr.toml`
(`lanes.env.<NAME> = "<value>"`):

```toml
[lanes]
express = 2
protected_paths = ["~/.local/bin"]

[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}"
REPO_TOOL_MODE = "shared"
```

- **Full settings decode (`settings.Read`):** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)
  decodes `lanes.env` through `parseLaneEnv` into `Settings.Lanes.Env` (`map[string]string`), so
  `tillr-drain loop`, `tillr-drain loop --check`, `tillr-drain restart`, the candidate gate, and
  `Loop.reloadSettingsOnLanding` all validate `[lanes.env]` in one pass.
- **Targeted runner decode (`settings.ReadLaneEnv` / `settings.ParseLaneEnv`):**
  [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go) decodes only
  `[lanes.env]` from `<root>/.tillr.toml` and ignores unrelated top-level tables so `tillr-run`
  continues to launch cleanly if another `.tillr.toml` section gains keys ahead of a `tillr-run`
  binary roll, while still failing closed on malformed TOML, a non-table `[lanes]` or `[lanes.env]`,
  non-string values, NUL (`\x00`) bytes, denied variable names, or invalid interpolation syntax.
- **Startup logging (`Settings.StartupLine`):** appends `lanes.env=[...]` with sorted key names
  (never values) only when `len(s.Lanes.Env) > 0`, leaving unset repositories' startup lines
  byte-identical.
- **Degenerate inputs:**
  - Absent `.tillr.toml`, absent `[lanes]`, or empty `[lanes.env]`: `ReadLaneEnv` returns `nil, nil`,
    `StartupLine()` is unchanged, `Exec` alters no extra environment entries, and `brief.md` carries
    no lane-environment block.
  - Empty string literal (`FOO = ""`): valid; exports `FOO=` into the child environment and lists
    `` `FOO=""` `` in `## Facts carried`.
  - Duplicate TOML keys under `[lanes.env]`: rejected by `go-toml/v2` during `settings.Read` and
    `ReadLaneEnv`.

---

## 2. Trunk-only authority, root discovery, and live reload

`[lanes.env]` is read exclusively from the repository's trunk checkout (`<repoRoot>/.tillr.toml`),
never from `<candidate.Worktree>/.tillr.toml`. Unlanded worker commits modifying `.tillr.toml` on a
lane branch cannot inject environment variables into subsequent `verify`, `review`, `test-run`, or
conflict-repair runs before the change passes the gate and lands on the trunk.

Two coordinated paths ensure `<repoRoot>/.tillr.toml` is found even when `--lane-root` sits outside
`<repo>/.tillr/lanes`:

1. **Drain step propagation (`ProcessSteps.Run`):**
   [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) strips any stale
   `TILLR_REPO_ROOT` and exports `TILLR_REPO_ROOT=<abs(s.Root)>` whenever `s.Root != ""`, for both
   landing and non-landing runs.
2. **Standalone `tillr-run exec` fallback (`resolveExecRepoRoot`):**
   [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) checks `TILLR_REPO_ROOT` first;
   when unset and `!nonLanding`, it calls `discoverGitCommonDir(workDir, env)` and, when
   `filepath.Base(commonDir) == ".git"`, uses `filepath.Dir(commonDir)` (the main trunk checkout
   owning the linked lane worktree) before falling back to `triageRepoRoot(laneRoot, env)`.

Once a `.tillr.toml` change lands on the trunk, `Loop.reloadSettingsOnLanding` in
[`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)
updates `l.cfg.PostLanding.Lanes.Env` (alongside `Lanes.ProtectedPaths`) in memory, and `tillr-run`
reads the updated `<repoRoot>/.tillr.toml` on the next run launch without restarting
`tillr-drain loop`.

---

## 3. Key denylist and violation handling

`ValidateLaneEnvKey` in [`tools/tillr/settings/lane_env.go`](../../tools/tillr/settings/lane_env.go)
requires every key in `[lanes.env]` to match `^[A-Za-z_][A-Za-z0-9_]*$` (case-preserving ASCII
syntax), map to a TOML string containing no NUL bytes, and avoid every reserved or credential-shaped
name class (matched case-insensitively against `strings.ToUpper(key)`). In particular, **the harness
durable-scratch variable itself may not be set or overridden in `[lanes.env]`**; repositories expose
the caller's durable directory under a second repository-chosen variable name instead
([Section 4](#4-caller-environment-interpolation-and-execution-ordering)).

| Denied target class | Why `[lanes.env]` forbids it |
| :--- | :--- |
| **Tillr runtime and shim contract** (`TILLR_*`, `__TILLR_*`) | Carries run/item/lane/node identity, `TILLR_ACCESS`, `TILLR_EVIDENCE_FILE`, `TILLR_PROGRESS_FILE`, `TILLR_SEAT_BASH_ENV`, and read-only shim pins ([`tillr-lane-shims.md`](../design/tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)); overriding any of them corrupts run accounting or confinement |
| **The harness durable-scratch variable** (exact name in fenced specification below) | Adapters (`run-pi`, `land.ts`, `obstacle.ts`, `no_change.ts`, `run-claude`), sub-agent session trees, and test runners write per-run state there (`ScratchDir` in [`exec.go`](../../tools/tillr-run/run/exec.go)); overriding it repository-wide collapses per-run scratch isolation across concurrent lanes (`Request.ScratchEnv = false` remains the single-run escape hatch) |
| **Legacy drain brief and session markers** (`BOARD_DRAIN_*`) | `BOARD_DRAIN_BRIEF`, `BOARD_DRAIN_RUN`, and `BOARD_DRAIN_SESSION` are adapter handoff markers |
| **Shell startup, lookup path, dynamic loader, home, temp, and agent-dir controls** (`PATH`, `BASH_ENV`, `ENV`, `CDPATH`, `IFS`, `SHELLOPTS`, `BASHOPTS`, `LD_*`, `DYLD_*`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`) | Overriding `PATH`, `BASH_ENV`, `LD_PRELOAD`, or `DYLD_*` bypasses `$TILLR_SHIM_BIN` and `bash-shim.sh` ([`tillr-lane-shims.md`](../design/tillr-lane-shims.md#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)); overriding `HOME`, `TMPDIR`, `GOTMPDIR`, or `PI_CODING_AGENT_DIR` redirects harness authentication and compiler caches across lanes |
| **Git repository, ceiling, config, and hook controls** (`GIT_*`) | `installGitGuard` and `installTriageGuard` in [`tools/tillr-run/run/`](../../tools/tillr-run/run/) control `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, and `GIT_CEILING_DIRECTORIES`; `GIT_CONFIG_*`, `GIT_OBJECT_DIRECTORY`, `GIT_SSH_COMMAND`, `GIT_EXEC_PATH`, and `GIT_TEMPLATE_DIR` can redirect commits, hooks, or identity checks |
| **Credentials and secrets** (`AWS_ACCESS_KEY_ID*`, `AWS_SECRET_ACCESS_KEY*`, `AWS_SESSION_TOKEN*`, `AWS_BEARER_TOKEN_BEDROCK*`, `GITHUB_TOKEN`, `GH_TOKEN`, `COPILOT_*`, `*_API_KEY*`, `*_SECRET*`, `*_TOKEN*`, `*_PASSWORD*`, `*_PASSWD*`) | Tracked `.tillr.toml` must never carry or alias secrets ([`D-NAB4`](../design/tillr-native-agent-backend.md#D-NAB4), `native.IsSecretEnvKey` in [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go)), and every `[lanes.env]` value is rendered into `brief.md` ([Section 5](#5-staged-brief-summary)) |

Exact case-insensitive denylist enforced by `ValidateLaneEnvKey`:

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

**Enforcement at all four boundaries:**

1. **`tillr-drain loop` startup and `--check`:** `settings.Read` returns an error naming `.tillr.toml`,
   `lanes.env.<KEY>`, and the violated rule (with an explicit remedy to expose `${...}` under a
   second variable name when `<KEY>` is the harness durable-scratch variable). `tillr-drain loop`
   writes the error to `stderr` and exits `2`; `tillr-drain restart` settles the restart request as
   `refused` without replacing the running loop
   ([`tillr-restart.md`](./tillr-restart.md#tillr-drain-restart-and-tillr-drain-loop---check)).
2. **Pre-merge candidate gate:** Any candidate branch editing `.tillr.toml` to introduce a forbidden
   `[lanes.env]` key fails `settings.Read` during gate validation (`disabled-tests` in
   [`tools/gate/`](../../tools/gate/)) and is refused before landing.
3. **Live trunk reload (`Loop.reloadSettingsOnLanding`):** If a commit naming a forbidden key reaches
   the trunk outside the normal gate, `settings.Read(l.cfg.Root)` in
   [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) fails,
   `recordUnreadableSettings` logs the refusal, records a `settings-drift` alarm
   (`alarms.SettingsDriftKind`) naming `.tillr.toml` and `lanes.env.<KEY>`, and retains the prior
   valid in-memory `Settings`.
4. **`tillr-run exec` launch (`Exec`):** `Exec` in [`exec.go`](../../tools/tillr-run/run/exec.go)
   calls `settings.ReadLaneEnv(repoRoot)` **before `claimLane`**. Invalid `[lanes.env]` syntax or a
   forbidden key returns `Externalf("reading lane env: %v", err)` (exit `4`) before claiming a
   `lanes` row in SQLite or starting a child process, leaking zero lane leases and charging no
   verdict against the item.

---

## 4. Caller-environment interpolation and execution ordering

String values in `[lanes.env]` support bounded, single-pass interpolation of caller environment
variables evaluated against the incoming caller environment **before** `Exec` replaces the run's
scratch variable:

```toml
[lanes.env]
# 1. Direct caller reference (unset in caller -> target variable omitted & stripped):
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}/shared-tools"

# 2. Caller reference with literal fallback when unset or empty:
TOOL_CACHE_MODE = "${REPO_CACHE_MODE:-readonly}"

# 3. Literal dollar sign via doubled '$':
PRICE_FORMAT = "$$0.00"
```

- **Strict parse-time syntax (`parseLaneEnvTemplate`):** Every `$` must begin `$$`, `${VAR}`, or
  `${VAR:-default}`, where `VAR` matches `^[A-Za-z_][A-Za-z0-9_]*$` and `default` contains no
  unescaped `$` or nested `${` (`$$` is accepted inside `default`). Bare `$VAR`, `${VAR-default}`,
  `${VAR:=...}`, `$(...)`, backticks, trailing `$`, and unclosed `${` are rejected at parse time. No
  shell is invoked, and expanded values are never re-scanned.
- **Allowed and denied `${VAR}` source names (`ValidateLaneEnvSource`):**
  - Allowed: the harness durable-scratch variable and ordinary caller variables (`HOME`, `USER`,
    `XDG_*`, repository-specific caller variables).
  - Denied: `TILLR_*`, `__TILLR_*`, and the credential/secret pattern class (`GITHUB_TOKEN`,
    `GH_TOKEN`, `AWS_ACCESS_KEY_ID*`, `AWS_SECRET_ACCESS_KEY*`, `AWS_SESSION_TOKEN*`,
    `AWS_BEARER_TOKEN_BEDROCK*`, `COPILOT_*`, `*_API_KEY*`, `*_SECRET*`, `*_TOKEN*`, `*_PASSWORD*`,
    `*_PASSWD*`), preventing `.tillr.toml` from copying a caller credential into a benignly named
    child variable or printing it in `brief.md`.
- **Snapshot timing and precedence in `Exec`:**
  1. `Exec` captures `callerEnv := os.Environ()` before stripping `TILLR_*` keys and before
     rewriting the child's durable-scratch variable to `durableDir`.
  2. `settings.ResolveLaneEnv` evaluates `[lanes.env]` against `settings.LookupEnv(callerEnv, k)` in
     sorted target-key order in one pass, so entries cannot depend on each other's ordering.
  3. Resolved entries replace any inherited definition via `withoutEnv(env, entry.Name)` **before**
     `Exec` writes `TILLR_*`, the per-run scratch variable, `GIT_CEILING_DIRECTORIES`,
     `installGitGuard` / `installTriageGuard`, and `InstallLaneShims`, keeping Tillr's runtime pins
     last-writer-wins.
- **Unset caller variable behavior:** When `${VAR}` (without `:-default`) is unset in `callerEnv`
  (`LookupEnv` returns `("", false)`), `ResolveLaneEnv` marks the entry `SkippedUnset: true` with
  `MissingVar: VAR` instead of substituting `""`, and `Exec` strips any inherited definition of the
  target key. That avoids collapsing `"${...}/shared-tools"` to `"/shared-tools"`. When `VAR` is
  set to `""` in `callerEnv`, `${VAR}` expands to `""`, whereas `${VAR:-default}` substitutes
  `default` (POSIX `:-` semantics).
- **Concurrency, `Resume`, and `SessionTurn`:** `ResolveLaneEnv` is pure over immutable
  declarations and a per-call environment slice; continued runs (`Resume`, `SessionTurn`) build
  `cmd.Env` through `Exec` and receive the same `[lanes.env]` exports.
- **Boundary with `OutOfFence` and `[lanes] protected_paths`:** `[lanes.env]` only populates process
  environment variables; it never widens `fence.txt`, `OutOfFence(durableDir)`, `TakeBoundary`, or
  `paths.sh` ([`tillr-shared-install-paths.md`](../design/tillr-shared-install-paths.md)). Pairing
  `[lanes.env]` with `[lanes] protected_paths` exposes a shared directory by variable name while
  refusing shimmed writes to it.

---

## 5. Staged brief summary

Without adding new `{{...}}` brief-template placeholders, `appendLaneEnvFacts` in
[`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) (called from
`LaneStager.Stage`, `LaneStager.stagePlain` in
[`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), and `Loop.stageTriageBrief` in
[`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) reads `<root>/.tillr.toml` via
`settings.ReadLaneEnv`, resolves it against `os.LookupEnv`, and appends
`settings.FormatLaneEnvBriefSection(resolved, durableDir)` to `{{FACTS}}` (`## Facts carried`)
whenever `[lanes.env]` is non-empty. When `FACTS` is otherwise empty, `"None carried:..."`, or
`"(none)"`, the section replaces that placeholder; otherwise it appends after `\n\n`. When
`[lanes.env]` is absent or empty, `brief.md` is unchanged.

Values are quoted with `strconv.Quote` so multiline or special values remain single-line and cannot
inject Markdown headings or `<!-- tillr: ... -->` directives into `brief.md`:

```markdown
Repository lane environment (declared in `.tillr.toml` `[lanes.env]`):
- `REPO_TOOL_MODE="shared"` (exported from `.tillr.toml` `[lanes.env]`)
- `SHARED_DURABLE_DIR="/workspace/.shared-durable/shared-tools"` (exported from `.tillr.toml` `[lanes.env]`)
- `OPTIONAL_ENDPOINT`: not set in this run (`OPTIONAL_HOST` was unset in the caller environment; declared in `.tillr.toml` `[lanes.env]`)
Note: `YOLO_DURABLE_DIR` remains this run's isolated scratch directory (`<durableDir>`); any external path named above is outside the target worktree's tracked commit fence.
```

---

## 6. Why it's this way

### 6.1 The 2026-11-28 consumer incident

On 2026-11-28 at 01:37 ET in a consumer repository operated by the whale, repository tools stored
shared state under the caller's durable-scratch variable. Because `Exec` replaced that variable with
each lane's empty per-run scratch directory (`<laneDir>/scratch/<run_id>`), tools invoked inside
lanes saw empty state: three workers ended blocked in one night, two others reconstructed the path
on their own, and the operator had to file a separate setup-script item because filed request text
carries no lane-environment setup. `Request.ScratchEnv = false` is per-request and collapses per-run
scratch isolation across concurrent lanes, so a trunk-declared `[lanes.env]` mechanism with
pre-replacement caller interpolation was introduced instead.

### 6.2 Decision provenance (designer's decisions; owner may overturn)

| ID | Decision | Provenance & pinning tests |
| :--- | :--- | :--- |
| <a id="D-LEV1"></a>[`D-LEV1`](#D-LEV1) | Declare per-repository lane environment variables once under `[lanes.env]` in `.tillr.toml`, parsed by `settings.Read` and targeted `settings.ReadLaneEnv` / `ParseLaneEnv`, logging sorted key names (never values) in `Settings.StartupLine()` when non-empty. **Rejected:** a separate `.tillr.env` / `config/tillr/lane.env` file; repeating per-request `ScratchEnv` or `env_refs`. | Designer's decision from operator request (2026-11-30; built in `4858016d`; owner may overturn). **Pinned by:** `TestLaneEnvSettings` ([`tools/tillr/settings/lane_env_test.go`](../../tools/tillr/settings/lane_env_test.go)) and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` ([`tools/tillr-drain/drain/lane_env_test.go`](../../tools/tillr-drain/drain/lane_env_test.go)). |
| <a id="D-LEV2"></a>[`D-LEV2`](#D-LEV2) | Read `[lanes.env]` exclusively from the trunk checkout (`<repoRoot>/.tillr.toml`), never from `<candidate.Worktree>/.tillr.toml`; export `TILLR_REPO_ROOT=<abs(s.Root)>` from `ProcessSteps.Run` for all runs whenever `s.Root != ""`, fall back in `Exec` (`resolveExecRepoRoot`) to the linked worktree's `.git` common-dir parent before `triageRepoRoot`, and reload `Lanes.Env` live on trunk landings via `Loop.reloadSettingsOnLanding`. **Rejected:** reading `[lanes.env]` from unlanded candidate worktrees. | Designer's decision from operator request (2026-11-30; built in `4858016d`; owner may overturn). **Pinned by:** `TestExecAppliesRepositoryLaneEnv` ([`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go)), `TestSettingsReloadAppliesAndGuardsLaneEnv` ([`tools/tillr-drain/drain/settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go)), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` ([`tools/tillr-drain/drain/lane_env_test.go`](../../tools/tillr-drain/drain/lane_env_test.go)). |
| <a id="D-LEV3"></a>[`D-LEV3`](#D-LEV3) | Forbid `[lanes.env]` from setting `TILLR_*`, `__TILLR_*`, the harness durable-scratch variable, `BOARD_DRAIN_*`, `PATH`, `BASH_ENV`, `ENV`, `CDPATH`, `IFS`, `SHELLOPTS`, `BASHOPTS`, `LD_*`, `DYLD_*`, `HOME`, `TMPDIR`, `GOTMPDIR`, `PI_CODING_AGENT_DIR`, `GIT_*`, and secret-shaped keys. Fail closed at `tillr-drain loop` / `--check` (exit `2`, `restart` `refused`), candidate gate, live reload (`settings-drift` alarm retaining prior settings), and `Exec` pre-`claimLane` (`Externalf`, exit `4`). **Rejected:** allowing `[lanes.env]` to override the per-run scratch variable repository-wide, or silently ignoring forbidden keys. | Designer's decision from operator request (2026-11-30; built in `4858016d`; owner may overturn). **Pinned by:** `TestLaneEnvSettings` ([`tools/tillr/settings/lane_env_test.go`](../../tools/tillr/settings/lane_env_test.go)), `TestExecAppliesRepositoryLaneEnv` ([`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go)), and `TestSettingsReloadAppliesAndGuardsLaneEnv` ([`tools/tillr-drain/drain/settings_reload_test.go`](../../tools/tillr-drain/drain/settings_reload_test.go)). |
| <a id="D-LEV4"></a>[`D-LEV4`](#D-LEV4) | Support single-pass `${VAR}`, `${VAR:-default}`, and `$$` literal escapes evaluated against `callerEnv := os.Environ()` before scratch replacement; allow the harness durable-scratch variable and ordinary caller variables as sources while forbidding `TILLR_*`, `__TILLR_*`, and secret-shaped sources; reject bare `$` and malformed `${...}` at parse time; omit and strip target keys whose `${VAR}` has no fallback and is unset in the caller. **Rejected:** shell/command expansion, recursive expansion, substituting `""` for unset `${VAR}` without `:-default`, or allowing secret source interpolation. | Designer's decision from operator request (2026-11-30; built in `4858016d`; owner may overturn). **Pinned by:** `TestLaneEnvSettings` ([`tools/tillr/settings/lane_env_test.go`](../../tools/tillr/settings/lane_env_test.go)), `TestExecAppliesRepositoryLaneEnv` ([`tools/tillr-run/run/environment_test.go`](../../tools/tillr-run/run/environment_test.go)), and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` ([`tools/tillr-drain/drain/lane_env_test.go`](../../tools/tillr-drain/drain/lane_env_test.go)). |
| <a id="D-LEV5"></a>[`D-LEV5`](#D-LEV5) | Without adding new `{{...}}` brief-template placeholders, append a sorted `[lanes.env]` summary block to `{{FACTS}}` (`## Facts carried`) during staging whenever `[lanes.env]` is non-empty, stating each exported variable's quoted value (or why it was omitted when a caller `${VAR}` was unset) and reminding the worker that its run scratch variable remains `<durableDir>` and external paths sit outside the worktree commit fence. **Rejected:** adding a new `{{LANE_ENV}}` template placeholder that breaks custom `[brief] template` files, or exporting `[lanes.env]` silently without telling the worker in `brief.md`. | Designer's decision from operator request (2026-11-30; built in `4858016d`; owner may overturn). **Pinned by:** `TestStageBriefReportsDeclaredLaneEnv` ([`tools/tillr-drain/drain/stage_test.go`](../../tools/tillr-drain/drain/stage_test.go)) and `TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns` ([`tools/tillr-drain/drain/lane_env_test.go`](../../tools/tillr-drain/drain/lane_env_test.go)). |
