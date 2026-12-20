---
title: "Repository-declared shared install paths that lane workers may not write"
status: accepted
stage: CURRENT
verified: 2026-12-20
verified_commit: 98dca32c183193dc0dc46c4dc4de9defdf707481
covers:
  - tools/tillr/settings/settings.go
  - tools/tillr-run/run/exec.go
  - tools/tillr-run/run/lane_shims.go
  - tools/tillr-run/shims/lib/paths.sh
  - tools/tillr-run/shims/lib/shim-lib.sh
  - tools/tillr-drain/drain/settings_reload.go
tags:
  - tillr
  - lanes
  - shims
  - settings
  - run
  - safety
  - reference
summary: "How a repository declares additional shared install directories under [lanes] protected_paths in its trunk .tillr.toml, how tillr-run resolves and pins them into read-only config.env (TILLR_PROTECTED_PATHS), how paths.sh refuses shimmed writes with a remedy naming the setting, and where the advisory PATH-shim boundary ends."
related:
  - ./tillr-lane-shims.md
  - ./tillr-lane-env.md
  - ./authority-not-approval.md
  - ../design/tillr-vocabulary.md
vantage:
  status-chip: true
---

# Repository-declared shared install paths that lane workers may not write

**Status:** Verified 2026-12-20 against `98dca32c183193dc0dc46c4dc4de9defdf707481`. One designer's
decision from an operator request ([`D-SIP1`](#D-SIP1)) is preserved in
[Why it's this way](#5-why-its-this-way) and remains open to owner overturn.

A repository declares shared install directories outside its checkout — such as `~/.local/bin`,
`/usr/local/bin`, or `../shared/bin` — under `[lanes] protected_paths` (`lanes.protected_paths`) in
its trunk `.tillr.toml`. `tillr-run` reads those declarations before claiming a lane lease,
canonicalizes them per run into the read-only shim pin file (`TILLR_PROTECTED_PATHS` in
`config.env`), and enforces them in the preventative path-guarded lane shims (`install`, `cp`, `mv`,
`ln`, `rm`, and `truncate`) with an exit-`1` refusal naming `.tillr.toml` and
`[lanes] protected_paths`.

| Component | Lives in |
| :--- | :--- |
| `[lanes] protected_paths` parsing, validation, targeted reader, and startup log | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`Lanes.ProtectedPaths`, `Read`, `ReadLaneProtectedPaths`, `ParseLaneProtectedPaths`, `parseLaneProtectedPaths`, `Settings.StartupLine`) |
| Pre-claim settings load and shim-spec wiring | [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) (`Exec`) |
| Per-run canonicalization and read-only `config.env` pinning | [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) (`LaneShimSpec.ProtectedPaths`, `InstallLaneShims`, `ResolveProtectedPaths`, `canonicalWithExistingPrefix`) |
| Shim containment check, refusal message, and audit/bypass handling | [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh) (`shim_protected_path`, `shim__in_allowed`, `shim__paths_refuse`), [`tools/tillr-run/shims/lib/shim-lib.sh`](../../tools/tillr-run/shims/lib/shim-lib.sh) (`shim_guard`, `shim_refuse`, `shim_bypass`) |
| Live `.tillr.toml` reload on trunk landings | [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) (`Loop.reloadSettingsOnLanding`) |

**Reads with:** [`tillr-lane-shims.md`](./tillr-lane-shims.md) (preventative per-run shims,
command matrix, refusal/bypass rules, and Linux PID/mount confinement),
[`tillr-lane-env.md`](./tillr-lane-env.md) (`[lanes.env]` sibling setting in `.tillr.toml` that can
expose a shared directory by variable name while `[lanes] protected_paths` refuses shimmed writes to
it), and [`authority-not-approval.md`](./authority-not-approval.md#terms) (terms).

**Terms:**

- **Lane worker:** an isolated agent execution building one item inside a per-item Git worktree
  ([`tillr-vocabulary.md`](../design/tillr-vocabulary.md#5-the-words)).
- **Shim:** a preventative wrapper script prepended to `PATH` that checks a command's arguments
  before forwarding to the next binary on `PATH`
  ([`tillr-lane-shims.md`](./tillr-lane-shims.md#2-how-yolo-jail-shims-work-and-where-a-lane-differs)).
- **Scratch:** each run's isolated durable directory `<laneDir>/scratch/<run_id>`.
- **The whale:** the coordinating AI session operating Tillr on the owner's behalf
  ([`authority-not-approval.md`](./authority-not-approval.md#terms)).

---

## 1. Setting contract and validation

[`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) defines
`ProtectedPaths []string` on `type Lanes struct`, decoded from `[lanes] protected_paths`:

```toml
[lanes]
protected_paths = ["~/.local/bin", "/usr/local/bin", "../shared/bin"]
```

Validation rules enforced by `parseLaneProtectedPaths` (shared by `settings.Read`,
`settings.ReadLaneProtectedPaths`, and `settings.ParseLaneProtectedPaths`):

1. **Type:** must be a TOML array of strings (`[]` is valid and leaves `ProtectedPaths` empty).
2. **Entry syntax:** each element must be non-empty (`strings.TrimSpace(str) != ""`) and contain no
   NUL (`\x00`), carriage-return (`\r`), newline (`\n`), or glob wildcard (`*`, `?`) characters.
   Wildcards are rejected at parse time rather than treated literally because neither `shim_within`
   nor a Linux bind mount evaluates globs.
3. **Home prefix:** `~` and `~/...` are accepted and expand against the run's `HOME`; `~user`
   prefixes for other accounts are rejected so resolution never depends on `/etc/passwd` state.
4. **Targeted reader for `tillr-run`:** `settings.ReadLaneProtectedPaths(root)` reads only
   `<root>/.tillr.toml`'s `[lanes] protected_paths` and ignores unrelated tables and keys, so
   `tillr-run` stages shims cleanly even while another `.tillr.toml` section evolves ahead of a
   binary roll. When `.tillr.toml`, `[lanes]`, or `protected_paths` is absent, it returns `nil, nil`.
   An unreadable settings file (`ReadLaneProtectedPaths`) or malformed TOML
   (`ParseLaneProtectedPaths`) returns an error naming the file path; a non-table `[lanes]` returns
   an error naming the file path and `lanes` (`lanes: expected a table`); and an invalid
   `protected_paths` value (`parseLaneProtectedPaths`) returns an error naming the file path and
   `lanes.protected_paths`.
5. **Startup log and live reload:** `Settings.StartupLine()` appends
   `lanes.protected_paths=[...]` (compact JSON) only when `len(s.Lanes.ProtectedPaths) > 0`,
   leaving unset repositories' startup lines byte-identical. When a trunk landing changes
   `.tillr.toml` and it re-reads cleanly, `Loop.reloadSettingsOnLanding` in
   [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)
   refreshes `l.cfg.PostLanding.Lanes.ProtectedPaths` in memory.

---

## 2. Per-run canonicalization and `config.env` pinning

In [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), `Exec` resolves `repoRoot`
via `resolveExecRepoRoot` and, when `repoRoot != ""`, calls
`settings.ReadLaneProtectedPaths(repoRoot)` **before** `claimLaneWithExec`:

- An invalid or unreadable `[lanes] protected_paths` returns
  `Externalf("reading lane protected paths: %v", err)` before claiming any lane lease in SQLite.
- Because `Exec` reads `<repoRoot>/.tillr.toml` fresh on each run launch, a landed change to
  `[lanes] protected_paths` takes effect on the next dispatched run without restarting
  `tillr-drain`.

`Exec` passes the loaded slice into `InstallLaneShims` as `LaneShimSpec.ProtectedPaths`.
`ResolveProtectedPaths(repoRoot, raw, env)` in
[`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) normalizes configured
entries (skipping any entry that cannot be expanded) before writing `<DurableDir>/shims/config.env`:

1. Expands `~`, `~/`, and `~/...` against `HOME` in `env` (falling back to `os.UserHomeDir()`); if
   neither yields a non-empty home directory, those `~` / `~/...` entries are skipped rather than
   pinned (and any empty/whitespace, NUL/newline, or `~user` entries passed directly to
   `ResolveProtectedPaths` are likewise skipped).
2. Joins relative paths against `repoRoot` (converted via `filepath.Abs` when non-empty; otherwise
   resolved via `filepath.Abs`).
3. Canonicalizes symlinks across the longest existing ancestor prefix
   (`canonicalWithExistingPrefix`) while keeping normalized non-existent trailing components,
   matching `shim_phys` in `paths.sh` when a protected subdirectory has not been created yet.
4. When a configured entry itself is a symbolic link (`os.Lstat`) whose referent resolves via
   `filepath.EvalSymlinks`, emits both its resolved physical target and its parent-canonical link
   path (deduplicated) so both destination-following writes (`install`, `cp`, `ln`, `truncate`) and
   non-following unlinks or renames of the symlink itself (`rm`, `mv`) hit the rule. For a dangling
   symbolic link, `EvalSymlinks` on the full entry fails, so `canonicalWithExistingPrefix` falls
   back to the parent-canonical link path and deduplication emits only that link path (not the
   unresolved referent).

`InstallLaneShims` joins the resolved slice with `\n` into `TILLR_PROTECTED_PATHS` in the
mode-`0444` `config.env` file. Because `TILLR_PROTECTED_PATHS` is not in
`alwaysPinnedLaneShimKeys`, unset or empty repositories — or runs where every configured entry was
skipped (for example, only `~` / `~/...` entries with no resolved home directory) — omit the
`TILLR_PROTECTED_PATHS` line from `config.env` entirely. When `TILLR_PROTECTED_PATHS` is written to
`config.env`, because every shim sources `config.env` on entry (`shim-lib.sh`), a worker command
such as `TILLR_PROTECTED_PATHS="" install ...` cannot clear or override the pinned list.

---

## 3. Shim enforcement and refusal contract

In [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh),
`shim_protected_path` checks `TILLR_PROTECTED_PATHS` after shared Git state under
`$TILLR_REPO_COMMON_DIR`, `shim__in_allowed` (which permits `$TILLR_SCRATCH_DIR`,
`$TILLR_OUTPUT_DIR`, `$TILLR_LANE_ROOT/.caches`, and writable `$TILLR_TARGET_DIR`), `shim__in_spill`,
the `<lane-item-dir>/scout-fallback` carve-out, read-only target checks, `.tillr/`,
`$TILLR_LOOP_STORE`, sibling lanes under `$TILLR_LANE_ROOT`, and ancestor-of-target checks, and
ahead of the generic `$TILLR_REPO_ROOT` outside `$TILLR_TARGET_DIR` fallback:

- **Allowed-directory precedence:** running `shim__in_allowed` first ensures that even a broad
  entry (for example `"~"` when the workspace lives under `$HOME`) never locks a lane worker out of
  its own `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, `$TILLR_OUTPUT_DIR`, or shared caches.
- **Containment in both directions:** `paths.sh` splits `TILLR_PROTECTED_PATHS` on literal newlines
  with pathname globbing disabled (`set -f`, preserving spaces in directory names) and checks
  `shim_within "$__pp" "$__pp_p" || shim_within "$__pp_p" "$__pp"`. Creating or overwriting a file
  inside `~/.local/bin`, replacing `~/.local/bin` itself, and removing an ancestor such as
  `rm -rf ~/.local` are all refused.
- **Refusal message and audit log:** on a match, `shim__paths_refuse` invokes `shim_guard`
  (`rule: "protected-path"`), which — unless a post-denial `shim_bypass` is honored — calls
  `shim_refuse`
  ([`tools/tillr-run/shims/lib/shim-lib.sh`](../../tools/tillr-run/shims/lib/shim-lib.sh)) to print
  the two-line diagnostic to `stderr`, attempt a best-effort append of a `kind: "shim.refusal"`
  (`rule: "protected-path"`) record to `$TILLR_SHIM_LOG` (`shim__record ... || true`), and exit `1`
  even if the audit write fails:

```text
tillr-shim (<tool>/protected-path): refused in lane worker (<lane-id>, <run-id>): <target> is, or contains, a shared path protected by lanes.protected_paths ([lanes] protected_paths in .tillr.toml: <protected-entry>)
  Remedy: write lane-built binaries and artifacts under $TILLR_SCRATCH_DIR (for example $TILLR_SCRATCH_DIR/bin prepended to PATH) or $TILLR_TARGET_DIR instead of shared install paths; shared paths listed in .tillr.toml [lanes] protected_paths are off-limits to lane workers.
```

In accordance with `D-LS9` and [`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1) in
[`tillr-lane-shims.md`](./tillr-lane-shims.md#decision-ledger), `stderr` names `.tillr.toml` and
`[lanes] protected_paths` (`lanes.protected_paths`) without advertising a bypass variable, while
`shim_bypass` in `shim-lib.sh` retains post-denial audited bypass (`TILLR_SHIM_BYPASS_<TOOL>_PROTECTED_PATH`
carrying a non-empty, non-boolean prose reason) for the landing judge.

---

## 4. Advisory boundary and mount-confinement status

### 4.1 What the lane shims do and do not stop

`[lanes] protected_paths` enforced in `paths.sh` intercepts the path-guarded `PATH` shims:
`install`, `cp`, `mv`, `ln`, `rm`, and `truncate`.
That catches standard `Makefile`, `justfile`, and shell install recipes (`install -m 0755`, `cp`,
`ln -sf`, `rm -f`) before they mutate a shared directory and gives the worker an explicit
diagnostic naming `.tillr.toml` `[lanes] protected_paths`.

A `PATH` shim is **advisory** against any program or shell construct that writes without invoking
those shimmed commands on `PATH`
([`tillr-lane-shims.md`](./tillr-lane-shims.md#5-what-shims-cannot-stop-and-what-backs-them-up)):

1. **Direct file-opening programs and build tools:** shell output redirection
   (`> ~/.local/bin/tool`), `tee`, `dd`, `tar -C`, `rsync`, `go install` / `go build -o`,
   `cargo install`, `pip install`, compilers, linkers, and language runtimes (`python3`, `node`, Go
   programs) open or rename destination paths directly via `openat(2)` and `renameat2(2)`.
2. **Explicit binary paths:** invoking `/usr/bin/install` or `/bin/cp` by absolute path bypasses
   `$TILLR_SHIM_BIN` on `PATH`.

### 4.2 Current relationship to Linux mount confinement (`lane_confine.go`)

Per-run Linux PID/mount confinement in
[`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go) (`LaneConfinement`
and `laneMountOps`, implementing [`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3)) currently
bind-mounts `.tillr`, shared Git refs/gate state, and staged shims read-only, carving out the run's
writable directories and caches. It does **not** currently consume `LaneShimSpec.ProtectedPaths`
(verified on `98dca32c1831`: `rg -n 'ProtectedPaths' tools/tillr-run/run/lane_confine.go` returns
no matches, and `type LaneConfinement struct` carries no `ProtectedPaths` field).

Accordingly, on `HEAD`:

- `[lanes] protected_paths` is enforced solely by the Layer 2 user-space `PATH` shims (`paths.sh`),
  which run on every POSIX host and also cover not-yet-created subdirectories (`install -D`).
- `LaneShimSpec.ProtectedPaths` holds the raw configured entries from `.tillr.toml`, which
  `InstallLaneShims` canonicalizes through `ResolveProtectedPaths` into its local
  `resolvedProtected` slice. Under [`D-SIP1`](#D-SIP1), wiring kernel read-only bind-mounts for
  repository-declared protected paths into `LaneConfinement` / `laneMountOps` reuses that same
  `[lanes] protected_paths` setting (resolved via `ResolveProtectedPaths`) rather than adding a
  second configuration key, preserving the same allowed-directory precedence (read-only parent
  mounts before read-write re-binds of `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`,
  `$TILLR_OUTPUT_DIR`, and caches).

---

## 5. Why it's this way

### 5.1 Why `[lanes] protected_paths` was chosen over a per-lane tool directory

In repositories whose `Makefile`, `justfile`, or developer scripts copy built tools into a shared
bin directory (`~/.local/bin`, `~/go/bin`, `/usr/local/bin`, or `../shared/bin`), a lane worker
running that install step overwrites the live binary shared by the operator, the whale, and every
concurrent lane. Because `paths.sh` treats paths outside `$TILLR_REPO_ROOT` and `$TILLR_LANE_ROOT`
as writable so test suites can use `$TMPDIR` and tool caches freely, repositories needed a way to
declare additional off-limits paths.

An alternative — creating a per-lane tool directory under `<scratch>/bin`, prepending it to `PATH`,
and exporting an environment variable — was rejected because `PATH` governs executable *lookup*,
not write *destinations*: unmodified `install`, `cp`, `ln`, `Makefile` `PREFIX ?= $(HOME)/.local`,
`cargo install`, and `pip install --user` still write to the shared directory unless every build
script in the repository is rewritten.

### 5.2 Decision provenance (designer's decision; owner may overturn)

| ID | Decision | Provenance & implementation status |
| :--- | :--- | :--- |
| <a id="D-SIP1"></a>[`D-SIP1`](#D-SIP1) | **Designer's decision (from an operator request); the owner may overturn this.** Add `[lanes] protected_paths` (`lanes.protected_paths`, array of non-empty path strings without wildcards, newlines, or `~user` prefixes) to `.tillr.toml` via `settings.Read` and `settings.ReadLaneProtectedPaths`; resolve `~` / `~/...`, repository-relative paths, and longest-existing-prefix symlinks per run into read-only `config.env` (`TILLR_PROTECTED_PATHS`) in `tillr-run`; and enforce those paths in `shims/lib/paths.sh` (`install`, `cp`, `mv`, `ln`, `rm`, `truncate`) after `shim__in_allowed` with an exit-`1` refusal naming `lanes.protected_paths` (`[lanes] protected_paths` in `.tillr.toml`). State explicitly that `PATH` shims are advisory against programs or shell redirections that open destination files directly without invoking the shimmed commands, and let [`tillr-lane-shims.md`](./tillr-lane-shims.md#OQ-LS3) Task `t4` consume the same `LaneShimSpec.ProtectedPaths` slice for `CLONE_NEWNS` read-only bind-remounts rather than introducing a second setting. **Evidence:** `PATH` governs executable lookup rather than write destinations, so a scratch bin directory on `PATH` fails to intercept `install`, `cp`, `ln`, hardcoded `Makefile`/`justfile` `PREFIX` paths, `cargo install`, or `pip install --user`; unset repositories omit `TILLR_PROTECTED_PATHS` from `config.env` and behave identically to before; checking `shim__in_allowed` first matches Task `t4`'s read-write re-bind order. **Rejected:** a declared per-lane tool directory created under item scratch, prepended to `PATH`, and exported (`PATH` does not redirect explicit install destinations and requires rewriting build scripts to read a Tillr-specific env var); introducing a separate mount-only path setting in Task `t4`. | 2026-11-30, designer (from an operator request; owner may overturn). **Implementation status on `98dca32c1831`:** settings validation, per-run `config.env` pinning, and Layer 2 `paths.sh` enforcement are built and pinned by `TestLaneProtectedPathsSettings` ([`tools/tillr/settings/express_test.go`](../../tools/tillr/settings/express_test.go)), `TestProtectedSharedInstallPathsShimRules`, and `TestExecLoadsProtectedPathsFromRepoSettingsAndUnsetUnchanged` ([`tools/tillr-run/run/lane_shims_rules_test.go`](../../tools/tillr-run/run/lane_shims_rules_test.go)); the Task `t4` `CLONE_NEWNS` read-only bind-remount directive is not yet wired into `LaneConfinement` / `laneMountOps` ([`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go), see [Section 4.2](#42-current-relationship-to-linux-mount-confinement-lane_confinego)). |
