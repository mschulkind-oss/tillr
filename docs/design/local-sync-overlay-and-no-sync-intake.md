---
title: "Per-drain .tillr/local.toml sync overlay and no-sync intake_sources"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-10
tags:
  - tillr
  - sync
  - settings
  - drain
  - design
summary: "Supports an untracked per-drain [sync] overlay (.tillr/local.toml, --config-overlay, and --no-sync on tillr-drain loop and tillr-item sync) and clean no-op sync handling when [sync] enabled = false or a charter's intake_sources omits sync-*."
depends-on:
  - tillr-intake-paths.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Per-drain `.tillr/local.toml` sync overlay and no-sync `intake_sources`

**Status:** 2026-12-10. Decided; implementation has not started. Tree surveyed at `477902f3f831`. [`D-LSO1`](#D-LSO1) through [`D-LSO5`](#D-LSO5) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the `TILLR-38` operator request and code inspection), not owner rulings; the owner may overturn any of them. The two implementation tasks (`lso1` and `lso2`) live in [`local-sync-overlay-and-no-sync-intake-plan.md`](./local-sync-overlay-and-no-sync-intake-plan.md).

> **In short.** In multi-drain monorepos (`TILLR-38`), sibling drains running in separate clones against the same shared branch cannot override `[sync]` (`roadmaps`, `design_dirs`, or `enabled = false`) without mutating tracked `.tillr.toml`. Separately, when a store charter's `intake_sources` omits `sync-*`, `tillr-item sync` aborts on `intake-source-not-allowed` with empty stdout and exit code `1`, causing `tillr-drain loop` to fault on startup with `tillr-item sync answered no item.sync record (unexpected end of JSON input)`.

**Why it matters.** Sibling drains sharing a branch need per-clone sync scoping (or sync disabled entirely) without dirtying tracked `.tillr.toml`, and request-only or ticket-only stores whose charter excludes `sync-design`, `sync-plan`, and `sync-block` must start cleanly instead of failing on startup sync.

**The shape.** Add `[sync] enabled` (default `true`) and a `[sync]`-only overlay loader (`settings.ReadWithOverlay`) layering `<root>/.tillr.toml` -> `<root>/.tillr/local.toml` -> `--config-overlay <path>` -> CLI flags (`--roadmap`, `--no-sync`) across `tillr-item sync` and `tillr-drain loop` (preserved across trunk `.tillr.toml` reloads). Make `tillr-item sync` emit a valid empty `item.sync` record (exit `0`) when sync is disabled or when the active charter's `intake_sources` disallows all `sync-*` doors, and make `tillr-drain loop` skip spawning `tillr-item sync` when sync is disabled.

**Cost.** Zero schema changes, zero new binaries, and zero new fields or mutexes on `struct Loop`. Any `.tillr/local.toml` or `--config-overlay` file containing keys outside `[sync]` (or a missing explicit `--config-overlay` path) fails loudly at startup instead of silently falling back.

**Start at [Section 2](#2-overlay-precedence-and-no-sync-semantics)** — the five decisions covering `[sync] enabled`, overlay precedence, CLI flags, no-`sync-*` charter behavior, and verification.

**Needs your ruling:** None. All five decisions follow directly from `TILLR-38`, the standing no-silent-fallback rule, and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-LSO1`](#D-LSO1)–[`D-LSO5`](#D-LSO5) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./local-sync-overlay-and-no-sync-intake-plan.md) (`lso1`–`lso2` implementation slices) and [Intake paths](./tillr-intake-paths.md) (charter `intake_sources` allowlist).

---

## 1. Diagnosis

Verified on `477902f3f831` on 2026-12-10 across [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), and [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go):

1. **Single-file `.tillr.toml` reader with no `[sync] enabled` or local overlay.**
   - `settings.Read(root)` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) reads only `<root>/.tillr.toml`, and `type Sync struct` holds only `Roadmaps`, `DesignDirs`, and `DesignDirsSet` — there is no `Enabled` toggle and no per-drain overlay path.
   - Neither `tillr-drain loop` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) nor `tillr-item sync` ([`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go)) accepts `--config-overlay` or `--no-sync`.
   - `reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) re-reads only `<root>/.tillr.toml` when a trunk landing changes it, so any in-memory override would be lost on reload unless re-applied from the overlay.

2. **Startup EOF fault when charter `intake_sources` omits `sync-*`.**
   - In [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), `ApplyFiledWithSource` refuses creating a new item with `Rejectionf("intake-source-not-allowed", ...)` (exit code `record.ExitNegative`, `1`) whenever `payload.IntakeSource` is absent from the store charter's `intake_sources`.
   - In [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go), `Sync` calls `ApplyFiledWithSource` for `plan.designMirror.creates` (`sync-design` / `sync-plan`) and returns `SyncReport{}, err` directly on error.
   - `syncFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) passes that error to `fail(err)`, which prints to `stderr`, writes nothing to `stdout`, and exits with `1` (`record.ExitNegative`).
   - `ProcessSteps.Sync` in [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) treats exit code `1` as "sync ran with findings" and unmarshals `stdout` as an `item.sync` JSON envelope, failing with `tillr-item sync answered no item.sync record (unexpected end of JSON input)`.

