---
title: "Repository-declared shared install paths that lane workers may not write"
status: accepted
stage: BUILT
created: 2026-11-30
updated: 2026-11-30
depends-on:
  - ./tillr-lane-shims.md
  - ./tillr-lane-shims-plan.md
---

# Repository-declared shared install paths that lane workers may not write

**Status:** 2026-11-30, built in this commit ([`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go), and [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh)).
**Needs your ruling:** None — the Decision Ledger holds one designer's decision ([`D-SIP1`](#D-SIP1)), which the owner may overturn.

A **lane worker** (an isolated agent execution building one item inside a per-item Git worktree; see [the vocabulary](./tillr-vocabulary.md#5-the-words)) runs with preventative **shims** (thin wrapper scripts prepended to `PATH` that check a command's arguments before forwarding to the real binary; see [`tillr-lane-shims.md`](./tillr-lane-shims.md#2-how-yolo-jail-shims-work-and-where-a-lane-differs)). Those shims already protect Tillr's own state, sibling lanes, and the repository's **trunk** checkout (the main landing branch), yet a repository had no way to protect shared install directories outside its checkout — such as `~/.local/bin` or `/usr/local/bin` — from lane workers running `install`, `cp`, `mv`, `ln`, `rm`, or `truncate`. This design adds `[lanes] protected_paths` (`lanes.protected_paths`) to `.tillr.toml` ([`D-SIP1`](#D-SIP1)), enforces those paths in the lane shims with a refusal naming the setting, states what `PATH` shims cannot block on their own, and defines how the queued per-run Linux **mount namespace** task ([`tillr-lane-shims-plan.md` Task `t4`](./tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup)) consumes the same resolved list without overlap.

---

## 1. Problem: Shared Install Directories Outside the Checkout

In [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh), `shim_protected_path` refuses writes by `rm`, `mv`, `cp`, `ln`, `install`, and `truncate` to a fixed set of Tillr-owned paths: `.git/tillr-gate`, `.git/refs/tillr`, repository lock files, `.git/hooks`, `.git/worktrees` outside the run's **scratch** directory (per-run temporary storage at `<lane>/scratch/<run-id>`), `.tillr/`, sibling lanes under `$TILLR_LANE_ROOT`, and `$TILLR_REPO_ROOT` outside `$TILLR_TARGET_DIR` ([`tillr-lane-shims.md` §3](./tillr-lane-shims.md#3-which-commands-get-a-shim-and-what-each-refuses)).

Everything outside `$TILLR_REPO_ROOT` and `$TILLR_LANE_ROOT` is treated as writable by `paths.sh` so test suites can use `$TMPDIR` and tool caches freely. In repositories whose `Makefile`, `justfile`, or developer scripts copy built tools into a machine- or user-shared bin directory (`~/.local/bin`, `~/go/bin`, `/usr/local/bin`, or `../shared/bin`), a lane worker that invokes that install step overwrites the live binary shared by the operator, **the whale** (the coordinating AI session operating Tillr on the owner's behalf; see [`authority-not-approval.md`](../reference/authority-not-approval.md#terms)), and every concurrent lane.

---

## 2. Choosing Protected Shared Paths Over a Per-Lane Tool Directory

The operator request asked the designer to choose one of two mechanisms:

- **Option A (`[lanes] protected_paths`, chosen in [`D-SIP1`](#D-SIP1)):** a tracked `.tillr.toml` setting listing additional protected paths that the lane shims enforce for lane workers with a refusal naming the setting.
- **Option B (per-lane tool directory on `PATH`, rejected in [`D-SIP1`](#D-SIP1)):** a declared per-lane tool directory created under the item's scratch directory, placed first on the worker's `PATH`, and exported so build scripts install there.

| Dimension | Option A: `.tillr.toml` `[lanes] protected_paths` (chosen) | Option B: Per-lane scratch tool directory on `PATH` (rejected) |
|---|---|---|
| **Stops unmodified `install` / `cp` / `ln` to `~/.local/bin` or `/usr/local/bin`** | **Yes:** `paths.sh` inspects destination and removal operands against `TILLR_PROTECTED_PATHS` and refuses with exit `1` | **No:** `PATH` controls where shells *find* executables, not where `install`, `cp`, `ln`, `Makefile` `PREFIX ?= $(HOME)/.local`, `cargo install`, or `pip install --user` *write* them |
| **Works without rewriting repository build scripts** | **Yes:** existing `Makefile`, `justfile`, and shell install recipes fail closed if invoked in a lane | **No:** build scripts only install into an exported variable (such as `TILLR_TOOL_DIR`) after every script in the repository is edited to honor it |
| **Behavior when a worker genuinely needs a lane-built binary** | Refusal `Remedy:` points directly to `$TILLR_SCRATCH_DIR` (for example `mkdir -p "$TILLR_SCRATCH_DIR/bin"` on `PATH`) or `$TILLR_TARGET_DIR` | Pre-creates an empty directory for every run even when `99%` of runs build no custom tool |
| **Composition with Linux mount namespaces ([Task `t4`](./tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup))** | **Direct:** Task `t4` bind-mounts the exact same `LaneShimSpec.ProtectedPaths` entries read-only | **Orthogonal and incomplete:** even with `<scratch>/bin` on `PATH`, Task `t4` would still lack a repository-declared list of host paths to bind-mount read-only |
| **Unset repositories** | Zero change: no `TILLR_PROTECTED_PATHS` pin, no extra directories | Either requires opt-in configuration anyway or alters `PATH` and scratch layout |

Option A is chosen ([`D-SIP1`](#D-SIP1)) because the failure to prevent is an unintended write to a shared destination path, and `PATH` ordering does not govern write destinations.

---

## 3. Setting Contract, Path Resolution, and Shim Refusal

### 3.1 `.tillr.toml` setting (`[lanes] protected_paths`)

[`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) extends `type Lanes struct` with `ProtectedPaths []string`, parsed from `[lanes] protected_paths`:

```toml
[lanes]
express = 2
protected_paths = ["~/.local/bin", "/usr/local/bin", "../shared/bin"]
```

Validation rules (`parseLaneProtectedPaths` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), shared by `settings.Read`, `settings.ReadLaneProtectedPaths`, and `settings.ParseLaneProtectedPaths`):

