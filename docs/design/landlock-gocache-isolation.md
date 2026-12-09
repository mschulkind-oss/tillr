---
title: "Isolate GOCACHE under Landlock with a read-through overlay so EACCES cannot poison shared modindex entries"
status: accepted
stage: DECIDED
stage-since: 2026-12-09
updated: 2026-12-09
tags:
  - tillr
  - gate
  - landlock
  - caching
  - design
summary: "Moves shared GOCACHE from ReadWrite to ReadOnly in Landlock policies, redirects GOCACHE into invocation scratch at the landlock-exec boundary, and attaches a read-through GOCACHEPROG overlay (tillr-gate gocache-overlay) so Landlocked test processes hit warm shared artifacts without ever writing EACCES modindex errors into the host GOCACHE."
depends-on:
  - gate-test-caching.md
  - ../reference/operating-rulings.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Isolate `GOCACHE` under Landlock with a read-through overlay so `EACCES` cannot poison shared `modindex` entries

**Status:** 2026-12-09. Decided; implementation has not started. Verified on `abae9d588774` against Go `1.27.3` (`tools/tillr-gate`). [`D-LGCI1`](#D-LGCI1) through [`D-LGCI4`](#D-LGCI4) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed request, Go's `cmd/go/internal/modindex` and `cmd/go/internal/cache` implementation, and standing gate caching rulings in [`gate-test-caching.md`](./gate-test-caching.md)), not owner rulings; the owner may overturn any of them. The single implementation task `lgci1` lives in [`landlock-gocache-isolation-plan.md`](./landlock-gocache-isolation-plan.md).

> **In short.** Granting a Landlocked test binary write access to the shared host `GOCACHE` lets Go's `modindex` cache Landlock `EACCES` errors into shared `*-d` files that break subsequent runs with `[setup failed]`. Moving shared `GOCACHE` to `ReadOnly` in Landlock and wiring a private-write, shared-read-through `GOCACHEPROG` overlay at the `landlock-exec` boundary makes shared-cache poisoning impossible while preserving warm stdlib compilation speed.

**Why it matters.** When a Landlocked test binary invokes `go` (`go list`, `go build`, or `go test`) against a package outside its Landlock `ReadOnly` allowlist, Linux returns `EACCES` (`permission denied`). Go's `cmd/go/internal/modindex` (`openIndexPackage`) serializes that `permission denied` error into a package index entry keyed only by directory path and mtime — not by Landlock policy — and writes it to `$GOCACHE` via `cache.PutBytes`. Because `BuildPolicy` currently puts `opts.GoCacheDir` in `Policy.ReadWrite`, the poisoned `*-d` entry lands in `/home/agent/.cache/go-build` and causes later `go-affected` or `go test` runs (even outside Landlock) to fail with `[setup failed]`.

**The shape.** `landlock.BuildPolicy` in [`tools/tillr-gate`](../../tools/tillr-gate/) grants `opts.GoCacheDir` **`ReadOnly`** (never `ReadWrite`) and records isolated child `GOCACHE` and `GOCACHEPROG` overrides in `Policy.ChildEnv`; `tillr-gate landlock-exec` applies those overrides right before `syscall.Exec` while leaving outer un-Landlocked `go test` / `go test -c` on the shared host `GOCACHE`; and a new `tillr-gate gocache-overlay` subcommand implements Go's `GOCACHEPROG` protocol, serving cache hits read-only from the shared `GOCACHE` and writing all `put` entries exclusively to `<scratch>/go-cache`.

**Cost.** Adds one small stdlib-only `GOCACHEPROG` subcommand (`gocache-overlay`) to `tillr-gate` and one `ChildEnv` field to `landlock.Policy`. Zero external dependencies, zero store schema changes, zero widening of Landlock allowlists, and zero cold-compile regression on tests that invoke `go build`. Pre-existing poisoned entries already on disk before rollout are not auto-purged (one `go clean -cache` clears them).

**Start at [Section 2](#2-architecture-read-only-shared-gocache-plus-read-through-overlay)** — the two-layer isolation boundary and why neither read-only `GOCACHE` alone nor a cold scratch `GOCACHE` suffices.

**Needs your ruling:** None. Landlock isolation and fast-gate caching budgets are settled under [`gate-test-caching.md`](./gate-test-caching.md), [`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-LGCI1`](#D-LGCI1)–[`D-LGCI4`](#D-LGCI4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./landlock-gocache-isolation-plan.md) (`lgci1` implementation slice), [Skipping test work whose result is proved unchanged](./gate-test-caching.md) (Landlock read sandboxing and caching architecture), and [the gate reference](../reference/gate.md) (`D-GR44`, `D-GR51`).

---

## 1. Diagnosis

Verified on `abae9d588774` with Go `1.27.3` on 2026-12-09:

1. **Shared `GOCACHE` is currently writable inside Landlock.** [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go) (`BuildPolicy`) calls `addRW(opts.GoCacheDir)` whenever `opts.GoCacheDir != "" && opts.GoCacheDir != "off"`. Both [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) (`runCachedGroupWithLandlock`) and [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) pin `env["GOCACHE"]` to the shared host cache before calling `landlock.ApplySandboxEnv`, and `landlock.Exec` ([`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)) passes `os.Environ()` unchanged to `syscall.Exec`.
2. **Go's `modindex` caches `EACCES` errors into `GOCACHE`.** In Go `1.27.3` `cmd/go/internal/modindex/read.go` (`openIndexPackage`), when `cache.GetMmap(cache.Default(), id)` misses, Go calls `indexPackage(modroot, pkgdir)` — which encodes an `open <path>: permission denied` error into the serialized `rawPackage` — and persists it with `cache.PutBytes(cache.Default(), id, data)`. The cache key `dirHash(modroot, pkgdir)` hashes path and directory metadata, not Landlock restrictions, so subsequent un-Landlocked `go` commands read back the cached `permission denied` error and abort with `[setup failed]`.
3. **Why read-only shared `GOCACHE` alone fails.** In Go `1.27.3` `cmd/go/internal/modindex/read.go`, both `openIndexModule` and `openIndexPackage` propagate errors returned by `cache.PutBytes(cache.Default(), id, data)`. If `GOCACHE` points directly to a Landlock `ReadOnly` directory, any `modindex` cache miss (such as a fixture module created in `t.TempDir()` in [`tools/tillr-gate/goaffected/sandbox_test.go`](../../tools/tillr-gate/goaffected/sandbox_test.go)) fails with `EACCES` instead of running.
4. **Why an empty private `GOCACHE` alone hurts gate budgets.** Measured on 2026-12-09 with Go `1.27.3` on this host: building a trivial `import "fmt"` `main.go` with an empty `GOCACHE` took `10.48s` real (`11.14s` user, `32 MiB` written) versus `1.46s` real (`0.28s` user) with the warm shared `GOCACHE`. Cold-compiling the Go standard library and module dependencies inside every Landlocked test shard that invokes `go build` or `go test` adds roughly 9 seconds of redundant build work per cold invocation, exceeding the gate's [fast-tier and heavy-tier check budgets](../reference/gate.md#budgets-and-the-stall-watchdog) (defined in [gate tiers](../reference/gate.md#tiers)).

---

## 2. Architecture: read-only shared `GOCACHE` plus read-through overlay

### 2.1 Kernel-enforced write barrier (`D-LGCI1`)

In `landlock.BuildPolicy` ([`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go)):

- Move `opts.GoCacheDir` (when non-empty and `!= "off"`) from `addRW` to **`addRO`**.
- `opts.GoCacheDir` must **never** appear in `Policy.ReadWrite`.
- This provides defense-in-depth at the kernel level: even if a test inside Landlock strips `GOCACHEPROG` or explicitly resets `GOCACHE` to `/home/agent/.cache/go-build`, the Linux kernel rejects every write, create, rename, remove, or truncate under the shared `GOCACHE` with `EACCES`.

### 2.2 Boundary-only environment isolation (`D-LGCI2`)

Outer un-Landlocked `go test` (in `go test -exec "tillr-gate landlock-exec"`) and `go test -c` (in the precompiled path) must continue using the shared host `GOCACHE` directly without `GOCACHEPROG` so compilation of the package under test stays fast and continues warming the shared cache. Therefore, `ApplySandboxEnv` must **not** redirect `GOCACHE`.

Instead, split pure policy planning from effectful execution:

- **Pure planning (`landlock.BuildPolicy`):** Extend `landlock.Policy` with `ChildEnv map[string]string` (`json:"child_env,omitempty"`).
  - When `opts.ScratchDir != ""` and `opts.GoCacheDir != "off"`:
    - Compute `privateGoCache := filepath.Join(cleanAbs(opts.ScratchDir), "go-cache")` (inside `ScratchDir`, which is already `ReadWrite`).
    - Set `ChildEnv["GOCACHE"] = privateGoCache`.
    - When `opts.GoCacheDir != ""` and `opts.ExePath != ""`: set `ChildEnv["GOCACHEPROG"] = QuotedGoCacheOverlayCommand(cleanAbs(opts.ExePath), cleanAbs(opts.GoCacheDir), privateGoCache)`.
    - Otherwise (no shared `GoCacheDir`, or no `ExePath`): set `ChildEnv["GOCACHEPROG"] = ""` so any inherited `GOCACHEPROG` is explicitly cleared.
  - When `opts.GoCacheDir == "off"`: do not override `GOCACHE`; set `ChildEnv["GOCACHEPROG"] = ""`.
  - When `opts.ScratchDir == ""`: leave `ChildEnv` empty (the `ReadOnly` rule on `opts.GoCacheDir` still applies).
- **Effectful shell (`landlock.Exec`):** In [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go), after `Apply(p)` succeeds:
  - If `p.ChildEnv["GOCACHE"]` is a non-empty path other than `"off"`, call `os.MkdirAll(dir, 0o755)`. If `MkdirAll` fails, log to stderr and exit `2` (never fall back to shared `GOCACHE`).
  - Merge `p.ChildEnv` into `os.Environ()` by replacing any existing key in place (never emitting duplicate `KEY=` entries), removing or setting empty string for `GOCACHEPROG=""`, and pass the resulting slice to `syscall.Exec`.

Because `landlock-exec` runs identically in both the precompiled path (`go tool test2json ... tillr-gate landlock-exec <compiled.test>`) and the uncompiled path (`go test -exec "tillr-gate landlock-exec"`) across both `goaffected` and `shards`, neither runner needs separate child-environment logic.

### 2.3 Read-through `GOCACHEPROG` overlay (`D-LGCI3`)

Add a portable, stdlib-only `GOCACHEPROG` subcommand `gocache-overlay` to `tillr-gate` (implemented in [`tools/tillr-gate/internal/landlock`](../../tools/tillr-gate/internal/landlock/), registered in [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), and dispatched in `TestMain` of [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) and [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go) alongside `landlock.ExecFace`):

```text
tillr-gate gocache-overlay --ro <shared-gocache> --rw <scratch>/go-cache
```

Protocol behavior (Go `cmd/go/internal/cacheprog` JSON-lines protocol over stdin/stdout):

1. **Startup:** Immediately emit `{"ID":0,"KnownCommands":["get","put","close"]}\n` and flush stdout.
2. **`get` (`ActionID`):**
   - Check `--rw` first, then `--ro`, using Go's standard on-disk cache layout:
     - Action entry file: `<dir>/<id[0:2]>/<hex(id)>-a` containing `"v1 <64-hex-action> <64-hex-output> <20-char-size> <20-char-unixnano>\n"`.
     - Data file: `<dir>/<out[0:2]>/<hex(out)>-d`.
   - Verify the parsed action ID matches `ActionID`, the data file exists as a **regular file** (`info.Mode().IsRegular()` — skipping directory `-d` entries created by `DiskCache.PutExecutable` as misses), and `info.Size() == size`.
   - On hit: return `Response{ID, OutputID, Size, Time, DiskPath}` pointing directly to the matching `-d` file (in `--rw` or `--ro`, both readable under Landlock).
   - On missing/corrupt/non-regular file or missing `--ro` dir: return `Response{ID, Miss: true}`. Never create directories, write `trim.txt`, or modify mtimes in `--ro`.
3. **`put` (`ActionID`, `OutputID`, `BodySize`):**
   - When `BodySize > 0`, read the immediately following JSON string line containing the base64-encoded body and stream-decode it into a temporary file inside `<rw>/<out[0:2]>/`. When `BodySize == 0`, do not read a body line; create a zero-byte temporary file.
   - Atomically rename the temp file to `<rw>/<out[0:2]>/<hex(out)>-d` (mode `0o644`), then atomically write and rename `<rw>/<id[0:2]>/<hex(id)>-a` in standard `"v1 ..."` format.
   - Return `Response{ID, DiskPath: rwDataPath}`.
   - On write error in `--rw`: return `Response{ID, Err: err.Error()}`. Never write to `--ro`.
4. **`close`:** Emit `Response{ID}`, flush stdout, and exit `0`.

`QuotedGoCacheOverlayCommand` formats `<exePath> gocache-overlay --ro <roDir> --rw <rwDir>` with Go `cmd/internal/quoted`-compatible quoting for any argument containing whitespace or quotes.

---

## 3. Concurrency, edge cases, and invariants

- **One writer per cache directory:**
  - Shared host `GOCACHE`: written **only** by un-Landlocked `go` processes. Landlocked test binaries and their descendants have zero write access (enforced by Landlock `ReadOnly`).
  - Private `<scratch>/go-cache`: written **only** by the single Landlocked invocation and deleted on invocation cleanup.
- **Concurrent `go` subprocesses inside one invocation:** Atomic temp-file + `os.Rename` in `--rw` makes concurrent `put` and `get` calls within a single test invocation crash-safe and race-free.
- **Concurrent outer writes to `--ro`:** Because `cmd/go/internal/cache` publishes `-d` before atomically renaming `-a`, and `gocache-overlay` validates `-a` format, regular-file status, and exact byte size before returning a hit, concurrent writes to `--ro` by un-Landlocked processes are read-safe.
- **Nested Landlock runs (e.g. `sandbox_test.go` running `goaffected.RunSelectedTests` inside a Landlocked test binary):** Each nested `landlock-exec` creates its own `<innerScratch>/go-cache` and layers `--ro <outerScratch>/go-cache` (which is already allowed by the outer Landlock ruleset), while the host `GOCACHE` remains `ReadOnly` across every nested ruleset.
- **Forbidden behaviors:**
  - Never add `opts.GoCacheDir` to `Policy.ReadWrite`.
  - Never open any path under `--ro` for writing or mutate its metadata.
  - Never redirect the outer un-Landlocked `go test` process's `GOCACHE` to scratch.
  - Never fall back silently to writable shared `GOCACHE`.

---

## 4. Regression verification (`D-LGCI4`)

The implementation commit must include tests verifying:

1. **Policy unit tests (`tools/tillr-gate/internal/landlock/policy_test.go`, `landlock_test.go`):** `BuildPolicy` places `GoCacheDir` in `ReadOnly` (never `ReadWrite`), populates `ChildEnv["GOCACHE"]` and `ChildEnv["GOCACHEPROG"]` (and clears `GOCACHEPROG` when `GoCacheDir` is empty/`"off"` or `ExePath` is empty), and Landlock returns `EACCES` on a direct write attempt to `GoCacheDir`.
2. **Overlay unit tests (`tools/tillr-gate/internal/landlock/gocache_overlay_test.go`):** `get` hits `--rw`, falls back to `--ro` without modifying `--ro`, treats directory `-d` entries in `--ro` as misses, handles `BodySize == 0` and non-zero `put`s into `--rw` only, shadows `--ro` after a `--rw` `put`, and serves a real `go build` via `GOCACHEPROG`.
3. **End-to-end non-poisoning regression test (`tools/tillr-gate/goaffected/sandbox_test.go`):** Runs a Landlocked test binary that invokes `go list` / `go build` against an undeclared sibling package while outer `GOCACHE` points to a fixture shared cache; verifies the Landlocked test sees `permission denied`, the shared cache has zero `permission denied` entries written, and a subsequent un-Landlocked `go list` / `go test` using that same shared cache succeeds cleanly without `[setup failed]`.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request, Go `1.27.3` `modindex`/`cache` behavior, and [`gate-test-caching.md`](./gate-test-caching.md) on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-LGCI1"></a>`D-LGCI1` | **Grant shared `GoCacheDir` `ReadOnly` (never `ReadWrite`) in `landlock.BuildPolicy`.** Move `opts.GoCacheDir` from `addRW` to `addRO` so the kernel blocks all writes to the shared host `GOCACHE` from Landlocked processes. | Designer (from filed request), 2026-12-09 | Kernel-enforced defense-in-depth: even if a test overrides `GOCACHE` or clears `GOCACHEPROG`, Landlock returns `EACCES` and prevents shared `modindex` poisoning. |
| <a id="D-LGCI2"></a>`D-LGCI2` | **Isolate child `GOCACHE` and `GOCACHEPROG` at the `landlock-exec` boundary via `Policy.ChildEnv`, not in `ApplySandboxEnv`.** `BuildPolicy` computes `ChildEnv` (`GOCACHE=<scratch>/go-cache` and `GOCACHEPROG`), and `landlock.Exec` creates the private dir and merges `ChildEnv` right before `syscall.Exec`. | Designer (from filed request), 2026-12-09 | Keeps outer un-Landlocked `go test` and `go test -c` on the shared host `GOCACHE` while isolating every Landlocked test binary uniformly across compiled and uncompiled paths in both `goaffected` and `shards`. |
| <a id="D-LGCI3"></a>`D-LGCI3` | **Ship a stdlib-only `tillr-gate gocache-overlay` `GOCACHEPROG` helper reading `--rw` then `--ro` and writing exclusively to `--rw`.** Register it in `tools/tillr-gate/main.go` and test `TestMain` dispatchers. | Designer (from filed request), 2026-12-09 | Plain read-only `GOCACHE` breaks `modindex` on cache misses (`cache.PutBytes` returns `EACCES`), while an empty private `GOCACHE` cold-compiles stdlib (`10.48s` vs `1.46s` for `fmt`); a read-through `GOCACHEPROG` overlay preserves warm-cache speed with zero shared writes. |
| <a id="D-LGCI4"></a>`D-LGCI4` | **Lock non-poisoning and overlay behavior with unit and end-to-end Landlock regression tests in the same commit.** Cover policy `ReadOnly`, `gocache-overlay` protocol edge cases, and a post-Landlock `go list`/`go test` non-poisoning check in `sandbox_test.go`. | Designer (from filed request), 2026-12-09 | Repository rule: every changed behavior ships with a regression test reproducing the defect in the same commit, plus `just format` and `just pack-sync`. |
