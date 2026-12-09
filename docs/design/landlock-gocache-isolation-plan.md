---
title: "Isolate GOCACHE under Landlock with a read-through overlay — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-09
planning-actions: none
depends-on:
  - landlock-gocache-isolation.md
summary: "Surveyed at commit abae9d588774: single-commit build slice (lgci1) moving shared GOCACHE to ReadOnly in Landlock policies, adding Policy.ChildEnv isolation in landlock-exec, implementing tillr-gate gocache-overlay (GOCACHEPROG), and adding unit plus end-to-end non-poisoning regression tests, with zero open-question waits."
---

# Isolate `GOCACHE` under Landlock with a read-through overlay — implementation plan

**Design:** [`landlock-gocache-isolation.md`](./landlock-gocache-isolation.md)
**Tree surveyed at:** `abae9d588774` (2026-12-09)

All decisions ([`D-LGCI1`](./landlock-gocache-isolation.md#D-LGCI1)–[`D-LGCI4`](./landlock-gocache-isolation.md#D-LGCI4)) are designer's decisions (synthesized from the filed request, Go `1.27.3` `modindex`/`cache` behavior, and settled Landlock rules in [`gate-test-caching.md`](./gate-test-caching.md)), which the owner may overturn. Task `lgci1` waits on zero open questions.

## Ground truth on HEAD (`abae9d588774`)

- **`tools/tillr-gate/internal/landlock/policy.go`:** `BuildPolicy` currently adds `opts.GoCacheDir` via `addRW(opts.GoCacheDir)`. `Policy` has `ReadWrite`, `ReadOnly`, `ReadDirOnly`, `AllowLoopbackTCP`, `EphemeralPortMin`, and `EphemeralPortMax` — no `ChildEnv`.
- **`tools/tillr-gate/internal/landlock/landlock_linux.go`:** `Exec` calls `Apply(p)` and then `syscall.Exec(bin, argv, os.Environ())` unchanged.
- **`tools/tillr-gate/shards/cached.go` and `tools/tillr-gate/goaffected/runner.go`:** Both pin `env["GOCACHE"]` to the shared host cache before `landlock.ApplySandboxEnv` so outer `go test` does not cold-compile stdlib, and both invoke `tillr-gate landlock-exec` (either via `go test -exec` or `go tool test2json ... landlock-exec`).
- **`tools/tillr-gate/main.go`, `shards/shards_test.go`, `goaffected/selection_test.go`:** All three dispatch `landlock.ExecFace` (`"landlock-exec"`). `TestMain` in both `shards_test.go` and `selection_test.go` acts as `tillr-gate` when `os.Executable()` is a test binary, so both must also dispatch `landlock.GoCacheOverlayFace`.
- **`tools/tillr-gate/internal/landlock/landlock_test.go`:** `TestLandlockABIVersionAndPolicyRoundTrip` currently asserts `len(got.ReadWrite) < 2` under `/tmp`, which relied on `GoCacheDir` being in `ReadWrite`.

## Map and traps

- **Atomic change:** Moving `GoCacheDir` from `ReadWrite` to `ReadOnly` must land in the same commit as `Policy.ChildEnv` isolation and `gocache-overlay` dispatch; otherwise `TestDeclaredAndLoopbackAndUnixSucceed` in `tools/tillr-gate/goaffected/sandbox_test.go` fails on `modindex` `cache.PutBytes` returning `EACCES`.
- **Keep outer `GOCACHE` untouched:** Do not redirect `GOCACHE` in `ApplySandboxEnv` — redirect only inside `landlock.Exec` via `Policy.ChildEnv` so outer `go test` keeps shared `GOCACHE`.
- **Protocol edge cases in `gocache-overlay`:**
  - When `req.BodySize == 0` on `put`, Go's `ProgCache` does **not** emit a base64 body line; only read the body line when `req.BodySize > 0`.
  - When reading `--ro`, check `info.Mode().IsRegular()` on `<ro>/<out[0:2]>/<hex(out)>-d` so directory entries from `DiskCache.PutExecutable` are treated as misses rather than returned as `DiskPath`.
  - Use atomic `os.CreateTemp` + `os.Rename` in `--rw` so concurrent `go` subprocesses inside one invocation never see partial cache files.
- **Formatting and pack mirror:** Because files under `tools/tillr-gate/` change, stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task lgci1: Enforce read-only shared `GOCACHE` under Landlock and add `gocache-overlay` `GOCACHEPROG` isolation

Implement the two-layer Landlock `GOCACHE` isolation described in [`landlock-gocache-isolation.md`](./landlock-gocache-isolation.md):

1. Add `tools/tillr-gate/internal/landlock/gocache_overlay.go` (`GoCacheOverlayFace = "gocache-overlay"`, `RunGoCacheOverlay`, `QuotedGoCacheOverlayCommand`) implementing Go's `GOCACHEPROG` JSON-lines protocol (`get`, `put`, `close`), reading `--rw` then `--ro` read-only and writing atomically to `--rw` only ([Section 2.3](./landlock-gocache-isolation.md#23-read-through-gocacheprog-overlay-d-lgci3), [`D-LGCI3`](./landlock-gocache-isolation.md#D-LGCI3)).
2. Update [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go) to move `opts.GoCacheDir` from `addRW` to `addRO`, add `Policy.ChildEnv`, and populate `ChildEnv["GOCACHE"]` and `ChildEnv["GOCACHEPROG"]` ([Section 2.1](./landlock-gocache-isolation.md#21-kernel-enforced-write-barrier-d-lgci1), [Section 2.2](./landlock-gocache-isolation.md#22-boundary-only-environment-isolation-d-lgci2), [`D-LGCI1`](./landlock-gocache-isolation.md#D-LGCI1), [`D-LGCI2`](./landlock-gocache-isolation.md#D-LGCI2)).
3. Update [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go) (`Exec`) to create the private `GOCACHE` directory and merge `p.ChildEnv` into `os.Environ()` cleanly before `syscall.Exec` ([Section 2.2](./landlock-gocache-isolation.md#22-boundary-only-environment-isolation-d-lgci2)).
4. Wire `gocache-overlay` dispatch in [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) (`TestMain`), and [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go) (`TestMain`).
5. Add and update unit and end-to-end non-poisoning tests in `tools/tillr-gate/internal/landlock/gocache_overlay_test.go`, [`tools/tillr-gate/internal/landlock/policy_test.go`](../../tools/tillr-gate/internal/landlock/policy_test.go), [`tools/tillr-gate/internal/landlock/landlock_test.go`](../../tools/tillr-gate/internal/landlock/landlock_test.go), and [`tools/tillr-gate/goaffected/sandbox_test.go`](../../tools/tillr-gate/goaffected/sandbox_test.go) ([Section 4](./landlock-gocache-isolation.md#4-regression-verification-d-lgci4), [`D-LGCI4`](./landlock-gocache-isolation.md#D-LGCI4)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **Creates:** `tools/tillr-gate/internal/landlock/gocache_overlay.go`, `tools/tillr-gate/internal/landlock/gocache_overlay_test.go`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s ./internal/landlock && go -C tools/tillr-gate test -timeout 120s ./goaffected -run '^(TestGoAffectedLandlockSandbox|TestLandlockPolicy|TestEdgesFileHonestAndEnvRead)' && go -C tools/tillr-gate test -timeout 120s ./shards -run '^(TestShardsLandlock|TestCached)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `landlock.BuildPolicy` places `opts.GoCacheDir` in `Policy.ReadOnly` (never `Policy.ReadWrite`) and populates `Policy.ChildEnv["GOCACHE"]` (`<scratch>/go-cache`) and `Policy.ChildEnv["GOCACHEPROG"]` (`<exe> gocache-overlay --ro <shared> --rw <scratch>/go-cache` when both shared cache and `ExePath` are set, else `""`); `landlock.Exec` creates the private directory and merges `ChildEnv` before `syscall.Exec` without changing outer `go test`'s `GOCACHE`.
  - **c2:** `tillr-gate gocache-overlay` implements Go's `GOCACHEPROG` `get`/`put`/`close` protocol, reads `--rw` then `--ro` without ever writing to `--ro` (treating directory `-d` entries in `--ro` as misses and handling `BodySize == 0`), and writes `put` entries atomically to `--rw` only; `main.go`, `shards_test.go`, and `selection_test.go` all dispatch `gocache-overlay`.
  - **c3:** Unit tests in `tools/tillr-gate/internal/landlock` and an end-to-end Landlock regression test in `tools/tillr-gate/goaffected/sandbox_test.go` verify that an `EACCES` `go list`/`go build` inside a Landlocked test binary writes zero `permission denied` entries to the shared `GOCACHE`, leaves subsequent un-Landlocked `go list`/`go test` runs green, and passes `just format`, `just pack-sync`, and the verification commands.
