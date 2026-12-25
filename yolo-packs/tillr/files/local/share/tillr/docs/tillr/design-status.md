---
title: "tillr designs: what is built, what is designed, and what is still open"
status: accepted
stage: CURRENT
tags: [tillr, index, status, design]
summary: "The one page to read first about tillr: every design and reference document, what each covers, and whether it is built, partly built, designed, open or parked. It also declares which documents the tillr pack delivers to other workspaces."
---

# tillr designs: what is built, what is designed, and what is still open

> **Delivered copy.** This is `docs/tillr/design-status.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/design-status.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

One row per document under `docs/design`, `docs/reference` and `docs/tillr`. Each status is the
one the document states for itself, in its frontmatter and its status paragraph, and the document
names the code or the command behind it. The state of a queued item is the store's to report:
`tillr drain status` and `tillr view` answer for the present moment.

## Read this first

**What tillr is.** tillr is work-queue tooling: command-line programs over one SQLite database,
the **store**. Work is tracked as **items**: an item is one piece of work under one id, with one
deliverable and one ending ([the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#1-what-an-item-is)
defines it and every other word here). A loop, the **drain**, plans which item is ready, runs an
agent for it in a **lane** (a leased slot with its own git worktree), checks the result with the
**gate**, and puts one commit per item on the trunk with the **lander**. Each item has a
**fence**, the paths it may change, and **criteria**, the testable conditions its verdict is
judged against. An `OQ-` id names an open question only the owner rules on; a `D-` id names a
designer's decision the owner may overturn.

The code is machinery for landing changes in a Git repository. The direction is to separate it
into general machinery of queues and graphs,
[**the core**](../design/tillr-core-and-git-landing.md), and one **charter** per use on top of
it, the first being **the `git-landing` charter**
([OQ-VO4](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#OQ-VO4), [OQ-VO5](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#OQ-VO5)).
The code and its flags say "definition" for a charter.

**If you are reading this in another workspace,** you are reading the copy the tillr pack
delivered to `~/.local/share/tillr/docs/tillr/design-status.md`. It is a snapshot of one commit,
named in its banner and in `~/.local/share/tillr/docs/snapshot.json`. Every document below marked
`shipped` sits beside it at the same repository path, and the module READMEs sit at
`~/.local/share/tillr/<module>/README.md` beside the source they describe. A link to anything that
was not delivered points at the repository.

**How to read the status column.**

- **Built:** the tree does what the document says; a reference under `docs/reference` is kept true
  to the code it names.
- **Partly built:** part is in the tree. The document's status paragraph says which part, and
  names what is not.
- **Designed, not built:** no question waits on the owner, and the build has not started.
  Designer's decisions in its ledger may still be overturned.
- **Open questions:** the design waits on the owner's rulings, named by question id. Nothing in it
  is promised until those are ruled.
- **Parked:** on [the roadmap's Icebox](../roadmap.md#icebox). Nothing is being built, and its
  questions are blocked until it is picked up.

**What is stable to build on.** tillr's seam for another program is processes and records: each
face (one subcommand of one program) reads and writes versioned JSON records, and its exit code is
the contract. Go packages and the store's tables are not a supported interface. Which faces and
records another program may rely on is
[Section 2, "The contract between tillr and a consumer"](../reference/tillr-separable-parts.md#2-the-contract-between-tillr-and-a-consumer),
whose first part is [the stable surface](../reference/tillr-separable-parts.md#21-the-stable-surface)
and whose second is
[what is internal](../reference/tillr-separable-parts.md#22-what-is-internal-and-may-change-daily).

**Reading order for an agent from another project:**

1. This page, "Read this first".
2. [What tillr promises a consumer](../reference/tillr-separable-parts.md):
   ["For a consumer's agent"](../reference/tillr-separable-parts.md#for-a-consumers-agent), the
   contract in Section 2, and
   [Section 7](../reference/tillr-separable-parts.md#7-a-consumers-requests-and-the-state-of-each),
   which maps each request a consumer made to what the tree does.
3. [The core and the `git-landing` charter](../design/tillr-core-and-git-landing.md):
   [Section 5](../design/tillr-core-and-git-landing.md#5-the-extension-points), the extension
   points, and
   [Section 8](../design/tillr-core-and-git-landing.md#8-building-it-the-owners-go-ahead-and-the-working-choices),
   what is built and the units that are not.
4. [The definition package's README](../../tillr/definition/README.md) and the worked
   example beside it, `tools/tillr/examples/recorded-verdict/`, which runs a store that lands
   nothing from an empty directory.

**How to ask for something.** Write the request in a document in your own repository, one
numbered request per entry with the case that needs it, and ask the owner to relay it
([how requests and answers travel](../reference/tillr-separable-parts.md#24-how-requests-and-answers-travel)).
A request that cuts against a settled ruling gets a reason and the ruling's id.

## How the pieces fit

Fifteen directories under `tools/`. The umbrella `tillr` dispatches to the `tillr-<noun>`
programs, and each of those also runs alone with an explicit `--store`. The pack delivers eight
programs: `tillr` and the store, item, run, drain, gate, land and view programs. The
`tillr-operating` skill, delivered with the pack, says how they compose across the loop's steps.

| Piece | What it does | Status | Pack |
| :--- | :--- | :--- | :--- |
| [tillr-store](../../tillr-store/README.md) | Creates, migrates and checks the SQLite store every other program writes. | Built | shipped |
| [tillr-item](../../tillr-item/README.md) | Items, their states, criteria, verdicts and decisions; `sync` reads item blocks from tracked Markdown under `docs/`. | Built | shipped |
| [tillr-run](../../tillr-run/README.md) | Runs one agent or command in a lane under a lease and records its end cause and usage; one adapter per backend. | Built | shipped |
| [tillr-drain](../../tillr-drain/README.md) | The loop: plans, stages lanes, dispatches runs, judges candidates, lands, and says why each item waits. | Built | shipped |
| [tillr-gate](../../tillr-gate/README.md) | Runs the declared checks against a candidate, with budgets and remembered results. | Built | shipped |
| [tillr-land](../../tillr-land/README.md) | Squashes a gated candidate onto the trunk as one commit under the land lock. | Built | shipped |
| [tillr-view](../../tillr-view/README.md) | Read-only faces over the store, and `serve`, the observatory web page. | Built | shipped |
| [tillr (dispatcher)](../../tillr-cli/README.md) | `tillr <noun> <face>` forwards to the `tillr-<noun>` programs. | Built | shipped |
| [loop adapter](../../tillr-loop/README.md) | The `git-landing` charter's hook program: this repository's glue between the drain and its gate and lander. | Built | shipped |
| [tillr-trace](../../tillr-trace/README.md) | Records the commands a run starts, through a shell shim the run adapters set, and answers questions from those records. | Partly built ([session recording](../design/session-recording.md)) | shipped |
| [`tools/tillr`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/) | The shared library: the store opener, records, exit codes, settings, the watch rules and the [definition package](../../tillr/definition/README.md). | Built | |
| [`tools/tillr-watch`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/) | Standing alert rules over the store ([the watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md)). | Partly built | |
| [`tools/tillr-roll`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-roll/) | The Go roller builds and installs new binaries; the keeper (`tillr-drain keep`) lives in [`tools/tillr-drain/keep/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/keep/). | Built | |
| [`tools/gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/) | This repository's own check declarations and gate scripts ([the gate reference](../reference/gate.md)). | Built | |
| [`tools/observatory`](https://github.com/mschulkind-oss/tillr/blob/main/tools/observatory/) | `run.sh`, which builds and serves the observatory for this checkout. | Built | |

## References: how the built system works

Each reference describes code that is in the tree and names it in its `covers` list.

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [Authority, not approval](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/authority-not-approval.md) | Who may decide what: mechanical, delegated or the owner's; what the owner is asked; and that a judge is never the agent whose work is judged. | Built; each rule names its enforcement or says it has none | not shipped |
| [Consumer contract](../reference/tillr-consumer-contract.md) | Stable consumer surface (CLI faces, explicit-store flags, exit codes `0..5`, `record.Envelope` v1, record kinds, `tillr run exec` environment, lane-name aliases), internal boundaries, and dated `Changes` feed. | Built | shipped |
| [What tillr promises a consumer](../reference/tillr-separable-parts.md) | Boundary rationale, consumer-request record (`R2-1`–`R3-10`), 2026-11-17 graph-change ruling, request/answer protocol, and consumer stability promises ([`OQ-FQ7`](../design/tillr-autoqa.md#OQ-FQ7) and [`OQ-FQ8`](../design/tillr-autoqa.md#OQ-FQ8) moved to [AutoQA](../design/tillr-autoqa.md#62-open-questions)). | Built (`s1`–`s5`: `7aca104c`, `e375b693`, `c988c8df`, `a3f0cb26`, `d6454051`) | shipped |
| [Gate](../reference/gate.md) | Check declarations, the fast tier before the merge and the heavy proof after it, remembered passes, the trunk fixer's gate and upstream drift. | Built | shipped |
| [Gate check rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-check-rules.md) | A red is read once, a check asserts what was recorded, a set-aside check is named and counted, and a cited commit is reachable or marked. | Built | not shipped |
| [Goldfish CLI anti-rot](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/goldfish-cli-anti-rot.md) | Repository-root `goldfish.json` probes across `statemap` and all fourteen `tillr*` binaries, fast manifest validation (`TestGoldfishManifestValid` with scoped Landlock read edges), build-tagged two-layer black-box verification (`TestGoldfishCLIAntiRot`, unconditional Layer A pure-Go probes plus optional Layer B `goldfish check --level N`), and the heavy `goldfish-cli` gate check (`D-GAR1`–`D-GAR6`). | Built | not shipped |
| [Gate non-ancestor precondition](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md) | Broadened pre-gate ancestry guard (`replayOffBaseCandidate`, `verifyPreGateAncestry`) replaying off-base candidates onto `base_sha` where safe or holding disallowed-replay pairs as `candidate-record-mismatch`, plus defense-in-depth classification of `tillr-gate` exit `4` (`--base must resolve to an ancestor of --head`) via `GateOutcome.PreconditionError` without `acquitInstalledGateFault` or `gate-no-verdict` loops. | Built | not shipped |
| [Detached gate supervisor path normalization](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/detached-gate-abs-paths.md) | `filepath.Abs` normalization of `--root`, resolved `--store`, and non-empty `--lane-root` in `loopFace`, plus defensive normalization of `s.Root`, `s.Store`, `candidate.Worktree`, `gateDir`, `specPath`, `cmd.Dir`, non-empty `detachedGateSpec` path fields, and `root`-derived gate output env paths in `ProcessSteps.startOrAttachDetachedGate` before spawning `--tillr-gate-supervisor` inside `candidate.Worktree` (`D-DGA1`–`D-DGA3`). | Built | not shipped |
| [Gate test capacity](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md) | Kernel work-conserving scheduling across four priority classes (`nice` levels, startup cgroup v2 probe, and `GOMAXPROCS` left unset), per-invocation `go test` fan-out (`-p`, `-parallel`), single-test shard hygiene, `TILLR_SHARDS_SCRATCH`, and live `drain.load-summary` / `drain.oom-kill` telemetry. | Built | not shipped |
| [Landlock `GOCACHE` isolation](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/landlock-gocache-isolation.md) | Kernel-enforced `ReadOnly` shared `GOCACHE` in `landlock.BuildPolicy`, boundary-only `Policy.ChildEnv` isolation in `landlock.Exec` (`<scratch>/go-cache`), and the stdlib-only `tillr-gate gocache-overlay` `GOCACHEPROG` read-through helper preventing `EACCES` `modindex` poisoning. | Built | not shipped |
| [Load-invariant test budgets and slowness profiling](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md) | Repo-configurable `test_budgets` and `pre_gate_budget_ms` dividing line in `gate-policy.json`, kernel CPU accounting (`perf_event_open` and delegated cgroup v2 `cpu.stat`), diff-scoped structural AST checks, `gate.slowness-profile.json`, `tillr-trace slow` / Observatory `/api/v1/runs/{id}/slow`, and deduplicated `slow-check-<slug>` drift maintenance with over-budget package throttling. | Built | not shipped |
| [Fast-gate runtime](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/fast-gate-runtime.md) | Shared `repo-gate`/`tillr-gate` test binaries, `BypassGitShimEnv`, parallelized `change-checks-test`, `GOMAXPROCS=2` and `-toolexec` link deduplication in `go-affected`, lazy `sync.Once` CLI test binaries (`tools/tillr/testbin`), AST-based parity tests, leaf `tillr-store` schema packages with narrowed `go-test-edges.json`/`change-checks-test.json` reads, duration-based shard sizing over 176 Go packages, and baseline runqueue-wait measurements. | Built | not shipped |
| [Heavy-gate decoupling and release mode](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/heavy-gate-decoupling-and-release-mode.md) | Calm heavy-suite cadence (`120m` / `30` landings), snapshot proof completion without ordinary-landing supersession (`NoSupersedeOrdinary`), decoupled normal-mode `heavy-repair-*` and `OBSTACLE: trunk` routing, two-stage `tillr-drain release-mode` (`--stop-after` cutoff and `--enable` stabilization with `ReasonReleaseMode` planner holds), and explicit `[push] what` modes (`after-land` / `after-post-gate`). | Built | not shipped |
| [Trunk-proof per-test disabling](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md) | Immediate per-test disabling in the trunk proof, the tracked `[gate] disabled_tests` list, one repair job per proof run, `tillr item sync` coverage, the one-run repair gate, status views, and `[push] hold_while_disabled`. | Built | not shipped |
| [Trunk-proof quarantine commit anti-cascade guard](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-quarantine-cascade.md) | Shared `heavy.IsTrunkProofDisableCommit` trailer predicate (`Tillr-Disabled-By: trunk-proof`), heavy proof scheduling skips (`heavycadence.ShouldRun`, `heavycadence.CheckDue`, `HeavyRunner.RunAttempt`), and defense-in-depth refusal in `Loop.landDisabledTests` preventing cascading quarantine commits and `fixer-main-*` filings (`D-TPQC1`–`D-TPQC4`). | Built | not shipped |
| [Evidence registry and suite guardrail](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md) | Shared `Format: 3` input-bound evidence registry under `<git-common-dir>/tillr-gate/evidence/`, cross-stage reuse across gate, fixer gate, trunk proof, and base replay, per-run `$TILLR_EVIDENCE_FILE` staging with `## Facts carried` trust wording, two-seam whole-suite guardrail (`tillr-gate shards` + lane `go` shim) with single-use grants, and refusal/reuse visibility in `tillr-trace` and Observatory. | Built | not shipped |
| [Item graphs](../reference/tillr-item-graphs.md) | Tracked JSON workflows expanded into finite graphs of agent and command nodes, bounded mid-run proposals, evaluator nodes and graph exits. | Built | shipped |
| [Non-landing workflow machinery](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-non-landing-workflow-gaps.md) | Plain-directory host and per-node boundary snapshots (`TakePlainBoundary`), digest-bound `exit.evaluator_slot` before `complete-item`, skippable command preconditions (exit `77`) with optional inputs, shared `/proc` dead-PID liveness (`P6`), and charter `release-run` hooks (`run-release-failed`). | Built | not shipped |
| [Plan step skip and overlapping pieces](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md) | Split parts pinned to `single-worker@v1` with exact-file static claims skipping `classify`, zero-question `DECIDED` designs dispatching without `needs-companion-plan-slice` while holding on `waits-on-pieces` once current, and overlapping `build-pieces@v1` proposals collapsing to one `build`. | Built | not shipped |
| [Item states](../reference/tillr-item-states.md) | The item states and frozen criteria. | Built | shipped |
| [Owed live-environment proof](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md) | `live-run` criterion class (`live_check`), post-landing owed-proof surfaces across `tillr-view waiting` and Observatory (`OwedProofBand`, dependent chips/badges), `tier: "live"` checks under capacity-1 per-environment leases (`internal/liverun`) with tip coalescing and bisection, `blocked_by` holding / `after` flagging, and atomic forward-repair reopen on failure. | Built | not shipped |
| [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md) | Verdict authority and evaluator rulebook, six stored item states and derived holds, worker and design run endings, obstacle routing, no-fallback alarms, and read-only boundary return. | Built | shipped |
| [Criterion repair](../reference/criterion-repair.md) | Append-only `item_criterion_supersessions` store and `tillr item supersede` CLI, judge brief replacement display and stale in-flight verdict invalidation, `judge-defective` routing to the design seat, and Observatory item-page supersession display. | Built | shipped |
| [Queue persistence](../reference/tillr-queue-persistence.md) | Item blocks in tracked Markdown and `tillr item sync`, roadmap placement, what stays private to the store, and landing receipts without commit trailers. | Built | shipped |
| [Convergence](../reference/tillr-convergence.md) | Rebuilding the queue from documents, hold classes and movers, cause statements, the dispatch stop on one failure across unrelated items, and derived copies regenerated before the gate. | Built | shipped |
| [Design graduation criterion roadmap target resolution](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/graduation-criterion-roadmap-path.md) | Deriving the roadmap target label in synthesized `item-graduate-design-<slug>` `c1` criteria from explicit `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps` (`configuredRoadmaps`, `graduationRoadmapTarget`) with `"the repository roadmap"` fallback and existing-item idempotency (`D-GCR1`, `D-GCR2`). | Built | not shipped |
| [Per-step question holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md) | An unanswered question holds only the companion-plan tasks that depend on its answer, recorded in `<topic>-plan.md` and `.tillr/state.db` with zero new design markup, skill-free discovery (`[sync] design_dirs` and `"reference"` / `excludedSections`), unmarked prose waits, `wait-question` overrides, worker-brief guards, post-answer reconciliation, and partly-built queue/`why`/roadmap views. | Built | not shipped |
| [Document dependencies and question blockers](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md) | Structured question blockers (`target` vs `external`), prefix-agnostic `depends-on` question fragments, non-holding whole-document trunk-diff designer notices, and explicit cycle and missing-target diagnostics across `vantage`, `tillr-drain`, `tillr-item`, `tillr-view`, and the observatory UI. | Built | not shipped |
| [Drain successor](../reference/tillr-drain-successor.md) | The per-item successor function, derived positions, clock-free identities and the trigger-driven loop. | Built | shipped |
| [Settled-decision conflicts](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-settled-decision-conflicts.md) | Closed settled-decision index over active store decisions and tracked Markdown ledgers, first-conflict design-seat bypass (`operator` when attended, `owner` when unattended), immediate foreground watch alert, retry conflict closure, and side-by-side request/decision surfacing across `why`, `waiting`, `show`, and Observatory. | Built | not shipped |
| [Request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md) | Append-only design-seat amendments beside saved request words, flaw catalog (`F1`–`F7`), worker left-undone lists, transactional case deferrals with owner-only release, pre-worker filing flaw reader ([`OQ-RA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md#8-why-its-this-way)), filing-time declared-path deny-list check (`D-RA13`), and audited in-place editing of open items with active-run cancellation ([`OQ-RA2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md#8-why-its-this-way)). | Built | not shipped |
| [Build-commit continuation](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-build-commit.md) | How the drain continues a build run that exits with uncommitted fenced work until it commits or repeats. | Built | not shipped |
| [Worker outside work](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-worker-outside-work.md) | Mid-run and run-end worker surfacing with two choices (`surface-and-continue` batched to `SeatTriage` after item completion, and `surface-and-block-self` with deduplicated prerequisite filing, cycle/depth guards, `saved_ref` snapshots, and clean-checkout auto-resume). | Built | not shipped |
| [Run wall](../reference/run-wall-ruling.md) | No default wall-clock limit on a run; a committed candidate is judged whatever the wall says. | Built | shipped |
| [Restart](../reference/tillr-restart.md) | Restart requests, in-place replacement of the loop and the server, session pause and continuation, `.tillr.toml`, and roll and push after landings. | Built | shipped |
| [Repository-declared lane environment variables](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-lane-env.md) | Trunk-only `[lanes.env]` declarations in `.tillr.toml`, bounded single-pass `${VAR}` / `${VAR:-default}` caller interpolation before scratch replacement, reserved/credential key denylist across `--check`/gate/live-reload/`Exec`, `TILLR_REPO_ROOT` propagation, and `## Facts carried` brief summary. | Built | not shipped |
| [Repository-declared shared install paths](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-shared-install-paths.md) | Trunk `.tillr.toml` `[lanes] protected_paths` (`lanes.protected_paths`) via `settings.Read`/`ReadLaneProtectedPaths`, per-run canonical resolution (`ResolveProtectedPaths`) pinned into read-only `config.env` (`TILLR_PROTECTED_PATHS`), live reload, and preventative `paths.sh` enforcement across `install`, `cp`, `mv`, `ln`, `rm`, and `truncate` (`D-SIP1`). | Built | not shipped |
| [Working methods](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md) | Tracked `config/tillr/working-methods.md` synced into `.tillr/state.db` alongside post-landing `run-staged` methods from `land`/`no_change`/`WORKING-METHODS:`, bounded `2 KiB` `{{METHOD}}` brief injection with `working_method_deliveries`, pre-hold `OBSTACLE: tooling` interception (`ANSWER: obstacle-answer` / pinned continuation) with single-turn defect escalation, event-driven retirement, `tillr drain method` CLI, and Observatory counters. | Built | not shipped |
| [Refused push](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md) | What the drain does when an automatic push does not complete: the kinds of refusal, and replaying unpublished landings onto a moved remote. | Built | not shipped |
| [Shared-path serialization](../reference/tillr-shared-path-serialization.md) | Exact-file path claims, first-write base refresh, `do-it-now` retirement, path-filtered pre-gate mechanical rebase, and same-owner examination lease reclamation (pre-dispatch `shared-path-held` holds removed in `f2217ef5`). | Built | shipped |
| [Started-item step dispatch order](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md) | Priority-class ready-step precedence (`StepVerify` > `StepWork` > `StepUnstarted`) with work-conserving skip, transition-only pass-over recording (`ready_step_holds`, `drain.ready-step-held`), and live/historical surfacing across `tillr-drain why`, `tillr-view waiting`, and Observatory item history. | Built | not shipped |
| [Green-trunk worker rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md) | Monotonic `<lane>/trunk-green.json` notices on unproved or red bases, adapter turn-gap hooks and `obstacle(kind: "trunk")` guards, preventative lane `git rebase` shim, `tillr-run lane-rebase` with `rebased-base.json` and `NodeBaseSHA` mapping, and pre-gate / between-node rebase. | Built | not shipped |
| [Verifier judgment across a clean loop rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md) | Carrying completed passing `JudgeReceipt`s across clean loop-made rebases onto a newer trunk so only the gate runs on the rebased candidate, bound by `JudgedBase`, Git run pins, and worktree-free three-way `git merge-tree` equivalence (`RebasePreservesTree`) at verify, pre-landing, and landing-record sites. | Built | not shipped |
| [Trunk history rewrite](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-trunk-history-rewrite.md) | Carrying `.tillr/state.db`, waiting candidates, worktrees, `refs/tillr/*`, and `refs/tillr/green` across pre-publish trunk rewrites (`tillr drain rewrite-history --commit-map`), plus queue snapshot `tillr item export` / `import`. | Built | not shipped |
| [Store contention](../reference/tillr-store-contention.md) | The lander's write boundary and tracing who holds the store's writer. | Built | shipped |
| [RAM-backed `/tmp` and scratch bounds](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md) | Per-execution `/tmp` bounding and lifeline/startup sweeps, stripped/deduplicated Go shards and shrunk test fixtures, `NODE_DISABLE_COMPILE_CACHE=1`, notify `.sock.lock` cleanup, ephemeral workspace scratch on `/tmp` with bounded failure artifacts, and the `2 GiB` ceiling on `drain.tmp-usage` / `drain-tmp-usage-high` (`ephemeral_storage = "tmpfs"` waits on the separate repository's `yolo-jail.toml`). | Built | not shipped |
| [Designer sessions](../reference/tillr-designer-sessions.md) | Review-comment intake, one design session per document, session selection and compaction, and reply delivery. | Built | shipped |
| [Owner review comments](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md) | Standing rule for owner review comments, FIFO `comment` track at `desk-<doc>` with express-borrowing capacity, native `tools/tillr/docquestions` reader, narrow `ReviewAdapter` seam, `tillr item comment` CLI, and post-save canonical reply receipts. | Built | not shipped |
| [Design-to-planning transition](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-design-to-planning-transition.md) | Automatic zero-question transition to `DECIDED` planning, dual design registration and reopening, pre-landing companion-plan validation (`--check-plan`), synchronous slice filing and `BUILT` completion passes, binary review-comment settlement, and in-flight piece handling under late comments. | Built | not shipped |
| [Post-land sync reconciliation for design-to-plan promotion](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/post-land-sync-design-promotion.md) | Clearing `l.syncedSHA` under `l.actors.SyncMu` in `Loop.syncPostLanding` before `l.refreshDocuments` and invoking `syncPostLanding` in `Loop.recoverJudgePublication` so a concurrent `startSyncActor` pass at `trunkAfter` cannot suppress post-land reopening of mirrored `item-design-*` items to `state=in-queue`, `seat=plan`. | Built | not shipped |
| [Conflict answer check](../reference/tillr-conflict-answer-check.md) | Two-stage `conflict-answer@v1` workflow (`answer` on `design` -> `check` on `review`) auditing code, type, decoder, hook, and tracked-config claims before a conflict answer lands. | Built | shipped |
| [Conflict-answer `write_scope` base](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/conflict-answer-write-scope-base.md) | Binding `conflict-answer@v1` `worker_session.node_base_sha` to the actual checked-out commit across `planner.planItems` and `stageDispatches`, plus ancestor-safe and resume-merge-safe guards in `fenceDiffBase`, `conflictAnswerDiffBase`, `conflictAnswerSettlementBase`, `settleNodeFormat`, `settleConflictAnswerMechanical`, `check` verdict validation, and owner-question settlement (`D-CAW1`–`D-CAW4`). | Built | not shipped |
| [Board utilities](../reference/board-utilities.md) | Seven utilities over one shared SQLite substrate (`store`, `item`, `land`, `drain`, `run`, `gate`, `view`), each runnable alone and joined by versioned records and an event log. | Built | shipped |
| [Claude backend](../reference/tillr-claude-backend.md) | The `run-claude` adapter: what a headless run loads, what a seat may use, and waiting when the subscription window is spent. | Built | shipped |
| [The landing call](../reference/tillr-landing-call.md) | Suspended `land`, `obstacle`, and `no_change` tool calls across pi, Claude Code, and `native`, `call.*` lifecycle (`call.landed` until `refs/tillr/green` proves or revert answers), conflict/revert branch return, compaction call guard, `tillr-view` call states, and [`OQ-LC1`](../reference/tillr-landing-call.md#OQ-LC1) idle-until-proven retention. | Built | shipped |
| [Declared cheap offer checks](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-offer-checks.md) | Seconds-long `[gate] checks_dir` checks selected by `tillr-gate checks --offer` (`isOfferCheck`, `"offer": true` / `false`, `OfferCheckItemCapMS = 10000`), in-session `tillr-run offer-check` refusal across `pi`, Claude Code, and `native` with same-SHA `offer_refused` short-circuiting and `unknown` pass-through, worker-lane evidence-registry write suppression ([`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), `run.offer-check` telemetry without gate refusals, and `drain-architecture.json`. | Built | not shipped |
| [Quota profile switching](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-quota-profile-switching.md) | Ordered named seat-profile lists, shared quota pools, quota-only automatic switching, mid-attempt `quota_pauses` handoff, timer-free switch-back, and CLI/Observatory visibility. | Built | not shipped |
| [Backend adapters and the Muse backend](../reference/tillr-muse-backend.md) | The adapter contract, the staged brief, the report header, write-boundary snapshots and seat failover. | Built; no seat dispatches to the Muse adapter | shipped |
| [Distribution](../reference/tillr-distribution.md) | One pack, eight programs on `PATH` built from delivered source, and the documentation split. | Built | shipped |
| [Observatory truthfulness and primitives](../reference/observatory-design.md) | What a drain records for a read-only server, provenance marks, three-way states, named absences and count parity between commands and HTTP. | Built | shipped |
| [Observatory pages and read faces](../reference/observatory-redesign.md) | Linked entity pages, the read faces and routes, waiting classes, the run span waterfall, and usage without prices. | Built | shipped |
| [Observatory actions](../reference/observatory-actions.md) | Reordering the queue, saving an idea, and the HTTP write routes. | Built | shipped |
| [Alert workflow](../reference/tillr-watch-alert-workflow.md) | Mandatory alert investigation, closed settlement outcomes (`silence`, `fix-rule`, `fix-fault`, `external-fix`, `no-change`), variable-scoped `watch_silences`, bidirectional `alert_item_links`, and Observatory alert faces. | Built | shipped |
| [Alert deduplication and reminder lifecycle](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) | In-place unsettled episode reuse (`occurrence_count`), item-linked quiet periods and immediate re-wake triggers (`evaluateItemQuietState`), resolved-history wake suppression, owner-level coalesced reminders (`last_reminder_batch_at`), post-landing auto-settlement, and queue routing of uninvestigated resolved alerts (`alertroute`). | Built | not shipped |
| [Alert triage seat](../reference/tillr-alert-triage-seat.md) | Read-only `SeatTriage` inside tillr, `triage_guard` boundary, receiver-lease fallback to waiting foreground watchers, and upward escalation for alerts triage cannot settle. | Built | shipped |
| [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md) | Versioned whale operating contract (`tillr operator contract`), mandatory binary `delivery.remediation` (`auto-item` vs. `escalate`) with liveness lint and deduplicated filing, three-rung meta-alarm escalation ladder, unified read-only briefing (`tillr operator brief --json`) with exit-`2` degraded mode, and native repeated-tool-call stall detection. | Built | shipped |
| [Composable audit loops](../reference/composable-audit-loops.md) | Pluggable `config/tillr/loops/*.json` meta-loops (audit, brainstorm brief, check-in, watch response, deep dive) attached to any charter. | Built (`cal1`–`cal5`) | shipped |
| [Skip gate on objection ending](../reference/skip-gate-on-objection-ending.md) | A writer run whose `stated_ending` is `objection` skips the gate and `judge-fresh` in `Loop.settle` and `Loop.settleNodeFormat`. | Built on `main` (`5c4477ef`) | shipped |
| [Fast gate same-tool proof misses](../reference/fast-gate-same-tool-proof-misses.md) | Why five 2026-11-27 landings passed the fast gate and failed the trunk proof in the tool they changed. | Built (completion audit 2026-12-08) | shipped |
| [Gate test caching](../reference/gate-test-caching.md) | Content-keyed Go test verdict caching across gate, proof and replay contexts, with the Landlock boundary. | Built (`gc1`–`gc7`) | shipped |
| [statemap](../reference/statemap.md) | Standalone `.sm` transition-graph verifier, Markdown and Mermaid exporter, and Go router generator. | Built (`sm-dsl-1`–`sm-dsl-5` in `tools/statemap`) | shipped |
| [tillr-drain package decomposition](../reference/tillr-drain-package-decomposition.md) | Extraction of `tools/tillr-drain/drain` into `internal/*` packages across Waves 1–16b. | Built (completion audit 2026-12-08) | shipped |
| [Trunk conflict cost](../reference/tillr-trunk-conflict-cost.md) | Measured cost of trunk conflict refusals and the three build tasks `tcc1`–`tcc3`. | Built (`tcc1`–`tcc3`) | shipped |
| [Trunk fixer scoping and pre-dispatch briefing](../reference/trunk-fixer-scoping-pre-dispatch-and-briefing.md) | Single-cause fixer scoping, pre-dispatch tip verification, and cross-fixer briefs (`tfs-s1`–`tfs-s5`). | Built (completion audit 2026-12-08) | shipped |
| [Watch exempt for sync-design resolved-elsewhere](../reference/watch-exempt-sync-design-resolved-elsewhere.md) | `item.intake_source` projection and the exemption for normal doc-stage completions in `drain-resolved-elsewhere-after-run`. | Built (`resd1`, `9bf4e592`) | shipped |

## Designs: direction, vocabulary and principles

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [The core and the `git-landing` charter](../design/tillr-core-and-git-landing.md) | tillr as a core of queues and graphs with one charter per use; where the Git-landing assumption is still wired in; the extension points; the unbuilt units. | Partly built: the charter file, the store that records it and a charter that lands nothing | shipped |
| [The vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md) | One meaning for each word: item, node, run, session, worktree, and the words that are retired. | Partly built: the deny-list that replaces per-item fences and the `git-landing` name | not shipped |
| [Landing principles](../design/landing-principles.md) | The durable landing rulings, the measurement behind each, and what enforces it. | Built; each principle says what is not enforced | shipped |
| [The momentum principle](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/momentum-principle.md) | The pile is the only throttle: no tick budget, spend ceiling or artificial pause. | Built: a standing ruling | not shipped |
| [The graph is the path](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md) | Every act on an item is a node of its graph, and one pure function decides what comes next. | Partly built: the static workflow machinery | not shipped |
| [Unattended drain](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/unattended-drain.md) | Eight rules that let the drain run a night alone, each with a mechanism and a scenario. | Partly built | not shipped |
| [Who made the decisions](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md) | The owner's rulings on decisions agents made, the questions of that kind still open, and the rule for recording a decision. | Open questions: [OQ-PR6](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR6), [OQ-PR7](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR7), [OQ-PR9](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR9) to [OQ-PR11](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR11), [OQ-PR15](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR15), [OQ-PR16](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR16), [OQ-PR18](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR18), [OQ-PR19](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR19) | not shipped |

## Designs: items, intake and judging

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [Failure diagnosis](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-failure-diagnosis.md) | Failure fingerprinting, fleet recurrence tripping, pre-admission probes, and diagnosis tickets (extracted from Judge and lifecycle). | Designed, not built (sequenced after landing velocity) | not shipped |
| [Intake paths](../design/tillr-intake-paths.md) | Each way work enters ends in one stored item record; says what retiring the item comments removes from intake and what a saved idea's turn produces afterwards. | Partly built: the doors, `items.intake_source` (`in1`–`in2`), and charter `intake_sources` enforcement (`in5`) are built; id-prefix reader cleanup, triage-route retirement, and idea-turn update (`in3`–`in4`) remain | shipped |
| [Idea pipeline](../design/tillr-idea-pipeline.md) | How a sentence the owner types becomes ranked work through scouting, design and a fenced build. | Partly built: intake, the question hold and the design turn; item kinds and lineage are not | shipped |
| [Provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md) | An idea lands as a provisional design within minutes and is worked later. | Open questions: [OQ-PD1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD1) to [OQ-PD4](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD4) | not shipped |
| [The queue mirrors the designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md) | One queue item per unfinished design the roadmap routes, with build steps in a companion plan. | Partly built: Slices 1–4 (roadmap mirroring, task import/question holds, finished-item reopening, and `waits-on-pieces`/`BUILT` completion) are built; Slice 5's comment migration and deletion remains | not shipped |
| [Early design landing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-early-design-landing.md) | A question and its design reach the trunk ahead of their item, with nothing rebased. | Built apart from giving an item up: `document_paths`, `landings.kind`, early cuts with merge take-in and non-blocking resume, post-gate compliance and live-design audit, and the `tillr-view` early-landing display; [OQ-EL3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-early-design-landing.md#OQ-EL3) is blocked | not shipped |
| [Item split](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md) | An oversized item lands in parts: what is accepted lands, and what is objected to goes back alone. | Partly built: three of twelve slices | not shipped |
| [Scheduled items](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks.md) | A due time and a recurrence on the item; an item not yet due is not ready, with no daemon. | Designed, not built | not shipped |
| [The escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md) | A lane that finds its plan or design wrong records the conflict and routes it to a seat with authority. | Partly built in a narrower shape; its seven questions await the owner | not shipped |
| [Operator decisions inside tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md) | Seven kinds of hand action by the operator, and who inside tillr takes each. | Open questions: [OQ-OD1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD1) to [OQ-OD3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD3) | not shipped |

## Designs: review and compliance

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [A review before every code landing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md) | An agent that did not write the change reads the diff before it lands and checks it against the item. | Partly built: `[review]` scope, post-gate diff review, return routing and repeated-objection owner stops; unified criterion retirement and view/`why` surfacing are not; [OQ-DR3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#OQ-DR3) is blocked | not shipped |
| [The compliance officer](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-design-document-check.md) | One cheap read-only agent checks the files an item is about to commit against the written policies registered for them. | Partly built: layered rulebooks, multi-policy post-gate runs on final and early landings, advisory/build-phase routing, and repeat stops are built; [OQ-RJ5](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#OQ-RJ5) is settled to built-in Option A, but `implementation-plan-style` registration (`rj6`), view counts, spend measurement, and the explicit graphpolicy node remain unbuilt | not shipped |
| [Review rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md) | Which rulebooks apply, which projects get landing review, and when plans and designs are checked. | Partly built: `[review]` scope, shipped/repository rulebooks, plan readiness, design audit, and post-gate routing are built, and the `rj5` tool READMEs landed in `eaed7ad8`; [OQ-RJ5](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#OQ-RJ5) is settled to built-in Option A, but `implementation-plan-style` registration (`rj6`) remains unbuilt | not shipped |

## Designs: the drain, runs and backends

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [Planning node and model tiering](../design/tillr-planning-node-model-tiering.md) | A planning node cuts a build item into pieces, each piece names a seat, and a verify node checks the joined result. | Partly built; [OQ-PT7](../design/tillr-planning-node-model-tiering.md#OQ-PT7) and [OQ-PT8](../design/tillr-planning-node-model-tiering.md#OQ-PT8) are blocked | shipped |
| [Plan step and seat selection](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md) | Who chooses an item's seat, what the plan step is for, and how builders fan out. | Partly built; [OQ-PSS3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS3) is open | not shipped |
| [Designer scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md) | What a designer reads and checks itself, and what goes to cheaper read-only scouts. | Partly built (Tasks `rs1`–`rs5` built, covering `D-RD2`–`D-RD5`, [`OQ-RD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD1), [`OQ-RD2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD2), and `D-RD1` except the Pi child ceiling; [`D-RD6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD6) partly built, remainder in Task `rs7`; [`D-RD7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD7) (`rs8`), [`D-RD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD8) (`rs9`) and [`OQ-RD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD3) (`rs6`) unbuilt; [`OQ-SD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-SD1) open for owner ruling, holding only the `scouted-design@v1` stopgap) | not shipped |
| [Seat profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md) | A named, complete backend policy per file, listed and switched with one command. | Partly built: `config/tillr/seats.json`, seven-rung lookup, `seat_profile` live reload, `tillr drain profile`, and `tillr drain config`; `sp7` (`D-DSP20`) remains | not shipped |
| [Live drain capacity](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md) | Changing lane counts, the backend policy and concurrency caps on a running drain. | Partly built: `tillr drain scale`, `seat_profile`, `tillr drain config`, caps storage/enforcement, `seat_share_epochs`, and `D-LD11` start defaults; cap-setting CLI face, Observatory scale/cap write controls, and `lanes` `lifecycle` column remain | not shipped |
| [Scheduling and notifications](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scheduling-and-notifications.md) | The scheduling pass only writes assignments; staging, launch, gate and landing run outside it. | Partly built | not shipped |
| [Lane shims](../reference/tillr-lane-shims.md) | Per-run command shims and run boundaries that refuse a forbidden command before it runs. | Built (`t1`–`t5` on `df35b7da94ec`; `t6` and `t7` on `a2f021683f3f`); all five owner rulings settled | shipped |
| [Closed backend probe](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-closed-backend-probe.md) | The drain tests a closed backend itself, and only a failed probe escalates. | Partly built (Slice 1: structured probe record, redactor and failure evidence file); [OQ-BP1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-closed-backend-probe.md#OQ-BP1) to [OQ-BP3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-closed-backend-probe.md#OQ-BP3) are open | not shipped |
| [Recovery guidance on trunk rewrite holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-rewrite-hold-guidance.md) | What a `trunk-rewritten` hold says: what it blocks, three recovery routes for a recorded trunk rewrite, and neutral text when the branch that moved is not recorded. | Designed, not built | not shipped |
| [Fallback inventory](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-fallback-inventory.md) | Every path that runs because the intended one failed, with a ruling on each. | Open questions: [OQ-FB1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-fallback-inventory.md#OQ-FB1) to [OQ-FB8](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-fallback-inventory.md#OQ-FB8) | not shipped |
| [Ended-item saves](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-ended-item-saves.md) | When `refs/tillr/ended/<run>` is pruned, how every save alerts and is disposed of, and pre-add bounds on untracked files before Git hashes them. | Open questions: [OQ-EW1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-ended-item-saves.md#OQ-EW1) to [OQ-EW3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-ended-item-saves.md#OQ-EW3) | not shipped |
| [Self-hosted build](../design/tillr-selfhosted-build.md) | Running tillr from the source its own trunk holds. | Partly built; [OQ-SH4](../design/tillr-selfhosted-build.md#OQ-SH4) is open | shipped |
| [Replaying recorded tasks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md) | Replaying the drain's recorded tasks against several models and reading the results side by side. | Designed, not built; its three questions are blocked | not shipped |

## Designs: watching, recording and storage

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [tillr-watch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md) | Standing rules, kept as data, that read the store and open one alert per condition. | Partly built: the engine, the command line, the linter and the rules | not shipped |
| [General agent watch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md) | The watch engine separated from the store, so any agent can wait on structured conditions. | Open questions: [OQ-GW1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) to [OQ-GW3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW3) | not shipped |
| [Read-face timing](../reference/tillr-read-face-timing.md) | A sampler in the drain loop times the read faces so a slow one raises an alert. | Built (`rft1`, `rft2`) | shipped |
| [Session recording](../design/session-recording.md) | Record what a run was shown and what it executed, and query it later. | Decided, partly built: the shim (`313e3e84`), the per-run record directory, and the query commands (`pi` + Claude logs and `run.record.json` usage in `59aed743`). Two slices remain owed (`sr3`, `sr4`) | shipped |
| [Storage](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md) | A log per item written by one process, with SQL as a rebuildable index. | Partly built: S1 usage faults, `graphstore` (S2) and Trials 1 to 6 landed; [OQ-TS1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md#OQ-TS1) is open for ruling and [OQ-TS3](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md#OQ-TS3) waits on it | not shipped |
| [Declared state machines](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines.md) | One declared machine and one transition writer for each of the eight things that change state. | Open questions: [OQ-TSM1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines.md#OQ-TSM1) to [OQ-TSM4](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines.md#OQ-TSM4) | not shipped |

## Designs: utility contracts

[Utility contracts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md) is the parent; each file under it
lists what one utility provides and expects, read from the code. `tillr-drain` (Slices 1a and 3)
and `tillr-run` (Slice 4) have contract directories and pins on `HEAD`; the remaining utilities
and the conformance contract check are not yet built.

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [Utility contracts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md) | Every utility has a contract of what it provides and expects, each promise pinned by the provider's own unit test. | Partly built (Slices 1a, 3, and 4 plus `D-UC16`–`D-UC26`); [OQ-UC1](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md#OQ-UC1) and [OQ-UC2](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md#OQ-UC2) are open | not shipped |
| [Contract: tillr (the library)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr.md) | The record envelope, exit codes, event log, store opener, settings and watch rules. | Designed, not built | not shipped |
| [Contract: tillr-cli](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-cli.md) | The one command `tillr <noun>` and its own exit codes. | Designed, not built | not shipped |
| [Contract: tillr-store](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-store.md) | The faces that create, check, recover and inventory the store. | Designed, not built | not shipped |
| [Contract: tillr-item](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-item.md) | Its faces, record and event kinds, tables, and the names of states, verdicts and rejection rules. | Designed, not built | not shipped |
| [Contract: tillr-run](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-run.md) | The run record, lanes, run states and end causes, and the adapter scripts. | Partly built (Slice 4, `fac2d8cc`) | not shipped |
| [Contract: tillr-drain](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-drain.md) | Its faces, reader packages, the planner's answer, the hold reasons, tables and event kinds. | Partly built (Slices 1a and 3, `03cbaa7e` and `028fde80`) | not shipped |
| [Contract: tillr-gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-gate.md) | Its faces, record kinds, exit codes and the remembered-results directory. | Designed, not built | not shipped |
| [Contract: tillr-land](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-land.md) | Its faces, the landing record, results and refusal reasons, ref prefixes and the land lock. | Designed, not built | not shipped |
| [Contract: tillr-loop](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-loop.md) | One script with eight faces and the `describe` answer the drain checks at start. | Designed, not built | not shipped |
| [Contract: tillr-view](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-view.md) | Its faces, record kinds, and the HTTP API its web client reads. | Designed, not built | not shipped |
| [Contract: tillr-trace](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-trace.md) | Its subcommands and the shell shim. | Designed, not built | not shipped |
| [Contract: tillr-roll](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-roll.md) | The roller and the keeper, and the drain and view faces they expect. | Designed, not built | not shipped |
| [Contract: tillr-watch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts/tillr-watch.md) | Evaluation, status, the episode faces and rule overrides, and its exit codes. | Designed, not built | not shipped |

## Parked designs and the roadmap

| Document | Covers | Status | Pack |
| :--- | :--- | :--- | :--- |
| [Goal monitor](../design/tillr-goal-monitor.md) | A goal as a recurring item whose criteria are a property of the system, checked on a schedule. | Parked; [OQ-GM1](../design/tillr-goal-monitor.md#OQ-GM1) and [OQ-GM2](../design/tillr-goal-monitor.md#OQ-GM2) are blocked | shipped |
| [AutoQA](../design/tillr-autoqa.md) | Exploratory testing of tillr with its own store, cheap probes and a judge that confirms bugs. | Parked; [OQ-AQ2](../design/tillr-autoqa.md#OQ-AQ2) is blocked | shipped |
| [Roadmap](../roadmap.md) | The unfinished work, in order, with the reason for the order. | Kept current | shipped |

## How this page is kept

This page is edited by hand. It has one row for every design and reference document under
`docs/design`, `docs/reference` and `docs/tillr` (companion `*-plan.md` files sit under their
parent design rather than in a separate row), so a document added, moved or deleted changes this
page in the same commit, and a status changes here when the document's own status paragraph does.

Its tables are also the declaration of what the tillr pack delivers: every row whose last cell is
`shipped` is copied, and a row reading `not shipped` is not. To refresh the delivered copies
after this page or a shipped document changes, commit the change, then run `just pack-docs` and
commit what it writes. The copies are a snapshot of one commit, so the gate never fails because a
shipped document changed since; `just pack-docs` and `go run -C tools/tillr ./cmd/pack-sync-check --fresh`
say how far the snapshot lags.
