---
title: "Drain [scope] owns allow-list, [tools.<name>] profiles, and cooperative ownership locks"
status: accepted
stage: DECIDED
stage-since: 2026-12-11
updated: 2026-12-11
tags:
  - tillr
  - scope
  - settings
  - drain
  - land
  - design
summary: "Specifies drain-level [scope] owns path allow-lists (with per-item shared_paths exceptions), [tools.<name>] profiles selectable via --tool <name> on tillr-drain loop and tillr-drain keep, pre-gate and tillr-land enforcement, and cooperative flock lease files that detect overlapping owns globs across sibling drains."
depends-on:
  - local-sync-overlay-and-no-sync-intake.md
  - tillr-vocabulary.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Drain `[scope] owns` allow-list, `[tools.<name>]` profiles, and cooperative ownership locks

**Status:** 2026-12-11 (reconciled 2026-12-20). Decided and built on `main`: `so1` (`046e5c87`, `tools/tillr/settings/scope.go`), `so2` (`ad10a641`, `tools/tillr-item/item/shared_paths.go`), `so3` (`f03712cb`, `ReasonScopeViolation` in `tools/tillr-land/land/landing.go`), and `so4` (`f8c5abdb`, `tools/tillr-drain/internal/scopelock/lock.go`). Originally surveyed at `071d0ce8078b` [unlanded]. [`D-SO1`](#D-SO1) through [`D-SO7`](#D-SO7) in the [Decision Ledger](#6-decision-ledger) are designer's decisions (synthesized from the `TILLR-39` operator request and code inspection), not owner rulings; the owner may overturn any of them. By designer reconciliation on 2026-12-20 (which the owner may overturn), all four tasks (`so1`–`so4`) in the companion plan are retired as landed on trunk.

> **In short.** In monorepos running multiple sibling `tillr` drains (`TILLR-39`), each drain needs a positive path allow-list (`[scope] owns = [...]`) enforced before gating and again at landing (with an explicit opt-in per-item `shared_paths` exception for cross-cutting files), named `[tools.<name>]` profiles in `.tillr.toml` selectable via `--tool <name>` on `tillr-drain loop` and `tillr-drain keep`, and a lightweight cooperative `flock` lease file so two live sibling drains with overlapping `owns` globs fail fast at startup.

**Why it matters.** Without a positive ownership boundary, a tool-scoped sibling drain can accidentally land changes in another tool's subtree; without named `[tools.<name>]` profiles, operators must duplicate `roadmaps`, `design_dirs`, and `owns` across per-clone files; and without a cooperative ownership lock, two sibling drains can silently claim overlapping globs against the same repository.

**The shape.** Add `[scope]` (`owns`) and `[tools.<name>]` (`roadmaps`, `design_dirs`, `owns`) to `tools/tillr/settings`, allow `[scope] owns` in untracked `.tillr/local.toml`, and add `--tool <name>` to `tillr-drain loop` and `tillr-drain keep`. Add an optional `shared_paths` allow-list exception to `items`, enforce `owns` + `shared_paths` in `Loop.fenceViolation` (`tools/tillr-drain`) and `land.Land` via `land.LandingRequest` (`tools/tillr-land`), and hold an exclusive `flock` lease file per active scoped drain under `<git-common-dir>/tillr-scope-locks/` to reject overlapping `owns` globs at startup.

**Cost.** One additive nullable/defaulted column on `items` (`shared_paths`), one new refusal reason (`scope-violation`) in `tools/tillr-land/land`, two new `.tillr.toml` tables (`[scope]` and `[tools.<name>]`), and zero new fields or mutexes on `struct Loop` (`TestArchitecture` remains intact). Unscoped drains (empty `owns`) keep current behavior unchanged.

**Start at [Section 2](#2-scope-owns-and-toolsname-profiles)** for configuration syntax, precedence, and `--tool <name>` wiring; [Section 3](#3-pre-gate-landing-enforcement-and-item-shared_paths) for pre-gate and `land.LandingRequest` enforcement; and [Section 4](#4-cooperative-advisory-ownership-locks) for the `flock` lease protocol.

**Needs your ruling:** None. All seven decisions follow from `TILLR-39`, the standing no-silent-fallback rule, `R-VO2`, and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-SO1`](#D-SO1)–[`D-SO7`](#D-SO7) remain open to owner review and overturn.

**Reads with:** [Per-drain `.tillr/local.toml` sync overlay](./local-sync-overlay-and-no-sync-intake.md) (`TILLR-38` overlay precedence and reload preservation), and [One word per thing](./tillr-vocabulary.md#R-VO2) (`R-VO2` retiring per-item fences).

---

## 1. Current tree facts

Verified on `071d0ce8078b` on 2026-12-11:

1. **`.tillr.toml` and `.tillr/local.toml` parsing.**
   - `settings.Read` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) enforces a strict 24-table allowlist (`trunk`, `brief`, `gate`, `drain`, `roll`, `push`, `comments`, `workflows`, `prose`, `intake`, `lanes`, `worktrees`, `sync`, `candidate_size`, `preservation`, `review`, `mechanic`, `outside_work`, `working_methods`, `ci`, `tickets`, `conditions`, `hooks`, `pool`) and rejects unknown tables or keys. Neither `[scope]` nor `[tools.<name>]` exists today.
   - Untracked `.tillr/local.toml` is currently read only by `ReadSyncSettings` in [`tools/tillr-item/item/sync_local.go`](../../tools/tillr-item/item/sync_local.go) for `[sync]` (`roadmaps`, `design_dirs`). [`local-sync-overlay-and-no-sync-intake.md`](./local-sync-overlay-and-no-sync-intake.md) (`D-LSO2`, not yet built) proposes centralizing `.tillr/local.toml` into `settings.ReadWithOverlay`.
2. **`tillr-drain loop` and `tillr-drain keep` CLI.**
   - `loopFace` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) has no `--tool` flag.
   - `keep.Run` and `keep.LoopCommand` in [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go) forward trailing `LOOP_ARGS` to `tillr-drain loop`, and `resolveRestartArgs` in [`tools/tillr-drain/keep/restart.go`](../../tools/tillr-drain/keep/restart.go) preserves selected loop flags across `keep --restart`.
   - `reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) re-reads `.tillr.toml` after a trunk landing.
3. **Pre-gate and landing path checks.**
   - Pre-gate fence checks run in `Loop.verifyStepOnce` (called via `Loop.verify` / `Loop.verifyStep`) via `Loop.fenceViolation` / `changeFenceEscapeAt` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), which checks worktree cleanliness, trunk deny-list (`boundary.DenyListViolation`), tools binaries (`boundary.ToolsBinaryViolation`), mechanic boundaries (`boundary.MechanicBoundaryViolation`, forwarded through [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go)), and per-node `write_scope`, refusing with `RefusalFence` (`"fence"`) and detail prefixed by `ScopeEscape` (`"boundary-scope-escape"`).
   - Landing runs in `land.Land` ([`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go)), which accepts `type LandingRequest struct` (and `land.One` in [`tools/tillr-land/land/one.go`](../../tools/tillr-land/land/one.go) accepts `type OneRequest struct`; package `land` defines no `Request` type). `Land` already computes `t.ChangedPaths(req.BaseSHA, req.HeadSHA)` for red-cap overlap checks, and `Reasons()` enumerates every refusal reason constant (`verdict-mismatch`, `verdict-failed`, `verdict-error`, `trunk-worktree-uncommitted`, `red-cap`, `reconciliation-fault`, `item-not-landable`, `trunk-rewritten`, `already-on-trunk`, `unchanged-tree`).
4. **Absence of item `shared_paths`.**
   - `rg -i 'shared_paths' tools/` returns 0 matches. The `items` table ([`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), with `SchemaVersion` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go)) carries `allowed_paths` (retired for ordinary worker gating under [`R-VO2`](./tillr-vocabulary.md#R-VO2)) and no `shared_paths` column.
5. **Existing `flock` conventions.**
   - Shared repository-level locks live under `<git-common-dir>` (`land.lock` via `OpenLock` in [`tools/tillr-land/land/trunk.go`](../../tools/tillr-land/land/trunk.go) / [`tools/tillr-land/land/lock.go`](../../tools/tillr-land/land/lock.go) and `tillr-loop.lock` in [`tools/tillr-drain/heavyrun/heavy_authority.go`](../../tools/tillr-drain/heavyrun/heavy_authority.go)), using `syscall.Flock` with `LOCK_EX|LOCK_NB`.

---

## 2. `[scope] owns` and `[tools.<name>]` profiles

### 2.1 `[scope] owns` and glob semantics (`D-SO1`)

- Add `type Scope struct` (`Owns []string`, `OwnsSet bool`) to `settings.Settings` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) and add `"scope"` to the `.tillr.toml` table allowlist with key `owns` (array of strings).
- **Path/glob rules:** Each entry in `owns` must be a non-empty, repo-relative POSIX pattern (forward slashes, no leading `/`, no leading `./`, no `..` path segment). Patterns are matched against repo-relative changed paths from `git diff` using a single shared matcher in `tools/tillr/settings` (or `tools/tillr/scope`) supporting:
  - exact file paths (`go.mod`, `tools/alpha/README.md`),
  - directory prefixes ending in `/` (`tools/alpha/` matches every file under `tools/alpha/`), and
  - glob wildcards (`*` within a segment, `?` for one non-`/` character, and `**` across zero or more path segments, e.g. `tools/alpha/**` or `docs/alpha/**/*.md`).
- Reject invalid entries loudly at config-parse time (no silent dropping of malformed globs).
- **Empty `owns`:** When no `owns` patterns are configured (or explicitly `owns = []`), the drain is unscoped and no `owns` restriction applies.

### 2.2 `[tools.<name>]` profiles in `.tillr.toml` (`D-SO2`)

- Add `Tools map[string]ToolProfile` to `settings.Settings` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) and add `"tools"` to the `.tillr.toml` table allowlist, where each nested table `[tools.<name>]` defines:
  ```go
  type ToolProfile struct {
      Roadmaps      []string
      RoadmapsSet   bool
      DesignDirs    []string
      DesignDirsSet bool
      Owns          []string
      OwnsSet       bool
  }
  ```