1. **Type:** must be a TOML array of strings (`[]` is valid and leaves `ProtectedPaths` empty).
2. **Entry syntax:** each element must be non-empty (`strings.TrimSpace(str) != ""`) and contain no NUL (`\x00`), carriage-return (`\r`), newline (`\n`), or glob wildcard (`*`, `?`) characters. Wildcards are rejected at parse time rather than treated as literal characters because neither `shim_within` nor a Linux **bind mount** (a kernel mount mapping an existing directory or file onto a mount point) evaluates globs.
3. **Home prefix:** `~` and `~/...` are accepted and expand against the run's `HOME`; `~user` prefixes for other accounts are rejected so resolution never depends on `/etc/passwd` state inside a container.
4. **Targeted reader for `tillr-run`:** `settings.ReadLaneProtectedPaths(root)` reads only `<root>/.tillr.toml`'s `[lanes] protected_paths` (mirroring `settings.ReadChecksDir`), ignoring unrelated tables so `tillr-run` continues to stage shims cleanly while another `.tillr.toml` table evolves. When `.tillr.toml`, `[lanes]`, or `protected_paths` is absent, `ReadLaneProtectedPaths` returns `nil, nil`. Malformed TOML, a non-table `[lanes]`, or an invalid `protected_paths` entry returns an error naming the file and `lanes.protected_paths`.
5. **Startup log:** `Settings.StartupLine()` appends `lanes.protected_paths=[...]` (JSON-encoded) only when `len(s.Lanes.ProtectedPaths) > 0`, leaving unset repositories' startup lines byte-identical.

### 3.2 Per-run canonicalization and read-only `config.env` pinning

In [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), `Exec` calls `settings.ReadLaneProtectedPaths(repoRoot)` before `claimLane`. Two properties follow:

- An invalid `[lanes] protected_paths` value in `.tillr.toml` fails the run cleanly before any lane lease is claimed in SQLite.
- Because `tillr-run exec` reads `<repoRoot>/.tillr.toml` fresh on each run launch, landing a `.tillr.toml` change to `[lanes] protected_paths` takes effect on the next dispatched run without restarting `tillr-drain`.

`ResolveProtectedPaths(repoRoot, raw, env)` in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) normalizes every configured entry before writing `<scratch>/shims/config.env`:

