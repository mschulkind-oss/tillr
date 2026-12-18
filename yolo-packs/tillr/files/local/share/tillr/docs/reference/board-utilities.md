---
title: "tillr utilities: seven utilities over one shared substrate"
status: accepted
stage: CURRENT
verified: 2026-12-01
verified_commit: fe64192683ca8fcdad4d39e94b571dc41c96d9f2
covers:
  - tools/tillr/
  - tools/tillr-cli/
  - tools/tillr-store/
  - tools/tillr-item/
  - tools/tillr-land/
  - tools/tillr-drain/
  - tools/tillr-run/
  - tools/tillr-gate/
  - tools/tillr-view/
tags: [tillr, utilities, gate, testability, naming, boundary, reference]
summary: "Seven utilities over one shared SQLite substrate — store, item, land, drain, run, gate, view — each its own Go module and binary, each runnable alone against a fixture store or record, and joined by versioned JSON records and an event log."
---

# tillr utilities: seven utilities over one shared substrate

> **Delivered copy.** This is `docs/reference/board-utilities.md` from this repository at commit `bc0ab690eb` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/board-utilities.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-01 against `fe64192683ca8fcdad4d39e94b571dc41c96d9f2`. UNMEASURED: the per-module fast-suite time budgets remain an acceptance bar and are not measured here.

`tillr` partitions work-queue management, execution, gating, landing, and reporting into seven single-purpose utilities over one shared SQLite substrate. Each utility is its own Go module and its own `tillr-<noun>` binary, writes only the state slice it owns, exchanges versioned JSON records (`record.Envelope`), and runs standalone against a fixture store or input record with no other utility binary present. A thin dispatcher (`tillr`) forwards `tillr <noun> ...` to `tillr-<noun>`.