- Validate `<name>` as a non-empty identifier (`[A-Za-z0-9][A-Za-z0-9._-]*`) and reject any key inside `[tools.<name>]` other than `roadmaps`, `design_dirs`, and `owns`.
- **Resolution and precedence:** Add a single resolver `Settings.ResolveTool(name string) (Settings, error)` (or equivalent helper in `tools/tillr/settings`) that applies layers from lowest to highest precedence:
  1. Built-in defaults (`sync.roadmaps = []`, `sync.design_dirs = ["docs/design/"]`, `scope.owns = []`).
  2. Tracked `<root>/.tillr.toml` top-level `[sync]` and `[scope]`.
  3. Selected `[tools.<name>]` stanza from `<root>/.tillr.toml` (when `--tool <name>` is non-empty; an unknown `<name>` fails loudly with the list of declared tool names). Field-level override: only fields set on `[tools.<name>]` override top-level `[sync]` / `[scope]`.
  4. Untracked `<root>/.tillr/local.toml` (`[sync]` and `[scope]` only; extending [`D-LSO2`](./local-sync-overlay-and-no-sync-intake.md#D-LSO2) to permit `[scope] owns` alongside `[sync]` because narrowing a drain's owned subtree never weakens trunk-governed `[gate]`, `[trunk]`, `[review]`, `[push]`, or `[lanes.env]` invariants, which remain refused in local overlays).
  5. Explicit CLI flags (such as `--roadmap`).
- **Rejected alternative:** Silently ignoring an unknown `--tool <name>` or falling back to unscoped repo-wide defaults. Rejected under the standing no-silent-fallback rule: a mistyped `--tool` name could otherwise let a scoped drain edit the entire monorepo.

### 2.3 `--tool <name>` on `tillr-drain loop` and `tillr-drain keep` (`D-SO3`)

- Add `--tool <name>` (string, default empty) to:
  - `loopFace` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), resolving settings with the selected tool profile and propagating the tool name and resolved `Sync.Roadmaps`, `Sync.DesignDirs`, and `Scope.Owns` onto `drain.LoopConfig` and `drain.ProcessSteps` (zero new fields or mutexes on `struct Loop`).
  - `keep.Run` in [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go), forwarding `--tool <name>` into `keep.LoopCommand` (and rejecting conflicting duplicate `--tool` values between `keep` and trailing `LOOP_ARGS`), and preserving `--tool` across `keep --restart` in `resolveRestartArgs` ([`tools/tillr-drain/keep/restart.go`](../../tools/tillr-drain/keep/restart.go)).
- Preserve `--tool <name>` and `.tillr/local.toml` across trunk `.tillr.toml` reloads in `reloadSettingsOnLanding` ([`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)), updating effective `Sync.Roadmaps` and `Scope.Owns` atomically via `ProcessSteps` / `LoopConfig` helpers.

---

## 3. Pre-gate, landing enforcement, and item `shared_paths`

### 3.1 Item `shared_paths` exception and reconciliation with `R-VO2` (`D-SO4`)

- **Reconciliation with [`R-VO2`](./tillr-vocabulary.md#R-VO2):** `R-VO2` retired per-item path fences because filers should not have to predict every file an item will touch. `[scope] owns` is a **drain-level** monorepo boundary, not a per-item fence: ordinary items still declare no paths and may edit anything within the drain's `owns` globs (outside `config/tillr/deny-list.json`). `shared_paths` is strictly an **opt-in widening exception** on an individual item that legitimately needs to modify a shared file outside its drain's `owns` globs (for example, root `go.mod` or a shared CI manifest).
- **Schema and CLI:**
  - Add `shared_paths TEXT NOT NULL DEFAULT ''` (JSON-encoded `[]string` of repo-relative paths or globs using the same matcher as `owns`) to the `items` DDL and register it via `store.RegisterColumn("item", "items", "shared_paths", "TEXT NOT NULL DEFAULT ''")` in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), bumping `SchemaVersion` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) so `addMissingColumns` migrates existing stores additively.
  - Add `SharedPaths []string` to `item.RequestFiling` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)), `item.EditItemInput` (passed to `EditItem` and `EditItemsBatch` in [`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go)), and item show/read models, exposed via repeatable `--shared-path <glob>` on `tillr-item request` and `tillr-item edit`.
  - Validate every `shared_paths` entry at filing/edit time against the glob syntax rules of [Section 2.1](#21-scope-owns-and-glob-semantics-d-so1) and against `config/tillr/deny-list.json` (`DenyList.CheckPaths`): `shared_paths` can widen `[scope] owns`, never the repository deny-list.
- **Rejected alternative:** Reusing the retired `items.allowed_paths` column for `shared_paths`. Rejected because `allowed_paths` carries historical semantics as a restrictive per-item fence retired by `R-VO2`; overloading it as a widening exception would confuse readers and existing code.

### 3.2 Pre-gate and `tillr-land` enforcement (`D-SO5`)

- **Pre-gate check (`tools/tillr-drain`):**
  - In `Loop.fenceViolation` / `changeFenceEscapeAt` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), when effective `Scope.Owns` is non-empty, check every path returned by `git diff --no-renames --name-only -z diffBase..candidate.HeadSHA` against the union of `Scope.Owns` and the item's `shared_paths`.
  - Any path outside that union fails pre-gate before the gate runs, returning `ScopeEscape` (`"boundary-scope-escape"`) detail naming the offending path(s) and active `owns` patterns, which `Loop.verifyStepOnce` records as `RefusalFence` (`"fence"`).
- **Landing defense-in-depth (`tools/tillr-land`):**
  - Add `ScopeOwns []string` and `SharedPaths []string` fields to `land.LandingRequest` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) (and optional pass-through fields on `land.OneRequest` in [`tools/tillr-land/land/one.go`](../../tools/tillr-land/land/one.go)).
  - Add repeatable `--scope-owns <glob>` and `--shared-path <glob>` flags to `passFace` (and `oneFace`) in [`tools/tillr-land/main.go`](../../tools/tillr-land/main.go), forwarded by `ProcessSteps.Land` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) and `landArgs` ([`tools/tillr-drain/drain/step_check.go`](../../tools/tillr-drain/drain/step_check.go)).
  - Add `ReasonScopeViolation = "scope-violation"` to the refusal reason constants and `Reasons()` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go).
  - In `land.Land`, when `len(req.ScopeOwns) > 0`, evaluate the already-computed `t.ChangedPaths(req.BaseSHA, req.HeadSHA)` against `req.ScopeOwns` ∪ `req.SharedPaths`. If any path is outside the union, refuse the landing (`ResultRefused`, `Reason: ReasonScopeViolation`, `ConflictPaths: offendingPaths`) without moving the trunk ref.
