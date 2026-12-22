---
title: "Installing tillr without a yolo jail"
status: accepted
stage: DECIDED
updated: 2026-12-22
owners: [owner]
tags: [tillr, install, packaging, distribution, homebrew, macos]
summary: "Install tillr on a plain Linux or macOS host through one relocatable <prefix> layout, executable-relative discovery, checksummed v*-tag GitHub Release archives, and planned Homebrew and POSIX install routes. Linux archives are live; macOS waits for Darwin supervision. Slices 1 and 2 are built, D-HI10 retires packaging of the private pi fork, and tasks hi5–hi6 remain."
next: "Build hi5 (POSIX install script, Homebrew automation, and docs) and finish hi6 (native Darwin supervision); hi7 is retired by D-HI10."
depends-on:
  - tillr-utility-contracts.md
  - tillr-selfhosted-build.md
  - tillr-seat-profiles.md
  - tillr-watch.md
vantage:
  status-chip: true
---

# Installing tillr without a yolo jail

**Status:** Decided. The companion plan is [`installing-tillr-outside-yolo-plan.md`](./installing-tillr-outside-yolo-plan.md). Slice 1 (`hi1`–`hi3`: executable-relative discovery, Go walls, and the prefix installer) and Slice 2 (`hi4`: release workflow and Linux archives) are built. `hi5` and `hi6` remain; `hi7` is retired because [`D-HI10`](#D-HI10) chooses stock-Pi compatibility rather than packaging the private `tillr-pi` fork.
**Needs your ruling:** None. [OQ-HI1](#OQ-HI1) and [OQ-HI3](#OQ-HI3) carry the owner's 2026-12-07 rulings; [OQ-HI2](#OQ-HI2) is withdrawn under the open-question gate and superseded by [`D-HI10`](#D-HI10). The 10 designer's decisions (`D-HI1` through `D-HI10`) remain overturnable by the owner.

> **In short.** Give `tillr` one relocatable `<prefix>/bin` and `<prefix>/share/tillr` installation layout populated locally by `just install` and publicly by prebuilt `CGO_ENABLED=0` GitHub Release archives (`tillr_<ver>_<os>_<arch>.tar.gz` + `checksums.txt`) consumed by Homebrew and a POSIX `install.sh` script.
>
> **Why it matters.** A plain host can now use `just install` or a tag-triggered release archive, with no runtime `TILLR_INSTALL_ROOT` export. The remaining gap is the user-facing `install.sh` and Homebrew distribution layer; the yolo pack remains the jail-specific route.
>
> **The shape.** Resolve `<prefix>/share/tillr` from `<EvalSymlinks(exe)>/../share/tillr` beneath `$TILLR_INSTALL_ROOT`, with checkout, user-share, and revision-matched embedded-support fallbacks (`D-HI1`), ship the six current default workflow graphs, five backend adapter directories, and `tillr/buildstamp/support-revision` under `<prefix>/share/tillr/` (`D-HI3`, `D-HI4`), replace the GNU `timeout` shell call in `run-{pi,claude,agy,muse}` with Go process-group walls (`D-HI6`), preserve invoked symlink paths across `tillr drain restart` and `tillr view restart` (`D-HI8`), and consume one release archive format from both Homebrew and `install.sh` (`D-HI2`). Both roadmap prerequisites named in `D-HI5` - Python runtime removal and `//go:embed` default watch rules - have already landed on `HEAD` (`aab7689f9734`).
>
> **Cost.** Slice 1 (`hi1`–`hi3`) and the Linux release workflow (`hi4`) are built. The remaining work is `hi5` for `install.sh`, Homebrew automation, and install documentation, plus `hi6` for native Darwin process ownership and supervision; `hi7` is retired by [`D-HI10`](#D-HI10).
>
> **Start at** [§5 (Prefix Layout, File Discovery, and Updates)](#5-prefix-layout-file-discovery-and-updates), [Withdrawn Question](#withdrawn-question), and [`installing-tillr-outside-yolo-plan.md`](./installing-tillr-outside-yolo-plan.md).

**Reads with:** [the companion implementation plan](./installing-tillr-outside-yolo-plan.md) (`hi1`–`hi7`), [the distribution reference](../reference/tillr-distribution.md) (`yolo-packs/tillr` and the documentation honesty rule), [self-hosted building](./tillr-selfhosted-build.md) (`D-SH1` sibling binary resolution), [utility contracts](./tillr-utility-contracts.md) (`D-UC16` and `D-UC25` install-root and `support-revision` invariants), [seat profiles](./tillr-seat-profiles.md) (`~/.config/tillr/backend-policy.<name>.json`), [the native agent backend](./tillr-native-agent-backend.md) (`run-native` / `tillr-run native-agent`), and [tillr-watch](./tillr-watch.md) (`D-TW83`–`D-TW88` embedded watch rules).

---

## 1. Problem, Standing Direction, and Current Delivery

### 1.1 Standing direction

On 2026-11-25 (`R-HI1`), the owner asked for an installation path outside a `yolo` jail, ranked below open defects:

> "Just a way to install it somehow. This may just be homebrew and or other things."

### 1.2 Why using `tillr` outside a jail hurts today

A `yolo` jail still receives its delivery through [`yolo-packs/tillr/`](../../yolo-packs/tillr/README.md), while the outside-jail substrate now exists as `just install` and a tag-triggered release workflow. The Homebrew formula and POSIX installer remain unbuilt. Inside a `yolo` jail, [`pack.json`](../../yolo-packs/tillr/pack.json) places source and support snapshots under `~/.local/share/tillr/` (`"into": ".local/share/tillr"`) and installs twelve shell launchers (`tillr`, `tillr-bridge`, `tillr-drain`, `tillr-gate`, `tillr-item`, `tillr-land`, `tillr-loop`, `tillr-run`, `tillr-store`, `tillr-trace`, `tillr-view`, `tillr-watch`) that hash the mirrored Go source, compile each binary on first call into a durable cache, and export `TILLR_INSTALL_ROOT=${TILLR_INSTALL_ROOT:-$HOME/.local/share/tillr}` and `TILLR_LAUNCHER` before `exec` ([`yolo-packs/tillr/programs/tillr/run`](../../yolo-packs/tillr/programs/tillr/run); see [`tillr-distribution.md`](../reference/tillr-distribution.md#build-and-delivery)).

Before the install design landed, outside a jail there was no delivery machinery (`fd 'goreleaser|release\.yml|Formula|install\.sh' .github tools` returned nothing at `aab7689f9734`; [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) ran only `just check-ci`). The current tree has [`just install`](../../.justfile) and [`.github/workflows/release.yml`](../../.github/workflows/release.yml), but no `install.sh` or Homebrew formula yet. A source user can therefore install the complete prefix in one local command: install Go, `just`, Git, and Node only when rebuilding the observatory assets, clone the repository, and run `just install prefix="~/.local"`. The resulting binaries discover their sibling executables and `<prefix>/share/tillr` without keeping the checkout in the install path or exporting `TILLR_INSTALL_ROOT`. Users choosing `run-pi` may use stock Pi in `call-blocks` mode; the source build of `mschulkind-oss/tillr-pi` from `main` remains an explicit opt-in for `parked-tool-calls`.

An installation strategy for plain hosts has one job: let a person install prebuilt `tillr` programs and their runtime files onto `PATH` in one command, run `tillr` inside any repository without keeping a `tillr` source clone, setting `TILLR_INSTALL_ROOT`, or installing Go/Node/Python build toolchains, and upgrade cleanly in place.

---

## 2. Comparing the Installation Routes

All candidate routes have to deliver **more than one Go binary**: `tillr` comprises twelve compiled Go executables (one with compiled web assets embedded), shell and TypeScript backend adapter sidecars under `tillr-run/backends/`, `tillr-trace/bash-shim.sh`, default workflows and watch rules, and specimen configuration ([§3](#3-what-an-installed-tillr-needs-beside-its-twelve-programs)). That shape decides which channels fit and which fight the tool.

### 2.1 Candidate routes compared

| Route | End-user prerequisites | Delivers all 12 binaries + sidecars + web UI? | Upgrade path | Verdict (`D-HI2`, designer's decision) |
| :--- | :--- | :--- | :--- | :--- |
| **1. GitHub Release archives** (`tillr_<ver>_<os>_<arch>.tar.gz` + `checksums.txt`) | `tar` + `curl` (or browser) | **Yes** - CI builds web UI once and compiles static `CGO_ENABLED=0` Go binaries alongside `share/tillr/` | Re-extract or let Homebrew / `install.sh` consume the new release | **Build first as the shared binary substrate** ([OQ-HI1](#OQ-HI1)). Every binary installer below consumes these archives instead of rebuilding from source. |
| **2. Homebrew formula / tap** (`brew install`) | Homebrew (macOS or Linuxbrew) | **Yes** - installs prebuilt archive into `Cellar/tillr/<ver>/{bin,share/tillr}` and symlinks `bin/tillr*` | `brew upgrade tillr` | **Primary route for macOS and Homebrew-on-Linux users** ([OQ-HI1](#OQ-HI1)). Best upgrade, uninstall, and dependency UX where `brew` is installed. |
| **3. POSIX install script** (`curl -fsSL …/install.sh \| sh`) | POSIX `sh`, `curl` (or `wget`), `tar`, `sha256sum` / `shasum` | **Yes** - verifies `checksums.txt` and installs the release archive into `~/.local/{bin,share/tillr}` (or `$TILLR_PREFIX`) | Re-run `install.sh` (or `install.sh --version <ver>`) | **Primary route for plain Linux servers, WSL2, containers, and machines without Homebrew or root.** Zero language-toolchain requirement. |
| **4. Local checkout prefix build** (`just install PREFIX=~/.local`) | Local clone + Go `1.26` + `just` (+ Node if rebuilding `web/dist`) | **Yes** - installs into the exact same `<prefix>/{bin,share/tillr}` layout | `git pull && just install` | **Build first as the local foundation and testbed.** Proves prefix layout and executable-relative discovery before CI release plumbing exists. |
| **5. `go install pkg@version`** | Go `1.26+` on every target host | **No** - three structural blockers ([§2.2](#22-why-go-install-is-rejected-as-a-primary-route)) | 12 separate `go install` invocations | **Rejected as a primary user route.** |
| **6. `mise` / `ubi` / `aqua`** | `mise`, `ubi`, or `aqua` | **Partial unless archive layout matches** - single-binary extractors miss `share/tillr/` unless configured for full prefix extraction | `mise upgrade` | **Free secondary compatibility** once Release archives use standard `<os>_<arch>.tar.gz` naming; not a replacement for Homebrew or `install.sh`. |
| **7. Nix flake (`nix profile install`)** | Nix with flakes enabled | **Yes** | `nix profile upgrade` | **Defer.** High maintenance (`vendorHash` + `npmDepsHash` churn across 13 Go modules and `tillr-view/web`) for a small audience; easy to add externally once `just install` exists. |
| **8. `.deb` / `.rpm` / `apt` / `dnf` repositories** | Root (`sudo`) on Debian/Fedora | **Yes** (`/usr/bin` + `/usr/share/tillr`) | `apt upgrade` / `dnf upgrade` | **Defer.** Requiring `sudo` hurts per-user server and laptop setups, and `install.sh` into `~/.local` covers every Linux distribution at once. |
| **9. `yolo-packs/tillr`** | `yolo` jail | **Yes** (source-mirror + lazy build) | `just pack-sync` + jail rebuild | **Keep unchanged for jails.** |

### 2.2 Why `go install` is rejected as a primary route

**Designer's decision (`D-HI2`); the owner may overturn this.** `go install github.com/mschulkind-oss/...@vX.Y.Z` fails for `tillr` on four independent counts:

1. **Thirteen cross-linked `go.mod` files with local `replace` directives.** Every module under [`tools/`](../../tools/) declares `module github.com/mschulkind-oss/<name>` (a module path that does not match its `tools/<name>` subdirectory in `mschulkind-oss/tillr`) and uses `replace github.com/mschulkind-oss/... => ../...` against `v0.0.0` ([`tools/tillr-drain/go.mod`](../../tools/tillr-drain/go.mod), [`tools/tillr-cli/go.mod`](../../tools/tillr-cli/go.mod)). The Go command unconditionally refuses `go install pkg@version` whenever the target `go.mod` contains `replace` directives. Supporting remote `go install` would require either collapsing all thirteen modules into one root `go.mod` or publishing tagged pseudo-versions across thirteen subdirectories in lockstep on every commit.
2. **Twelve binaries instead of one.** `go install` compiles one `main` package at a time into `$GOBIN`; a user would either run twelve `go install` commands or `tillr` would have to be refactored into a single multicall binary with post-install link creation.
3. **Unshipped runtime sidecars.** `go install` copies only compiled binaries into `$GOBIN`. It has no way to place `tillr-run/backends/*`, `pi/*.ts` extensions, or `tillr-trace/bash-shim.sh` onto disk, forcing runtime extraction of executable scripts into `/tmp` (which fails on `noexec` `/tmp` mounts).
4. **Unbuilt observatory web UI.** [`tools/tillr-view`](../../tools/tillr-view/webassets_on.go) embeds `web/dist/*` only when `web/dist` has already been built by `npm run build` and `-tags observatory` is passed ([`webassets_off.go`](../../tools/tillr-view/webassets_off.go)); `web/dist/` is gitignored, so `go install` would ship a `tillr-view` binary whose browser UI returns 404.

Prebuilt release archives consumed by Homebrew and `install.sh` avoid every one of those costs: CI runs `npm ci && npm run build` and `CGO_ENABLED=0 go build` once per release, and users need neither Go nor Node to install `tillr`.

---

## 3. What an Installed `tillr` Needs Beside Its Twelve Programs

At `aab7689f9734`, a complete `tillr` user installation consisted of eleven Go binaries; the current install prefix instead contains twelve, adding `tillr-bridge` to (`tillr` built from [`tools/tillr-cli`](../../tools/tillr-cli/), `tillr-bridge`, `tillr-drain`, `tillr-gate`, `tillr-item`, `tillr-land`, `tillr-loop`, `tillr-run`, `tillr-store`, `tillr-trace`, `tillr-view` compiled with `-tags observatory`, and `tillr-watch`; [`tools/tillr-roll`](../../tools/tillr-roll/) is repository-internal rollout tooling invoked via `go run` rather than an installed command) plus six categories of supporting files and external tools. All twelve Go binaries compile with `CGO_ENABLED=0` because SQLite uses pure-Go `modernc.org/sqlite` ([`tools/tillr/go.mod`](../../tools/tillr/go.mod)), and lane command shims (`tools/tillr-run/shims/`) and review rulebooks (`tools/tillr/reviewrules/`) already embed via `//go:embed`.

| Need beside the 12 binaries | Where it lives in the repo | How an outside-jail install gets it (`D-HI1`, `D-HI3`, `D-HI4`) |
| :--- | :--- | :--- |
| **Observatory web assets** | [`tools/tillr-view/web/`](../../tools/tillr-view/web/) (`npm run build` -> `web/dist/`) | Built once in release CI and embedded inside the `tillr-view` binary via `-tags observatory` ([`webassets_on.go`](../../tools/tillr-view/webassets_on.go)). |
| **Support-revision stamp (`D-UC25`)** | Computed by `packmirror.ComputeSupportRevision` ([`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go)) and embedded in `buildstamp.Read().SupportRevision` | Written to `<prefix>/share/tillr/tillr/buildstamp/support-revision` so `verifyInstallSupport` (`tillr-drain`) and `tillr doctor` verify binary-to-sidecar parity. |
| **Backend adapters & helper files** | [`tools/tillr-run/backends/`](../../tools/tillr-run/backends/) (5 backend dirs + 3 brief templates + `preflight.sh`) + [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) | Shipped read-only under `<prefix>/share/tillr/tillr-run/backends/` and `<prefix>/share/tillr/tillr-trace/bash-shim.sh`. |
| **Default workflows (`*@v1`)** | [`config/tillr/workflows/`](../../config/tillr/workflows/) (6 JSON graphs) + built-in `single-worker@v1` | Shipped under `<prefix>/share/tillr/workflows/` (`D-HI3`, matching `D-UC16` and `D-UC25`'s `support-revision` digest), layered beneath optional `<repo>/config/tillr/workflows/<ref>.json` overrides. |
| **Default watch rules** | [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) (74 shipped `.toml` files, embedded via [`shipped_rules.go`](../../tools/tillr-watch/shipped_rules.go)) | **Built at `aab7689f9734`:** embedded into `tillr-watch` via `//go:embed rules/*.toml` ([`tillr-watch.md` `D-TW83`–`D-TW88`](./tillr-watch.md#43-shipped-rules-pack-delivery-and-repository-overrides-d-tw83-to-d-tw87)), layered beneath `<repo>/config/tillr/watch/`. |
| **User seat profiles & specimen policy** | `~/.config/tillr/backend-policy.<name>.json` ([`tillr-seat-profiles.md`](./tillr-seat-profiles.md)) + [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) | Specimen shipped at `<prefix>/share/tillr/examples/backend-policy.json`; user keeps real profiles in `~/.config/tillr/backend-policy.<name>.json`. |
| **Operator / design agent skills** | [`yolo-packs/tillr/skills/`](../../yolo-packs/tillr/skills/) (`tillr-operating`, `tillr-designs`) | Shipped at `<prefix>/share/tillr/skills/` so a host user can symlink them into `~/.claude/skills/` or `~/.agents/skills/`. |
| **Agent harness (`native`, `claude`, or `pi`)** | Built-in `tillr-run native-agent`, or external `claude` CLI / `mschulkind-oss/tillr-pi` / `pi` | Zero external CLI needed for `run-native`; `claude` on `PATH` for `run-claude`; `tillr-pi` or compatibility-mode `pi` for `run-pi` ([§3.3](#33-the-patched-pi-fork-and-coding-agent-harnesses) & [OQ-HI2](#OQ-HI2)). |
| **OS tools (`git`, `/bin/sh`, optional `bash`)** | Host OS | Present on standard Linux and macOS hosts (`timeout` and `python3` removed as runtime needs; [§3.5](#35-remaining-external-interpreters-and-os-tools) & [§4](#4-how-this-design-depends-on-queued-python-removal-and-embedded-watch-rules)). |

### 3.1 Backend adapters and their helper files

**Designer's decision (`D-HI4`); the owner may overturn this.** `tillr-run` executes worker turns through POSIX shell adapters and helper files under [`tools/tillr-run/backends/`](../../tools/tillr-run/backends/), plus the command-tracing shim in [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh):

- **Shared files:** [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md), [`brief-template-non-landing.md`](../../tools/tillr-run/backends/brief-template-non-landing.md), and [`brief-template-triage.md`](../../tools/tillr-run/backends/brief-template-triage.md) (rendered when staging worker briefs), plus [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh) (sourced by built-in `run-*` adapters).
- **Per-harness directories (`claude/`, `pi/`, `native/`, `agy/`, `muse/`):** each holds `run-<backend>`, `ending-capability`, `pause-kind`, and `extract-report` (thin `exec "${TILLR_RUN_BIN:-tillr-run}" extract-report --format <fmt>` shims, with `native/run-native` execing `"${TILLR_RUN_BIN:-tillr-run}" native-agent`).
- **`pi/` helpers and extensions:** `pi-harness.sh`, `pi-agent-dir.sh`, and the four TypeScript extension files loaded directly by `pi` (`keep-going.ts`, `land.ts`, `no_change.ts`, `obstacle.ts`).
- **Bash tracing shim:** [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), and [`tillr-run native-agent`](./tillr-native-agent-backend.md) resolve `bash-shim.sh` at `../../../tillr-trace/bash-shim.sh` relative to the backend directory.

Shipping those files verbatim under `<prefix>/share/tillr/tillr-run/backends/` and `<prefix>/share/tillr/tillr-trace/bash-shim.sh` preserves the exact three-parent relative path between `tillr-run/backends/<name>/run-<name>` and `tillr-trace/bash-shim.sh` that both the source tree and [`yolo-packs/tillr`](../../yolo-packs/tillr/pack.json) already use, while matching `packmirror.ComputeSupportRevision` ([`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go)) byte-for-byte. Unlike embedding scripts into Go binaries and extracting them into `/tmp` on launch, keeping them under `<prefix>/share/tillr/` works on `noexec` `/tmp` filesystems, gives `pi` stable on-disk `.ts` extension paths, and lets operators read the exact adapter scripts running on their machine.

Three concrete adapter details are reconciled for outside-jail installs:

- **Built-in `"run-native"` lookup (Slice 1, `hi1`):** [`tools/tillr-run/backends/native/run-native`](../../tools/tillr-run/backends/native/run-native) landed after `setupcheck.CheckAdapterWithOrigin` ([`tools/tillr/setupcheck/setupcheck.go`](../../tools/tillr/setupcheck/setupcheck.go)) and `run.ResolvePolicyAdapter` ([`tools/tillr-run/run/adapter.go`](../../tools/tillr-run/run/adapter.go)) listed `"run-pi"`, `"run-claude"`, `"run-agy"`, and `"run-muse"`. Slice 1 adds `"run-native"` -> `"native/run-native"` to both maps so policies naming `"adapter": "run-native"` resolve against `<prefix>/share/tillr/tillr-run/backends/native/run-native`.
- **Non-`PATH` `TILLR_RUN_BIN` and `pi-compact` sidecar lookup (Slice 1, `hi1`):** `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) already exports `TILLR_RUN_BIN=<os.Executable()>`, and `run-pi`, `run-native`, and `*/extract-report` honor `${TILLR_RUN_BIN:-tillr-run}`, whereas [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) still calls bare `tillr-run` (`require_harness tillr-run` and `tillr-run claude-landing`) and `defaultPiBackendDir` in [`tools/tillr-run/pihelper/compact.go`](../../tools/tillr-run/pihelper/compact.go) checks only `$TILLR_INSTALL_ROOT` and `tools/tillr-run/backends/pi`. Slice 1 switches `run-claude` to `${TILLR_RUN_BIN:-tillr-run}` and wires `defaultPiBackendDir` through `run.ResolveBackendsDir()` so invoking `/path/to/<prefix>/bin/tillr` works even when `<prefix>/bin` is not on `PATH`.
- **Jail-era `YOLO_NO_LAUNCH_FLAGS`:** `run-claude` exports `YOLO_NO_LAUNCH_FLAGS=1` before invoking `claude -p` ([`run-claude`](../../tools/tillr-run/backends/claude/run-claude)), which stock `claude` ignores when no jail wrapper is present; for `call-suspends` runs, `tillr-run exec` (`Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) already creates `<lane-dir>/durable/<run_id>` and passes the run scratch environment variable to the child process regardless of whether a jail exists.

### 3.2 Default workflows and watch rules

**Default workflows (`D-HI3`, designer's decision reconciled with `D-UC16` / `D-UC25`; the owner may overturn this).** At `aab7689f9734`, `single-worker@v1` is compiled into Go (`SingleWorkerWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) and [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)), while the **seven** multi-node workflow graphs - `planned-build@v1`, `build-pieces@v1`, `conflict-answer@v1`, `scout-then-build@v1`, `scouted-design@v1`, `design-from-scouts@v1`, and `doc-triage@v1` - live in [`config/tillr/workflows/`](../../config/tillr/workflows/). Since `bc431c2541fd`, `setupcheck.ResolveWorkflowFile` ([`tools/tillr/setupcheck/setupcheck.go`](../../tools/tillr/setupcheck/setupcheck.go)) and `item.ResolveWorkflowFile` ([`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go)) already implement [`tillr-utility-contracts.md` §8.1](./tillr-utility-contracts.md#81-defaults-come-from-tillrs-installation) (`D-UC16` and `D-UC25`): both check `<operated-repo>/config/tillr/workflows/<ref>.json` first so any project can override or add custom workflows, and fall back to `<installRoot>/workflows/<ref>.json` (which `packmirror.ComputeSupportRevision` hashes into `tillr/buildstamp/support-revision`).

This path is built. `setupcheck.ResolveInstallRoot` and `item.ResolveWorkflowsDir` resolve the executable-relative share tree, with checkout, user-share, and embedded revision-matched fallbacks when there is no usable sibling install ([§5.2](#52-how-an-installed-copy-finds-its-files-and-sibling-binaries)). The prefix now ships the six canonical JSON files present in `config/tillr/workflows/`; `scout-then-build@v1` was retired from the default set. Keeping one canonical workflow directory under `<prefix>/share/tillr/workflows/` prevents drift and makes the shipped workflows available in a fresh repository.

**Default watch rules (now complete at `aab7689f9734`).** [`tillr-watch.md` §4.3](./tillr-watch.md#43-shipped-rules-pack-delivery-and-repository-overrides-d-tw83-to-d-tw87) (`D-TW83` through `D-TW88`) has landed: the 74 current shipped `.toml` files live in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) and embed directly into `tillr-watch` via `//go:embed rules/*.toml` ([`tools/tillr-watch/shipped_rules.go`](../../tools/tillr-watch/shipped_rules.go)), layered beneath optional `<operated-repo>/config/tillr/watch/*.toml` overrides (`ls config/tillr/watch` fails at `aab7689f9734`). An installed `tillr-watch` binary needs zero `.toml` files on disk or in consumer repositories.

### 3.3 The patched `pi` fork and coding-agent harnesses

`tillr` offers one built-in Go agent backend and external CLI adapters that run in the user's own authenticated environment:

- **Users who choose the built-in native backend (`run-native`, [`tillr-native-agent-backend.md`](./tillr-native-agent-backend.md)):** invoke `tillr-run native-agent` directly inside the `tillr-run` Go binary (`call-suspends`, native `land`/`obstacle`/`no_change` suspension, and embedded lane shims), requiring **zero** external agent CLI, Node.js, or `tillr-pi` build - only provider credentials (environment variables or existing `~/.pi/agent/auth.json` / Copilot / Bedrock credentials).
- **Users who choose `claude` (`run-claude`):** need only the `claude` CLI on `PATH` ([`tillr-claude-backend.md`](../reference/tillr-claude-backend.md)). They do **not** need `pi`, `tillr-pi`, or Node.js. `run-claude` supports full `call-suspends` (`land` and `obstacle` MCP tools via `tillr-run claude-mcp`) against stock `claude -p`.
- **Users who choose `pi` (`run-pi`):** may use stock upstream Pi with `call-blocks`, which does not require `--features`; the legacy `call-suspends` mode still probes `$PI_BIN --features` for `parked-tool-calls`. The `main` branch of `mschulkind-oss/tillr-pi` provides that private feature ([`D-HI9`](#D-HI9)) and remains a source-built option, not an install dependency.

Two paths make `run-pi` usable outside a jail:

1. **Built stock-Pi path:** `call-blocks` uses stock MCP ending calls and does not require `parked-tool-calls` or a `--features` probe. It remains opt-in while the legacy `call-suspends` mode preserves the fork-backed behavior.
2. **Chosen outside-jail `pi` route ([`D-HI10`](#D-HI10)):** `tillr` does not create a second release surface for the private `mschulkind-oss/tillr-pi` fork. Users may run stock Pi through the blocking MCP compatibility path, select `run-native` or `run-claude`, or explicitly build the fork from `main`; `tillr` itself declares neither `tillr-pi` nor Node as an install dependency.

### 3.4 Seat profiles in the person's home directory

Outside a jail, model names, seats, and adapter choices belong in the user's home directory rather than in environment variables or tracked repository files. [`tillr-seat-profiles.md`](./tillr-seat-profiles.md#32-per-user-profile-directory-configtillrbackend-policynamejson) (`D-DSP10`–`D-DSP18`, partially landed in [`tools/tillr-drain/drain/profile.go`](../../tools/tillr-drain/drain/profile.go) with remaining slices in [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md)) specifies that home-directory layout:

- **Location:** `$TILLR_CONFIG_DIR` when set, else `$XDG_CONFIG_HOME/tillr`, else `$HOME/.config/tillr/`, holding named profiles as `backend-policy.<name>.json` (`D-DSP18`, the designer's decision from an operator request, which the owner may overturn) and an optional user default in `drain.json`.
- **Built-in adapter names:** profiles name built-in adapters (`"adapter": "run-native"`, `"run-claude"`, or `"run-pi"`) and omit `brief_template` unless overriding it (`D-DSP12` in [`tillr-seat-profiles.md`](./tillr-seat-profiles.md#34-the-repositorys-example-file-and-what-a-fresh-clone-can-do-with-it), Task `sp1` of [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md)). `tillr-run` resolves built-in `"run-*"` names and the default brief templates against `tillr`'s own `<prefix>/share/tillr/tillr-run/backends/` directory ([§5.2](#52-how-an-installed-copy-finds-its-files-and-sibling-binaries)), so upgrading `tillr` from `0.1.0` to `0.2.0` never invalidates paths stored inside `~/.config/tillr/backend-policy.*.json`.
- **Specimen configuration on a host with no repo clone:** [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) ships inside the archive at `<prefix>/share/tillr/examples/backend-policy.json` (plus `<prefix>/share/tillr/seats.json` once [`tillr-seat-profiles-plan.md`](./tillr-seat-profiles-plan.md) Task `sp4` adds the shipped seat catalog). A new user copies that specimen to `~/.config/tillr/backend-policy.default.json`, removes `"example": true`, fills in real model identifiers, and runs `tillr`.

### 3.5 Remaining external interpreters and OS tools

At `aab7689f9734`, with Python runtime paths removed ([§4](#4-how-this-design-depends-on-queued-python-removal-and-embedded-watch-rules)), an installed `tillr` calls only:

- **`git`:** required at runtime for `git-landing` charters (worktrees, `git merge-tree` / squash merges in [`tools/tillr-land`](../../tools/tillr-land/), rev-parse, diff). Optional for `recorded-verdict` charters that complete via hooks. Homebrew formulas declare `depends_on "git"`, and `install.sh` warns if `git` is absent from `PATH`.
- **POSIX `/bin/sh`:** required to execute `tillr-run/backends/*/run-*` and `preflight.sh`. Present on every POSIX host.
- **`bash` (optional):** [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), and `run-native` set `BASH_ENV` to `bash-shim.sh` so any Bash subshell spawned by the coding agent records command spans. `run-*` themselves are `/bin/sh` scripts.
- **No GNU `timeout` requirement (`D-HI6`, designer's decision; the owner may overturn this):** `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) already enforces `Request.TimeoutMS > 0` in Go (`context.WithTimeout` + `Setpgid: true` + `endRunProcesses`), which [`run-native`](../../tools/tillr-run/backends/native/run-native) already relies on, whereas [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), and [`run-muse`](../../tools/tillr-run/backends/muse/run-muse) still prepend `timeout "$wall"` when `--timeout` is greater than zero. Stock macOS has no `timeout` utility unless GNU coreutils is installed. Under `D-HI6`, when `TILLR_RUN_EXEC_ID` is set (`tillr-run exec` already supervises the deadline), `run-{pi,claude,agy,muse}` skip prepending an external wall wrapper (`run-agy` retains `agy`'s own `--print-timeout "${wall}s"` flag), and when invoked standalone (`TILLR_RUN_EXEC_ID` unset) with `--timeout <wall>` (`wall > 0`), they invoke `"${TILLR_RUN_BIN:-tillr-run}" wall "$wall" -- "$@"` (a small Go process-group wall subcommand on `tillr-run` exiting `124` on deadline).
- **No Go, Node, `just`, or Python runtime requirement for `tillr` itself:** consumer repositories still install whatever compilers or test runners their *own* `.tillr.toml` gate checks invoke, which is independent of `tillr`.

---

## 4. How This Design Depends on Queued Python Removal and Embedded Watch Rules

### 4.1 What has already moved to Go vs. what still calls `python3`

The Python-to-Go migration in [`tillr-utility-contracts.md` §8](./tillr-utility-contracts.md#8-the-thirteen-contracts) has now landed across `tillr-loop`, `tillr-trace`, `tillr-roll`, `tillr-drain keep`, `tillr-gate shards`, `tillr-run extract-report`, the `tillr-run pi-*` helper faces (`pi-build-agent-dir`, `pi-extension-manifest`, `pi-preflight`, `pi-resolve-fork`, `pi-select-fork`), and the three runtime paths that still called `python3` at `bc431c2541fd` (`fd '\.py$' tools/` returns nothing at `3eb70e5891e0`, enforced by [`tools/gate/checks/no-python.json`](../../tools/gate/checks/no-python.json)):

1. **Gate runners invoked by `tillr-loop`:** ported to Go in `ff91d16e` with the Python scripts deleted in `1eeef862`. [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) now invokes the compiled `tillr-gate` binary's [`change_gate.go`](../../tools/tillr-gate/change_gate.go) (`change-gate`), [`tree_check.go`](../../tools/tillr-gate/tree_check.go) (`tree-check`), and [`classify.go`](../../tools/tillr-gate/classify.go) directly, leaving zero `.py` files needed under `<prefix>/share/tillr/`.
2. **Base-replay Go affected-package and legacy-registry helpers:** `8231d777` ported `go_affected.py` into [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) (`tillr-gate go-affected`, [`tillr-utility-contracts.md` §8.4](./tillr-utility-contracts.md#84-the-affected-packages-calculator-moves-to-go) `D-UC19`), and `2527c9ca` extracted the base-replay helpers to [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go) (`ReplayGoCheck`, which runs `tools/tillr-gate/goaffected` when present and falls back to `python3 tools/gate/go_affected.py` only when replaying an older base commit) ; the later legacy registry fallback and its Python script were then removed, so the current replay path stays in Go.
3. **Inline `python3 -c` JSON/path snippets in `pi` shell scripts:** removed in `ff91d16e` across [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`pi-agent-dir.sh`](../../tools/tillr-run/backends/pi/pi-agent-dir.sh), and [`pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) (`rg -n 'python3' tools/tillr-run/backends/ -g '!**/testdata/**'` returns nothing at `3eb70e5891e0`; only dev-time [`.justfile`](../../.justfile) `ensure-durable` and `testdata/land.test.mjs` still invoke `python3`).

### 4.2 Why public installers waited on Python removal and embedded watch rules (`D-HI5`)

**Designer's decision (`D-HI5`); the owner may overturn this.** Sequencing split cleanly into two halves, and at `aab7689f9734` **both external prerequisites have now landed**:

- **Slice 1 ([§7](#7-recommended-build-order), `hi1`–`hi3`):** executable-relative `<realExeDir>/../share/tillr` and sibling-binary discovery, `run-native` registration, Go `--timeout` walls (`D-HI6`), symlink-aware restart (`D-HI8`), and `just install` wait on no open question and no external item.
- **Prerequisites for public archives, Homebrew formulas, and `install.sh` (Slices 2–3 in [§7](#7-recommended-build-order), `hi4`–`hi5`) - both complete at `aab7689f9734`:**
  1. **Python removal (`D-UC19`, `D-UC24`) - complete:** zero tracked `.py` files remain in the repository ([`tools/gate/checks/no-python.json`](../../tools/gate/checks/no-python.json)), `tillr-loop` invokes compiled `tillr-gate` directly, and `rg -n 'python3' tools/tillr-run/backends/ -g '!**/testdata/**'` returns nothing at `aab7689f9734`, so Homebrew needs no `depends_on "python"` and `<prefix>/share/tillr/` carries zero `.py` files.
  2. **Embedded watch rules ([`tillr-watch.md` `D-TW83`–`D-TW88`](./tillr-watch.md#43-shipped-rules-pack-delivery-and-repository-overrides-d-tw83-to-d-tw87)) - complete:** [`tools/tillr-watch/shipped_rules.go`](../../tools/tillr-watch/shipped_rules.go) embeds the current shipped rule pack directly into `tillr-watch` via `//go:embed rules/*.toml`. This prerequisite is complete; public Linux archives are now built by `hi4`.

---

## 5. Prefix Layout, File Discovery, and Updates

### 5.1 One standard `<prefix>` tree across every route (`D-HI1`)

**Designer's decision (`D-HI1`); the owner may overturn this.** Release archives, Homebrew (`Cellar/tillr/<version>`), `install.sh` (`~/.local` or `$TILLR_PREFIX`), and `just install` all populate the exact same relative directory tree (assembled by one shared Go prefix installer so local installs and CI release tarballs never diverge):

```text
<prefix>/
  bin/
    tillr
    tillr-bridge
    tillr-drain
    tillr-gate
    tillr-item
    tillr-land
    tillr-loop
    tillr-run
    tillr-store
    tillr-trace
    tillr-view                  # compiled with -tags observatory (web/dist embedded)
    tillr-watch
  share/
    tillr/
      INSTALL_MANIFEST          # newline-terminated list of files installed under share/tillr and bin
      tillr/
        buildstamp/
          support-revision      # packmirror.ComputeSupportRevision matching buildstamp.Read().SupportRevision
      workflows/
        build-pieces@v1.json
        conflict-answer@v1.json
        design-from-scouts@v1.json
        doc-triage@v1.json
        planned-build@v1.json
        scouted-design@v1.json
      tillr-run/
        backends/
          brief-template.md
          brief-template-non-landing.md
          brief-template-triage.md
          preflight.sh
          claude/{run-claude,ending-capability,pause-kind,extract-report}
          pi/{run-pi,ending-capability,pause-kind,extract-report,pi-harness.sh,pi-agent-dir.sh}
          pi/{keep-going.ts,land.ts,no_change.ts,obstacle.ts}
          native/{run-native,ending-capability,pause-kind,extract-report}
          agy/{run-agy,ending-capability,pause-kind,extract-report}
          muse/{run-muse,ending-capability,pause-kind,extract-report}
      tillr-trace/
        bash-shim.sh
      examples/
        backend-policy.json
      skills/
        tillr-operating/SKILL.md
        tillr-designs/SKILL.md
```

### 5.2 How an installed copy finds its files and sibling binaries

At `aab7689f9734`, `setupcheck.ResolveInstallRoot` ([`tools/tillr/setupcheck/setupcheck.go`](../../tools/tillr/setupcheck/setupcheck.go)), `item.ResolveWorkflowsDir` ([`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go)), `resolveRunModuleDir` ([`tools/tillr-run/run/adapter.go`](../../tools/tillr-run/run/adapter.go)), and `defaultPiBackendDir` ([`tools/tillr-run/pihelper/compact.go`](../../tools/tillr-run/pihelper/compact.go)) check only `$TILLR_INSTALL_ROOT` and a `tillr` source checkout (`rg -n 'share/tillr' tools/` returns nothing at `aab7689f9734`), while `resolve` in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) and `requireBinary` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) call `exec.LookPath` without checking their own executable directory first (only `resolvePlannerFrom` in [`tools/tillr-view/siblings.go`](../../tools/tillr-view/siblings.go) checks its own directory first today).

Under `D-HI1`, shared helpers in [`tools/tillr`](../../tools/tillr/) resolve both `<prefix>/share/tillr` sidecars and sibling `tillr-*` programs with **zero wrapper scripts and zero required environment variables**:

1. **Sidecar install root (`setupcheck.ResolveInstallRoot` / `ResolveInstallRootFrom`):**
   - **Rung 1 - `$TILLR_INSTALL_ROOT`:** when set (as `yolo-packs/tillr` launchers set `$HOME/.local/share/tillr`), require the requested install-root subdirectory (`workflows`, `tillr-run/backends`, or `tillr/buildstamp/support-revision`) to exist; if missing, fail loudly with no fallback (`D-UC25`).
   - **Rung 2 - Executable-relative `<realExeDir>/../share/tillr`:** resolve `os.Executable()`, strip Linux's `" (deleted)"` suffix if present, resolve symlinks via `filepath.EvalSymlinks`, and check `<realExeDir>/../share/tillr` (recognized by `<share>/tillr/buildstamp/support-revision` or `<share>/tillr-run/backends`). Because `EvalSymlinks` resolves `/opt/homebrew/bin/tillr-run` to `/opt/homebrew/Cellar/tillr/0.2.0/bin/tillr-run`, `<realExeDir>/../share/tillr` lands on `/opt/homebrew/Cellar/tillr/0.2.0/share/tillr` - always version-matched to the running binary and verified by `verifyInstallSupport` in `tillr-drain` and `tillr doctor`, with no Homebrew wrapper scripts.
   - **Rung 3 - `tillr` source checkout:** walk upward from `<realExeDir>` and `cwd`, accepting the checkout only when `tools/tillr/go.mod` declares `module github.com/mschulkind-oss/tillr`.
   - **Rung 4 - User data directory:** probe `$XDG_DATA_HOME/tillr` when absolute, otherwise `$HOME/.local/share/tillr`, and accept it only when its support revision matches the running binary.
   - **Embedded fallback:** when no matching share exists, extract the embedded support pack into the user's cache under its support-revision digest. This makes read-only or partially installed standalone binaries usable without inventing a second source of truth; a stale on-disk share is only a last-resort fallback when extraction fails.
2. **Sibling binaries (`D-SH1` in [`tillr-selfhosted-build.md` §3](./tillr-selfhosted-build.md#3-mechanism-and-one-writer-rules), implemented by `tools/tillr/siblings` in [`tillr-selfhosted-build-plan.md`](./tillr-selfhosted-build-plan.md) Task `s1`):** `tillr` (`tools/tillr-cli`), `tillr-drain`, `tillr-loop`, `tillr-run` (`TILLR_RUN_BIN` in `run-claude` as well as `run-pi`, `run-native`, and `*/extract-report`), and `tillr-view` resolve sibling `tillr-*` executables beside `<realExeDir>` before falling back to `PATH` (and refuse a partial bundle directory if another plain `tillr-*` sibling sits beside `selfExe` while the requested target is missing). Installing into `~/.local/bin` therefore works even when a non-interactive service invokes `/home/user/.local/bin/tillr` without `~/.local/bin` on `PATH`.

### 5.3 How an installed copy is updated (`D-HI8`)

**Designer's decision (`D-HI8`); the owner may overturn this.** Updates stay with the channel that installed `tillr` (no self-mutating `tillr self-update` command that would fight Homebrew's Cellar or read-only prefixes):

- **Homebrew:** `brew update && brew upgrade tillr` unpacks the new `Cellar/tillr/<new-ver>` directory and atomically repoints `/opt/homebrew/bin/tillr*` (or `/home/linuxbrew/.linuxbrew/bin/tillr*`).
- **`install.sh`:** re-running `install.sh` (or `install.sh --version vX.Y.Z`) downloads and verifies `checksums.txt`, unpacks into `<prefix>/share/tillr/.staging-$$/`, installs each binary into `<prefix>/bin/.tillr-tmp-$$-<name>` and `rename(2)`s it over `<prefix>/bin/<name>`, swaps `<prefix>/share/tillr/` entries from the manifest, and removes any retired file listed in the previous `INSTALL_MANIFEST` without touching non-`tillr` files in `~/.local/bin` or `~/.local/share`. `install.sh --uninstall` removes every path recorded in `INSTALL_MANIFEST` and leaves `~/.config/tillr/` untouched.
- **How running `tillr-drain` and `tillr-view` daemons pick up an update:** on POSIX filesystems, unlinking or `rename`-replacing `<prefix>/bin/tillr-drain` leaves an already-running `tillr-drain` or `tillr-view` process undisturbed on its open inode; the UI and `tillr drain status` surface the disk-vs-running digest mismatch (`drain.build` / `view.build`; [`tillr-restart.md`](../reference/tillr-restart.md)), and `tillr drain restart` / `tillr view restart` hands off cleanly between passes.
  - **Symlink-prefix subtlety handled in Slice 1 (`hi1`):** on Linux and macOS, `os.Executable()` resolves into `.../Cellar/tillr/0.1.0/bin/tillr-drain`. When `TILLR_LAUNCHER` is unset, `LauncherCandidate` in [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) currently returns `rc.Executable` (`os.Executable()`), which after `brew upgrade` still points at `0.1.0` instead of the repointed `/opt/homebrew/.../bin/tillr-drain` symlink. Adding `restart.InvokedExecutable` in [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) (capturing `os.Args[0]` resolved via `filepath.Abs` or `exec.LookPath` at startup whenever `EvalSymlinks(invoked) == EvalSymlinks(exe)`) and wiring it into `tillr-drain` and `tillr-view` lets `LauncherCandidate` re-follow the symlink on every check and exec `0.2.0` cleanly after `brew upgrade`.

---

## 6. Operating Systems Covered First

### 6.1 Measured cross-compilation baseline (`2026-11-29` at `aab7689f9734`)

Cross-compiling the then-eleven executable modules (`for mod in tillr-cli tillr-drain tillr-gate tillr-item tillr-land tillr-loop tillr-run tillr-store tillr-trace tillr-view tillr-watch; do (cd tools/$mod && GOOS=<os> GOARCH=<arch> CGO_ENABLED=0 go build -trimpath .); done`) on `2026-11-29` at `aab7689f9734` establishes the exact platform gap:

| Target | Result at `aab7689f9734` | Measured size / blockers |
| :--- | :--- | :--- |
| **`linux/amd64`** | **11 / 11 binaries compile cleanly** | ~`158 MiB` uncompressed (~`45 MiB` `.tar.gz` with `-ldflags="-s -w"` across all 11 binaries) |
| **`linux/arm64`** | **11 / 11 binaries compile cleanly** | ~`149 MiB` uncompressed across all 11 binaries |
| **`darwin/arm64` & `darwin/amd64`** | **4 / 11 compile** (`tillr-gate`, `tillr-item`, `tillr-loop`, `tillr-trace`); **7 fail to compile** (`tillr`, `tillr-drain`, `tillr-land`, `tillr-run`, `tillr-store`, `tillr-view`, `tillr-watch`) | Six unsplit Linux syscall files ([§6.2](#62-rollout-order-and-the-bounded-macos-port-d-hi7-oq-hi3)), pulled into `tillr` (`doctor.go`), `tillr-store`, `tillr-view`, and `tillr-watch` through package imports |

### 6.2 Rollout order and the bounded macOS port (`D-HI7`, [OQ-HI3](#OQ-HI3))

**Designer's decision (`D-HI7`); the owner may overturn this.** Operating systems are covered in two tiers, with native Windows outside WSL2 explicitly out of scope:

1. **First: Linux (`linux/amd64` and `linux/arm64`).** Covers Linux workstations and servers, Windows hosts running WSL2, and Linux VMs or containers on macOS. Every Go package, pidfd/child-subreaper supervisor, `/proc` lock inspector, and shell adapter works on Linux today without platform stubs.
2. **Second: Native macOS (`darwin/arm64` Apple Silicon first, `darwin/amd64` Intel second).** Seven binaries fail to compile on Darwin at `aab7689f9734` because six files call Linux-only syscalls without `//go:build linux` / `//go:build darwin` splits, and five already-split `*_other.go` files return runtime refusals or diagnostic no-ops on `!linux` (plus one Linux-only test helper call in `tools/tillr-gate/goaffected/runtime_test.go`):

| Site | Linux mechanism used today | Native macOS (`darwin`) replacement |
| :--- | :--- | :--- |
| [`tools/tillr-land/land/owner_fs.go`](../../tools/tillr-land/land/owner_fs.go) & [`owner_install.go`](../../tools/tillr-land/land/owner_install.go) (compile blockers in `land`, `cli`) | `unix.Renameat2` with `RENAME_NOREPLACE` and `RENAME_EXCHANGE` | `unix.RenameatxNp` with `unix.RENAME_EXCL` and `unix.RENAME_SWAP` (native on APFS / macOS) |
| [`tools/tillr-drain/presence/presence.go`](../../tools/tillr-drain/presence/presence.go) (compile blocker in `cli`, `drain`, `store`, `view`, `watch`) | `syscall.F_SETLEASE` kernel lease check | `unix.Flock` non-blocking probe / kqueue `EVFILT_VNODE` on Darwin |
| [`tools/tillr-run/run/children.go`](../../tools/tillr-run/run/children.go), [`tools/tillr-drain/keep/restart.go`](../../tools/tillr-drain/keep/restart.go), & [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go) (compile blockers in `cli`, `drain`, `run`) | `unix.PidfdOpen` + `unix.PidfdSendSignal` | Process-group signaling (`Setpgid` + `kill(-pgid)`) guarded by `(pid, start_time)` check via `sysctl` `KERN_PROC_PID` or `kqueue` `EVFILT_PROC` |
| [`tools/tillr-drain/heavyrun/heavy_tree_other.go`](../../tools/tillr-drain/heavyrun/heavy_tree_other.go) & [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go) (runtime `!linux` refusals) | `PR_SET_CHILD_SUBREAPER`, pidfd, `/proc/self/comm` | Dedicated process group + pipe-EOF lifeline watcher in child + `KERN_PROC_PID` identity check |
| [`tools/tillr/store/holders_other.go`](../../tools/tillr/store/holders_other.go), [`tools/tillr-gate/checkgroup_other.go`](../../tools/tillr-gate/checkgroup_other.go), & [`tools/tillr-gate/goaffected/guard_other.go`](../../tools/tillr-gate/goaffected/guard_other.go) (diagnostic /cgroup `!linux` stubs) | `/proc/locks`, `/proc/<pid>/stat`, and Linux cgroup v2 pressure guard | `lsof -F` best-effort holder diagnostic; Darwin `proc_pidinfo` (`PROC_PIDTASKINFO`) for CPU time; explicit no-cgroup host bound in `goaffected` |

[OQ-HI3](#OQ-HI3) chose Linux first. The table records the original porting work, not a current build report. Darwin now has [`keep`](../../tools/tillr-drain/keep/keep_darwin.go) and [`heavyrun`](../../tools/tillr-drain/heavyrun/heavy_tree_darwin.go) code, but the loop still needs Linux process identity and recovery checks. A successful macOS build does not establish that a previous owner or its workers have stopped.

In [CI](../../.github/workflows/ci.yml), Linux runs the [real empty-loop integrations](../../tools/tillr-store/loop_linux_test.go). macOS runs the portable store tests and [checks the explicit loop refusal](../../tools/tillr-store/loop_other_test.go). Both `loop` and `loop --check` need an owner identity, even with an empty queue.

---

## 7. Recommended Build Order

Per `R-HI1`, all slices below sit **behind open defects** on [`roadmap.md`](../roadmap.md#9-packaging-and-contracts) (entry 77). Both external prerequisites from `D-HI5` (Python removal and embedded watch rules) are complete at `aab7689f9734` ([§4.2](#42-why-public-installers-waited-on-python-removal-and-embedded-watch-rules-d-hi5)). Concrete single-commit build tasks (`hi1`–`hi7`), verification commands, and per-task question holds live in [`installing-tillr-outside-yolo-plan.md`](./installing-tillr-outside-yolo-plan.md):

1. **Built: Slice 1 - Relocatable `<prefix>/share/tillr` discovery, Go `--timeout` wall, symlink-aware restart, and `just install` (`hi1`–`hi3`):**
   - **`hi1`:** Add executable-relative `<EvalSymlinks(exe)>/../share/tillr` discovery in `setupcheck.ResolveInstallRoot` / `ResolveInstallRootFrom` (`$TILLR_INSTALL_ROOT` -> `<EvalSymlinks(exe)>/../share/tillr` -> `tillr` source checkout) shared by `tillr-item`, `tillr-run`, `pihelper/compact`, and `tillr doctor`; register `"run-native"` in `setupcheck` and `run.ResolvePolicyAdapter`; switch `run-claude` to `${TILLR_RUN_BIN:-tillr-run}`; and record `restart.InvokedExecutable` in `tools/tillr-drain/restart` for `tillr-drain` and `tillr-view` (`D-HI8`).
   - **`hi2`:** Replace the GNU `timeout` shell call in `run-{pi,claude,agy,muse}` with `tillr-run exec`'s existing Go run wall when `TILLR_RUN_EXEC_ID` is set and a portable `"${TILLR_RUN_BIN:-tillr-run}" wall` Go subcommand when invoked standalone (`D-HI6`).
   - **`hi3` (built):** The shared Go prefix packager (`tools/tillr/installprefix` + `tools/tillr/cmd/install-prefix`) and `just install prefix="~/.local"` install all **twelve** binaries, including `tillr-bridge` (`tillr-view` with `-tags observatory` when `web/dist` is present), `tillr/buildstamp/support-revision`, the six current `workflows/*.json` graphs, `tillr-run/backends/*`, `tillr-trace/bash-shim.sh`, `examples/backend-policy.json`, `skills/*`, and `INSTALL_MANIFEST`, verified by an end-to-end test in an isolated temporary Git repository with `TILLR_INSTALL_ROOT` unset and `<prefix>/bin` off `PATH`.
2. **Built: Slice 2 - Public release workflow and checksummed Linux archives (`hi4`):**
   - [`.github/workflows/release.yml`](../../.github/workflows/release.yml) builds `tools/tillr-view/web/dist`, cross-compiles all twelve binaries with `CGO_ENABLED=0 -buildvcs=true -trimpath` and `-tags observatory` on `tillr-view`, assembling each archive via `tools/tillr/cmd/install-prefix`, publishing `tillr_<ver>_<os>_<arch>.tar.gz` plus `checksums.txt`, and smoke-testing the unpacked tarball in a clean container with neither Go, Node, nor Python installed.
3. **Slice 3 - POSIX `install.sh`, Homebrew formula, and install guide (`hi5`, after `hi4`; unblocked by the settled questions):**
   - Ship `install.sh` (checksum verification, atomic `~/.local` or `$TILLR_PREFIX` install/upgrade, `--uninstall` via `INSTALL_MANIFEST`, PATH hint when `<prefix>/bin` is missing from `PATH`).
   - Publish the Homebrew `tillr` formula consuming the prebuilt GitHub Release archives (`depends_on "git"`, `test do system "#{bin}/tillr", "store", "init", ... end`), automate formula version/SHA256 bumps in `release.yml`, and document the live install routes in [`README.md`](../../README.md) and [`docs/guide.md`](../guide.md) (honoring [`tillr-distribution.md`](../reference/tillr-distribution.md#documentation-split-and-the-honesty-rule)).
4. **Slice 4 - Native macOS port (`darwin/arm64` and `darwin/amd64`) (`hi6`, sequenced with Slice 2/3 per [OQ-HI3](#OQ-HI3)):**
   - Complete the syscall splits and native supervision in [Task hi6](./installing-tillr-outside-yolo-plan.md#task-hi6-port-linux-only-syscalls-and-process-supervision-to-native-macos-darwinarm64-and-darwinamd64). Verify process ownership and recovery on macOS, then replace the refusal test with the same successful drain tests Linux runs. Publish both Darwin archives and enable Homebrew macOS support only after that verification.
5. **Retired Slice 5 - optional `tillr-pi` packaging (`hi7`):** [`D-HI10`](#D-HI10) chooses stock-Pi compatibility and no private-fork packaging. There are no `tillr-pi` release tarballs, formula, or `install.sh --with-tillr-pi` surface; stock-Pi compatibility, `run-native`, `run-claude`, and an explicit source build of the fork are the supported remedies.

---

## 8. Non-Goals and Risks

- **Non-goals:** replacing [`yolo-packs/tillr`](../../yolo-packs/tillr/README.md) inside `yolo` jails; providing sandboxing or filesystem isolation (that remains `yolo`'s job); bundling proprietary agent CLIs (`claude`) or API keys; supporting native Windows outside WSL2; or shipping a self-mutating `tillr self-update` subcommand.
- **Risk - partial upgrade across twelve binaries:** interrupted extraction directly into `bin/` could leave mixed binary versions. Mitigation: `install.sh` and `just install` stage the full prefix first and `rename(2)` binaries into place only after staging succeeds; `siblings.Resolve` (`D-SH1`), `verifyInstallSupport` (`D-UC25`), and `tillr-view`'s build-revision check catch mixed or partial bundles loudly.
- **Risk - installed workflows or adapters drifting from compiled binaries:** mitigated by assembling `<prefix>/share/tillr/` from [`config/tillr/workflows/`](../../config/tillr/workflows/) and [`tools/`](../../tools/) via one Go prefix installer that stamps `tillr/buildstamp/support-revision` using `packmirror.ComputeSupportRevision` (`D-UC25`), verified at startup by `tillr-drain` and `tillr doctor`.

---

## Withdrawn Question

<a id="OQ-HI2"></a>**Withdrawn question [`OQ-HI2`](#OQ-HI2) (2026-12-22): Should `mschulkind-oss/tillr-pi` also publish prebuilt release bundles and a Homebrew formula for outside-jail users who choose the `pi` backend?**

Someone installing `tillr` on a laptop who uses `run-native` (`tillr-run native-agent`) or `run-claude` (`claude`) needs neither `pi` nor Node.js. Someone using stock `pi` selects the `call-blocks` ending capability without `parked-tool-calls`; cloning and building `mschulkind-oss/tillr-pi` (`main` branch; [`D-HI9`](#D-HI9)) is needed only for the legacy suspended-call mode. The stock-Pi `call-blocks` path already runs without `parked-tool-calls`; the private fork remains only for the legacy suspended-call mode. Should we also package `tillr-pi` itself so outside-jail `pi` users get full `parked-tool-calls` (`land` and `obstacle` suspension) without a source build?

- **Option A - Publish release tarballs on `mschulkind-oss/tillr-pi` and a companion `tillr-pi` formula (`brew install mschulkind-oss/tap/tillr-pi`, plus an optional `--with-tillr-pi` flag in `install.sh`), alongside upstream `pi` compatibility mode.** Gives outside-jail `pi` users the real `land`/`obstacle` tool-suspension path in one command, at the cost of maintaining release builds on `mschulkind-oss/tillr-pi` until upstream `pi` adopts `parked-tool-calls`.
- **Option B - Do not publish `tillr-pi` packages; let outside-jail `pi` users run stock upstream `pi` via roadmap entry 6's compatibility mode (or `run-native` / `claude -p`), and keep `tillr-pi` as a source build documented in `docs/guide.md`.** Zero extra release surface on the fork repository, at the cost that a packaged `pi` setup runs on text `RESULT:` footers instead of `parked-tool-calls`.

**Disposition: withdrawn.** This is not an irreducible owner product choice: publishing an external fork from this repository's install plan would duplicate a separate release surface while stock-Pi compatibility is already the implemented path. The engineering choice is recorded as [`D-HI10`](#D-HI10); `hi7` is retired.

---

## Decision Ledger

Per [`decision-provenance-review.md` §6](../tillr/decision-provenance-review.md#6-how-this-stops-happening) (`D-PR1`, `D-PR2`), `R-HI1`, [`OQ-HI1`](#OQ-HI1), [`OQ-HI3`](#OQ-HI3), and the owner quotation carried in `D-HI9` record the owner's words. `D-HI1` through `D-HI10` are designer decisions and remain subject to owner override.

| ID | Provenance & Status | Decision |
| :--- | :--- | :--- |
| <a id="R-HI1"></a>`R-HI1` | **Owner direction** (2026-11-25, verbatim from filed request) | Provide a way to install and use `tillr` without a `yolo` jail (*"Just a way to install it somehow. This may just be homebrew and or other things."*), ranked lower priority than open defects. |
| <a id="D-HI1"></a>`D-HI1` | **Designer's decision; the owner may overturn this.** | Standardize non-jail installations on `<prefix>/bin/` (all twelve compiled `tillr*` binaries, with `web/dist` embedded in `tillr-view`) and `<prefix>/share/tillr/` (`tillr/buildstamp/support-revision`, `workflows/`, `tillr-run/backends/`, `tillr-trace/bash-shim.sh`, `examples/backend-policy.json`, `skills/`, `INSTALL_MANIFEST`). Resolve support from explicit `$TILLR_INSTALL_ROOT`, a revision-matched executable-relative share, a verified source checkout, a matching XDG/HOME user share, then revision-keyed embedded extraction; sibling `tillr-*` binaries resolve beside `<EvalSymlinks(exe)>` (`D-SH1`) before `PATH`. |
| <a id="D-HI2"></a>`D-HI2` | **Designer's decision; the owner may overturn this.** | Build checksummed GitHub Release archives (`CGO_ENABLED=0`, web UI pre-embedded) as the single binary substrate, consumed by a Homebrew formula and a POSIX `install.sh` script (`~/.local` default), plus `just install` for source checkouts; reject `go install` as a primary end-user route and keep `yolo-packs/tillr` unchanged for jails. |
| <a id="D-HI3"></a>`D-HI3` | **Designer's decision; the owner may overturn this.** | Ship the six current standard workflow JSON definitions (`planned-build@v1`, `build-pieces@v1`, `conflict-answer@v1`, `scouted-design@v1`, `design-from-scouts@v1`, `doc-triage@v1`; retired `scout-then-build@v1` is absent) in `<prefix>/share/tillr/workflows/` (included in `support-revision` under `D-UC25`) and resolve them automatically via `<EvalSymlinks(exe)>/../share/tillr/workflows/` layered beneath `<operated-repo>/config/tillr/workflows/<ref>.json`. |
| <a id="D-HI4"></a>`D-HI4` | **Designer's decision; the owner may overturn this.** | Keep `tillr-run/backends/*` (`claude/`, `pi/`, `native/`, `agy/`, `muse/`, brief templates, `preflight.sh`), `pi/*.ts` extensions, `tillr-trace/bash-shim.sh`, `examples/backend-policy.json`, and `skills/{tillr-operating,tillr-designs}` as ordinary read-only files under `<prefix>/share/tillr/` rather than extracting embedded scripts into `/tmp` at runtime, registering `"run-native"` as a built-in adapter name and honoring `${TILLR_RUN_BIN:-tillr-run}` across all built-in adapters. |
| <a id="D-HI5"></a>`D-HI5` | **Designer's decision; the owner may overturn this.** | Gate public release archives, the Homebrew formula, and `install.sh` (Slices 2–3) behind completing the queued Python-removal items (`D-UC19`, `D-UC24`) and embedded default watch rules (`D-TW83`–`D-TW88`) - **both now complete at `aab7689f9734`** - while letting Slice 1 (`hi1`–`hi3`) land without waiting on [OQ-HI1](#OQ-HI1)–[OQ-HI3](#OQ-HI3). |
| <a id="D-HI6"></a>`D-HI6` | **Designer's decision; the owner may overturn this.** | Enforce non-zero `--timeout` run walls in Go (`tillr-run exec` `runCtx` when `TILLR_RUN_EXEC_ID` is set, and `"${TILLR_RUN_BIN:-tillr-run}" wall` when an adapter script is invoked standalone) instead of calling GNU `timeout` inside `run-{pi,claude,agy,muse}`, removing the hidden GNU coreutils dependency on macOS and minimal hosts. |
| <a id="D-HI7"></a>`D-HI7` | **Designer's decision; the owner may overturn this.** | Cover Linux (`linux/amd64` and `linux/arm64`, including WSL2 and Linux VMs/containers) first, followed by native macOS (`darwin/arm64` then `darwin/amd64`) after splitting the six Linux syscall compile blockers and `/proc`+pidfd supervision paths ([OQ-HI3](#OQ-HI3)); leave native Windows outside WSL2 out of scope. |
| <a id="D-HI8"></a>`D-HI8` | **Designer's decision; the owner may overturn this.** | Update installed copies through the installing channel (`brew upgrade` or re-running `install.sh` with atomic staging and `INSTALL_MANIFEST` cleanup, never touching `~/.config/tillr`), and record `restart.InvokedExecutable` at startup when `TILLR_LAUNCHER` is unset so `tillr drain restart` and `tillr view restart` follow symlinked prefixes (`brew upgrade`) cleanly. |
| <a id="D-HI9"></a>`D-HI9` | **Designer's decision (from a filed operator request, 2026-11-26); the owner may overturn this.** | Carry out the filed operator request quoting the owner on 2026-11-26 (*"let's just put stuff on main in tillr-pi"*) by naming the `main` branch of `mschulkind-oss/tillr-pi` rather than the retired feature branch wherever this document references `mschulkind-oss/tillr-pi` ([§1.2](#12-why-using-tillr-outside-a-jail-hurts-today), [§3.3](#33-the-patched-pi-fork-and-coding-agent-harnesses), and [OQ-HI2](#OQ-HI2)), and update [§4.1](#41-what-has-already-moved-to-go-vs-what-still-calls-python3) for the Python-to-Go ports (`8231d777`, `ff91d16e`, `1eeef862`) and `internal/gatespans` extraction (`2527c9ca`) that landed since `bc431c2541fd`. |
| <a id="OQ-HI1"></a>[`OQ-HI1`](#OQ-HI1) | **Owner ruling** (2026-12-07) | Cut GitHub Releases from explicit `v*` tags on `mschulkind-oss/tillr` and publish Homebrew formulas in `mschulkind-oss/homebrew-tap`: *"Option A - Cut GitHub Releases from explicit v* tags and publish formulas in mschulkind-oss/homebrew-tap."* `hi4` is built; `hi5` remains. |
| `OQ-HI2` | **Withdrawn 2026-12-22; superseded by [`D-HI10`](#D-HI10).** Standard distribution engineering. | |
| <a id="D-HI10"></a>`D-HI10` | **Designer's decision; the owner may overturn this.** | Do not publish `tillr-pi` bundles or a formula from this installation plan. Use stock Pi compatibility, `run-native`, or `run-claude`; users who want the private fork build `main` explicitly. `hi7` is retired. |
| <a id="OQ-HI3"></a>[`OQ-HI3`](#OQ-HI3) | **Owner ruling** (2026-12-07) | Ship `linux/{amd64,arm64}` release archives first, and publish `darwin/{arm64,amd64}` archives and Homebrew macOS support once Slice 4 completes Darwin supervision (`keep` + `heavyrun`): *"Option A - Ship Linux archives first and publish macOS archives once Slice 4 completes Darwin supervision."* `hi6` remains. |
