---
title: "Drain [scope] owns allow-list, [tools.<name>] profiles, and cooperative ownership locks — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-11
planning-actions: none
depends-on:
  - scope-owns-tool-profiles-and-cooperative-locks.md
summary: "Surveyed at commit 1d8c4a3c64b2: four build slices (so1 for settings [scope] owns, [tools.<name>], glob matching/overlap, and local overlay; so2 for items.shared_paths; so3 for tillr-land scope enforcement; so4 for tillr-drain --tool, pre-gate enforcement, reload preservation, and cooperative flock leases) with zero open-question waits."
---

# Drain `[scope] owns` allow-list, `[tools.<name>]` profiles, and cooperative ownership locks — implementation plan

**Design:** [`scope-owns-tool-profiles-and-cooperative-locks.md`](./scope-owns-tool-profiles-and-cooperative-locks.md)
**Tree surveyed at:** `1d8c4a3c64b2` (2026-12-11)

All decisions ([`D-SO1`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO1)–[`D-SO7`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7)) and the cancellation reconciliation below are designer's decisions (synthesized from the `TILLR-39` operator request and code inspection), which the owner may overturn. All four tasks (`so1` in `046e5c87`, `so2` in `ad10a641`, `so3` in `f03712cb`, and `so4` in `f8c5abdb`) have landed on `main` and are retired from active dispatch via `Cancelled by ruling:` on 2026-12-20 so `tillr-item sync` closes their task rows cleanly ahead of plan-file removal.

## Ground truth on HEAD (`1d8c4a3c64b2`)

- **`tools/tillr/settings/settings.go` (`Read`, `Settings`, `Sync`):** enforces a strict 24-table allowlist for `.tillr.toml`; neither `[scope]` nor `[tools.<name>]` exists yet. `Read(root)` parses only `<root>/.tillr.toml` (`settings.ReadWithOverlay` from [`local-sync-overlay-and-no-sync-intake.md`](./local-sync-overlay-and-no-sync-intake.md) is not yet landed).
- **`tools/tillr/store/schema.go` (`SchemaVersion = 8`) and `tools/tillr-item/schema/schema.go`:** `items` registers columns via `store.RegisterColumn("item", "items", ...)` and carries retired `allowed_paths` but no `shared_paths` column. `RequestFiling` (`tools/tillr-item/item/request.go`), `EditItemInput` (`tools/tillr-item/item/edit.go`), `requestFace` (`tools/tillr-item/internal/cli/request.go`), and `editFace` (`tools/tillr-item/internal/cli/cli.go`) have no `shared_paths` / `--shared-path` support.
- **`tools/tillr-land/land/landing.go` (`LandingRequest`, `Reasons`, `Land`), `tools/tillr-land/land/one.go` (`OneRequest`), and `tools/tillr-land/main.go` (`passFace`, `oneFace`):** `Land` already computes `t.ChangedPaths(req.BaseSHA, req.HeadSHA)` for red-cap overlap checks; neither `ScopeOwns`/`SharedPaths` nor `ReasonScopeViolation` exists yet.
- **`tools/tillr-drain/main.go` (`loopFace`), `tools/tillr-drain/keep/keep.go` (`LoopCommand`), `tools/tillr-drain/keep/restart.go` (`resolveRestartArgs`), `tools/tillr-drain/drain/loop.go` (`fenceViolation`, `changeFenceEscapeAt`), `tools/tillr-drain/drain/steps.go` (`ProcessSteps.Land`), `tools/tillr-drain/drain/step_check.go` (`landArgs`), and `tools/tillr-drain/drain/settings_reload.go` (`reloadSettingsOnLanding`):** no `--tool` flag, no `--scope-lock-dir` flag, no `owns` / `shared_paths` pre-gate check or `tillr-land` flag forwarding, and no cooperative `flock` scope lock package under `tools/tillr-drain/internal/`.

## Map and traps

