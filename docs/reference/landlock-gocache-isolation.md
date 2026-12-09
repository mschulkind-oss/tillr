---
title: "Landlock GOCACHE isolation and read-through overlay"
status: accepted
stage: CURRENT
verified: 2026-12-09
verified_commit: eb4a405cf691425678abacb3a48fe03e45ed9676
covers:
  - tools/tillr-gate/internal/landlock/policy.go
  - tools/tillr-gate/internal/landlock/landlock_linux.go
  - tools/tillr-gate/internal/landlock/gocache_overlay.go
  - tools/tillr-gate/internal/landlock/policy_test.go
  - tools/tillr-gate/internal/landlock/landlock_test.go
  - tools/tillr-gate/internal/landlock/gocache_overlay_test.go
  - tools/tillr-gate/main.go
  - tools/tillr-gate/shards/shards_test.go
  - tools/tillr-gate/goaffected/selection_test.go
  - tools/tillr-gate/goaffected/sandbox_test.go
tags:
  - tillr
  - gate
  - landlock
  - caching
  - reference
summary: "How tillr-gate isolates GOCACHE under Linux Landlock so EACCES modindex errors cannot poison the shared host cache: BuildPolicy grants shared GoCacheDir ReadOnly and populates Policy.ChildEnv, landlock.Exec isolates child GOCACHE and GOCACHEPROG right before syscall.Exec while keeping outer go test on shared GOCACHE, and tillr-gate gocache-overlay serves read-through hits from --rw then --ro while writing exclusively to <scratch>/go-cache."
vantage:
  status-chip: true
---

# Landlock `GOCACHE` isolation and read-through overlay

**Status:** Verified 2026-12-09 against `eb4a405cf691425678abacb3a48fe03e45ed9676` (Go `1.27.3`).
Built on `main` in `d5aa2486`. Designer's decisions [`D-LGCI1`](#D-LGCI1) through
[`D-LGCI4`](#D-LGCI4) (synthesized from the filed request, Go's `cmd/go/internal/modindex` and
`cmd/go/internal/cache` behavior, and standing gate caching rulings; open to owner overturn) are
preserved in [Why it's this way](#5-why-its-this-way).

`tillr-gate` prevents Landlocked Go test binaries from writing `EACCES` (`permission denied`)
`modindex` entries into the shared host `GOCACHE` while preserving warm standard-library and
dependency compilation speed. It enforces two cooperating layers: (1) a kernel-enforced
`ReadOnly` Landlock rule on the shared `GOCACHE`, and (2) boundary-only environment isolation at
`landlock-exec` that redirects child `GOCACHE` into `<scratch>/go-cache` and attaches the
read-through `tillr-gate gocache-overlay` `GOCACHEPROG` helper.

| Component | Lives in |
| :--- | :--- |
| Landlock `ReadOnly` shared `GOCACHE` rule and `Policy.ChildEnv` planning | [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go) (`Policy.ChildEnv`, `BuildPolicy`) |
| Boundary private-dir creation and duplicate-free environment merge before `syscall.Exec` | [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go) (`Exec`, `mergeChildEnv`) |
| Read-through `GOCACHEPROG` overlay protocol (`get`, `put`, `close`) and command quoting | [`tools/tillr-gate/internal/landlock/gocache_overlay.go`](../../tools/tillr-gate/internal/landlock/gocache_overlay.go) (`GoCacheOverlayFace`, `RunGoCacheOverlay`, `QuotedGoCacheOverlayCommand`, `serveGoCacheOverlay`, `handleOverlayGet`, `lookupCacheDir`, `handleOverlayPut`) |
| CLI and test-binary subcommand dispatch for `gocache-overlay` | [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) (`faces["gocache-overlay"]`), [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) (`TestMain`), [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go) (`TestMain`) |
| Regression coverage (policy, `mergeChildEnv`, overlay protocol, and end-to-end non-poisoning) | [`tools/tillr-gate/internal/landlock/policy_test.go`](../../tools/tillr-gate/internal/landlock/policy_test.go) (`TestPolicyIsolatesGoCacheReadOnlyAndChildEnv`), [`tools/tillr-gate/internal/landlock/landlock_test.go`](../../tools/tillr-gate/internal/landlock/landlock_test.go) (`TestLandlockABIVersionAndPolicyRoundTrip`, `TestMergeChildEnvReplacesInPlaceWithoutDuplicates`), [`tools/tillr-gate/internal/landlock/gocache_overlay_test.go`](../../tools/tillr-gate/internal/landlock/gocache_overlay_test.go), [`tools/tillr-gate/goaffected/sandbox_test.go`](../../tools/tillr-gate/goaffected/sandbox_test.go) (`TestGoAffectedLandlockSandboxDoesNotPoisonSharedGoCache`) |

**Reads with:** [Gate](./gate.md) (`go-affected`, `shards`, and check budgets),
[Skipping test work whose result is proved unchanged](../design/gate-test-caching.md) (Landlock
read sandboxing and caching architecture), and [Operating rulings](./operating-rulings.md).

**Terms:**

- **Landlock:** The Linux kernel's unprivileged filesystem- and TCP-port-access sandbox
  (`landlock_create_ruleset`, `landlock_add_rule`, `landlock_restrict_self`), applied by
  `tillr-gate landlock-exec` (`landlock.Apply` in
  [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)).
- **`GOCACHE`:** Go's on-disk build cache directory (`<dir>/<hex[0:2]>/<hex>-a` action index files
  and `<dir>/<hex[0:2]>/<hex>-d` data files).
