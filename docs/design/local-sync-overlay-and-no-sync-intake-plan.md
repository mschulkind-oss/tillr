---
title: "Per-drain .tillr/local.toml sync overlay and no-sync intake_sources - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - local-sync-overlay-and-no-sync-intake.md
summary: "Re-surveyed at commit 3537bed9b836 (originally 477902f3f831): two sequential build slices (lso1 for [sync] enabled, Settings.ApplySyncOverlay / settings.ReadWithSyncOverlay preserving 1-arg ReadWithOverlay and .tillr/local.toml [sync]/[scope]/[tickets]/[origin], and tillr-item sync overlay/no-sync/no-sync-* handling; lso2 for tillr-drain loop flags, skip behavior, and live-reload overlay preservation) with zero open-question waits."
---

# Per-drain `.tillr/local.toml` sync overlay and no-sync `intake_sources` - implementation plan

**Design:** [`local-sync-overlay-and-no-sync-intake.md`](./local-sync-overlay-and-no-sync-intake.md)
**Tree surveyed at:** `3537bed9b836` (2026-12-22; originally `477902f3f831` on 2026-12-10)

All decisions ([`D-LSO1`](./local-sync-overlay-and-no-sync-intake.md#D-LSO1)–[`D-LSO5`](./local-sync-overlay-and-no-sync-intake.md#D-LSO5)) are designer's decisions (synthesized from the operator request and code inspection, and reconciled on 2026-12-22 with [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3)), which the owner may overturn. Both tasks wait on zero open questions.

## Ground truth on HEAD (`3537bed9b836`)

- **`tools/tillr/settings/settings.go` (`Sync`, `Read`, `StartupLine`) and `tools/tillr/settings/scope.go` (`ReadWithOverlay`, `overlayLocal`, `ResolveTool`):** `Sync` already holds `Roadmaps`, `RoadmapsSet`, `DesignDirs`, and `DesignDirsSet`, with no `Enabled` field; `Read(root)` loads only `<root>/.tillr.toml` (recording `s.root` when `.tillr/local.toml` exists so `ResolveTool` applies `.tillr/local.toml` after `[tools.<name>]`). 1-argument `ReadWithOverlay(root string)` already exists and is called across `tools/tillr-bridge`, `tools/tillr-drain`, and settings tests; `overlayLocal` permits `[sync]` (`roadmaps`, `design_dirs`), `[scope]`, `[tickets]`, and `[origin]` in `.tillr/local.toml` (refusing every other table). Neither `ApplySyncOverlay` nor `ReadWithSyncOverlay` exists yet.
- **`tools/tillr-item/internal/cli/cli.go` (`syncFace`), `tools/tillr-item/item/sync_local.go` (`ReadSyncSettings`), `tools/tillr-item/item/sync_scope.go` (`ReadRoadmapDocuments`), and `tools/tillr-item/item/sync_design.go` (`configuredRoadmaps`):** `syncFace` calls `item.ReadRoadmapDocuments(*root, roadmaps)` and `item.ReadSyncSettings(*root)` (which still uses a duplicate loose `.tillr/local.toml` struct ignoring empty arrays and unknown keys), and `configuredRoadmaps` still falls back to `settings.Read(in.Root)`. Neither `syncFace` nor `ReadRoadmapDocuments` accepts `--config-overlay` or `--no-sync`.
- **`tools/tillr-item/item/sync.go` (`Sync`, `planSync`):** runs `syncCharter`, then `planSync`, then applies `plan.writes` (`sync-block`) and `plan.designMirror.creates` (`sync-design` / `sync-plan`). When the active charter's `intake_sources` omits `sync-*`, `ApplyFiledWithSource` returns `intake-source-not-allowed` (exit `1`), aborting `Sync` with empty stdout.
- **`tools/tillr-drain/main.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/sync.go`, `tools/tillr-drain/drain/settings_reload.go`, `tools/tillr-drain/drain/loop.go`:** `tillr-drain loop` and `reloadSettingsOnLanding` already call `settings.Read` followed by `ResolveTool` (preserving `--tool` and `.tillr/local.toml`), with no `--config-overlay` or `--no-sync`; `ProcessSteps.Sync` runs `tillr-item sync --json` and fails with `unexpected end of JSON input` on exit `1` with empty stdout.

## Map and traps

- **Drain architecture rules (`TestArchitecture`):** do NOT add any new domain `.go` file under `tools/tillr-drain/drain/` and do NOT add fields or mutexes to `struct Loop`. Place `ConfigOverlay` and `NoSync` on `LoopConfig` and `ProcessSteps` (and `Sync.Enabled` / `Sync.EnabledSet` on `settings.Sync`, already embedded in `LoopConfig.PostLanding`).
- **Preserve `settings.Read(root)` and 1-argument `settings.ReadWithOverlay(root)`:** do NOT route `settings.Read(root)` through `overlayLocal` (it must remain tracked-only so `ResolveTool` applies `[tools.<name>]` ahead of `.tillr/local.toml` and never double-applies `[tickets]`), and do NOT change the 1-argument signature of `settings.ReadWithOverlay(root string)` used by `tillr-bridge`, `tillr-drain`, `scope_test.go`, and `tickets_bridge_test.go`. Add `Settings.ApplySyncOverlay(overlayPath string)` and `settings.ReadWithSyncOverlay(root, overlayPath string)` instead.
- **Explicit empty `roadmaps = []` and `design_dirs = []` in overlay:** `RoadmapsSet` and `DesignDirsSet` already exist on `settings.Sync` and are set by `overlayLocal`; keep the same semantics in `ApplySyncOverlay` so an overlay setting `roadmaps = []` or `design_dirs = []` clears inherited values, whereas an overlay omitting a key preserves the lower layer. Delegate `item.ReadSyncSettings(root)` in `tools/tillr-item/item/sync_local.go` to `settings.ReadWithOverlay(root)` and update `TestReadSyncSettingsLocalOverlay` in `tools/tillr-item/item/sync_local_test.go` to match (replacing the legacy `empty-override-fields-inherit-base` assertion with clear-on-empty-array and omit-inherits-base cases). Avoid re-reading settings without `overlayPath` inside `ReadRoadmapDocuments` when `syncFace` already resolved `cfg.Sync` via `ReadWithSyncOverlay`.
- **Strict overlay validation (`.tillr/local.toml` vs. `--config-overlay`):** `.tillr/local.toml` (`overlayLocal`) MUST keep accepting its settled four-table allowlist — `[sync]` (`enabled`, `roadmaps`, `design_dirs`), `[scope]`, `[tickets]`, and `[origin]` (per [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3)) — and refuse every other table loudly. `--config-overlay <path>` (`ApplySyncOverlay` / `ReadWithSyncOverlay`) MUST accept **only** `[sync]` (`enabled`, `roadmaps`, `design_dirs`) and refuse every other table (including `[scope]`, `[tickets]`, `[origin]`, `[gate]`, `[trunk]`) and any unknown `[sync]` key loudly. A missing `.tillr/local.toml` is a clean no-op, whereas a missing explicit `--config-overlay <path>` must return an error.
- **Charter sync ordering:** in `item.Sync`, keep `syncCharter` ahead of the `d.AllowsIntakeSource` check so a trunk `config/tillr/charter.json` update that enables or disables `sync-*` takes effect immediately.
- **Formatting and pack mirror:** because changes touch `tools/tillr*`, stage new files (`git add`), run `just format`, and run `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task lso1: Add `[sync]` overlay loader in `tools/tillr/settings` and overlay / no-sync / no-`sync-*` handling in `tools/tillr-item`

Implement [`D-LSO1`](./local-sync-overlay-and-no-sync-intake.md#D-LSO1), [`D-LSO2`](./local-sync-overlay-and-no-sync-intake.md#D-LSO2), the `tillr-item` portion of [`D-LSO3`](./local-sync-overlay-and-no-sync-intake.md#D-LSO3), and the `tillr-item` portion of [`D-LSO4`](./local-sync-overlay-and-no-sync-intake.md#D-LSO4):

1. In [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) and [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go):
   - Add `Enabled bool`, `EnabledSet bool`, and `EffectiveEnabled() bool` (defaulting to `true`) to `Sync` (alongside existing `RoadmapsSet` and `DesignDirsSet`); parse `sync.enabled` (boolean) in `.tillr.toml` and surface `sync.enabled=false` in `StartupLine()` when disabled.
   - Keep `Read(root string)` tracked-only and keep 1-argument `ReadWithOverlay(root string)` unchanged in signature. Extend `overlayLocal` so its `[sync]` branch also parses `enabled` (boolean) while keeping `[sync]`, `[scope]`, `[tickets]`, and `[origin]` as `.tillr/local.toml`'s settled table allowlist (refusing all other tables).
   - Add `(s Settings) ApplySyncOverlay(overlayPath string) (Settings, error)` and `ReadWithSyncOverlay(root, overlayPath string) (Settings, error)` (layering `<root>/.tillr.toml` -> optional `<root>/.tillr/local.toml` -> required explicit `overlayPath` when non-empty). Share one `[sync]` overlay field parser between `overlayLocal` and `ApplySyncOverlay`; restrict `ApplySyncOverlay` to `[sync]` (`enabled`, `roadmaps`, `design_dirs`) with field-level merge (honoring explicit `roadmaps = []` and `design_dirs = []`) and loud refusal on any non-`[sync]` table (including `[scope]`, `[tickets]`, and `[origin]`), any unknown `[sync]` key, or a missing/unreadable/invalid explicit `overlayPath`.
2. In [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) (`syncFace`), [`tools/tillr-item/item/sync_local.go`](../../tools/tillr-item/item/sync_local.go), [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go), and [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go):
   - Delegate `item.ReadSyncSettings(root)` to `settings.ReadWithOverlay(root)` (removing the duplicate loose TOML parser in `sync_local.go`) and route `configuredRoadmaps` in `sync_design.go` through `ReadSyncSettings` when `in.Roadmaps` is empty. Update `TestReadSyncSettingsLocalOverlay` in [`tools/tillr-item/item/sync_local_test.go`](../../tools/tillr-item/item/sync_local_test.go) so explicit empty `roadmaps = []` / `design_dirs = []` clear inherited values while omitted keys inherit base.
   - Add `--config-overlay <path>` and `--no-sync` flags to `tillr-item sync`.
   - Load settings via `settings.ReadWithSyncOverlay(*root, *configOverlay)`. When `--no-sync` is set or `!cfg.Sync.EffectiveEnabled()`, emit a valid empty `item.sync` record (or text summary) and exit `0` without walking docs, opening the store, or invoking Vantage.
   - Pass resolved `roadmaps` (`--roadmap` flags if provided, else `cfg.Sync.Roadmaps`) and `cfg.Sync` via a `ReadRoadmapDocumentsWithSync(root string, roadmaps []string, syncCfg settings.Sync)` helper in `sync_scope.go` (preserving `ReadRoadmapDocuments(root, roadmaps)` for existing callers) into `SyncInput` so explicit `roadmaps = []` or `design_dirs` from `--config-overlay` are never overwritten by a second settings read without `overlayPath`.
3. In [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go):
   - After `syncCharter`, check the active store definition's `intake_sources`: if none of `sync-design`, `sync-plan`, or `sync-block` is allowed, return a valid empty no-op `SyncReport` (preserving any `charterNote`) and `nil` error.
   - When only a subset of `sync-*` doors is allowed, skip creating items for disallowed `sync-*` doors cleanly instead of aborting `Sync` with `intake-source-not-allowed`.
4. Add targeted unit tests in [`tools/tillr/settings/sync_test.go`](../../tools/tillr/settings/sync_test.go) and [`tools/tillr-item/`](../../tools/tillr-item/) covering `sync.enabled`, `.tillr/local.toml` `[sync]`/`[scope]`/`[tickets]`/`[origin]` preservation, `ReadWithSyncOverlay` precedence (`.tillr.toml` < `.tillr/local.toml` < `--config-overlay`) and `Read` -> `ResolveTool` -> `ApplySyncOverlay` precedence (`.tillr.toml` < `[tools.<name>]` < `.tillr/local.toml` < `--config-overlay`), field-level merge (explicit `roadmaps = []` and `design_dirs = []`), refusal of non-`[sync]` tables in `--config-overlay` (including `[scope]`, `[tickets]`, and `[origin]`) and missing `--config-overlay`, `--no-sync`, `[sync] enabled = false`, and charters whose `intake_sources` omits all or some `sync-*` doors.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings -run '^(TestSync|TestScope|TestToolProfile|TestLocalOverlay|TestEmptyLocalScope|TestReadWithoutLanding)' && go -C tools/tillr-item test -timeout 60s ./item -run '^(TestSync|TestReadSyncSettings|TestIntakeSource)' && go -C tools/tillr-item test -timeout 60s . -run '^(TestSync|TestIntakeSource)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `settings.Read(root)` stays tracked-only and 1-argument `settings.ReadWithOverlay(root)` keeps `.tillr/local.toml`'s `[sync]`/`[scope]`/`[tickets]`/`[origin]` allowlist (extending `[sync]` with boolean `enabled`, default `true`); `Settings.ApplySyncOverlay(overlayPath)` layers only an explicit `[sync]`-only `--config-overlay` file onto already-resolved settings (so `settings.Read(root)` -> `ResolveTool(name)` -> `ApplySyncOverlay(overlayPath)` yields `.tillr.toml` < `[tools.<name>]` < `.tillr/local.toml` < `--config-overlay`), while `settings.ReadWithSyncOverlay(root, overlayPath)` calls `ReadWithOverlay(root)` then `ApplySyncOverlay(overlayPath)` (`.tillr.toml` < `.tillr/local.toml` < `--config-overlay`); both honor explicit empty `roadmaps = []` and `design_dirs = []` and refuse any non-`[sync]` table in `--config-overlay` or missing explicit overlays loudly.
  - **c2:** `tillr-item sync` supports `--config-overlay` and `--no-sync`, delegates `item.ReadSyncSettings` to `settings.ReadWithOverlay`, respects `--roadmap` > `--config-overlay` > `.tillr/local.toml` > `.tillr.toml` precedence, and emits a valid empty `item.sync` JSON envelope with exit `0` when `--no-sync` or `[sync] enabled = false` is active.
  - **c3:** When a store charter's `intake_sources` omits all `sync-*` doors, `item.Sync` and `tillr-item sync --json` return a valid empty `item.sync` record with exit `0` (and partial `sync-*` allowlists skip disallowed doors without aborting); unit tests, `just format`, and `just pack-sync` pass.

### Task lso2: Wire `--config-overlay`, `--no-sync`, `[sync] enabled = false`, and reload preservation in `tools/tillr-drain`

Implement the `tillr-drain` portion of [`D-LSO3`](./local-sync-overlay-and-no-sync-intake.md#D-LSO3), [`D-LSO4`](./local-sync-overlay-and-no-sync-intake.md#D-LSO4), and [`D-LSO5`](./local-sync-overlay-and-no-sync-intake.md#D-LSO5):

1. In [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go):
   - Add `--config-overlay <path>` and `--no-sync` flags to `tillr-drain loop`.
   - Load repository settings via the existing `settings.Read(*root)` -> `ResolveTool(*toolName)` chain followed by `ApplySyncOverlay(*configOverlay)`, record `config-overlay` and `no-sync` in `startOpts`, and propagate `ConfigOverlay`, `NoSync`, `SyncRoadmaps`, and `SyncDisabled` (`*noSync || !repositorySettings.Sync.EffectiveEnabled()`) onto `drain.LoopConfig` and `drain.ProcessSteps`.
2. In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go):
   - Add `ConfigOverlay` and `SyncDisabled` fields (with thread-safe setter) on `ProcessSteps` and `ConfigOverlay` / `NoSync` on `LoopConfig` (zero new fields or mutexes on `struct Loop`).
   - When `SyncDisabled` is true, `ProcessSteps.Sync` skips spawning `tillr-item sync` and returns `SyncOutcome{Skipped: "sync disabled"}` with `nil` error; `Loop` skips background Vantage index refresh when sync is disabled.
   - When `ConfigOverlay != ""` and sync is enabled, `ProcessSteps.Sync` passes `--config-overlay <path>` to `tillr-item sync`.
3. In [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go):
   - Update `reloadSettingsOnLanding` to chain `next.ApplySyncOverlay(l.cfg.ConfigOverlay)` after `settings.Read(l.cfg.Root)` -> `next.ResolveTool(l.cfg.ToolName)` so trunk `.tillr.toml` reloads preserve `--tool`, `.tillr/local.toml`, and `--config-overlay`, then apply `l.cfg.NoSync` and update `ProcessSteps` (`SetSyncRoadmaps`, `SetSyncDisabled`).
4. Add unit tests in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (extending existing test files such as `sync_scope_test.go`, `sync_scope_ext_test.go`, or `settings_reload_test.go`) covering `--config-overlay`, `--no-sync`, `.tillr/local.toml` `[sync] enabled = false`, reload preservation across a trunk `.tillr.toml` landing (including alongside `--tool`), and `ProcessSteps.Sync` against a store whose charter omits `sync-*`.

Run `just format`, `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `lso1`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestLoopSync|TestSyncScope|TestSettingsReload)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-drain loop` accepts `--config-overlay` and `--no-sync`, loads settings via `settings.Read` -> `ResolveTool` -> `ApplySyncOverlay`, and forwards `--config-overlay` to `tillr-item sync` when sync is enabled.
  - **c2:** When `--no-sync` or `[sync] enabled = false` is active, `ProcessSteps.Sync` returns `SyncOutcome{Skipped: "sync disabled"}` without spawning `tillr-item sync`, and `reloadSettingsOnLanding` preserves `--tool`, `.tillr/local.toml`, `--config-overlay`, and `--no-sync` across trunk `.tillr.toml` landings.
  - **c3:** `tillr-drain` starts and runs `Sync` cleanly against a store charter whose `intake_sources` omits `sync-*` (no `unexpected end of JSON input` fault); unit tests, `TestArchitecture`, `just format`, and `just pack-sync` all pass without adding domain `.go` files to `drain/` or fields/mutexes to `struct Loop`.
