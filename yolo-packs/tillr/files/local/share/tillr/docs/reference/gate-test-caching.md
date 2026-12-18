---
title: "Skip test work whose result is proved unchanged"
status: accepted
stage: CURRENT
updated: 2026-12-08
tags:
  - tillr
  - gate
  - drain
  - testing
  - caching
  - design
summary: "Measures Go test cache reuse across landing gates, base replays, and trunk proofs; audits Go 1.27.3's four test-cache soundness gaps against the multi-module Go tree; lays out four composable mechanisms (content-keyed result store bound to disabled-tests state, Linux Landlock read sandboxing, single-compile duration-targeted sharding with per-shard checkpointing, and leaf-package carving) alongside build-system trade-offs; and records all seven tasks gc1–gc7 built on main (82a8a26e, fd76cf16, ae8a995e, 17531fad, 61060373, 752e1de6, 16c01a4e, 320ae483)."
depends-on:
  - gate.md
  - gate-test-capacity.md
  - ../design/landing-principles.md
  - fast-gate-tillr-drain-options.md
  - trunk-proof-per-test-flaky-judgment.md
  - tillr-drain-package-decomposition.md
  - tillr-per-step-question-holds.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
vantage:
  status-chip: true
---

# Skip test work whose result is proved unchanged

> **Delivered copy.** This is `docs/reference/gate-test-caching.md` from this repository at commit `e244d681d4` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-caching.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

> **In short.** Across recorded landing gates in this repository, Go's test cache answered only `8.9%–10.1%` of selected package and shard runs (`0.0%` of `1,776` `tillr-drain/drain` shards) while leaving cross-module and child-process reads unverified. A shared content-keyed test result store — paired with kernel-enforced read sandboxing so undeclared inputs fail immediately instead of going stale, plus per-shard checkpointing across restarts — lets landing gates, replays, restarts, and trunk proofs skip any test unit whose inputs have not changed.