- **`GOCACHEPROG`:** Go's external build-cache helper protocol (`cmd/go/internal/cacheprog`), a
  JSON-lines stdin/stdout protocol supporting `get`, `put`, and `close` commands.
- **`modindex`:** Go's package-index cache (`cmd/go/internal/modindex`) that serializes scanned
  package metadata — including directory `EACCES` errors — into `GOCACHE` keyed by directory path
  and metadata rather than Landlock policy.
- **Read-through overlay:** A cache layer (`tillr-gate gocache-overlay`) that serves hits from a
  private read-write directory first, falls back read-only to a shared cache directory, and writes
  all new entries exclusively to the private directory.
- **Invocation scratch (`opts.ScratchDir`):** The per-invocation temporary directory granted
  `ReadWrite` in `Policy.ReadWrite` and deleted when the test invocation finishes.

---

## 1. Kernel-enforced write barrier

In [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go),
`BuildPolicy` adds `opts.GoCacheDir` (when non-empty and not `"off"`) via `addRO(opts.GoCacheDir)`
rather than `addRW`.

- `opts.GoCacheDir` appears in `Policy.ReadOnly` and never in `Policy.ReadWrite` ([`D-LGCI1`](#D-LGCI1)).
- When `landlock.Apply` installs the ruleset in
  [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go),
  `Policy.ReadOnly` receives `fsReadOnly` (`execute | read_file | read_dir`) with no write, create,
  rename, remove, or truncate rights.
- Even if a Landlocked test binary clears `GOCACHEPROG` or resets `GOCACHE` to the shared host
  cache path, the kernel rejects every write attempt under `opts.GoCacheDir` with `EACCES`.

---

## 2. Boundary-only environment isolation

Outer un-Landlocked `go test` (in `go test -exec "tillr-gate landlock-exec"`) and `go test -c` (in
the precompiled test-binary path) stay on the shared host `GOCACHE` directly without `GOCACHEPROG`
so compiling packages under test remains fast and continues warming the shared cache.
`ApplySandboxEnv` leaves `GOCACHE` untouched; isolation happens strictly at the `landlock-exec`
boundary ([`D-LGCI2`](#D-LGCI2)):

1. **Pure policy planning (`BuildPolicy` in [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go)):**
   `Policy` carries `ChildEnv map[string]string` (`json:"child_env,omitempty"`).
   - When `opts.ScratchDir != ""` and `strings.TrimSpace(opts.GoCacheDir) != "off"`:
     - Computes `privateGoCache := filepath.Join(cleanAbs(opts.ScratchDir), "go-cache")` (inside
       `ScratchDir`, which is already in `Policy.ReadWrite`).
     - Sets `ChildEnv["GOCACHE"] = privateGoCache`.
     - When both `cleanAbs(opts.GoCacheDir) != ""` and `cleanAbs(opts.ExePath) != ""`: sets
       `ChildEnv["GOCACHEPROG"] = QuotedGoCacheOverlayCommand(exeAbs, goCacheAbs, privateGoCache)`.
     - Otherwise (missing shared `GoCacheDir` or missing `ExePath`): sets
       `ChildEnv["GOCACHEPROG"] = ""` to clear any inherited `GOCACHEPROG`.
   - When `opts.ScratchDir != ""` and `strings.TrimSpace(opts.GoCacheDir) == "off"`: leaves
     `ChildEnv["GOCACHE"]` unset and sets `ChildEnv["GOCACHEPROG"] = ""`.
   - When `opts.ScratchDir == ""`: leaves `ChildEnv` empty while keeping `opts.GoCacheDir` in
     `Policy.ReadOnly`.
2. **Effectful execution (`Exec` and `mergeChildEnv` in [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)):**
   - After `Apply(p)` succeeds, if `gc := p.ChildEnv["GOCACHE"]` is non-empty and `!= "off"`,
     `Exec` calls `os.MkdirAll(gc, 0o755)`. If directory creation fails, `Exec` logs to stderr and
     returns exit code `2` without falling back to the shared cache.
   - `mergeChildEnv(os.Environ(), p.ChildEnv)` replaces existing keys in place (never emitting
     duplicate `KEY=` entries) and appends missing keys in sorted order before calling
     `syscall.Exec(bin, argv, env)`.

Because `tillr-gate landlock-exec` executes identically in both the precompiled path
(`go tool test2json ... tillr-gate landlock-exec <compiled.test>`) and the uncompiled path
(`go test -exec "tillr-gate landlock-exec"`) across `goaffected` and `shards`, neither runner
duplicates child-environment isolation logic.

---

## 3. Read-through `GOCACHEPROG` overlay

`tillr-gate gocache-overlay` (`GoCacheOverlayFace = "gocache-overlay"` in
[`tools/tillr-gate/internal/landlock/gocache_overlay.go`](../../tools/tillr-gate/internal/landlock/gocache_overlay.go))
is a stdlib-only `GOCACHEPROG` helper registered in
[`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) (`faces["gocache-overlay"]`) and
dispatched in `TestMain` of [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go)
and [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go)
(alongside `landlock.ExecFace`) so test binaries acting as `tillr-gate` via `os.Executable()`
serve the overlay too ([`D-LGCI3`](#D-LGCI3)):

```text
tillr-gate gocache-overlay --ro <shared-gocache> --rw <scratch>/go-cache
```

`RunGoCacheOverlay` requires `--rw` (exiting `2` if missing or invalid flags, `1` on runtime I/O
failure, `0` on clean exit). `serveGoCacheOverlay` implements the JSON-lines protocol:

1. **Startup banner:** Immediately writes `{"ID":0,"KnownCommands":["get","put","close"]}\n` and
   flushes stdout.
2. **`get` (`handleOverlayGet`, `lookupCacheDir`):**
   - Checks `--rw` first, then `--ro`, using Go's standard on-disk cache layout:
     - Action file: `<dir>/<actionHex[:2]>/<actionHex>-a` with exact header format
       `"v1 <actionHex> <outHex> <size> <unixNano>\n"`.
     - Data file: `<dir>/<outHex[:2]>/<outHex>-d`.
   - Verifies the action hex matches `req.ActionID`, `os.Stat(dataPath)` succeeds with
     `info.Mode().IsRegular()` (treating directory `-d` entries created by
     `DiskCache.PutExecutable` as misses), and `info.Size() == size`.
   - On hit: returns `cacheProgResponse{ID, OutputID, Size, Time, DiskPath}` pointing directly to
     the matching `-d` file in `--rw` or `--ro`.
   - On missing, corrupt, or non-regular entry, or absent `--ro`: returns
     `cacheProgResponse{ID, Miss: true}`. It never creates directories, writes `trim.txt`, or
     updates mtimes in `--ro`.
3. **`put` (`handleOverlayPut`):**
   - When `req.BodySize > 0`: reads the opening `"` (`consumeOpeningQuote`) and streams the
     base64-encoded JSON string literal (`untilQuoteReader` + `base64.NewDecoder`) into a
     temporary file created with `os.CreateTemp(outSubdir, ".tmp-d-*")` under `--rw`, verifying
     the decoded byte count matches `req.BodySize`. When `req.BodySize == 0`: reads no body line
     and creates a zero-byte temporary file.
   - Chmods the temp file to `0o644` and atomically renames it to `<rw>/<outHex[:2]>/<outHex>-d`,
     then atomically writes and renames `<rw>/<actionHex[:2]>/<actionHex>-a` in `"v1 ..."` format.
   - Returns `cacheProgResponse{ID, DiskPath: dataPath}`. On write error in `--rw`, returns
     `cacheProgResponse{ID, Err: err.Error()}` without ever touching `--ro`.
4. **`close`:** Emits `cacheProgResponse{ID: req.ID}`, flushes stdout, and exits `0`.

`QuotedGoCacheOverlayCommand` formats `<exePath> gocache-overlay --ro <roDir> --rw <rwDir>` using
Go `cmd/internal/quoted`-compatible quoting (`quoteGoCommandArg`) for arguments containing ASCII
whitespace or quotes.

---

## 4. Concurrency, nested Landlock runs, and invariants

- **One writer per cache directory:**
  - Shared host `GOCACHE`: written only by un-Landlocked `go` processes; Landlocked test binaries
    and their descendants have zero write access (kernel-enforced `ReadOnly`).
  - Private `<scratch>/go-cache`: written only by the single Landlocked invocation and removed on
    invocation cleanup.
- **Concurrent `go` subprocesses inside one invocation:** Atomic `os.CreateTemp` + `os.Rename` in
  `handleOverlayPut` makes concurrent `put` and `get` calls within one test invocation crash-safe
  and race-free.
- **Concurrent outer writes to `--ro`:** Because `cmd/go/internal/cache` publishes `-d` before
  atomically renaming `-a`, and `lookupCacheDir` validates `-a` syntax, regular-file mode, and
  exact byte size before returning a hit, concurrent writes to `--ro` by un-Landlocked processes
  are read-safe.
- **Nested Landlock runs:** When a Landlocked test binary runs a nested `landlock-exec` (as in
  `TestGoAffectedLandlockSandboxDoesNotPoisonSharedGoCache` in
  [`tools/tillr-gate/goaffected/sandbox_test.go`](../../tools/tillr-gate/goaffected/sandbox_test.go)),
  the inner `landlock-exec` creates `<innerScratch>/go-cache` and layers
  `--ro <outerScratch>/go-cache` (already allowed by the outer Landlock ruleset), while the host
  `GOCACHE` stays `ReadOnly` across every nested ruleset.
- **Invariants:**
  - `opts.GoCacheDir` is never added to `Policy.ReadWrite` (checked by
    `TestPolicyIsolatesGoCacheReadOnlyAndChildEnv` in
    [`tools/tillr-gate/internal/landlock/policy_test.go`](../../tools/tillr-gate/internal/landlock/policy_test.go)).
  - `gocache-overlay` never opens any path under `--ro` for writing or mutates its metadata.
  - Outer un-Landlocked `go test` keeps using the shared host `GOCACHE`.
  - Failure to create the private `<scratch>/go-cache` exits `2` rather than falling back to the
    shared `GOCACHE`.

---

## 5. Why it's this way

Before `d5aa2486`, `landlock.BuildPolicy` added `opts.GoCacheDir` via `addRW` and `landlock.Exec`
passed `os.Environ()` unchanged to `syscall.Exec`. Whenever a Landlocked test binary invoked `go`
(`go list`, `go build`, or `go test`) against a package outside its Landlock `ReadOnly` allowlist,
Go's `cmd/go/internal/modindex` (`openIndexPackage`) serialized the resulting `permission denied`
error into a shared `*-d` cache entry keyed only by directory path and mtime — poisoning later
un-Landlocked `go-affected` and `go test` runs with `[setup failed]`.

Two simpler alternatives were rejected:

- **Plain `ReadOnly` shared `GOCACHE` without an overlay:** In Go `1.27.3`
  `cmd/go/internal/modindex/read.go`, `openIndexModule` and `openIndexPackage` propagate errors
  from `cache.PutBytes(cache.Default(), id, data)`. Pointing `GOCACHE` directly at a `ReadOnly`
  directory causes any `modindex` cache miss (such as a fixture module in `t.TempDir()`) to fail
  with `EACCES`.
- **Empty private `GOCACHE` without read-through:** Measured on 2026-12-09 with Go `1.27.3`,
  building a trivial `import "fmt"` program with an empty `GOCACHE` took `10.48s` real (`11.14s`
  user, `32 MiB` written) versus `1.46s` real (`0.28s` user) with the warm shared `GOCACHE`,
  adding ~9 seconds of redundant stdlib compilation per cold Landlocked shard and blowing the
  gate's [budgets](./gate.md#budgets-and-the-stall-watchdog).

### Designer's decisions (owner may overturn)

All entries below are **designer's decisions** (synthesized from the filed request, Go `1.27.3`
`modindex`/`cache` behavior, and [`gate-test-caching.md`](../design/gate-test-caching.md) on
2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-LGCI1"></a>`D-LGCI1` | **Grant shared `GoCacheDir` `ReadOnly` (never `ReadWrite`) in `landlock.BuildPolicy`.** Move `opts.GoCacheDir` from `addRW` to `addRO` so the kernel blocks all writes to the shared host `GOCACHE` from Landlocked processes. | Designer (from filed request; owner may overturn), 2026-12-09 (`d5aa2486`) | Kernel-enforced defense-in-depth: even if a test overrides `GOCACHE` or clears `GOCACHEPROG`, Landlock returns `EACCES` and prevents shared `modindex` poisoning. |
| <a id="D-LGCI2"></a>`D-LGCI2` | **Isolate child `GOCACHE` and `GOCACHEPROG` at the `landlock-exec` boundary via `Policy.ChildEnv`, not in `ApplySandboxEnv`.** `BuildPolicy` computes `ChildEnv` (`GOCACHE=<scratch>/go-cache` and `GOCACHEPROG`), and `landlock.Exec` creates the private dir and merges `ChildEnv` right before `syscall.Exec`. | Designer (from filed request; owner may overturn), 2026-12-09 (`d5aa2486`) | Keeps outer un-Landlocked `go test` and `go test -c` on the shared host `GOCACHE` while isolating every Landlocked test binary uniformly across compiled and uncompiled paths in both `goaffected` and `shards`. |
| <a id="D-LGCI3"></a>`D-LGCI3` | **Ship a stdlib-only `tillr-gate gocache-overlay` `GOCACHEPROG` helper reading `--rw` then `--ro` and writing exclusively to `--rw`.** Register it in `tools/tillr-gate/main.go` and test `TestMain` dispatchers. | Designer (from filed request; owner may overturn), 2026-12-09 (`d5aa2486`) | Plain read-only `GOCACHE` breaks `modindex` on cache misses (`cache.PutBytes` returns `EACCES`), while an empty private `GOCACHE` cold-compiles stdlib (`10.48s` vs `1.46s` for `fmt`); a read-through `GOCACHEPROG` overlay preserves warm-cache speed with zero shared writes. |
| <a id="D-LGCI4"></a>`D-LGCI4` | **Lock non-poisoning and overlay behavior with unit and end-to-end Landlock regression tests in the same commit.** Cover policy `ReadOnly`, `gocache-overlay` protocol edge cases, and a post-Landlock `go list`/`go test` non-poisoning check in `sandbox_test.go`. | Designer (from filed request; owner may overturn), 2026-12-09 (`d5aa2486`) | Repository rule: every changed behavior ships with a regression test reproducing the defect in the same commit, plus `just format` and `just pack-sync`. |