- **Drain architecture rules (`TestArchitecture`):** do NOT add any new domain `.go` file under `tools/tillr-drain/drain/` and do NOT add fields or mutexes to `struct Loop`. Place the cooperative lock helper in `tools/tillr-drain/internal/scopelock/`, keep `*_bridge.go` / `*_aliases.go` strictly to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and hold scope/tool configuration on `LoopConfig` and `ProcessSteps`.
- **Composition with `TILLR-38` (`lso1`):** if `settings.ReadWithOverlay` is already present when `so1` runs, extend it to permit `[scope]` (`owns`) alongside `[sync]` in `.tillr/local.toml`; if `lso1` has not landed yet, layer `.tillr/local.toml` `[scope]` cleanly in `tools/tillr/settings` without weakening trunk-governed tables (`[gate]`, `[trunk]`, `[review]`, `[push]`, `[lanes.env]`) or breaking `ReadSyncSettings`.
- **No silent fallbacks:** malformed globs (leading `/`, leading `./`, `..` segment, empty string), unknown `[tools.<name>]` keys, invalid tool names, and unknown `--tool <name>` values must fail loudly at parse/startup time.
- **Deny-list supremacy:** `items.shared_paths` can widen `[scope] owns`, never `config/tillr/deny-list.json`; validate every `shared_paths` entry against both glob rules and `DenyList.CheckPaths` at filing and edit time.
- **Formatting and pack mirror:** because changes touch `tools/tillr*`, stage new files (`git add`), run `just format`, and run `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task so1: Add `[scope] owns`, `[tools.<name>]` profiles, glob matcher/overlap helper, and `.tillr/local.toml` `[scope]` overlay in `tools/tillr/settings`

Implement [`D-SO1`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO1), [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), and the `tools/tillr/settings` tests of [`D-SO7`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7):

1. In [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (and a focused sibling file such as `tools/tillr/settings/scope.go`):
   - Add `type Scope struct { Owns []string; OwnsSet bool }` and `Tools map[string]ToolProfile` (`Roadmaps`, `RoadmapsSet`, `DesignDirs`, `DesignDirsSet`, `Owns`, `OwnsSet`) to `Settings`, adding `"scope"` and `"tools"` to the `.tillr.toml` table allowlist.
   - Validate tool names (`[A-Za-z0-9][A-Za-z0-9._-]*`), reject unknown keys inside `[scope]` and `[tools.<name>]`, and validate every `owns` entry as a non-empty repo-relative POSIX pattern (no leading `/`, no leading `./`, no `..` path segment).
   - Implement a shared glob matcher and overlap detector supporting exact file paths, directory prefixes ending in `/`, `*` within a segment, `?` for one non-`/` character, and `**` across zero or more path segments (`MatchScopePath(pattern, relPath string) bool`, `MatchAnyScopePath(patterns []string, relPath string) bool`, `ScopePatternsOverlap(a, b string) bool`, `ScopeSetsOverlap(a, b []string) (string, string, bool)`).
   - Add `Settings.ResolveTool(name string) (Settings, error)` applying precedence defaults < top-level `[sync]`/`[scope]` < `[tools.<name>]` (field-level override; unknown `<name>` fails loudly listing declared tools) < optional untracked `<root>/.tillr/local.toml` (`[sync]` and `[scope]` only, refusing non-`[sync]`/`[scope]` tables).
2. Add unit tests in `tools/tillr/settings/scope_test.go` covering `[scope] owns` parsing and validation, `[tools.<name>]` parsing and unknown-key/unknown-tool refusal, precedence with `.tillr/local.toml`, glob matching (`*`, `?`, `**`, trailing `/`, exact paths), and glob overlap detection (disjoint siblings, nested prefixes, wildcard overlaps).

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Cancelled by ruling:** `docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO1` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `so1` already landed on `main` in `046e5c87` (`tools/tillr/settings/scope.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings -run '^(TestScope|TestTool|TestSync)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tools/tillr/settings` parses and validates `[scope] owns` and `[tools.<name>]` (`roadmaps`, `design_dirs`, `owns`), rejecting malformed globs, invalid tool names, and unknown keys loudly, with empty `owns` leaving the drain unscoped.
  - **c2:** `Settings.ResolveTool` applies defaults < top-level `[sync]`/`[scope]` < `[tools.<name>]` < `.tillr/local.toml` (`[sync]` and `[scope]` only) with field-level overrides, failing loudly on unknown tool names or non-`[sync]`/`[scope]` tables in `.tillr/local.toml`.
  - **c3:** The shared glob matcher and overlap detector pass unit tests for exact paths, trailing `/` directory prefixes, `*`, `?`, and `**`, and `just format` and `just pack-sync` are clean.