**Settled under the open-question gate:** [`OQ-GC1`](#OQ-GC1)–[`OQ-GC5`](#OQ-GC5) are recorded as designer decisions in [§7](#7-build-slices-and-decision-ledger) (the owner may overturn any row).

**Status:** Built on `HEAD` (`8eb161b8`, completion audit 2026-12-08). All seven build tasks in companion plan [`gate-test-caching-plan.md``gate-test-caching-plan.md` are built on `main`: `gc1` (`82a8a26e`), `gc2` (`fd76cf16`), `gc3` (`ae8a995e`), `gc4` (`17531fad`), `gc5` (`61060373`), `gc6` (`752e1de6`, `16c01a4e`), and `gc7` (`320ae483`), alongside same-item Go package verdict reuse in `d41e0ecc`. [`R-GC1`](#R-GC1) records the owner's 2026-11-25 governing bar verbatim, and [`D-GC1`](#D-GC1)–[`D-GC6`](#D-GC6) plus [`OQ-GC1`](#OQ-GC1)–[`OQ-GC5`](#OQ-GC5) in [§7](#7-build-slices-and-decision-ledger) are designer's decisions that the owner may overturn.

---

## 1. Owner direction and framing

The owner stated the governing bar for test skipping on 2026-11-25:

> `"if we know it's correct, we can be just as aggressive as possible."`

That ruling sets the boundary between settled authority and open design choices in this document. The owner has settled the goal — skip every test run whose outcome is proved unchanged, across gates, replays, restarts, and worktrees — and the condition under which aggressive skipping is welcome: proof that the skipped run would produce the same verdict, rather than heuristics that silently go stale.

Everything else in how this document slices the problem is a designer or operator framing that the owner may override:

- **Decomposing the design into four composable mechanisms ([§4](#4-options-correctness-arguments-and-build-system-trade-offs)) rather than one monolithic rewrite** is a designer framing; the owner may pick one, combine several, or replace the decomposition.
- **Keeping Go's toolchain rather than migrating the repository's Go modules (`16` modules on `HEAD`) to Bazel, Buck2, Pants, or Nix ([§4.5](#45-build-system-replacement-and-dynamic-test-selection-tools))** is a designer's decision grounded in repository measurements and primary-source verification that the owner may overturn ([`OQ-GC2`](#OQ-GC2), Option A).
- **Storing shared test verdicts in the repository's common Git directory alongside existing check-result memory** and **enforcing input declarations with Linux Landlock** are designer's decisions settled under the open-question gate that the owner may overturn ([`OQ-GC1`](#OQ-GC1), [`OQ-GC2`](#OQ-GC2), [`OQ-GC3`](#OQ-GC3), Option A).

On `HEAD` (`8eb161b8`), all seven build slices of this design (Tasks `gc1`–`gc7`) are built on `main`:

1. **Whole-check tree memory and evidence registry ([`tools/tillr-gate/memory.go`](../../tillr-gate/memory.go), [`tools/tillr-gate/evidence.go`](../../tillr-gate/evidence.go)).** Tree-scoped checks store pass and fail records under `<git-common-dir>/tillr-gate/evidence/` keyed by check declaration, declared `reads` file digests, tool versions, and needed refs ([`D-GR8`](gate.md#D-GR8)). Change-scoped `go-affected` still sets `"remember": false` in [`tools/gate/checks/go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json), and heavy `go-test-*` checks declare coarse module-wide `reads` (for example, [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json) lists sibling Go modules plus `config/tillr/`, `tools/gate/disabled-tests.json`, and `yolo-packs/tillr/`), so package- and shard-level reuse is carried by the shared test-verdict store below.
2. **Declared cross-module edge digests ([`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json)) and uniform `shards --cache` across all `16` Go module checks.** [`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected) and [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) (`--cache`) hash declared `reads` and `builds` closures into `TILLR_GATE_EDGE_INPUTS`, which `edge_inputs_test.go` files read via `os.Getenv` so Go's own test cache sees changes ([`D-GR40`](gate.md#D-GR40), [`D-GR49`](gate.md#D-GR49)). Task `gc1` (`82a8a26e`) closed the audited edge omissions and added `TILLR_GATE_EDGE_INPUTS` reader parity and intra-`tools/` child-`go` build checks to `repo-gate go-edges` ([`tools/gate/go_edges.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go_edges.go)), and Task `gc2` (`fd76cf16`) moved the remaining `go-test-*.json` module checks onto `tillr-gate . shards <module> -k 6 --cache --timeout 0` with `disabled-tests.json` `-skip` and cache-hit telemetry.
3. **Hardened `v2` package-verdict digests and same-item reuse ([`tools/tillr-gate/goaffected/verdicts.go`](../../tillr-gate/goaffected/verdicts.go), [`tools/tillr-gate/internal/userenv/userenv.go`](../../tillr-gate/internal/userenv/userenv.go)).** Task `gc3` (`ae8a995e`) upgraded `ComputePackageVerdictDigest` to `v2` (hashing `GOVERSION`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOFLAGS`, `GOEXPERIMENT`, resolved intra-repo symlinks while failing closed on broken/escaping symlinks, and per-package `disabled:<names>` from [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) under [`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)) and unified user-space child-environment scrubbing across `goaffected` and `shards`. Same-item reuse via `TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT` is wired through [`tools/tillr-loop/loop/loop.go`](../../tillr-loop/loop/loop.go) and [`tools/tillr-gate/change_gate.go`](../../tillr-gate/change_gate.go) (`d41e0ecc`).
4. **Linux Landlock read-and-network boundary ([`tools/tillr-gate/internal/landlock`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/internal/landlock)).** Task `gc4` (`17531fad`) added `tillr-gate landlock-exec` and `--landlock` / `TILLR_GATE_LANDLOCK=1` wiring in `goaffected` and `shards`, enforcing per-invocation filesystem and ABI v4+ TCP allowlists derived from `go-test-edges.json` and gating shared-verdict writes via `ShouldWriteSharedVerdicts`.
5. **Shared content-keyed test verdict store across gates, proofs, and replays ([`tools/tillr-gate/internal/testverdicts/store.go`](../../tillr-gate/internal/testverdicts/store.go), [`tools/tillr-drain/internal/contradictions/contradictions.go`](../../tillr-drain/internal/contradictions/contradictions.go)).** Task `gc5` (`61060373`) enabled lock-free atomic pass verdicts under `<git-common-dir>/tillr-gate/test-verdicts/` with `--shared-verdicts --landlock` wired across [`tools/gate/checks/go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json) and all `16` `tools/gate/checks/go-test-*.json` module checks (and `--shared-verdicts` with `TILLR_GATE_SHARED_VERDICTS=1` and `TILLR_GATE_LANDLOCK=1` in [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tillr-drain/internal/gatespans/replay_go_affected.go)), plus contradiction outbox disabling and `tillr-gate forget` tombstone propagation ([`tools/tillr-gate/evidence.go`](../../tillr-gate/evidence.go)).
6. **Single-compile duration-targeted shards with immediate per-shard checkpointing ([`tools/tillr-gate/shards/cached.go`](../../tillr-gate/shards/cached.go), [`tools/tillr-gate/goaffected/runner.go`](../../tillr-gate/goaffected/runner.go)).** Task `gc6` (`752e1de6`, `16c01a4e`) added binary-digest verdict keying (`go test -c -trimpath`), duration-targeted shard bucketing (`~20–30 s` from `tools/go-test-durations.json`), and immediate per-shard pass checkpointing across `shards` and `go-affected`.
7. **Loop-free leaf subpackage carving and import/build isolation.** Task `gc7` (`320ae483`) carved leaf helper packages out of `tools/tillr-view` (`internal/frontmatter`, `internal/heavymissgit`, `internal/roadmaporder`) and `tools/tillr-drain` (`internal/briefending`) and enforced parent import and child-build isolation in [`tools/tillr-view/architecture_test.go`](../../tillr-view/architecture_test.go) and [`tools/tillr-drain/architecture_test.go`](../../tillr-drain/architecture_test.go).

Earlier on 2026-11-25, [`D-GR53`](gate.md#D-GR53) and [`D-GR54`](gate.md#D-GR54) moved `github.com/mschulkind-oss/tillr-drain/drain` out of pre-merge `go-affected` into the after-merge `go-test-tillr-drain` proof (settled in [`OQ-DFG1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/fast-gate-tillr-drain-options.md#OQ-DFG1)) after `drain` accounted for `83.0%–99.99%` of >20-minute landing gates, while [`D-GR55`](gate.md#D-GR55) ([`OQ-GR5`](gate.md#OQ-GR5)) kept `lane_base: "tip"` and [`OQ-GR4`](gate.md#OQ-GR4) / [`OQ-GR6`](gate.md#OQ-GR6) moved gate-adapter suites pre-merge on gate-fenced changes ([`I3`](gate.md#I3)). On 2026-11-28, [`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1) further ruled that any test failing on trunk proof is disabled immediately in [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) without rerunning, withdrawing [`OQ-TPF4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF4) and deferring cross-commit pass carryover here to [`OQ-GC1`](#OQ-GC1). Deferring `drain` relieved pre-merge latency without reducing total test work: rolling trunk proofs, cancelled proofs on superseded tips, restarted gates, and base or culprit replays still re-execute unchanged Go tests.

---

## 2. Recorded cache hits and test runs today

At snapshot `seq <= 44,215` (`2026-11-25T22:00:28Z`) in `/workspace/.tillr/state.db` and the live loop and rolling directories, recorded Go test cache reuse splits sharply across the three gate contexts.

| Context | Recorded scope | Answered from cache | Ran (uncached) | Unclassified in logs | Why |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Landing gate** (`go-affected` check level) | `285` gate records across `211` `gate.timing.jsonl` files | `0` (`0.0%` reused; `44` `not-run` when out of scope) | `167` (`220,491.2 s` total wall; median `1,393.9 s`, p90 `2,855.5 s`, max `4,357.2 s`) | `74` early records before check breakdown | `go-affected.json` sets `"remember": false` |
| **Landing gate** (unsharded packages in `go-affected`) | `1,389` package runs across `170` `*go-affected*.log` files | `233` definite (`16.8%`) to `300` ceiling (`21.6%`) | `1,089` definite (`78.4%`: `1,081` pass + `8` fail) to `1,156` (`83.2%`) | `67` sub-`5 ms` `(0.00s)` passes | Distinct lane worktree paths and fresh file mtimes miss Go's cache whenever a test opens an in-module file |
| **Landing gate** (sharded packages in `go-affected`) | `4,206` shard runs across `521` package selections (`170` logs) | `267` shards (`6.3%`); `0 / 1,776` (`0.0%`) in `tillr-drain/drain`; all shards cached in `2 / 521` (`0.4%`) packages | `3,939` shards (`93.7%`: `3,874` pass + `65` fail) | `0` (sharded binaries exceed `5 ms` when uncached) | Large packages open fixtures and temp git repos inside per-lane worktrees |
| **Base replay** (candidate acquittal on `base_sha`) | `47` `drain.base-replay-ended` events (`36` naming `go-affected`; `1,423.7 s` wall, median `24.7 s`) | `0` recorded (`0%` by construction on named-test replays) | Not broken out per package/shard | All `47` ended `"unknown"` before `replayGoCheck` landed; non-red replay stdout is discarded | `runNamedGoTestsInReplay` passes `-count=1`; fallback `go_affected.py` runs in a fresh `.replay/<sha>-*` worktree |
| **Trunk proof** (whole-check memory in `drain.heavy-progress`) | `194` `go-test-*` module check evaluations across `24` started / `23` ended proofs (`6` green, `9` red, `8` cancelled) | `85` (`43.8%` answered without entering `running`, via `.git/tillr-gate/results/` or sub-poll completion) | `109` (`56.2%`: `97` pass, `9` fail, `3` error) | — | Whole-check memory reuses untouched leaf modules; wide `reads` invalidate core modules |
| **Trunk proof** (`6` unsharded `go test ./...` checks) | `222` package lines in `.rolling/logs/<sha>/0*-go-test-*.log` | `149` (`67.1%`, led by `126 / 163` in `go-test-tillr`) | `73` (`32.9%`: `71` pass + `2` fail; `18 / 19` ran in `go-test-tillr-watch`) | `0` | `Rolling` reuses one path (`.rolling/worktree`), so pure in-memory leaf packages hit Go's cache |
| **Trunk proof** (`8` sharded `go-test-shards.py --cache` checks) | `144` module log files (`25` full proofs + `14` culprit-replay dirs in `.rolling/logs/`) | Not emitted to stdout | `22` failing shards across `22` failing module runs | `122` passing module runs (`121` proof + `1` culprit replay) | `go-test-*.json` omits `TILLR_GO_SHARDS_EVIDENCE_OUT`; stdout prints test-event counts that replay identically on cache hits |

### How each figure was measured and why two blind spots existed

Two telemetry omissions explained the unclassified cells in the `2026-11-25` snapshot above (captured at `0e57a73d96ea` just before `go_affected.py` and `go-test-shards.py` were ported to Go in [`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected) and [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards)) and were **closed on `main` in `fd76cf16` (Task `gc2`)**:

1. **Before `fd76cf16`, `go-affected` did not feed per-package/per-shard cache counts into `gate.timing.jsonl`.** [`tools/tillr-gate/run.go`](../../tillr-gate/run.go), [`tools/tillr-gate/goevidence.go`](../../tillr-gate/goevidence.go), and `RecordGateTiming` / `ReadGateTimingChecks` in [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tillr-drain/internal/gatespans/gate_timing.go) now carry per-package and per-shard cached counts from `go-affected` evidence into `gate.timing.jsonl`. In the historical `2026-11-25` logs (`change-logs/*-go-affected.log`), only progress lines (`go-affected: pass <pkg> (<elapsed:.2f>s)`) were recorded. In Go 1.27.3 (`cmd/go/internal/test/test.go` and `cmd/internal/test2json/test2json.go`), a cached `go test -json` run replays buffered `--- PASS: TestX (D.DDs)` lines in memory and closes `test2json.Converter` in under `1 ms`, emitting package `Elapsed: 0` (`(0.00s)`). When the replayed top-level test lines inside an unsharded package sum to `>= 0.01s` while the enclosing package line prints `(0.00s)`, the run is **provably** a Go test cache hit (`233` packages). When both test lines and package line print `(0.00s)` (`67` packages), a sub-`5 ms` pure-in-memory binary execution (`3–4 ms` observed on Linux) could not be separated from a cache hit without `--evidence-out`. Combined across all `5,595` package and shard invocations (`1,389 + 4,206`), `500–567` (`8.9%–10.1%`) hit Go's cache and `5,028–5,095` (`89.9%–91.1%`) executed.
2. **Before `fd76cf16`, `go-test-*.json` shard summaries omitted cache-hit counts.** [`tools/tillr-gate/shards/cached.go`](../../tillr-gate/shards/cached.go) (`RunCachedGroup` / `ClassifyGroupCache`) now prints explicit package (`hit`, `partial`, `miss`) and per-package shard cache counts in its summary output and honors `TILLR_GO_SHARDS_EVIDENCE_OUT` when set, whereas in the historical `2026-11-25` `.rolling/logs/` files, `go test -json` replayed per-test `"Action": "pass"` events from Go's cached output buffer so the summary line (`<N> tests passed, 6 shards per package`) looked identical on cache hits and uncached runs.

Every figure in the table above comes from the following read-only inspection script run against `/workspace/.tillr`:

```sh
python3 - <<'PY'
import glob, json, os, re, sqlite3
from collections import Counter, defaultdict

con = sqlite3.connect("file:/workspace/.tillr/state.db?mode=ro", uri=True)
max_seq = 44215  # frozen snapshot at 2026-11-25T22:00:28Z

# 1. Landing gate: gate.timing.jsonl + change-logs/*go-affected*.log
timing_files = sorted(glob.glob("/workspace/.tillr/loop/*/gate.timing.jsonl"))
timing_rows = [json.loads(l) for tf in timing_files for l in open(tf) if l.strip()]
exec_counts = Counter(r.get("checks", {}).get("go-affected", {}).get("execution", "missing") for r in timing_rows)
walls = sorted(r["checks"]["go-affected"]["wall_ms"] for r in timing_rows
               if r.get("checks", {}).get("go-affected", {}).get("execution") == "ran"
               and r["checks"]["go-affected"].get("wall_ms") is not None)
print("gate.timing.jsonl:", len(timing_files), len(timing_rows), dict(exec_counts),
      "sum_s=", round(sum(walls) / 1000, 1), "p50_ms=", walls[len(walls) // 2], "p90_ms=", walls[int(len(walls) * 0.9)])

ga_logs = sorted(glob.glob("/workspace/.tillr/loop/*/change-logs/*go-affected*.log"))
prog_re = re.compile(r"^go-affected: (pass|fail|skip) (\S+?)(?: ([^(]\S*))?(?: \(([\d.]+)s\))?$")
unsharded, sharded_shards, sharded_pkgs, drain_shards = Counter(), Counter(), Counter(), Counter()
for lf in ga_logs:
    pkg_evs, pkg_test_sum = defaultdict(list), Counter()
    for ln in open(lf, errors="replace"):
        m = prog_re.match(ln.rstrip("\n"))
        if not m:
            continue
        act, pkg, test, dur = m.group(1), m.group(2), m.group(3), float(m.group(4) or 0.0)
        if test:
            if "/" not in test:
                pkg_test_sum[pkg] += dur
        else:
            pkg_evs[pkg].append((act, dur))
    for pkg, evs in pkg_evs.items():
        if len(evs) == 1:
            act, dur = evs[0]
            key = ("ran_fail" if act == "fail" else
                   "definite_cached" if dur == 0.0 and pkg_test_sum[pkg] >= 0.01 else
                   "ambig_0.00s" if dur == 0.0 else "ran_pass")
            unsharded[key] += 1
        else:
            z = sum(1 for a, d in evs if a == "pass" and d == 0.0)
            nz = sum(1 for a, d in evs if a == "pass" and d > 0.0)
            fl = sum(1 for a, d in evs if a == "fail")
            sharded_shards["cached_0.00s"] += z
            sharded_shards["ran_pass"] += nz
            sharded_shards["ran_fail"] += fl
            if pkg == "github.com/mschulkind-oss/tillr-drain/drain":
                drain_shards["cached_0.00s"] += z
                drain_shards["ran"] += nz + fl
            sharded_pkgs["all_cached" if z == len(evs) else "partial_cached" if z else "none_cached"] += 1
print("go-affected logs:", len(ga_logs), dict(unsharded), dict(sharded_pkgs), dict(sharded_shards), dict(drain_shards))

# 2. Base replay: drain.base-replay-ended
br = [json.loads(p) for (p,) in con.execute(
    "SELECT payload FROM events WHERE kind='drain.base-replay-ended' AND seq<=?", (max_seq,))]
br_el = sorted(r["elapsed_ms"] for r in br)
print("base-replay:", len(br), Counter(r["outcome"] for r in br),
      Counter(c for r in br for c in r.get("checks", [])),
      "p50_ms=", br_el[len(br_el) // 2], "sum_s=", round(sum(br_el) / 1000, 1))

# 3. Trunk proof: drain.heavy-progress + .rolling/logs/*
hp = [json.loads(p) for (p,) in con.execute(
    "SELECT payload FROM events WHERE kind='drain.heavy-progress' AND seq<=?", (max_seq,))]
by_tip_check = defaultdict(list)
for r in hp:
    cid = r.get("check_id", "")
    if r.get("phase") == "progress" and cid.startswith("go-test-") and cid != "go-test-shards-test":
        by_tip_check[(r.get("tip_sha"), cid)].append(r.get("outcome"))
print("heavy-progress:", Counter(r.get("phase") for r in hp),
      Counter(r.get("outcome") for r in hp if r.get("phase") == "ended"),
      Counter(([o for o in outs if o != "running"][-1], "running" in outs)
              for outs in by_tip_check.values() if any(o != "running" for o in outs)))

unsharded_roll, sharded_roll = Counter(), Counter()
for d in sorted(glob.glob("/workspace/.tillr/lanes/.rolling/logs/*")):
    files = os.listdir(d)
    bucket = "full_proof" if len(files) > 3 else "culprit_replay"
    for fn in files:
        if not re.match(r"^\d+-go-test-(?!shards-test)", fn):
            continue
        txt = open(os.path.join(d, fn), errors="replace").read()
        for ln in txt.splitlines():
            if ln.startswith("ok  \t"):
                unsharded_roll[(bucket, "pkg_cached" if "(cached)" in ln else "pkg_ran")] += 1
            elif ln.startswith("FAIL\t"):
                (sharded_roll if "go-test-shards:" in txt else unsharded_roll)[(bucket, "pkg_fail")] += 1
            elif ln.startswith("go-test-shards: tools/"):
                sharded_roll[(bucket, "module_pass_unclassified")] += 1
            elif re.match(r"^go-test-shards: \S+ shard \d+ failed", ln):
                sharded_roll[(bucket, "shard_fail")] += 1
print("rolling logs:", dict(unsharded_roll), dict(sharded_roll))
PY
```

---

## 3. Soundness gaps in Go's test cache and this tree's exposure

In Go 1.27.3 (`$GOROOT/src/cmd/go/internal/test/test.go`, functions `tryCacheWithID`, `computeTestInputsID`, `hashOpen`, `hashStat`, and `saveOutput`), `go test` caches passing runs in two stages:

1. `testID` hashes the compiled test binary's `BuildActionID` (or `BuildContentID`) together with cacheable test command-line flags (`-run`, `-parallel`, `-short`, `-timeout`). Looking up `testID` returns the previous run's `testlog.txt`, written via hooks in Go's `os` package (`internal/testlog`) whenever the test process called `os.Getenv`, `os.Chdir`, `os.Stat`, or `os.OpenFile`.
2. `computeTestInputsID` replays `testlog.txt` against the current host environment and filesystem to compute `testInputsID`, and `tryCacheWithID` looks up `(testID, testInputsID)`.

All four known gaps of that protocol appear in this repository's measurements or test suites today:

| Gap in Go's test cache | Exposed in this tree today? | Direction of exposure today | Concrete specimen in `tools/` |
| :--- | :--- | :--- | :--- |
| **1. Inputs keyed by path, size, and mtime + `2 s` cutoff** | **Yes** (miss direction on every cross-worktree and fresh-checkout gate; unhit today on same-stat stale content) | Forces cache misses across `item-*`, `.replay/*`, and `.rolling/worktree`, and drops cache writes within `2 s` of checkout | `loadTestContext` in [`tools/gate/change_checks_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/change_checks_test.go); `14` `testdata/` directories across `tools/`; `detachedWorktreeAt` in [`tools/tillr-drain/drain/steps.go`](../../tillr-drain/drain/steps.go) |
| **2. Files outside `a.Package.Root`** | **Yes** (`52` packages declare edges in `go-test-edges.json` on `8eb161b8`, enforced under Landlock) | Stale green cache hits (and missed `go-affected` selection) when repo-root or sibling files change without edge enforcement | `TestRepositoryEnablesRollAndPushAndExplainsTheInstall` and `TestShardedModulesMatchTheGate` in [`tools/tillr-roll/roll/roll_test.go`](../../tillr-roll/roll/roll_test.go); `TestVerdictFlowAndBuildNames` in [`tools/tillr-loop/loop/loop_test.go`](../../tillr-loop/loop/loop_test.go) |
| **3. Child-process reads (plus `os.Environ()`)** | **Yes** (`484` `*_test.go` files call `exec.Command*` and `226` call `os.Environ()` on `8eb161b8`) | Stale green cache hits even inside a single Go module when a child `go build`, `git`, or `sh` reads unimported files | `newHookFixture` in [`tools/tillr/gitidentity/precommit_test.go`](../../tillr/gitidentity/precommit_test.go) (`go build ./cmd/pre-commit-hook`); `buildDrainBinary` in [`tools/tillr-drain/keep/keep_test.go`](../../tillr-drain/keep/keep_test.go) |
| **4. Network and wall-clock time** | **Network: loopback/Unix sockets plus three Landlock `EACCES` probes to `192.0.2.1:80`** (`0` live external hosts). **Time: yes** (`330` test files call `time.Now()`, `25` format/truncate calendar dates) | Cached passes never re-evaluate `time.Now()` or ephemeral port collisions | [`tools/tillr-view/sync_residue_test.go`](../../tillr-view/sync_residue_test.go), [`tools/tillr-run/run/seat_record_test.go`](../../tillr-run/run/seat_record_test.go) (`time.Now()`); `35` `httptest` and `6` `net.Listen*` test files |

### 3.1 Inputs keyed by path, size, and mtime, plus the two-second cutoff

**Exposure today: yes on cache invalidation across worktrees and fresh checkouts; latent (not triggered today) on same-stat content edits.**

Even though `tillr-gate go-affected` and `go-test-*.json` pass `GOFLAGS=-trimpath` so test binaries compile to the same `BuildActionID` across worktrees, `computeTestInputsID` initializes `pwd := a.Package.Dir` (the real worktree directory) and resolves every relative `stat` or `open` in `testlog.txt` with `filepath.Join(pwd, name)` before writing `fmt.Fprintf(h, "open %s %x\n", name, fh)`. That hashes **both** the absolute worktree path (`/workspace/.tillr/lanes/<item-id>/worktree/...` versus another item directory, `.replay/<sha>-*`, or `.rolling/worktree`) **and** `hashWriteStat` (`Size()`, `Mode()`, `ModTime()`, `IsDir()`). Every package reading any file inside its own module — including the `14` `testdata/` directories under `tools/` and source/config readers such as `loadTestContext` in [`tools/gate/change_checks_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/change_checks_test.go) — therefore misses Go's test cache whenever a second worktree runs the exact same commit tree.

Furthermore, `hashOpen` rejects any regular file with `time.Since(info.ModTime()) < modTimeCutoff` (`const modTimeCutoff = 2 * time.Second`, returning `errFileTooNew`), causing `saveOutput` to discard the cache write altogether. Whenever `detachedWorktreeAt` ([`tools/tillr-drain/drain/steps.go`](../../tillr-drain/drain/steps.go)) checks out a fresh replay or rolling worktree and launches a fast test within two seconds, Go refuses to save the result.

In the opposite (unsound) direction — mutating a file in place while preserving exact byte length and nanosecond `ModTime()` — this tree is not triggered today: `rg -n 'os\.Chtimes' tools/` matches `1` production mirror copy ([`tools/tillr/packmirror/packmirror.go`](../../tillr/packmirror/packmirror.go)) and `8` test files (`lanes_test.go`, `auth_test.go`, `heavy_recovery_test.go`, `alarm_why_test.go`, `repo_gate_launcher_test.go`, `launcher_shared_cache_test.go`, `wait_stale_build_test.go`, `tmp_sweep_test.go`), all touching generated mirror outputs or private `t.TempDir()` fixtures rather than tracked test inputs.

```sh
# Prove both the <2 s cutoff and cross-worktree path miss on an in-module reader (`tools/gate`):
python3 - <<'PY'
import os, shutil, subprocess, tempfile, time
with tempfile.TemporaryDirectory() as tmp:
    gc = os.path.join(tmp, "gocache")
    wt1, wt2 = os.path.join(tmp, "wt1"), os.path.join(tmp, "wt2")
    shutil.copytree("tools/tillr", os.path.join(tmp, "tillr"))
    shutil.copytree("tools/gate", wt1)
    shutil.copytree("tools/gate", wt2)
    env = {**os.environ, "GOCACHE": gc, "CGO_ENABLED": "0", "GOFLAGS": "-trimpath", "GODEBUG": "gocachetest=1"}
    r0 = subprocess.run(["go", "test", "-run", "^TestCommitIdentityPolicyForEachRole$", "."], cwd=wt1, env=env, capture_output=True, text=True)
    print("fresh (<2s):", [l for l in r0.stderr.splitlines() if "too new" in l or "do not save" in l])
    time.sleep(2.1)
    r1 = subprocess.run(["go", "test", "-run", "^TestCommitIdentityPolicyForEachRole$", "."], cwd=wt1, env=env, capture_output=True, text=True)
    r2 = subprocess.run(["go", "test", "-run", "^TestCommitIdentityPolicyForEachRole$", "."], cwd=wt2, env=env, capture_output=True, text=True)
    print("wt1 (>2s) stdout:", r1.stdout.strip())
    print("wt2 (same bytes, different path) stdout:", r2.stdout.strip())
PY
```

### 3.2 Files outside the package's module

**Exposure today: yes.**

Because this repository has `16` standalone `go.mod` files under `tools/` and no `go.work`, `a.Package.Root` for each module package equals that single module's directory (for example, `.../tools/tillr-roll`). In `computeTestInputsID`, any `stat` or `open` where `search.InDir(name, a.Package.Root) == ""` hits `break` (`// Do not recheck files outside the module, GOPATH, or GOROOT root.`).

[`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json) now mitigates `52` packages via `TILLR_GATE_EDGE_INPUTS`, and `82a8a26e` (`gc1`) plus `fd76cf16` (`gc2`) closed the three concrete exposures audited at `8606fa8ea9ab` below (`tillr-roll/roll`, `tillr-loop/loop`, and `go-test-tillr.json`) while extending [`tools/gate/go_edges.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go_edges.go) to enforce `TILLR_GATE_EDGE_INPUTS` readers. The underlying structural gap in Go's test cache remains live whenever a newly written test opens a file outside its module without declaring it in `go-test-edges.json` (addressed by kernel read enforcement in [`OQ-GC1`](#OQ-GC1)):

1. **`github.com/mschulkind-oss/tillr-roll/roll` ([`tools/tillr-roll/roll/roll_test.go`](../../tillr-roll/roll/roll_test.go))** *(declared in `82a8a26e` and sharded in `fd76cf16`)*: `TestRepositoryEnablesRollAndPushAndExplainsTheInstall` opens `.tillr.toml` and `docs/guide.md` via `repoRootForRollTest`, and `TestShardedModulesMatchTheGate` globs and reads `tools/gate/checks/go-test-*.json`. Before `gc1`/`gc2`, editing `.tillr.toml`, `docs/guide.md`, or another `tools/gate/checks/go-test-*.json` file neither invalidated Go's test cache for `tillr-roll/roll` nor selected it in `tillr-gate go-affected`.
2. **`github.com/mschulkind-oss/tillr-loop/loop` ([`tools/tillr-loop/loop/loop_test.go`](../../tillr-loop/loop/loop_test.go))** *(declared in `82a8a26e` and sharded in `fd76cf16`)*: `TestVerdictFlowAndBuildNames` reads `yolo-packs/tillr/programs/tillr-item/run` via `repoRoot(t)`, and `TestGatePlansAgainstCandidateDeclarations` and `TestSelfCheckAndMissingJudge` call `t.Chdir(repoRoot(t))` to inspect `tools/gate/` and `tools/tillr-gate/`.
3. **[`tools/gate/checks/go-test-tillr.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr.json)** *(moved onto `tillr-gate . shards --cache` in `fd76cf16`)*: previously ran bare `go test -parallel 1 -timeout 0 ./...` without `TILLR_GATE_EDGE_INPUTS` or `disabled-tests.json` `-skip` despite `tillr/{definition,store,watch}` declaring cross-module `reads`.

```sh
# Reproduce on HEAD: `tillr-roll/roll` reads `.tillr.toml` outside `tools/tillr-roll` and still caches with an unchanged input ID:
tmp_gc="$(mktemp -d)"
GOCACHE="$tmp_gc" CGO_ENABLED=0 GOFLAGS=-trimpath GODEBUG=gocachetest=1 \
  go -C tools/tillr-roll test -run '^TestRepositoryEnablesRollAndPushAndExplainsTheInstall$' ./roll
GOCACHE="$tmp_gc" CGO_ENABLED=0 GOFLAGS=-trimpath GODEBUG=gocachetest=1 \
  go -C tools/tillr-roll test -run '^TestRepositoryEnablesRollAndPushAndExplainsTheInstall$' ./roll
rm -rf "$tmp_gc"
```

### 3.3 Anything a child process reads (and raw process environments)

**Exposure today: yes — including inside a single Go module.**

Go's `internal/testlog` hooks run only inside the parent test binary's Go runtime. When a test spawns a child process (`exec.Command` or `exec.CommandContext` appears in `484` `*_test.go` files on `8eb161b8`), `-test.testlogfile` is not inherited and non-Go children (`git`, `sh`, `just`) could not write to it anyway. Likewise, `os.Environ()` (`226` `*_test.go` files) reads `syscall.Environ()` directly without calling `testlog.Getenv`, so environment variables inspected via `os.Environ()` or inherited by child processes are invisible to `computeTestInputsID`.

Three tests audited at `8606fa8ea9ab` demonstrate how this gap affects both intra-module and cross-module child builds (each was declared in `go-test-edges.json` and covered by static intra-`tools/` child-`go` build checks in `82a8a26e` (`gc1`), while non-Go child processes such as `git`, `sh`, and `just` plus `os.Environ()` reads remain invisible to Go's `testlog` without kernel enforcement under [`OQ-GC1`](#OQ-GC1)):

1. **`newHookFixture` in [`tools/tillr/gitidentity/precommit_test.go`](../../tillr/gitidentity/precommit_test.go)** (`github.com/mschulkind-oss/tillr/gitidentity`, declared in `82a8a26e`): `gitidentity` does not import `./cmd/pre-commit-hook`, yet `newHookFixture` runs `exec.Command("go", "build", "-o", binPath, "./cmd/pre-commit-hook")`. Without `go-test-edges.json`, editing `tools/tillr/cmd/pre-commit-hook/main.go` left `gitidentity`'s test binary and `testlog.txt` byte-for-byte unchanged, so `go test ./gitidentity` returned `(cached)` against stale hook code.
2. **`buildDrainBinary` in [`tools/tillr-drain/keep/keep_test.go`](../../tillr-drain/keep/keep_test.go)** (`github.com/mschulkind-oss/tillr-drain/keep`, declared in `82a8a26e`): `keep` does not import root `github.com/mschulkind-oss/tillr-drain`, yet `buildDrainBinary` runs `exec.Command("go", "build", "-o", bin, ".")` in `tools/tillr-drain`. Without `go-test-edges.json`, editing `tools/tillr-drain/main.go` or any sibling module imported by `tillr-drain` but not `keep` left `keep`'s Go test cache entry valid.
3. **`TestHookDispatchMatchesDrainFlagCases` in [`tools/tillr-loop/loop/loop_test.go`](../../tillr-loop/loop/loop_test.go)** *(declared in `82a8a26e`)*: runs `exec.Command("go", "test", "./drain", "-run", "^TestTillrLoopDefinitionHookFlagParity$")` inside `tools/tillr-drain`, completely invisible to `tillr-loop/loop`'s `testlog.txt`.

```sh
# Inspect intra-module and cross-module child builds in packages outside go-test-edges.json:
rg -n 'exec\.Command\("go", "(build|test)"' \
  tools/tillr/gitidentity/precommit_test.go \
  tools/tillr-drain/keep/keep_test.go \
  tools/tillr-loop/loop/loop_test.go
```

### 3.4 Network and wall-clock time

**Exposure today: network is confined to loopback, local Unix sockets, and three Landlock `EACCES` denial probes; wall-clock `time.Now()` is exposed across `330` test files.**

- **Network:** Scanning all `2,173` `*_test.go` files under `tools/` finds `35` files starting `httptest.NewServer` or `NewUnstartedServer` on `127.0.0.1:0` and `6` files calling `net.Listen*` on `127.0.0.1:0` or temporary Unix domain sockets (such as [`tools/tillr/notify/notify_test.go`](../../tillr/notify/notify_test.go) and [`tools/tillr-view/launcher_observatory_test.go`](../../tillr-view/launcher_observatory_test.go)). Checking literal dial and HTTP targets (`rg -n '\b(http\.(Get|Post|Head)|net\.Dial\w*)\s*\(\s*"[^"]+"' tools/ -g '*_test.go'`) returns local Unix sockets (`tools/tillr/notify/notify_test.go`, `tools/tillr-gate/internal/landlock/landlock_test.go`, `tools/tillr-gate/goaffected/sandbox_test.go`), loopback `http://` URLs constructed from local test listeners in [`tools/tillr-view/restart_serving_internal_test.go`](../../tillr-view/restart_serving_internal_test.go), and three non-loopback TCP dials to RFC 5737 TEST-NET-1 `192.0.2.1:80` that assert Landlock `EACCES` denial ([`tools/tillr-gate/shards/cached_test.go`](../../tillr-gate/shards/cached_test.go), [`tools/tillr-gate/internal/landlock/landlock_test.go`](../../tillr-gate/internal/landlock/landlock_test.go), [`tools/tillr-gate/goaffected/sandbox_test.go`](../../tillr-gate/goaffected/sandbox_test.go)) — zero live external internet hosts.
- **Wall-clock time:** `rg -l '\btime\.Now\s*\(' tools/ -g '*_test.go' | wc -l` counts `330` test files calling `time.Now()`, including `25` files formatting or truncating calendar dates (`rg -l 'time\.Now\(\)\.(UTC\(\)\.)?(Format|Year|Month|Day|Truncate)' tools/ -g '*_test.go'`, such as [`tools/tillr-view/sync_residue_test.go`](../../tillr-view/sync_residue_test.go) and [`tools/tillr-run/run/seat_record_test.go`](../../tillr-run/run/seat_record_test.go)). Go's test cache hashes no clock reading, so any test that only fails across a calendar boundary or embedded timestamp stays green when cached.

---

## 4. Options, correctness arguments, and build-system trade-offs

The four mechanisms below attack orthogonal failure modes:

- **Option 1** makes cache keys **worktree- and mtime-independent** across gates, replays, restarts, and rolling proofs.
- **Option 2** makes the input key **sound by construction**, turning undeclared file or child-process reads into immediate test failures instead of stale green verdicts.
- **Option 3** shrinks the **unit of checkpointed work** so cancelled proofs, stalled gates, and narrowed `read_tests` / `build_tests` runs do not repeat whole modules or giant shards.
- **Option 4** shrinks the **compile and import-closure blast radius** so edits to leaf logic stop selecting unrelated suites.

The four options compose cleanly as layers, with the chosen engineering defaults recorded in [§7](#7-build-slices-and-decision-ledger).

### 4.1 Option 1: Content-keyed test result store

**Mechanism.** Store per-package and per-shard test verdicts in a shared machine-local content-addressed directory under the repository's common Git directory (`.git/tillr-gate/test-verdicts/`, alongside `.git/tillr-gate/results/`), rather than relying on Go's mtime-and-absolute-path `testInputsID`. A **test unit key** *(coined here)* hashes:

1. **Test code and transitive Go dependencies:** either the trimmed test binary's `BuildContentID` (`CGO_ENABLED=0` and `GOFLAGS=-trimpath`) or the content SHA-256 of every `.go`, `go.mod`, `go.sum`, and `embed` file in the package's transitive import closure, plus Go toolchain version (`GOVERSION`) and architecture.
2. **In-module non-Go test inputs:** relative path plus content SHA-256 (never absolute path or `mtime`) of non-`.go` files inside the package directory (such as `testdata/`), eliminating both cross-worktree path misses and Go's `2 s` `modTimeCutoff`.
3. **Declared cross-module `reads` and `builds`:** content SHA-256 of every path matched by the unit's `go-test-edges.json` `reads` (narrowed to `read_tests` when running a subset) plus the content digest of every `builds` target (narrowed to `build_tests` under [`D-GR51`](gate.md#D-GR51)).
4. **Execution contract:** normalized test flags (`CGO_ENABLED`, `GOOS`, `GOARCH`, `GOFLAGS`, `GOEXPERIMENT`), sorted top-level test-name list for that shard or narrowed invocation, sorted disabled-test selectors for the package (`disabled:<names>` from [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) under [`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1), so disabling a test changes the key and re-enabling it invalidates any pass recorded while it was skipped), scrubbed environment digest (excluding per-slot scratch paths `TMPDIR`, `GOTMPDIR`, and `GIT_CONFIG_GLOBAL`), and sandbox policy version.

Writes use atomic temp-file-and-rename (matching [`tools/tillr-gate/memory.go`](../../tillr-gate/memory.go)), require zero cross-lane locks ([`D-GR2`](gate.md#D-GR2)), skip writes whenever `TILLR_RUN_ID` is set (`D-ER9` and [`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), and never reuse a recorded `fail`. On trunk proof, any failing test is disabled immediately in [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) without rerunning ([`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)); in landing gates and clean replays, recording a `fail` alongside an existing `pass` for the identical unit key triggers contradiction disabling under [`D-GR21`](gate.md#D-GR21) and [`D-GR22`](gate.md#D-GR22) ([`OQ-ER3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER3)). Wiring `--verdicts-in` / `--verdicts-out` in [`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected) and [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) onto this shared store spans **landing gates**, **restarted runs**, **rolling trunk proofs**, and **base and culprit replays** ([`OQ-GC3`](#OQ-GC3), Option A).

- **Correctness argument:** When test outcome `F(B, I, E)` is a deterministic function of compiled test binary `B`, input file bytes `I`, and scrubbed environment `E`, and every byte read by the test or its children is included in `(B, I, E)`, SHA-256 collision resistance guarantees that equal unit keys imply byte-identical `(B, I, E)` regardless of worktree path, checkout timestamp, or prior restarts.
- **Assumptions required for soundness:**
  1. *Completeness of declared inputs:* the test and all child processes read no repo or host file outside the hashed set (untrue on `HEAD` for `tillr-roll/roll`, `tillr-loop/loop`, `tillr/gitidentity`, and `tillr-drain/keep` unless paired with Option 2 or exhaustive static audits).
  2. *Path-invariance of test logic:* a test's pass or fail verdict does not depend on the spelling of `os.Getwd()` or `TMPDIR`.
  3. *Determinism:* the test does not depend on wall-clock calendar date, external network state, or unseeded randomness that flips verdicts without input changes.

### 4.2 Option 2: Enforced input boundary so undeclared reads fail loud

**Mechanism.** Run each cached Go test binary under a small Linux Landlock wrapper (`go test -exec`) that restricts filesystem access **before** `execve` of the test binary. Because Landlock rulesets are inherited across `fork` and `execve` in the Linux kernel, the restriction binds **both the Go test binary and every child `go`, `git`, `python3`, or `sh` process it spawns**.

Probing this host environment (`Linux 7.3.5-zen1-1-zen`) confirms unprivileged **Landlock ABI v11** (`landlock_create_ruleset` syscall `444` returns a valid file descriptor without `CAP_SYS_ADMIN`, whereas `unshare`, `bwrap`, and `fusermount3` are absent or unprivileged-restricted in container environments). For each test unit, the Landlock ruleset grants:

- **Read + write + execute:** the invocation's private scratch directory (`TMPDIR` and `GOTMPDIR`, plus a private or declared `GOCACHE` if child `go build` is declared) and `/dev/null`, `/dev/urandom`, and `/proc`.
- **Read + execute (read-only):** the Nix and system toolchain paths (`/nix/store`, `/usr`, `/bin`, `/lib`, `/etc`), the package's own directory, and **only** the exact repository paths declared in `go-test-edges.json` `reads` and pre-built `builds` outputs.
- **Denied (`EACCES`):** every other directory and file in the repository worktree (sibling `tools/*` modules, `.tillr.toml`, `docs/`, `config/`, `yolo-packs/`, `.git/`) and parent `/workspace/.tillr/` state.

Under Landlock ABI v4+, TCP `bind` and `connect` rules can likewise deny all non-loopback ports.

- **Correctness argument:** Option 1's primary soundness risk is human or agent omission in `go-test-edges.json` (Gaps 2 and 3 in [§3](#3-soundness-gaps-in-gos-test-cache-and-this-trees-exposure)). With kernel-enforced read rules derived from the **exact same input list** hashed into Option 1's unit key, any undeclared read inside the repository returns `EACCES` on the first run — failing the test immediately instead of writing a stale pass record into the cache.
- **Assumptions required for soundness:**
  1. *Linux Landlock availability:* Linux kernel `>= 5.13` (ABI v1+ for file reads; ABI v11 is live on this host). On macOS developer machines (`just done`), the launcher either uses `sandbox-exec` or runs without writing to a shared drain store.
  2. *Directory-hierarchy path rules:* Landlock attaches rules to open directory and file descriptors (`LANDLOCK_ACCESS_FS_READ_FILE` and `LANDLOCK_ACCESS_FS_READ_DIR`), so the worktree root itself is left unlisted while allowed subdirectories and files beneath it are explicitly added before `landlock_restrict_self`.
  3. *Clock and kernel state:* Landlock does not virtualize `CLOCK_REALTIME` (`time.Now()`), process IDs, or CPU scheduling load.

### 4.3 Option 3: Finer duration-balanced shards and per-shard result checkpointing

**Mechanism.** Current sharding loses work on interruptions and pays repeated `go` tool overhead if made finer without pre-compilation:

1. **Coarse shards lose completed work on cancellation or stall:** [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json) runs `tillr-gate . shards tools/tillr-drain -k 6 --cache --timeout 0`, packing `1,842` recorded tests (`3,695.1 s` single-core duration in [`tools/go-test-durations.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/go-test-durations.json)) into `6` shards of `~615.9 s` (`10.3 min` ideal, `25.5 min` under contention in `.rolling/logs/f3c48d25.../00-go-test-tillr-drain.log`). When a newer landing cancels an in-flight trunk proof (`8` of `23` ended proofs in `state.db` were `cancelled`) or a gate re-runs after a stall (`9` run directories in `.tillr/loop/` accounted for `74` extra gate executions), every completed shard that missed Go's cache repeats from zero.
2. **Repeated `go test` startup overhead if shards are shrunk naively:** in `tillr-gate shards --cache` and `tillr-gate go-affected`, each shard invokes `go test -json -run <pattern>`, paying `go` package-graph loading and linking per shard.

Option 3 compiles each sharded package's test binary **once** per content key (`go test -c -trimpath`), partitions tests into target-duration buckets (for example, `20–30 s` of recorded runtime per shard, bounded by the same concurrent worker limit as today), and writes **each shard's content-keyed verdict immediately upon shard completion** into `.git/tillr-gate/test-verdicts/`. Whenever a trunk proof is cancelled for a landing that did not touch `tools/tillr-drain` (or a gate restarts after a stall or loop replacement), the next run skips every shard already checkpointed under that binary's content key; likewise, narrowed `read_tests` and `build_tests` runs execute and cache only the affected shard buckets.

- **Correctness argument:** With `-parallel 1` and fresh per-shard private scratch (`TMPDIR`, `GOTMPDIR`, `GIT_CONFIG_GLOBAL`), shards share no mutable filesystem or process state. Recording a shard's pass verdict as soon as its subprocess exits `0` preserves exact equivalence with running all shards in one uninterrupted invocation, provided tests within a package do not rely on cross-test package-global mutation order (already required by [`D-GR49`](gate.md#D-GR49)'s `6`-shard partition today).
- **Assumptions required for soundness:**
  1. *Order-independence across top-level tests:* a test that passes in one shard bucket would not fail in full-package order (`TestMain` runs once per shard binary invocation).
  2. *Per-shard edge scoping:* Option 1's unit key for a shard includes the union of declared `reads` and `builds` digests for the tests assigned to that shard.

### 4.4 Option 4: Carving leaf packages out of monolithic suites

**Mechanism.** Extract cohesive, loop-free domain logic and its unit tests out of oversized packages into leaf Go subpackages that do not import the parent orchestrator package, enforced by import-ban tests (continuing [`D-GR46`](gate.md#D-GR46) and [`D-GR47`](gate.md#D-GR47)).

Measured package concentration on `HEAD` (`8606fa8ea9ab`, after [`tillr-drain-package-decomposition.md`](tillr-drain-package-decomposition.md) carved `internal/*` packages out of `drain` under `TestArchitecture`) shows why selection fanout remains wide even with a sound cache:

| Package | Prod `.go` files | `*_test.go` files | Top-level `Test*` | Summed duration (`go-test-durations.json`) | Selected in `170` `go-affected` logs |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `tools/tillr-drain/drain` | `197` | `661` | `2,511` | `3,695.1 s` (`96.2%` of `3,841.9 s` repo total) | `111 / 170` (`65.3%`, before [`D-GR53`](gate.md#D-GR53)) |
| `tools/tillr-view` | `89` | `155` | `464` | `38.2 s` | `130 / 170` (`76.5%`) |
| `tools/tillr-land` (plus `./land`: `16` / `8` / `17`) | `2` | `28` | `167` | `38.4 s` (`0.9 s` in `./land`) | `48 / 170` (`28.2%`) |
| `tools/tillr-item` (plus `./item`: `61` / `60` / `192`) | `10` | `49` | `207` | `17.2 s` (`1.2 s` in `./item`) | `110 / 170` (`64.7%`) |
| `tools/tillr-watch` | `14` | `67` | `157` | `—` (unsharded `~35 s` wall) | `127 / 170` (`74.7%`) |
| `tools/tillr-gate` (plus `./goaffected`, `./shards`) | `26` | `40` | `170` | `14.6 s` | `46 / 170` (`27.1%`) |

Editing any single `.go` file in `tools/tillr-view` recompiles all `244` `.go` files in `tillr-view` (`89` prod + `155` test), changes `tillr-view.test`'s `BuildContentID`, and invalidates every cached shard of `tillr-view` even under Option 1. Carving pure leaf packages (such as `tillr-view`'s projection and rendering helpers, or continuing `tools/tillr-drain/internal/*` extractions within `TestArchitecture`) means an edit to one leaf package leaves sibling leaf packages' `BuildContentID`s untouched.

At the same time, [`D-GR54`](gate.md#D-GR54)'s measurement bounds how far Option 4 reaches inside `tools/tillr-drain/drain`: **`436` of `535` integration test files in `drain` are white-box `package drain` tests referencing `942` unexported declarations across `457` files**, exercising the full `Loop` state machine end to end. Carving leaf helpers eliminates recompilation on leaf edits, while edits to `Loop` itself continue to rely on Options 1–3.

- **Correctness argument:** Go's package import graph is acyclic and compiler-enforced. If package `A` does not transitively import package `B` and declares no `reads` or `builds` edge on `B` (enforced by Option 2's Landlock sandbox), editing `B` cannot alter `A`'s compiled test binary or runtime inputs.
- **Assumptions required for soundness:** Leaf packages must not reach back into parent packages via `exec.Command("go", "build", ...)` without a declared `builds` edge (the exact `keep_test.go` exposure shown in [§3.3](#33-anything-a-child-process-reads-and-raw-process-environments)).

### 4.5 Build-system replacement and dynamic test-selection tools

Migrating to a hermetic build system — Bazel, Buck2, Pants, or Nix — or adopting an off-the-shelf Go test-impact analyzer was evaluated against primary sources:

1. **Bazel (`rules_go` + Gazelle + `linux-sandbox`):**
   - *What it buys:* content-addressed action caching (`--disk_cache`) keyed by SHA-256 of declared `srcs` and `data`, built-in `shard_count` test sharding, and per-action sandboxing (`src/main/tools/linux-sandbox-pid1.cc`).
   - *What it costs and misses:* Bazel's default `linux-sandbox` bind-mounts the host root `/` read-only unless `--experimental_use_hermetic_linux_sandbox` (still experimental and default `false`) or explicit `--sandbox_block_path` flags are configured — meaning reads of `/workspace` outside the execroot are not blocked by default when user namespaces are unavailable. Furthermore, `rules_go` + Gazelle requires maintaining parallel `BUILD.bazel` files across all `14` `go.mod` modules (and manually curating `data = [...]` for every cross-module non-Go read — the identical declaration burden as `go-test-edges.json`), plus wrapping Python, `uvx vantage-check`, and `just` checks, and running a JVM server per worktree or contending on a shared server lock. Kubernetes removed Bazel in KEP-2420 specifically because maintaining dual `go.mod` and `BUILD.bazel` graphs caused persistent build-file drift.
2. **Buck2, Pants, and Nix:**
   - **Buck2** (`prelude` Go rules + `gobuckify`) has limited Go multi-module `replace`-directive support across `14` sibling local modules.
   - **Pants** (`pants.backend.experimental.go`) marks its Go backend experimental/beta, with documented multi-`go.mod` and `testdata` limitations.
   - **Nix** (`buildGoModule`) sandboxes derivations hermetically via the Nix daemon, yet caches at **whole-module** granularity (rebuilding and re-testing all of `tools/tillr-drain` on any one-line edit) and requires a privileged Nix daemon unavailable inside unprivileged lane containers.
3. **Published Go dynamic test-selection tools (`Datadog TIA`, `gorts`, `gotestimpact`, `testless`):**
   - Each records per-test statement or block coverage on prior runs and skips tests whose covered lines did not change. None observes child processes across `exec.Command` without custom instrumentation across all `14` binaries, none tracks reflection or `init()` registration side effects without conservative widening, and [`D-GR39`](gate.md#D-GR39) explicitly rejected coverage-map test selection.

**Why building natively in `tillr-gate` was chosen over a build-system switch in [`OQ-GC2`](#OQ-GC2) (Option A, designer's decision; owner may overturn):** [`D-GR39`](gate.md#D-GR39) previously rejected adopting a build system, and a compact content-digest + Linux Landlock wrapper in `tools/tillr-gate` achieves stronger intra-repository read isolation on this container host (kernel Landlock ABI v11 works unprivileged without `unshare`) at zero `BUILD.bazel` maintenance cost across `14` modules.

---

## 5. Checking every option against gate rulings

[`docs/reference/gate.md`](gate.md) governs three areas touched by this design: **Go's cache and result classification**, **test selection and gate-code safety**, and **per-gate capacity and independence**. Every option is checked against those rulings below:

| Option | Go's cache & classification ([`D-GR8`](gate.md#D-GR8), [`D-GR21`](gate.md#D-GR21)–[`D-GR23`](gate.md#D-GR23), [`D-GR40`](gate.md#D-GR40), [`D-GR49`](gate.md#D-GR49)) | Test selection & gate fence ([`I3`](gate.md#I3), [`OQ-GR3`](gate.md#OQ-GR3), [`D-GR39`](gate.md#D-GR39), [`D-GR44`](gate.md#D-GR44), [`D-GR50`](gate.md#D-GR50)–[`D-GR54`](gate.md#D-GR54)) | Per-gate capacity & independence ([`D-GR2`](gate.md#D-GR2), [`D-GR15`](gate.md#D-GR15)–[`D-GR17`](gate.md#D-GR17), [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1), [`D-GR30`](gate.md#D-GR30), [`D-GR43`](gate.md#D-GR43)) |
| :--- | :--- | :--- | :--- |
| **1. Content-keyed result store** | **Consistent** when failures are never reused ([`D-GR8`](gate.md#D-GR8)), pass+fail on one content key disables the unit and files repair ([`D-GR21`](gate.md#D-GR21)), classification flows through `tillr-gate classify` ([`D-GR23`](gate.md#D-GR23)), and new `tillr-gate` faces land before callers ([`D-GR32`](gate.md#D-GR32)). **Amends** `replayGoCheck`'s `-count=1` under [`OQ-GC3`](#OQ-GC3) Option A. | **Consistent:** keeps `go-affected` selection, `read_tests` ([`D-GR44`](gate.md#D-GR44)), and `build_tests` ([`D-GR51`](gate.md#D-GR51)). Because the verdict store is **gate code**, any change to its key computation or lookup lands pre-merge audited under [`I3`](gate.md#I3), [`OQ-GR3`](gate.md#OQ-GR3), and [`D-GR50`](gate.md#D-GR50). | **Consistent:** lock-free atomic rename writes under `.git/tillr-gate/` create zero cross-lane wait ([`D-GR2`](gate.md#D-GR2)); cached skips cut CPU demand under [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1); `gate.timing.jsonl` ([`D-GR30`](gate.md#D-GR30)) records ran vs content-cached per package and shard. |
| **2. Enforced input boundary (Landlock)** | **Strengthens [`D-GR40`](gate.md#D-GR40) and [`D-GR49`](gate.md#D-GR49):** turns `go-test-edges.json` from an advisory hash input into a kernel-enforced read allowlist. Any `EACCES` classifies as a normal test failure (`fail`), never masked by retries ([`D-GR17`](gate.md#D-GR17)). | **Strengthens [`D-GR39`](gate.md#D-GR39), [`D-GR44`](gate.md#D-GR44), and [`D-GR51`](gate.md#D-GR51):** a narrowed `read_tests` or `build_tests` rule that omits a file actually opened by that test fails immediately in pre-merge `go-affected`. Launcher code in `tools/tillr-gate` obeys [`I3`](gate.md#I3) and [`D-GR32`](gate.md#D-GR32). | **Consistent:** Landlock setup is three in-process syscalls (`< 0.2 ms`, zero daemon or lock), ties lifetime to the shard subreaper ([`D-GR17`](gate.md#D-GR17)), and preserves `GOMAXPROCS=1` and CPU watchdog sampling ([`D-GR16`](gate.md#D-GR16)). |
| **3. Finer shards + per-shard checkpointing** | **Amends [`D-GR49`](gate.md#D-GR49) shard-count constants** (replacing fixed `-k 6` and `len // 125` with duration-targeted buckets plus single `go test -c` compile) while keeping `--cache` explicit and refusing `--cache` inside lane workers (`TILLR_RUN_ID` set). | **Consistent** with [`D-GR53`](gate.md#D-GR53) and [`D-GR54`](gate.md#D-GR54); keeps `drain` after-merge for now under [`OQ-GC3`](#OQ-GC3) Option A while preserving the option to revisit [`D-GR53`](gate.md#D-GR53) once unchanged `drain` shards skip in milliseconds. | **Consistent with [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1), [`D-GR15`](gate.md#D-GR15), and [`D-GR16`](gate.md#D-GR16):** concurrent worker count stays capped (never spawning dozens of simultaneous binaries per gate), only sequential shard granularity shrinks; no shard timeout is added ([`D-GR15`](gate.md#D-GR15), [`D-GR17`](gate.md#D-GR17)). |
| **4. Carving leaf packages** | **Consistent:** smaller packages fall below `SHARD_THRESHOLD = 100` and skip compilation altogether on Go cache hits ([`D-GR49`](gate.md#D-GR49)) or skip execution on Option 1 content hits. | **Continues [`D-GR46`](gate.md#D-GR46) and [`D-GR47`](gate.md#D-GR47)** while respecting [`D-GR54`](gate.md#D-GR54)'s rejection of moving white-box `package drain` integration tests into a separate integration-only package. | **Consistent:** reduces `go-build` and `go-affected` compile and link CPU per lane ([`D-GR2`](gate.md#D-GR2), [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1)). |
| **Alt: Build-system migration (Bazel)** | **Conflicts with [`D-GR39`](gate.md#D-GR39)** (which rejected adopting a build system) and rejected in [`OQ-GC2`](#OQ-GC2) Option A (owner may overturn); requires bridging Bazel exit codes into `tillr-gate classify` ([`D-GR23`](gate.md#D-GR23)) and [`D-GR21`](gate.md#D-GR21). | **Conflicts with single-declaration check simplicity ([`D-GR10`](gate.md#D-GR10))** unless Bazel wraps or replaces `tools/gate/checks/`; Bazel rule changes become gate-fenced ([`I3`](gate.md#I3)). | **Risks violating [`D-GR2`](gate.md#D-GR2)** if lanes share a local Bazel server JVM lock, or multiplies memory (`~1–2 GB` per server) if each lane runs its own Bazel server. |

---

## 6. What this design leaves untouched

Under the settled choices in [§7](#7-build-slices-and-decision-ledger), five parts of the system stay as built:

- **Lander squash and verdict binding (`tools/tillr-land`).** `gate.verdict` continues to bind `(base_sha, head_sha^{tree})` onto `landings` under [landing principles](../design/landing-principles.md).
- **Four-class kernel CPU and I/O scheduling ([`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1)) and `GOMAXPROCS=1`.** Content-keyed skipping reduces how many test binaries run; when a binary does run, its scheduling class, `GOMAXPROCS=1`, and `60 s` CPU-stall watchdog ([`D-GR16`](gate.md#D-GR16)) are unchanged.
- **Immediate trunk-proof per-test disabling ([`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)) and gate contradiction disabling ([`D-GR21`](gate.md#D-GR21), [`D-GR22`](gate.md#D-GR22)).** Any test failing in trunk proof is disabled immediately in [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) and queued for the mechanic without rerunning, while a test unit that records both `pass` and `fail` under the same content key in a gate or replay is disabled rather than retried.
- **Gate-code pre-merge fence ([`I3`](gate.md#I3), [`OQ-GR3`](gate.md#OQ-GR3), [`D-GR50`](gate.md#D-GR50)) and worker-lane write refusal (`D-ER9`, [`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)).** All content-key, Landlock-sandbox, and verdict-store code lives under the gate fence, never lands on deferred proof, and skips shared-verdict writes whenever `TILLR_RUN_ID` is set.
- **Non-Go tree checks ([`tools/tillr-gate/memory.go`](../../tillr-gate/memory.go)).** Existing `.git/tillr-gate/results/` check-level pass memory continues to govern non-Go tree checks (`tillr-docs`, `pack-sync`, `documents`).

---

## 7. Build slices and decision ledger

*Designer's sequencing decision ([`D-GC6`](#D-GC6)); the owner may overturn this.* Companion plan [`gate-test-caching-plan.md``gate-test-caching-plan.md` translates this design into seven self-contained build tasks ([Landing Principle 15](../design/landing-principles.md#15-land-the-smallest-functional-change)). All seven tasks (`gc1`–`gc7`) are built on `main` (verified against `8eb161b8` on 2026-12-08), after [`OQ-GC1`](#OQ-GC1)–[`OQ-GC5`](#OQ-GC5) were pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as standard test-cache engineering (the owner may overturn any row):

1. **Task `gc1` (Built in `82a8a26e`):** Declared the missing cross-module `reads` and child-`go build` `builds` edges (`tillr-roll/roll`, `tillr-loop/loop`, `tillr/gitidentity`, `tillr-drain/keep`, plus `read_tests` / `build_tests` narrowing under [`D-GR44`](gate.md#D-GR44) and [`D-GR51`](gate.md#D-GR51)), aligned check-level `reads` in `go-test-tillr-roll.json` and `go-test-tillr-loop.json`, and extended `repo-gate go-edges` ([`tools/gate/go_edges.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go_edges.go)) to enforce `TILLR_GATE_EDGE_INPUTS` test readers and intra-`tools/` child-`go` build declarations.
2. **Task `gc2` (Built in `fd76cf16`):** Moved the remaining six Go module checks (`go-test-tillr`, `go-test-tillr-cli`, `go-test-tillr-loop`, `go-test-tillr-roll`, `go-test-tillr-trace`, `go-test-tillr-watch`) onto `tillr-gate . shards <module> -k 6 --cache --timeout 0` (closing `go-test-tillr`'s missing `TILLR_GATE_EDGE_INPUTS` and `disabled-tests.json` `-skip` gaps) and wired `--evidence-out` / `TILLR_GO_SHARDS_EVIDENCE_OUT` into [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tillr-drain/internal/gatespans/gate_timing.go) and `shards` summaries to close the two telemetry blind spots in [§2](#2-recorded-cache-hits-and-test-runs-today).
3. **Task `gc3` (Built in `ae8a995e`):** Hardened `ComputePackageVerdictDigest` in [`tools/tillr-gate/goaffected/verdicts.go`](../../tillr-gate/goaffected/verdicts.go) (`v2` domain tag hashing `GOVERSION`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOFLAGS`, `GOEXPERIMENT`, intra-repo symlink targets, and `disabled:<names>`) and unified user-space child-environment scrubbing in [`tools/tillr-gate/internal/userenv/userenv.go`](../../tillr-gate/internal/userenv/userenv.go) across `goaffected` and `shards`.
4. **Task `gc4` (Built in `17531fad`):** Added the native Linux Landlock read/TCP boundary wrapper (`tillr-gate landlock-exec`, [`tools/tillr-gate/internal/landlock`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/internal/landlock)) and `--landlock` / `TILLR_GATE_LANDLOCK=1` wiring across `goaffected` and `shards`, gating shared-verdict writes on active Landlock enforcement and unset `TILLR_RUN_ID`.
5. **Task `gc5` (Built in `61060373`):** Enabled the shared `<git-common-dir>/tillr-gate/test-verdicts/` store ([`tools/tillr-gate/internal/testverdicts/store.go`](../../tillr-gate/internal/testverdicts/store.go)) with `--shared-verdicts --landlock` across [`tools/gate/checks/go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json) and all `16` `go-test-*.json` module checks (plus `--shared-verdicts` with `TILLR_GATE_SHARED_VERDICTS=1` and `TILLR_GATE_LANDLOCK=1` in [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tillr-drain/internal/gatespans/replay_go_affected.go)), wired contradiction disabling ([`tools/tillr-drain/internal/contradictions/contradictions.go`](../../tillr-drain/internal/contradictions/contradictions.go)), and connected `tillr-gate forget` tombstone invalidation ([`tools/tillr-gate/evidence.go`](../../tillr-gate/evidence.go)).
6. **Task `gc6` (Built in `752e1de6`, `16c01a4e`):** Added binary-digest verdict keying (`go test -c -trimpath`), duration-targeted shard bucketing (`~20–30 s` from `tools/go-test-durations.json`), and immediate per-shard pass checkpointing in [`tools/tillr-gate/shards/cached.go`](../../tillr-gate/shards/cached.go) and [`tools/tillr-gate/goaffected/runner.go`](../../tillr-gate/goaffected/runner.go).
7. **Task `gc7` (Built in `320ae483`):** Carved loop-free leaf helper subpackages out of `tools/tillr-view` (`internal/frontmatter`, `internal/heavymissgit`, `internal/roadmaporder`) and `tools/tillr-drain` (`internal/briefending`) and enforced parent import/build isolation in [`tools/tillr-view/architecture_test.go`](../../tillr-view/architecture_test.go) and [`tools/tillr-drain/architecture_test.go`](../../tillr-drain/architecture_test.go).

Per [decision provenance review §6](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#6-how-this-stops-happening) (`D-PR1`, `D-PR2`, [`OQ-PR22`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR22)), [`R-GC1`](#R-GC1) quotes the owner's dated words verbatim, and [`D-GC1`](#D-GC1)–[`D-GC6`](#D-GC6) plus [`OQ-GC1`](#OQ-GC1)–[`OQ-GC5`](#OQ-GC5) are designer's decisions that the owner may overturn.

| ID | Decision / Ruling | Date & Source | Section | Built? |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-GC1"></a>[`R-GC1`](#R-GC1) | **Owner ruling:** *"if we know it's correct, we can be just as aggressive as possible."* Sets the governing bar: skip every test unit whose outcome is proved unchanged across gates, replays, restarts, and worktrees, never relying on heuristics that silently go stale. | 2026-11-25, owner | [§1](#1-owner-direction-and-framing) | Guides [`OQ-GC1`](#OQ-GC1)–[`OQ-GC5`](#OQ-GC5) |
| <a id="OQ-GC1"></a>[`OQ-GC1`](#OQ-GC1) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard test-cache engineering under [`R-GC1`](#R-GC1); owner may overturn).** Require Linux Landlock kernel-enforced read boundaries before writing or reusing shared content-keyed test verdicts (Option A). | 2026-12-02, designer | [§3](#3-soundness-gaps-in-gos-test-cache-and-this-trees-exposure), [§7](#7-build-slices-and-decision-ledger) | Yes (`17531fad`, `gc4`; `61060373`, `gc5`) |
| <a id="OQ-GC2"></a>[`OQ-GC2`](#OQ-GC2) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard build engineering; owner may overturn).** Build content-keyed caching and read sandboxing natively in `tillr-gate` rather than migrating to Bazel (Option A). | 2026-12-02, designer | [§4](#4-options-correctness-arguments-and-build-system-trade-offs), [§7](#7-build-slices-and-decision-ledger) | Yes (`17531fad`, `61060373`, `752e1de6`, `16c01a4e`) |
| <a id="OQ-GC3"></a>[`OQ-GC3`](#OQ-GC3) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard gate engineering; owner may overturn).** Reuse cached verdicts everywhere including base/culprit replays (relying on contradiction disabling for flakes) and keep the core drain suite after-merge for now (Option A). | 2026-12-02, designer | [§4](#4-options-correctness-arguments-and-build-system-trade-offs), [§7](#7-build-slices-and-decision-ledger) | Yes (`61060373`, `gc5`) |
| <a id="OQ-GC4"></a>[`OQ-GC4`](#OQ-GC4) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard test-cache engineering; owner may overturn).** Never expire cached test verdicts on a wall-clock timer; rely on contradiction disabling (Option A). | 2026-12-02, designer | [§4](#4-options-correctness-arguments-and-build-system-trade-offs), [§7](#7-build-slices-and-decision-ledger) | Yes (`61060373`, `gc5`) |
| <a id="OQ-GC5"></a>[`OQ-GC5`](#OQ-GC5) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard test-sharding engineering; owner may overturn).** Compile each sharded package binary once, run 20–30 second shards with immediate per-shard checkpointing, and carve out leaf helper packages (Option A). | 2026-12-02, designer | [§4.4](#44-option-4-carving-leaf-packages-out-of-monolithic-suites), [§7](#7-build-slices-and-decision-ledger) | Yes (`320ae483`, `gc7`; `752e1de6`, `16c01a4e`, `gc6`) |
| <a id="D-GC1"></a>[`D-GC1`](#D-GC1) | **Designer's decision; the owner may overturn this.** Close the concrete undeclared cross-module `reads` (`tillr-roll/roll`, `tillr-loop/loop`) and child-`go build` `builds` (`tillr/gitidentity`, `tillr-drain/keep`) exposures on `HEAD` and enforce `TILLR_GATE_EDGE_INPUTS` reader parity plus intra-`tools/` child-`go` build coverage in `repo-gate go-edges` immediately (`gc1`). | 2026-11-30, designer | [§3.2](#32-files-outside-the-packages-module), [§3.3](#33-anything-a-child-process-reads-and-raw-process-environments), [§7](#7-build-slices-and-decision-ledger) | Yes (`82a8a26e`) |
| <a id="D-GC2"></a>[`D-GC2`](#D-GC2) | **Designer's decision; the owner may overturn this.** Route all `14` Go module checks through `tillr-gate . shards <module> -k 6 --cache --timeout 0` so `go-test-tillr` and its five unsharded siblings honor `TILLR_GATE_EDGE_INPUTS`, `disabled-tests.json` `-skip`, private `GIT_CONFIG_GLOBAL`, and subreaper child cleanup, while wiring `--evidence-out` and `TILLR_GO_SHARDS_EVIDENCE_OUT` to close the `gate.timing.jsonl` and `.rolling/logs/` cache-hit blind spots (`gc2`). | 2026-11-30, designer | [§1](#1-owner-direction-and-framing), [§2](#2-recorded-cache-hits-and-test-runs-today), [§7](#7-build-slices-and-decision-ledger) | Yes (`fd76cf16`) |
| <a id="D-GC3"></a>[`D-GC3`](#D-GC3) | **Designer's decision; the owner may overturn this.** Upgrade `ComputePackageVerdictDigest` to `v2` — hashing `GOVERSION`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOFLAGS`, `GOEXPERIMENT`, resolved intra-repo symlinks (failing closed on broken or escaping symlinks), and `disabled:<sorted-names>` ([`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)) — and unify user-space scratch/Git/timezone scrubbing across `goaffected` and `shards` (`gc3`). | 2026-11-30, designer | [§4.1](#41-option-1-content-keyed-test-result-store), [§7](#7-build-slices-and-decision-ledger) | Yes (`ae8a995e`) |
| <a id="D-GC4"></a>[`D-GC4`](#D-GC4) | **Designer's decision; the owner may overturn this.** Bind every content-keyed test verdict to the package's sorted disabled-test list from [`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) so disabling a test on trunk proof ([`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)) changes the key and re-enabling it invalidates passes recorded while skipped, and skip shared-store writes whenever `TILLR_RUN_ID` is set (`D-ER9`, [`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)). | 2026-11-30, designer | [§4.1](#41-option-1-content-keyed-test-result-store), [§6](#6-what-this-design-leaves-untouched) | Yes (`ae8a995e`, `17531fad`, `61060373`) |
| <a id="D-GC5"></a>[`D-GC5`](#D-GC5) | **Designer's decision; the owner may overturn this.** Keep any `tools/tillr-drain` telemetry or leaf-carving changes compliant with `TestArchitecture` ([`tillr-drain-package-decomposition.md`](tillr-drain-package-decomposition.md)): place new non-test domain `.go` files under `tools/tillr-drain/internal/` with `// tillr-arch` package headers rather than growing `drainAllowlist` or `struct Loop`. | 2026-11-30, designer | [§4.4](#44-option-4-carving-leaf-packages-out-of-monolithic-suites), [§7](#7-build-slices-and-decision-ledger) | Yes (`gc2` `fd76cf16`, `gc7` `320ae483`) |
| <a id="D-GC6"></a>[`D-GC6`](#D-GC6) | **Designer's decision; the owner may overturn this.** Under [`OQ-PR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR8), stage Tasks `gc1`–`gc7` in [`gate-test-caching-plan.md``gate-test-caching-plan.md` (all seven tasks `gc1`–`gc7` built on `main`). | 2026-11-30, updated 2026-12-08, designer | [§7](#7-build-slices-and-decision-ledger) | Yes (`82a8a26e`, `fd76cf16`, `ae8a995e`, `17531fad`, `61060373`, `752e1de6`, `16c01a4e`, `320ae483`) |
