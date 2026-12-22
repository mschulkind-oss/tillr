---
title: "Per-drain .tillr/local.toml sync overlay and no-sync intake_sources"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-22
tags:
  - tillr
  - sync
  - settings
  - drain
  - design
summary: "Supports an untracked per-drain [sync] overlay (.tillr/local.toml, --config-overlay, and --no-sync on tillr-drain loop and tillr-item sync) and clean no-op sync handling when [sync] enabled = false or a charter's intake_sources omits sync-*."
depends-on:
  - tillr-intake-paths.md
  - headless-roadmap-sync.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Per-drain `.tillr/local.toml` sync overlay and no-sync `intake_sources`

**Status:** 2026-12-10 (reconciled 2026-12-22 against `3537bed9b836`). Decided; implementation of `lso1` and `lso2` has not started. [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2) (`046e5c87`) and [`D-ETB10`](./external-ticket-bridge.md#D-ETB10) (`4f2640d7`) already landed 1-argument `settings.ReadWithOverlay(root string)` and `.tillr/local.toml` `[sync]`/`[scope]`/`[tickets]` support in `tools/tillr/settings/scope.go`; [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3) later added `[origin]` as that overlay's fourth accepted table in `6770a14f`. Originally surveyed at `477902f3f831`. [`D-LSO1`](#D-LSO1) through [`D-LSO5`](#D-LSO5) in the [Decision Ledger](#4-decision-ledger) (including the 2026-12-22 reconciliation amendments) are designer's decisions, not owner rulings; the owner may overturn any of them. The two implementation tasks (`lso1` and `lso2`) live in [`local-sync-overlay-and-no-sync-intake-plan.md`](./local-sync-overlay-and-no-sync-intake-plan.md).

> **In short.** In multi-drain monorepos, sibling drains running in separate clones against the same shared branch cannot disable `[sync]` (`enabled = false`) or pass a per-invocation `--config-overlay` without mutating tracked `.tillr.toml`. Separately, when a store charter's `intake_sources` omits `sync-*`, `tillr-item sync` aborts on `intake-source-not-allowed` with empty stdout and exit code `1`, causing `tillr-drain loop` to fault on startup with `tillr-item sync answered no item.sync record (unexpected end of JSON input)`.

**Why it matters.** Sibling drains sharing a branch need per-clone sync scoping (or sync disabled entirely) without dirtying tracked `.tillr.toml`, and request-only or ticket-only stores whose charter excludes `sync-design`, `sync-plan`, and `sync-block` must start cleanly instead of failing on startup sync.

**The shape.** Add `[sync] enabled` (default `true`) and composable `[sync]` overlay loaders (`Settings.ApplySyncOverlay(overlayPath string)` and `settings.ReadWithSyncOverlay(root, overlayPath string)`, preserving existing `settings.Read(root)` and 1-argument `settings.ReadWithOverlay(root)`) layering `<root>/.tillr.toml` -> optional `[tools.<name>]` -> optional `<root>/.tillr/local.toml` (`[sync]`, `[scope]`, `[tickets]`, `[origin]`) -> explicit `--config-overlay <path>` (`[sync]`-only) -> CLI flags (`--roadmap`, `--no-sync`) across `tillr-item sync` and `tillr-drain loop` (preserved across trunk `.tillr.toml` reloads). Make `tillr-item sync` emit a valid empty `item.sync` record (exit `0`) when sync is disabled or when the active charter's `intake_sources` disallows all `sync-*` doors, and make `tillr-drain loop` skip spawning `tillr-item sync` when sync is disabled.

**Cost.** Zero schema changes, zero new binaries, and zero new fields or mutexes on `struct Loop`. `.tillr/local.toml` keeps its settled `[sync]`/`[scope]`/`[tickets]`/`[origin]` allowlist (refusing every other table), while an explicit `--config-overlay` file containing keys outside `[sync]` (or a missing explicit `--config-overlay` path) fails loudly at startup instead of silently falling back.

**Start at [Section 2](#2-overlay-precedence-and-no-sync-semantics)** - the five decisions covering `[sync] enabled`, overlay precedence, CLI flags, no-`sync-*` charter behavior, and verification.

**Needs your ruling:** None. All five decisions follow directly from the operator request, settled [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3), the standing no-silent-fallback rule, and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). The 2026-12-22 operating-rulings and intake-path reconciliations introduce no contrary requirement: intake remains charter-governed, disabled sync remains a clean no-op, and routine no-sync routing needs no new owner question. Designer's decisions [`D-LSO1`](#D-LSO1)–[`D-LSO5`](#D-LSO5) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./local-sync-overlay-and-no-sync-intake-plan.md) (`lso1`–`lso2` implementation slices), [Drain `[scope] owns` and `[tools.<name>]` profiles](./scope-owns-tool-profiles-and-cooperative-locks.md) (`D-SO2`), [External ticket bridge](./external-ticket-bridge.md) (`D-ETB10`), [Headless roadmap sync](./headless-roadmap-sync.md) (`D-HRS3`), and [Intake paths](./tillr-intake-paths.md) (charter `intake_sources` allowlist).

---

## 1. Diagnosis

Originally verified on `477902f3f831` (2026-12-10) and re-verified on `3537bed9b836` (2026-12-22) across [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go), [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), [`tools/tillr-item/item/sync_local.go`](../../tools/tillr-item/item/sync_local.go), [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), and [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go):

1. **Missing `[sync] enabled`, explicit `--config-overlay`, and unified `tillr-item` overlay reader.**
   - `type Sync struct` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) holds `Roadmaps`, `RoadmapsSet`, `DesignDirs`, and `DesignDirsSet`, with no `Enabled` toggle.
   - `tools/tillr/settings/scope.go` already defines 1-argument `ReadWithOverlay(root string)` (called by `tools/tillr-bridge`, `tools/tillr-drain`, and settings tests), `overlayLocal` (allowing `[sync]`, `[scope]`, `[tickets]`, and `[origin]` in `<root>/.tillr/local.toml` per [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3), with `[sync]` currently accepting only `roadmaps` and `design_dirs`), and `Settings.ResolveTool(name string)` (layering `[tools.<name>]` ahead of `overlayLocal`). `settings.Read(root)` deliberately reads only `<root>/.tillr.toml` so `ResolveTool` can apply `[tools.<name>]` before `.tillr/local.toml` without double-applying `[tickets]` or `[origin]` entries.
   - Meanwhile, `item.ReadSyncSettings` in [`tools/tillr-item/item/sync_local.go`](../../tools/tillr-item/item/sync_local.go) still maintains a separate loose `.tillr/local.toml` decoder that ignores empty arrays (`roadmaps = []`, `design_dirs = []`) and unknown keys, and `configuredRoadmaps` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) calls `settings.Read` directly.
   - Neither `tillr-drain loop` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) nor `tillr-item sync` ([`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go)) accepts `--config-overlay` or `--no-sync`, and `reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) preserves `--tool` and `.tillr/local.toml` via `settings.Read` + `ResolveTool` but does not re-apply `--config-overlay` or `--no-sync`.

2. **Startup EOF fault when charter `intake_sources` omits `sync-*`.**
   - In [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), `ApplyFiledWithSource` refuses creating a new item with `Rejectionf("intake-source-not-allowed", ...)` (exit code `record.ExitNegative`, `1`) whenever `payload.IntakeSource` is absent from the store charter's `intake_sources`.
   - In [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), `Sync` calls `ApplyFiledWithSource` for `plan.designMirror.creates` (`sync-design` / `sync-plan`) and returns `SyncReport{}, err` directly on error.
   - `syncFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) passes that error to `fail(err)`, which prints to `stderr`, writes nothing to `stdout`, and exits with `1` (`record.ExitNegative`).
   - `ProcessSteps.Sync` in [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) treats exit code `1` as "sync ran with findings" and unmarshals `stdout` as an `item.sync` JSON envelope, failing with `tillr-item sync answered no item.sync record (unexpected end of JSON input)`.

---

## 2. Overlay precedence and no-sync semantics

### 2.1 `[sync] enabled` setting (`D-LSO1`)

- Extend `settings.Sync` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (which already holds `Roadmaps`, `RoadmapsSet`, `DesignDirs`, and `DesignDirsSet`) with `Enabled bool` and `EnabledSet bool`, plus `EffectiveEnabled() bool` returning `true` when `EnabledSet` is `false` and `s.Enabled` when `EnabledSet` is `true`.
- Parse `sync.enabled` as a strict boolean in `.tillr.toml`, `.tillr/local.toml`, and `--config-overlay`; refuse non-boolean values with the existing `refuse` diagnostic format.
- Update `Settings.StartupLine()` to surface `sync.enabled=false` when `!s.Sync.EffectiveEnabled()` while preserving existing `sync.roadmaps=...` formatting for all existing callers and tests.
- **Rejected alternative:** Representing disabled sync only by setting `roadmaps = []`. Rejected because an empty `roadmaps` list already means "all tracked documents" (`all-documents`), not "disabled".

### 2.2 Per-drain `[sync]` overlay files and precedence (`D-LSO2`)

*Amended 2026-12-22 (designer's decision; owner may overturn) to reconcile with [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2) and [`D-ETB10`](./external-ticket-bridge.md#D-ETB10):*

- **Preserve existing readers:** Keep `settings.Read(root string) (Settings, error)` loading only tracked `<root>/.tillr.toml` (so `Settings.ResolveTool` applies `[tools.<name>]` before `.tillr/local.toml` and never double-applies `[tickets]` entries), and keep 1-argument `settings.ReadWithOverlay(root string) (Settings, error)` in [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go) unchanged for its existing callers across `tools/tillr-bridge`, `tools/tillr-drain`, and settings tests.
- **Add composable `[sync]` overlay entry points in [`tools/tillr/settings/scope.go`](../../tools/tillr/settings/scope.go):**
  - `(s Settings) ApplySyncOverlay(overlayPath string) (Settings, error)` — returns `s, nil` when `overlayPath == ""`; otherwise reads `overlayPath` (failing loudly when missing, unreadable, or invalid TOML), accepts **only** the `[sync]` table (`enabled`, `roadmaps`, `design_dirs`, refusing every other table and any unknown `[sync]` key loudly), and merges only explicitly set `[sync]` fields onto `s` (including explicit `roadmaps = []` via `RoadmapsSet` and explicit `design_dirs = []` via `DesignDirsSet`).
  - `settings.ReadWithSyncOverlay(root, overlayPath string) (Settings, error)` — calls `ReadWithOverlay(root)` followed by `ApplySyncOverlay(overlayPath)` for callers without `--tool` selection (such as `tillr-item sync`).
- Layer configuration from lowest to highest precedence:
  1. Built-in defaults (`sync.enabled = true`, `sync.roadmaps = []`, `sync.design_dirs = ["docs/design/"]`).
  2. Tracked `<root>/.tillr.toml`.
  3. Selected `[tools.<name>]` profile from `<root>/.tillr.toml` when `--tool <name>` is active (`Settings.ResolveTool`, per [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2)).
  4. Untracked `<root>/.tillr/local.toml` (`overlayLocal`) - optional: missing file is a clean no-op; unreadable or invalid TOML fails loudly. Retains its settled four-table allowlist (`[sync]`, `[scope]`, `[tickets]`, `[origin]`, per [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3)) and refuses every other table loudly; extends its `[sync]` keys to accept `enabled` (boolean) alongside `roadmaps` and `design_dirs`.
  5. Explicit `--config-overlay <path>` (`ApplySyncOverlay`) - required when non-empty: missing, unreadable, or invalid TOML fails loudly (no silent fallback on a mistyped path). Accepts **only** the `[sync]` table (`enabled`, `roadmaps`, `design_dirs`) and refuses every other table (including `[scope]`, `[tickets]`, `[origin]`, `[gate]`, `[trunk]`, `[review]`, `[push]`, `[lanes.env]`) and any unknown `[sync]` key loudly.
  6. Explicit CLI flags: repeatable `--roadmap <path>` on `tillr-item sync` (overrides `sync.roadmaps`) and `--no-sync` on both `tillr-drain loop` and `tillr-item sync` (forces `sync.enabled = false`).
- **Field-level merge and single parser:** Share one `[sync]` overlay field-parsing helper between `overlayLocal` and `ApplySyncOverlay`: only keys explicitly set in a higher layer override lower layers (an explicit `roadmaps = []` or `design_dirs = []` clears inherited values, while an omitted key inherits the lower layer). Route `item.ReadSyncSettings(root)` in [`tools/tillr-item/item/sync_local.go`](../../tools/tillr-item/item/sync_local.go) through `settings.ReadWithOverlay(root)` so `tillr-item` no longer maintains a second loose TOML parser (and update `TestReadSyncSettingsLocalOverlay` in [`tools/tillr-item/item/sync_local_test.go`](../../tools/tillr-item/item/sync_local_test.go) to match the unified clear-on-empty-array semantics).
- **Rejected alternatives:**
  - *Changing `settings.ReadWithOverlay` to two arguments or routing `settings.Read(root)` through `overlayLocal`:* rejected because 1-argument `ReadWithOverlay(root)` already serves `tillr-bridge`, `tillr-drain`, and tests, and making `Read(root)` apply `.tillr/local.toml` would invert `[tools.<name>]` < `.tillr/local.toml` precedence and double-apply `[tickets]` bridges in `ResolveTool`.
  - *Narrowing `.tillr/local.toml` back to `[sync]`-only:* rejected because settled [`D-SO2`](./scope-owns-tool-profiles-and-cooperative-locks.md#D-SO2), [`D-ETB10`](./external-ticket-bridge.md#D-ETB10), and [`D-HRS3`](./headless-roadmap-sync.md#D-HRS3) depend on `[scope]`, `[tickets]`, and `[origin]` in `.tillr/local.toml`.
  - *Allowing `--config-overlay` to override arbitrary `.tillr.toml` tables (`[gate]`, `[trunk]`, `[review]`, `[push]`, `[lanes.env]`, `[scope]`, `[tickets]`, `[origin]`):* rejected because the explicit overlay flag is scoped specifically to `[sync]` overrides, trunk-governed invariants must stay in tracked `.tillr.toml`, and the bridge/origin designs require their machine-local additions to stay in the established `.tillr/local.toml` allowlist rather than a second config file.

### 2.3 CLI flags and live-reload preservation (`D-LSO3`)

*Reconciled 2026-12-22 (designer's decision; owner may overturn) to preserve `ResolveTool` ahead of `ApplySyncOverlay`:*

- Add `--config-overlay <path>` and `--no-sync` flags to both:
  - `tillr-item sync` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), reading settings via `settings.ReadWithSyncOverlay(*root, *configOverlay)` and passing resolved `Roadmaps` (from `--roadmap` if supplied, else `cfg.Sync.Roadmaps`) and `cfg.Sync` (via a `ReadRoadmapDocumentsWithSync` helper in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) that preserves `ReadRoadmapDocuments(root, roadmaps)` for existing callers) into `item.SyncInput` so an explicit `roadmaps = []` or `design_dirs` in `--config-overlay` is never clobbered by a second read without `overlayPath`.
  - `tillr-drain loop` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), preserving the existing `settings.Read(*root)` -> `ResolveTool(*toolName)` sequence and chaining `.ApplySyncOverlay(*configOverlay)`, recording `config-overlay` and `no-sync` in startup options, and propagating `ConfigOverlay` and `NoSync` onto `drain.LoopConfig` and `drain.ProcessSteps` (zero new fields or mutexes on `struct Loop`).
- Pass `--config-overlay <path>` through when `ProcessSteps.Sync` invokes `tillr-item sync`.
- Update `reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) to chain `next.ApplySyncOverlay(l.cfg.ConfigOverlay)` after `settings.Read(l.cfg.Root)` -> `next.ResolveTool(l.cfg.ToolName)` and apply `l.cfg.NoSync`, then update `ProcessSteps` (`SetSyncRoadmaps` and `SetSyncDisabled`) so a trunk landing editing `.tillr.toml` never clobbers `--tool`, `.tillr/local.toml`, `--config-overlay`, or `--no-sync`.
- **Rejected alternative:** Reading `--config-overlay` only once at `tillr-drain loop` startup and letting `reloadSettingsOnLanding` overwrite `PostLanding.Sync` from `.tillr.toml`. Rejected because a subsequent `.tillr.toml` landing on trunk would silently revert a sibling drain's local `[sync]` override mid-run.

