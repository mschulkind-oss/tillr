---
title: "Evidence Registry and Whole-Suite Lane Guardrail"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: e8603fc98c08470a05190aca5a20b2320b62eb31
covers:
  - tools/tillr-gate/evidence.go
  - tools/tillr-gate/memory.go
  - tools/tillr-gate/enable.go
  - tools/tillr-gate/main.go
  - tools/tillr-gate/shards/suitegrant.go
  - tools/tillr-gate/shards/edges.go
  - tools/tillr-gate/shards/cli.go
  - tools/tillr-drain/internal/gatespans/heavy_steps.go
  - tools/tillr-drain/heavyrun/heavy.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/heavy/status.go
  - tools/tillr-drain/internal/evidencebrief/
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-loop/loop/loop.go
  - tools/tillr-run/run/exec.go
  - tools/tillr-run/shims/bin/go
  - tools/tillr-run/shims/lib/go.sh
  - tools/tillr-trace/
  - tools/tillr-view/
tags:
  - tillr
  - gate
  - drain
  - evidence
  - guardrails
  - testing
  - reference
summary: "How one input-bound evidence registry under <git-common-dir>/tillr-gate/evidence/ is shared by the gate, fixer gate, trunk proof, base replay, and worker briefs - paired with a two-seam guardrail in tillr-gate shards and the lane go shim that stops lane workers from running whole module suites."
related:
  - ./gate.md
  - ./tillr-judge-and-lifecycle.md
  - ./tillr-per-step-question-holds.md
  - ./trunk-proof-per-test-flaky-judgment.md
  - tillr-lane-shims.md
  - ../design/landing-principles.md
  - ../design/session-recording.md
  - ../design/tillr-plan-step-and-seat-selection.md
  - ../design/tillr-diff-review.md
vantage:
  status-chip: true
---

# Evidence Registry and Whole-Suite Lane Guardrail