### Task so2: Add `items.shared_paths` schema migration, CLI flags, and deny-list validation in `tools/tillr-item`

Implement [`D-SO4`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO4) and the `tools/tillr-item` tests of [`D-SO7`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7):

1. In [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) and [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go):
   - Add `shared_paths TEXT NOT NULL DEFAULT ''` to the `items` DDL and register it via `store.RegisterColumn("item", "items", "shared_paths", "TEXT NOT NULL DEFAULT ''")`, bumping `SchemaVersion` in `tools/tillr/store/schema.go` so `addMissingColumns` migrates existing stores additively. Do NOT overload or reuse `items.allowed_paths`.
2. In [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), [`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go), and item show/read queries:
   - Add `SharedPaths []string` to `RequestFiling`, `EditItemInput` (wired through `EditItem` and `EditItemsBatch`), and item read/show models (stored as JSON-encoded `[]string` in `items.shared_paths`).
   - Validate every `shared_paths` entry at filing and edit time using the shared glob validator from `tools/tillr/settings` and against `config/tillr/deny-list.json` (`DenyList.CheckPaths`), refusing entries that violate either.
3. In [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) (`requestFace`) and [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) (`editFace`):
   - Expose repeatable `--shared-path <glob>` on `tillr-item request` and `tillr-item edit`.
4. Add unit tests in `tools/tillr-item/item/` and `tools/tillr-item/` covering additive `shared_paths` schema migration, `--shared-path` filing/editing/show round-trips, invalid glob rejection, and `deny-list.json` rejection.

Run `just format`, `go -C tools/tillr test ./store -run '^TestEveryStoreProgramFlushesTheSQLiteTraceOnExit$'`, and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `so1`
- **Cancelled by ruling:** `docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO4` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `so2` already landed on `main` in `ad10a641` (`tools/tillr-item/schema/schema.go` `shared_paths`, `tools/tillr-item/item/shared_paths.go`, and `tools/tillr-item/shared_path_cli_test.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -timeout 60s ./item -run '^(TestSharedPaths|TestRequest|TestEdit)' && go -C tools/tillr-item test -timeout 60s . -run '^(TestSharedPaths|TestRequest|TestEdit)' && go -C tools/tillr test -timeout 60s ./store -run '^TestEveryStoreProgramFlushesTheSQLiteTraceOnExit$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `items.shared_paths` is registered via `store.RegisterColumn` with a bumped `SchemaVersion` and migrates existing stores additively without altering `items.allowed_paths`.
  - **c2:** `tillr-item request` and `tillr-item edit` accept repeatable `--shared-path <glob>`, persist and display `shared_paths` in item read/show models, and reject malformed globs or paths matching `config/tillr/deny-list.json`.
  - **c3:** Unit tests, `TestEveryStoreProgramFlushesTheSQLiteTraceOnExit`, `just format`, and `just pack-sync` pass.

### Task so3: Enforce `ScopeOwns` and `SharedPaths` in `tools/tillr-land` (`ReasonScopeViolation`)

Implement the `tools/tillr-land` portion of [`D-SO5`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO5) and [`D-SO7`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7):

1. In [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) and [`tools/tillr-land/land/one.go`](../../tools/tillr-land/land/one.go):
   - Add `ReasonScopeViolation = "scope-violation"` and include it in `Reasons()`.
   - Add `ScopeOwns []string` and `SharedPaths []string` to `LandingRequest` and `OneRequest` (forwarding them from `One` into `Land`).
   - In `Land`, when `len(req.ScopeOwns) > 0`, check every path in `t.ChangedPaths(req.BaseSHA, req.HeadSHA)` against `req.ScopeOwns` ∪ `req.SharedPaths` using the shared matcher from `tools/tillr/settings`. If any path falls outside the union, refuse the landing (`ResultRefused`, `Reason: ReasonScopeViolation`, `ConflictPaths: offendingPaths`) without moving the trunk ref.
2. In [`tools/tillr-land/main.go`](../../tools/tillr-land/main.go):
   - Add repeatable `--scope-owns <glob>` and `--shared-path <glob>` flags to `passFace` and `oneFace`, passing them into `LandingRequest` / `OneRequest`.
3. Add unit tests in `tools/tillr-land/land/` and `tools/tillr-land/` covering out-of-scope refusal (`ReasonScopeViolation` + `ConflictPaths` + unchanged trunk ref), in-scope acceptance, `shared_paths` exception acceptance, unscoped (`len(ScopeOwns) == 0`) compatibility, and CLI flag parsing.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `so1`
- **Cancelled by ruling:** `docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO5` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `so3` already landed on `main` in `f03712cb` (`ReasonScopeViolation` in `tools/tillr-land/land/landing.go` and `tools/tillr-land/land/scope_test.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-land test -timeout 60s ./land -run '^(TestLandScope|TestReasons)' && go -C tools/tillr-land test -timeout 60s . -run '^TestPass' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `land.Land` refuses candidates modifying any path outside `req.ScopeOwns` ∪ `req.SharedPaths` with `ResultRefused`, `Reason: ReasonScopeViolation` (`"scope-violation"`), and `ConflictPaths` populated without moving the trunk ref.
  - **c2:** `land.Land` permits edits matching `req.ScopeOwns` or `req.SharedPaths`, keeps unscoped landings (`len(req.ScopeOwns) == 0`) unchanged, and `passFace` / `oneFace` wire repeatable `--scope-owns` and `--shared-path` flags cleanly.
  - **c3:** Unit tests, `just format`, and `just pack-sync` pass.

### Task so4: Wire `--tool`, pre-gate `owns` enforcement, `tillr-land` forwarding, reload preservation, and cooperative `flock` locks in `tools/tillr-drain`

Implement [`D-SO3`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO3), the `tools/tillr-drain` portion of [`D-SO5`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO5), [`D-SO6`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO6), and [`D-SO7`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7):

**Architecture rules (`TestArchitecture`):** do NOT add any new domain `.go` file in `tools/tillr-drain/drain/` (place the cooperative lock package in `tools/tillr-drain/internal/scopelock/`); keep `*_bridge.go` / `*_aliases.go` strictly to type aliases, re-exports, and forwarding wrappers of at most 10 lines; and do NOT add fields or mutexes to `struct Loop` (store tool/scope config and lock handles on `LoopConfig` / `ProcessSteps`).

1. Create `tools/tillr-drain/internal/scopelock/` implementing cooperative advisory ownership locks ([`D-SO6`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO6)):
   - Default lock directory `<git-common-dir>/tillr-scope-locks/` (overridable via `--scope-lock-dir <dir>`).
   - Acquire blocking `syscall.Flock(LOCK_EX)` on `.scan.lock`, scan `*.lock` files, probe each with `LOCK_EX|LOCK_NB` (unlinking stale unlocked leases), parse live JSON lease records (`pid`, `host`, `drain_root`, `tool`, `owns`, `acquired_at`), and fail fast with a clear conflict message naming the conflicting `pid`, `drain_root`, `tool`, and overlapping `owns` globs if any live lease overlaps.
   - Acquire `LOCK_EX|LOCK_NB` on `<sha256(absDrainRoot + "\n" + toolName)[:16]>.lock`, write and `fsync` the JSON payload, release `.scan.lock`, support `UpdateOwns(owns []string) error` on trunk settings reload, and release/unlink on `Close()`. Skip acquiring any lock when effective `owns` is empty.
2. In [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go), and [`tools/tillr-drain/keep/restart.go`](../../tools/tillr-drain/keep/restart.go):
   - Add `--tool <name>` and `--scope-lock-dir <dir>` to `loopFace` and `keep.Run`, forwarding both in `keep.LoopCommand` (rejecting conflicting duplicate `--tool` values between `keep` and trailing `LOOP_ARGS`) and preserving them in `resolveRestartArgs` across `keep --restart`.
   - Resolve settings with `Settings.ResolveTool(*toolName)` at startup, acquire the cooperative scope lock before entering the loop (releasing on exit), and pass `ToolName`, `ScopeOwns`, and the lock handle via `LoopConfig` / `ProcessSteps` (zero new fields or mutexes on `struct Loop`).
3. In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/drain/step_check.go`](../../tools/tillr-drain/drain/step_check.go), and [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go):
   - In `Loop.fenceViolation` / `changeFenceEscapeAt`, when effective `Scope.Owns` is non-empty, reject any changed path outside `Scope.Owns` ∪ item `shared_paths` with `ScopeEscape` (`"boundary-scope-escape"`) detail naming the offending path(s) and active `owns` patterns (`RefusalFence`).
   - Forward effective `--scope-owns` and the item's `--shared-path` entries from `ProcessSteps.Land` / `landArgs` to `tillr-land pass`.
   - Preserve `--tool <name>` and `.tillr/local.toml` in `reloadSettingsOnLanding`, updating effective `Sync.Roadmaps`, `Scope.Owns`, and the cooperative lease payload (surfacing any newly introduced overlap conflict loudly).
4. Add unit tests in `tools/tillr-drain/internal/scopelock/`, `tools/tillr-drain/keep/`, and existing test files under `tools/tillr-drain/drain/` covering cooperative lock acquisition, fail-fast overlap conflict messages, concurrent disjoint drains, stale unlocked lease reclamation, `--tool` forwarding and restart/reload preservation, pre-gate `owns` / `shared_paths` enforcement, and `landArgs` forwarding.

Run `just format`, `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `so1, so2, so3`
- **Cancelled by ruling:** `docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO6` — designer's reconciliation on 2026-12-20 (not an owner ruling; owner may overturn): `so4` already landed on `main` in `f8c5abdb` (`tools/tillr-drain/internal/scopelock/lock.go`, `tools/tillr-drain/drain/scope_owns_test.go`, and `tools/tillr-drain/drain/settings_reload.go`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/scopelock && go -C tools/tillr-drain test -timeout 60s ./keep -run '^(TestLoopCommand|TestResolveRestartArgs|TestTool)' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestScopeOwns|TestFence|TestSettingsReload)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-drain loop` and `tillr-drain keep` support `--tool <name>` and `--scope-lock-dir <dir>` (forwarded via `LoopCommand`, preserved across `keep --restart` and `reloadSettingsOnLanding`), and fail fast on unknown `--tool <name>`.
  - **c2:** Pre-gate `fenceViolation` rejects candidate edits outside `owns` ∪ item `shared_paths` with `RefusalFence` / `"boundary-scope-escape"`, and `ProcessSteps.Land` forwards `--scope-owns` and `--shared-path` to `tillr-land pass`.
  - **c3:** `internal/scopelock` acquires exclusive `flock` JSON lease files for scoped drains, reclaims stale unlocked leases, allows disjoint sibling drains concurrently, and fails fast with a conflict message naming `pid`, `drain_root`, `tool`, and overlapping globs when two live drains claim overlapping `owns`; unit tests, `TestArchitecture`, `just format`, and `just pack-sync` all pass.