---

## 2. Overlay precedence and no-sync semantics

### 2.1 `[sync] enabled` setting (`D-LSO1`)

- Extend `settings.Sync` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) with `Enabled bool`, `EnabledSet bool`, and `RoadmapsSet bool`, plus `EffectiveEnabled() bool` returning `true` when `EnabledSet` is `false` and `s.Enabled` when `EnabledSet` is `true`.
- Parse `sync.enabled` as a strict boolean in both `.tillr.toml` and overlays; refuse non-boolean values with the existing `refuse` diagnostic format.
- Update `Settings.StartupLine()` to surface `sync.enabled=false` when `!s.Sync.EffectiveEnabled()` while preserving existing `sync.roadmaps=...` formatting for all existing callers and tests.
- **Rejected alternative:** Representing disabled sync only by setting `roadmaps = []`. Rejected because an empty `roadmaps` list already means "all tracked documents" (`all-documents`), not "disabled".

### 2.2 Per-drain `[sync]` overlay files and precedence (`D-LSO2`)

- Add `settings.ReadWithOverlay(root, overlayPath string) (Settings, error)` (and `ReadWithoutLandingWithOverlay` when needed) alongside `settings.Read(root)`.
- Make `settings.Read(root)` delegate to `ReadWithOverlay(root, "")` so every caller reading a repository root honors `<root>/.tillr/local.toml` automatically while temp-directory callers without `.tillr/local.toml` remain unaffected.
- Layer configuration from lowest to highest precedence:
  1. Built-in defaults (`sync.enabled = true`, `sync.roadmaps = []`, `sync.design_dirs = ["docs/design/"]`).
  2. Tracked `<root>/.tillr.toml`.
  3. Untracked `<root>/.tillr/local.toml` — optional: missing file is a clean no-op; unreadable or invalid TOML fails loudly.
  4. Explicit `--config-overlay <path>` — required when non-empty: missing, unreadable, or invalid TOML fails loudly (no silent fallback on a mistyped path).
  5. Explicit CLI flags: repeatable `--roadmap <path>` on `tillr-item sync` (overrides `sync.roadmaps`) and `--no-sync` on both `tillr-drain loop` and `tillr-item sync` (forces `sync.enabled = false`).
- **Scope of overlay files:** `.tillr/local.toml` and `--config-overlay <path>` accept **only** the `[sync]` table (`enabled`, `roadmaps`, `design_dirs`) and refuse any other table or unknown key loudly. Within `[sync]`, merge at field granularity: only keys explicitly set in a higher layer override lower layers (including an explicit `roadmaps = []`, tracked via `RoadmapsSet`, which clears inherited `roadmaps`).
- **Rejected alternative:** Allowing `.tillr/local.toml` to override arbitrary `.tillr.toml` tables (`[gate]`, `[trunk]`, `[review]`, `[push]`, `[lanes.env]`). Rejected because `TILLR-38` asks specifically for `[sync]` overrides, and allowing untracked local files to alter trunk-governed gate, landing, or review settings would weaken repository-wide invariants.

### 2.3 CLI flags and live-reload preservation (`D-LSO3`)

