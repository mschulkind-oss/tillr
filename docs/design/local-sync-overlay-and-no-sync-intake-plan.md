---
title: "Per-drain .tillr/local.toml sync overlay and no-sync intake_sources — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-10
planning-actions: none
depends-on:
  - local-sync-overlay-and-no-sync-intake.md
summary: "Surveyed at commit 477902f3f831: two sequential build slices (lso1 for settings overlay and tillr-item sync no-op/no-sync-* handling; lso2 for tillr-drain loop flags, skip behavior, and live-reload overlay preservation) with zero open-question waits."
---

# Per-drain `.tillr/local.toml` sync overlay and no-sync `intake_sources` — implementation plan

**Design:** [`local-sync-overlay-and-no-sync-intake.md`](./local-sync-overlay-and-no-sync-intake.md)
**Tree surveyed at:** `477902f3f831` (2026-12-10)

All decisions ([`D-LSO1`](./local-sync-overlay-and-no-sync-intake.md#D-LSO1)–[`D-LSO5`](./local-sync-overlay-and-no-sync-intake.md#D-LSO5)) are designer's decisions (synthesized from the `TILLR-38` operator request and code inspection), which the owner may overturn. Both tasks wait on zero open questions.

## Ground truth on HEAD (`477902f3f831`)

- **`tools/tillr/settings/settings.go` (`Sync`, `Read`, `StartupLine`):** `Sync` holds `Roadmaps`, `DesignDirs`, and `DesignDirsSet` with no `Enabled` field; `Read(root)` parses only `<root>/.tillr.toml` and refuses unknown `[sync]` keys.
- **`tools/tillr-item/internal/cli/cli.go` (`syncFace`) and `tools/tillr-item/item/sync_scope.go` (`ReadRoadmapDocuments`):** `syncFace` reads `<root>/.tillr.toml` via `settings.Read(*root)` and passes `--roadmap` flags to `ReadRoadmapDocuments` (which also calls `settings.Read(root)` when `roadmaps` is empty); neither accepts `--config-overlay` or `--no-sync`.
- **`tools/tillr-item/item/sync.go` (`Sync`, `planSync`):** runs `syncCharter`, then `planSync`, then applies `plan.writes` (`sync-block`) and `plan.designMirror.creates` (`sync-design` / `sync-plan`). When the active charter's `intake_sources` omits `sync-*`, `ApplyFiledWithSource` returns `intake-source-not-allowed` (exit `1`), aborting `Sync` with empty stdout.
- **`tools/tillr-drain/main.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/sync.go`, `tools/tillr-drain/drain/settings_reload.go`, `tools/tillr-drain/drain/loop.go`:** `tillr-drain loop` reads `<root>/.tillr.toml` via `settings.Read(*root)` with no `--config-overlay` or `--no-sync`; `ProcessSteps.Sync` runs `tillr-item sync --json` and fails with `unexpected end of JSON input` on exit `1` with empty stdout; `reloadSettingsOnLanding` re-reads only `settings.Read(l.cfg.Root)`.

## Map and traps

- **Drain architecture rules (`TestArchitecture`):** do NOT add any new domain `.go` file under `tools/tillr-drain/drain/` and do NOT add fields or mutexes to `struct Loop`. Place `ConfigOverlay` and `NoSync` on `LoopConfig` and `ProcessSteps` (and `Sync.Enabled` / `Sync.EnabledSet` on `settings.Sync`, already embedded in `LoopConfig.PostLanding`).
- **Explicit empty `roadmaps = []` in overlay:** track `RoadmapsSet bool` on `settings.Sync` so an overlay setting `roadmaps = []` clears a base `.tillr.toml`'s non-empty `roadmaps`, whereas an overlay omitting `roadmaps` preserves the base `roadmaps`.
- **Strict overlay validation:** `.tillr/local.toml` and `--config-overlay <path>` must reject any table other than `[sync]` and any unknown key under `[sync]`. A missing `.tillr/local.toml` is a clean no-op, whereas a missing explicit `--config-overlay <path>` must return an error.
- **Charter sync ordering:** in `item.Sync`, keep `syncCharter` ahead of the `d.AllowsIntakeSource` check so a trunk `config/tillr/charter.json` update that enables or disables `sync-*` takes effect immediately.
- **Formatting and pack mirror:** because changes touch `tools/tillr*`, stage new files (`git add`), run `just format`, and run `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task lso1: Add `[sync]` overlay loader in `tools/tillr/settings` and overlay / no-sync / no-`sync-*` handling in `tools/tillr-item`

Implement [`D-LSO1`](./local-sync-overlay-and-no-sync-intake.md#D-LSO1), [`D-LSO2`](./local-sync-overlay-and-no-sync-intake.md#D-LSO2), the `tillr-item` portion of [`D-LSO3`](./local-sync-overlay-and-no-sync-intake.md#D-LSO3), and the `tillr-item` portion of [`D-LSO4`](./local-sync-overlay-and-no-sync-intake.md#D-LSO4):

1. In [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go):
   - Add `Enabled bool`, `EnabledSet bool`, `RoadmapsSet bool`, and `EffectiveEnabled() bool` (defaulting to `true`) to `Sync`; parse `sync.enabled` (boolean) in `.tillr.toml` and surface `sync.enabled=false` in `StartupLine()` when disabled.
   - Add `ReadWithOverlay(root, overlayPath string) (Settings, error)` layering `<root>/.tillr.toml` -> optional `<root>/.tillr/local.toml` -> required explicit `overlayPath` (when non-empty), restricting overlay files to `[sync]` (`enabled`, `roadmaps`, `design_dirs`) with field-level merge and loud refusal on unknown tables, unknown keys, or unreadable/missing explicit overlay files. Route `Read(root)` through `ReadWithOverlay(root, "")`.
2. In [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) (`syncFace`) and [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go):
   - Add `--config-overlay <path>` and `--no-sync` flags to `tillr-item sync`.
   - Load settings via `settings.ReadWithOverlay(*root, *configOverlay)`. When `--no-sync` is set or `!cfg.Sync.EffectiveEnabled()`, emit a valid empty `item.sync` record (or text summary) and exit `0` without walking docs or invoking Vantage.
   - Pass resolved `roadmaps` (`--roadmap` flags if provided, else `cfg.Sync.Roadmaps`) and `cfg.Sync.EffectiveDesignDirs()` into `ReadRoadmapDocuments` / `SyncInput`.
3. In [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go):
   - After `syncCharter`, check the active store definition's `intake_sources`: if none of `sync-design`, `sync-plan`, or `sync-block` is allowed, return a valid empty no-op `SyncReport` (preserving any `charterNote`) and `nil` error.
   - When only a subset of `sync-*` doors is allowed, skip creating items for disallowed `sync-*` doors cleanly instead of aborting `Sync` with `intake-source-not-allowed`.
4. Add targeted unit tests in [`tools/tillr/settings/sync_test.go`](../../tools/tillr/settings/sync_test.go) and [`tools/tillr-item/`](../../tools/tillr-item/) covering overlay precedence, field-level merge, refusal of non-`[sync]` overlay tables and missing `--config-overlay`, `--no-sync`, `[sync] enabled = false`, and charters whose `intake_sources` omits all or some `sync-*` doors.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings -run '^TestSync' && go -C tools/tillr-item test -timeout 60s ./item -run '^(TestSync|TestIntakeSource)' && go -C tools/tillr-item test -timeout 60s . -run '^(TestSync|TestIntakeSource)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `settings.ReadWithOverlay` merges `.tillr.toml` < `.tillr/local.toml` (optional) < `--config-overlay` (required when set) for `[sync]` (`enabled`, `roadmaps`, `design_dirs`), defaults `sync.enabled` to `true`, honors explicit empty `roadmaps = []`, and refuses non-`[sync]` overlay tables or missing explicit overlays loudly.
  - **c2:** `tillr-item sync` supports `--config-overlay` and `--no-sync`, respects `--roadmap` > overlay > `.tillr.toml` precedence, and emits a valid empty `item.sync` JSON envelope with exit `0` when `--no-sync` or `[sync] enabled = false` is active.
  - **c3:** When a store charter's `intake_sources` omits all `sync-*` doors, `item.Sync` and `tillr-item sync --json` return a valid empty `item.sync` record with exit `0` (and partial `sync-*` allowlists skip disallowed doors without aborting); unit tests, `just format`, and `just pack-sync` pass.

### Task lso2: Wire `--config-overlay`, `--no-sync`, `[sync] enabled = false`, and reload preservation in `tools/tillr-drain`

Implement the `tillr-drain` portion of [`D-LSO3`](./local-sync-overlay-and-no-sync-intake.md#D-LSO3), [`D-LSO4`](./local-sync-overlay-and-no-sync-intake.md#D-LSO4), and [`D-LSO5`](./local-sync-overlay-and-no-sync-intake.md#D-LSO5):

1. In [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go):
   - Add `--config-overlay <path>` and `--no-sync` flags to `tillr-drain loop`.
   - Load repository settings via `settings.ReadWithOverlay(*root, *configOverlay)`, record `config-overlay` and `no-sync` in `startOpts`, and propagate `ConfigOverlay`, `NoSync`, `SyncRoadmaps`, and `SyncDisabled` (`*noSync || !repositorySettings.Sync.EffectiveEnabled()`) onto `drain.LoopConfig` and `drain.ProcessSteps`.
2. In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go):
   - Add `ConfigOverlay` and `SyncDisabled` fields (with thread-safe setter) on `ProcessSteps` and `ConfigOverlay` / `NoSync` on `LoopConfig` (zero new fields or mutexes on `struct Loop`).
   - When `SyncDisabled` is true, `ProcessSteps.Sync` skips spawning `tillr-item sync` and returns `SyncOutcome{Skipped: "sync disabled"}` with `nil` error; `Loop` skips background Vantage index refresh when sync is disabled.
   - When `ConfigOverlay != ""` and sync is enabled, `ProcessSteps.Sync` passes `--config-overlay <path>` to `tillr-item sync`.
3. In [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go):
   - Update `reloadSettingsOnLanding` to call `settings.ReadWithOverlay(l.cfg.Root, l.cfg.ConfigOverlay)` so trunk `.tillr.toml` reloads preserve `.tillr/local.toml` and `--config-overlay`, then apply `l.cfg.NoSync` and update `ProcessSteps` (`SetSyncRoadmaps`, `SetSyncDisabled`).
4. Add unit tests in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (extending existing test files such as `sync_scope_test.go`, `sync_scope_ext_test.go`, or `settings_reload_test.go`) covering `--config-overlay`, `--no-sync`, `.tillr/local.toml` `[sync] enabled = false`, reload preservation across a trunk `.tillr.toml` landing, and `ProcessSteps.Sync` against a store whose charter omits `sync-*`.

Run `just format`, `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `lso1`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestLoopSync|TestSyncScope|TestSettingsReload)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-drain loop` accepts `--config-overlay` and `--no-sync`, reads settings via `settings.ReadWithOverlay`, and forwards `--config-overlay` to `tillr-item sync` when sync is enabled.
  - **c2:** When `--no-sync` or `[sync] enabled = false` is active, `ProcessSteps.Sync` returns `SyncOutcome{Skipped: "sync disabled"}` without spawning `tillr-item sync`, and `reloadSettingsOnLanding` preserves `.tillr/local.toml`, `--config-overlay`, and `--no-sync` across trunk `.tillr.toml` landings.
  - **c3:** `tillr-drain` starts and runs `Sync` cleanly against a store charter whose `intake_sources` omits `sync-*` (no `unexpected end of JSON input` fault); unit tests, `TestArchitecture`, `just format`, and `just pack-sync` all pass without adding domain `.go` files to `drain/` or fields/mutexes to `struct Loop`.