- **Rejected alternative:** Enforcing `owns` only in `tillr-drain` pre-gate and skipping `tillr-land`. Rejected because `TILLR-39` explicitly requires pre-gate and landing path checks, and checking inside `land.Land` guarantees that even a direct `tillr-land pass` invocation or post-gate commit cannot bypass `owns`.

---

## 4. Cooperative advisory ownership locks

### 4.1 Lease file layout, overlap detection, and liveness (`D-SO6`)

- **Lock directory:** Default to `<git-common-dir>/tillr-scope-locks/` (matching `land.lock` and `tillr-loop.lock` so sibling worktrees of the same repository share one lock directory automatically), with an optional `--scope-lock-dir <dir>` flag on `tillr-drain loop` (and forwarded by `keep`) for sibling drains running in separate full clones of the same monorepo that share a filesystem path.
- **Lease file format:** Each active drain with non-empty `owns` acquires `<lock-dir>/<sha256(absDrainRoot + "\n" + toolName)[:16]>.lock` and writes a JSON lease record:
  ```json
  {
    "pid": 12345,
    "host": "host-a",
    "drain_root": "/abs/path/to/checkout",
    "tool": "alpha",
    "owns": ["tools/alpha/**"],
    "acquired_at": "2026-12-11T00:00:00Z"
  }
  ```