- Add `--config-overlay <path>` and `--no-sync` flags to both:
  - `tillr-item sync` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), reading settings via `settings.ReadWithOverlay(*root, *configOverlay)` and passing resolved `Roadmaps` (from `--roadmap` if supplied, else `cfg.Sync.Roadmaps`) and `DesignDirs` (`cfg.Sync.EffectiveDesignDirs()`) into `item.ReadRoadmapDocuments` / `item.SyncInput`.
  - `tillr-drain loop` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), reading settings via `settings.ReadWithOverlay(*root, *configOverlay)`, recording `config-overlay` and `no-sync` in startup options, and propagating `ConfigOverlay` and `NoSync` onto `drain.LoopConfig` and `drain.ProcessSteps` (zero new fields or mutexes on `struct Loop`).
- Pass `--config-overlay <path>` through when `ProcessSteps.Sync` invokes `tillr-item sync`.
- Update `reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go) to call `settings.ReadWithOverlay(l.cfg.Root, l.cfg.ConfigOverlay)` and apply `l.cfg.NoSync`, then update `ProcessSteps` (`SetSyncRoadmaps` and `SetSyncEnabled`) so a trunk landing editing `.tillr.toml` never clobbers the local overlay or `--no-sync`.
- **Rejected alternative:** Reading `--config-overlay` only once at `tillr-drain loop` startup and letting `reloadSettingsOnLanding` overwrite `PostLanding.Sync` from `.tillr.toml`. Rejected because a subsequent `.tillr.toml` landing on trunk would silently revert a sibling drain's local `[sync]` override mid-run.

### 2.4 Clean no-op sync when disabled or `intake_sources` omits `sync-*` (`D-LSO4`)

- **When sync is disabled (`--no-sync` or effective `[sync] enabled = false`):**
  - `tillr-item sync` skips document walking, Vantage index invocation, and store item mutations, emits a valid empty `item.sync` envelope (`SyncReport` with zero counts and no findings) when `--json` is set (or clean text summary otherwise), and exits `0` (`record.ExitOK`).
  - `ProcessSteps.Sync` in [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) skips spawning `tillr-item sync` and returns `SyncOutcome{Skipped: "sync disabled"}` with `nil` error (`SyncOutcome.Line()` renders `sync skipped: sync disabled`). `Loop` skips background Vantage index refresh when sync is disabled.
- **When the store charter's `intake_sources` omits `sync-*`:**
  - In `item.Sync` ([`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go)), run `syncCharter` first so any trunk `config/tillr/charter.json` update is applied before reading the active definition `d`.
  - Check whether `d` allows any sync door (`d.AllowsIntakeSource(IntakeSourceSyncDesign) || d.AllowsIntakeSource(IntakeSourceSyncPlan) || d.AllowsIntakeSource(IntakeSourceSyncBlock)`).
  - When **none** of the three `sync-*` doors is allowed by `d`, return a valid empty no-op `SyncReport` (with any `charterNote` preserved if charter sync itself failed, and zero item findings) and `nil` error — so `tillr-item sync --json` emits a valid `item.sync` JSON record and exits `0`, and `tillr-drain loop` starts cleanly without EOF.
  - When a **partial** subset of `sync-*` doors is allowed (for example, `sync-plan` allowed while `sync-design` is omitted), skip creating new items whose `intakeSource` is disallowed by `d.AllowsIntakeSource` instead of aborting `Sync` with an unhandled rejection. Existing stored items are untouched.
- **Rejected alternative:** Treating exit code `1` with empty stdout in `ProcessSteps.Sync` as a silent no-op. Rejected because swallowing empty-stdout failures would mask genuine crashes or usage errors in `tillr-item sync`, violating the no-silent-fallback rule.

### 2.5 Regression coverage and architecture compliance (`D-LSO5`)

- Add unit tests across all three modules:
  - [`tools/tillr/settings/`](../../tools/tillr/settings/): `[sync] enabled` default/explicit parsing, `.tillr/local.toml` auto-overlay, `--config-overlay` precedence over `.tillr/local.toml` and `.tillr.toml`, field-level `[sync]` merging (including explicit empty `roadmaps = []`), refusal of non-`[sync]` tables in overlays, and refusal of a missing explicit `--config-overlay` path.
  - [`tools/tillr-item/`](../../tools/tillr-item/): `--config-overlay` and `--no-sync` CLI behavior, `--roadmap` overriding overlay `roadmaps`, and `item.Sync` / `tillr-item sync --json` against a store charter whose `intake_sources` omits `sync-*` (valid empty `item.sync` JSON and exit `0`) plus partial `sync-*` allowlists.
  - [`tools/tillr-drain/`](../../tools/tillr-drain/): `--config-overlay` and `--no-sync` on `tillr-drain loop`, `[sync] enabled = false` skipping `tillr-item sync`, `reloadSettingsOnLanding` preserving `.tillr/local.toml` and `--config-overlay`, and `ProcessSteps.Sync` succeeding against a no-`sync-*` charter store without EOF.