1. Expands `~` and `~/...` against `HOME` in `env` (falling back to `os.UserHomeDir()`).
2. Joins relative paths against `repoRoot` (`TILLR_REPO_ROOT`, or the repository root derived from `opts.LaneRoot`).
3. Resolves symlinks across the longest existing ancestor prefix (`canonicalWithExistingPrefix`) while keeping normalized non-existent trailing components, matching `shim_phys` in `paths.sh` when a protected subdirectory has not been created yet.
4. When the configured entry itself is a symbolic link, emits both its resolved physical target and its parent-canonical link path (deduplicated) so both target-following writes (`install`, `cp`, `ln`, `truncate` with `follow=1`) and non-following removals or renames of the symlink entry itself (`rm`, `mv` source with `follow=0`) hit the rule.

`InstallLaneShims` joins the resolved slice with `\n` into `TILLR_PROTECTED_PATHS` in the mode-`0444` `config.env` file (`pins` skips empty values, so unset repositories write no `TILLR_PROTECTED_PATHS` line). Because every shim sources `config.env` on entry (`shim-lib.sh`), a worker command such as `TILLR_PROTECTED_PATHS="" install ...` cannot clear or override the pinned list.

### 3.3 Shim enforcement and refusal message (`paths.sh`)

In [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh), `shim_protected_path` checks `TILLR_PROTECTED_PATHS` after `shim__in_allowed` and ahead of the generic `$TILLR_REPO_ROOT` fallback:

- **Allowed-directory precedence:** running `shim__in_allowed` first guarantees that even a broad entry (for example `"~"` when the workspace lives under `$HOME`) never locks a lane worker out of its own `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, or `$TILLR_OUTPUT_DIR`.
- **Containment in both directions:** `paths.sh` splits `TILLR_PROTECTED_PATHS` on literal newlines with pathname globbing disabled (`set -f`, preserving spaces inside directory names) and checks `shim_within "$__pp" "$__pp_p" || shim_within "$__pp_p" "$__pp"`. Creating or overwriting a file inside `~/.local/bin`, replacing `~/.local/bin` itself, and removing an ancestor such as `rm -rf ~/.local` are all refused.
- **Refusal message and audit log:** on a match, `shim__paths_refuse` exits `1`, appends a `kind: "shim.refusal"` (`rule: "protected-path"`) record to `$TILLR_SHIM_LOG`, and prints:

```text
tillr-shim (install/protected-path): refused in lane worker (<lane-id>, <run-id>): <target> is, or contains, a shared path protected by lanes.protected_paths ([lanes] protected_paths in .tillr.toml: <protected-entry>)
  Remedy: write lane-built binaries and artifacts under $TILLR_SCRATCH_DIR (for example $TILLR_SCRATCH_DIR/bin prepended to PATH) or $TILLR_TARGET_DIR instead of shared install paths; shared paths listed in .tillr.toml [lanes] protected_paths are off-limits to lane workers.