- **Atomic startup acquisition and overlap check:**
  1. When effective `owns` is empty, no scope lock is acquired (unscoped single-drain behavior is unchanged).
  2. Acquire a short-lived blocking `syscall.Flock(LOCK_EX)` on `<lock-dir>/.scan.lock` to serialize concurrent drain startups.
  3. Scan all `*.lock` files in `<lock-dir>` (skipping `.scan.lock`):
     - Open each file and probe with non-blocking `syscall.Flock(LOCK_EX|LOCK_NB)`.
     - If the probe **succeeds**, no live process holds that lease (stale file from a crashed drain): unlink it cleanly and release the probe FD.
     - If the probe returns `EWOULDBLOCK`/`EAGAIN`, a live drain holds the lease: parse its JSON payload and check whether any glob in `existing.owns` overlaps any glob in the starting drain's `owns`.
  4. **Glob overlap rule:** Two patterns `A` and `B` overlap if there exists any repo-relative path that matches both (implemented via a deterministic segment-based intersection helper in `tools/tillr/settings` or `tools/tillr/scope`, handling exact paths, directory prefixes, `*`, `?`, and `**`, conservatively reporting overlap when two wildcards can match a common string).
  5. If any live lease overlaps, release `.scan.lock` and fail fast before starting the loop with a clear error naming the conflicting lease's `pid`, `drain_root`, `tool`, and overlapping `owns` globs.
  6. Otherwise, open this drain's lease file, take `syscall.Flock(LOCK_EX|LOCK_NB)`, write and `fsync` the JSON payload, release `.scan.lock`, and keep the lease FD open until `tillr-drain loop` exits (closing and removing the file on clean shutdown).
