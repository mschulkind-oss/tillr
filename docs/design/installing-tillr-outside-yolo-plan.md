---
title: "Installing tillr without a yolo jail - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - installing-tillr-outside-yolo.md
summary: "Implementation plan for installing tillr outside yolo. hi1–hi4 are built; hi5–hi6 remain for the POSIX/Homebrew delivery surface and native Darwin supervision. D-HI10 retires private tillr-pi packaging, so hi7 is retired."
vantage:
  status-chip: true
---

# Installing tillr without a yolo jail - implementation plan

**Design:** [`installing-tillr-outside-yolo.md`](./installing-tillr-outside-yolo.md)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer decision (`[designer]`) translating [`installing-tillr-outside-yolo.md`](./installing-tillr-outside-yolo.md). Only [`R-HI1`](./installing-tillr-outside-yolo.md#R-HI1) and the owner's quoted `main`-branch direction in [`D-HI9`](./installing-tillr-outside-yolo.md#D-HI9) are owner rulings.

Tasks `hi1`–`hi4` are built: the prefix resolver, portable walls, canonical prefix installer, isolated smoke test, and Linux GitHub Release workflow are present on `HEAD`. The three design questions are settled: [OQ-HI1](./installing-tillr-outside-yolo.md#OQ-HI1) rules explicit `v*` tags and the external tap, [D-HI10](./installing-tillr-outside-yolo.md#D-HI10) rules out a packaged private Pi fork, and [OQ-HI3](./installing-tillr-outside-yolo.md#OQ-HI3) keeps Darwin archives behind native supervision. `hi5` and `hi6` are unblocked implementation work; `hi7` is retired rather than merely held.

## Tasks

### Task hi1: Add executable-relative `<prefix>/share/tillr` discovery, `run-native` built-in lookup, and symlink-aware restart (built)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./setupcheck/... && go -C tools/tillr-item test ./item -run 'Workflow' && go -C tools/tillr-run test ./run ./pihelper -run 'Adapter|Share|Native|Compact' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./restart/... && go -C tools/tillr-view test . -run 'Restart|Launcher' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `setupcheck.ResolveInstallRoot` and `ResolveInstallRootFrom(envRoot, exePath, cwd)` in [`tools/tillr/setupcheck/setupcheck.go`](../../tools/tillr/setupcheck/setupcheck.go) implement [`D-HI1`](./installing-tillr-outside-yolo.md#D-HI1) and [Section 5.2](./installing-tillr-outside-yolo.md#52-how-an-installed-copy-finds-its-files-and-sibling-binaries): explicit `$TILLR_INSTALL_ROOT` is loud and final; then the resolver checks revision-matched `<EvalSymlinks(exe)>/../share/tillr`, a verified `tillr` checkout, the matching XDG/HOME user share, and revision-keyed embedded support.
  - **c2:** [`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go) (`ResolveWorkflowsDir` / `ResolveWorkflowFile`), [`tools/tillr-run/run/adapter.go`](../../tools/tillr-run/run/adapter.go) (`resolveRunModuleDir`), [`tools/tillr-run/pihelper/compact.go`](../../tools/tillr-run/pihelper/compact.go) (`defaultPiBackendDir`), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) (`verifyInstallSupport`), and `tillr doctor` share that resolution so workflows (`<prefix>/share/tillr/workflows/*.json`), backend adapters, brief templates, `pi` compaction sidecars, and `tillr/buildstamp/support-revision` all resolve from `<EvalSymlinks(exe)>/../share/tillr` when `TILLR_INSTALL_ROOT` is unset, including when `<prefix>/bin/tillr*` are symlinks into `Cellar/tillr/<ver>/bin/`.
  - **c3:** `setupcheck.CheckAdapterWithOrigin` ([`tools/tillr/setupcheck/setupcheck.go`](../../tools/tillr/setupcheck/setupcheck.go)) and `run.ResolvePolicyAdapter` ([`tools/tillr-run/run/adapter.go`](../../tools/tillr-run/run/adapter.go)) register `"run-native": "native/run-native"` alongside `"run-pi"`, `"run-claude"`, `"run-agy"`, and `"run-muse"`, and [`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude) invokes `"${TILLR_RUN_BIN:-tillr-run}"` instead of bare `tillr-run` (`require_harness` and `claude-landing`) so policies work when `<prefix>/bin` is omitted from `PATH`.
  - **c4:** [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) adds `InvokedExecutable(args0, selfExe string, lookPath func(string) (string, error)) string` - returning the un-dereferenced `args0` path (via `filepath.Abs` or `lookPath` captured once at startup) whenever `EvalSymlinks(invoked) == EvalSymlinks(selfExe)` - and wires it into [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) / [`tools/tillr-drain/drain/restart.go`](../../tools/tillr-drain/drain/restart.go) (preserving `TestArchitecture`: zero new files in `drainAllowlist` and zero new fields on `struct Loop`) and [`tools/tillr-view/restart.go`](../../tools/tillr-view/restart.go) so `LauncherCandidate` detects a repointed symlink (`brew upgrade`, [`D-HI8`](./installing-tillr-outside-yolo.md#D-HI8)) when `TILLR_LAUNCHER` is unset; `just format` and `just pack-sync` leave [`yolo-packs/tillr`](../../yolo-packs/tillr/) clean.

### Task hi2: Replace GNU `timeout` in backend adapters with `tillr-run` Go wall enforcement (built)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** hi1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./... -run 'Wall|Timeout|Exec|Adapter' && ! rg -n '\btimeout "\$wall"' tools/tillr-run/backends/ && tools/gate/repo-gate pack-sync && tools/gate/repo-gate tillr-docs`
- **Criteria:**
  - **c1:** [`tools/tillr-run`](../../tools/tillr-run/) exposes a portable Go `tillr-run wall <seconds> -- <program> [args...]` subcommand that runs `<program>` in its own process group (`Setpgid: true`), terminates the process group via `procgroup` on deadline (`seconds > 0`) returning exit status `124` (matching GNU `timeout` exit semantics expected by tests and callers), and forwards normal child exit statuses unchanged when `<program>` finishes in time or `seconds <= 0`.
  - **c2:** [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), and [`run-muse`](../../tools/tillr-run/backends/muse/run-muse) stop calling external GNU `timeout` ([`D-HI6`](./installing-tillr-outside-yolo.md#D-HI6)): when `TILLR_RUN_EXEC_ID` is non-empty, `tillr-run exec` (`Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) already enforces the run wall on the child process group so no extra wrapper process is prepended (`run-agy` retains `agy`'s own `--print-timeout "${wall}s"` flag); when `TILLR_RUN_EXEC_ID` is unset and `--timeout <wall>` (`wall > 0`) is passed directly to an adapter script, the script prepends `"${TILLR_RUN_BIN:-tillr-run}" wall "$wall" --`.
  - **c3:** Automated tests in [`tools/tillr-run`](../../tools/tillr-run/) prove both runner-managed (`tillr-run exec`) and standalone (`run-* --timeout 1`) wall enforcement with `PATH` stripped of any `timeout` binary, [`tools/tillr-run/README.md`](../../tools/tillr-run/README.md) (prose without flag tables) and backend `README.md` files match the updated CLI surface, and `just format` + `just pack-sync` pass.

### Task hi3: Add shared Go prefix installer, `just install`, and isolated `<prefix>` end-to-end smoke test (built)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** hi2, item-tillr-selfhosted-build-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./installprefix/... && tools/gate/repo-gate go-edges && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr/installprefix/`](../../tools/tillr/) and [`tools/tillr/cmd/install-prefix`](../../tools/tillr/cmd/) implement the canonical [`D-HI1`](./installing-tillr-outside-yolo.md#D-HI1) `<prefix>` builder (`just install prefix="~/.local"` in [`.justfile`](../../.justfile) delegates to `go run -C tools/tillr ./cmd/install-prefix --prefix "{{prefix}}"` with no durable-scratch env var required): compiling all twelve Go binaries, including `tillr-bridge`, (`tillr`, `tillr-drain`, `tillr-gate`, `tillr-item`, `tillr-land`, `tillr-loop`, `tillr-run`, `tillr-store`, `tillr-trace`, `tillr-view` with `-tags observatory` when `tools/tillr-view/web/dist/index.html` is present, and `tillr-watch`) with `CGO_ENABLED=0 -buildvcs=true -trimpath` into a staging directory, writing `<prefix>/share/tillr/tillr/buildstamp/support-revision` via `packmirror.ComputeSupportRevision` matching `buildstamp.Read().SupportRevision` (`D-UC25`), copying [`config/tillr/workflows/*.json`](../../config/tillr/workflows/), [`tools/tillr-run/backends/`](../../tools/tillr-run/backends/) (excluding `testdata`), [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh), [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) -> `examples/backend-policy.json`, and [`yolo-packs/tillr/skills/{tillr-operating,tillr-designs}/SKILL.md`](../../yolo-packs/tillr/skills/), writing deterministic newline-terminated `share/tillr/INSTALL_MANIFEST`, and atomically renaming binaries into `<prefix>/bin/`.
  - **c2:** An end-to-end test in `tools/tillr/installprefix` installs (or stages prebuilt binaries + sidecars) into `<tmp>/Cellar/tillr/0.0.0-test` with symlinked entrypoints in `<tmp>/homebrew/bin/tillr*`, verifies `INSTALL_MANIFEST` covers every installed file and `rg 'python3'` finds nothing under `share/tillr`, and runs `<tmp>/homebrew/bin/tillr` (`doctor`, `store init`, `item request` resolving `planned-build@v1` from `share/tillr/workflows/`, `gate`, and `drain loop --once` against a stub adapter) inside an isolated temporary Git repository with `TILLR_INSTALL_ROOT` unset, no access to the `tillr` checkout, and `<tmp>/homebrew/bin` omitted from `PATH`.
  - **c3:** `just format` and `just pack-sync` pass cleanly with zero new Go module boundaries violating `go-edges`.

### Task hi4: Add GitHub Release workflow and checksummed `<prefix>` archives (built)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** hi3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./installprefix/... -run 'Archive|Release|Checksum' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `.github/workflows/release.yml` triggers on the exact release event ruled in [`OQ-HI1`](./installing-tillr-outside-yolo.md#OQ-HI1), builds [`tools/tillr-view/web/dist`](../../tools/tillr-view/web/) once with Node `>= 22.19`, cross-compiles all twelve binaries with `CGO_ENABLED=0 -buildvcs=true -trimpath -ldflags="-s -w"` (`-tags observatory` on `tillr-view`) across the OS/arch matrix ruled in [`OQ-HI3`](./installing-tillr-outside-yolo.md#OQ-HI3), assembles each `<prefix>` staging tree via `tools/tillr/cmd/install-prefix` (`--tarball tillr_<ver>_<os>_<arch>.tar.gz`), and publishes the archives plus SHA-256 `checksums.txt` on GitHub Releases.
  - **c2:** `release.yml` includes a clean-container smoke step (with neither Go, Node, nor Python installed) that verifies `checksums.txt`, extracts the Linux release archive into `/tmp/prefix`, confirms `tillr-view` serves embedded observatory assets (HTTP 200 on `/`), and runs `/tmp/prefix/bin/tillr store init`, `tillr item request`, and `tillr doctor` in a fresh Git repository.

### Task hi5: Ship POSIX `install.sh`, Homebrew formula automation, and outside-jail installation docs

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** hi4
- **Waits on questions:** none
- **Verify:** `sh -n install.sh && go -C tools/tillr test ./installprefix/... -run 'InstallScript|ManifestUpgrade|Uninstall' && tools/gate/repo-gate documents && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** `install.sh` (POSIX `/bin/sh`) detects host OS/arch, downloads the matching `tillr_<ver>_<os>_<arch>.tar.gz` and `checksums.txt` (supporting `--version <ver>` and `TILLR_PREFIX` / `--prefix`, defaulting to `~/.local`), verifies SHA-256 via `sha256sum` or `shasum -a 256` before extraction, stages into `<prefix>/share/tillr/.staging-$$/`, atomically `rename(2)`s all twelve binaries into `<prefix>/bin/`, prunes retired paths from any prior `INSTALL_MANIFEST` without touching `~/.config/tillr` or unrelated files in `<prefix>/bin`, supports `--uninstall` via `INSTALL_MANIFEST`, and prints a `PATH` hint if `<prefix>/bin` is not on `PATH` (`git` absence warned clearly).
  - **c2:** Automated tests exercise `install.sh` against local fixture archives (`v0.1.0` install -> `v0.2.0` upgrade retiring a manifest entry -> `--uninstall`, plus corrupted-checksum refusal leaving an existing install intact), and `release.yml` renders and updates the Homebrew `tillr` formula (`depends_on "git"`, `bin.install Dir["bin/*"]`, `(share/"tillr").install Dir["share/tillr/*"]`, and `test do` verifying `tillr store init` + `tillr doctor`) at the location chosen in [`OQ-HI1`](./installing-tillr-outside-yolo.md#OQ-HI1).
  - **c3:** [`README.md`](../../README.md), [`docs/guide.md`](../guide.md), and [`docs/reference/tillr-distribution.md`](../reference/tillr-distribution.md) document the live Homebrew, `install.sh`, and `just install` paths accurately for the Linux-first matrix under [`OQ-HI3`](./installing-tillr-outside-yolo.md#OQ-HI3) and stock-Pi compatibility/source-build guidance under [`D-HI10`](./installing-tillr-outside-yolo.md#D-HI10), with no `tillr-pi` formula or `--with-tillr-pi` claim.

### Task hi6: Port Linux-only syscalls and process supervision to native macOS (`darwin/arm64` and `darwin/amd64`)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** hi3
- **Waits on questions:** none
- **Verify:** `for mod in tillr-cli tillr-bridge tillr-drain tillr-gate tillr-item tillr-land tillr-loop tillr-run tillr-store tillr-trace tillr-view tillr-watch; do (cd tools/$mod && GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath . && GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -trimpath .); done && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-land test ./land -run 'Owner' && go -C tools/tillr-drain test ./presence/... ./keep/... ./heavyrun/... && go -C tools/tillr-run test ./run -run 'Children|Liveness|Settled|GroupCPU' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** All twelve executable modules compile and pass `GOOS=darwin GOARCH={arm64,amd64} CGO_ENABLED=0 go vet ./...` cleanly after platform-splitting the Linux syscall and `/proc` sites ([Section 6.2](./installing-tillr-outside-yolo.md#62-rollout-order-and-the-bounded-macos-port-d-hi7-oq-hi3)): [`tools/tillr-land/land/owner_fs.go`](../../tools/tillr-land/land/owner_fs.go) and [`owner_install.go`](../../tools/tillr-land/land/owner_install.go) (`unix.RenameatxNp` with `RENAME_EXCL` / `RENAME_SWAP` on Darwin), [`tools/tillr-drain/presence/presence.go`](../../tools/tillr-drain/presence/presence.go) (`unix.Flock` non-blocking probe on Darwin), [`tools/tillr-run/run/children.go`](../../tools/tillr-run/run/children.go), [`tools/tillr-run/run/liveness.go`](../../tools/tillr-run/run/liveness.go) (`ProcessStart`, `RunProcessEnvironment`, `LiveRunProcessIDs`), [`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go) (`groupCPU`), [`tools/tillr-drain/keep/restart.go`](../../tools/tillr-drain/keep/restart.go), and [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go) (`Setpgid` + process-group signaling guarded by Darwin `(pid, start_time)` / `kqueue` `EVFILT_PROC` identity checks), plus gating Linux-only test helpers in [`tools/tillr-gate/goaffected/runtime_test.go`](../../tools/tillr-gate/goaffected/runtime_test.go).
  - **c2:** [`tools/tillr-drain/heavyrun/`](../../tools/tillr-drain/heavyrun/) and [`tools/tillr-drain/keep/`](../../tools/tillr-drain/keep/) replace their `!linux` runtime refusals on Darwin with dedicated process-group + pipe-EOF lifeline + `KERN_PROC_PID` supervision (preserving `TestArchitecture` in `tools/tillr-drain`), while [`tools/tillr/store/`](../../tools/tillr/store/) and [`tools/tillr-gate/`](../../tools/tillr-gate/) provide Darwin `lsof -F` lock-holder diagnostics and `proc_pidinfo` CPU accounting.
  - **c3:** [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) (or a dedicated Darwin build check) verifies `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build` across all twelve modules so Linux-only syscall regressions cannot re-enter unsplit files, and once `hi4`/`hi5` are active under [`OQ-HI3`](./installing-tillr-outside-yolo.md#OQ-HI3) Option A, `darwin/{arm64,amd64}` archives and Homebrew `on_macos` stanzas are enabled alongside a `macos-14` smoke job.
  - **c4:** Before publishing Darwin archives, verify loop ownership and recovery on native macOS. Cover boot and process identity, PID reuse, uncertain or foreign owners, surviving workers and open writers across restart. Replace the [native refusal check](../../tools/tillr-store/loop_other_test.go) with the [real empty-loop integrations](../../tools/tillr-store/loop_linux_test.go) on macOS as well as Linux.

### Task hi7: Retire optional `tillr-pi` packaging (settled, no implementation)

- **Seat:** design
- **Workflow:** single-worker@v1
- **After:** hi5
- **Waits on questions:** none
- **Criteria:**
  - **c1:** [`D-HI10`](./installing-tillr-outside-yolo.md#D-HI10) is reflected in `hi5`: no `tillr-pi` archive, formula, or `--with-tillr-pi` surface is created, while documentation names stock-Pi compatibility, `run-native`, `run-claude`, and an explicit `main`-branch source build.
