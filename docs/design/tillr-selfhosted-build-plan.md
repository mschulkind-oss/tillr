---
title: "Self-Hosted Tillr Building — build plan"
status: accepted
stage: DECIDED
planning-actions: none
summary: "Build tasks and per-step question holds for tillr-selfhosted-build.md: Tasks s1 and s2 (sibling binary resolution across tillr, tillr-drain and tillr-loop, and conditional observatory front-end rebuilds in tillr-roll) wait on no open question, while Tasks s3 and s4 (the Section 4 main-tree source launcher and Git-based pack delivery) wait on OQ-SH4."
depends-on:
  - tillr-selfhosted-build.md
vantage:
  status-chip: true
---

# Self-Hosted Tillr Building — build plan

**Design stamped at:** `79a54cb350d45cc42289374f4b47bb9b73d32811`

Companion build plan for [Self-Hosted Tillr Building, Watchable in the Observatory](./tillr-selfhosted-build.md) ([§2](./tillr-selfhosted-build.md#2-what-is-built-and-what-is-left) through [§5](./tillr-selfhosted-build.md#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs)). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion here is a designer decision (`[designer]`), never an owner ruling, and the owner may overturn any of them. Owner rulings [`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) and `D-SH6` and open owner question [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) live in the parent design: Tasks `s1` (`D-SH1`) and `s2` ([`OQ-SH3`](./tillr-selfhosted-build.md#OQ-SH3)) hold under all options of [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) and wait on no question, while Tasks `s3` and `s4` wait on [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) ([per-step question holds](./tillr-per-step-question-holds.md)).

## Tasks

### Task s1: Resolve sibling `tillr` binaries beside `os.Executable` and refuse partial bundles

Implement `D-SH1` ([`tillr-selfhosted-build.md` §3](./tillr-selfhosted-build.md#3-mechanism-and-one-writer-rules), shared with [`installing-tillr-outside-yolo.md` §5.2](./installing-tillr-outside-yolo.md#52-how-an-installed-copy-finds-its-files-and-sibling-binaries)) across a shared [`tools/tillr/siblings/`](../../tools/tillr/) package, [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go), [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go), and [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) / [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go). Add `siblings.Resolve(explicit, selfExe, target, lookPath)` in `tools/tillr/siblings` with this resolution order:

- honors an explicit flag or path override first when set and distinct from the bare default name;
- strips Linux's `" (deleted)"` suffix from `selfExe`, resolves symlinks when the executable path still exists, checks `<realExeDir>/.tillr-schema-roll-<selfDigest>/<target>` when a staged schema-roll directory matching `selfExe`'s SHA-256 digest exists, and then checks `<realExeDir>/<target>`;
- when `selfExe` carries a `-<64-hex>` lazy pack-launcher suffix, checks `<realExeDir>/<target>-<64-hex>` first and falls back to `lookPath(target)` when that sibling has not been compiled yet;
- when `selfExe` is a plain `tillr` or `tillr-*` binary (no `-<64-hex>` suffix and not a `*.test` binary) in a bundle directory — `<realExeDir>` holds at least one other plain `tillr` or `tillr-*` executable — and `<realExeDir>/<target>` is absent, returns a partial-bundle error (`ExitExternal`) naming `<realExeDir>/<target>` instead of falling back to `PATH`;
- falls back to `lookPath(target)` for a lone standalone or `go test` binary with no sibling bundle beside it.

Wire `siblings.Resolve` into `resolve` in `tools/tillr-cli/main.go`, `requireBinary` / `execute` (`classifyBin`) / `revisionCheck` in `tools/tillr-loop/loop/loop.go`, and default `run-bin`, `item-bin` and `heavy-gate` resolution in `tools/tillr-drain` (keeping `tools/tillr-drain` compliant with `TestArchitecture`: no new domain `.go` file in `drain/`, `<= 10`-line wrappers in `*_bridge.go` or `*_aliases.go`, and `struct Loop` within its field and mutex ceilings). Run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./siblings/... && go -C tools/tillr-cli test . && go -C tools/tillr-loop test ./loop && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./keep -run 'TestKeeperPropagatesInstallRootToLoopAndGateAdapter'`
- **Criteria:**
  - **c1:** `tools/tillr/siblings` resolves explicit overrides first, then staged `.tillr-schema-roll-<selfDigest>/<target>` companions for a matching `selfExe` digest, then `<realExeDir>/<target>` (handling symlinked executables and Linux's `" (deleted)"` suffix after atomic rename), and `<realExeDir>/<target>-<64-hex>` before `PATH` for lazy pack-cache binaries.
  - **c2:** When `selfExe` is a plain `tillr` or `tillr-*` executable inside a bundle directory containing at least one other plain `tillr` or `tillr-*` executable and `<realExeDir>/<target>` is missing, resolution refuses the partial bundle with `ExitExternal` (`4`) naming `<realExeDir>/<target>` rather than falling back to `PATH`, while a lone standalone or `*.test` binary still resolves via `PATH`.
  - **c3:** `tillr` (`tools/tillr-cli/main.go`), `tillr-loop` (`requireBinary`, `classifyBin`, and `revisionCheck` in `tools/tillr-loop/loop/loop.go`), and `tillr-drain` default `run-bin`, `item-bin`, and `heavy-gate` resolution all use `siblings.Resolve`, and `tools/tillr-drain` passes `TestArchitecture`.
  - **c4:** Automated tests in `tools/tillr/siblings`, `tools/tillr-cli`, `tools/tillr-loop`, and `tools/tillr-drain` verify sibling preference over `PATH`, partial-bundle refusal, lazy `<name>-<64-hex>` fallback, staged schema-roll companion lookup, and lone-binary `PATH` resolution; `pack-sync` is clean.

### Task s2: Rebuild observatory front end in `tillr-roll` when web inputs changed

Implement [`OQ-SH3`](./tillr-selfhosted-build.md#OQ-SH3) ([`tillr-selfhosted-build.md` §2](./tillr-selfhosted-build.md#2-what-is-built-and-what-is-left)) in [`tools/tillr-roll/roll/roll.go`](../../tools/tillr-roll/roll/roll.go) and [`tools/tillr-roll/roll/roll_test.go`](../../tools/tillr-roll/roll/roll_test.go). Before compiling `tillr-view` in `InstallCommit`, when `source/tools/tillr-view/web/package.json` exists, compute the deterministic SHA-256 web-source digest over `tools/tillr-view/web` build inputs (`index.html`, `package.json`, `package-lock.json`, `tsconfig.json`, `vite.config.ts`, and `src/**`) at `tip` and check whether front-end inputs changed since `old["view"]` (`old["view"].Revision` present and clean, with no `tools/tillr-view/web` build-input diff to `tip`) and whether a digest-matching pre-built `web/dist` (`index.html` plus recorded source digest, from `root/tools/tillr-view/web` or the checked-out pack mirror while present) can be reused without invoking Node. When web build inputs changed since `old["view"]`, or when no digest-matching pre-built `web/dist` exists for `tip`, run the front-end build step (`npm --prefix <webDir> ci --no-audit --no-fund` when `node_modules` is absent, older than `package-lock.json`, or stamped for another platform, reusing `root/tools/tillr-view/web/node_modules` when lockfile- and platform-current, followed by `npm --prefix <webDir> run build` with `NODE_DISABLE_COMPILE_CACHE=1`, writing the computed source digest stamp beside `web/dist`) before `go build -buildvcs=true -tags observatory` of `tillr-view`. Fail `InstallCommit` non-zero leaving live binaries untouched (`D-SH3`) if a required front-end build fails or lacks `node`/`npm`, and start zero `node`/`npm` processes when web inputs are unchanged and a matching `web/dist` is reused. Run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-roll test ./...`
- **Criteria:**
  - **c1:** When `source/tools/tillr-view/web/package.json` exists and front-end build inputs changed since `old["view"].Revision` (or no digest-matching `web/dist` exists for `tip`), `InstallCommit` in `tools/tillr-roll/roll/roll.go` runs the front-end build (`npm ci` when needed and `npm run build` with `NODE_DISABLE_COMPILE_CACHE=1`) before building `tillr-view` with `-tags observatory`.
  - **c2:** When `old["view"].Revision` is clean, no `tools/tillr-view/web` build input changed between `old["view"].Revision` and `tip`, and a digest-matching `web/dist/index.html` is available, `InstallCommit` reuses that `web/dist` and spawns zero `node` or `npm` processes.
  - **c3:** If a required front-end build fails (compiler error or missing `node`/`npm`), `InstallCommit` returns non-zero before installing into `live`, leaving existing live binaries untouched and never silently building `tillr-view` without `-tags observatory`.
  - **c4:** Unit tests in `tools/tillr-roll/roll/roll_test.go` cover changed web inputs triggering `npm run build`, unchanged web inputs reusing `web/dist` with zero `node`/`npm` invocations, platform/lockfile `npm ci` gating, and build-failure refusal; `pack-sync` is clean.

### Task s3: Implement or retire the Section 4 main-tree source launcher

Implement [§4](./tillr-selfhosted-build.md#4-what-is-left-to-build-the-source-launcher) (`D-SH2` and the launcher half of `D-SH3`) according to the owner's ruling on [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4). If [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) rules Option A or Option B, update the workspace launchers so source resolves from `TILLR_SOURCE_ROOT` (requiring an absolute path), else the main worktree's `tools/` (`git rev-parse --path-format=absolute --git-common-dir` mapped to the main checkout so a linked lane worktree resolves back to the main checkout's gated `tools/` and never runs its own ungated edits), else the installed copy; classify the launcher slot before writing and refuse a slot pointing at another checkout; build one matched bundle per whole-tree input hash into a per-PID temporary path and publish atomically without falling back to an older build on compiler failure (`D-SH3`); and report the resolved source tree, hash, and `built` versus `reused` (spawning zero `go` processes on reuse). If [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) rules Option C, replanning marks this task `Cancelled by ruling` and retires Section 4 in [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md). Run `just format` and `just pack-sync` (while the pack mirror remains active).

- **After:** s1
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-selfhosted-build.md#OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) — decides whether this workspace keeps Section 4's command-time source launcher under Options A and B or drops Section 4 under Option C
- **Verify:** `go -C tools/tillr-run test . -run 'Launcher' && go -C tools/tillr-view test . -run 'Launcher'`
- **Criteria:**
  - **c1:** Under [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) Option A or B, launcher source selection resolves `TILLR_SOURCE_ROOT` first, then the main worktree's `tools/` (including when invoked inside a linked lane worktree), and then the installed fallback, refusing a launcher slot linked to a different checkout.
  - **c2:** Under [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) Option A or B, a cold call after a `tools/tillr*` change builds a matched bundle atomically and reports the tree, hash, and `built`, a warm call with unchanged inputs reports `reused` and starts zero `go` processes, and a failed compile deletes temporary outputs and exits non-zero without falling back to a prior build.
  - **c3:** Automated tests verify scratch-checkout rebuild vs warm reuse (`0` `go` processes), linked-worktree resolution back to the main checkout's `tools/`, foreign-checkout slot refusal, and compile-failure refusal without fallback.

### Task s4: Deliver `tillr` from Git on host launch and retire the committed pack source mirror

Implement [§5](./tillr-selfhosted-build.md#5-the-packs-copy-of-the-source-what-it-is-for-and-what-it-costs) ([`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) and `D-SH6`) via the concrete mechanism ruled in [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4). Configure `yolo-packs/` (either direct Git-branch `via: "source"` builds on `yolo-packs/tillr/pack.json` once `yolo` supports non-fork Git builds under Options A and C, or base-plus-fork pack split under Option B) so host launch fetches and builds `tillr`'s eleven Go binaries and runtime assets (`tillr-run/backends`, `workflows`, `tillr/buildstamp/support-revision`, and `tillr-view/web/dist`) from Git while retaining `yolo-packs/tillr/files/local/share/tillr/docs/` (`just pack-docs`). Remove the committed module source mirror under `yolo-packs/tillr/files/local/share/tillr/<module>/`, remove worker `just pack-sync` instructions from [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md), retire pre-gate module-mirror regeneration in `StagePackMirror` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go), keeping `tools/tillr-drain` compliant with `TestArchitecture`: no new domain `.go` file in `drain/`, `<= 10`-line bridge/alias wrappers, and `struct Loop` within its field and mutex ceilings) and module-mirror parity in `pack-sync-check` while keeping `packdocs` snapshot checks green, and update [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md) to reflect the completed build (`stage: BUILT`).

- **After:** s1, s2, s3
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-selfhosted-build.md#OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) — chooses between adding direct Git-branch builds to yolo in one pack under Options A and C versus splitting into base and fork packs under Option B
- **Verify:** `go -C tools/tillr test ./packdocs/... ./packsync/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && uvx vantage-check docs/design/tillr-selfhosted-build.md docs/design/tillr-selfhosted-build-plan.md`
- **Criteria:**
  - **c1:** Host pack configuration under `yolo-packs/` builds `tillr`'s eleven programs and runtime support files from Git per [`OQ-SH4`](./tillr-selfhosted-build.md#OQ-SH4) (`yolo pack lint` passes) without any committed Go module mirror under `yolo-packs/tillr/files/local/share/tillr/<module>/`.
  - **c2:** `config/tillr/brief-template.md`, `tools/tillr-run/backends/brief-template.md`, `.justfile`, `tools/tillr/packsync`, and `tools/tillr-drain/internal/boundary/pack_mirror.go` no longer require or regenerate the module source mirror, while `just pack-docs` (`packdocs` snapshot verification) and `tools/tillr-drain` `TestArchitecture` remain green.
  - **c3:** [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md) and this companion plan are updated to `stage: BUILT` with all verification checks (`vantage-check`, `documents`, `design-citations`, and targeted Go tests) passing.