| Component | Lives in |
| :--- | :--- |
| Shared substrate (records, exit codes, SQLite store, event registry, conformance) | [`tools/tillr/record`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/record), [`tools/tillr/store`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/store), [`tools/tillr/event`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/event), [`tools/tillr/conformance`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/conformance) |
| Dispatcher (`tillr <noun> ...`, plus `notify` and `doctor` built-ins) | [`tools/tillr-cli`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-cli) |
| Store schema, migrations, event log, and fixture seeding | [`tools/tillr-store`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-store) |
| Work items, frozen criteria, verdicts, decisions, mail, and Markdown sync | [`tools/tillr-item`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-item) (`item.Apply`, `item.RecordVerdict`) |
| Landing pass and trunk ref updates | [`tools/tillr-land`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-land) (`land.Pass`, `land.One`) |
| Dispatch planning and supervision loop | [`tools/tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain) (`drain.Plan`, `drain.Loop`) |
| Lane leases and isolated run execution | [`tools/tillr-run`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-run) (`run.Exec`, `run.LeaseGraceMS`) |
| Store-free check planning and verdict execution | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate) (`goaffected`, `shards`) |
| Read-only status, event streams, and observatory server | [`tools/tillr-view`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-view) |

**Reads with:** [consumer contract](tillr-consumer-contract.md) (the stable CLI and record surface), [distribution](tillr-distribution.md) (the eleven `PATH` programs and pack mirror), [queue persistence](tillr-queue-persistence.md) (`tillr item sync` and Vantage question reads), [landing principles](../design/landing-principles.md) (the landing rulings `land` implements), and [the judge and lifecycle design](tillr-judge-and-lifecycle.md) (verdict authority). Additional binaries outside the seven (`tillr-watch`, `tillr-trace`, `tillr-loop`, `tillr-roll`) are covered in [distribution](tillr-distribution.md) and [utility contracts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md).

---

## Goals and terms of art

The partition serves five goals, each with an observable recognition test:

| Goal | Statement | Recognition test |
| :--- | :--- | :--- |
| **G1 Testability** | Each responsibility is testable with its neighbors, the clock, and the process table replaced by inputs. | A landing test runs without spawning a real drain or waiting real seconds. |
| **G2 Landing velocity** | A typical change gates in tens of seconds rather than tens of minutes. | A one-module change selects only that module's affected tests plus the conformance suite. |
| **G3 Testing speed** | The fast suite for any one module fits in a developer's edit loop. | Per-module budgets in [Current values](#current-values) hold on a loaded machine. |
| **G4 Blast radius** | A change breaks, at most, the state its module owns. | A red suite names the module whose state is wrong. |
| **G5 Composability** | Agents combine utilities through records, the way shell tools combine through pipes. | A new report reads existing records rather than adding a command to a writer; each utility runs alone. |

G2 and G4 are two sides of one boundary: per-module gate selection is safe only when a change in one module cannot corrupt state owned by another.

Terms of art used in this reference:

- **Utility** *(coined here)* — a single-purpose program: one writer of one slice of state, shipped as its own binary, invoked as a command, exchanging versioned records.
- **Module** — a Go module (`go.mod`) with its own test suite that the gate selects on.
- **Substrate** *(coined here)* — the shared libraries under `tools/tillr`: the SQLite store opener and migration runner, the `Envelope` record package, the event-kind registry, and the config loader.
- **Record** — the versioned JSON form (`record.Envelope`) in which one utility's output becomes another's input.
- **Fixture store** *(coined here)* — a disposable, explicitly named SQLite store marked as a fixture at creation so seed import cannot touch a live store.
- **Independent use** — running one utility's own binary to a useful result with no other utility's binary present.
- **Conformance suite** — the always-selected test suite in `tools/tillr/conformance` that checks the record format, schema version, event-kind registry, and exit-code contract.

---

## Seam ownership and writer boundaries

State is partitioned by writer. A proposed boundary earns its own utility only when four conditions hold: it owns state no other utility writes, its record carries a decision the caller needs rather than passing through raw store rows, it can run usefully alone against a fixture store or record, and a change to it selects only its own suite plus conformance.

| Utility | Owns (sole writer) | Logical tables written | Reads |
| :--- | :--- | :--- | :--- |
| `store` | Schema, migrations, event log administration | `meta`, `schema_migrations`; administers `events` | All, for verification |
| `item` | Item state, frozen criteria, edges, requests, decisions, mail | `items` (including `design_doc`), `design_without_item`, `item_criteria`, `item_edges`, `item_requests`, `decisions`, `mail_deliveries` | Its own tables, `meta`; the referenced `design_doc` at show time |
| `land` | Landing records and the trunk Git ref | `landings`, `landing_claims`; declares `candidates` and `landing_attempts` for reader compatibility | `items`, its own tables, `events` |
| `drain` | Dispatch decisions and supervision loop state | `dispatches`, `drain_sessions`, `retries`, `gate_spans`, and drain runtime tables | `items`, `lanes`, `runs`, its own tables, `events` |
| `run` | Lane leases, run records, and lane worktrees | `lanes`, `runs`, `read_only_runs`, `quota_pauses` | Its own tables, `meta` |
| `gate` | Nothing in the store; emits plans and verdicts as records | None | Check registry, change record, worktree |
| `view` | Nothing; all read-only reporting and serving faces | None | Any table or record stream, read-only |

Three boundaries are settled by ownership:

- **`land` holds both eligibility and the trunk move.** Deciding that a judged head may land and moving the trunk ref are one atomic lifecycle. Splitting them would put two writers on landing state across a process boundary.
- **`item` holds `design_doc`, never open questions.** Decisions and mail attach to items and fold into `item`. Open questions live only in Markdown design documents under Vantage's rules; `item` stores only the `design_doc` path and reads questions from the document when surfacing them. There is no `questions` table and no eighth utility for questions.
- **`gate` stays separate from `land`.** The gate planner selects checks over the codebase, including checks over the gate and lander themselves; keeping `gate` outside `land` prevents the lander from selecting its own checks.
- **`view` consolidates readers.** Splitting read-only faces into separate binaries would multiply artifacts without isolating any mutable state.

> [!NOTE]
> `store` owns the `events` table schema and administration, while each writer utility appends events for its own state transitions inside the same SQLite transaction as the state write, using the substrate's append primitive. No utility appends an event asserting a transition in another utility's tables.

---

## The shared substrate and boundary contract

One SQLite database holds the store, partitioned by writer. Utilities learn of state transitions through the event log rather than by in-process calls from another utility's writer.

The boundary contract in `tools/tillr` has four parts, enforced by `tools/tillr/conformance`:

1. **Record envelope (`record.Envelope` in `tools/tillr/record`):** Every record carries `record_version`, `kind`, `id`, `producer` (`{system, utility, version}` with `system` fixed to `"tillr"`), `created_at` (RFC 3339 UTC), optional `subject` (`{kind, id}`), optional `correlation_id`, optional `idempotency_key`, and `payload`. `record.Decode` refuses unsupported `record_version` values (`record.ErrUnsupportedVersion`) and foreign `producer.system` values (`record.ErrForeignSystem`).
2. **Schema and fixture isolation (`tools/tillr/store`):** `store.SchemaVersion` pins the compatible schema version. A fixture store is marked at creation (`store.InitFixture`), and `store.Seed` refuses any store not marked as a fixture (`store.ErrLiveStore`).
3. **Single-owner event-kind registry (`tools/tillr/event`):** `event.Register` binds each event kind to one owner utility and refuses a second owner attempting to register the same kind.
4. **Exit codes (`tools/tillr/record`):** Exit codes distinguish a completed negative decision from an inability to decide:

| Exit | Meaning | Record on stdout | State changed |
| :--- | :--- | :--- | :--- |
| `0` | Completed; positive decision where applicable | Yes | Only as specified for the face |
| `1` | Completed with a negative decision (failed check, ineligible candidate, missing subject, held dispatch) | Yes | Only the decision record itself, if applicable |
| `2` | Usage error or malformed/unsupported input record | No (stderr diagnostics) | No |
| `3` | Store, schema, or record version incompatible, or store locked past bound | No | No |
| `4` | External dependency prevented a decision (Git, unstartable check or runner) | Partial verdict where applicable | No final decision recorded |
| `5` | Internal error (bug) | No | Write transaction rolled back |

> [!WARNING]
> A substrate change (`tools/tillr/record`, `tools/tillr/store`, `tools/tillr/event`) is the one legitimately wide blast radius: it selects every module's test suite in the gate. Never smuggle a substrate change inside a single-utility change.

---

## Standalone faces and composed pipeline

Every utility accepts an explicit `--store <path>` (except `gate`, which needs no store) and runs its standalone faces with no other utility binary present. Read-only faces open the store read-only.

### `store` (`tools/tillr-store`)

Creates, migrates, verifies, inventories, and interrogates a store (`init`, `seed`, `check`, `events`, `inventory`, `recover`, `checkpoint`, `trials`, `definition`). `check` emits `store.report` with `schema_version`, `supported_record_versions`, `event_head_seq`, `table_counts`, `fixture`, and `integrity`, exiting `3` on an incompatible schema. `seed` consumes a `fixture.seed` bundle and refuses any non-fixture store.

### `item` (`tools/tillr-item`)

Creates and mutates work items, criteria, edges, decisions, and mail (`apply`, `show`, `list`, `state`, `sync`, `reconcile`, `verdict`, `decision`, `mail`, `place`, `idea`, `request`, `close`, `reopen`, `rank`, `dep`). `tillr-item seed` refuses and directs callers to `tillr item sync`.

- **Frozen criteria and `item.verdict`:** Criterion `text` is frozen when first stored (`item.Apply` refuses text edits to an existing `criterion_id` and allows only appending new criteria). Criterion `state` moves only on an `item.verdict` record naming the frozen text's hash (`verdict.go`, `apply.go` in `tools/tillr-item/item`).
- **Claim classes (`item_criteria.claim_class`):** Defaults to `verification-only` and can only harden (`verification-only` → `red-gate-triage` | `direction` | `owner-only`; `red-gate-triage` or `direction` → `owner-only`). Weakening or omitting an authority-bearing criterion is refused as `claim-class-weakened`. `verification-only` accepts mechanical verdicts with evidence; `red-gate-triage` and `direction` require an independent workflow evaluator or a human; `owner-only` accepts only a human verdict.
- **Terminal states (`landed`, `resolved-elsewhere`):** Entering `landed` under `git-landing` requires all criteria `done` (`landed-criteria-unmet`) and a current `landed` row or `drain.graph-completed` event (`landed-receipt-missing`). `resolved-elsewhere` requires `--resolves-via` (`item:<id>`, `commit:<sha>`, or `doc:<path>`).
- **Questions:** `show` surfaces open questions by reading the referenced `design_doc` at show time through `tools/tillr/vantage`.

### `land` (`tools/tillr-land`)

Lands one judged head onto the trunk (`pass`, `one`; there is no dry-run face and no candidate queue). `pass` verifies that the `gate.verdict` record binds the candidate's `base_sha` and `head_sha^{tree}`, refusing any mismatch (`verdict-mismatch`). If the trunk moved since `base_sha`, `pass` three-way merges `base_sha..head_sha` onto the current tip under the land lock and lands a clean result as one commit without re-gating (`gated_tree` differing from `landed_tree` is normal). A conflicting merge lands nothing and records `squash-conflict` in `land.landing`.

### `drain` (`tools/tillr-drain`)

`tillr drain loop` and its startup check require Linux. On other systems they exit 4 before writing startup state because the loop cannot verify process ownership for recovery. On macOS, use a Linux VM for the loop. Store commands such as `tillr store init`, `check` and `definition` run natively. [Native Darwin supervision is planned](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI3).

Computes dispatch decisions (`plan`, `once`) and runs the supervision loop (`loop`, `why`, `workers`, `policy`, `profile`, `keep`, `restart`, `stop`, `scale`, `resume`, `split`, `retry`, `clear-fault`, `push`, etc.). `plan` is read-only and deterministic: it consumes a `drain.tick` payload with an injected `now` clock, reads `items`, `lanes`, `runs`, and `design_doc` open questions, and emits `drain.decision` records (`dispatch`, `hold`, `retry`) with `run.request` payloads. `once` writes `dispatches` and invokes the caller-named runner (a record sink in fixture mode). `once` reaps expired leases before planning; a lane persists across runs, and a correction retry keeps the item's lane and worktree under a new run and lease.

### `run` (`tools/tillr-run`)

Allocates a lane and executes one run (`exec`, `status`, `lanes`, `release`, `wall`, `pause`, `request`, plus adapter helpers). `exec` consumes a `run.request` (with `command` as an argv array and optional `item_id` copied onto the `runs` row) and emits a terminal `run.record` (`exited`, `failed-to-start`, `timed-out`). A command that exits nonzero is a completed run with `exit_code` recorded (exit `0` from `tillr-run`); an unstartable command exits `4`.

- **Leases (`tools/tillr-run/run/lease.go`):** At claim, `exec` writes `lanes.state = 'leased'` with `leased_until` set to `started_at + timeout_ms + LeaseGraceMS` on the store host's UTC millisecond clock. `timeout_ms: 0` is an unbounded run with `leased_until = NULL`, which the reaper skips (`leased_until IS NOT NULL`); negative `timeout_ms` is refused. A terminal `run.record` clears the lease only if the lane is still leased to that finishing run. `run release` frees expired or `NULL` leases (closing an unrecorded run as `timed-out` at the release clock) and refuses unexpired bounded leases (`lease-unexpired`).
- **Wall:** No default wall exists; a killed run whose `HEAD` moved off base is still settled as a candidate ([run-wall-ruling.md](run-wall-ruling.md)).

### `gate` (`tools/tillr-gate`)

Turns a change into a plan and a plan plus a worktree into a verdict without a store (`change`, `plan`, `run`, `shadow`, `checks`, `go-affected`, `shards`, `tree-check`, etc.). `plan` emits a `gate.plan` binding `base_sha`, `tree_sha`, and `registry_digest`; `run` executes the plan in the named worktree and emits `gate.verdict` (`pass` → exit `0`, `fail` → exit `1`, `error` → exit `4`).

### `view` (`tools/tillr-view`)

Renders read-only status and reports from a store snapshot or a record stream (`status`, `events`, `waiting`, `lanes`, `running`, `run`, `trace`, `serve`, etc.). `status --records` assembles `view.status` from emitted records without opening a store.

### Composed pipeline

In normal operation `tillr-drain` composes the seven utilities by passing records across process boundaries:

| Step | Face | Consumes | Emits |
| :--- | :--- | :--- | :--- |
| `1` | `item apply` | `item.record` | Stored item; `item.*` events |
| `2` | `drain plan` / `once` | `drain.tick`; store state | `drain.decision` carrying `run.request` |
| `3` | `run exec` | `run.request` | `run.record` with `artifact_refs` |
| `4` | `gate plan` | `gate.change` | `gate.plan` |
| `5` | `gate run` | `gate.plan`; worktree | `gate.verdict` |
| `6` | `land pass` | Candidate SHAs; `gate.verdict` | `land.landing`; moves trunk ref on `landed` |
| `7` | `view status` | Store snapshot or steps 1–6 records | `view.status` |

---

## Naming model and binary packaging

The canonical command form is `tillr <noun>`, and the bare noun is used in in-context prose. The seven `tillr-<noun>` binaries (`tillr-store`, `tillr-item`, `tillr-land`, `tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`) are separate artifacts built per module and versioned together as one release set. `tillr` (`tools/tillr-cli`) resolves `tillr-<noun>` beside itself or on `PATH` and replaces its process image via `syscall.Exec` with argv, stdio, and exit status untouched. `tools/tillr-cli` also dispatches `watch` and `trace`, and hosts built-ins `notify` (`tillr notify serve`) and `doctor` (`tillr doctor`).

---

## Per-module gate selection and serial final gating

The gate selects affected Go test packages per module (`tools/gate/go_edges.go`, `tools/gate/go-test-edges.json`, and `tools/tillr-gate/goaffected`), while `tools/tillr/conformance` runs on every change.

Final gating is serial: one candidate, one `gate.verdict` bound to `(base_sha, head_sha^{tree})`. Two candidates touching disjoint files are not gated in parallel for final verdicts because textual disjointness does not guarantee semantic independence and landing the first invalidates the second's tree. Parallelism is used for advisory preflight (`gate plan` and `gate run` in lanes before candidate submission).

---

## Negative space and known traps

> [!WARNING]
> **Do not dual-write state.** Each logical table has one writer utility. Calling another utility's internal package to mutate its tables bypasses the record boundary and breaks per-module gate isolation.

> [!WARNING]
> **Do not seed a live store or weaken criterion `claim_class`.** `store.Seed` refuses non-fixture stores, and `item.Apply` / `item.Sync` refuse weakening `claim_class` or rewriting frozen criterion text.

> [!WARNING]
> **Do not rely on `gate.verdict` without binding `base_sha` and `head_sha^{tree}`.** `land pass` refuses any verdict whose tree does not match the candidate.

A second system reusing `tillr` reuses the substrate mechanisms (`record.Envelope`, exit codes, event append, fixture stores, config loader), the conformance pattern, and individual binaries (`tillr-gate` first without a store). A work producer is a client of `tillr item apply` and a reader of `events`, not an eighth utility.

---

## Current values

Verified at `fe64192683ca8fcdad4d39e94b571dc41c96d9f2`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Producer system name (`record.System`) | `"tillr"` | `tools/tillr/record/envelope.go` |
| Record format version (`record.SupportedVersion`) | `1` | `tools/tillr/record/envelope.go` |
| Store schema version (`store.SchemaVersion`) | `6` | `tools/tillr/store/schema.go` |
| Run lease grace (`run.LeaseGraceMS`) | `300000` (5m) | `tools/tillr-run/run/lease.go` |
| Core-loop test budget (acceptance bar, unmeasured) | `5s` | — |
| Per-module fast-suite budget (acceptance bar, unmeasured) | `20–40s` | — |
| Conformance suite budget (acceptance bar, unmeasured) | Seconds | `tools/tillr/conformance` |

---

## Why it's this way

Rulings retained from the graduated design so maintainers do not undo them and existing `D-UT*` / `OQ-UT*` citations remain resolvable:

| ID | Ruling |
| :--- | :--- |
| D-UT1 | The system is a set of utilities over one shared SQLite substrate, partitioned by writer. |
| D-UT2 | Seven core utilities (`store`, `item`, `land`, `drain`, `run`, `gate`, `view`); the count is an output of state seams via the four-question test, not a target. |
| D-UT3 | Landing eligibility and the landing pass are one utility (`land`) with one writer for landing state. |
| D-UT4 | Decisions and mail fold into `item`. Open questions are document state in Vantage's world, never stored or mirrored in SQLite; `item` holds `design_doc` and reads questions from the document. |
| D-UT5 | `gate` remains separate from `land` so the selector selects itself and never lives inside the lander it examines. |
| D-UT6 | Utility identities are descriptive nouns naming the state owned or loop run, with no letter prefix. |
| D-UT7 | Seven separate `tillr-<noun>` binaries released together as one version set, with `tillr` as a thin dispatching control surface. |
| D-UT8 | The boundary contract (record format, schema package, event-kind registry, exit codes) is held by the always-selected conformance suite (`tools/tillr/conformance`); substrate changes select every suite. |
| D-UT9 | Writes never dual-run: one code path writes each slice of state; `tillr` only dispatches. |
| D-UT10 | The system name is `tillr` across the wrapper, binaries, store/config paths, and `producer.system`. |
| D-UT11 | Independent use is an acceptance condition: every utility binary runs its standalone faces green against a fixture store or record with no other utility binary present. |
| D-UT12 | Hybrid naming without ceremony: `tillr <noun>` is canonical, bare noun is valid in context, and utility nouns are independent identities. |
| D-UT13 | Test wins come from both per-module selection and ownership-driven shrinkage of duplicated and whole-program tests. |
| D-UT14 | Final gating remains serial — one candidate, one verdict bound to its tree; parallelism is spent on advisory preflight. |
| D-UT15 | No seam moves for a hypothetical second consumer; a work producer is a client of `item` and a reader of `events`, not an eighth utility. |
| D-UT16 | Criterion state moves only on `item.verdict` naming the frozen text's hash; frozen text is append-only; `claim_class` defaults to `verification-only` and can only harden (`owner-only` judged only by a human). |
| D-UT17 | A lane lease is set by `run exec` at claim for `timeout_ms + LeaseGraceMS` (300,000 ms) on the store host's clock; `timeout_ms: 0` sets `leased_until = NULL`; terminal record releases it, `drain once` reaps expired leases, `run release` is the standalone release face, and correction retries keep the item's lane and worktree under a new lease. |
| D-UT18 | A gated candidate whose trunk moved is carried: `land pass` three-way merges it onto the current tip and lands a clean result without re-gating, or records `squash-conflict` and lands nothing. |
| D-UT19 | A run names its item: `run.record` carries `item_id`, copied from `run.request` and materialized on `runs`. |
| OQ-UT1 | One shared SQLite database, partitioned by writer. |
| OQ-UT2 | One landing implementation and one writer for landing state. |
| OQ-UT3 | Per-module gate selection, built once. |
| OQ-UT4 | Seven separate binaries versioned together as one release set, with a thin `tillr` wrapper. |
| OQ-UT5 | The system name is `tillr`. |
| OQ-UT6 | Questions are not stored state; they live in design documents and `item` reads them via `design_doc`. |
| OQ-UT7 | Per-module time budgets stand as the acceptance bar. |
| OQ-UT8 | Hybrid naming without ceremony (`tillr <noun>` canonical, bare noun in context). |
| OQ-UT9 | Record and table shapes are designed for the boundary. |