- **Reload behavior:** If `reloadSettingsOnLanding` changes effective `owns`, re-run the overlap check and update the lease payload under `.scan.lock`; if a new conflict appears, surface the conflict error loudly rather than silently holding overlapping globs.
- **Rejected alternative:** PID-file-only liveness checks without `flock`. Rejected because PIDs can be recycled or isolated across container PID namespaces, whereas kernel `flock` is automatically released on process crash or `SIGKILL`.

---

## 5. Verification and `TestArchitecture` compliance

### 5.1 Unit test coverage and package placement (`D-SO7`)

- **`tools/tillr/settings`:** Parse/validate `[scope] owns`, `[tools.<name>]` (`roadmaps`, `design_dirs`, `owns`), `.tillr/local.toml` `[scope]` overlay, precedence order, refusal of unknown `--tool` names and malformed globs, glob matching (`*`, `?`, `**`, trailing `/`), and glob-overlap detection (disjoint siblings, nested prefixes, wildcard overlaps).
- **`tools/tillr-item/item`:** `items.shared_paths` schema migration, `--shared-path` filing/editing, validation against invalid globs and `config/tillr/deny-list.json`.
- **`tools/tillr-land/land`:** `land.LandingRequest` with `ScopeOwns` / `SharedPaths` refusing out-of-scope edits with `ReasonScopeViolation` (`"scope-violation"`) and `ConflictPaths`, allowing in-scope and `shared_paths`-permitted edits, and keeping unscoped landings unchanged.
- **`tools/tillr-drain`:**
  - Pre-gate `fenceViolation` rejecting edits outside `owns` with `RefusalFence` / `"boundary-scope-escape"` and permitting edits matching `owns` or item `shared_paths`.
  - `--tool <name>` resolution on `tillr-drain loop` and `tillr-drain keep` (including `LoopCommand` forwarding, `keep --restart` preservation, and `reloadSettingsOnLanding` preservation).
  - Cooperative advisory lock acquisition, fail-fast conflict message on overlapping `owns` globs, disjoint sibling drains succeeding concurrently, and stale unlocked lease reclamation.