**Status:** Verified 2026-12-03 against `e8603fc98c08470a05190aca5a20b2320b62eb31`. Owner rulings [`OQ-ER1`](#OQ-ER1), [`OQ-ER2`](#OQ-ER2), and [`OQ-ER3`](#OQ-ER3), together with designer decisions `D-ER1`–`D-ER10` (open to owner overturn), are preserved in [Why it's this way](#8-why-its-this-way).

**Terms:**

- **Evidence entry:** an immutable, input-bound record of a check outcome or a structured review finding, produced on a verified clean checkout outside a writing worker's session.
- **Evidence registry:** the shared `Format: 3` store of check evidence entries under `<git-common-dir>/tillr-gate/evidence/`.
- **Single-use suite grant:** a loop-written file outside the worktree authorizing one whole-module `tillr-gate shards` run for a named `(run_id, module)` on the ordinary slot class.

---

## 1. Overview and boundary with lane shims

Two mechanisms work together across the gate, the trunk proof, and worker lanes:

1. **One evidence registry** under `<git-common-dir>/tillr-gate/evidence/`, written only by loop-owned mechanical runners outside a worker run (`TILLR_RUN_ID` unset), bound to input fingerprints, staged into each worker's own scratch directory (`$TILLR_EVIDENCE_FILE`) and its brief (`## Facts carried`) with instructions to trust it, and consulted by the gate, the fixer gate, the trunk proof, and clean base replay so no stage runs a check already proved on the same inputs.
2. **A two-seam whole-suite guardrail**, active whenever `TILLR_RUN_ID` is set: `tillr-gate shards` ([`tools/tillr-gate/shards`](../../tools/tillr-gate/shards)) refuses ungranted whole-module and `--cache` runs in a lane, and the `go` shim ([`tools/tillr-run/shims/bin/go`](../../tools/tillr-run/shims/bin/go), [`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh)) refuses unnarrowed whole-module and large-package (`> 25`-test) `go test` runs, printing diff-derived targeted commands and recording every refusal in `$TILLR_TRACE_DIR/shim-refusals.jsonl`.

```mermaid
flowchart TD
    subgraph Writers["Producers outside a worker run"]
        gate["gate / fixer gate"]
        heavy["trunk proof"]
        replay["clean base replay"]
    end

    reg["Evidence registry\nby fingerprint and by commit"]

    gate --> reg
    heavy --> reg
    replay --> reg

    reg -->|"pass reused on a matching fingerprint"| gate
    reg -->|"pass reused on a matching fingerprint"| heavy
    reg -->|"snapshot staged before a run"| snap["Run snapshot\n$TILLR_EVIDENCE_FILE and the brief"]

    subgraph Lane["Worker lane"]
        worker["Worker session"]
        shim["Suite guardrail\ngo shim and tillr-gate shards"]
        worker -->|"targeted test run"| realgo["go toolchain"]
        worker -->|"whole suite: refused, with the targeted command"| shim
    end

    snap -->|"trust it; do not derive it again"| worker
    shim --> trace["refusal record in the run's trace directory"]
```

### Boundary with lane shims

[The lane-shim design](tillr-lane-shims.md) owns the shared plumbing: the read-only shim directory first on a lane's `PATH`, exit `1` on policy refusal with a two-part remedy message, and refusal records appended to `$TILLR_TRACE_DIR/shim-refusals.jsonl`, as well as process signaling, shared Git refs, protected paths, and root recipes. This reference covers the whole-suite rule (`go` shim test rules and the matching self-guard inside `tools/tillr-gate/shards`) and the evidence registry.

### Boundaries

- **A worker's self-report is never gate proof.** Commands captured inside a worker's mutable worktree stay advisory telemetry (`D-ER1`, [`OQ-ER1`](#OQ-ER1)).
- **No expiry by wall clock.** A check whose inputs include state outside Git opts out of reuse with `remember: false` (`D-ER2`).

---

## 2. The registry: authority, binding, and storage

### 2.1 Authority: who may record evidence

Entries are of two kinds (`D-ER1`):

1. **Check evidence:** a pass or fail of a declared check command. Only loop-owned runners on a clean checkout outside a worker run may publish it: the gate, the fixer gate, the trunk proof, and the drain's clean base replay. Under [`OQ-ER1`](#OQ-ER1) (Option A), any command running with `TILLR_RUN_ID` set skips registry writes (`workerRun()` in [`tools/tillr-gate/evidence.go`](../../tools/tillr-gate/evidence.go) and [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go), verified by `TestEvidenceWorkerRunPublishesNothing` in [`tools/tillr-gate/evidence_test.go`](../../tools/tillr-gate/evidence_test.go)), and `tillr-gate forget` refuses inside a worker run.
2. **Review evidence:** structured criterion or diff objections from a read-only verify, [review](../design/tillr-diff-review.md#43-the-position-after-the-gate), or compliance session on a committed candidate. It is handed back to the resumed writer so the writer addresses exact findings, and is never used to skip a mechanical check.

A worker's progress file, report prose, and in-worktree test runs never enter the registry, and the gate never reads a lane's scratch directory.

### 2.2 Input binding

An entry is never trusted on a tree whose relevant inputs changed, and is not discarded when an unrelated file lands (`D-ER2`):

| Entry | Key | Reusable when |
| :--- | :--- | :--- |
| Check over the tree | Digest of check id, command, environment, each read path with its blob and mode, tool versions, and needed refs | Checkout is clean on the check's reads, recomputed key matches, `remember` is not `false`, and no failure exists for the same key |
| Check over a change | Digest of the check, the base commit, and the head tree | Base and head tree both match; rebasing onto a new base yields a new key |
| Review finding | Digest of the item, seat, base, candidate tree, and criteria | Handed to the writer on its next turn; void once the candidate tree or criteria change |

Observed timestamps never expire a pass. They order a pass against a failure on one key, show a fixer that a check passed after a hold was filed, and stamp failures of checks with `remember: false`.

### 2.3 On-disk layout

All gate, trunk-proof, and replay check evidence lives under one `Format: 3` directory (`D-ER3`, [`tools/tillr-gate/evidence.go`](../../tools/tillr-gate/evidence.go), [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go)):

```text
<git-common-dir>/tillr-gate/
  evidence/
    by-key/<fingerprint>.pass.json
    by-key/<fingerprint>.fail.json     # a separate file: never overwrites a pass
    by-commit/<commit_sha>.json        # manifest of every check known for a commit
    logs/<fingerprint>-<run_id>.log    # output a failure refers to
```

1. **Atomic writes with no global lock:** pass and failure records are distinct files written via temp-file rename, so concurrent runners publish without overwriting an opposite verdict.
2. **Failing cases captured once at write time:** a failure embeds structured `failingCase` entries (`name`, `where`, `assertion`, `reproduce`), its command, `log_sha256`, and a bounded log excerpt.
3. **Tombstones (`tillr-gate forget`):** [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) writes a tombstone that forces re-execution without triggering contradiction disabling.

---

## 3. Accuracy invariants, contradictions, and reproduction disagreement

### 3.1 Invariants

Before a runner trusts or publishes a check entry:

1. **Clean inputs before and after:** the checkout matches the recorded commit and tree, and no path the check reads is modified, staged, or untracked before or after execution.
2. **Stable fingerprint:** recomputing the key after the run yields the same digest.
3. **Killed or unjudged runs record nothing:** a check ended by signal, infrastructure error, or stall writes neither a pass nor a failure.
4. **No truncated reads:** entries appear only via atomic rename.
5. **Invalidation by edit or tombstone:** editing a check's declaration or tool versions changes its key; `tillr-gate forget` writes a tombstone to force a re-run.

### 3.2 Contradicted checks ([OQ-ER3](#OQ-ER3))

A pass and a failure for the same fingerprint (not a `forget` tombstone) is a contradiction. Whole-check contradiction handling is documented in [the gate reference](./gate.md#a-contradicted-check-is-disabled) and implemented in [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go), while individual Go tests failing in the trunk proof are disabled per test in the tracked list under [trunk-proof per-test disabling](./trunk-proof-per-test-flaky-judgment.md):

- **A contradiction disables the check:** no runner reuses the pass or runs the check for a verdict; its result is `disabled`, never reported as passed, blocking no unrelated landing, and never turning the trunk red.
- **Both records are preserved** with their runs, timestamps, and logs, and an event names the check, fingerprint, failing case, and both logs.
- **One repair item per check:** a second contradiction of a check with an open repair item files nothing.

### 3.3 When a worker's targeted reproduction passes

When a worker handed a recorded failure runs its single-case reproduce command and it passes, the entry is not assumed wrong (races, order dependence, and load sensitivity often pass in isolation):

1. Read the recorded assertion and log in `$TILLR_EVIDENCE_FILE`, then probe the named test with `-count=5` or `-race`, or beside its siblings in a small package (no whole-module run).
2. If the unmodified base cannot fail that way, stop and report `OBSTACLE: trunk` (or `OBSTACLE: tooling`).
3. The drain replays that one check on a clean checkout of the base; a pass there contradicts the fingerprint, disabling the check ([Section 3.2](#32-contradicted-checks-oq-er3)), and the hold is cleared or updated ([`D-JL16`](./tillr-judge-and-lifecycle.md#49-keeping-a-live-trunk-fixers-work-when-a-rerun-passes-d-jl16)).

---

## 4. Worker delivery and the trust contract

Evidence reaches a worker through two per-run surfaces staged by [`tools/tillr-drain/internal/evidencebrief/`](../../tools/tillr-drain/internal/evidencebrief/), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), and [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) (`D-ER4`):

1. **Machine-readable snapshot at `$TILLR_EVIDENCE_FILE`** (`<run-scratch>/evidence.json`) written before a run starts or resumes, with referenced failure logs copied under `<run-scratch>/evidence-logs/` under a size cap. Other lanes cannot overwrite it, reading it opens no store, and the prompt stays compact regardless of failure count.
2. **Bounded digest and trust contract in `## Facts carried`** on initial dispatches and at the top of refusal returns on resumed turns, instructing the worker to trust established results, run only the listed `reproduce only this case` command when iterating on a failure, follow the three-step intermittent-failure protocol above, and leave whole-suite regression runs to the landing gate.

---

## 5. Cross-stage reuse

`HeavyRunner`, `fixer-gate`, and `base-replay` execute through `tillr-gate checks` / `tillr-gate tree-check` ([`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go)):

| Transition | Reuse behavior |
| :--- | :--- |
| Trunk proof to candidate gate or fixer gate | A candidate whose diff leaves a check's declared reads untouched computes the same key and skips execution |
| Candidate gate to landing to trunk proof | Where a check's read blobs match after the squash, the trunk proof reuses the pass and runs only what changed |
| Second gate run after a transient landing failure | Every tree check with unchanged reads is reused; only change checks with a new base run |
| Read-only verify or review | Receives the gate's verdict and staged snapshot; the guardrail refuses whole suites in its lane |

All stages honor contradicted checks ([`OQ-ER3`](#OQ-ER3)) and tracked `disabled_tests`. Gate and trunk-proof summaries report `reused` and `executed` check counts ([`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go)).

---

## 6. Whole-suite guardrail in worker lanes

### 6.1 Two-seam enforcement

The guardrail is active whenever `TILLR_RUN_ID` is set (every worker, verify, and review session; never set by the gate, trunk proof, or an operator's shell, `D-ER5`):

1. **Seam A - `tillr-gate shards`** ([`tools/tillr-gate/shards/suitegrant.go`](../../tools/tillr-gate/shards/suitegrant.go), [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), [`tools/tillr-gate/shards/cli.go`](../../tools/tillr-gate/shards/cli.go)):
   - Synthetic modules outside the repository (such as `$TMPDIR` or scratch test fixtures) run normally.
   - `--slot-class proof` is refused.
   - Whole-module shard runs on a repository or `.forks` module exit `1` unless a loop-staged single-use grant authorizes `(run_id, module)` on the ordinary slot class ([Section 6.3](#63-single-use-grants-oq-er2)).
   - `--cache` is refused on a repository module (`D-ER9`, `CheckCachedWorkerRefusal` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)), read before the child environment is scrubbed.
2. **Seam B - `go` shim on lane `PATH`** ([`tools/tillr-run/shims/bin/go`](../../tools/tillr-run/shims/bin/go), [`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh)): shares the `tools/tillr-run/shims/` directory and `config.env` with [the lane-shim design](tillr-lane-shims.md) and refuses ungranted `go run ... tillr-gate shards`, unnarrowed `go test ./...`, and unnarrowed `> 25`-test package runs on repository modules.

| Invocation inside a lane (`TILLR_RUN_ID` set) | Verdict | Reason |
| :--- | :--- | :--- |
| Any `go` subcommand other than `test` (except ungranted `go run ... tillr-gate shards`) | Allowed | Runs no test binary |
| `go test` with `-c`, `-list`, or `-exec true` | Allowed | Compiles or lists without running tests |
| `go test` on a module outside the repository (`$TMPDIR` / scratch fixture) | Allowed | Private fixture |
| `go test` with a narrowing `-run` pattern (not a match-all) | Allowed | Targeted selection |
| `go test` with no `-run` on one package of at most 25 top-level tests | Allowed | Bounded leaf package |
| `go test ./...` (or an equivalent wildcard rooted at the module) with no narrowing `-run` | Refused, exit `1` | Unpooled whole-module run |
| `go test ./internal/foo/bar/...` with no narrowing `-run` | Allowed when every matched package is within the configured per-package ceiling | Narrow sub-package tree, not the whole module |
| `go test` with no narrowing `-run` on one package of more than 25 top-level tests | Refused, exit `1` | Unpooled whole-suite run |

The 25-test ceiling and a module exemption are repository settings in [`.tillr.toml`](../../.tillr.toml) `[lanes]`: `whole_suite_test_ceiling` (positive integer, default `25`) and `whole_suite_modules` (repository-relative module directories, `.` for a module at the repository root, exempt by exact path from both refusals above). `tillr-run` pins both into the lane's `config.env` on every run, so a worker's environment cannot widen them. The `-run` narrowing and the grant rules in [Section 6.3](#63-single-use-grants-oq-er2) apply to every other module unchanged.

For a coverage or mutation tool such as `gremlins`, first configure the tool to run the narrow package tree it is testing (for example `./internal/ec2runner/ci/...`) so the root-module `./...` refusal is not triggered. If the tool must issue un-narrowed root-module or over-ceiling coverage commands, the approved repository-owned opt-in is an exact tracked module entry: for a repository-root Go module, `[lanes] whole_suite_modules = ["."]`. For a separate module, use its repository-relative path instead. This setting is not a worker-supplied environment bypass: `tillr-run` pins it from `.tillr.toml`, and [`OQ-ER2`](#OQ-ER2) still forbids a worker from granting itself a whole suite. Repositories that use `tillr-gate` obtain per-run whole-module permission through the loop-written single-use grant described in [Section 6.3](#63-single-use-grants-oq-er2) instead.

### 6.2 Diff-derived remedies and verification-line rewriting

Every refusal inspects the worker's edited `*_test.go` files and `$TILLR_EVIDENCE_FILE`, printing up to three concrete alternatives (`D-ER6`):

1. Compile-check every package and test file: `cd <module> && go test -exec true ./...`
2. Run every test in the edited `*_test.go` files: `cd <module> && go test ./<pkg> -run '^(TestA|TestB)$'`
3. Reproduce any failure already recorded in `$TILLR_EVIDENCE_FILE`.

At staging time, `RewriteVerification` ([`tools/tillr-drain/internal/evidencebrief/verification.go`](../../tools/tillr-drain/internal/evidencebrief/verification.go), wired in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) rewrites ungranted `go test ./...` and whole-module `tillr-gate shards` lines in `{{VERIFICATION}}` into compile-check plus targeted-test guidance so no brief orders a command the guardrail refuses (`D-ER7`).

### 6.3 Single-use grants ([OQ-ER2](#OQ-ER2))

Whole-suite runs are never self-served in lanes: no flag or environment variable (`TILLR_SHIM_BYPASS_GO_WHOLE_SUITE` is rejected) lets a worker bypass the guardrail. When an item or operator explicitly grants a whole-module run, the drain writes a single-use grant file outside the worktree (`$TILLR_LOOP_STORE/suite-grants/<run_id>/<module>.json`) naming the module, reason, and grantor. `tillr-gate shards` consumes the grant on the ordinary slot class and marks it spent so a second invocation is refused ([`tools/tillr-gate/shards/suitegrant.go`](../../tools/tillr-gate/shards/suitegrant.go)).

### 6.4 Refusal trace and operator visibility

Each refusal appends one `kind: "shim.refusal"` (`rule: "whole-suite"`) JSONL record to `$TILLR_TRACE_DIR/shim-refusals.jsonl`, fail-open on log I/O and with zero writes to `.tillr/state.db` (`D-ER8`). `tillr-trace refusals`, `tillr-trace run <id>` ([`tools/tillr-trace/shim.go`](../../tools/tillr-trace/shim.go)), and the Observatory Run Detail page (`ShimRefusalsPanel` in [`tools/tillr-view/`](../../tools/tillr-view/)) display whole-suite refusals alongside gate and trunk-proof `reused`/`executed` check counts.

---

## 7. Current values

Verified at `e8603fc98c08470a05190aca5a20b2320b62eb31`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Evidence registry root | `<git-common-dir>/tillr-gate/evidence/` (`Format: 3`: `by-key/`, `by-commit/`, `logs/`) | `tools/tillr-gate/evidence.go`, `tools/tillr-gate/memory.go` |
| Worker write-skip guard | `TILLR_RUN_ID` non-empty skips registry writes and refuses `tillr-gate forget` (`workerRun()`) | `tools/tillr-gate/evidence.go`, `tools/tillr-gate/memory.go`, `tools/tillr-gate/main.go` |
| Tombstone subcommand | `tillr-gate forget` | `tools/tillr-gate/main.go` |
| Staged worker snapshot | `$TILLR_EVIDENCE_FILE` (`<run-scratch>/evidence.json`) + `<run-scratch>/evidence-logs/` | `tools/tillr-drain/internal/evidencebrief/snapshot.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-run/run/exec.go` |
| Verification rewriter | `RewriteVerification` (normalizes ungranted `go test ./...` and whole-module `tillr-gate shards`) | `tools/tillr-drain/internal/evidencebrief/verification.go` |
| Unnarrowed package test ceiling | `25` top-level tests | `tools/tillr-run/shims/lib/go.sh` |
| Cached shard worker guard | `CheckCachedWorkerRefusal` (refuses `--cache` on in-repo modules when `TILLR_RUN_ID` is set) | `tools/tillr-gate/shards/edges.go` |
| Single-use suite grant path | `$TILLR_LOOP_STORE/suite-grants/<run_id>/<module>.json` | `tools/tillr-gate/shards/suitegrant.go` |
| Refusal trace stream | `$TILLR_TRACE_DIR/shim-refusals.jsonl` (`kind: "shim.refusal"`, `rule: "whole-suite"`) | `tools/tillr-gate/shards/suitegrant.go`, `tools/tillr-run/shims/lib/go.sh`, `tools/tillr-trace/shim.go` |

---

## 8. Why it's this way

[`OQ-ER1`](#OQ-ER1), [`OQ-ER2`](#OQ-ER2), and [`OQ-ER3`](#OQ-ER3) are the owner's rulings; `D-ER1`–`D-ER10` are designer decisions that the owner may overturn.

| ID | Ruling / rationale | Date |
| :--- | :--- | :--- |
| <a id="OQ-ER1"></a>[`OQ-ER1`](#OQ-ER1) | **Owner ruling (Option A):** Keep evidence-registry write authority strictly outside worker lanes (no agent session can mark a gate check as passed); if a workflow feels tempted to rely on in-lane proof publication (Option B), surface that as a tooling gap to fix so lanes have simple, efficient tools instead. Owner's verbatim words: *"A, and if there's a reason why we'd be tempted to go for B, we need to surface this for fixing because something else is wrong. we should be able to provide simple and efficient tools for these lanes."* Closed Phase 6 with no code changes beyond `TILLR_RUN_ID` write skipping. | 2026-12-02, owner |
| <a id="OQ-ER2"></a>[`OQ-ER2`](#OQ-ER2) | **Owner ruling:** Whole-suite runs are never self-served in lanes - compile-check for the whole module, the gate with return to the warm session for full suites, and explicit loop-written single-use item or operator grants only. | 2026-11-20, owner |
| <a id="OQ-ER3"></a>[`OQ-ER3`](#OQ-ER3) | **Owner ruling:** A contradicted check is disabled, one repair item is filed for it, and it blocks nothing: *"The correct move for a flaky test is disable it, file an item to fix it, and don't let it block anything. It is not considered green, but it also doesn't let you block other things."* Mechanism in [the gate reference](./gate.md#a-contradicted-check-is-disabled). | 2026-11-21, owner |
| <a id="D-ER1"></a>**D-ER1** | **Designer's decision (owner may overturn):** Entries are check evidence written outside a worker run on a clean checkout, or review evidence handed back to the writer and never used to skip a check; a worker's claims never enter the registry. | 2026-11-20, designer |
| <a id="D-ER2"></a>**D-ER2** | **Designer's decision (owner may overturn):** Tree checks bind to an input fingerprint and change checks to `(base, head_tree)`; observed timestamps are for ordering and audit, never wall-clock expiry. | 2026-11-20, designer |
| <a id="D-ER3"></a>**D-ER3** | **Designer's decision (owner may overturn):** Converge gate remembered passes, trunk-proof progress records, and triage output into one `Format: 3` registry directory with failing cases embedded at write time. | 2026-11-20, designer |
| <a id="D-ER4"></a>**D-ER4** | **Designer's decision (owner may overturn):** Deliver evidence to workers via per-run `$TILLR_EVIDENCE_FILE` plus a compact `## Facts carried` digest with trust wording and the three-step intermittent-failure protocol. | 2026-11-20, designer |
| <a id="D-ER5"></a>**D-ER5** | **Designer's decision (owner may overturn):** Enforce whole-suite prevention at both seams (`tillr-gate shards` and the lane `go` shim) whenever `TILLR_RUN_ID` is set. | 2026-11-20, designer |
| <a id="D-ER6"></a>**D-ER6** | **Designer's decision (owner may overturn):** Print three diff- and snapshot-derived alternatives on every whole-suite refusal (`go test -exec true ./...`, targeted `-run` for edited `*_test.go` files, and any staged reproduce command). | 2026-11-20, designer |
| <a id="D-ER7"></a>**D-ER7** | **Designer's decision (owner may overturn):** Rewrite ungranted whole-suite verification lines at staging time so briefs never order a command the guardrail refuses. | 2026-11-20, designer |
| <a id="D-ER8"></a>**D-ER8** | **Designer's decision (owner may overturn):** Append refusals to `$TILLR_TRACE_DIR/shim-refusals.jsonl` without touching `.tillr/state.db`, and surface them alongside gate/proof `reused`/`executed` counts in `tillr-trace` and Observatory. | 2026-11-20, designer |
| <a id="D-ER9"></a>**D-ER9** | **Designer's decision (owner may overturn):** Refuse `tillr-gate shards --cache` on repository modules whenever `TILLR_RUN_ID` is set, reading it before child env scrubbing while allowing external fixtures. | 2026-11-23, designer |
| <a id="D-ER10"></a>**D-ER10** | **Designer's decision (owner may overturn):** Aligned implementation slices with the Go shard runner and decomposed `drain` packages, unblocking Phases 1–5 while narrowing [`OQ-ER1`](#OQ-ER1)'s hold to Phase 6 (subsequently closed as Option A). | 2026-11-28, designer |