- Keep `tools/tillr-drain` strictly compliant with `TestArchitecture`: no new domain `.go` file under `tools/tillr-drain/drain/` and zero new fields or mutexes on `struct Loop`. Run `just format` and `just pack-sync` on every Go change.

---

## 3. State ownership, invariants, and verification

- **Tracked config stays clean:** Sibling drains never modify tracked `.tillr.toml` to scope or disable sync; per-clone overrides live in untracked `.tillr/local.toml` or an operator-passed `--config-overlay` file.
- **Single precedence rule:** `settings.ReadWithOverlay` is the one parser and merger for `.tillr.toml`, `.tillr/local.toml`, and `--config-overlay`; neither `tillr-item` nor `tillr-drain` implements a second TOML merge path.
- **Valid envelope invariant:** Every non-error `tillr-item sync --json` invocation (including `--no-sync`, `[sync] enabled = false`, and charters omitting `sync-*`) emits a valid `item.sync` JSON envelope on `stdout` and exits `0`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the `TILLR-38` operator request and code inspection at `477902f3f831` on 2026-12-10), not owner rulings. The owner may overturn any entry.

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-LSO1"></a>`D-LSO1` | **Designer's decision (from `TILLR-38` request; owner may overturn).** Add `[sync] enabled` (boolean, default `true`) and `RoadmapsSet` to `settings.Sync`, surfacing `sync.enabled=false` in `StartupLine()` when disabled. **Rejected:** overloading `roadmaps = []` to mean disabled. | 2026-12-10 | [Section 2.1](#21-sync-enabled-setting-d-lso1) | No |
| <a id="D-LSO2"></a>`D-LSO2` | **Designer's decision (from `TILLR-38` request; owner may overturn).** Add `settings.ReadWithOverlay(root, overlayPath)` with precedence `.tillr.toml` < `.tillr/local.toml` (optional) < `--config-overlay` (must exist) < CLI flags; accept only `[sync]` keys in overlays with field-level merge and loud refusal on unknown tables or keys. **Rejected:** allowing overlays to override trunk-governed non-`[sync]` tables. | 2026-12-10 | [Section 2.2](#22-per-drain-sync-overlay-files-and-precedence-d-lso2) | No |
| <a id="D-LSO3"></a>`D-LSO3` | **Designer's decision (from `TILLR-38` request; owner may overturn).** Add `--config-overlay` and `--no-sync` to `tillr-item sync` and `tillr-drain loop`, storing overlay state on `LoopConfig` / `ProcessSteps` (zero new fields on `struct Loop`) and preserving it across `reloadSettingsOnLanding`. **Rejected:** one-shot startup overlay read that resets on trunk `.tillr.toml` reload. | 2026-12-10 | [Section 2.3](#23-cli-flags-and-live-reload-preservation-d-lso3) | No |
| <a id="D-LSO4"></a>`D-LSO4` | **Designer's decision (from `TILLR-38` request; owner may overturn).** Emit a valid empty `item.sync` record (exit `0`) in `tillr-item sync` when disabled or when charter `intake_sources` omits all `sync-*` doors (and skip disallowed individual `sync-*` doors cleanly); skip spawning `tillr-item sync` in `ProcessSteps.Sync` when disabled. **Rejected:** swallowing empty-stdout exit-1 failures in `tillr-drain`. | 2026-12-10 | [Section 2.4](#24-clean-no-op-sync-when-disabled-or-intake_sources-omits-sync--d-lso4) | No |
| <a id="D-LSO5"></a>`D-LSO5` | **Designer's decision (from `TILLR-38` request; owner may overturn).** Cover overlay precedence, `[sync] enabled = false`, `--config-overlay`, `--no-sync`, live-reload preservation, and no-`sync-*` charters with unit tests in `tools/tillr/settings`, `tools/tillr-item`, and `tools/tillr-drain` while preserving `TestArchitecture` ceilings. | 2026-12-10 | [Section 2.5](#25-regression-coverage-and-architecture-compliance-d-lso5) | No |
