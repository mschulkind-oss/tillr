---
title: "tillr consumer contract"
status: accepted
stage: CURRENT
verified: 2026-11-30
covers:
  - tools/tillr/record/
  - tools/tillr-store/
  - tools/tillr-item/
  - tools/tillr-run/
  - tools/tillr-view/
  - tools/tillr-drain/
  - tools/tillr-cli/
tags: [tillr, contract, consumer, reference]
---

# tillr consumer contract

> **Delivered copy.** This is `docs/reference/tillr-consumer-contract.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-consumer-contract.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-11-30 against the code named in `covers` and checked by
[`tools/tillr/tillrdocs`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/tillrdocs/).

This reference defines the stable surface between tillr and any external consumer program. A
consumer interacts with tillr solely through CLI commands and versioned JSON records - never
through Go packages or direct SQLite queries. Every breaking or additive change to this surface
adds a dated entry under [Changes](#changes) in the same commit.

---

## Stable surface

### Commands and callable faces

Each utility runs either through the umbrella dispatcher as `tillr <noun> <face>` or directly as
`tillr-<noun> <face>`:

- **Store (`tillr-store` / `tillr store`):**
  - `tillr-store init` (`tillr store init`)
  - `tillr-store check` (`tillr store check`)
  - `tillr-store events` (`tillr store events`)
- **Items (`tillr-item` / `tillr item`):**
  - `tillr-item apply` (`tillr item apply`)
  - `tillr-item list` (`tillr item list`)
  - `tillr-item show` (`tillr item show`)
  - `tillr-item state` (`tillr item state`)
  - `tillr-item close` (`tillr item close`)
  - `tillr-item reopen` (`tillr item reopen`)
  - `tillr-item verdict` (`tillr item verdict`), `tillr-item verdict record` (`tillr item verdict record`)
  - `tillr-item judge` (`tillr item judge`)
  - `tillr-item decision` (`tillr item decision`)
  - `tillr-item mail` (`tillr item mail`)
- **Runs (`tillr-run` / `tillr run`):**
  - `tillr-run exec` (`tillr run exec`)
  - `tillr-run status` (`tillr run status`)
  - `tillr-run lanes` (`tillr run lanes`)
  - `tillr-run release` (`tillr run release`)
- **Views (`tillr-view` / `tillr view`):**
  - `tillr-view status` (`tillr view status`)
  - `tillr-view events` (`tillr view events`)
  - `tillr-view waiting` (`tillr view waiting`)
  - `tillr-view passes` (`tillr view passes`)
  - `tillr-view lanes` (`tillr view lanes`)
  - `tillr-view running` (`tillr view running`)
- **Drain (`tillr-drain` / `tillr drain`):**
  - Read-only faces: `tillr-drain why` (`tillr drain why`), `tillr-drain plan` (`tillr drain plan`)
  - Loop faces on the consumer's own store and root: `tillr-drain once` (`tillr drain once`), `tillr-drain loop` (`tillr drain loop`)

The item-mutation face is `tillr item apply`, never `item add`: it applies an `item.record` read
from `--input` as either an add or an update and records `item.add` or `item.update` accordingly
(`Apply` in [`apply.go`](../../tillr-item/item/apply.go), [`D-FQ4`](tillr-separable-parts.md#D-FQ4)).

### Explicit-store flags

Store access is always explicit: no standalone face opens a live store on its own. The stable
flags across the consumer-callable faces are:

- `--store` - SQLite store path
- `--input` - input JSON record path
- `--now` - injected RFC 3339 timestamp
- `--root` - repository or workspace root
- `--item` - item identifier
- `--lane-root` - directory holding leased run lanes
- `--backends-dir` - directory holding backend adapters
- `--since` - event sequence cursor
- `--charter` - charter file on `tillr-store init` (`--definition` is a retained alias)

No face defines a format flag; JSON records are the default output.

### Exit codes

Defined in [`exit.go`](../../tillr/record/exit.go):

| Code | Constant | Meaning |
| :--- | :--- | :--- |
| `0` | `ExitOK` | Completed; where the face makes a decision, the decision is positive |
| `1` | `ExitNegative` | Completed with a negative decision; the output record says why |
| `2` | `ExitUsage` | Usage error or malformed/unsupported input record |
| `3` | `ExitIncompatible` | Store, schema or record version incompatible, or the store stayed locked past the caller's bound |
| `4` | `ExitExternal` | An external dependency prevented a decision, distinct from a failed check |
| `5` | `ExitInternal` | An internal error; any write transaction is rolled back |

### Record envelope and producer rules

Every record uses `record.Envelope` ([`envelope.go`](../../tillr/record/envelope.go)):

- **Fields:** `record_version`, `kind`, `id`, `producer`, `created_at`, `subject`, `payload`, and
  optional `correlation_id` and `idempotency_key`.
- **Version:** `record_version` is `1` (`SupportedVersion`). Readers refuse any version they do
  not know (`ErrUnsupportedVersion`).
- **Producer:** `Decode` refuses any record whose `producer.system` is not `"tillr"`
  (`ErrForeignSystem`). Because `producer.system` names the record-envelope family, a consumer
  stamps `"system": "tillr"` and identifies its own program and version in `producer.utility` and
  `producer.version` (as
  [`finding-confirmed.json`](../../tillr/examples/recorded-verdict/findings/finding-confirmed.json)
  does with `"utility": "product-qa-example"`).

### Record kinds

- **Consumer-written record kinds:**
  - `item.record` (to `tillr-item apply`)
  - `run.request` (to `tillr-run exec`)
  - `item.verdict` (to `tillr-item verdict record`)
  - `decision.record` (to `tillr-item decision`)
  - `mail.delivery` (to `tillr-item mail`)
- **Consumer-read record and event kinds:**
  - Command output records: `item.record`, `item.list`, `item.rejection`, `run.record`,
    `run.status`, `run.lanes`, `store.report`, `view.status`, `view.events`, `view.running`
  - Store event kinds: `item.add`, `item.update`, `item.verdict`, `decision.record`,
    `decision.revoke`, `mail.send`, `mail.ack`, `run.allocate`, `run.usage`, `run.finish`,
    `run.release`, `drain.node-output-accepted`, `drain.graph-completed`

### Environment variables set by `tillr run exec`

`Exec` in [`exec.go`](../../tillr-run/run/exec.go) sets these variables in a run's child
environment (see [`tools/tillr-run/README.md`](../../tillr-run/README.md) for the exact
condition under which each is set):

```text
TILLR_RUN_ID
TILLR_ITEM_ID
TILLR_NODE_ID
TILLR_LANE_ID
TILLR_LOOP_STORE
TILLR_BACKEND
TILLR_ACCESS
TILLR_SEAT
TILLR_LANE_DIR
TILLR_SCRATCH_DIR
TILLR_OUTPUTS_DIR
TILLR_SESSION_MODE
TILLR_RESUME_PROMPT_FILE
TILLR_PAUSE_REQUEST
TILLR_PROGRESS_FILE
TILLR_HARNESS_RECORD_FILE
TILLR_RUN_EXEC_ID
TILLR_LANE_EXEC_ID
TILLR_READ_ONLY_GROUP
TILLR_CHILD_SESSIONS_ROOT
TILLR_CHILD_SESSIONS_MARKER
TILLR_EXTENSION_SET_RECORD_FILE
TILLR_DEPLOYED_PI_AGENT_DIR
TILLR_RUN_BIN
TILLR_WORKTREE_DIR
TILLR_NON_LANDING
TILLR_EVIDENCE_FILE
GIT_CEILING_DIRECTORIES
YOLO_DURABLE_DIR
```

Unless `scratch_env` is `false` in the `run.request`, `Exec` replaces any inherited durable-scratch
variable with the run's own scratch directory, `<lane dir>/scratch/<run id>`.

### Lane-name aliases

Names carrying the word "lane" (`--lane-root`, `TILLR_LANE_ID`, `tillr-run lanes`,
`tillr-view lanes`) remain supported as aliases per [the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md).

---

## What remains internal

These are not part of the consumer contract and may change without notice:

- **Go packages.** Most module packages are linked across siblings via relative `replace` directives
  (`tools/tillr-drain/internal/` and `tools/tillr-gate/internal/` are module internals, and none
  of the `github.com/mschulkind-oss/tillr*` modules is published for standalone `go get`). No Go
  package is a supported consumer interface.
- **SQLite schema.** Table names, column names, and migrations are internal; read and write only
  through CLI faces.
- **Hold reasons, view prose, and root layout.** Planner hold names, human-readable view prose, and
  directory layout under `--root` are internal.
- **Known gaps.** Anything listed in a module README's `Known gaps` callout is unfinished.

---

## Breaking changes

- A breaking change to a record's fields increments `record_version`, and readers of the prior
  version are kept for one round.
- Every additive or breaking change to the stable surface adds a dated entry under
  [Changes](#changes) in the same commit, so `git log` on this file is the change feed.
- Module READMEs' `Known gaps` callouts continue to state what is unfinished.

---

## Changes

- **2026-11-30:** Initial published consumer contract covering the stable CLI faces, explicit-store
  flags, exit codes `0..5`, `record.Envelope` v1 and `producer.system` / `producer.utility` rules,
  consumer-written and consumer-read record kinds, `tillr run exec` environment variables,
  lane-name aliases, internal boundaries, and breaking-change policy.
- **2026-11-30:** Added `drain.node-output-accepted` to the store event kinds and additive
  `node_outputs` and `graph_completed` fields on `tillr item show` (`item.record`).
- **2026-12-02:** `tillr run exec` stamps `TILLR_LOOP_STORE` on child environments when unset and
  records the runner's `runner_pid` / `runner_start` on `runs`; `tillr run status` reports stored
  `running` rows whose runner and marked worker processes are dead as `state: "interrupted"` and
  `end_cause: "interrupted"` without modifying the store.
- **2026-12-23:** Added the additive `--charter` flag on `tillr-store init` and the `charter` face
  (`store.charter` record, `store.charter.set` event). `--definition`, the `definition` face,
  `store.definition`, `store.definition.set`, and `definition.json` remain accepted as aliases.