### 2.4 Clean no-op sync when disabled or `intake_sources` omits `sync-*` (`D-LSO4`)

- **When sync is disabled (`--no-sync` or effective `[sync] enabled = false`):**
  - `tillr-item sync` skips document walking, Vantage index invocation, and store item mutations, emits a valid empty `item.sync` envelope (`SyncReport` with zero counts and no findings) when `--json` is set (or clean text summary otherwise), and exits `0` (`record.ExitOK`).
  - `ProcessSteps.Sync` in [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) skips spawning `tillr-item sync` and returns `SyncOutcome{Skipped: "sync disabled"}` with `nil` error (`SyncOutcome.Line()` renders `sync skipped: sync disabled`). `Loop` skips background Vantage index refresh when sync is disabled.
- **When the store charter's `intake_sources` omits `sync-*`:**
  - In `item.Sync` ([`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go)), run `syncCharter` first so any trunk `config/tillr/charter.json` update is applied before reading the active definition `d`.
  - Check whether `d` allows any sync door (`d.AllowsIntakeSource(IntakeSourceSyncDesign) || d.AllowsIntakeSource(IntakeSourceSyncPlan) || d.AllowsIntakeSource(IntakeSourceSyncBlock)`).
  - When **none** of the three `sync-*` doors is allowed by `d`, return a valid empty no-op `SyncReport` (with any `charterNote` preserved if charter sync itself failed, and zero item findings) and `nil` error - so `tillr-item sync --json` emits a valid `item.sync` JSON record and exits `0`, and `tillr-drain loop` starts cleanly without EOF.
  - When a **partial** subset of `sync-*` doors is allowed (for example, `sync-plan` allowed while `sync-design` is omitted), skip creating new items whose `intakeSource` is disallowed by `d.AllowsIntakeSource` instead of aborting `Sync` with an unhandled rejection. Existing stored items are untouched.
- **Rejected alternative:** Treating exit code `1` with empty stdout in `ProcessSteps.Sync` as a silent no-op. Rejected because swallowing empty-stdout failures would mask genuine crashes or usage errors in `tillr-item sync`, violating the no-silent-fallback rule.

### 2.5 Regression coverage and architecture compliance (`D-LSO5`)

- Add unit tests across all three modules:
  - [`tools/tillr/settings/`](../../tools/tillr/settings/): `[sync] enabled` default/explicit parsing, `.tillr/local.toml` `[sync]` (including `enabled`) alongside preserved `[scope]`, `[tickets]`, and `[origin]` support, `ReadWithSyncOverlay` precedence (`.tillr.toml` < `.tillr/local.toml` < `--config-overlay`) and `Read` -> `ResolveTool` -> `ApplySyncOverlay` precedence (`.tillr.toml` < `[tools.<name>]` < `.tillr/local.toml` < `--config-overlay`), field-level `[sync]` merging (including explicit empty `roadmaps = []` and `design_dirs = []`), refusal of non-`[sync]` tables in `--config-overlay` (including `[scope]`, `[tickets]`, `[origin]`, `[gate]`, `[trunk]`) and tables outside `[sync]`/`[scope]`/`[tickets]`/`[origin]` in `.tillr/local.toml`, and refusal of a missing explicit `--config-overlay` path, while keeping `Read(root)` tracked-only and 1-arg `ReadWithOverlay(root)` passing existing `scope_test.go`, `tickets_bridge_test.go`, and `origin_test.go` tests.
  - [`tools/tillr-item/`](../../tools/tillr-item/): unified `ReadSyncSettings` overlay semantics (explicit empty arrays clear inherited values, omitted keys inherit base), `--config-overlay` and `--no-sync` CLI behavior, `--roadmap` overriding overlay `roadmaps`, and `item.Sync` / `tillr-item sync --json` against a store charter whose `intake_sources` omits `sync-*` (valid empty `item.sync` JSON and exit `0`) plus partial `sync-*` allowlists.
  - [`tools/tillr-drain/`](../../tools/tillr-drain/): `--config-overlay` and `--no-sync` on `tillr-drain loop`, `[sync] enabled = false` skipping `tillr-item sync`, `reloadSettingsOnLanding` preserving `--tool`, `.tillr/local.toml`, and `--config-overlay`, and `ProcessSteps.Sync` succeeding against a no-`sync-*` charter store without EOF.
- Keep `tools/tillr-drain` strictly compliant with `TestArchitecture`: no new domain `.go` file under `tools/tillr-drain/drain/` and zero new fields or mutexes on `struct Loop`. Run `just format` and `just pack-sync` on every Go change.

---

## 3. State ownership, invariants, and verification

- **Tracked config stays clean:** Sibling drains never modify tracked `.tillr.toml` to scope or disable sync; per-clone overrides live in untracked `.tillr/local.toml` or an operator-passed `--config-overlay` file.
- **Single precedence rule:** `tools/tillr/settings` (`ReadWithOverlay`, `ResolveTool`, `ApplySyncOverlay`, `ReadWithSyncOverlay`) is the one parser and merger for `.tillr.toml`, `.tillr/local.toml`, and `--config-overlay`; neither `tillr-item` nor `tillr-drain` implements a second TOML merge path.
- **Valid envelope invariant:** Every non-error `tillr-item sync --json` invocation (including `--no-sync`, `[sync] enabled = false`, and charters omitting `sync-*`) emits a valid `item.sync` JSON envelope on `stdout` and exits `0`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (originally synthesized from the operator request and code inspection at `477902f3f831` on 2026-12-10, reconciled again against `3537bed9b836` on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LSO1"></a>`D-LSO1` | **Designer's decision (from operator request; owner may overturn).** Add `[sync] enabled` (boolean, default `true`) and `EffectiveEnabled()` to `settings.Sync` (alongside existing `RoadmapsSet`), surfacing `sync.enabled=false` in `StartupLine()` when disabled. **Rejected:** overloading `roadmaps = []` to mean disabled. | 2026-12-10 (reconciled 2026-12-22) | [Section 2.1](#21-sync-enabled-setting-d-lso1) | No |
| <a id="D-LSO2"></a>`D-LSO2` | **Designer's decision (from operator request; amended 2026-12-22 to reconcile with `D-SO2`, `D-ETB10`, and `D-HRS3`; owner may overturn).** Keep `settings.Read(root)` tracked-only and 1-arg `settings.ReadWithOverlay(root)` unchanged; add `Settings.ApplySyncOverlay(overlayPath)` (layering an explicit `[sync]`-only file onto already-resolved settings, so `Read` -> `ResolveTool` -> `ApplySyncOverlay` yields `.tillr.toml` < `[tools.<name>]` < `.tillr/local.toml` < `--config-overlay`) and `settings.ReadWithSyncOverlay(root, overlayPath)` (`ReadWithOverlay(root)` -> `ApplySyncOverlay(overlayPath)`, yielding `.tillr.toml` < `.tillr/local.toml` < `--config-overlay`), where `.tillr/local.toml` (optional) keeps its `[sync]`/`[scope]`/`[tickets]`/`[origin]` allowlist (adding `sync.enabled`) and `--config-overlay` (required when set) is `[sync]`-only with field-level merge and loud refusal on non-`[sync]` tables or unknown keys; delegate `item.ReadSyncSettings` to `settings.ReadWithOverlay`. **Rejected:** changing 1-arg `ReadWithOverlay`, routing `Read` through `overlayLocal`, narrowing `.tillr/local.toml` to `[sync]`-only, or allowing non-`[sync]` tables in `--config-overlay`. | 2026-12-22 | [Section 2.2](#22-per-drain-sync-overlay-files-and-precedence-d-lso2) | No |
| <a id="D-LSO3"></a>`D-LSO3` | **Designer's decision (from operator request; reconciled 2026-12-22; owner may overturn).** Add `--config-overlay` and `--no-sync` to `tillr-item sync` (via `settings.ReadWithSyncOverlay`) and `tillr-drain loop` (via `settings.Read` -> `ResolveTool` -> `ApplySyncOverlay`), storing overlay state on `LoopConfig` / `ProcessSteps` (zero new fields on `struct Loop`) and preserving `--tool`, `.tillr/local.toml`, `--config-overlay`, and `--no-sync` across `reloadSettingsOnLanding`. **Rejected:** one-shot startup overlay read that resets on trunk `.tillr.toml` reload. | 2026-12-22 | [Section 2.3](#23-cli-flags-and-live-reload-preservation-d-lso3) | No |
| <a id="D-LSO4"></a>`D-LSO4` | **Designer's decision (from operator request; owner may overturn).** Emit a valid empty `item.sync` record (exit `0`) in `tillr-item sync` when disabled or when charter `intake_sources` omits all `sync-*` doors (and skip disallowed individual `sync-*` doors cleanly); skip spawning `tillr-item sync` in `ProcessSteps.Sync` when disabled. **Rejected:** swallowing empty-stdout exit-1 failures in `tillr-drain`. | 2026-12-10 | [Section 2.4](#24-clean-no-op-sync-when-disabled-or-intake_sources-omits-sync--d-lso4) | No |
| <a id="D-LSO5"></a>`D-LSO5` | **Designer's decision (from operator request; reconciled 2026-12-22; owner may overturn).** Cover overlay precedence, `.tillr/local.toml` `[sync]`/`[scope]`/`[tickets]`/`[origin]` preservation, `[sync]`-only `--config-overlay`, `[sync] enabled = false`, `--no-sync`, live-reload preservation, and no-`sync-*` charters with unit tests in `tools/tillr/settings`, `tools/tillr-item`, and `tools/tillr-drain` while preserving `TestArchitecture` ceilings. | 2026-12-22 | [Section 2.5](#25-regression-coverage-and-architecture-compliance-d-lso5) | No |