- **`TestArchitecture` compliance:** Place the cooperative lock helper under `tools/tillr-drain/internal/scopelock/` (not a new domain `.go` file in `tools/tillr-drain/drain/`) and keep `struct Loop` field and mutex counts unchanged by holding scope/tool config on `LoopConfig` / `ProcessSteps`. Run `just format`, `just pack-sync`, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` with the implementation.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (synthesized from the `TILLR-39` operator request and code inspection at `071d0ce8078b` on 2026-12-11), not owner rulings. The owner may overturn any entry.

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SO1"></a>`D-SO1` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Add `[scope] owns = [...]` to `settings.Settings` with strict repo-relative POSIX glob validation (`*`, `?`, `**`, trailing `/`) and unscoped default when empty. **Rejected:** silently ignoring malformed globs. | 2026-12-11 | [Section 2.1](#21-scope-owns-and-glob-semantics-d-so1) | No |
| <a id="D-SO2"></a>`D-SO2` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Add `[tools.<name>]` (`roadmaps`, `design_dirs`, `owns`) to `.tillr.toml` with precedence defaults < top-level `[sync]`/`[scope]` < `[tools.<name>]` < `.tillr/local.toml` (`[sync]`/`[scope]` only) < CLI flags; fail loudly on unknown `--tool <name>`. **Rejected:** silent fallback on unknown tool names or permitting trunk-governed tables in `.tillr/local.toml`. | 2026-12-11 | [Section 2.2](#22-toolsname-profiles-in-tillrtoml-d-so2) | No |
| <a id="D-SO3"></a>`D-SO3` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Add `--tool <name>` to `tillr-drain loop` and `tillr-drain keep` (forwarded via `LoopCommand`, preserved across `keep --restart` and `reloadSettingsOnLanding`) on `LoopConfig`/`ProcessSteps` with zero new fields on `struct Loop`. **Rejected:** losing `--tool` on restart or trunk reload. | 2026-12-11 | [Section 2.3](#23---tool-name-on-tillr-drain-loop-and-tillr-drain-keep-d-so3) | No |
| <a id="D-SO4"></a>`D-SO4` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Add optional `items.shared_paths` (`--shared-path` on `tillr-item request`/`edit`, validated against `deny-list.json`) as an opt-in widening exception to `[scope] owns`, preserving `R-VO2`'s ban on per-item fences. **Rejected:** overloading retired `items.allowed_paths`. | 2026-12-11 | [Section 3.1](#31-item-shared_paths-exception-and-reconciliation-with-r-vo2-d-so4) | No |
| <a id="D-SO5"></a>`D-SO5` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Enforce `owns` ∪ `shared_paths` pre-gate in `Loop.fenceViolation` (`RefusalFence` / `"boundary-scope-escape"`) and again at landing in `land.Land` via `ScopeOwns`/`SharedPaths` on `land.LandingRequest` (and `land.OneRequest`) with `ReasonScopeViolation = "scope-violation"`. **Rejected:** pre-gate-only enforcement without `tillr-land` defense-in-depth. | 2026-12-11 | [Section 3.2](#32-pre-gate-and-tillr-land-enforcement-d-so5) | No |
| <a id="D-SO6"></a>`D-SO6` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Hold an exclusive `syscall.Flock` JSON lease file per active scoped drain under `<git-common-dir>/tillr-scope-locks/` (overridable via `--scope-lock-dir`), scanning under `.scan.lock` to reclaim unlocked stale leases and fail fast on overlapping `owns` globs. **Rejected:** PID-only liveness checks without `flock`. | 2026-12-11 | [Section 4.1](#41-lease-file-layout-overlap-detection-and-liveness-d-so6) | No |
| <a id="D-SO7"></a>`D-SO7` | **Designer's decision (from `TILLR-39` request; owner may overturn).** Add unit tests across `tools/tillr/settings`, `tools/tillr-item/item`, `tools/tillr-land/land`, and `tools/tillr-drain` while keeping `tools/tillr-drain/internal/scopelock/` compliant with `TestArchitecture`. | 2026-12-11 | [Section 5.1](#51-unit-test-coverage-and-package-placement-d-so7) | No |