```

In accordance with `D-LS9` and [`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1) in [`tillr-lane-shims.md`](./tillr-lane-shims.md#decision-ledger), `stderr` names `.tillr.toml` and `[lanes] protected_paths` (`lanes.protected_paths`) without advertising a bypass variable, while `shim_guard` retains post-denial audit logging if a worker records a prose bypass reason for the landing judge.

---

## 4. Advisory Boundary of Shims and Fit with Per-Run Mount Namespaces

### 4.1 What the lane shims do and do not prevent

`[lanes] protected_paths` enforced in `paths.sh` intercepts invocations of the path-guarded `PATH` shims: `install`, `cp`, `mv`, `ln`, `rm`, and `truncate`. That catches standard `Makefile`, `justfile`, and shell install steps (`install -m 0755`, `cp`, `ln -sf`, `rm -f`) before they touch a shared directory and gives the worker an explicit explanation naming `.tillr.toml` `[lanes] protected_paths`.

A `PATH` shim is **advisory** against any program or shell construct that writes without invoking those shimmed commands on `PATH` ([`tillr-lane-shims.md` §5](./tillr-lane-shims.md#5-what-shims-cannot-stop-and-what-backs-them-up)):

1. **Direct file-opening programs and build tools:** shell output redirection (`> ~/.local/bin/tool`), `tee`, `dd`, `tar -C`, `rsync`, `go install` / `go build -o`, `cargo install`, `pip install`, compilers, linkers, and language runtimes (`python3`, `node`, Go programs) open or rename destination paths directly via `openat(2)` and `renameat2(2)` without spawning `install` or `cp`.
2. **Explicit binary paths:** invoking `/usr/bin/install` or `/bin/cp` by absolute path bypasses `$TILLR_SHIM_BIN` on `PATH`.

### 4.2 How `[lanes] protected_paths` fits Task `t4` without overlap

[`tillr-lane-shims-plan.md` Task `t4`](./tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup) (implementing [`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3)) queues per-run Linux **PID namespace** (process-ID isolation) and **mount namespace** (`CLONE_NEWNS`, per-process mount-table isolation) confinement in `tools/tillr-run`. `[lanes] protected_paths` ([`D-SIP1`](#D-SIP1)) and Task `t4` divide responsibility cleanly across one shared setting with zero duplicate configuration:

| Layer | Where it lives | What it owns | Behavior when namespaces are unavailable or path does not exist yet |
|---|---|---|---|
| **1. Configuration & canonicalization** | [`tools/tillr/settings`](../../tools/tillr/settings/settings.go) (`ReadLaneProtectedPaths`) + [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) (`ResolveProtectedPaths`, `LaneShimSpec.ProtectedPaths`) | Single source of truth for repository-declared protected paths | Always runs in `tillr-run` before worker launch |
| **2. User-space `PATH` shims (built here)** | `TILLR_PROTECTED_PATHS` in `config.env` + [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh) | Intercepts `install`, `cp`, `mv`, `ln`, `rm`, and `truncate`; logs `shim.refusal`; prints `.tillr.toml` `[lanes] protected_paths` and `$TILLR_SCRATCH_DIR` remedy | Enforces on **every** POSIX host (macOS, unprivileged containers) and on not-yet-created subdirectories (`install -D`) |
| **3. Kernel read-only mounts (queued in [Task `t4`](./tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup))** | `tools/tillr-run` Linux `CLONE_NEWNS` setup | Consumes `LaneShimSpec.ProtectedPaths` and bind-mounts each existing entry read-only (`MS_BIND` + `MS_REMOUNT\|MS_BIND\|MS_RDONLY`) **before** re-binding `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, `$TILLR_OUTPUT_DIR`, and `$TILLR_TRACE_DIR` read-write; blocks `openat(2)` / `renameat2(2)` writes from `go install`, `> file`, `/usr/bin/install`, and language runtimes with `EROFS` | Falls back cleanly to Layer 2 per [`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3); existing directories are kernel-enforced where `CLONE_NEWNS` is supported |

Why neither layer makes the other redundant:

1. **Task `t4` needs `LaneShimSpec.ProtectedPaths` to know which external directories to mount read-only.** Without `[lanes] protected_paths`, Task `t4` only knows Tillr's fixed internal paths (`.git/tillr-gate`, `.git/refs/tillr`, `.tillr/`, sibling lanes, and `$TILLR_REPO_ROOT`).
2. **Layer 2 shims remain necessary even when Task `t4` is active.** A kernel read-only mount fails `install` with a bare `Read-only file system` (`EROFS`) message that neither names `.tillr.toml` `[lanes] protected_paths` nor records a structured `shim.refusal` entry. Because `$TILLR_SHIM_BIN` runs before the binary opens the destination, `install`, `cp`, `mv`, `ln`, `rm`, and `truncate` continue to produce the `.tillr.toml` `[lanes] protected_paths` diagnostic, while Task `t4`'s read-only bind mounts close the direct-syscall bypasses (`go install`, shell redirection, `/usr/bin/install`).
3. **Identical allowed-directory precedence.** Checking `shim__in_allowed` ahead of `TILLR_PROTECTED_PATHS` in `paths.sh` matches Task `t4`'s mount order (read-only parent bind mounts followed by read-write re-binds of `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, and `$TILLR_OUTPUT_DIR`), so the two layers never disagree on what a worker may write.

---

## 5. Verification

Automated tests ship alongside the implementation:

- **Settings validation (`TestLaneProtectedPathsSettings` in [`tools/tillr/settings/express_test.go`](../../tools/tillr/settings/express_test.go)):** verifies absent `.tillr.toml` / `[lanes]` / `protected_paths` (`nil` slice, unchanged `StartupLine()`), `[]`, mixed `~`, `~/...`, absolute, and relative entries, `ReadLaneProtectedPaths` ignoring unknown tables, and refusals on scalar values, non-string elements, empty/whitespace strings, embedded newlines, `*`/`?` wildcards, `~user` prefixes, and unknown `[lanes]` keys.
- **Shim matrix across `/bin/sh` and `bash` (`TestProtectedSharedInstallPathsShimRules` in [`tools/tillr-run/run/lane_shims_rules_test.go`](../../tools/tillr-run/run/lane_shims_rules_test.go)):** verifies `install -m 0755`, `install -D`, `install -d`, `cp`, `mv`, `ln -s`, `rm`, `truncate`, ancestor `rm -rf`, symlinked shared directories, and `TILLR_PROTECTED_PATHS=""` override resistance, asserting exit `1` and `stderr` naming `lanes.protected_paths`, `[lanes] protected_paths`, and `.tillr.toml`, while installs into `<scratch>/bin` and `<lane>/worktree` succeed.
- **End-to-end `tillr-run` execution (`TestExecLoadsProtectedPathsFromRepoSettingsAndUnsetUnchanged` in [`tools/tillr-run/run/lane_shims_rules_test.go`](../../tools/tillr-run/run/lane_shims_rules_test.go)):**
  1. Unset repository: `Exec` runs a lane worker `install` into an external directory (`exit 0`), leaving `config.env` free of `TILLR_PROTECTED_PATHS`.
  2. Repository with `[lanes] protected_paths`: `Exec` runs the same `install` command and asserts exit `1`, untouched shared directory, run output naming `.tillr.toml` and `[lanes] protected_paths` (`lanes.protected_paths`), and a recorded `shim.refusal` row in `shim-refusals.jsonl`.
  3. Invalid `[lanes] protected_paths`: `Exec` refuses before claiming a `lanes` row in SQLite.

---

## Decision Ledger

| ID | Decision | Date & actor | Where | Built |
|---|---|---|---|---|
| <a id="D-SIP1"></a>`D-SIP1` | **Designer's decision (from an operator request); the owner may overturn this.** Add `[lanes] protected_paths` (`lanes.protected_paths`, array of non-empty path strings without wildcards, newlines, or `~user` prefixes) to `.tillr.toml` via `settings.Read` and `settings.ReadLaneProtectedPaths`; resolve `~` / `~/...`, repository-relative paths, and longest-existing-prefix symlinks per run into read-only `config.env` (`TILLR_PROTECTED_PATHS`) in `tillr-run`; and enforce those paths in `shims/lib/paths.sh` (`install`, `cp`, `mv`, `ln`, `rm`, `truncate`) after `shim__in_allowed` with an exit-`1` refusal naming `lanes.protected_paths` (`[lanes] protected_paths` in `.tillr.toml`). State explicitly that `PATH` shims are advisory against programs or shell redirections that open destination files directly without invoking the shimmed commands, and let [`tillr-lane-shims-plan.md` Task `t4`](./tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup) ([`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3)) consume the same `LaneShimSpec.ProtectedPaths` slice for `CLONE_NEWNS` read-only bind-remounts rather than introducing a second setting. **Evidence:** `PATH` governs executable lookup rather than write destinations, so a scratch bin directory on `PATH` fails to intercept `install`, `cp`, `ln`, hardcoded `Makefile`/`justfile` `PREFIX` paths, `cargo install`, or `pip install --user`; unset repositories omit `TILLR_PROTECTED_PATHS` from `config.env` and behave identically to before; checking `shim__in_allowed` first matches Task `t4`'s read-write re-bind order. **Rejected:** a declared per-lane tool directory created under item scratch, prepended to `PATH`, and exported (`PATH` does not redirect explicit install destinations and requires rewriting build scripts to read a Tillr-specific env var); introducing a separate mount-only path setting in Task `t4`. | 2026-11-30, designer | [Section 2](#2-choosing-protected-shared-paths-over-a-per-lane-tool-directory), [Section 3](#3-setting-contract-path-resolution-and-shim-refusal), [Section 4](#4-advisory-boundary-of-shims-and-fit-with-per-run-mount-namespaces) | [`settings.go`](../../tools/tillr/settings/settings.go), [`exec.go`](../../tools/tillr-run/run/exec.go), [`lane_shims.go`](../../tools/tillr-run/run/lane_shims.go), [`paths.sh`](../../tools/tillr-run/shims/lib/paths.sh) |

---

## Open Questions

None. All decisions in this document were settled by the designer from an operator request ([`D-SIP1`](#D-SIP1)) and may be overturned by the owner.
